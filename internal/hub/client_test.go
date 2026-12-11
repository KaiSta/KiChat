package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// TestSearchAsksForGGUFRepositoriesAndReadsBothGatedShapes: the store installs GGUF
// files, so a listing without that filter is a list of checkpoints nothing here can load.
// The `gated` field is a bool for one repository and a string for the next in the same
// array, and decoding it as a bool used to fail the whole listing on the first gated row.
func TestSearchAsksForGGUFRepositoriesAndReadsBothGatedShapes(t *testing.T) {
	var mu sync.Mutex
	var query url.Values
	var agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models" {
			t.Errorf("path = %q, want /api/models", r.URL.Path)
		}
		mu.Lock()
		query = r.URL.Query()
		agent = r.Header.Get("User-Agent")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"id":"Qwen/Qwen3.8-27B-GGUF","author":"Qwen","downloads":1200,"likes":9,
			 "lastModified":"2026-11-07T10:00:00.000Z","gated":false,"tags":["gguf","vision"]},
			{"id":"meta/Llama-GGUF","author":"meta","downloads":7,"gated":"manual"}
		]`)
	}))
	defer srv.Close()

	repos, err := NewClient(WithBaseURL(srv.URL)).Search(context.Background(), SearchOptions{Query: "qwen", Limit: 5})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("got %d repositories, want 2: %+v", len(repos), repos)
	}

	mu.Lock()
	got := query
	seenAgent := agent
	mu.Unlock()
	if got.Get("filter") != "gguf" {
		t.Errorf("filter = %q, want the gguf tag every installable file needs", got.Get("filter"))
	}
	if got.Get("search") != "qwen" || got.Get("sort") != "downloads" || got.Get("direction") != "-1" || got.Get("limit") != "5" {
		t.Errorf("query = %v, want the search, the downloads sort, its direction and the limit", got)
	}
	if !strings.Contains(seenAgent, "KiChat") {
		t.Errorf("User-Agent = %q, want it to name the app", seenAgent)
	}
	if repos[0].NeedsAccess() {
		t.Error("an open repository was read as gated")
	}
	if !repos[1].NeedsAccess() {
		t.Error(`"gated":"manual" was read as an open repository`)
	}
	if repos[0].Downloads != 1200 || repos[1].Likes != 0 {
		t.Errorf("downloads = %d, want 1200", repos[0].Downloads)
	}
}

// TestTreeFollowsTheCursorAndReadsTheLFSObjectSize: the tree answers 1 000 entries per
// page and puts the cursor in a `Link` header, so a repository with several thousand
// files is listed as its first page unless the header is followed. An LFS entry's own
// `size` is its pointer — 130 bytes for a 5 GB model — and only `lfs.size` is the object,
// which is the difference between a download that fits and one that does not.
func TestTreeFollowsTheCursorAndReadsTheLFSObjectSize(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	var mu sync.Mutex
	var pages []url.Values
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/org/repo/tree/main" {
			t.Errorf("path = %q, want the tree of org/repo at main", r.URL.Path)
		}
		mu.Lock()
		pages = append(pages, r.URL.Query())
		page := len(pages)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if page == 1 {
			// The Hub's next link repeats the query with a cursor, so it is followed as it
			// arrives rather than rebuilt from the first URL.
			w.Header().Set("Link", fmt.Sprintf(`<%s/api/models/org/repo/tree/main?recursive=true&limit=1000&cursor=next>; rel="next"`, srv.URL))
			fmt.Fprintf(w, `[
				{"type":"directory","path":"sub"},
				{"type":"file","path":"model.gguf","size":130,"lfs":{"oid":"%s","size":5368709120,"sha256":"%s"}},
				{"type":"file","path":"config.json","size":700}
			]`, sha, sha)
			return
		}
		fmt.Fprint(w, `[{"type":"file","path":"extra.gguf","size":42}]`)
	}))
	defer srv.Close()

	files, err := NewClient(WithBaseURL(srv.URL)).Tree(context.Background(), "org/repo", "main")
	if err != nil {
		t.Fatalf("tree: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("got %d files, want 3 (the directory is not a file): %+v", len(files), files)
	}
	if files[0].Path != "model.gguf" || files[0].Size != 5368709120 {
		t.Errorf("model.gguf = %+v, want the LFS object's 5 GiB rather than its pointer", files[0])
	}
	if files[0].Digest != "sha256:"+sha {
		t.Errorf("digest = %q, want the LFS sha256", files[0].Digest)
	}
	if files[1].Path != "config.json" || files[1].Digest != "" {
		t.Errorf("config.json = %+v, want no digest — a git blob id is not a content hash", files[1])
	}
	if files[2].Path != "extra.gguf" || files[2].Size != 42 {
		t.Errorf("the second page was not read: %+v", files[2])
	}
	for _, page := range pages {
		if page.Get("recursive") != "true" || page.Get("limit") != "1000" {
			t.Errorf("tree page = %v, want a recursive listing at the API's page size", page)
		}
	}
}

// TestResolveURLEscapesEverySegment: a repository path can hold a space or a `#`, and a
// raw one truncates the URL at the fragment.
func TestResolveURLEscapesEverySegment(t *testing.T) {
	c := NewClient(WithBaseURL("https://example.test/"))
	got := c.ResolveURL("org/repo", "main", "sub dir/x y#1.gguf")
	want := "https://example.test/org/repo/resolve/main/sub%20dir/x%20y%231.gguf"
	if got != want {
		t.Errorf("ResolveURL = %q, want %q", got, want)
	}
}

// TestTheTokenIsNotForwardedToAnotherOrigin: the resolve endpoint redirects to a file
// host, and Go keeps `Authorization` across a redirect to the same *hostname* even when
// the port differs — which is exactly what a CDN endpoint on another port looks like. A
// token that reaches a file host is a leak no error reports, so the client compares the
// whole origin itself.
func TestTheTokenIsNotForwardedToAnotherOrigin(t *testing.T) {
	var mu sync.Mutex
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		leaked = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[]`)
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/models", http.StatusFound)
	}))
	defer first.Close()

	c := NewClient(WithBaseURL(first.URL), WithToken("hf_secret"))
	if _, err := c.Search(context.Background(), SearchOptions{}); err != nil {
		t.Fatalf("search through the redirect: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if leaked != "" {
		t.Errorf("the token reached the other origin: %q", leaked)
	}
}

// TestARateLimitIsRetriedOnceAndThenReported: the Hub counts requests in five-minute
// windows, and one retry is the whole policy — a loop against a 429 is how a client gets
// a longer ban.
func TestARateLimitIsRetriedOnceAndThenReported(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	if _, err := NewClient(WithBaseURL(srv.URL)).Search(context.Background(), SearchOptions{}); err != nil {
		t.Fatalf("the first rate limit was not retried: %v", err)
	}
	mu.Lock()
	seen := calls
	mu.Unlock()
	if seen != 2 {
		t.Errorf("requests = %d, want 2 (one retry)", seen)
	}
}

// TestAMissingRepositoryIsAnHTTPErrorThatNamesTheStatus: a 404 is the answer the window
// turns into "not there" rather than a transport failure, and the two must not be
// confused — one is worth retrying and the other is not.
func TestAMissingRepositoryIsAnHTTPErrorThatNamesTheStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":"Repository not found"}`)
	}))
	defer srv.Close()

	_, err := NewClient(WithBaseURL(srv.URL)).Tree(context.Background(), "org/gone", "main")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error = %v, want an HTTPError", err)
	}
	if httpErr.Status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", httpErr.Status)
	}
	if httpErr.Retryable() || httpErr.NeedsAccess() {
		t.Error("a 404 was called retryable or a token problem")
	}
	if !strings.Contains(httpErr.Detail, "not found") {
		t.Errorf("detail = %q, want the server's sentence", httpErr.Detail)
	}
}

// TestAForeignCursorIsRefused pins the one address a token could leave the Hub through.
// `send` puts `Authorization` on every request the client makes, and a cursor arrives as a
// URL the server chose, so a next page on another host would carry the user's token there.
// The redirect rule drops the header on a foreign origin; here the page is refused instead.
func TestAForeignCursorIsRefused(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the token was sent to another host")
		}
		fmt.Fprint(w, `[{"type":"file","path":"elsewhere.gguf","size":10}]`)
	}))
	defer elsewhere.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", fmt.Sprintf(`<%s/api/models/org/repo/tree/main?cursor=next>; rel="next"`, elsewhere.URL))
		fmt.Fprint(w, `[{"type":"file","path":"model.gguf","size":10}]`)
	}))
	defer srv.Close()

	files, err := NewClient(WithBaseURL(srv.URL), WithToken("hf_secret")).
		Tree(context.Background(), "org/repo", "main")
	if err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("files = %v, err = %v, want the foreign cursor refused", files, err)
	}
}
