package research

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// liveScraped opts a test into the real hosts. There is no key: these are pages, so the gate is
// KICHAT_LIVE alone.
func liveScraped(t *testing.T) {
	t.Helper()
	if os.Getenv("KICHAT_LIVE") != "1" {
		t.Skip("set KICHAT_LIVE=1 to run against the real hosts")
	}
}

// TestLiveStartpageSearch is what a fixture cannot say: that the Chrome identity still gets through
// the challenge, that the form fields are still accepted, and that the selectors match today's
// markup. It fails when the parse stops matching, and skips when the host is asking for a check.
func TestLiveStartpageSearch(t *testing.T) {
	liveScraped(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	provider := NewStartpageProvider("", "")
	results, err := provider.Search(ctx, SearchRequest{
		Query: "golang context cancellation", Count: 8, Country: "DE", SearchLang: "de", Lang: "en",
	})
	if errors.Is(err, ErrBlocked) {
		t.Skipf("Startpage served a bot check instead of results: %v", err)
	}
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) < 3 {
		t.Fatalf("%d results, want at least 3 — the markup may have changed", len(results))
	}
	for _, result := range results {
		if !strings.HasPrefix(result.URL, "http") {
			t.Errorf("result without a URL: %+v", result)
		}
		if result.Provider != "startpage" {
			t.Errorf("provider = %q, want startpage", result.Provider)
		}
	}
	t.Logf("first result: %s — %s", results[0].Title, results[0].URL)
}

// TestLiveBraveWebReportsWhatItGets answers the question a fixture cannot: does this address get
// results or the check? Measured on 2026-12-01, this machine got HTTP 429 and the JavaScript
// verification page for every request, from Chromium as well, so a refusal here is the host's
// answer and is reported as a skip rather than a failure.
func TestLiveBraveWebReportsWhatItGets(t *testing.T) {
	liveScraped(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	provider := NewBraveWebProvider("")
	results, err := provider.Search(ctx, SearchRequest{
		Query: "python programming", Count: 8, Country: "DE", SearchLang: "de", Lang: "en",
	})
	if errors.Is(err, ErrBlocked) {
		t.Skipf("Brave answered with its bot check: %v", err)
	}
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("no results and no error")
	}
	t.Logf("%d results, first: %s — %s", len(results), results[0].Title, results[0].URL)
}
