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
	file := update.Files[0]
	if file.Repo != "org/repo" || file.Revision != "main" || file.Path != "Model-Q4_K_M.gguf" ||
		file.TargetDir != "" || file.Size != 4 || file.Digest != digest {
		t.Errorf("file = %s, want the repository's main file with its digest", hubJSON(t, file))
	}
}
