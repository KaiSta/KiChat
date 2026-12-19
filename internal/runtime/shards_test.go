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

// splitSet is the layout the engram tests share: a two-shard Qwen4 set whose second shard
// is the read-from-disk table in the engram folder, and a projector beside the first.
type splitSet struct {
	modelsRoot, engramDir string
	first, second         string
	projector             string
}

func newSplitSet(t *testing.T) splitSet {
	t.Helper()
	root := t.TempDir()
	quant := filepath.Join("unsloth", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M")
	set := splitSet{
		modelsRoot: filepath.Join(root, "models"),
		engramDir:  filepath.Join(root, "engram"),
		projector:  filepath.Join(root, "models", "mmproj-F16.gguf"),
	}
	set.first = filepath.Join(set.modelsRoot, quant, "Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf")
	set.second = filepath.Join(set.engramDir, quant, "Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf")
	return set
}

// writeTestFile puts a file where the set expects it, creating the folder a shard needs.
func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// splitSetHeader is a GGUF header naming these tensors and nothing else: enough for the probe
// to answer about heads and the table, without a weight.
func splitSetHeader(tensors ...string) []byte {
	return ggufTensors(3, tensors,
		kvString("general.architecture", "qwen3moe"),
		kvU32("qwen3moe.block_count", 48))
}

// TestLazyTableSizeAsksTheLastShard: the start pins the engram tensor only when the set
// really has one and the file is there — beside the model or in the engram folder — because
// a set of ordinary shards has nothing to keep off the card.
func TestLazyTableSizeAsksTheLastShard(t *testing.T) {
	set := newSplitSet(t)
	weights := splitSetHeader("token_embd.weight")
	table := splitSetHeader("per_layer_token_embd.weight")

	writeTestFile(t, set.first, weights)
	if got := LazyTableSize(set.first, set.modelsRoot, set.engramDir); got != 0 {
		t.Fatalf("no second shard is installed, yet the table is %d bytes", got)
	}
	writeTestFile(t, set.second, table)
	if got, want := LazyTableSize(set.first, set.modelsRoot, set.engramDir), int64(len(table)); got != want {
		t.Fatalf("the table in the engram folder = %d bytes, want the shard's %d", got, want)
	}

	// The same set installed whole: beside the model is the other place a shard lives.
	if err := os.Remove(set.second); err != nil {
		t.Fatalf("remove the engram copy: %v", err)
	}
	beside := filepath.Join(filepath.Dir(set.first), filepath.Base(set.second))
	writeTestFile(t, beside, table)
	if got, want := LazyTableSize(set.first, set.modelsRoot, set.engramDir), int64(len(table)); got != want {
		t.Errorf("the table beside the model = %d bytes, want %d", got, want)
	}

	// Ordinary shards are not a table: nothing to keep in system RAM.
	writeTestFile(t, beside, weights)
	if got := LazyTableSize(set.first, set.modelsRoot, set.engramDir); got != 0 {
		t.Errorf("a last shard of weights = %d bytes of table, want none", got)
	}

	// A single file is not a set, and has no second shard to ask about.
	solo := filepath.Join(filepath.Dir(set.first), "Solo-Q4_K_M.gguf")
	writeTestFile(t, solo, table)
	if got := LazyTableSize(solo, set.modelsRoot, set.engramDir); got != 0 {
		t.Errorf("a single file = %d bytes of table, want none", got)
	}
}

// TestSharedEngramTableCompletesASplitSet: ISTA-DASLab publishes a quant as shard 1
// of 2 and keeps one shared table in ngram/ for every quant. The scan must list the
// quant with the table counted, hide the table, and the start must find the table for
// --shard and for the CPU pin.
func TestSharedEngramTableCompletesASplitSet(t *testing.T) {
	root := t.TempDir()
	engram := t.TempDir()
	repo := filepath.Join(root, "ISTA-DASLab", "Qwen4-35B-A3B-GSQ-RCO-GGUF")
	weights := filepath.Join(repo, "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf")
	table := filepath.Join(repo, "ngram", "Qwen4-35B-A3B-ngram-Q8_0.gguf")
	bigger := filepath.Join(repo, "ngram", "Qwen4-35B-A3B-ngram-BF16.gguf")
	other := filepath.Join(repo, "ngram", "Other-7B-ngram-Q8_0.gguf")
	tableData := splitSetHeader("per_layer_token_embd.weight")
	writeTestFile(t, weights, make([]byte, 10))
	writeTestFile(t, table, tableData)
	writeTestFile(t, bigger, append(append([]byte{}, tableData...), make([]byte, 100)...))
	writeTestFile(t, other, make([]byte, 5))

	scan, err := ScanModelFolder(root, "")
	if err != nil {
		t.Fatalf("ScanModelFolder: %v", err)
	}
	if len(scan.Files) != 1 {
		t.Fatalf("files = %+v, want the quant once and no table row", scan.Files)
	}
	if got := scan.Files[0].Path; got != weights {
		t.Errorf("listed %q, want the first shard %q", got, weights)
	}
	if want := int64(10 + len(tableData)); scan.Files[0].Size != want {
		t.Errorf("set size = %d, want %d", scan.Files[0].Size, want)
	}

	// The smaller matching table is the set's companion; the larger BF16 table and the
	// other model's table are not part of this model.
	files := ModelFiles(weights, root, "")
	if len(files) != 2 || files[1] != table {
		t.Errorf("ModelFiles = %v, want weights and %s only", files, table)
	}
	if got, want := LazyTableSize(weights, root, ""), int64(len(tableData)); got != want {
		t.Errorf("LazyTableSize = %d, want the table's %d", got, want)
	}
	if got, ok := ModelSetSize(weights, root, ""); !ok || got != int64(10+len(tableData)) {
		t.Errorf("ModelSetSize = %d, %v; want the complete set", got, ok)
	}
	if got := CardBytes(weights, "", "", root, "", false); got != int64(10+len(tableData)) {
		t.Errorf("CardBytes with the table on the card = %d, want the whole set", got)
	}
	if got := CardBytes(weights, "", "", root, "", true); got != 10 {
		t.Errorf("CardBytes with the table on the CPU = %d, want the weights only", got)
	}

	// The same table in the configured engram folder is still found, and removing it
	// leaves the quant incomplete rather than offering a model that cannot load.
	if err := os.Remove(table); err != nil {
		t.Fatalf("remove table: %v", err)
	}
	moved := filepath.Join(engram, "ISTA-DASLab", "Qwen4-35B-A3B-GSQ-RCO-GGUF", "ngram", filepath.Base(table))
	writeTestFile(t, moved, tableData)
	if got, ok := ModelSetSize(weights, root, engram); !ok || got != int64(10+len(tableData)) {
		t.Errorf("ModelSetSize with the table in engram = %d, %v; want complete", got, ok)
	}
	if got := LazyTableSize(weights, root, engram); got != int64(len(tableData)) {
		t.Errorf("LazyTableSize in the engram folder = %d, want %d", got, len(tableData))
	}
	if got := CardBytes(weights, "", "", root, engram, true); got != 10 {
		t.Errorf("CardBytes with the moved table pinned = %d, want the weights only", got)
	}
	if files := ModelFiles(weights, root, engram); len(files) != 2 || files[1] != moved {
		t.Errorf("ModelFiles with the moved table = %v, want weights and %s", files, moved)
	}
	if scan, err := ScanModelFolder(root, engram); err != nil || len(scan.Files) != 1 || scan.Files[0].Path != weights {
		t.Errorf("ScanModelFolder with the moved table = %+v, %v; want the quant once", scan, err)
	}
	if err := os.Remove(moved); err != nil {
		t.Fatalf("remove moved table: %v", err)
	}
	// With Q8_0 gone the larger matching BF16 table is the fallback, not a missing
	// companion; only removing every matching table makes the set incomplete.
	if got, ok := ModelSetSize(weights, root, engram); !ok || got != int64(10+len(tableData)+100) {
		t.Errorf("ModelSetSize after removing Q8_0 = %d, %v; want the BF16 fallback", got, ok)
	}
	if err := os.Remove(bigger); err != nil {
		t.Fatalf("remove BF16 table: %v", err)
	}
	if _, ok := ModelSetSize(weights, root, engram); ok {
		t.Error("a set with no matching table is still reported complete")
	}
	if got := CardBytes(weights, "", "", root, engram, false); got != 0 {
		t.Errorf("CardBytes of an incomplete set = %d, want 0", got)
	}
}

// TestSharedEngramTableInAQuantSubfolder: a publisher may keep each quant's table in
// the quant's own folder; the search includes that folder as well as the repo root.
func TestSharedEngramTableInAQuantSubfolder(t *testing.T) {
	root := t.TempDir()
	quant := filepath.Join(root, "org", "Qwen4-35B-A3B-GGUF", "UD-Q4_K_M")
	weights := filepath.Join(quant, "Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf")
	table := filepath.Join(quant, "ngram", "Qwen4-35B-A3B-ngram-Q8_0.gguf")
	tableData := splitSetHeader("per_layer_token_embd.weight")
	writeTestFile(t, weights, make([]byte, 10))
	writeTestFile(t, table, tableData)

	if got, ok := ModelSetSize(weights, root, ""); !ok || got != int64(10+len(tableData)) {
		t.Errorf("ModelSetSize = %d, %v; want the quant and its own ngram table", got, ok)
	}
	files := ModelFiles(weights, root, "")
	if len(files) != 2 || files[1] != table {
		t.Errorf("ModelFiles = %v, want weights and %s", files, table)
	}
}

// TestModelFilesIncludesTheDFlashDrafter: an uninstall has to delete the drafter with
// the model, including one at the repository root above a quant subfolder.
func TestModelFilesIncludesTheDFlashDrafter(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "meta-models", "Muse-Glimmer-1.5-30B-GGUF")
	model := filepath.Join(repo, "UD-Q4_K_M", "Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf")
	drafter := filepath.Join(repo, "dflash-Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf")
	writeTestFile(t, model, make([]byte, 10))
	writeTestFile(t, drafter, make([]byte, 4))

	files := ModelFiles(model, root, "")
	if len(files) != 2 || files[0] != model || files[1] != drafter {
		t.Errorf("ModelFiles = %v, want the model and %s", files, drafter)
	}
}
