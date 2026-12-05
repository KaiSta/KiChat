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

	scan, err := ScanModelFolder(dir)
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
