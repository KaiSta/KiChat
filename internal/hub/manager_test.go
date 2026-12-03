package hub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kichat/internal/store"
)

// --- the queue's memory ----------------------------------------------------

// memRows is the database, in a map. The queue's interface is what is under test, so a
// SQLite file would add a second thing that can fail without proving more.
type memRows struct {
	mu   sync.Mutex
	rows map[string]store.HubDownload
}

func newMemRows() *memRows { return &memRows{rows: map[string]store.HubDownload{}} }

func (r *memRows) SaveHubDownload(e store.HubDownload) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if prev, ok := r.rows[e.ID]; ok {
		// The real store keeps the original created_at on an update, which is the order
		// the queue drains in.
		e.CreatedAt = prev.CreatedAt
	} else if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	r.rows[e.ID] = e
	return nil
}

func (r *memRows) HubDownloads() ([]store.HubDownload, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.HubDownload, 0, len(r.rows))
	for _, row := range r.rows {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (r *memRows) DeleteHubDownload(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.rows, id)
	return nil
}

func (r *memRows) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.rows)
}

func (r *memRows) get(id string) (store.HubDownload, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row, ok := r.rows[id]
	return row, ok
}

// --- helpers ---------------------------------------------------------------

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func statusOf(m *Manager, id string) (Status, bool) {
	for _, s := range m.Statuses() {
		if s.ID == id {
			return s, true
		}
	}
	return Status{}, false
}

func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// resumeOffset reads the offset a resume asked for. It cannot fail the test from a
// handler goroutine, so a header it cannot read is simply 0 and the assertions in the
// test body are what notice.
func resumeOffset(header string) int64 {
	rest, found := strings.CutPrefix(header, "bytes=")
	if !found {
		return 0
	}
	first, _, found := strings.Cut(rest, "-")
	if !found {
		return 0
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil {
		return 0
	}
	return start
}

// --- the tests -------------------------------------------------------------

// TestADownloadLandsUnderItsOrgAndRepoAndDropsThePart: the whole point of the folder
// layout is that nothing downstream knows the file came from a store — so the test ends
// where the app's existing scan begins, with one `.gguf` and no `.part` beside it.
func TestADownloadLandsUnderItsOrgAndRepoAndDropsThePart(t *testing.T) {
	body := bytes.Repeat([]byte("k"), 4096)
	var mu sync.Mutex
	var agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if want := "/org/repo/resolve/main/model.gguf"; r.URL.Path != want {
			t.Errorf("path = %q, want %q", r.URL.Path, want)
		}
		mu.Lock()
		agent = r.Header.Get("User-Agent")
		mu.Unlock()
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	dir := t.TempDir()
	rows := newMemRows()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), rows)
	defer m.Close()

	st, err := m.Add(DownloadRequest{
		Repo: "org/repo", Path: "model.gguf", TargetDir: dir,
		Size: int64(len(body)), Digest: digestOf(body),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if st.ID != "org/repo:model.gguf" {
		t.Errorf("id = %q, want the repository and path", st.ID)
	}

	target := filepath.Join(dir, "org", "repo", "model.gguf")
	waitFor(t, "the model on disk", func() bool {
		_, err := os.Stat(target)
		return err == nil
	})
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read the target: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("the file is %d bytes, want the %d that were served", len(got), len(body))
	}
	if _, err := os.Stat(target + partSuffix); !os.IsNotExist(err) {
		t.Error("the part file survived the rename")
	}
	waitFor(t, "the queue to report done", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && s.State == StateDone
	})
	if rows.count() != 0 {
		t.Errorf("the database still holds %d rows, want none: a finished download is a file in the folder", rows.count())
	}
	mu.Lock()
	seenAgent := agent
	mu.Unlock()
	if !strings.Contains(seenAgent, "KiChat") {
		t.Errorf("User-Agent = %q, want it to name the app", seenAgent)
	}
}

// TestPausingKeepsTheBytesAndResumeAsksForTheRest is the feature's core: a 20 GB file is
// minutes of somebody's connection, and stopping it must not throw the bytes away. The
// resume has to ask for the rest **and** carry the validator the first response gave,
// because that is what makes a replaced file restart instead of being spliced.
func TestPausingKeepsTheBytesAndResumeAsksForTheRest(t *testing.T) {
	body := bytes.Repeat([]byte("0123456789"), 400) // 4 000 bytes
	const holdAt = 1200

	var mu sync.Mutex
	var ranges, ifRanges []string
	calls := 0
	release := make(chan struct{})
	var once sync.Once
	releaseNow := func() { once.Do(func() { close(release) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		ranges = append(ranges, r.Header.Get("Range"))
		ifRanges = append(ifRanges, r.Header.Get("If-Range"))
		mu.Unlock()

		w.Header().Set("ETag", `"v1"`)
		if n == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body[:holdAt])
			w.(http.Flusher).Flush()
			<-release
			_, _ = w.Write(body[holdAt:])
			return
		}
		start := resumeOffset(r.Header.Get("Range"))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(body)-1, len(body)))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)-int(start)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body[start:])
	}))
	defer srv.Close()
	defer releaseNow()

	dir := t.TempDir()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), newMemRows())
	defer m.Close()

	st, err := m.Add(DownloadRequest{
		Repo: "org/repo", Path: "model.gguf", TargetDir: dir,
		Size: int64(len(body)), Digest: digestOf(body),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	waitFor(t, "the first chunk to be written", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && s.Done >= holdAt
	})

	paused, err := m.Pause(st.ID)
	if err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if paused.State != StatePaused {
		t.Fatalf("state after pause = %q, want paused", paused.State)
	}
	if paused.Done != holdAt {
		t.Errorf("done after pause = %d, want the %d bytes already written", paused.Done, holdAt)
	}
	part := filepath.Join(dir, "org", "repo", "model.gguf"+partSuffix)
	if info, err := os.Stat(part); err != nil || info.Size() != holdAt {
		t.Fatalf("the part is %v bytes (%v), want %d kept", info, err, holdAt)
	}
	if _, err := os.Stat(filepath.Join(dir, "org", "repo", "model.gguf")); !os.IsNotExist(err) {
		t.Error("the final name exists before the download finished")
	}

	// Let the first response finish. Its write now has nowhere to go, which is the point:
	// the connection is what pausing closed.
	releaseNow()

	if _, err := m.Resume(st.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitFor(t, "the resumed download", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && s.State == StateDone
	})
	got, err := os.ReadFile(filepath.Join(dir, "org", "repo", "model.gguf"))
	if err != nil {
		t.Fatalf("read the target: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("the file is %d bytes, want the whole %d", len(got), len(body))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(ranges) < 2 {
		t.Fatalf("the server saw %d requests, want a resume after the pause", len(ranges))
	}
	if ranges[1] != fmt.Sprintf("bytes=%d-", holdAt) {
		t.Errorf("resume Range = %q, want bytes=%d-", ranges[1], holdAt)
	}
	if ifRanges[1] != `"v1"` {
		t.Errorf("resume If-Range = %q, want the validator the first response gave", ifRanges[1])
	}
}

// TestResumeStartsOverWhenTheFileChanged: `If-Range` is a question, and a server that
// answers 200 is saying the bytes on disk are another version. Appending to them would
// produce a file that hashes to nothing — and, worse, would delete a working model to
// install one nobody can load.
func TestResumeStartsOverWhenTheFileChanged(t *testing.T) {
	first := bytes.Repeat([]byte("old"), 1000)  // 3 000
	second := bytes.Repeat([]byte("new!"), 750) // 3 000, a different file of the same size
	const holdAt = 900

	var mu sync.Mutex
	var ifRanges []string
	calls := 0
	release := make(chan struct{})
	var once sync.Once
	releaseNow := func() { once.Do(func() { close(release) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		ifRanges = append(ifRanges, r.Header.Get("If-Range"))
		mu.Unlock()
		if n == 1 {
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(first)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(first[:holdAt])
			w.(http.Flusher).Flush()
			<-release
			_, _ = w.Write(first[holdAt:])
			return
		}
		// A re-uploaded file: the validator does not match, so the whole body is right.
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(second)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(second)
	}))
	defer srv.Close()
	defer releaseNow()

	dir := t.TempDir()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), newMemRows())
	defer m.Close()

	// No digest: this test is about which bytes end up on disk, and the first version's
	// digest would make the second fail verification — hiding the file it asks about.
	st, err := m.Add(DownloadRequest{
		Repo: "org/repo", Path: "model.gguf", TargetDir: dir,
		Size: int64(len(first)),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	waitFor(t, "the first chunk", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && s.Done >= holdAt
	})
	if _, err := m.Pause(st.ID); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	releaseNow()

	// Add is idempotent, so this returns the row that already exists — which is the
	// point: a re-listed repository does not queue a second download of the same path.
	if _, err := m.Add(DownloadRequest{
		Repo: "org/repo", Path: "model.gguf", TargetDir: dir,
		Size: int64(len(second)),
	}); err != nil {
		t.Fatalf("Add after a re-upload: %v", err)
	}
	if _, err := m.Resume(st.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitFor(t, "the download to finish", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && (s.State == StateDone || s.State == StateFailed)
	})

	mu.Lock()
	asked := append([]string{}, ifRanges...)
	mu.Unlock()
	if len(asked) < 2 || asked[1] != `"v1"` {
		t.Errorf("If-Range = %v, want the first response's validator on the resume", asked)
	}

	target := filepath.Join(dir, "org", "repo", "model.gguf")
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read the target: %v", err)
	}
	// The whole second file, not its tail appended to the old version's prefix.
	if !bytes.Equal(got, second) {
		t.Errorf("the file is %d bytes, want the whole %d-byte replacement", len(got), len(second))
	}
	if bytes.Contains(got, []byte("old")) {
		t.Errorf("the file still holds bytes of the replaced version: %q", got[:min(len(got), 32)])
	}
}

// TestADigestMismatchFailsAndDiscardsThePart: a verified file is the only thing this app
// may rename into place, and a mismatch means the bytes are not the ones that were asked
// for — keeping them would install a model under a name it does not match.
func TestADigestMismatchFailsAndDiscardsThePart(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 2048)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	dir := t.TempDir()
	rows := newMemRows()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), rows)
	defer m.Close()

	st, err := m.Add(DownloadRequest{
		Repo: "org/repo", Path: "model.gguf", TargetDir: dir,
		Size: int64(len(body)), Digest: digestOf([]byte("another file entirely")),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	waitFor(t, "the failure", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && s.State == StateFailed
	})
	s, _ := statusOf(m, st.ID)
	if !strings.Contains(s.Error, "does not match") {
		t.Errorf("error = %q, want it to name the digest mismatch", s.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "org", "repo", "model.gguf")); !os.IsNotExist(err) {
		t.Error("a file that failed verification was placed")
	}
	if _, err := os.Stat(filepath.Join(dir, "org", "repo", "model.gguf"+partSuffix)); !os.IsNotExist(err) {
		t.Error("the part of a failed verification was kept")
	}
	row, ok := rows.get(st.ID)
	if !ok || row.State != string(StateFailed) {
		t.Errorf("row = %+v, want a failed row kept for retry", row)
	}
}

// TestOneDownloadRunsAtATime: the queue exists so three 20 GB streams do not fight for
// one disk, and the second file must not have touched the network while the first runs.
func TestOneDownloadRunsAtATime(t *testing.T) {
	bodyA := bytes.Repeat([]byte("a"), 3000)
	bodyB := bytes.Repeat([]byte("b"), 3000)

	var mu sync.Mutex
	started := map[string]bool{}
	releaseA := make(chan struct{})
	var once sync.Once
	releaseNow := func() { once.Do(func() { close(releaseA) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		which := "b"
		body := bodyB
		if strings.HasSuffix(r.URL.Path, "a.gguf") {
			which, body = "a", bodyA
		}
		mu.Lock()
		started[which] = true
		mu.Unlock()
		if which == "a" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body[:1000])
			w.(http.Flusher).Flush()
			<-releaseA
			_, _ = w.Write(body[1000:])
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	defer releaseNow()

	dir := t.TempDir()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), newMemRows())
	defer m.Close()

	if _, err := m.Add(DownloadRequest{Repo: "org/repo", Path: "a.gguf", TargetDir: dir, Size: int64(len(bodyA)), Digest: digestOf(bodyA)}); err != nil {
		t.Fatalf("Add a: %v", err)
	}
	if _, err := m.Add(DownloadRequest{Repo: "org/repo", Path: "b.gguf", TargetDir: dir, Size: int64(len(bodyB)), Digest: digestOf(bodyB)}); err != nil {
		t.Fatalf("Add b: %v", err)
	}
	waitFor(t, "the first download to start", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return started["a"]
	})

	mu.Lock()
	bStarted := started["b"]
	mu.Unlock()
	if bStarted {
		t.Error("the second file was fetched while the first held the slot")
	}
	if s, ok := statusOf(m, "org/repo:b.gguf"); !ok || s.State != StateQueued {
		t.Errorf("b = %+v, want it queued behind the slot", s)
	}

	releaseNow()
	waitFor(t, "both downloads", func() bool {
		a, okA := statusOf(m, "org/repo:a.gguf")
		b, okB := statusOf(m, "org/repo:b.gguf")
		return okA && okB && a.State == StateDone && b.State == StateDone
	})
}

// TestCancellingDeletesThePartAndTheRow: pause is "not now" and cancel is "not at all",
// and only one of them may delete bytes the user waited for.
func TestCancellingDeletesThePartAndTheRow(t *testing.T) {
	body := bytes.Repeat([]byte("c"), 4000)
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	var once sync.Once
	releaseNow := func() { once.Do(func() { close(release) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body[:1200])
		w.(http.Flusher).Flush()
		<-release
		_, _ = w.Write(body[1200:])
	}))
	defer srv.Close()
	defer releaseNow()

	dir := t.TempDir()
	rows := newMemRows()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), rows)
	defer m.Close()

	st, err := m.Add(DownloadRequest{Repo: "org/repo", Path: "model.gguf", TargetDir: dir, Size: int64(len(body)), Digest: digestOf(body)})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	waitFor(t, "the first chunk", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && s.Done > 0
	})
	cancelled, err := m.Cancel(st.ID)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if cancelled.State != StateCancelled {
		t.Errorf("state = %q, want cancelled — it must not still read as downloading", cancelled.State)
	}
	releaseNow()

	if _, ok := statusOf(m, st.ID); ok {
		t.Error("the cancelled download is still in the queue")
	}
	if _, err := os.Stat(filepath.Join(dir, "org", "repo", "model.gguf"+partSuffix)); !os.IsNotExist(err) {
		t.Error("the part of a cancelled download was kept")
	}
	if rows.count() != 0 {
		t.Errorf("the database holds %d rows after a cancel, want none", rows.count())
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("the server saw %d requests, want one: a cancel fetches nothing more", calls)
	}
}

// TestAnUnfinishedDownloadComesBackPaused: quitting the app in the middle of 20 GB must
// be a shrug, not a restart from zero — and it must not silently start downloading when
// the app is opened again.
func TestAnUnfinishedDownloadComesBackPaused(t *testing.T) {
	body := bytes.Repeat([]byte("p"), 4000)
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	var once sync.Once
	releaseNow := func() { once.Do(func() { close(release) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("ETag", `"v1"`)
		if n == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body[:1200])
			w.(http.Flusher).Flush()
			<-release
			_, _ = w.Write(body[1200:])
			return
		}
		start := resumeOffset(r.Header.Get("Range"))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(body)-1, len(body)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body[start:])
	}))
	defer srv.Close()
	defer releaseNow()

	dir := t.TempDir()
	rows := newMemRows()
	client := NewClient(WithBaseURL(srv.URL))
	m := NewManager(client, rows)

	st, err := m.Add(DownloadRequest{Repo: "org/repo", Path: "model.gguf", TargetDir: dir, Size: int64(len(body)), Digest: digestOf(body)})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	waitFor(t, "the first chunk", func() bool {
		s, ok := statusOf(m, st.ID)
		return ok && s.Done > 0
	})
	// The app closing is not a pause the user pressed; it settles the same way.
	m.Close()
	releaseNow()

	row, ok := rows.get(st.ID)
	if !ok {
		t.Fatal("nothing was written to the queue for the next session")
	}
	if row.State != string(StatePaused) {
		t.Errorf("stored state = %q, want paused — a quit is not a failure", row.State)
	}
	if row.Done <= 0 || row.ETag != `"v1"` {
		t.Errorf("row = %+v, want the bytes done and the validator kept", row)
	}

	m2 := NewManager(client, rows)
	defer m2.Close()
	s, ok := statusOf(m2, st.ID)
	if !ok || s.State != StatePaused {
		t.Fatalf("after a restart: %+v, want the download paused", s)
	}
	if s.Done != row.Done {
		t.Errorf("done = %d after a restart, want the stored %d", s.Done, row.Done)
	}
	mu.Lock()
	seen := calls
	mu.Unlock()
	if seen != 1 {
		t.Errorf("the server saw %d requests at launch, want 1: opening the app does not resume", seen)
	}

	// And it does continue, from the bytes on disk.
	if _, err := m2.Resume(st.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	waitFor(t, "the resumed download", func() bool {
		s, ok := statusOf(m2, st.ID)
		return ok && s.State == StateDone
	})
	got, err := os.ReadFile(filepath.Join(dir, "org", "repo", "model.gguf"))
	if err != nil {
		t.Fatalf("read the target: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("the file is %d bytes, want the whole %d", len(got), len(body))
	}
}

// TestAddRefusesADigestItCannotCheck: the tree writes `sha256:<hex>` and nothing else, so
// an unrecognised digest is the caller's mistake. Treating it as "no digest" would switch
// verification off exactly where someone thought they had turned it on.
func TestAddRefusesADigestItCannotCheck(t *testing.T) {
	m := NewManager(NewClient(WithBaseURL("https://example.test")), nil)
	defer m.Close()
	_, err := m.Add(DownloadRequest{
		Repo: "org/repo", Path: "model.gguf", TargetDir: t.TempDir(),
		Digest: "md5:0123",
	})
	if err == nil || !strings.Contains(err.Error(), "not a sha256 digest") {
		t.Fatalf("error = %v, want a refusal naming the digest", err)
	}
	if len(m.Statuses()) != 0 {
		t.Error("a refused request was queued anyway")
	}
}

// TestAddAfterCloseIsRefused: a closed queue accepts nothing, rather than holding a row
// that can never run.
func TestAddAfterCloseIsRefused(t *testing.T) {
	m := NewManager(NewClient(WithBaseURL("https://example.test")), nil)
	m.Close()
	if _, err := m.Add(DownloadRequest{Repo: "org/repo", Path: "model.gguf", TargetDir: t.TempDir()}); err == nil {
		t.Fatal("a closed queue accepted a download")
	}
}

// TestAddingAChangedFileDownloadsItAgain: a finished row stands for the bytes it verified,
// not for the file's name. `main` moves, so a model re-uploaded upstream keeps its path and
// gets a new digest, and a caller naming a tag or a commit asks for other bytes at that
// same path. Returning the finished row there would tell the window that a file nobody
// fetched is ready — and the only way out would be Cancel first, which deletes the file
// the user already had.
func TestAddingAChangedFileDownloadsItAgain(t *testing.T) {
	first := bytes.Repeat([]byte("a"), 512)
	second := bytes.Repeat([]byte("b"), 640)
	third := bytes.Repeat([]byte("c"), 700)

	var mu sync.Mutex
	body := first
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		current := body
		mu.Unlock()
		w.Header().Set("Content-Length", strconv.Itoa(len(current)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(current)
	}))
	defer srv.Close()

	dir := t.TempDir()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), newMemRows())
	defer m.Close()
	file := filepath.Join(dir, "org", "repo", "model.gguf")

	add := func(req DownloadRequest) Status {
		t.Helper()
		st, err := m.Add(req)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		return st
	}
	waitForFile := func(want []byte) {
		t.Helper()
		waitFor(t, "the new bytes on disk", func() bool {
			got, err := os.ReadFile(file)
			return err == nil && bytes.Equal(got, want)
		})
		waitFor(t, "the download to finish", func() bool {
			s, ok := statusOf(m, DownloadID("org/repo", "model.gguf"))
			return ok && s.State == StateDone
		})
	}

	req := DownloadRequest{Repo: "org/repo", Path: "model.gguf", TargetDir: dir,
		Size: int64(len(first)), Digest: digestOf(first)}
	add(req)
	waitForFile(first)

	// The same revision, re-uploaded: same path, new digest.
	mu.Lock()
	body = second
	mu.Unlock()
	req.Size, req.Digest = int64(len(second)), digestOf(second)
	add(req)
	waitForFile(second)

	// Another revision: the same path again, with bytes this app has never had.
	mu.Lock()
	body = third
	mu.Unlock()
	req.Revision, req.Size, req.Digest = "v2", int64(len(third)), digestOf(third)
	add(req)
	waitForFile(third)

	// One row throughout: a re-download replaces what it found, it does not queue beside it.
	if got := len(m.Statuses()); got != 1 {
		t.Errorf("queue length = %d, want 1", got)
	}
}

// TestAddingTheSameFileTwiceDoesNotDownloadItTwice: a double click, a reopened overlay and
// a retried call all arrive as the same request, and the second must return the row that
// already exists.
func TestAddingTheSameFileTwiceDoesNotDownloadItTwice(t *testing.T) {
	body := bytes.Repeat([]byte("d"), 512)
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	dir := t.TempDir()
	m := NewManager(NewClient(WithBaseURL(srv.URL)), newMemRows())
	defer m.Close()

	req := DownloadRequest{Repo: "org/repo", Path: "model.gguf", TargetDir: dir, Size: int64(len(body)), Digest: digestOf(body)}
	first, err := m.Add(req)
	if err != nil {
		t.Fatalf("first Add: %v", err)
	}
	second, err := m.Add(req)
	if err != nil {
		t.Fatalf("second Add: %v", err)
	}
	if first.ID != second.ID {
		t.Errorf("ids %q and %q, want one row for one file", first.ID, second.ID)
	}
	waitFor(t, "the download", func() bool {
		s, ok := statusOf(m, first.ID)
		return ok && s.State == StateDone
	})
	if got := len(m.Statuses()); got != 1 {
		t.Errorf("queue length = %d, want 1", got)
	}
	mu.Lock()
	seen := calls
	mu.Unlock()
	if seen != 1 {
		t.Errorf("the server saw %d requests, want 1", seen)
	}
}
