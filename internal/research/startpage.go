package research

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/PuerkitoBio/goquery"
)

// Startpage is scraped rather than called: it publishes no search API.
//
// Measured on 2026-12-01 over the same Chrome identity the DuckDuckGo provider presents, the form
// POST to /sp/search is answered with results — a homepage GET returned the search form and the
// POST twelve hits — where plain curl with a Chrome user agent was answered with the `spchal`
// challenge page. The identity is what gets through, not the user agent, so this provider reuses
// browserclient.go rather than net/http.
//
// Two details from that measurement shape the code below.
//
//   - **The `sc` token is optional.** A POST without it returned full results, including as the
//     first request of a cleared session; a token with one character changed, one truncated or
//     padded, or one issued to another session was answered with HTTP 200, a redirect to the
//     homepage and no results. It is a form-integrity token, not an authorisation: absence is
//     accepted, a wrong value is not, and a wrong value is not an error status. So the token is
//     fetched once per session and reused — not once per search, which is what the Python `ddgs`
//     package spends a second request on — and a bounce is recognised by the page it landed on.
//   - **The result markup is `div.result`**: the target is the first child anchor, the title its
//     `h2`, the description `p.description`, and the printed URL `.wgl-display-url`.
const (
	startpageHome   = "https://www.startpage.com/"
	startpageSearch = "https://www.startpage.com/sp/search"
	// startpageResultsTitle is the title of a page that really carries results. A POST that was
	// bounced back to the homepage has the homepage's title instead, which is what tells the two
	// apart when both are HTTP 200.
	startpageResultsTitle = "Startpage Search Results"
)

// StartpageProvider scrapes Startpage's HTML results.
type StartpageProvider struct {
	Home      string
	SearchURL string
	policy    *scrapePolicy
	client    *browserClient

	// sessionMu guards the token and whether the homepage was already fetched. Both are read on
	// the request goroutine and written on it; the mutex is there because a round of parallel tool
	// calls reaches this provider from several at once.
	sessionMu   sync.Mutex
	sc          string
	established bool
}

// NewStartpageProvider builds the provider. Endpoints are overridable for tests.
func NewStartpageProvider(home, search string) *StartpageProvider {
	if home == "" {
		home = startpageHome
	}
	if search == "" {
		search = startpageSearch
	}
	return &StartpageProvider{
		Home:      home,
		SearchURL: search,
		policy:    newScrapePolicy(),
		client:    newBrowserClient(chromeWindows),
	}
}

func (s *StartpageProvider) Name() string { return "startpage" }

// Available stays true during the pause: the provider is configured and usable, it is this client
// that the host has just refused. Reporting it as unconfigured would send the reader to a settings
// page with nothing to fix, so the pause is reported by the search itself, with the time left.
func (s *StartpageProvider) Available() bool   { return true }
func (s *StartpageProvider) RequiresKey() bool { return false }

// Search asks Startpage for one query under the shared scrape policy.
func (s *StartpageProvider) Search(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	return s.policy.run(ctx, req.Lang, "Startpage", func(ctx context.Context) ([]SearchResult, error) {
		return s.searchOnce(ctx, req)
	})
}

// searchOnce is one request: a page of results, a refusal, or an answer that was neither.
func (s *StartpageProvider) searchOnce(ctx context.Context, req SearchRequest) ([]SearchResult, error) {
	form := startpageForm(req)
	if sc := s.token(ctx, req.Lang); sc != "" {
		form.Set("sc", sc)
	}

	resp, err := s.client.postForm(ctx, s.SearchURL, form, req.SearchLang)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	// A stale token is answered with a redirect home rather than an error. The session is
	// forgotten, so the retry asks the homepage for a new one instead of repeating the same
	// request.
	if isRedirect(resp.StatusCode) {
		s.forgetSession()
		return nil, fmt.Errorf("startpage: %s to %s", resp.Status, resp.Header.Get("Location"))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{StatusCode: resp.StatusCode, Status: resp.Status, Provider: "startpage"}
	}

	page := string(body)
	if isStartpageChallenge(page) {
		s.forgetSession()
		return nil, startpageBlockedErr(req.Lang)
	}
	// The bounce a wrong token produces is HTTP 200 with the homepage, so the page itself is what
	// says whether this was an answer.
	if !strings.Contains(page, startpageResultsTitle) {
		s.forgetSession()
		return nil, errors.New(text(req.Lang,
			"startpage: die Antwort war keine Ergebnisseite",
			"startpage: the answer was not a results page"))
	}
	return parseStartpage(page, req.Count), nil
}

// token fetches the `sc` value once per session. A failure is not fatal: the measurements above
// say the field may be left out, so a homepage that cannot be read costs a token rather than the
// search.
func (s *StartpageProvider) token(ctx context.Context, lang string) string {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if s.established {
		return s.sc
	}
	s.established = true

	home, err := url.Parse(s.Home)
	if err != nil {
		return ""
	}
	resp, err := s.client.get(ctx, home, lang, nil)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return ""
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return ""
	}
	s.sc, _ = doc.Find("#search input[name=sc]").First().Attr("value")
	return s.sc
}

// forgetSession drops the token, so the next attempt re-reads the homepage.
func (s *StartpageProvider) forgetSession() {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	s.established = false
	s.sc = ""
}

// startpageForm is the form the site's own search box posts. The fields are the ones measured in
// its markup and in the Python package that scrapes the same page: `query`, `cat`, the device
// toggle `t`, the segment, the safe-search level `qadf`, and the interface and search languages.
func startpageForm(req SearchRequest) url.Values {
	form := url.Values{}
	form.Set("query", req.Query)
	form.Set("cat", "web")
	form.Set("t", "device")
	form.Set("segment", "startpage.udog")
	form.Set("abp", "1")
	form.Set("abd", "0")
	form.Set("abe", "0")
	form.Set("qadf", "moderate")
	form.Set("lui", "english")
	form.Set("language", startpageLanguage(req.SearchLang))
	// qsr is the region pair: the search language and the country in upper case (de_DE).
	if req.Country != "" {
		form.Set("qsr", strings.ToLower(defaultLang(req.SearchLang))+"_"+strings.ToUpper(req.Country))
	}
	// The page cursor is 1-based, while our offset counts pages already answered.
	if page := req.Offset + 1; page > 1 {
		form.Set("page", strconv.Itoa(page))
	}
	if date := startpageFreshness(req.Freshness); date != "" {
		form.Set("with_date", date)
	}
	return form
}

// startpageLanguage names a search language the way the form does. A language the form has no
// name for falls back to English rather than being sent as a code it would not recognise.
func startpageLanguage(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "de":
		return "german"
	case "zh":
		return "chinese"
	default:
		return "english"
	}
}

// startpageFreshness maps our freshness tokens onto the form's `with_date`: the same letters
// without the leading p.
func startpageFreshness(freshness string) string {
	switch freshness {
	case "pd":
		return "d"
	case "pw":
		return "w"
	case "pm":
		return "m"
	case "py":
		return "y"
	default:
		return ""
	}
}

// isStartpageChallenge reports whether a body is the challenge page rather than results. The
// measurement that named this marker: with the challenge cookies withheld, the same POST returned
// 22 KB carrying `spchal` and no result nodes.
func isStartpageChallenge(body string) bool {
	return strings.Contains(body, "spchal")
}

// startpageBlockedErr is a refusal, worded with its way out: "no results" would send the reader
// looking for a selector bug in a page that was never served.
func startpageBlockedErr(lang string) error {
	return fmt.Errorf("%w: %s", ErrBlocked, text(lang,
		"Startpage verlangt eine Bot-Prüfung statt Suchergebnissen – im Browser lösen oder einen "+
			"anderen Suchanbieter aktivieren; weitere Anfragen werden für einige Minuten übersprungen",
		"Startpage served a bot check instead of results — solve it in a browser, or enable another "+
			"search provider; further requests are skipped for a few minutes"))
}

// parseStartpage extracts results from the results page.
func parseStartpage(body string, limit int) []SearchResult {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return nil
	}
	out := []SearchResult{}
	doc.Find("div.result").EachWithBreak(func(_ int, sel *goquery.Selection) bool {
		// The target is the first child anchor — the one the favicon sits in; the title link
		// inside the heading carries no href of its own.
		href, _ := sel.ChildrenFiltered("a").First().Attr("href")
		if href == "" {
			href, _ = sel.Find("a[href^=http]").First().Attr("href")
		}
		href = absoluteStartpageURL(href)
		title := cleanText(sel.Find("h2").First().Text())
		if title == "" {
			title = cleanText(sel.ChildrenFiltered("a").First().Text())
		}
		// A paid placement is an advertisement's address rather than a page's: it is dropped
		// here, so it can never come back as a result or as a citation built from one.
		if href == "" || title == "" || startpagePaidURL(href) {
			return true
		}
		snippet := cleanText(sel.Find("p.description").First().Text())
		if snippet == "" {
			snippet = cleanText(sel.Find("p").First().Text())
		}
		out = append(out, SearchResult{
			Title:    title,
			URL:      normaliseURL(href),
			Snippet:  snippet,
			Provider: "startpage",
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

// startpagePaidURL reports whether a link is a paid placement rather than a destination. Two
// shapes are measured: Google's ad click redirect on `www.google.com`, and Startpage's own `/clev`
// redirect, which is what a sponsored hit carries — measured on 2026-12-01, the first hit of a live
// search pointed at `www.startpage.com/clev?event=…&sc=…&payload=…`. Both are dropped for the same
// reason: the address belongs to an advertisement, so it is neither a result nor a citation.
//
// The host is parsed rather than searched for inside the string: the substring test this replaces
// missed a capitalised host, and would have dropped a real page whose query happened to contain
// the words. `www.google.com` stays exact because the ad redirects arrive there while Google's own
// documentation on `developers.google.com` is a result like any other.
func startpagePaidURL(href string) bool {
	target, err := url.Parse(href)
	if err != nil || target.Host == "" {
		return false
	}
	host := strings.ToLower(target.Hostname())
	switch {
	case host == "www.google.com":
		return true
	case host == "startpage.com", strings.HasSuffix(host, ".startpage.com"):
		path := strings.ToLower(target.Path)
		return path == "/clev" || strings.HasPrefix(path, "/clev/")
	}
	return false
}

// absoluteStartpageURL resolves a link the page carries. The measured page hands back absolute
// addresses; a root-relative one is resolved against the site rather than dropped, because a
// layout that starts using them would otherwise empty every result.
func absoluteStartpageURL(href string) string {
	href = strings.TrimSpace(href)
	switch {
	case strings.HasPrefix(href, "//"):
		return "https:" + href
	case strings.HasPrefix(href, "/"):
		return "https://www.startpage.com" + href
	}
	return href
}
