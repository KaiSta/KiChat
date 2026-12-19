package hub

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func writeLMStudioSettings(t *testing.T, home, folder string) {
	t.Helper()
	dir := filepath.Join(home, ".lmstudio")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	raw, err := json.Marshal(map[string]string{"downloadsFolder": folder})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), raw, 0o644); err != nil {
		t.Fatalf("write settings: %v", err)
	}
}

// TestLMStudioModelsReadsConfiguredAndDefaultFoldersButNotBundled: the configured folder
// comes first (the actual LM Studio download location), the default folder still
// contributes rows, and the bundled-models folder is left alone because those files
// belong to LM Studio itself.
func TestLMStudioModelsReadsConfiguredAndDefaultFoldersButNotBundled(t *testing.T) {
	home := t.TempDir()
	configured := filepath.Join(home, "lmstudio-models")
	writeLMStudioSettings(t, home, configured)
	quant := filepath.Join("org", "Repo-GGUF", "Q4_K_M")
	first := filepath.Join(configured, quant, "Model-Q4_K_M-00001-of-00002.gguf")
	second := filepath.Join(configured, quant, "Model-Q4_K_M-00002-of-00002.gguf")
	projector := filepath.Join(configured, "org", "Repo-GGUF", "mmproj-Model-F16.gguf")
	put(t, first, 8)
	put(t, second, 4)
	put(t, projector, 2)

	other := filepath.Join(home, ".lmstudio", "models", "other", "Other-GGUF", "Other-Q4_K_M.gguf")
	put(t, other, 5)
	bundled := filepath.Join(home, ".lmstudio", ".internal", "bundled-models", "bundled", "Bundled-GGUF", "Bundled.gguf")
	put(t, bundled, 7)

	models := LMStudioModels(home, filepath.Join(home, "store"))
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2: %+v", len(models), models)
	}
	if models[0].Path != first {
		t.Fatalf("first row = %q, want configured folder's %q", models[0].Path, first)
	}
	row := models[0]
	if row.Kind != "lmstudio-configured" || row.Folder != configured {
		t.Errorf("row source = kind %q folder %q, want configured %q", row.Kind, row.Folder, configured)
	}
	if row.Model != filepath.Join("org", "Repo-GGUF", "Q4_K_M") {
		t.Errorf("Model = %q, want quant folder under the root", row.Model)
	}
	if row.Size != 14 {
		t.Errorf("Size = %d, want 8 + 4 shards and 2 projector = 14", row.Size)
	}
	if len(row.Files) != 3 {
		t.Fatalf("Files = %v, want model, second shard and projector", row.Files)
	}
	for _, want := range []string{first, second, projector} {
		found := false
		for _, got := range row.Files {
			found = found || got == want
		}
		if !found {
			t.Errorf("Files = %v, missing %q", row.Files, want)
		}
	}
	if models[1].Path != other || models[1].Kind != "lmstudio" {
		t.Errorf("second row = %+v, want %q from lmstudio", models[1], other)
	}
	for _, model := range models {
		if model.Path == bundled {
			t.Fatal("the bundled-models folder was offered as a migratable model")
		}
	}
}

// TestLMStudioModelsDoesNotOfferTheStoreFolderAsItsOwnSource: a user who pointed LM
// Studio at KiChat's models folder must not see those models offered for migration into
// the same folder or for deletion from LM Studio.
func TestLMStudioModelsDoesNotOfferTheStoreFolderAsItsOwnSource(t *testing.T) {
	home := t.TempDir()
	storeRoot := filepath.Join(t.TempDir(), "models")
	writeLMStudioSettings(t, home, storeRoot)
	put(t, filepath.Join(storeRoot, "org", "Repo-GGUF", "Model-Q4_K_M.gguf"), 6)

	if models := LMStudioModels(home, storeRoot); len(models) != 0 {
		t.Fatalf("got %+v, want no rows when LM Studio points at the store folder", models)
	}
}

// TestMigrateLMStudioModelMovesEveryFileIntoTheStoreLayout: the migrated split set and
// its projector arrive in the store folder with the same layout, the source is gone and
// its empty folders are pruned, and the store then reports the model as installed.
func TestMigrateLMStudioModelMovesEveryFileIntoTheStoreLayout(t *testing.T) {
	home := t.TempDir()
	configured := filepath.Join(home, "lmstudio-models")
	storeRoot := filepath.Join(t.TempDir(), "models")
	writeLMStudioSettings(t, home, configured)
	quant := filepath.Join("org", "Repo-GGUF", "Q4_K_M")
	first := filepath.Join(configured, quant, "Model-Q4_K_M-00001-of-00002.gguf")
	second := filepath.Join(configured, quant, "Model-Q4_K_M-00002-of-00002.gguf")
	projector := filepath.Join(configured, "org", "Repo-GGUF", "mmproj-Model-F16.gguf")
	put(t, first, 8)
	put(t, second, 4)
	put(t, projector, 2)

	moved, err := MigrateLMStudioModel(home, storeRoot, first)
	if err != nil {
		t.Fatalf("MigrateLMStudioModel: %v", err)
	}
	if moved != 14 {
		t.Errorf("moved %d bytes, want 14", moved)
	}
	for _, source := range []string{first, second, projector} {
		if _, err := os.Stat(source); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("source %q is still there", source)
		}
	}
	if info, err := os.Stat(configured); err != nil || !info.IsDir() {
		t.Errorf("LM Studio root was removed or is not a folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(configured, "org")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("emptied source folders were not pruned: %v", err)
	}
	targetFirst := filepath.Join(storeRoot, quant, filepath.Base(first))
	targetSecond := filepath.Join(storeRoot, quant, filepath.Base(second))
	targetProjector := filepath.Join(storeRoot, "org", "Repo-GGUF", filepath.Base(projector))
	for path, wantSize := range map[string]int64{targetFirst: 8, targetSecond: 4, targetProjector: 2} {
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("target %q missing: %v", path, err)
			continue
		}
		if info.Size() != wantSize {
			t.Errorf("target %q size = %d, want %d", path, info.Size(), wantSize)
		}
	}
	installed, err := InstalledModels(storeRoot, "")
	if err != nil {
		t.Fatalf("InstalledModels: %v", err)
	}
	if len(installed) != 1 {
		t.Fatalf("installed = %+v, want one migrated model", installed)
	}
	if installed[0].Path != targetFirst || installed[0].Size != 14 || installed[0].Model != quant {
		t.Errorf("installed row = %+v, want %q at 14 bytes", installed[0], targetFirst)
	}
	if models := LMStudioModels(home, storeRoot); len(models) != 0 {
		t.Errorf("migrated source still listed: %+v", models)
	}
}

// TestMigrateLMStudioModelRefusesToOverwriteTheStore: an existing file anywhere in the
// destination set stops the migration before anything is moved, and both sides stay as
// they were.
func TestMigrateLMStudioModelRefusesToOverwriteTheStore(t *testing.T) {
	home := t.TempDir()
	configured := filepath.Join(home, "lmstudio-models")
	storeRoot := filepath.Join(t.TempDir(), "models")
	writeLMStudioSettings(t, home, configured)
	rel := filepath.Join("org", "Repo-GGUF", "Model-Q4_K_M.gguf")
	source := filepath.Join(configured, rel)
	target := filepath.Join(storeRoot, rel)
	put(t, source, 6)
	put(t, target, 9)

	_, err := MigrateLMStudioModel(home, storeRoot, source)
	if !errors.Is(err, ErrMigrateTargetExists) {
		t.Fatalf("MigrateLMStudioModel = %v, want ErrMigrateTargetExists", err)
	}
	if info, err := os.Stat(source); err != nil || info.Size() != 6 {
		t.Errorf("source changed after refused migration: %v", err)
	}
	if info, err := os.Stat(target); err != nil || info.Size() != 9 {
		t.Errorf("existing store file changed after refused migration: %v", err)
	}
}

// TestMigrateAndDeleteRefuseAPathTheyNeverListed: both bindings accept a path from the
// window, so neither may act on a file that was not in LM Studio's own folders.
func TestMigrateAndDeleteRefuseAPathTheyNeverListed(t *testing.T) {
	home := t.TempDir()
	storeRoot := filepath.Join(t.TempDir(), "models")
	outside := filepath.Join(t.TempDir(), "keep.gguf")
	put(t, outside, 3)

	if _, err := MigrateLMStudioModel(home, storeRoot, outside); !errors.Is(err, ErrNotLMStudioModel) {
		t.Errorf("Migrate of unlisted path = %v, want ErrNotLMStudioModel", err)
	}
	if _, err := DeleteLMStudioModel(home, storeRoot, outside); !errors.Is(err, ErrNotLMStudioModel) {
		t.Errorf("Delete of unlisted path = %v, want ErrNotLMStudioModel", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("an unlisted file was touched: %v", err)
	}
}

// TestMigrateCopiesASharedProjectorAndReusesItForTheSecondQuant: two quants beside one
// projector do not each own it. Migrating the first leaves the second quant and the
// projector usable in LM Studio; migrating the second reuses the store's projector and
// leaves the LM Studio folders clean.
func TestMigrateCopiesASharedProjectorAndReusesItForTheSecondQuant(t *testing.T) {
	home := t.TempDir()
	configured := filepath.Join(home, "lmstudio-models")
	storeRoot := filepath.Join(t.TempDir(), "models")
	writeLMStudioSettings(t, home, configured)
	repo := filepath.Join(configured, "org", "Repo-GGUF")
	q4 := filepath.Join(repo, "Model-Q4_K_M.gguf")
	q8 := filepath.Join(repo, "Model-Q8_0.gguf")
	projector := filepath.Join(repo, "mmproj-Model-F16.gguf")
	put(t, q4, 8)
	put(t, q8, 10)
	put(t, projector, 2)

	moved, err := MigrateLMStudioModel(home, storeRoot, q4)
	if err != nil {
		t.Fatalf("MigrateLMStudioModel(q4): %v", err)
	}
	if moved != 10 {
		t.Errorf("first migration moved %d bytes, want 8 weights + 2 copied projector", moved)
	}
	if _, err := os.Stat(q4); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("migrated quant is still in LM Studio: %v", err)
	}
	for _, kept := range []string{q8, projector} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("shared projector migration removed %q, leaving the other quant unusable: %v", kept, err)
		}
	}
	targetRepo := filepath.Join(storeRoot, "org", "Repo-GGUF")
	for _, target := range []string{filepath.Join(targetRepo, filepath.Base(q4)), filepath.Join(targetRepo, filepath.Base(projector))} {
		if _, err := os.Stat(target); err != nil {
			t.Errorf("target %q missing after first migration: %v", target, err)
		}
	}

	moved, err = MigrateLMStudioModel(home, storeRoot, q8)
	if err != nil {
		t.Fatalf("MigrateLMStudioModel(q8): %v", err)
	}
	if moved != 10 {
		t.Errorf("second migration moved %d bytes, want the 10-byte quant and a reused projector", moved)
	}
	for _, gone := range []string{q8, projector} {
		if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("source %q survived the second migration", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(configured, "org")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("emptied source folders were not pruned: %v", err)
	}
	installed, err := InstalledModels(storeRoot, "")
	if err != nil {
		t.Fatalf("InstalledModels: %v", err)
	}
	if len(installed) != 2 {
		t.Fatalf("installed = %+v, want both quant rows", installed)
	}
	for name, wantSize := range map[string]int64{"Model-Q4_K_M.gguf": 10, "Model-Q8_0.gguf": 12} {
		found := false
		for _, row := range installed {
			if row.Name == name {
				found = true
				if row.Size != wantSize {
					t.Errorf("installed %s size = %d, want %d", row.Name, row.Size, wantSize)
				}
			}
		}
		if !found {
			t.Errorf("installed rows %+v missing %s", installed, name)
		}
	}
}

// TestDeleteLMStudioModelKeepsAProjectorAnotherQuantStillUses: two quants beside one
// projector do not each own it. Deleting the first quant removes only its weights; the
// second deletion then takes its weights and the projector.
func TestDeleteLMStudioModelKeepsAProjectorAnotherQuantStillUses(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".lmstudio", "models")
	repo := filepath.Join(root, "org", "Repo-GGUF")
	q4 := filepath.Join(repo, "Model-Q4_K_M.gguf")
	q8 := filepath.Join(repo, "Model-Q8_0.gguf")
	projector := filepath.Join(repo, "mmproj-Model-F16.gguf")
	put(t, q4, 8)
	put(t, q8, 10)
	put(t, projector, 2)

	freed, err := DeleteLMStudioModel(home, filepath.Join(home, "store"), q4)
	if err != nil {
		t.Fatalf("DeleteLMStudioModel(q4): %v", err)
	}
	if freed != 8 {
		t.Errorf("freed %d bytes, want 8", freed)
	}
	if _, err := os.Stat(q4); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleted quant is still there: %v", err)
	}
	for _, kept := range []string{q8, projector} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("shared file %q was removed: %v", kept, err)
		}
	}

	freed, err = DeleteLMStudioModel(home, filepath.Join(home, "store"), q8)
	if err != nil {
		t.Fatalf("DeleteLMStudioModel(q8): %v", err)
	}
	if freed != 12 {
		t.Errorf("freed %d bytes, want 10 + 2", freed)
	}
	for _, gone := range []string{q8, projector} {
		if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("file %q survived its model's deletion", gone)
		}
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		t.Errorf("LM Studio root was removed or is not a folder: %v", err)
	}
}
