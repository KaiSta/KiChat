package main

import (
	"os"
	"path/filepath"
	"testing"

	"kichat/internal/config"
	rt "kichat/internal/runtime"
)

// folderAt finds one of the folders the row offers, by path.
func folderAt(folders []rt.ModelFolder, path string) (rt.ModelFolder, bool) {
	for _, f := range folders {
		if f.Path == path {
			return f, true
		}
	}
	return rt.ModelFolder{}, false
}

// TestPickingASecondFolderRemembersTheFirst is the whole point of the list: a user
// with a library on each of two drives switches between them by clicking a chip, not
// by walking the dialog every time. One remembered folder could not do that — the
// folder being switched away from was forgotten the moment it stopped being the one
// in use — so what is pinned here is that a save keeps the previous folder rather
// than replacing it.
func TestPickingASecondFolderRemembersTheFirst(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "library-one")
	second := filepath.Join(root, "library-two")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("make %s: %v", dir, err)
		}
	}
	a := newSettingsTestApp(t, config.Default(), t.TempDir())

	// The first pick, as the panel sends it: the folder, and the list it heads.
	draft, err := a.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	draft.Runtime.ModelDir = first
	draft.Runtime.ModelDirs = []string{first}
	if _, err := a.SaveSettings(draft); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// The second pick. The list carries both because the panel keeps it — and the
	// saved blob is what the row is rendered from on the next start.
	draft, err = a.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	draft.Runtime.ModelDir = second
	draft.Runtime.ModelDirs = []string{second, first}
	if _, err := a.SaveSettings(draft); err != nil {
		t.Fatalf("second SaveSettings: %v", err)
	}

	folders := a.ModelFolders()
	positions := map[string]int{}
	for i, f := range folders {
		positions[f.Path] = i
	}
	for _, dir := range []string{first, second} {
		f, ok := folderAt(folders, dir)
		if !ok {
			t.Fatalf("folder %s is not offered at all: %+v", dir, folders)
		}
		if f.Kind != rt.FolderCustom {
			t.Errorf("folder %s kind = %q, want the picked kind", dir, f.Kind)
		}
		if !f.Exists {
			t.Errorf("folder %s reported as missing, want it there", dir)
		}
	}
	if positions[second] > positions[first] {
		t.Errorf("the folders are offered %+v, want the one picked last first", folders)
	}
}

// TestTheFolderInUseIsOfferedEvenWhenTheListIsEmpty covers the two ways a folder
// reaches the row without the list: a store written before the list existed, and a
// path typed straight into the text box. Both end up at the head of the list, because
// a folder in use that has no chip is a folder that can only be switched away from
// through the dialog — which is the walk this row exists to save.
func TestTheFolderInUseIsOfferedEvenWhenTheListIsEmpty(t *testing.T) {
	dir := t.TempDir()
	settings := config.Default()
	settings.Runtime.ModelDir = dir
	a := newSettingsTestApp(t, settings, t.TempDir())

	if _, ok := folderAt(a.ModelFolders(), dir); !ok {
		t.Errorf("the folder in use is not offered: %+v", a.ModelFolders())
	}

	// A save stores it in the list as well as in the field, so the next session's
	// list — and not just the fallback above — carries it.
	draft, err := a.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	draft.Runtime.ModelDirs = nil
	stored, err := a.SaveSettings(draft)
	if err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if len(stored.Runtime.ModelDirs) != 1 || stored.Runtime.ModelDirs[0] != dir {
		t.Errorf("stored folders = %v, want the folder in use alone", stored.Runtime.ModelDirs)
	}
}

// TestARememberedFolderThatIsGoneIsStillNamed: the row is a list of places models
// may be, and a drive that is not mounted is one of them. Dropping the entry would
// lose the user's choice the moment a removable disk was unplugged; reporting it as
// missing is what lets the panel hide the chip until the drive is back instead of
// offering a click that can only return "that folder is not there".
func TestARememberedFolderThatIsGoneIsStillNamed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "unmounted")
	settings := config.Default()
	settings.Runtime.ModelDirs = []string{dir}
	a := newSettingsTestApp(t, settings, t.TempDir())

	f, ok := folderAt(a.ModelFolders(), dir)
	if !ok {
		t.Fatalf("the remembered folder was dropped: %+v", a.ModelFolders())
	}
	if f.Exists {
		t.Errorf("folder %s reported as there, want the missing reading", dir)
	}
}

// TestAnEmptyFieldFindsTheStoresOwnFolder: a model downloaded from the Hub lands in
// `<dataDir>/models`, a folder nothing else on the machine names — not the remembered
// list, not LM Studio's. The empty field has to resolve to it, or a freshly installed
// model is one the user can only reach by typing a path they were never shown.
//
// The home directory is emptied because LM Studio's folder is the fallback this one sits
// behind, and reading the filesystem of whoever runs the suite is the one thing a test
// must not do: with a real `~/.lmstudio` the order could not be observed at all.
func TestAnEmptyFieldFindsTheStoresOwnFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.dataDir = t.TempDir()

	// Before the store has downloaded anything there is no folder to name: answering one
	// would put a path in the empty field whose scan can only fail.
	if got := a.defaultModelDir(); got != "" {
		t.Fatalf("fallback folder = %q, want none before the store has saved anything", got)
	}

	store := a.hubDownloadDir()
	if err := os.MkdirAll(filepath.Join(store, "org", "repo"), 0o755); err != nil {
		t.Fatalf("make the store folder: %v", err)
	}
	if got := a.defaultModelDir(); got != store {
		t.Errorf("fallback folder = %q, want the store's own (%q)", got, store)
	}
}

// TestAnEmptyFieldUsesTheRememberedLibrary: an empty field means "the folder you
// would use", and that has to be the one the row offers first. The panel's
// placeholder names the same folder, so falling back to LM Studio's directory while
// the box showed another path would list the wrong models under the right name.
func TestAnEmptyFieldUsesTheRememberedLibrary(t *testing.T) {
	library := t.TempDir()
	gone := filepath.Join(t.TempDir(), "gone")
	settings := config.Default()
	settings.Runtime.ModelDirs = []string{gone, library}
	a := newSettingsTestApp(t, settings, t.TempDir())

	if got := a.defaultModelDir(); got != library {
		t.Errorf("fallback folder = %q, want the first remembered folder that is there (%q)", got, library)
	}
}

// TestTheStoresOwnFolderIsOfferedLast: a model downloaded from the Hub lands in
// `<dataDir>/models`, which the empty field already scans — so the row has to offer the
// same path, or the field names a folder no chip can click and the only way back to a
// downloaded model is to type a data directory the user was never shown. It comes last,
// after LM Studio's, so a machine whose models are there is untouched, and its reading is
// the truth: the first install makes the folder, not the launch.
func TestTheStoresOwnFolderIsOfferedLast(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.dataDir = t.TempDir()
	store := a.hubDownloadDir()

	folders := a.ModelFolders()
	f, ok := folderAt(folders, store)
	if !ok {
		t.Fatalf("the store's folder is not offered at all: %+v", folders)
	}
	if f.Kind != rt.FolderStore {
		t.Errorf("store folder kind = %q, want %q", f.Kind, rt.FolderStore)
	}
	if f.Exists {
		t.Errorf("store folder %s reported as there before the first install", store)
	}
	if last := folders[len(folders)-1]; last.Path != store {
		t.Errorf("the row ends with %q, want the store's folder last (%q)", last.Path, store)
	}

	// The first install makes it, and the same call now says so — which is what turns the
	// entry into a chip.
	if err := os.MkdirAll(filepath.Join(store, "org", "repo"), 0o755); err != nil {
		t.Fatalf("make the store folder: %v", err)
	}
	f, ok = folderAt(a.ModelFolders(), store)
	if !ok || !f.Exists {
		t.Errorf("store folder after the first install = %+v (found %v), want it there", f, ok)
	}
}

// TestAStoreFolderTheUserPickedStaysTheirOwn: the store's folder is one entry whatever
// else names it. A user who picked it in the dialog has it in the remembered list, and a
// second entry for the same path would be the same folder under two names — one of them
// the `custom` chip that offers a forget button which could not make it go away.
func TestAStoreFolderTheUserPickedStaysTheirOwn(t *testing.T) {
	dataDir := t.TempDir()
	store := filepath.Join(dataDir, "models")
	settings := config.Default()
	settings.Runtime.ModelDir = store
	settings.Runtime.ModelDirs = []string{store}
	a := newSettingsTestApp(t, settings, t.TempDir())
	a.dataDir = dataDir

	offered := 0
	for _, f := range a.ModelFolders() {
		if f.Path != store {
			continue
		}
		offered++
		if f.Kind != rt.FolderCustom {
			t.Errorf("store folder kind = %q, want it under the user's own name (%q)", f.Kind, rt.FolderCustom)
		}
	}
	if offered != 1 {
		t.Errorf("the store's folder is offered %d times, want once", offered)
	}
}
