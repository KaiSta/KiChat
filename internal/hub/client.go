// Package hub talks to the Hugging Face Hub for the model store: searching the
// catalogue, listing a repository's files with their sizes and digests, and fetching one
// of them resumably.
//
// Two rules shape it.
//
// The first is that the store is never a proxy. Every request goes from the app to the
// Hub directly, with the user's own token when there is one, and nothing here reports
// what was asked for.
//
// The second is that a vendor fact lives once. The API's shapes — the `gated` field that
// is a bool for one repository and a string for the next, the LFS block that carries the
// only sha256 a tree entry has, the cursor that arrives in a `Link` header — are decoded
// here and nowhere else. See documentation/STORE.md §5 and §7.
package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the Hub. It is a field rather than a constant in the URL builders
	// so a test can point the whole package at an httptest server, and so the download
	// tests never touch the network.
	DefaultBaseURL = "https://huggingface.co"

	// userAgent identifies this app, which the Hub asks programmatic clients to do.
	userAgent = "KiChat-model-store/1"

	defaultLimit = 20
	maxLimit     = 50
	// maxTreePages bounds the cursor walk. A repository with more than 50 000 files is not
	// a chat model, and a `Link` header that repeats itself must not become a loop.
	maxTreePages = 50
	// maxJSON caps one API response body. A 1 000-entry tree page is well under a
	// megabyte; this is a guard against a hostile or broken server, not a working figure.
	maxJSON = 32 << 20
	// retryWait caps how long one rate-limit retry may wait, so a `Retry-After: 3600`
	// cannot hold a status call open for an hour.
	retryWait = 30 * time.Second
	// fallbackRetryWait is what a 429 without a `Retry-After` waits. Retrying at once is
	// the behaviour a rate limiter is there to stop.
	fallbackRetryWait = 2 * time.Second
)

// Client is the Hub API as this app uses it.
type Client struct {
	baseURL string
	// mu guards token, which changes while the client is in use: the store's shelf and
	// its download queue share one client, and a token saved in the window has to reach
	// both without a second client.
	mu      sync.RWMutex
	token   string
	http    *http.Client
	timeout time.Duration
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL points the client at another server. Only tests use it.
func WithBaseURL(base string) Option {
	return func(c *Client) { c.baseURL = strings.TrimRight(base, "/") }
}

// WithToken sends an access token with every request.
//
// A token is optional: everything public works without one, and a gated or private
// repository is what it buys, along with a higher rate limit.
func WithToken(token string) Option {
	return func(c *Client) { c.token = strings.TrimSpace(token) }
}

// SetToken replaces the token of a client that is already in use, and an empty string
// removes it.
//
// Replacing it in place rather than building a second client is what keeps a token from
// reaching only half the store: the download queue holds this pointer, so a new client
// would leave every pending download without the token that was just saved.
func (c *Client) SetToken(token string) {
	c.mu.Lock()
	c.token = strings.TrimSpace(token)
	c.mu.Unlock()
}

// WithHTTPClient replaces the HTTP client, and with it the redirect policy below.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.http = h
		}
	}
}

// WithTimeout bounds one API call (search, tree). A download is not bounded: it is
// minutes to hours long by design, and its context is what stops it.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// NewClient builds a client with the app's own redirect rule.
//
// The rule exists because Go's is not strict enough for a download. `net/http` keeps the
// `Authorization` header across a redirect when the destination is on the same host,
// and a host is compared without its port — so our own test server, and a Hub that
// redirects a resolve to a same-named CDN endpoint on another port, would both carry the
// token onwards. A token that reaches a file host is a leak nobody sees, so the
// comparison here is scheme and host with the port, and the header is dropped the moment
// either differs.
func NewClient(opts ...Option) *Client {
	c := &Client{baseURL: DefaultBaseURL, timeout: 30 * time.Second}
	c.http = &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("hub: stopped after 10 redirects")
			}
			if len(via) == 0 {
				return nil
			}
			if !sameOrigin(req.URL, via[0].URL) {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// sameOrigin reports whether two URLs share a scheme and a host including the port.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

// sameOriginAs is sameOrigin for two addresses read from strings. It exists for the URLs
// this client does not build: a cursor in a `Link` header is the server's choice.
func sameOriginAs(rawURL, base string) bool {
	a, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	b, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return false
	}
	return sameOrigin(a, b)
}

// Gated reports whether a repository's files need its licence accepted, or a token,
// before they can be fetched.
//
// The Hub writes this field two ways in one response array — `false` for an open
// repository, and `"auto"` or `"manual"` for a gated one — so decoding it as a bool would
// fail the whole listing on the first gated row. That is the sort of shape a single
// vendor fact exists to absorb.
type Gated bool

// UnmarshalJSON accepts the field's two spellings.
func (g *Gated) UnmarshalJSON(data []byte) error {
	switch strings.TrimSpace(string(data)) {
	case "true":
		*g = true
	case "false", "null", "":
		*g = false
	default:
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("hub: gated is neither a bool nor a string: %w", err)
		}
		*g = s != ""
	}
	return nil
}

// Repo is one search result.
type Repo struct {
	ID           string    `json:"id"`
	Author       string    `json:"author"`
	Downloads    int       `json:"downloads"`
	Likes        int       `json:"likes"`
	LastModified time.Time `json:"lastModified"`
	Gated        Gated     `json:"gated"`
	Private      bool      `json:"private"`
	Tags         []string  `json:"tags"`
}

// NeedsAccess reports whether this repository cannot be fetched without a token.
func (r Repo) NeedsAccess() bool { return bool(r.Gated) || r.Private }

// File is one file in a repository, with what the tree API says about it.
//
// Digest is `sha256:<hex>` when the Hub reports one, which it does for LFS files (and
// therefore for every GGUF worth downloading). A small file stored as a plain git blob
// has only a git object id, which is not a content hash of the file, so it is left empty
// rather than mistaken for one. Empty means "not verifiable", never "unverified".
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Digest string `json:"digest,omitempty"`
}

// SearchOptions narrows a catalogue search.
type SearchOptions struct {
	Query  string
	Author string
	// Sort is a Hub sort key: downloads, likes, lastModified, createdAt, trendingScore.
	// Empty means downloads, which is the only one that answers "what people actually
	// run" rather than "what was published last".
	Sort  string
	Limit int
}

// apiContext bounds one API call. A download is not bounded this way: it is minutes to
// hours long by design, and its own context is what stops it.
func (c *Client) apiContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, c.timeout)
}

// Search lists GGUF repositories.
//
// The `filter=gguf` tag is not a preference: this store installs GGUF files, so a
// repository without one has nothing to offer, and searching the whole Hub would fill
// the list with safetensors checkpoints llama.cpp cannot load.
func (c *Client) Search(ctx context.Context, opt SearchOptions) ([]Repo, error) {
	limit := opt.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	sort := strings.TrimSpace(opt.Sort)
	if sort == "" {
		sort = "downloads"
	}
	// `full=true` is deliberately absent: it adds every file name of every repository to
	// the response, and this listing only needs the repository and its numbers.
	query := url.Values{}
	query.Set("filter", "gguf")
	query.Set("sort", sort)
	query.Set("direction", "-1")
	query.Set("limit", strconv.Itoa(limit))
	if q := strings.TrimSpace(opt.Query); q != "" {
		query.Set("search", q)
	}
	if a := strings.TrimSpace(opt.Author); a != "" {
		query.Set("author", a)
	}

	ctx, cancel := c.apiContext(ctx)
	defer cancel()
	resp, err := c.get(ctx, c.baseURL+"/api/models?"+query.Encode())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return nil, err
	}
	var repos []Repo
	if err := decodeJSON(resp.Body, &repos); err != nil {
		return nil, err
	}
	if repos == nil {
		// A JSON `null` is a report of nothing found, and every caller reads the length.
		repos = []Repo{}
	}
	return repos, nil
}

// treeEntry is one row of the tree API, as the Hub writes it.
type treeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		OID    string `json:"oid"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	} `json:"lfs"`
}

// file converts one entry, and reports whether it is a file at all.
//
// A tree page holds directories as well as files, and an LFS entry's `size` is the size
// of its *pointer* while `lfs.size` is the size of the object — so preferring the top
// level would report a 12 GB model as 130 bytes, and the store would then call it a
// download that fits in a megabyte.
func (e treeEntry) file() (File, bool) {
	if e.Type != "file" {
		return File{}, false
	}
	f := File{Path: e.Path, Size: e.Size}
	if e.LFS != nil {
		if e.LFS.Size > 0 {
			f.Size = e.LFS.Size
		}
		switch {
		case isSHA256Hex(e.LFS.SHA256):
			f.Digest = "sha256:" + strings.ToLower(e.LFS.SHA256)
		case isSHA256Hex(e.LFS.OID):
			// Xet-backed files are served from a different endpoint and may report the
			// hash under `oid` alone; it is still the object's sha256.
			f.Digest = "sha256:" + strings.ToLower(e.LFS.OID)
		}
	}
	return f, true
}

// Tree lists every file in a repository at one revision, following the cursor.
//
// The endpoint answers at most 1 000 entries per page and puts the next page's cursor in
// a `Link` header rather than in the body, so a repository with several thousand files
// would otherwise be listed as its first page and nothing would say so. Sizes and
// digests are read here; which of these files are GGUFs, and which of them are
// projectors, is the caller's business.
func (c *Client) Tree(ctx context.Context, repo, revision string) ([]File, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil, errors.New("hub: a repository is required")
	}
	revision = strings.TrimSpace(revision)
	if revision == "" {
		revision = "main"
	}
	ctx, cancel := c.apiContext(ctx)
	defer cancel()
	next := c.baseURL + "/api/models/" + repoPath(repo) + "/tree/" + url.PathEscape(revision) +
		"?recursive=true&limit=1000"

	files := []File{}
	for page := 0; next != ""; page++ {
		if page == maxTreePages {
			// A listing that stops at a limit without saying so is a short list the caller
			// reads as complete — the mistake `ModelFolderScan.Truncated` exists to avoid.
			return nil, fmt.Errorf("hub: %s has more than %d pages of files", repo, maxTreePages)
		}
		resp, err := c.get(ctx, next)
		if err != nil {
			return nil, err
		}
		if err := statusError(resp); err != nil {
			resp.Body.Close()
			return nil, err
		}
		var entries []treeEntry
		err = decodeJSON(io.LimitReader(resp.Body, maxJSON), &entries)
		follow := nextLink(resp.Header.Get("Link"))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if f, ok := e.file(); ok {
				files = append(files, f)
			}
		}
		if follow == "" {
			break
		}
		next, err = absolute(follow, c.baseURL)
		if err != nil {
			return nil, err
		}
		// A cursor is a position in the Hub's own listing, so a next page anywhere else is
		// not one — and `send` puts the user's token on every request this client makes.
		// The redirect rule drops that header on a foreign origin; a page here is refused
		// rather than fetched without it, because a listing that pages elsewhere is not the
		// Hub answering and half of it is not a listing.
		if !sameOriginAs(next, c.baseURL) {
			return nil, fmt.Errorf("hub: %s: the next page of the listing is on another host", repo)
		}
	}
	return files, nil
}

// ResolveURL is the address a file downloads from.
//
// Every segment is escaped, because a repository path can hold a space or a `#` and a
// raw one would silently truncate the URL. The repository's own slash stays, since it is
// two path segments by design.
func (c *Client) ResolveURL(repo, revision, path string) string {
	revision = strings.TrimSpace(revision)
	if revision == "" {
		revision = "main"
	}
	return c.baseURL + "/" + repoPath(repo) + "/resolve/" + url.PathEscape(revision) + "/" +
		escapePath(path)
}

// open starts one file request, resuming at offset when it is not zero.
//
// `ifRange` is the validator of the response the existing bytes came from. Sending it is
// what makes a resume safe: a file re-uploaded since then fails the validator and the
// server answers 200 with the whole body instead of splicing two versions together.
func (c *Client) open(ctx context.Context, rawURL string, offset int64, ifRange string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if ifRange != "" {
			req.Header.Set("If-Range", ifRange)
		}
	}
	return c.send(req)
}

// get is one GET with the client's headers and the shared rate-limit retry.
func (c *Client) get(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return c.send(req)
}

// send performs a request, retrying once when the Hub rate-limits it.
//
// The limits are counted in five-minute windows, and the resolver bucket — the one file
// downloads use — is the most generous of them. A single retry is deliberate: a store
// that retries in a loop against a 429 is how a client gets a longer ban, and the user
// pressing the button again is a better signal than a machine doing it.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", userAgent)
	c.mu.RLock()
	token := c.token
	c.mu.RUnlock()
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusTooManyRequests {
		return resp, nil
	}

	wait, named := parseRetryAfter(resp.Header.Get("Retry-After"))
	// The body has to be drained before the connection can be reused, and nothing in a
	// 429 page is worth reading. A failure here changes nothing about the retry.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if !named {
		wait = fallbackRetryWait
	}
	if wait > retryWait {
		wait = retryWait
	}
	if wait < 0 {
		wait = 0
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-timer.C:
	}

	retry := req.Clone(req.Context())
	retry.Header = req.Header.Clone()
	return c.http.Do(retry)
}

// statusError turns a non-2xx response into an error, or nil for a good one.
func statusError(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return newHTTPError(resp)
}

// HTTPError is the Hub's own refusal, kept apart from a transport failure because the
// answer differs: a 401 asks for a token, a 404 asks for another repository, and a
// timeout asks for another try.
type HTTPError struct {
	Status int
	URL    string
	Detail string
	// RetryAfter is what a 429 asked for, zero when it named nothing.
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("hub: %s answered %d", e.URL, e.Status)
	}
	return fmt.Sprintf("hub: %s answered %d: %s", e.URL, e.Status, e.Detail)
}

// NeedsAccess reports the one refusal a token fixes.
func (e *HTTPError) NeedsAccess() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

// Retryable reports whether asking again could work. A rate limit and a server fault are
// the two that can; a missing file and a refused licence are not.
func (e *HTTPError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= 500 ||
		e.Status == http.StatusRequestTimeout
}

// newHTTPError reads a short detail out of the body, and leaves the body open for the
// caller to close. Every caller closes it; the read is bounded so an error page cannot
// be a memory problem.
func newHTTPError(resp *http.Response) *HTTPError {
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
	retryAfter, _ := parseRetryAfter(resp.Header.Get("Retry-After"))
	return &HTTPError{
		Status:     resp.StatusCode,
		URL:        resp.Request.URL.Redacted(),
		Detail:     strings.TrimSpace(string(detail)),
		RetryAfter: retryAfter,
	}
}

func decodeJSON(r io.Reader, out any) error {
	if err := json.NewDecoder(r).Decode(out); err != nil {
		if errors.Is(err, io.EOF) {
			// An empty 200 is a broken answer, not an empty catalogue: reporting it as zero
			// results would show "no models found" for a server that said nothing at all.
			return errors.New("hub: the response had no body")
		}
		return fmt.Errorf("hub: decode response: %w", err)
	}
	return nil
}

// parseRetryAfter reads the header's two shapes: seconds, or an HTTP date. The second
// return says whether the header named anything at all, because `Retry-After: 0` (retry
// now) and a header that is absent call for different waits.
func parseRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if when, err := http.ParseTime(value); err == nil {
		return time.Until(when), true
	}
	return 0, false
}

// nextLink reads the cursor out of a `Link` header, and returns "" when there is none.
//
// The Hub writes `<https://…&cursor=abc>; rel="next"`, possibly beside other relations.
// It is walked by its angle brackets rather than split on commas, because a URL is allowed
// to contain one and splitting would cut it in half.
func nextLink(header string) string {
	for {
		open := strings.IndexByte(header, '<')
		if open < 0 {
			return ""
		}
		end := strings.IndexByte(header[open:], '>')
		if end < 0 {
			return ""
		}
		end += open
		href := header[open+1 : end]
		rest := header[end+1:]
		// This link's parameters run to the next link, or to the end.
		params := rest
		if next := strings.IndexByte(rest, '<'); next >= 0 {
			params = rest[:next]
		}
		if strings.Contains(params, `rel="next"`) {
			return href
		}
		header = rest
	}
}

// absolute resolves a possibly relative link against the base the client was given. A
// link it cannot read is an error rather than an end of listing: half a repository listed
// as the whole of one is how a model goes missing from a search.
func absolute(link, base string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return "", fmt.Errorf("hub: the next page's address %q: %w", link, err)
	}
	if parsed.IsAbs() {
		return parsed.String(), nil
	}
	root, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("hub: the base address %q: %w", base, err)
	}
	return root.ResolveReference(parsed).String(), nil
}

// repoPath escapes a repository's two segments and keeps the slash between them.
func repoPath(repo string) string {
	parts := strings.Split(strings.Trim(repo, "/"), "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// escapePath escapes a repository file path segment by segment, so its slashes survive.
func escapePath(path string) string {
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(path), "/"), "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}
