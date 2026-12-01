package research

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// startpageResultsPage is the measured shape of a results page (2026-12-01): `div.result`, the
// target in the first child anchor, the title in the h2, the description in `p.description`. Both
// paid shapes are in it: a Google ad redirect, and Startpage's own `/clev` redirect, which is what
// a live search returned as its first hit on 2026-12-01.
const startpageResultsPage = `<!doctype html><html><head><title>Startpage Search Results</title></head><body>
<div class="result css-1lr2kir-WGl">
  <div class="upper css-5dfb0l">
    <a href="https://go.dev/doc/database/cancel-operations" rel="noopener nofollow" data-testid="result-favicon"><div class="favicon"></div></a>
    <div class="wgl-title-link-container"><h2 data-testid="gl-title-link">Canceling in-progress operations - The Go Programming Language</h2></div>
  </div>
  <p class="description css-2pmifb">A Context is a standard Go data value that can report whether the overall operation it is part of has been canceled.</p>
</div>
<div class="result css-1lr2kir-WGl">
  <div class="upper">
    <a href="https://golangbot.com/context-timeout-cancellation/"><div class="favicon"></div></a>
    <div class="wgl-title-link-container"><h2>Golang Context - Cancellation, Timeout and Propagation</h2></div>
  </div>
  <p class="description">A context with a cancellation signal can be created using the WithCancel function.</p>
</div>
<div class="result css-1lr2kir-WGl">
  <div class="upper"><a href="https://www.google.com/aclk?sa=L&amp;adurl=x"><div class="favicon"></div></a>
    <div class="wgl-title-link-container"><h2>Sponsored placement</h2></div>
  </div>
  <p class="description">An advertisement.</p>
</div>
<div class="result css-1lr2kir-WGl">
  <div class="upper"><a href="https://www.startpage.com/clev?event=Sp_x9&amp;sc=gQhKyhqUu348&amp;payload=JTdCJTIycCUyMiUzQSUyMmglMjIlMkMlMjJocCUyMiUzQSUyMmF1eCUyMiU3RA%3D%3D"><div class="favicon"></div></a>
    <div class="wgl-title-link-container"><h2>Gesponserter Treffer</h2></div>
  </div>
  <p class="description">An advertisement behind Startpage's click redirect.</p>
</div>
</body></html>`

// newTestScrapePolicy is the policy with the waiting taken out: a test that had to sit through the
// real gap would take a minute to say nothing about the parse.
func newTestScrapePolicy(attempts int) *scrapePolicy {
	return &scrapePolicy{
		pacer:     newScrapePacer(0, 0),
		gate:      make(chan struct{}, 1),
		attempts:  attempts,
		retryBase: 0,
		budget:    5 * time.Second,
		jitter:    func(d time.Duration) time.Duration { return d },
	}
}

// TestStartpageParsesTheResultsPage pins the selectors against the measured markup, including the
// two things a generic `a` selector gets wrong: the target is the first child anchor rather than
// the title, and a paid placement is a redirect that is not a result.
func TestStartpageParsesTheResultsPage(t *testing.T) {
	results := parseStartpage(startpageResultsPage, 0)
	if len(results) != 2 {
		t.Fatalf("%d results, want 2 (the ad is not one): %+v", len(results), results)
	}
	first := results[0]
	if first.Title != "Canceling in-progress operations - The Go Programming Language" {
		t.Errorf("title = %q", first.Title)
	}
	if first.URL != "https://go.dev/doc/database/cancel-operations" {
		t.Errorf("url = %q", first.URL)
	}
	if !strings.Contains(first.Snippet, "standard Go data value") {
		t.Errorf("snippet = %q", first.Snippet)
	}
	if first.Provider != "startpage" {
		t.Errorf("provider = %q", first.Provider)
	}
	if first.Rank != 1 || results[1].Rank != 2 {
		t.Errorf("ranks = %d, %d", first.Rank, results[1].Rank)
	}
	for _, result := range results {
		if startpagePaidURL(result.URL) {
			t.Errorf("an ad survived as a result: %q", result.URL)
		}
	}
}

// TestStartpagePaidURLsAreRecognised pins both ad shapes and the near misses: an organic result is
// never dropped because a site happens to use a path like /clev on its own host.
func TestStartpagePaidURLsAreRecognised(t *testing.T) {
	paid := []string{
		"https://www.google.com/aclk?sa=L&adurl=x",
		"https://WWW.GOOGLE.COM/aclk?sa=L&adurl=x",
		"https://www.startpage.com/clev?event=Sp_x9&sc=gQhKyhqUu348&payload=JTdC",
		"https://startpage.com/clev?event=Sp_x9",
		"https://eu.startpage.com/clev?event=Sp_x9",
	}
	for _, href := range paid {
		if !startpagePaidURL(href) {
			t.Errorf("%q was not recognised as a paid placement", href)
		}
	}
	organic := []string{
		"https://www.startpage.com/privacy",
		"https://clev.example.com/clev?event=x",
		"https://example.com/clever/answer",
		"https://notstartpage.com/clev?event=x",
		"https://developers.google.com/web",
		"https://example.com/page?ref=www.google.com/aclk",
	}
	for _, href := range organic {
		if startpagePaidURL(href) {
			t.Errorf("%q was dropped as a paid placement", href)
		}
	}
}

// TestStartpageSearchPostsTheFormsOwnFields: the POST carries the site's own form fields, with the
// region pair, the one-based page cursor and the freshness letter the page expects.
func TestStartpageSearchPostsTheFormsOwnFields(t *testing.T) {
	var posted url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `<html><body><form id="search"><input name="sc" value="token-1"></form></body></html>`)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		posted = r.PostForm
		fmt.Fprint(w, startpageResultsPage)
	}))
	defer server.Close()

	provider := NewStartpageProvider(server.URL+"/", server.URL+"/sp/search")
	provider.policy = newTestScrapePolicy(1)

	outcome, err := provider.Search(context.Background(), SearchRequest{
		Query: "go context cancellation", Count: 8, Offset: 1, Country: "DE", SearchLang: "de", Freshness: "pd",
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(outcome) != 2 {
		t.Fatalf("%d results, want 2", len(outcome))
	}
	want := map[string]string{
		"query":     "go context cancellation",
		"cat":       "web",
		"t":         "device",
		"qadf":      "moderate",
		"language":  "german",
		"qsr":       "de_DE",
		"page":      "2",
		"with_date": "d",
		"sc":        "token-1",
	}
	for name, value := range want {
		if got := posted.Get(name); got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
}

// TestStartpageChallengeIsReportedAsABlock: the challenge page is HTTP 200 with no result nodes, so
// only its own marker tells it apart from a search that found nothing.
func TestStartpageChallengeIsReportedAsABlock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `<html><body><form id="search"><input name="sc" value="token-1"></form></body></html>`)
			return
		}
		fmt.Fprint(w, `<html><head><title>Startpage</title></head><body><script src="/spchal.js"></script></body></html>`)
	}))
	defer server.Close()

	provider := NewStartpageProvider(server.URL+"/", server.URL+"/sp/search")
	provider.policy = newTestScrapePolicy(1)

	_, err := provider.Search(context.Background(), SearchRequest{Query: "anything"})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v, want ErrBlocked", err)
	}
}

// TestStartpageBouncedFormRefetchesTheToken is the recovery a stale token needs: the POST is
// answered with a redirect rather than an error, so the session is dropped and the retry reads a
// fresh token from the homepage instead of repeating the request that was bounced.
func TestStartpageBouncedFormRefetchesTheToken(t *testing.T) {
	var (
		homeVisits int
		attempts   []string
	)
	// The host's current token is the one it hands out on the homepage. It starts at a value the
	// provider does not have, so the first POST is the stale one.
	issued := "token-server"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			homeVisits++
			issued = fmt.Sprintf("token-%d", homeVisits)
			fmt.Fprintf(w, `<html><body><form id="search"><input name="sc" value=%q></form></body></html>`, issued)
			return
		}
		_ = r.ParseForm()
		sc := r.PostForm.Get("sc")
		attempts = append(attempts, sc)
		if sc != issued {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		fmt.Fprint(w, startpageResultsPage)
	}))
	defer server.Close()

	provider := NewStartpageProvider(server.URL+"/", server.URL+"/sp/search")
	provider.policy = newTestScrapePolicy(2)
	// A session that starts with a token the host has already moved on from.
	provider.established = true
	provider.sc = "token-0"

	results, err := provider.Search(context.Background(), SearchRequest{Query: "go context"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("%d results, want 2", len(results))
	}
	if homeVisits != 1 {
		t.Errorf("homepage was read %d times, want exactly 1 on the retry", homeVisits)
	}
	if len(attempts) != 2 || attempts[1] != "token-1" {
		t.Errorf("attempts = %v, want the stale token then the fresh one", attempts)
	}
}
