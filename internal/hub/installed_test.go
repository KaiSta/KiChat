package hub

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// put writes a file of n bytes, creating its folders. The sizes here are what a test
// asserts, and a real byte count is easier to trust than a struct literal.
func put(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, make([]byte, n), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// writeSplitSet writes the arrangement the store produces: shard 1, the projector and a
// DFlash drafter beside each other in the models folder, shard 2 in the engram folder's
// copy of the same quant folder. It returns every path it wrote, in the order the row
// should list them.
func writeSplitSet(t *testing.T) (modelsRoot, engramDir string, files []string) {
	t.Helper()
	root := t.TempDir()
	modelsRoot = filepath.Join(root, "models")
	engramDir = filepath.Join(root, "engram")
	quant := filepath.Join("unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M")
	first := filepath.Join(modelsRoot, quant, "Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf")
	second := filepath.Join(engramDir, quant, "Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf")
	projector := filepath.Join(modelsRoot, "unsloth", "Qwen4-35B-A3B-GGUF", "mmproj-F16.gguf")
	drafter := filepath.Join(modelsRoot, "unsloth", "Qwen4-35B-A3B-GGUF", "dflash-Qwen4-35B-A3B-Q4_K_M.gguf")
	put(t, first, 8)
	put(t, second, 4)
	put(t, projector, 2)
	put(t, drafter, 1)
	return modelsRoot, engramDir, []string{first, second, projector, drafter}
}

// TestInstalledModelsIsOneRowAtTheSizeOfEveryFile: a set split across the two roots is one
// installed model, listed at its first shard, sized at everything an uninstall frees and
// carrying the projector and DFlash drafter that belong to it.
func TestInstalledModelsIsOneRowAtTheSizeOfEveryFile(t *testing.T) {
	modelsRoot, engramDir, files := writeSplitSet(t)

	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil {
		t.Fatalf("InstalledModels: %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("got %d rows, want 1: %+v", len(models), models)
	}
	row := models[0]
	if row.Path != files[0] {
		t.Errorf("Path = %q, want the first shard %q", row.Path, files[0])
	}
	if want := filepath.Join("unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M"); row.Model != want {
		t.Errorf("Model = %q, want %q", row.Model, want)
	}
	// 8 + 4 bytes of shards, 2 of projector and 1 of DFlash drafter: a row that left a
	// companion out would claim less than it frees, and a row that left shard 2 out would
	// offer half a model.
	if row.Size != 15 {
		t.Errorf("Size = %d, want 15", row.Size)
	}
	if len(row.Files) != len(files) {
		t.Fatalf("Files = %v, want all of %v", row.Files, files)
	}
	for _, want := range files {
		found := false
		for _, got := range row.Files {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Files = %v, missing %q", row.Files, want)
		}
	}
}

// TestUninstallDeletesEveryFileAndTheFoldersItEmpties: nothing of the model is left in
// either root, the folders that held only it are gone, and the roots themselves survive —
// an uninstall that removed the models folder would take every other model with it.
func TestUninstallDeletesEveryFileAndTheFoldersItEmpties(t *testing.T) {
	modelsRoot, engramDir, files := writeSplitSet(t)

	freed, err := Uninstall(modelsRoot, engramDir, files[0])
	if err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if freed != 15 {
		t.Errorf("freed %d bytes, want 15", freed)
	}
	for _, path := range files {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q is still there", path)
		}
	}
	emptied := []string{
		filepath.Join(modelsRoot, "unsloth"),
		filepath.Join(engramDir, "unsloth"),
	}
	for _, dir := range emptied {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q should have been pruned with the model", dir)
		}
	}
	for _, root := range []string{modelsRoot, engramDir} {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			t.Errorf("root %q was removed or is not a folder: %v", root, err)
		}
	}
}

// TestUninstallRefusesAPathItNeverListed: the binding takes a path from the window, and
// the only thing it may delete is something the store reports as installed. A file that
// exists but is not in the list must be untouched — that is what keeps the binding from
// becoming a delete-anything call.
func TestUninstallRefusesAPathItNeverListed(t *testing.T) {
	modelsRoot, engramDir, _ := writeSplitSet(t)
	outside := filepath.Join(t.TempDir(), "keep.gguf")
	put(t, outside, 3)

	if _, err := Uninstall(modelsRoot, engramDir, outside); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("Uninstall of an unlisted path: %v, want ErrNotInstalled", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("an uninstall deleted a file outside the list: %v", err)
	}
}

// TestPickInstalledNeedsEveryFileWhereTheViewWouldPutIt: the shelf says Installed only when
// a start would find all of it — the lazy shard in the engram folder, not beside the model
// — and a pick without all of its files is still an Install.
func TestPickInstalledNeedsEveryFileWhereTheViewWouldPutIt(t *testing.T) {
	root := t.TempDir()
	modelsRoot := filepath.Join(root, "models")
	engramDir := filepath.Join(root, "engram")
	pick := Pick{
		Repo: "unsloth/Qwen4-35B-A3B-GGUF",
		Files: []PickFile{
			{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf"},
			{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf", Lazy: true},
		},
		Projector: "mmproj-F16.gguf",
		Drafter:   "dflash-Qwen4-35B-A3B-Q4_K_M.gguf",
	}
	beside, err := TargetPath(modelsRoot, pick.Repo, pick.Files[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	projector, err := TargetPath(modelsRoot, pick.Repo, pick.Projector)
	if err != nil {
		t.Fatal(err)
	}
	drafter, err := TargetPath(modelsRoot, pick.Repo, pick.Drafter)
	if err != nil {
		t.Fatal(err)
	}
	lazy, err := TargetPath(engramDir, pick.Repo, pick.Files[1].Path)
	if err != nil {
		t.Fatal(err)
	}

	put(t, beside, 8)
	if PickInstalled(pick, modelsRoot, engramDir) {
		t.Fatal("a pick with its shards and projector missing is not installed")
	}
	put(t, projector, 2)
	if PickInstalled(pick, modelsRoot, engramDir) {
		t.Fatal("a pick whose lazy shard is nowhere is not installed")
	}
	put(t, lazy, 4)
	if PickInstalled(pick, modelsRoot, engramDir) {
		t.Fatal("a pick whose DFlash drafter is missing is not installed")
	}
	put(t, drafter, 1)
	if !PickInstalled(pick, modelsRoot, engramDir) {
		t.Fatal("every file is where the view would put it, so the pick is installed")
	}

	// The other way round: a set downloaded whole before the engram folder was set has its
	// table beside the model, which is where a start looks first. That set is installed
	// too, not missing a file because the folder moved on.
	if err := os.Remove(lazy); err != nil {
		t.Fatal(err)
	}
	besideShard := filepath.Join(modelsRoot, pick.Repo, pick.Files[1].Path)
	put(t, besideShard, 4)
	if !PickInstalled(pick, modelsRoot, engramDir) {
		t.Fatal("a set whole beside the model is installed")
	}
}

// TestInstalledFileCountsAShardInEitherPlace: the store installs the shard llama.cpp
// reads from disk under the engram folder, so that file's row must not offer a second
// 11.5 GB download — while a file the store never moves is looked for beside the model
// alone.
func TestInstalledFileCountsAShardInEitherPlace(t *testing.T) {
	root := t.TempDir()
	modelsRoot := filepath.Join(root, "models")
	engramDir := filepath.Join(root, "engram")
	const repo = "unsloth/Qwen4-35B-A3B-GGUF"
	const shard = "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf"
	const projector = "mmproj-F16.gguf"
	at := func(dir, path string) string {
		t.Helper()
		target, err := TargetPath(dir, repo, path)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}

	if InstalledFile(modelsRoot, engramDir, repo, shard) {
		t.Fatal("nothing has been installed")
	}
	// The store never moves a projector, so one lying in the engram folder is not this
	// file's install and must not hide its Install button.
	put(t, at(engramDir, projector), 2)
	if InstalledFile(modelsRoot, engramDir, repo, projector) {
		t.Fatal("a projector in the engram folder is not where a start looks")
	}
	put(t, at(engramDir, shard), 4)
	if !InstalledFile(modelsRoot, engramDir, repo, shard) {
		t.Fatal("the shard is in the engram folder, so it is installed")
	}
	put(t, at(modelsRoot, shard), 4)
	if !InstalledFile(modelsRoot, engramDir, repo, shard) {
		t.Fatal("a shard beside its siblings is installed too")
	}
	// A shared table is looked for in the engram folder as well, because the store moves
	// it there like a lazy shard.
	const table = "ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf"
	if InstalledFile(modelsRoot, engramDir, repo, table) {
		t.Fatal("the table is not installed yet")
	}
	put(t, at(engramDir, table), 6)
	if !InstalledFile(modelsRoot, engramDir, repo, table) {
		t.Fatal("the shared table in the engram folder is installed")
	}
}

// TestUninstallKeepsASharedEngramTable: one ngram/ table serves several quants of a model;
// removing one quant must leave the table for the other, and removing the last frees it.
func TestUninstallKeepsASharedEngramTable(t *testing.T) {
	root := t.TempDir()
	modelsRoot := filepath.Join(root, "models")
	engramDir := filepath.Join(root, "engram")
	const repo = "ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF"
	const tablePath = "ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf"
	const firstPath = "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf"
	const secondPath = "Qwen4-35B-A3B-GSQ-RCO-Q4_K_M-00001-of-00002.gguf"
	at := func(path string) string {
		t.Helper()
		target, err := TargetPath(modelsRoot, repo, path)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}
	first, second, table := at(firstPath), at(secondPath), at(tablePath)
	put(t, first, 8)
	put(t, second, 16)
	put(t, table, 6)

	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil || len(models) != 2 {
		t.Fatalf("InstalledModels = %+v, %v; want two quants sharing one table", models, err)
	}
	freed, err := Uninstall(modelsRoot, engramDir, first)
	if err != nil {
		t.Fatalf("Uninstall first: %v", err)
	}
	if freed != 8 {
		t.Errorf("first uninstall freed %d, want only its 8 weights", freed)
	}
	if _, err := os.Stat(table); err != nil {
		t.Fatalf("the shared table was removed while the second quant uses it: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Fatalf("the second quant was removed: %v", err)
	}
	freed, err = Uninstall(modelsRoot, engramDir, second)
	if err != nil {
		t.Fatalf("Uninstall second: %v", err)
	}
	if freed != 22 {
		t.Errorf("second uninstall freed %d, want 16 weights plus the 6 table", freed)
	}
	if _, err := os.Stat(table); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the shared table is still there after the last quant: %v", err)
	}
}
