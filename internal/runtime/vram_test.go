package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCardBytesCountsWhatTheStartAsksFor: the figure the guard compares is the set's weights
// and the projector, less the engram table when the start pins it — a table kept in system
// RAM must not make a start look like it needs the card.
func TestCardBytesCountsWhatTheStartAsksFor(t *testing.T) {
	set := newSplitSet(t)
	table := splitSetHeader("per_layer_token_embd.weight")
	writeTestFile(t, set.first, make([]byte, 1000))
	writeTestFile(t, set.second, table)
	writeTestFile(t, set.projector, make([]byte, 100))

	if got, want := CardBytes(set.first, set.projector, "", set.modelsRoot, set.engramDir, false), int64(1000+len(table)+100); got != want {
		t.Errorf("a set with its table on the card = %d, want %d", got, want)
	}
	if got, want := CardBytes(set.first, set.projector, "", set.modelsRoot, set.engramDir, true), int64(1000+100); got != want {
		t.Errorf("a set whose table is pinned = %d, want %d (the table must not count)", got, want)
	}
	// A single file is its own footprint, and has no table to subtract.
	if got, want := CardBytes(set.projector, "", "", set.modelsRoot, set.engramDir, true), int64(100); got != want {
		t.Errorf("a single file with nothing pinned = %d, want %d", got, want)
	}
	// A DFlash drafter loaded beside the model is part of what the start asks the card
	// for, exactly like the projector.
	draft := filepath.Join(t.TempDir(), "dflash-model-Q4_K.gguf")
	writeTestFile(t, draft, make([]byte, 40))
	if got, want := CardBytes(set.first, set.projector, draft, set.modelsRoot, set.engramDir, true), int64(1000+100+40); got != want {
		t.Errorf("a set with a drafter = %d, want %d", got, want)
	}

	// An incomplete set is not measured: a figure that is not known must not be compared.
	if err := os.Remove(set.second); err != nil {
		t.Fatalf("remove the second shard: %v", err)
	}
	if got := CardBytes(set.first, set.projector, "", set.modelsRoot, set.engramDir, false); got != 0 {
		t.Errorf("a set with a shard missing = %d, want 0", got)
	}
}

// TestDeviceShortfallOnlyForTheWholeModel: only a start that puts every layer on the card is
// refused, and only on a number that was measured — the fitting mode spills into system RAM
// by design, and a machine with no device reading is not a machine with no memory.
func TestDeviceShortfallOnlyForTheWholeModel(t *testing.T) {
	const GiB = int64(1) << 30
	cases := []struct {
		name    string
		offload string
		need    int64
		free    int64
		margin  int64
		want    int64
	}{
		{"everything forced and too big", OffloadAll, 36 * GiB, 20 * GiB, GiB, 17 * GiB},
		{"everything forced and it fits", OffloadAll, 14 * GiB, 20 * GiB, GiB, 0},
		{"exactly the free memory less the margin", OffloadAll, 19 * GiB, 20 * GiB, GiB, 0},
		{"fitting is never refused", "auto", 36 * GiB, 20 * GiB, GiB, 0},
		{"the card is off", OffloadOff, 36 * GiB, 20 * GiB, GiB, 0},
		{"no device was read", OffloadAll, 36 * GiB, 0, GiB, 0},
		{"nothing was measured", OffloadAll, 0, 20 * GiB, GiB, 0},
	}
	for _, c := range cases {
		if got := DeviceShortfall(c.offload, c.need, c.free, c.margin); got != c.want {
			t.Errorf("%s: DeviceShortfall = %d, want %d", c.name, got, c.want)
		}
	}
}
