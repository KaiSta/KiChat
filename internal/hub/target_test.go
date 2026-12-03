package hub

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestTargetPathKeepsTheOrgRepoLayout: the file lands where every other tool already
// looks. `<dir>/<org>/<repo>/` is Hugging Face's layout, LM Studio's, and what the folder
// scan renders as `org/repo` — so an installed model is listed under the name it has
// upstream instead of a folder scheme this app invented.
func TestTargetPathKeepsTheOrgRepoLayout(t *testing.T) {
	dir := filepath.Join(string(filepath.Separator), "models")
	got, err := TargetPath(dir, "unsloth/Qwen3-8B-GGUF", "Qwen3-8B-Q4_K_M.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	want := filepath.Join(dir, "unsloth", "Qwen3-8B-GGUF", "Qwen3-8B-Q4_K_M.gguf")
	if got != want {
		t.Errorf("TargetPath = %q, want %q", got, want)
	}
}

// TestTargetPathKeepsSubdirectories: two files in one repository may share a base name,
// and flattening them would make one download overwrite the other's bytes.
func TestTargetPathKeepsSubdirectories(t *testing.T) {
	dir := t.TempDir()
	got, err := TargetPath(dir, "org/repo", "q4/model.gguf")
	if err != nil {
		t.Fatalf("TargetPath: %v", err)
	}
	if want := filepath.Join(dir, "org", "repo", "q4", "model.gguf"); got != want {
		t.Errorf("TargetPath = %q, want %q", got, want)
	}
}

// TestTargetPathSanitisesOnlyWhatAFilesystemRefuses: the file name is the model, so
// nothing is lowercased or shortened — but a character Windows reserves, a leading dot
// that would hide the file, and a device name that cannot be created at all are changed.
func TestTargetPathSanitisesOnlyWhatAFilesystemRefuses(t *testing.T) {
	dir := t.TempDir()
	cases := []struct{ repo, path, wantFile string }{
		{"org/repo", "Qwen3-8B-Q4_K_M.gguf", "Qwen3-8B-Q4_K_M.gguf"},
		{"org/repo", "a:b?.gguf", "a_b_.gguf"},
		{"org/repo", "con.gguf", "_con.gguf"},
		{"org/repo", "trailing dots...", "trailing dots"},
	}
	for _, tc := range cases {
		got, err := TargetPath(dir, tc.repo, tc.path)
		if err != nil {
			t.Fatalf("TargetPath(%q): %v", tc.path, err)
		}
		if filepath.Base(got) != tc.wantFile {
			t.Errorf("TargetPath(%q) = %q, want the file named %q", tc.path, filepath.Base(got), tc.wantFile)
		}
	}
}

// TestTargetPathRefusesEscapesAndNonsense: a path that climbs out of the target, a
// repository that is not `org/name`, and an empty folder are refused rather than
// resolved, because the alternative is writing a model into somebody's home directory.
func TestTargetPathRefusesEscapesAndNonsense(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ name, dir, repo, path string }{
		{"no folder", "", "org/repo", "m.gguf"},
		{"a relative folder", "models", "org/repo", "m.gguf"},
		{"a bare repository", dir, "repo", "m.gguf"},
		{"an escape", dir, "org/repo", "../m.gguf"},
		{"a nested escape", dir, "org/repo", "sub/../../m.gguf"},
		{"no path", dir, "org/repo", ""},
		{"a dot", dir, "org/repo", "."},
	} {
		if got, err := TargetPath(tc.dir, tc.repo, tc.path); err == nil {
			t.Errorf("%s: TargetPath = %q, want an error", tc.name, got)
		}
	}
}

// TestDownloadIDIsRepositoryAndPath: two revisions of one file write to the same local
// path, so the queue's key must not include the revision — otherwise one download would
// overwrite the other's bytes.
func TestDownloadIDIsRepositoryAndPath(t *testing.T) {
	a := DownloadID("org/repo", "m.gguf")
	b := DownloadID("org/repo", "m.gguf")
	if a != b {
		t.Fatal("the same file got two ids")
	}
	if !strings.Contains(a, "org/repo") || !strings.Contains(a, "m.gguf") {
		t.Errorf("id = %q, want the repository and the path in it", a)
	}
	if DownloadID("org/repo", "other.gguf") == a {
		t.Error("two files of one repository got the same id")
	}
}
