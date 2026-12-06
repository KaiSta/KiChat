package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSplitShardReadsTheSuffix: the name is the only place the app learns that a model is
// several files, so every spelling that is a shard is one, and every name that merely
// contains `-of-` is not.
func TestSplitShardReadsTheSuffix(t *testing.T) {
	cases := []struct {
		name       string
		wantPrefix string
		wantIndex  int
		wantCount  int
		wantOK     bool
	}{
		{"Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00003.gguf", "Qwen4-35B-A3B-UD-Q4_K_M", 2, 3, true},
		{"M-00001-of-00002.GGUF", "M", 1, 2, true},
		{"M-00001-of-00002.gguf", "M", 1, 2, true},
		{"Llama-3-of-2026.gguf", "", 0, 0, false},
		{"M-00003-of-00002.gguf", "", 0, 0, false},
		{"M-00000-of-00002.gguf", "", 0, 0, false},
		{"M-1-of-2.gguf", "", 0, 0, false},
		{"model.gguf", "", 0, 0, false},
	}
	for _, tc := range cases {
		prefix, index, count, ok := SplitShard(tc.name)
		if ok != tc.wantOK || prefix != tc.wantPrefix || index != tc.wantIndex || count != tc.wantCount {
			t.Errorf("SplitShard(%q) = %q, %d, %d, %v; want %q, %d, %d, %v",
				tc.name, prefix, index, count, ok, tc.wantPrefix, tc.wantIndex, tc.wantCount, tc.wantOK)
		}
	}
}

// TestScanListsASplitSetOnce is the rule the folder list needs to stop offering a 23 GB
// shard that cannot load: the set appears as its first shard, at the whole set's size, and
// a set with a shard missing is not offered at all.
func TestScanListsASplitSetOnce(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, size int) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("Whole-00001-of-00002.gguf", 10)
	write("Whole-00002-of-00002.gguf", 5)
	write("Gap-00001-of-00002.gguf", 7)
	write("Solo-Q4_K_M.gguf", 3)

	scan, err := ScanModelFolder(dir, "")
	if err != nil {
		t.Fatalf("ScanModelFolder: %v", err)
	}
	if len(scan.Files) != 2 {
		t.Fatalf("files = %+v, want the whole set once and the single file", scan.Files)
	}
	for _, file := range scan.Files {
		if file.Name == "Solo-Q4_K_M.gguf" {
			continue
		}
		if file.Name != "Whole-00001-of-00002.gguf" {
			t.Errorf("listed %q, want the set's first shard", file.Name)
		}
		if file.Size != 15 {
			t.Errorf("set size = %d, want every shard summed (15)", file.Size)
		}
	}
}

// TestScanFindsAShardInTheEngramFolder: the store installs a set's read-from-disk shard in
// the engram folder, under the same repository layout, so a set split across the two roots
// is complete and has to be listed. Measured on a Qwen4 install with shard 1 in the models
// folder and shard 2 on another disk: the list dropped the model entirely, and the picker
// offered nothing to start.
func TestScanFindsAShardInTheEngramFolder(t *testing.T) {
	root := t.TempDir()
	engram := t.TempDir()
	nested := filepath.Join("unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M")
	write := func(dir, name string, size int) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write(filepath.Join(root, nested), "Qwen4-00001-of-00002.gguf", 10)
	write(filepath.Join(engram, nested), "Qwen4-00002-of-00002.gguf", 5)

	// With no engram folder the set is still incomplete: shard 2 is not beside its sibling,
	// so shard 1 cannot load and is not offered.
	scan, err := ScanModelFolder(root, "")
	if err != nil {
		t.Fatalf("ScanModelFolder: %v", err)
	}
	if len(scan.Files) != 0 {
		t.Fatalf("files = %+v with no engram folder, want none", scan.Files)
	}

	scan, err = ScanModelFolder(root, engram)
	if err != nil {
		t.Fatalf("ScanModelFolder: %v", err)
	}
	if len(scan.Files) != 1 {
		t.Fatalf("files = %+v, want the set once", scan.Files)
	}
	if got := scan.Files[0].Name; got != "Qwen4-00001-of-00002.gguf" {
		t.Errorf("listed %q, want the first shard", got)
	}
	if scan.Files[0].Size != 15 {
		t.Errorf("set size = %d, want both shards summed (15)", scan.Files[0].Size)
	}
}

// TestEngramCounterpartCarriesTheLayoutOrSaysNothing pins the one rule the folder scan and
// the start share: a folder under the models root has a counterpart under the engram folder
// at the same relative path, and anything else has none — rather than a path that would be
// looked in for a file that cannot be there.
func TestEngramCounterpartCarriesTheLayoutOrSaysNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "models")
	engram := filepath.Join(t.TempDir(), "engram")
	nested := filepath.Join(root, "unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M")

	want := filepath.Join(engram, "unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M")
	if got := EngramCounterpart(root, nested, engram); got != want {
		t.Errorf("EngramCounterpart = %q, want %q", got, want)
	}

	cases := []struct {
		name, dir, engram string
	}{
		{"no folder set", nested, ""},
		{"a blank folder", nested, "   "},
		{"the models root itself", root, engram},
		{"a folder outside the root", filepath.Join(t.TempDir(), "elsewhere"), engram},
	}
	for _, tc := range cases {
		if got := EngramCounterpart(root, tc.dir, tc.engram); got != "" {
			t.Errorf("%s: EngramCounterpart = %q, want no counterpart", tc.name, got)
		}
	}

	// Outside the root is what the guard is about, not the spelling of the name: a folder
	// whose name merely starts with two dots is one more folder under the root.
	if got, want := EngramCounterpart(root, filepath.Join(root, "..cache"), engram), filepath.Join(engram, "..cache"); got != want {
		t.Errorf("a folder named ..cache: EngramCounterpart = %q, want %q", got, want)
	}
}
