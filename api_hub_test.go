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
	rt "kichat/internal/runtime"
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
	// The memory figures are the test's, not the host's: a machine with 32 GiB is stated
	// here so the shelf's verdicts are the same wherever the suite runs.
	a.systemMemory = func() int64 { return 32 * hub.GiB }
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
	// Installing the model brings its matching projector in the same click.
	if len(model.Files) != 2 || model.Files[0].Path != model.Path || model.Files[1].Path != "org/repo/mmproj-Qwen3-8B-f16.gguf" {
		t.Errorf("model.Files = %+v, want the model and its projector", model.Files)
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

// TestHubRepoFilesCarriesASharedTableAndProjector: a search row for an ISTA-DASLab
// quant carries the ngram table in place of its missing second shard, marked lazy, plus
// the projector; the row only reads Installed when every one of those files is on disk.
func TestHubRepoFilesCarriesASharedTableAndProjector(t *testing.T) {
	const repo = "ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF"
	tree := `[` +
		hubTree("Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf", 15_540_000_000) + `,` +
		hubTree("ngram/Qwen4-35B-A3B-ngram-BF16.gguf", 40_960_000_000) + `,` +
		hubTree("ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf", 21_760_000_000) + `,` +
		hubTree("mmproj-Qwen4-35B-A3B-BF16.gguf", 900_000_000) + `]`
	a := hubTestApp(t)
	srv := hubTreeServer(t, map[string]string{repo: tree})
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	files, err := a.HubRepoFiles(repo, "main")
	if err != nil {
		t.Fatalf("HubRepoFiles: %v", err)
	}
	var model HubFile
	for _, file := range files {
		if file.Name == "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf" {
			model = file
			break
		}
	}
	if model.Name == "" {
		t.Fatalf("model row missing: %s", hubJSON(t, files))
	}
	if len(model.Files) != 3 {
		t.Fatalf("model.Files = %+v, want model, shared table and projector", model.Files)
	}
	if model.Files[0].Path != model.Path || model.Files[0].Lazy {
		t.Errorf("first file = %+v, want the model itself", model.Files[0])
	}
	if model.Files[1].Path != "ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf" || !model.Files[1].Lazy {
		t.Errorf("table file = %+v, want the smaller Q8_0 table marked lazy", model.Files[1])
	}
	if model.Files[2].Path != "mmproj-Qwen4-35B-A3B-BF16.gguf" || model.Files[2].Lazy {
		t.Errorf("projector file = %+v, want it beside the model", model.Files[2])
	}
	if model.EngramDir != "" {
		t.Errorf("engramDir = %q with no folder set, want the store's own", model.EngramDir)
	}
	if model.Installed {
		t.Fatal("nothing is on disk yet, but the row says Installed")
	}

	dir := filepath.Join(a.dataDir, "models", repo)
	writeFixture(t, filepath.Join(dir, "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf"))
	writeFixture(t, filepath.Join(dir, "ngram", "Qwen4-35B-A3B-ngram-Q8_0.gguf"))
	files, err = a.HubRepoFiles(repo, "main")
	if err != nil {
		t.Fatalf("HubRepoFiles after weights and table: %v", err)
	}
	for _, file := range files {
		if file.Name != "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf" {
			continue
		}
		if file.Installed {
			t.Error("row says Installed without its projector")
		}
		if len(file.Files) != 3 || !file.Files[0].Installed || !file.Files[1].Installed || file.Files[2].Installed {
			t.Errorf("part installed flags = %+v, want weights and table true, projector false", file.Files)
		}
	}
	writeFixture(t, filepath.Join(dir, "mmproj-Qwen4-35B-A3B-BF16.gguf"))
	files, err = a.HubRepoFiles(repo, "main")
	if err != nil {
		t.Fatalf("HubRepoFiles after all files: %v", err)
	}
	for _, file := range files {
		if file.Name == "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf" && !file.Installed {
			t.Error("row with weights, table and projector on disk is not Installed")
		}
	}

	// A lazy table in the configured engram folder is still the model's installed
	// companion, and the row names that folder for the install target.
	engramRoot := t.TempDir()
	if err := os.Remove(filepath.Join(dir, "ngram", "Qwen4-35B-A3B-ngram-Q8_0.gguf")); err != nil {
		t.Fatalf("remove root table: %v", err)
	}
	engramTable := filepath.Join(engramRoot, repo, "ngram", "Qwen4-35B-A3B-ngram-Q8_0.gguf")
	writeFixture(t, engramTable)
	a.settingsMu.Lock()
	a.settings.Runtime.EngramDir = engramRoot
	a.settingsMu.Unlock()
	files, err = a.HubRepoFiles(repo, "main")
	if err != nil {
		t.Fatalf("HubRepoFiles with engram folder: %v", err)
	}
	for _, file := range files {
		switch file.Name {
		case "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf":
			if file.EngramDir != engramRoot || !file.Installed || len(file.Files) != 3 || !file.Files[1].Installed {
				t.Errorf("model row with engram table = %s, want Installed and lazy part installed", hubJSON(t, file))
			}
		case "Qwen4-35B-A3B-ngram-Q8_0.gguf":
			if file.EngramDir != engramRoot || len(file.Files) != 1 || !file.Files[0].Lazy || !file.Files[0].Installed {
				t.Errorf("table row with engram table = %s, want single installed lazy part and engramDir", hubJSON(t, file))
			}
		}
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

// hubTreeServer answers repository trees from a map, so a test can state the files a
// recommendation resolves against without a Hub. A repository missing from the map is a
// 404, which is how the client reports "this repository is not there".
func hubTreeServer(t *testing.T, trees map[string]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for repo, body := range trees {
			if strings.HasSuffix(r.URL.Path, "/api/models/"+repo+"/tree/main") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
				return
			}
		}
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	}))
}

// hubTree is one fixture file, as the tree API spells it.
func hubTree(path string, size int64) string {
	return `{"type":"file","path":"` + path + `","size":` + strconv.FormatInt(size, 10) + `}`
}

// TestHubRecommendationsWithoutAMeasurementAsksForARuntime is the first run: no launcher,
// no device memory, and therefore no tier. The view shows the prerequisite line and the
// tier list instead, which is why the answer still carries the tiers.
func TestHubRecommendationsWithoutAMeasurementAsksForARuntime(t *testing.T) {
	a := hubTestApp(t)

	shelf, err := a.HubRecommendations(0, 0)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if shelf.Measured {
		t.Error("an unmeasured machine got a measured shelf")
	}
	if shelf.MinVRAM != 0 {
		t.Errorf("minVram = %d, want 0 — an invented tier is worse than a question", shelf.MinVRAM)
	}
	if len(shelf.Tiers) == 0 {
		t.Error("no tiers to offer: \"Show all tiers\" would draw nothing")
	}
	if body := hubJSON(t, shelf); !strings.Contains(body, `"groups":[]`) {
		t.Errorf("groups is not an empty list: %s", body)
	}
	if body := hubJSON(t, shelf); !strings.Contains(body, `"tiers":[`) {
		t.Errorf("tiers is null: %s", body)
	}
}

// TestHubRecommendationsSplitsTheMixtureTier: a mixture larger than the card is its own
// group, placed as experts in system RAM — not as a dense model that does not fit.
// mixtureApp is the app the mixture-grouping and Muse tests resolve against: one tree server
// holding the rows of the 12, 16, 20 and 24 GiB tiers, so each test states a card size and a
// conclusion instead of a fixture.
func mixtureApp(t *testing.T) *App {
	t.Helper()
	a := hubTestApp(t)
	srv := hubTreeServer(t, map[string]string{
		"ornith-ai/Ornith-1.5-9B-GGUF": `[` +
			hubTree("Ornith-1.5-9B-Q8_0.gguf", 9_790_000_000) + `,` +
			hubTree("mmproj-Ornith-1.5-9B-BF16.gguf", 920_000_000) + `]`,
		"unsloth/Qwen3.6-35B-A3B-GGUF": `[` +
			hubTree("Qwen3.6-35B-A3B-UD-Q4_K_M.gguf", 22_130_000_000) + `,` +
			hubTree("mmproj-BF16.gguf", 900_000_000) + `]`,
		"ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF": `[` +
			hubTree("Qwen3.8-27B-GSQ-RCO-IQ3_S.gguf", 11_770_000_000) + `,` +
			hubTree("mmproj-Qwen3.8-27B-BF16.gguf", 930_000_000) + `]`,
		"ggml-org/gpt-oss-20b-GGUF": `[` + hubTree("gpt-oss-20b-MXFP4.gguf", 12_110_000_000) + `]`,
		"unsloth/Inkling-2-Mini-GGUF": `[` +
			hubTree("Inkling-2-Mini-UD-Q4_K_M.gguf", 16_610_544_608) + `,` +
			hubTree("mmproj-F16.gguf", 639_348_160) + `]`,
		"ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF": `[` +
			hubTree("Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf", 15_540_000_000) + `,` +
			hubTree("ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf", 21_760_000_000) + `,` +
			hubTree("mmproj-Qwen4-35B-A3B-BF16.gguf", 900_000_000) + `]`,
		"unsloth/Qwen3.8-27B-GGUF": `[` +
			hubTree("Qwen3.8-27B-UD-Q4_K_M.gguf", 16_560_000_000) + `,` +
			hubTree("Qwen3.8-27B-Q8_0.gguf", 29_050_000_000) + `,` +
			hubTree("mmproj-Qwen3.8-27B-BF16.gguf", 930_000_000) + `]`,
		"meta-models/Muse-Glimmer-1.5-30B-GGUF": `[` +
			hubTree("Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf", 15_686_273_440) + `,` +
			hubTree("dflash-Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf", 1_883_980_192) + `,` +
			hubTree("mmproj-Muse-Glimmer-1.5-30B-INT4.gguf", 1_664_293_760) + `]`,
		"unsloth/Muse-Glimmer-1.5-30B-GGUF": `[` +
			hubTree("Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", 15_686_273_120) + `,` +
			hubTree("dflash-Muse-Glimmer-1.5-30B-Q4_K_M.gguf", 1_883_987_232) + `,` +
			hubTree("mmproj-Muse-Glimmer-1.5-30B-Q4_K_M.gguf", 1_664_293_824) + `]`,
	})
	t.Cleanup(srv.Close)
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))
	return a
}

func TestHubRecommendationsSplitsTheMixtureTier(t *testing.T) {
	a := mixtureApp(t)
	const moSize = int64(22_130_000_000)

	shelf, err := a.HubRecommendations(12*hub.GiB, 12*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if !shelf.Measured || shelf.MinVRAM != 12 {
		t.Fatalf("shelf = %+v, want the measured 12 GiB tier", shelf)
	}
	if len(shelf.Groups) != 2 {
		t.Fatalf("got %d groups: %s", len(shelf.Groups), hubJSON(t, shelf))
	}
	dense, mixture := shelf.Groups[0], shelf.Groups[1]
	if dense.Kind != "dense" || len(dense.Rows) != 1 || dense.Rows[0].ID != "ornith-9b-q8" {
		t.Fatalf("first group = %s, want the dense Ornith pick", hubJSON(t, dense))
	}
	if dense.Rows[0].Placement != "fits" {
		t.Errorf("9.8 GB on a 12 GiB card is %q, want fits", dense.Rows[0].Placement)
	}
	if dense.Rows[0].ProjectorPath == "" {
		t.Error("a vision pick arrived without its projector")
	}
	if mixture.Kind != "mixture" || len(mixture.Rows) != 1 {
		t.Fatalf("second group = %s, want the mixture tier", hubJSON(t, mixture))
	}
	mo := mixture.Rows[0]
	if mo.ID != "qwen36-35b-a3b" {
		t.Errorf("mixture row = %q", mo.ID)
	}
	if mo.Placement != "experts-ram" {
		t.Errorf("placement = %q, want experts-ram: 22 GB of experts on a 12 GiB card still runs here", mo.Placement)
	}
	if want := 12*hub.GiB - hub.VRAMMargin - hub.KVReserve; mo.OnCardBytes != want {
		t.Errorf("onCard = %d, want the weights that stay with the context room, %d", mo.OnCardBytes, want)
	}
	// The split covers the projector the row installs beside the model.
	if mo.OnCardBytes+mo.InRamBytes != moSize+900_000_000 {
		t.Errorf("split %d+%d != the model and its projector, %d bytes", mo.OnCardBytes, mo.InRamBytes, moSize+900_000_000)
	}
	if mo.Size != moSize {
		t.Errorf("size = %d, want the tree's %d", mo.Size, moSize)
	}
	if mo.Needs == nil || mo.ProjectorPath == "" {
		t.Errorf("mixture row lost its projector: %s", hubJSON(t, mo))
	}
}

// TestHubRecommendationsCarriesTheMixtureUpToSixteen: the 22 GB A3B is offered to the
// 16 GiB card as well, in its own group and with the number that has to leave the card —
// the case the shelf exists for is not one tier wide.
func TestHubRecommendationsCarriesTheMixtureUpToSixteen(t *testing.T) {
	a := mixtureApp(t)
	const moSize = int64(22_130_000_000)

	shelf, err := a.HubRecommendations(16*hub.GiB, 16*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if shelf.MinVRAM != 16 {
		t.Fatalf("minVram = %d, want the 16 GiB tier", shelf.MinVRAM)
	}
	if len(shelf.Groups) != 2 {
		t.Fatalf("got %d groups: %s", len(shelf.Groups), hubJSON(t, shelf))
	}
	dense, mixture := shelf.Groups[0], shelf.Groups[1]
	if dense.Kind != "dense" || len(dense.Rows) != 2 {
		t.Fatalf("first group = %s, want the tier's two dense picks", hubJSON(t, dense))
	}
	if mixture.Kind != "mixture" || len(mixture.Rows) != 3 {
		t.Fatalf("second group = %s, want the carried A3B, the 16 GiB Inkling and the shared-table Qwen4", hubJSON(t, mixture))
	}
	gsq := shelfPick(t, shelf, "qwen4-35b-a3b-gsq")
	if gsq.Placement != "experts-ram" || gsq.LazyBytes != 21_760_000_000 || len(gsq.Files) != 2 || !gsq.Files[1].Lazy {
		t.Errorf("shared-table Qwen4 = %s, want lazy Q8_0 table and experts-ram placement", hubJSON(t, gsq))
	}
	mo := shelfPick(t, shelf, "qwen36-35b-a3b")
	if mo.Placement != "experts-ram" {
		t.Errorf("placement = %q, want experts-ram on a 16 GiB card too", mo.Placement)
	}
	if want := 16*hub.GiB - hub.VRAMMargin - hub.KVReserve; mo.OnCardBytes != want {
		t.Errorf("onCard = %d, want the weights that stay with the context room, %d", mo.OnCardBytes, want)
	}
	if mo.InRamBytes <= 0 || mo.OnCardBytes+mo.InRamBytes != moSize+900_000_000 {
		t.Errorf("carried row split %d+%d, want the model and its projector, %d, with a real in-RAM figure", mo.OnCardBytes, mo.InRamBytes, moSize+900_000_000)
	}

	// A 26.4B mixture is what a 16 GB card is for, but its weights may not fill the card:
	// attention and the KV cache stay there, so 2 GiB of the usable figure is kept back and
	// the rest of the model — 3.29 GB — is what has to go to system RAM.
	ink := shelfPick(t, shelf, "inkling-2-mini-16")
	if ink.Placement != "experts-ram" {
		t.Errorf("placement = %q, want experts-ram: 17.25 GB cannot share 16 GiB with a window", ink.Placement)
	}
	if want := 16*hub.GiB - hub.VRAMMargin - hub.KVReserve; ink.OnCardBytes != want {
		t.Errorf("onCard = %d, want the usable card memory less the context room %d", ink.OnCardBytes, want)
	}
	if gap := 16*hub.GiB - ink.OnCardBytes; gap < hub.VRAMMargin+hub.KVReserve {
		t.Errorf("the card keeps %d bytes free, want the margin and a 32K window, %d", gap, hub.VRAMMargin+hub.KVReserve)
	}
	if want := int64(17_249_892_768) - (16*hub.GiB - hub.VRAMMargin - hub.KVReserve); ink.InRamBytes != want {
		t.Errorf("inRAM = %d, want the 3.29 GB that has to leave for that room, %d", ink.InRamBytes, want)
	}
}

// TestHubRecommendationsShowsMuseGlimmerTextOnlyAtTwenty: a 20 GiB card gets the
// text-only Unsloth row and not the 24 GiB official row, with no projector downloaded but
// with the DFlash drafter its row needs.
func TestHubRecommendationsShowsMuseGlimmerTextOnlyAtTwenty(t *testing.T) {
	a := mixtureApp(t)
	shelf, err := a.HubRecommendations(20*hub.GiB, 20*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if !shelf.Measured || shelf.MinVRAM != 20 {
		t.Fatalf("shelf = %+v, want the measured 20 GiB tier", shelf)
	}
	muse := shelfPick(t, shelf, "muse-glimmer-1.5-30b-20")
	if muse.Path != "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf" {
		t.Errorf("Muse path = %q, want Unsloth's text model", muse.Path)
	}
	if muse.ProjectorPath != "" || muse.ProjectorName != "" || muse.ProjectorSize != 0 {
		t.Errorf("Muse pick = %s, want no projector", hubJSON(t, muse))
	}
	if muse.DrafterPath != "dflash-Muse-Glimmer-1.5-30B-Q4_K_M.gguf" || muse.DrafterSize != 1_883_987_232 {
		t.Errorf("Muse pick = %s, want the matching DFlash drafter", hubJSON(t, muse))
	}
	if muse.Needs == nil || len(muse.Needs) != 1 || muse.Needs[0] != hub.NeedDrafter {
		t.Errorf("Muse needs = %#v, want only the drafter", muse.Needs)
	}
	if muse.Placement != "fits" || muse.Size != 15_686_273_120 || muse.OnCardBytes != 15_686_273_120+1_883_987_232 || muse.InRamBytes != 0 {
		t.Errorf("Muse placement = %s, want the text model and drafter fitting the card with no projector", hubJSON(t, muse))
	}
	if muse.Why != "hub.why.glimmerText" {
		t.Errorf("Muse why = %q, want hub.why.glimmerText", muse.Why)
	}
	for _, row := range shelf.Groups[0].Rows {
		if row.ID == "muse-glimmer-1.5-30b" {
			t.Error("the 24 GiB official Muse row appeared on the 20 GiB shelf")
		}
	}
}

// TestHubRecommendationsDropsACarriedMixtureOnceItFits: the mixture group is a heading
// about system RAM, so a row the card holds *with* its context window is dropped rather
// than carried up as an overflow. A card that holds it only by leaving no room for the
// window still carries it, with the residue stated.
func TestHubRecommendationsDropsACarriedMixtureOnceItFits(t *testing.T) {
	a := mixtureApp(t)

	// 24 GiB holds the A3B's 22 GB of weights and projector but not beside a 2 GiB window:
	// 0.48 GB of experts still has to leave, so the row is carried with that figure.
	shelf, err := a.HubRecommendations(24*hub.GiB, 24*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if len(shelf.Groups) != 2 || shelf.Groups[0].Kind != "dense" || shelf.Groups[1].Kind != "mixture" {
		t.Fatalf("groups = %s, want the tier's picks and the residue of the A3B", hubJSON(t, shelf))
	}
	var ids []string
	for _, row := range shelf.Groups[0].Rows {
		ids = append(ids, row.ID)
	}
	if got, want := strings.Join(ids, ","), "qwen38-27b,inkling-2-mini,muse-glimmer-1.5-30b"; got != want {
		t.Fatalf("dense rows = %q, want the tier's own three picks (want %q)", got, want)
	}
	muse := shelfPick(t, shelf, "muse-glimmer-1.5-30b")
	if muse.Path != "Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf" || muse.ProjectorPath != "mmproj-Muse-Glimmer-1.5-30B-INT4.gguf" {
		t.Errorf("Muse pick = %s, want Meta's model and projector", hubJSON(t, muse))
	}
	if muse.DrafterPath != "dflash-Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf" || muse.DrafterSize != 1_883_980_192 {
		t.Errorf("Muse pick = %s, want Meta's DFlash drafter", hubJSON(t, muse))
	}
	if muse.Placement != "fits" || muse.Size != 15_686_273_440 || muse.OnCardBytes != 15_686_273_440+1_664_293_760+1_883_980_192 {
		t.Errorf("Muse placement = %s, want fits with model, projector and drafter on the card", hubJSON(t, muse))
	}
	if muse.Why != "hub.why.glimmer" {
		t.Errorf("Muse why = %q, want hub.why.glimmer", muse.Why)
	}
	mo := shelfPick(t, shelf, "qwen36-35b-a3b")
	if want := int64(23_030_000_000) - (24*hub.GiB - hub.VRAMMargin - hub.KVReserve); mo.Placement != "experts-ram" || mo.InRamBytes != want {
		t.Errorf("carried A3B = %q with %d bytes in RAM, want experts-ram with the %d the window will not leave it", mo.Placement, mo.InRamBytes, want)
	}

	// 48 GiB holds every mixture with room for the window, so none is carried: a group of
	// rows with nothing in system RAM would be a heading that lies.
	wide, err := a.HubRecommendations(48*hub.GiB, 48*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if len(wide.Groups) != 1 || wide.Groups[0].Kind != "dense" {
		t.Fatalf("groups = %s, want the tier's own pick and no system-RAM heading", hubJSON(t, wide))
	}
	if rows := wide.Groups[0].Rows; len(rows) != 1 || rows[0].ID != "qwen38-27b-q8" {
		t.Fatalf("48 GiB rows = %s, want only the Q8 pick", hubJSON(t, wide))
	}
}

// TestHubRecommendationsWarnsWhenTheSpillExceedsTheMachinesMemory: the split does not move
// — the card holds what it holds — but a row whose spill is larger than the machine's
// memory says so, and the same row on a bigger machine does not.
func TestHubRecommendationsWarnsWhenTheSpillExceedsTheMachinesMemory(t *testing.T) {
	a := mixtureApp(t)
	const moSize = int64(22_130_000_000)

	a.systemMemory = func() int64 { return 8 * hub.GiB }
	shelf, err := a.HubRecommendations(12*hub.GiB, 12*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if shelf.SystemRamBytes != 8*hub.GiB {
		t.Errorf("systemRamBytes = %d, want the machine's %d", shelf.SystemRamBytes, 8*hub.GiB)
	}
	mo := shelfPick(t, shelf, "qwen36-35b-a3b")
	if !mo.OverRam {
		t.Errorf("a 13.4 GB spill on an 8 GiB machine is not flagged: %s", hubJSON(t, mo))
	}
	// The figures stay the card's: the warning is a verdict, not a smaller split.
	if want := 12*hub.GiB - hub.VRAMMargin - hub.KVReserve; mo.OnCardBytes != want {
		t.Errorf("onCard = %d, want %d", mo.OnCardBytes, want)
	}
	if mo.OnCardBytes+mo.InRamBytes != moSize+900_000_000 {
		t.Errorf("split %d+%d != the model and its projector, %d", mo.OnCardBytes, mo.InRamBytes, moSize+900_000_000)
	}

	a.systemMemory = func() int64 { return 32 * hub.GiB }
	shelf, err = a.HubRecommendations(12*hub.GiB, 12*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if shelfPick(t, shelf, "qwen36-35b-a3b").OverRam {
		t.Error("a 13.4 GB spill on a 32 GiB machine is flagged, want it left alone")
	}
}

// TestHubRecommendationsPlacesACardByItsSize: an 8 GiB card reports less than 8 GiB free — the
// desktop holds the rest — and still has to get the 8 GiB tier, or the row written for it is
// never offered to the card it was written for. Placement then speaks about the memory that is
// actually free, and counts the projector.
func TestHubRecommendationsPlacesACardByItsSize(t *testing.T) {
	a := hubTestApp(t)
	srv := hubTreeServer(t, map[string]string{
		"ornith-ai/Ornith-1.5-9B-GGUF": `[` +
			hubTree("Ornith-1.5-9B-Q4_K_M.gguf", 5_780_000_000) + `,` +
			hubTree("mmproj-Ornith-1.5-9B-BF16.gguf", 920_000_000) + `]`,
		"prism-ml/Ternary-Bonsai-2.5-27B-GGUF": `[` +
			hubTree("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", 5_993_834_848) + `,` +
			hubTree("Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf", 629_246_976) + `]`,
		"XHToken/Spark-X2.6-4B-GGUF": `[` +
			hubTree("Spark-X2.6-4B-Q4_K_M.gguf", 3_543_441_312) + `]`,
	})
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	// The free figure alone is the 4 GiB tier: this is the machine the rule used to lose.
	free := 8*hub.GiB - hub.GiB/2
	shelf, err := a.HubRecommendations(free, 8*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if shelf.MinVRAM != 8 {
		t.Fatalf("tier = %d, want 8: the card is 8 GiB even though %d bytes are free", shelf.MinVRAM, free)
	}
	row := shelfPick(t, shelf, "ternary-bonsai-27b")
	if row.Placement != "fits" {
		t.Errorf("placement = %q, want fits: 6.62 GB against the 6.5 GiB free", row.Placement)
	}
	// 5.99 GB of weights and the 0.63 GB projector, which is what has to fit.
	if row.OnCardBytes+row.InRamBytes != 6_623_081_824 {
		t.Errorf("the split covers %d bytes, want the model and its projector 6623081824", row.OnCardBytes+row.InRamBytes)
	}
}

// TestHubRecommendationsKeepsBothFallbacksHonest: a launcher that names its devices without
// their size leaves the free figure as the only measurement, and the shelf then places the
// machine as it did before the tier rule read the card. A card that reports a size but no
// free memory is the other side: its tier is known and its rows claim no placement, because
// nothing was measured for them to claim.
func TestHubRecommendationsKeepsBothFallbacksHonest(t *testing.T) {
	a := hubTestApp(t)
	srv := hubTreeServer(t, map[string]string{
		"LiquidAI/LFM3-1.7B-GGUF": `[` +
			hubTree("LFM3-1.7B-Q4_K_M.gguf", 1_099_627_808) + `]`,
		"LiquidAI/LFM3-VL-2B-GGUF": `[` +
			hubTree("LFM3-VL-2B-Q4_K_M.gguf", 1_099_627_808) + `,` +
			hubTree("mmproj-LFM3-VL-2B-Q8_0.gguf", 203_031_872) + `]`,
		"XHToken/Spark-X2.6-4B-GGUF": `[` +
			hubTree("Spark-X2.6-4B-Q4_K_M.gguf", 3_543_441_312) + `]`,
		"XHToken/Spark-X2.5-4B-GGUF": `[` +
			hubTree("Spark-X2.5-4B-Q4_K_M.gguf", 2_600_224_352) + `]`,
		"ornith-ai/Ornith-1.5-9B-GGUF": `[` +
			hubTree("Ornith-1.5-9B-Q4_K_M.gguf", 5_780_000_000) + `,` +
			hubTree("mmproj-Ornith-1.5-9B-BF16.gguf", 920_000_000) + `]`,
		"prism-ml/Ternary-Bonsai-2.5-27B-GGUF": `[` +
			hubTree("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", 5_993_834_848) + `,` +
			hubTree("Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf", 629_246_976) + `]`,
	})
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	t.Run("no card size, so free memory chooses the tier", func(t *testing.T) {
		shelf, err := a.HubRecommendations(15<<29, 0) // 7.5 GiB free, no size reported
		if err != nil {
			t.Fatalf("HubRecommendations: %v", err)
		}
		if shelf.MinVRAM != 4 {
			t.Fatalf("tier = %d, want 4: 7.5 GiB free and no card size", shelf.MinVRAM)
		}
		if got := shelfPick(t, shelf, "lfm3-1.7b").Placement; got != "fits" {
			t.Errorf("placement = %q, want fits on the free memory that was reported", got)
		}
	})

	t.Run("a card size and no free memory claims no placement", func(t *testing.T) {
		shelf, err := a.HubRecommendations(0, 8*hub.GiB)
		if err != nil {
			t.Fatalf("HubRecommendations: %v", err)
		}
		if !shelf.Measured || shelf.MinVRAM != 8 {
			t.Fatalf("measured = %v, tier = %d; want the 8 GiB tier from the size alone", shelf.Measured, shelf.MinVRAM)
		}
		row := shelfPick(t, shelf, "ternary-bonsai-27b")
		if row.Placement != "unchecked" || row.OnCardBytes != 0 || row.InRamBytes != 0 {
			t.Errorf("placement = %q, split %d+%d; want unchecked and no claim", row.Placement, row.OnCardBytes, row.InRamBytes)
		}
	})
}

// shelfPick looks a row up in the shelf, failing when the tier did not produce it.
func shelfPick(t *testing.T, shelf HubShelf, id string) HubPick {
	t.Helper()
	for _, group := range shelf.Groups {
		for _, row := range group.Rows {
			if row.ID == id {
				return row
			}
		}
	}
	t.Fatalf("%s is not on the shelf: %s", id, hubJSON(t, shelf))
	return HubPick{}
}

// TestHubRecommendationsMarksAPickTheRuntimeCannotLoad: the window does not work this out.
// A ternary row arrives with the reason its Install is shut, and the same row under
// PrismML's fork arrives installable — one rule, decided where the need is written.
func TestHubRecommendationsMarksAPickTheRuntimeCannotLoad(t *testing.T) {
	a := hubTestApp(t)
	srv := hubTreeServer(t, map[string]string{
		"ornith-ai/Ornith-1.5-9B-GGUF": `[` +
			hubTree("Ornith-1.5-9B-Q4_K_M.gguf", 5_780_000_000) + `,` +
			hubTree("mmproj-Ornith-1.5-9B-BF16.gguf", 920_000_000) + `]`,
		"prism-ml/Ternary-Bonsai-2.5-27B-GGUF": `[` +
			hubTree("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", 5_993_834_848) + `,` +
			hubTree("Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf", 629_246_976) + `]`,
	})
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	shelf, err := a.HubRecommendations(8*hub.GiB, 8*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if got := shelfPick(t, shelf, "ternary-bonsai-27b").Blocked; got != "hub.needPrismHint" {
		t.Errorf("blocked = %q on upstream's build, want the reason Install is shut", got)
	}
	if got := shelfPick(t, shelf, "ornith-9b").Blocked; got != "" {
		t.Errorf("a vision pick was blocked by the source: %q", got)
	}

	// The fork's build on disk unblocks the row, not a switch of the global source: with
	// per-file pins the source a model runs on is a fact about the file, so a ternary pick
	// is installable while the default stays upstream.
	makeBuild(t, a.installer.Dir, "prism-b10770-6684606-cpu")
	shelf, err = a.HubRecommendations(8*hub.GiB, 8*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if got := shelfPick(t, shelf, "ternary-bonsai-27b").Blocked; got != "" {
		t.Errorf("blocked = %q with the fork installed, want installable", got)
	}
}

// TestHubRecommendationsCarriesEveryFileOfASplitSet: the view installs what Files holds,
// so a set that crossed the bridge as one entry would download 23.66 GB of a 35.18 GB
// model and stop — an install that looks finished and a model that cannot load.
func TestHubRecommendationsCarriesEveryFileOfASplitSet(t *testing.T) {
	const (
		weights = int64(23_664_328_800)
		engram  = int64(11_520_258_240)
		project = int64(899_283_200)
	)
	a := hubTestApp(t)
	srv := hubTreeServer(t, map[string]string{
		"unsloth/Qwen4-35B-A3B-GGUF": `[` +
			hubTree("UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf", weights) + `,` +
			hubTree("UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf", engram) + `,` +
			hubTree("mmproj-F16.gguf", project) + `]`,
	})
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	shelf, err := a.HubRecommendations(16*hub.GiB, 16*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	pick := shelfPick(t, shelf, "qwen4-35b-a3b")
	if len(pick.Files) != 2 {
		t.Fatalf("files = %+v, want both shards", pick.Files)
	}
	if pick.Path != pick.Files[0].Path {
		t.Errorf("path = %q, want the first shard %q", pick.Path, pick.Files[0].Path)
	}
	if !pick.Files[1].Lazy || pick.Files[0].Lazy {
		t.Errorf("files = %+v, want only the engram lazy", pick.Files)
	}
	if pick.Installed || pick.Files[0].Installed || pick.Files[1].Installed {
		t.Errorf("pick = %+v, want every part not installed yet", pick.Files)
	}
	if pick.Size != weights+engram {
		t.Errorf("size = %d, want the set's %d", pick.Size, weights+engram)
	}
	if total := pick.OnCardBytes + pick.InRamBytes; total != weights+project {
		t.Errorf("what the machine holds = %d, want %d: the engram is not memory", total, weights+project)
	}
	if pick.LazyBytes != engram {
		t.Errorf("lazy = %d, want %d", pick.LazyBytes, engram)
	}
	// Nothing is relocated until a folder is named: with no setting, the lazy file lands
	// beside its sibling like every other download.
	if pick.EngramDir != "" {
		t.Errorf("engramDir = %q with no folder set, want the store's own", pick.EngramDir)
	}
	// A partly installed pick reports the parts already on disk, so a retry fetches only
	// the missing shard and projector instead of the whole 23 GB again.
	writeFixture(t, filepath.Join(a.dataDir, "models", "unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M", "Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf"))
	shelf, err = a.HubRecommendations(16*hub.GiB, 16*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations after one shard: %v", err)
	}
	partial := shelfPick(t, shelf, "qwen4-35b-a3b")
	if partial.Installed || !partial.Files[0].Installed || partial.Files[1].Installed {
		t.Errorf("partly installed pick = %+v, want only the first shard installed", partial.Files)
	}
	a.settingsMu.Lock()
	a.settings.Runtime.EngramDir = "/fast/engram"
	a.settingsMu.Unlock()
	shelf, err = a.HubRecommendations(16*hub.GiB, 16*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if got := shelfPick(t, shelf, "qwen4-35b-a3b").EngramDir; got != "/fast/engram" {
		t.Errorf("engramDir = %q, want the folder the setting names", got)
	}
}

// TestHubRecommendationsDropsARowWhosePatternIsGone: a re-uploaded file hides its row,
// and nothing claims the shelf is incomplete — the table has no row left to check.
func TestHubRecommendationsDropsARowWhosePatternIsGone(t *testing.T) {
	a := hubTestApp(t)
	srv := hubTreeServer(t, map[string]string{
		"ornith-ai/Ornith-1.5-9B-GGUF": `[` +
			hubTree("Ornith-1.5-9B-Q5_K_M.gguf", 6_640_000_000) + `,` +
			hubTree("mmproj-Ornith-1.5-9B-BF16.gguf", 920_000_000) + `]`,
		// The tier's other rows, intact: this test is about the pattern that is gone, not
		// about a repository the fixture never mentioned.
		"prism-ml/Ternary-Bonsai-2.5-27B-GGUF": `[` +
			hubTree("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", 5_993_834_848) + `,` +
			hubTree("Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf", 629_246_976) + `]`,
		"XHToken/Spark-X2.6-4B-GGUF": `[` +
			hubTree("Spark-X2.6-4B-Q4_K_M.gguf", 3_543_441_312) + `]`,
	})
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	shelf, err := a.HubRecommendations(8*hub.GiB, 8*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	for _, group := range shelf.Groups {
		for _, row := range group.Rows {
			if row.ID == "ornith-9b" {
				t.Fatalf("a row whose file is gone was offered: %s", hubJSON(t, shelf))
			}
		}
	}
	if shelf.Incomplete {
		t.Error("a missing match was reported as a failed check")
	}
}

// TestHubRecommendationsKeepsResolvedRowsWhenOneTreeFails: one slow repository must not
// hide the pick that did resolve, and the shelf says it is incomplete rather than quietly
// returning less.
func TestHubRecommendationsKeepsResolvedRowsWhenOneTreeFails(t *testing.T) {
	a := hubTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "Qwen3.6-35B-A3B") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[` + hubTree("Qwen3.6-35B-A3B-UD-Q4_K_M.gguf", 22_130_000_000) + `,` +
				hubTree("mmproj-BF16.gguf", 900_000_000) + `]`))
			return
		}
		w.Header().Set("Retry-After", "2")
		http.Error(w, `{"error":"rate limited"}`, http.StatusTooManyRequests)
	}))
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	shelf, err := a.HubRecommendations(12*hub.GiB, 12*hub.GiB)
	if err != nil {
		t.Fatalf("HubRecommendations: %v", err)
	}
	if !shelf.Incomplete {
		t.Error("one repository failed and the shelf did not say so")
	}
	if len(shelf.Groups) != 1 || len(shelf.Groups[0].Rows) != 1 {
		t.Fatalf("the pick that resolved was dropped too: %s", hubJSON(t, shelf))
	}
}

// TestAStoreProjectorIsTheOneAStartWouldLoad pins the half of "vision" that is not the
// download: an installed projector lands in the model's own repository folder, and the
// launch path's pairing rule (projectorReading, which falls back to
// runtime.MatchProjector) finds it there without the user naming it. Without this the
// shelf would say "projector included" and the server would still start text-only.
func TestAStoreProjectorIsTheOneAStartWouldLoad(t *testing.T) {
	const repo = "ornith-ai/Ornith-1.5-9B-GGUF"
	dir := t.TempDir()
	model, err := hub.TargetPath(dir, repo, "Ornith-1.5-9B-Q8_0.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	projector, err := hub.TargetPath(dir, repo, "mmproj-Ornith-1.5-9B-BF16.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	writeFixture(t, model)
	writeFixture(t, projector)
	if got := rt.MatchProjector(model); got != projector {
		t.Fatalf("MatchProjector = %q, want %q — a downloaded pair has to pair", got, projector)
	}

	// The other spelling: a publisher that ships one nameless projector per repo
	// (`mmproj-BF16.gguf`, which is what unsloth's Qwen3.5-4B repository holds). Its name
	// carries no model tokens, so the containment rule keeps it — which is what makes any
	// such repository's vision work after install.
	const qwen = "unsloth/Qwen3.5-4B-GGUF"
	qdir := t.TempDir()
	qmodel, err := hub.TargetPath(qdir, qwen, "Qwen3.5-4B-Q4_K_M.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	qproj, err := hub.TargetPath(qdir, qwen, "mmproj-BF16.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	writeFixture(t, qmodel)
	writeFixture(t, qproj)
	if got := rt.MatchProjector(qmodel); got != qproj {
		t.Fatalf("MatchProjector = %q, want %q — a nameless projector belongs to the model beside it", got, qproj)
	}
}

// TestAStoreDrafterIsTheOneAStartWouldLoad: the store puts the dflash file beside the
// model in the same repository folder, and the launch path's pairing rule finds it by
// model tokens without the user naming it.
func TestAStoreDrafterIsTheOneAStartWouldLoad(t *testing.T) {
	const repo = "meta-models/Muse-Glimmer-1.5-30B-GGUF"
	dir := t.TempDir()
	model, err := hub.TargetPath(dir, repo, "Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	drafter, err := hub.TargetPath(dir, repo, "dflash-Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	writeFixture(t, model)
	writeFixture(t, drafter)
	if got := rt.MatchDrafter(model); got != drafter {
		t.Fatalf("MatchDrafter = %q, want %q — a downloaded drafter has to pair", got, drafter)
	}
}

// writeFixture creates an empty file at path, parents included. Pairing is a name rule
// over the folder, so the bytes do not matter — only that the names exist.
func writeFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte("GGUF"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}
