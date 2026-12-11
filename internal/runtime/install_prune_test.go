package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// buildFolder writes a folder that stands in for an unpacked build: two files of known size
// in the shape an archive leaves them.
func buildFolder(t *testing.T, dir, name string, bytes int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Join(path, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"sd-cli", filepath.Join("bin", "sd-server")} {
		if err := os.WriteFile(filepath.Join(path, file), make([]byte, bytes), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// TestPruningRemovesEveryBuildButTheOneInUse: the install directory holds one folder per
// build, so an upgrade leaves the last one behind. Stale counts what would go, Prune deletes
// it and answers the bytes, and the folder the settings name is still there afterwards.
func TestPruningRemovesEveryBuildButTheOneInUse(t *testing.T) {
	root := t.TempDir()
	installer := NewInstaller(root)
	old := buildFolder(t, root, "master-1226-8dfbec8-vulkan", 100)
	_ = buildFolder(t, root, "master-961-60423ab-vulkan", 50)
	inUse := buildFolder(t, root, "master-1377-0a1b2c3-vulkan", 10)
	// Not a build folder: Prune must leave anything it did not create alone.
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	folders, bytes := installer.Stale(inUse)
	if folders != 2 || bytes != 300 {
		t.Fatalf("Stale = %d folders, %d bytes; want 2 and 300", folders, bytes)
	}

	folders, freed, err := installer.Prune(inUse)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if folders != 2 || freed != 300 {
		t.Errorf("Prune removed %d folders and freed %d bytes, want 2 and 300", folders, freed)
	}
	for _, gone := range []string{old, filepath.Join(root, "master-961-60423ab-vulkan")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s is still there", gone)
		}
	}
	if _, err := os.Stat(inUse); err != nil {
		t.Errorf("the folder in use was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "notes.txt")); err != nil {
		t.Errorf("a file the installer did not create was removed: %v", err)
	}
	if folders, bytes := installer.Stale(inUse); folders != 0 || bytes != 0 {
		t.Errorf("after the prune Stale = %d folders, %d bytes; want nothing", folders, bytes)
	}
}

// TestPruningKeepsTheFolderAroundAPathInsideIt: a settings field can name a build's `bin`
// instead of the build. Removing the folder around it would delete the program being run,
// so the whole folder counts as in use.
func TestPruningKeepsTheFolderAroundAPathInsideIt(t *testing.T) {
	root := t.TempDir()
	installer := NewInstaller(root)
	inUse := buildFolder(t, root, "master-1377-0a1b2c3-vulkan", 10)
	_ = buildFolder(t, root, "master-1226-8dfbec8-vulkan", 100)

	folders, _, err := installer.Prune(filepath.Join(inUse, "bin"))
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if folders != 1 {
		t.Errorf("Prune removed %d folders, want only the 1 stale one", folders)
	}
	if _, err := os.Stat(filepath.Join(inUse, "bin", "sd-server")); err != nil {
		t.Errorf("the program under the named folder was removed: %v", err)
	}
}

// TestAnInstallDirectoryThatIsNotThereIsNoLeftovers: a machine that never installed the
// engine has no directory, and nothing to remove.
func TestAnInstallDirectoryThatIsNotThereIsNoLeftovers(t *testing.T) {
	installer := NewInstaller(filepath.Join(t.TempDir(), "sd"))
	if folders, bytes := installer.Stale(""); folders != 0 || bytes != 0 {
		t.Fatalf("Stale = %d folders, %d bytes; want nothing", folders, bytes)
	}
	if folders, freed, err := installer.Prune(""); err != nil || folders != 0 || freed != 0 {
		t.Fatalf("Prune = %d folders, %d bytes, %v; want nothing and no error", folders, freed, err)
	}
}
