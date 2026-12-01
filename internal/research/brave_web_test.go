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
)

// braveWebResultsPage follows the search page's front-end contract: `div[data-type=web]` items, the
// target in the anchor that wraps `div.title`, the text in the snippet content. It was written from
// that contract rather than captured, because Brave answered this machine with its bot check on
// 2026-12-01 — so this fixture pins the parse, not the site's current markup.
const braveWebResultsPage = `<!doctype html><html><head><title>python programming - Brave Search</title></head><body>
<div id="results">
  <div class="snippet" data-type="web">
    <a href="https://www.python.org/"><div class="title">Welcome to Python.org</div></a>
    <div class="snippet-content">The official home of the Python Programming Language.</div>
  </div>
  <div class="snippet" data-type="web">
    <a href="https://docs.python.org/3/tutorial/"><div class="title">The Python Tutorial</div></a>
    <div class="snippet-content">Python is an easy to learn, powerful programming language.</div>
  </div>
  <div class="snippet" data-type="news">
    <a href="https://example.com/news"><div class="title">A news item</div></a>
    <div class="snippet-content">Not a web result.</div>
  </div>
</div>
</body></html>`

// braveWebCheckPage is the check as this machine received it: HTTP 429 and a JavaScript
// verification page.
const braveWebCheckPage = `<!doctype html><html><head><title>Brave Search</title></head><body>
Verifying you're not a bot
Quick check before you continue searching.
Verify
Switch to traditional CAPTCHA
</body></html>`

// TestBraveWebParsesTheResultPage pins the selectors and that a non-web section is not a web result.
func TestBraveWebParsesTheResultPage(t *testing.T) {
	results := parseBraveWeb(braveWebResultsPage, 0)
	if len(results) != 2 {
		t.Fatalf("%d results, want 2 (the news section is not one): %+v", len(results), results)
	}
	if results[0].Title != "Welcome to Python.org" {
		t.Errorf("title = %q", results[0].Title)
	}
	if results[0].URL != "https://www.python.org/" {
		t.Errorf("url = %q", results[0].URL)
	}
	if !strings.Contains(results[0].Snippet, "official home") {
		t.Errorf("snippet = %q", results[0].Snippet)
	}
	if results[0].Provider != "brave-web" {
		t.Errorf("provider = %q", results[0].Provider)
	}
}

// TestBraveWebCheckIsReportedAsABlock: the refusal arrives as 429 with the check page. The page is
// what identifies it, so the classification does not depend on the status alone.
func TestBraveWebCheckIsReportedAsABlock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, braveWebCheckPage)
	}))
	defer server.Close()

	provider := NewBraveWebProvider(server.URL + "/search")
	provider.policy = newTestScrapePolicy(1)

	_, err := provider.Search(context.Background(), SearchRequest{Query: "python"})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v, want ErrBlocked", err)
	}
}

// TestBraveWebThrottleWithoutACheckIsRateLimited: a 429 that carries no check is a throttle, which
// is worth retrying and a different thing to report than a refusal.
func TestBraveWebThrottleWithoutACheckIsRateLimited(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, "slow down")
	}))
	defer server.Close()

	provider := NewBraveWebProvider(server.URL + "/search")
	provider.policy = newTestScrapePolicy(1)

	_, err := provider.Search(context.Background(), SearchRequest{Query: "python"})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
}

// TestBraveWebSendsItsRegionCookieAndPage: the region is a cookie on this page rather than a
// parameter, and the page cursor is the offset already answered.
func TestBraveWebSendsItsRegionCookieAndPage(t *testing.T) {
	var (
		query  url.Values
		cookie string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		cookie = r.Header.Get("Cookie")
		fmt.Fprint(w, braveWebResultsPage)
	}))
	defer server.Close()

	provider := NewBraveWebProvider(server.URL + "/search")
	provider.policy = newTestScrapePolicy(1)

	results, err := provider.Search(context.Background(), SearchRequest{
		Query: "python programming", Country: "DE", Offset: 2, Freshness: "pw",
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("%d results, want 2", len(results))
	}
	if got := query.Get("q"); got != "python programming" {
		t.Errorf("q = %q", got)
	}
	if got := query.Get("source"); got != "web" {
		t.Errorf("source = %q, want web", got)
	}
	if got := query.Get("offset"); got != "2" {
		t.Errorf("offset = %q, want 2", got)
	}
	if got := query.Get("tf"); got != "pw" {
		t.Errorf("tf = %q, want pw", got)
	}
	if !strings.Contains(cookie, "de=de") || !strings.Contains(cookie, "useLocation=0") {
		t.Errorf("Cookie = %q, want the region pair", cookie)
	}
}
