package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kichat/internal/hub"
)

// hubTestApp is an unlocked app whose download queue is empty.
//
// The passphrase creates the key on the first unlock, which is the path these tests
// take everywhere: the store has to be open, because the queue writes its rows through
// it, and the suite must never reach the real ~/.config/kichat or the real keyring.
func hubTestApp(t *testing.T) *App {
	t.Helper()
	a := databaseTestEnv(t)()
	if err := a.init(); err != nil {
		t.Fatalf("init: %v", err)
	}
	if err := a.UnlockDatabase("a passphrase long enough"); err != nil {
		t.Fatalf("UnlockDatabase: %v", err)
	}
	return a
}

// hubJSON is the answer as the window receives it: the assertions are on the marshalled
// JSON rather than on the Go slices, because a `len(x) == 0` check passes for a nil slice
// and the panel is what a null breaks.
func hubJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

// TestGetHubStatusSendsAnEmptyQueueNotNull is the state the store view opens in: no
// download has been asked for, and `status.downloads.map(...)` runs immediately.
func TestGetHubStatusSendsAnEmptyQueueNotNull(t *testing.T) {
	a := hubTestApp(t)

	status, err := a.GetHubStatus()
	if err != nil {
		t.Fatalf("GetHubStatus: %v", err)
	}
	if status.Downloads == nil {
		t.Fatal("downloads is a nil slice, which reaches the view as null")
	}
	body := hubJSON(t, status)
	if strings.Contains(body, `"downloads":null`) {
		t.Errorf("downloads arrived as null: %s", body)
	}
	if !strings.Contains(body, `"downloads":[]`) {
		t.Errorf("expected an empty array: %s", body)
	}
	// The view says where the models land, so it cannot name a folder the engine does
	// not use.
	if want := filepath.Join(a.dataDir, "models"); status.Dir != want {
		t.Errorf("dir = %q, want %q", status.Dir, want)
	}
}

// TestHubSearchSendsAnEmptyListNotNull pins the other empty answer, through the real
// client: the Hub reports "nothing found" as a JSON `null`, and a slice decoded from it
// is nil until the client builds it.
func TestHubSearchSendsAnEmptyListNotNull(t *testing.T) {
	a := hubTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("null"))
	}))
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	repos, err := a.HubSearch("nothing matches this", "", 0)
	if err != nil {
		t.Fatalf("HubSearch: %v", err)
	}
	if repos == nil {
		t.Fatal("repos is a nil slice, which reaches the view as null")
	}
	if body := hubJSON(t, repos); body != "[]" {
		t.Errorf("body = %s, want []", body)
	}
}

// TestHubSearchCarriesEveryFieldTheViewShows: the row is the window's whole knowledge of
// a repository, so the fields it draws are pinned — including a repository with no tags,
// which must be `[]` rather than null for the same reason as above.
func TestHubSearchCarriesEveryFieldTheViewShows(t *testing.T) {
	a := hubTestApp(t)
	answer := `[{"id":"org/repo","author":"org","downloads":1200,"likes":34,
		"lastModified":"2026-11-07T10:00:00.000Z","gated":"manual","private":false,"tags":[]},
		{"id":"org/private","author":"org","downloads":0,"likes":0,"gated":false,"private":true}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	repos, err := a.HubSearch("repo", "downloads", 10)
	if err != nil {
		t.Fatalf("HubSearch: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("got %d rows: %s", len(repos), hubJSON(t, repos))
	}
	first := repos[0]
	if first.ID != "org/repo" || first.Author != "org" || first.Downloads != 1200 || first.Likes != 34 {
		t.Errorf("row did not carry the Hub's numbers: %+v", first)
	}
	if first.LastModified != time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC).Unix() {
		t.Errorf("lastModified = %d, want unix seconds", first.LastModified)
	}
	// `"gated":"manual"` is one of the two spellings the field has; a gated repository
	// cannot be fetched without a token either way.
	if !first.Gated || !first.NeedsAccess {
		t.Errorf("a manually gated repository did not ask for access: %+v", first)
	}
	if first.Tags == nil {
		t.Error("tags is a nil slice, which reaches the view as null")
	}
	// A private repository is not gated in the API's spelling, and still needs a token.
	if repos[1].Gated || !repos[1].NeedsAccess {
		t.Errorf("a private repository was not reported as needing access: %+v", repos[1])
	}
}

// TestHubRepoFilesOffersModelsAndMarksProjectors: the tree holds every file of the
// repository, and the view must be offered the GGUFs only — with the projector rows
// marked, because llama.cpp loads one beside a model rather than on its own.
func TestHubRepoFilesOffersModelsAndMarksProjectors(t *testing.T) {
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tree := `[
		{"type":"file","path":"org/repo/Qwen3-8B-Q4_K_M.gguf","size":130,
		 "lfs":{"oid":"` + digest + `","size":5033000000}},
		{"type":"file","path":"org/repo/mmproj-Qwen3-8B-f16.gguf","size":900000000},
		{"type":"file","path":"org/repo/mmproject-7B-Q4_K_M.gguf","size":4000000000},
		{"type":"file","path":"org/repo/README.md","size":4200},
		{"type":"file","path":"org/repo/config.json","size":900},
		{"type":"directory","path":"org/repo/old"}
	]`
	a := hubTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(tree))
	}))
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	files, err := a.HubRepoFiles("org/repo", "main")
	if err != nil {
		t.Fatalf("HubRepoFiles: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("got %d files, want two models and the projector: %s", len(files), hubJSON(t, files))
	}
	model := files[0]
	if model.Name != "Qwen3-8B-Q4_K_M.gguf" || model.Projector {
		t.Errorf("first row = %+v, want the model", model)
	}
	// LFS size, not the pointer's 130 bytes: the figure beside the row is the download.
	if model.Size != 5033000000 {
		t.Errorf("size = %d, want the LFS object's size", model.Size)
	}
	if model.Digest != "sha256:"+digest {
		t.Errorf("digest = %q, want the LFS sha256", model.Digest)
	}
	if !files[1].Projector || files[1].Name != "mmproj-Qwen3-8B-f16.gguf" {
		t.Errorf("second row = %+v, want the projector", files[1])
	}
	// `mmproject` contains `mmproj` and is not one: llama.cpp spells the projector as a
	// token of its own, and a substring test here hid this model behind the projector
	// flag.
	if files[2].Projector || files[2].Name != "mmproject-7B-Q4_K_M.gguf" {
		t.Errorf("third row = %+v, want a model whose name merely contains mmproj", files[2])
	}
}

// TestHubRepoFilesSendsAnEmptyListNotNull: a repository with no GGUF in it is one the
// view lists as empty rather than crashing on.
func TestHubRepoFilesSendsAnEmptyListNotNull(t *testing.T) {
	a := hubTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"type":"file","path":"org/repo/README.md","size":10}]`))
	}))
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	files, err := a.HubRepoFiles("org/repo", "main")
	if err != nil {
		t.Fatalf("HubRepoFiles: %v", err)
	}
	if files == nil {
		t.Fatal("files is a nil slice, which reaches the view as null")
	}
	if body := hubJSON(t, files); body != "[]" {
		t.Errorf("body = %s, want []", body)
	}
}

// TestHubDownloadBindingsReachTheQueue walks the four buttons the view has: start, pause,
// resume, cancel. Two files are asked for against a server that holds the first one open,
// so the second stays queued and can be paused, resumed and cancelled without racing a
// transfer — and the first is released afterwards to prove the whole path still lands a
// verified file where the request said.
func TestHubDownloadBindingsReachTheQueue(t *testing.T) {
	a := hubTestApp(t)
	body := bytes.Repeat([]byte("h"), 1024)
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body[:len(body)/2])
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = w.Write(body[len(body)/2:])
	}))
	defer srv.Close()
	defer letGo()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	sum := sha256.Sum256(body)
	dir := t.TempDir()
	first, err := a.StartHubDownload(HubDownloadSpec{
		Repo: "org/repo", Path: "a.gguf", TargetDir: dir,
		Size: int64(len(body)), Digest: "sha256:" + hex.EncodeToString(sum[:]),
	})
	if err != nil {
		t.Fatalf("StartHubDownload: %v", err)
	}
	waitForHubState(t, a, first.ID, "downloading")

	second, err := a.StartHubDownload(HubDownloadSpec{Repo: "org/repo", Path: "b.gguf", TargetDir: dir})
	if err != nil {
		t.Fatalf("StartHubDownload: %v", err)
	}
	if state := hubState(mustHubStatus(t, a), second.ID); state != "queued" {
		t.Fatalf("state = %q, want queued behind the one download slot", state)
	}
	paused, err := a.PauseHubDownload(second.ID)
	if err != nil {
		t.Fatalf("PauseHubDownload: %v", err)
	}
	if paused.State != "paused" {
		t.Errorf("state = %q, want paused", paused.State)
	}
	resumed, err := a.ResumeHubDownload(second.ID)
	if err != nil {
		t.Fatalf("ResumeHubDownload: %v", err)
	}
	if resumed.State != "queued" {
		t.Errorf("state = %q, want queued", resumed.State)
	}
	cancelled, err := a.CancelHubDownload(second.ID)
	if err != nil {
		t.Fatalf("CancelHubDownload: %v", err)
	}
	if cancelled.State != "cancelled" {
		t.Errorf("state = %q, want cancelled — the row is gone by now", cancelled.State)
	}
	if _, found := hubRow(mustHubStatus(t, a), second.ID); found {
		t.Error("a cancelled download is still listed")
	}

	letGo()
	waitForHubState(t, a, first.ID, "done")
	got, err := os.ReadFile(filepath.Join(dir, "org", "repo", "a.gguf"))
	if err != nil {
		t.Fatalf("the download did not land: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("the file on disk is %d bytes, want %d", len(got), len(body))
	}
}

// mustHubStatus is GetHubStatus for the polling assertions, which have nothing to do with
// the error it can answer with: a failure there is the test's own setup.
func mustHubStatus(t *testing.T, a *App) HubStatus {
	t.Helper()
	status, err := a.GetHubStatus()
	if err != nil {
		t.Fatalf("GetHubStatus: %v", err)
	}
	return status
}

// waitForHubState polls until one row reports the state the test is waiting for. The
// states are the strings the view switches on, so they are written as strings here.
func waitForHubState(t *testing.T, a *App, id, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if hubState(mustHubStatus(t, a), id) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the queue never reached %q: %s", want, hubJSON(t, mustHubStatus(t, a)))
}

// hubRow finds one row, and reports whether it is still there at all.
func hubRow(status HubStatus, id string) (HubDownload, bool) {
	for _, row := range status.Downloads {
		if row.ID == id {
			return row, true
		}
	}
	return HubDownload{}, false
}

// hubState is "" for a row that is gone, which is how a cancel is asserted to have
// removed it rather than left it in a state of its own.
func hubState(status HubStatus, id string) string {
	row, _ := hubRow(status, id)
	return row.State
}
