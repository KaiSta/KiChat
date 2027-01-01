package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kichat/internal/hub"
)

// TestHubInstalledWithoutAFolderSendsAnEmptyListNotNull: the store's folder appears at
// the first install, so before that the Installed tab gets an empty list, not an error
// from a folder that was never made.
func TestHubInstalledWithoutAFolderSendsAnEmptyListNotNull(t *testing.T) {
	a := hubTestApp(t)

	models, err := a.HubInstalled()
	if err != nil {
		t.Fatalf("HubInstalled: %v", err)
	}
	if body := hubJSON(t, models); body != "[]" {
		t.Errorf("body = %s, want []", body)
	}
}

// TestHubInstalledUpdatesSendsAnEmptyListNotNull: the Installed tab maps over this
// answer, so a store with no models must receive [] rather than null.
func TestHubInstalledUpdatesSendsAnEmptyListNotNull(t *testing.T) {
	a := hubTestApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	updates, err := a.HubInstalledUpdates()
	if err != nil {
		t.Fatalf("HubInstalledUpdates: %v", err)
	}
	if updates == nil {
		t.Fatal("updates is a nil slice, which reaches the view as null")
	}
	if body := hubJSON(t, updates); body != "[]" {
		t.Errorf("body = %s, want []", body)
	}
}

// TestHubInstalledUpdatesOffersTheChangedFile: an installed model whose repository now
// has a different file is one update, carrying the exact download request the queue takes.
func TestHubInstalledUpdatesOffersTheChangedFile(t *testing.T) {
	a := hubTestApp(t)
	path := filepath.Join(a.hubDownloadDir(), "org", "repo", "Model-Q4_K_M.gguf")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("d", 64)
	srv := hubTreeServer(t, map[string]string{
		"org/repo": `[{"type":"file","path":"Model-Q4_K_M.gguf","size":4,"lfs":{"size":4,"sha256":"` + strings.Repeat("d", 64) + `"}}]`,
	})
	defer srv.Close()
	a.hubAPI = hub.NewClient(hub.WithBaseURL(srv.URL))

	updates, err := a.HubInstalledUpdates()
	if err != nil {
		t.Fatalf("HubInstalledUpdates: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %s, want one row", hubJSON(t, updates))
	}
	update := updates[0]
	if update.Path != path || update.Size != 4 || len(update.Files) != 1 {
		t.Fatalf("update = %s, want %q with one 4-byte file", hubJSON(t, update), path)
	}
	if update.Remove == nil || len(update.Remove) != 0 {
		t.Errorf("remove = %v, want a non-nil empty list", update.Remove)
	}
	file := update.Files[0]
	if file.Repo != "org/repo" || file.Revision != "main" || file.Path != "Model-Q4_K_M.gguf" ||
		file.TargetDir != "" || file.Size != 4 || file.Digest != digest {
		t.Errorf("file = %s, want the repository's main file with its digest", hubJSON(t, file))
	}
}

// TestHubCleanupModelUpdateRemovesOldFileAfterNewFileLands: the bridge refuses to delete
// the old file until the new file has the expected size, then reports the freed bytes.
func TestHubCleanupModelUpdateRemovesOldFileAfterNewFileLands(t *testing.T) {
	a := hubTestApp(t)
	dir := filepath.Join(a.hubDownloadDir(), "org", "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(dir, "Old-Q4_K_M.gguf")
	if err := os.WriteFile(oldPath, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	update := HubModelUpdate{
		Path: oldPath,
		Size: 8,
		Files: []HubDownloadSpec{{
			Repo: "org/repo", Revision: "main", Path: "New-Q4_K_M.gguf", Size: 8,
		}},
		Remove: []string{oldPath},
	}
	if got, err := a.HubCleanupModelUpdate(update); err != nil || got.Done || got.Freed != 0 {
		t.Fatalf("cleanup before new file = %+v, %v, want done=false", got, err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("old file left before the new file landed: %v", err)
	}
	newPath := filepath.Join(dir, "New-Q4_K_M.gguf")
	if err := os.WriteFile(newPath, []byte("newbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := a.HubCleanupModelUpdate(update)
	if err != nil || !got.Done || got.Freed != 3 {
		t.Fatalf("cleanup = %+v, %v, want done=true and 3 freed", got, err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Errorf("old file still exists after cleanup: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Errorf("new file missing after cleanup: %v", err)
	}
}
