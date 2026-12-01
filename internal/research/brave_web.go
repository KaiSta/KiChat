package research

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// BraveWebProvider scrapes Brave's own HTML front end, which is what "Brave" means without an API
// key. It is deliberately a separate provider from the metered one: that one is a documented JSON
// API under a subscription token, this one reads a page, and a reader may want either. The names
// differ in the settings list (`brave` and `brave-web`) so the chain can order and disable them
// independently, and so the monthly credit counter only ever counts the metered one.
//
// **What could not be measured here.** On 2026-12-01 this machine's address was answered with
// HTTP 429 and a JavaScript "Verifying you're not a bot" page on every request — from this client
// and from Chromium alike, before and after a homepage visit — so the result markup below was
// never seen from here. It follows the page's published front-end contract, which is the same one
// the Python `ddgs` package parses (`div[data-type='web']` items, an anchor wrapping the title, the
// text in the snippet content), and the live test reports the check rather than pretending the
// parse was confirmed. A reader whose address Brave trusts is the only place this can be verified.
const braveWebEndpoint = "https://search.brave.com/search"

// braveWebChallengeMarkers are strings only the check page carries. "needs JavaScript" is not one
// of them: Brave puts a noscript notice on its real pages too, so matching that would report every
// answered search as a refusal.
var braveWebChallengeMarkers = []string{
	"Verifying you're not a bot",
	"Switch to traditional CAPTCHA",
}

// BraveWebProvider scrapes Brave's HTML results.
type BraveWebProvider struct {
	Endpoint string
	policy   *scrapePolicy
	client   *browserClient
}

// NewBraveWebProvider builds the provider. The endpoint is overridable for tests.
func NewBraveWebProvider(endpoint string) *BraveWebProvider {
	if endpoint == "" {
		endpoint = braveWebEndpoint
	}
	return &BraveWebProvider{
		Endpoint: endpoint,
		policy:   newScrapePolicy(),
		client:   newBrowserClient(chromeWindows),
	}
}

func (b *BraveWebProvider) Name() string { return "brave-web" }

// Available stays true during a pause for the same reason as Startpage's: the provider is
// configured, and it is this client the host has refused.
func (b *BraveWebProvider) Available() bool   { return true }
func (b *BraveWebProvider) RequiresKey() bool { return false }

// Search asks Brave for one query under the shared scrape policy.
func (b *BraveWebProvider) Search(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	return b.policy.run(ctx, req.Lang, "Brave", func(ctx context.Context) ([]SearchResult, error) {
		return b.searchOnce(ctx, req)
	})
}

// searchOnce is one navigation: a page of results, a refusal, or an answer that was neither.
func (b *BraveWebProvider) searchOnce(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	target, err := url.Parse(b.Endpoint)
	if err != nil {
		return nil, err
	}
	params := target.Query()
	params.Set("q", req.Query)
	params.Set("source", "web")
	if tf := braveWebFreshness(req.Freshness); tf != "" {
		params.Set("tf", tf)
	}
	// The page cursor is one-based in the address, and our offset counts pages already answered.
	if req.Offset > 0 {
		params.Set("offset", strconv.Itoa(req.Offset))
	}
	target.RawQuery = params.Encode()

	// The site keeps its region in a cookie rather than in the URL: the country's own name set to
	// itself, and useLocation=0 so the server does not reach for the address instead.
	if req.Country != "" && b.client.jar != nil {
		country := strings.ToLower(strings.TrimSpace(req.Country))
		if country != "" {
			b.client.jar.SetCookies(target, []*http.Cookie{
				{Name: country, Value: country},
				{Name: "useLocation", Value: "0"},
			})
		}
	}

	resp, err := b.client.get(ctx, target, req.SearchLang, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	page := string(body)

	// The check is judged before the status, because that is how it arrives: measured here as
	// HTTP 429 with the check page, but the page is what identifies it, and a check served with any
	// other status is still a check.
	if isBraveWebChallenge(page) {
		return nil, braveWebBlockedErr(req.Lang)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("%w: brave: %s", ErrRateLimited, resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{StatusCode: resp.StatusCode, Status: resp.Status, Provider: "brave-web"}
	}
	return parseBraveWeb(page, req.Count), nil
}

// isBraveWebChallenge reports whether a body is Brave's bot check rather than results.
func isBraveWebChallenge(body string) bool {
	for _, marker := range braveWebChallengeMarkers {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// braveWebBlockedErr is a refusal, worded with its way out. The API key is named because it is the
// one route to Brave this app can take that the check does not stand in front of.
func braveWebBlockedErr(lang string) error {
	return fmt.Errorf("%w: %s", ErrBlocked, text(lang,
		"Brave verlangt eine Bot-Prüfung (JavaScript) statt Suchergebnissen – im Browser lösen, "+
			"einen anderen Suchanbieter aktivieren oder den Brave-API-Key hinterlegen",
		"Brave served a bot check (JavaScript) instead of results — solve it in a browser, enable "+
			"another search provider, or add the Brave API key"))
}

// braveWebFreshness maps our freshness tokens onto the page's `tf` parameter.
func braveWebFreshness(freshness string) string {
	switch freshness {
	case "pd", "pw", "pm", "py":
		return freshness
	default:
		return ""
	}
}

// parseBraveWeb extracts results from the search page.
//
// The markup follows the front-end contract described at the top of this file; the parse is
// deliberately tolerant, because a title that is one element deeper costs a result while a missing
// anchor costs the whole item.
func parseBraveWeb(body string, limit int) []SearchResult {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil
	}
	out := []SearchResult{}
	doc.Find("div.snippet[data-type=web], div[data-type=web]").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		link := sel.Find("a").FilterFunction(func(_ int, a *goquery.Selection) bool {
			href, _ := a.Attr("href")
			return strings.HasPrefix(href, "http") && a.Find("div.title").Length() > 0
		}).First()
		if link.Length() == 0 {
			link = sel.Find("a[href^=http]").First()
		}
		href, _ := link.Attr("href")
		title := cleanText(sel.Find("div.title").First().Text())
		if title == "" {
			title = cleanText(link.Find("div.title").First().Text())
		}
		if title == "" {
			title = cleanText(link.Text())
		}
		if href == "" || title == "" {
			return true
		}
		snippet := cleanText(sel.Find(".snippet-content").First().Text())
		if snippet == "" {
			snippet = cleanText(sel.Find(".snippet-description").First().Text())
		}
		if snippet == "" {
			snippet = cleanText(sel.Find("div.content").First().Text())
		}
		out = append(out, SearchResult{
			Title:    title,
			URL:      normaliseURL(href),
			Snippet:  snippet,
			Provider: "brave-web",
		})
		if limit > 0 && len(out) >= limit {
			return false
		}
		return true
	})
	out = dedupeResults(out)
	if len(out) == 0 {
		return nil
	}
	return out
}
