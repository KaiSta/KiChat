package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kichat/internal/config"
	"kichat/internal/hub"
)

// pictureTestServer serves the tree of every repository the picture table names, with one
// file per pattern.
//
// The name is the pattern with its wildcards removed, which is a file the pattern matches —
// so the shelf resolves every row without the network, and the test does not depend on the
// Hub still holding the file a row names. That is the live test's job
// (internal/hub/pictures_live_test.go).
func pictureTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	trees := make(map[string][]map[string]any)
	for _, set := range hub.PictureSets() {
		for _, part := range set.Parts {
			trees[part.Repo] = append(trees[part.Repo], map[string]any{
				"type": "file",
				"path": strings.ReplaceAll(part.Pattern, "*", ""),
				"size": 1000,
				"lfs":  map[string]any{"size": 2000, "sha256": strings.Repeat("a", 64)},
			})
		}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, ok := strings.CutPrefix(r.URL.Path, "/api/models/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		repo, _, ok := strings.Cut(rest, "/tree/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		entries, ok := trees[repo]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(entries)
	}))
}

// pictureApp is the store's app pointed at the fake Hub.
func pictureApp(t *testing.T) *App {
	t.Helper()
	a := hubTestApp(t)
	srv := pictureTestServer(t)
	t.Cleanup(srv.Close)
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))
	// Applying a set goes through SaveSettings, which announces the change. EventsEmit
	// given a context that is not the Wails lifecycle's calls log.Fatalf, which no test can
	// recover from, so the emit is silenced for the same reason cleanup_test.go silences it.
	a.ctx = t.Context()
	a.emitFn = func(string, any) {}
	return a
}

// installPicture writes every part of every set where an install would put it.
func installPicture(t *testing.T, a *App) {
	t.Helper()
	for _, set := range hub.PictureSets() {
		for _, part := range set.Parts {
			name := strings.ReplaceAll(part.Pattern, "*", "")
			target, err := hub.TargetPath(a.hubPictureDir(), part.Repo, name)
			if err != nil {
				t.Fatalf("target for %s: %v", name, err)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatalf("mkdir for %s: %v", name, err)
			}
			if err := os.WriteFile(target, []byte("weights"), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
	}
}

// TestHubPictureSetsSendsAnEmptyListNotNull is the state a store with every row rotted
// upstream opens in: `pictures.map(...)` runs the moment an answer arrives.
func TestHubPictureSetsSendsAnEmptyListNotNull(t *testing.T) {
	a := hubTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	sets, err := a.HubPictureSets(0)
	if err != nil {
		t.Fatalf("HubPictureSets: %v", err)
	}
	if sets == nil {
		t.Fatal("sets is a nil slice, which reaches the view as null")
	}
	if body := hubJSON(t, sets); body != "[]" {
		t.Errorf("body = %s, want []", body)
	}
}

// TestHubPictureSetsListsEveryRowWithItsParts: a row is what the window draws and what the
// downloads are started from, so its parts, their roles and the folder they land in are all
// pinned — the folder especially, because a diffusion file in the models folder would be
// offered by the chat picker as a model llama.cpp cannot start.
func TestHubPictureSetsListsEveryRowWithItsParts(t *testing.T) {
	a := pictureApp(t)

	sets, err := a.HubPictureSets(32 * hub.GiB)
	if err != nil {
		t.Fatalf("HubPictureSets: %v", err)
	}
	if len(sets) != len(hub.PictureSets()) {
		t.Fatalf("rows = %d, want %d", len(sets), len(hub.PictureSets()))
	}
	for _, row := range sets {
		if row.ID == "" || row.Name == "" || row.Why == "" {
			t.Errorf("row %+v: an empty field the view draws", row)
		}
		if len(row.Files) == 0 {
			t.Errorf("%s: no files", row.ID)
		}
		if row.Size <= 0 {
			t.Errorf("%s: size %d", row.ID, row.Size)
		}
		if row.Placement != string(hub.PlacementFits) {
			t.Errorf("%s: placement %q on 32 GiB free, want fits", row.ID, row.Placement)
		}
		for _, file := range row.Files {
			if file.Role == "" || file.Path == "" || file.Name == "" {
				t.Errorf("%s: part %+v has an empty field", row.ID, file)
			}
			if file.TargetDir != a.hubPictureDir() {
				t.Errorf("%s: %s lands in %q, want %q", row.ID, file.Name, file.TargetDir, a.hubPictureDir())
			}
			if want := filepath.Join(a.dataDir, "image-models"); !strings.HasPrefix(file.TargetDir, want) {
				t.Errorf("%s: target %q is not under the picture folder", row.ID, file.TargetDir)
			}
		}
	}
	// Nothing measured claims nothing, and never invents a card.
	unmeasured, err := a.HubPictureSets(0)
	if err != nil {
		t.Fatalf("HubPictureSets(0): %v", err)
	}
	for _, row := range unmeasured {
		if row.Placement != string(hub.PlacementUnchecked) {
			t.Errorf("%s: placement %q with nothing measured", row.ID, row.Placement)
		}
	}
}

// TestHubPictureSetsReadsInstalledOnlyWhenEveryPartIsThere: the badge and the Use for
// drawing button are both this answer, so a partially installed set must read as not
// installed.
func TestHubPictureSetsReadsInstalledOnlyWhenEveryPartIsThere(t *testing.T) {
	a := pictureApp(t)
	qwen, ok := hub.PictureSetByID("qwen-image")
	if !ok {
		t.Fatal("the table lost its qwen-image row")
	}
	// Every part but the VAE.
	for _, part := range qwen.Parts {
		if part.Role == hub.PictureRoleVAE {
			continue
		}
		name := strings.ReplaceAll(part.Pattern, "*", "")
		target, err := hub.TargetPath(a.hubPictureDir(), part.Repo, name)
		if err != nil {
			t.Fatalf("target: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(target, []byte("weights"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	sets, err := a.HubPictureSets(0)
	if err != nil {
		t.Fatalf("HubPictureSets: %v", err)
	}
	for _, row := range sets {
		if row.Installed {
			t.Errorf("%s reads installed, but its VAE was never written", row.ID)
		}
	}
	installPicture(t, a)
	sets, err = a.HubPictureSets(0)
	if err != nil {
		t.Fatalf("HubPictureSets: %v", err)
	}
	for _, row := range sets {
		if !row.Installed {
			t.Errorf("%s does not read as installed after every part was written", row.ID)
		}
	}
}

// TestApplyHubImageSetWritesTheWholeModelGroup is the feature in one test: the four parts
// of a set become the four settings fields their roles name, the kind becomes the managed
// server, and everything that is not a property of the model is left alone.
//
// It also pins the replacement: a checkpoint, a CLIP encoder and a pipeline chosen for the
// previous model must not survive, because `-m` beside `--diffusion-model` is the
// contradiction the backend refuses and a carried profile draws with the wrong numbers.
func TestApplyHubImageSetWritesTheWholeModelGroup(t *testing.T) {
	a := pictureApp(t)
	installPicture(t, a)

	before := a.Settings()
	before.Images.CLIModel = "/old/sdxl.safetensors"
	before.Images.CLIClipL = "/old/clip_l.safetensors"
	before.Images.Pipeline = config.ImagePipelineFlux3Klein
	before.Images.Width = 768
	if _, err := a.SaveSettings(before); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	got, err := a.ApplyHubImageSet("qwen-image")
	if err != nil {
		t.Fatalf("ApplyHubImageSet: %v", err)
	}
	if got.Images.Kind != config.ImageKindSD {
		t.Errorf("kind = %q, want %q", got.Images.Kind, config.ImageKindSD)
	}
	if !got.Images.Enabled {
		t.Error("image generation stayed off after a set was applied")
	}
	if got.Images.CLIModel != "" {
		t.Errorf("cliModel = %q, want empty: the set names a diffusion model", got.Images.CLIModel)
	}
	if got.Images.CLIClipL != "" {
		t.Errorf("cliClipL = %q, want empty: qwen-image uses --llm", got.Images.CLIClipL)
	}
	if got.Images.Pipeline != "" {
		t.Errorf("pipeline = %q, want empty so the model's own header decides", got.Images.Pipeline)
	}
	if got.Images.Width != 768 {
		t.Errorf("width = %d, want 768: the size is not a property of the set", got.Images.Width)
	}
	for role, path := range map[string]string{
		"diffusion model": got.Images.CLIDiffusionModel,
		"VAE":             got.Images.CLIVAE,
		"text encoder":    got.Images.CLILLM,
	} {
		if path == "" {
			t.Errorf("the %s was not written", role)
			continue
		}
		if !strings.HasPrefix(path, a.hubPictureDir()) {
			t.Errorf("%s = %q, want a path under %q", role, path, a.hubPictureDir())
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s = %q, which is not on disk: %v", role, path, err)
		}
	}
	// The fake tree names its files after the patterns, so the role's file is the one the
	// VAE pattern matched — which is what says the role, not the name, chose the field.
	if !strings.Contains(got.Images.CLIVAE, "VAE") {
		t.Errorf("vae = %q, want the file the VAE pattern matched", got.Images.CLIVAE)
	}
	if got.Images.CLIDiffusionModel == got.Images.CLIVAE {
		t.Errorf("the diffusion model and the VAE are one file: %q", got.Images.CLIVAE)
	}
	// The single-file shape: a checkpoint lands in `-m` and the diffusion slot is cleared,
	// so a set switched from qwen-image cannot leave two models named at once.
	got, err = a.ApplyHubImageSet("sdxl-base")
	if err != nil {
		t.Fatalf("ApplyHubImageSet(sdxl): %v", err)
	}
	if got.Images.CLIDiffusionModel != "" || got.Images.CLIVAE != "" || got.Images.CLILLM != "" {
		t.Errorf("a checkpoint set kept the previous set's parts: %+v", got.Images)
	}
	if !strings.HasSuffix(got.Images.CLIModel, "sd_xl_base_1.0.safetensors") {
		t.Errorf("cliModel = %q, want the checkpoint", got.Images.CLIModel)
	}
}

// TestApplyHubImageSetRefusesAnIncompleteSet: the button is offered only when the list read
// the set as installed, and this is the check behind that claim. A path written into a
// setting that points at nothing fails at the first draw, minutes after the user stopped
// watching.
func TestApplyHubImageSetRefusesAnIncompleteSet(t *testing.T) {
	a := pictureApp(t)

	if _, err := a.ApplyHubImageSet("qwen-image"); err == nil {
		t.Fatal("a set that is not on disk was applied")
	}
	// And the settings it would have written are untouched.
	if got := a.Settings(); got.Images.Kind == config.ImageKindSD && got.Images.CLIDiffusionModel != "" {
		t.Errorf("a refused apply still wrote the settings: %+v", got.Images)
	}
}

// TestApplyHubImageSetRejectsAnUnknownId: the bridge takes an id, never a path, so an id
// nothing in the table names is a sentence rather than a write.
func TestApplyHubImageSetRejectsAnUnknownId(t *testing.T) {
	a := pictureApp(t)
	if _, err := a.ApplyHubImageSet("no-such-set"); err == nil {
		t.Fatal("an unknown id was accepted")
	}
	if _, err := a.HubUninstallPicture("no-such-set"); err == nil {
		t.Fatal("an unknown id was accepted by the uninstall")
	}
}

// TestHubUninstallPictureBlanksThePathsThatPointedAtIt: a deleted set must not stay
// configured. The Images panel reads these fields, so a path to a file that is gone reads
// as a model that is set up and cannot draw.
//
// Only that set's paths are cleared: a path the app did not get from the set, and a
// generation control, are left exactly as they were — an Uninstall is not a settings reset.
func TestHubUninstallPictureBlanksThePathsThatPointedAtIt(t *testing.T) {
	a := pictureApp(t)
	installPicture(t, a)
	if _, err := a.ApplyHubImageSet("qwen-image"); err != nil {
		t.Fatalf("ApplyHubImageSet: %v", err)
	}
	applied := a.Settings()
	if applied.Images.CLIDiffusionModel == "" {
		t.Fatal("the set was not written into the settings")
	}

	// A path the app never got from a set, beside the ones it did, and one control.
	before := a.Settings()
	before.Images.CLIClipL = "/elsewhere/clip_l.safetensors"
	before.Images.Width = 1024
	if _, err := a.SaveSettings(before); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	if _, err := a.HubUninstallPicture("qwen-image"); err != nil {
		t.Fatalf("HubUninstallPicture: %v", err)
	}
	got := a.Settings()
	if got.Images.CLIDiffusionModel != "" || got.Images.CLIVAE != "" || got.Images.CLILLM != "" {
		t.Errorf("a deleted set is still named: diffusion=%q vae=%q llm=%q",
			got.Images.CLIDiffusionModel, got.Images.CLIVAE, got.Images.CLILLM)
	}
	if got.Images.CLIClipL != "/elsewhere/clip_l.safetensors" {
		t.Errorf("clipL = %q, want the path that was not the set's", got.Images.CLIClipL)
	}
	if got.Images.Width != 1024 {
		t.Errorf("width = %d, want 1024: an uninstall is not a settings reset", got.Images.Width)
	}
}

// TestHubUninstallPictureLeavesAnotherSetsSettingsAlone is the other half: the uninstall of
// a set nothing points at writes no settings at all, so the model that is configured keeps
// working.
func TestHubUninstallPictureLeavesAnotherSetsSettingsAlone(t *testing.T) {
	a := pictureApp(t)
	installPicture(t, a)
	if _, err := a.ApplyHubImageSet("qwen-image"); err != nil {
		t.Fatalf("ApplyHubImageSet: %v", err)
	}
	applied := a.Settings()

	if _, err := a.HubUninstallPicture("sd15"); err != nil {
		t.Fatalf("HubUninstallPicture: %v", err)
	}
	got := a.Settings()
	if got.Images.CLIDiffusionModel != applied.Images.CLIDiffusionModel ||
		got.Images.CLIVAE != applied.Images.CLIVAE ||
		got.Images.CLILLM != applied.Images.CLILLM {
		t.Errorf("deleting another set moved the configured one: %+v, want %+v", got.Images, applied.Images)
	}
}

// TestClearPicturePathsClearsOnlyExactPaths pins the rule itself, without a Hub or a disk:
// the seven model fields are compared whole, so a file in the same folder that this set did
// not install survives, and an empty field stays empty.
func TestClearPicturePathsClearsOnlyExactPaths(t *testing.T) {
	s := config.Default()
	s.Images.CLIDiffusionModel = "/pictures/repo/model.gguf"
	s.Images.CLIVAE = "/pictures/repo/vae/model-vae.safetensors"
	s.Images.CLIT5XXL = "/pictures/repo/other/t5xxl.safetensors"
	s.Images.CLILLM = "/elsewhere/encoder.gguf"
	s.Images.CLIModel = ""

	changed := clearPicturePaths(&s, map[string]bool{
		"/pictures/repo/model.gguf":                true,
		"/pictures/repo/vae/model-vae.safetensors": true,
	})
	if !changed {
		t.Fatal("two fields matched and nothing was cleared")
	}
	if s.Images.CLIDiffusionModel != "" || s.Images.CLIVAE != "" {
		t.Errorf("the set's own paths were not cleared: %q, %q",
			s.Images.CLIDiffusionModel, s.Images.CLIVAE)
	}
	if s.Images.CLIT5XXL != "/pictures/repo/other/t5xxl.safetensors" {
		t.Errorf("a file this set does not install was cleared: %q", s.Images.CLIT5XXL)
	}
	if s.Images.CLILLM != "/elsewhere/encoder.gguf" {
		t.Errorf("a path outside the set was cleared: %q", s.Images.CLILLM)
	}
	// Nothing left to clear is no change, which is what keeps a second uninstall from
	// writing the settings again.
	if clearPicturePaths(&s, map[string]bool{"/pictures/repo/model.gguf": true}) {
		t.Error("an already empty field counted as a change")
	}
}

// TestHubUninstallPictureDeletesOnlyThatSet: the window names a row, the bridge resolves its
// parts and joins them to the picture folder. A sibling set's file is not this set's file.
func TestHubUninstallPictureDeletesOnlyThatSet(t *testing.T) {
	a := pictureApp(t)
	installPicture(t, a)

	sdxl, ok := hub.PictureSetByID("sdxl-base")
	if !ok {
		t.Fatal("the table lost its sdxl-base row")
	}
	part := sdxl.Parts[0]
	name := strings.ReplaceAll(part.Pattern, "*", "")
	ownPath, err := hub.TargetPath(a.hubPictureDir(), part.Repo, name)
	if err != nil {
		t.Fatalf("target: %v", err)
	}

	freed, err := a.HubUninstallPicture("sdxl-base")
	if err != nil {
		t.Fatalf("HubUninstallPicture: %v", err)
	}
	if freed <= 0 {
		t.Errorf("freed = %d, want the file's bytes", freed)
	}
	if _, err := os.Stat(ownPath); !os.IsNotExist(err) {
		t.Errorf("%s is still there: %v", ownPath, err)
	}
	// The other set still draws, so the row must still read installed.
	sets, err := a.HubPictureSets(0)
	if err != nil {
		t.Fatalf("HubPictureSets: %v", err)
	}
	for _, row := range sets {
		switch row.ID {
		case "sdxl-base":
			if row.Installed {
				t.Error("sdxl-base still reads as installed after an uninstall")
			}
		case "qwen-image", "sd15":
			if !row.Installed {
				t.Errorf("%s was deleted with another set", row.ID)
			}
		}
	}
}
