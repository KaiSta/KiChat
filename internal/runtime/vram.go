package runtime

import (
	"os"
	"path/filepath"
	"strings"
)

// CardBytes is what a start asks the device for before the KV cache: the model's weights
// and its projector, less the engram table when the start pins that to the CPU.
//
// A single file counts as itself; a split set counts every shard, wherever the engram folder
// put it. An incomplete set answers 0: a number that is not known must not become a figure a
// start is refused on.
func CardBytes(modelPath, mmproj, modelsRoot, engramDir string, tableOnCPU bool) int64 {
	path := strings.TrimSpace(modelPath)
	if path == "" {
		return 0
	}
	dir := filepath.Dir(path)
	prefix, _, count, split := SplitShard(filepath.Base(path))
	var total int64
	if split && count > 1 {
		elsewhere := EngramCounterpart(modelsRoot, dir, engramDir)
		size, complete := ShardSetSize(dir, elsewhere, prefix, count)
		if !complete {
			return 0
		}
		total = size
		if tableOnCPU {
			// The pin takes the set's last shard off the card, and only a shard whose header
			// really carries the table can be pinned: the same probe answers both, so a set
			// of ordinary shards subtracts nothing.
			total -= LazyTableSize(path, modelsRoot, engramDir)
		}
	} else {
		info, err := os.Stat(path)
		if err != nil {
			return 0
		}
		total = info.Size()
	}
	if p := strings.TrimSpace(mmproj); p != "" {
		if info, err := os.Stat(p); err == nil {
			total += info.Size()
		}
	}
	return total
}

// DeviceShortfall is by how many bytes a start asks the device for beyond the room it has,
// and 0 when the start does not force the whole model onto the card, when nothing was
// measured, or when it fits.
//
// Only OffloadAll makes every layer a request instead of a preference: the fitting mode puts
// what does not fit into system RAM by design, so refusing it would turn a slow start into no
// start. A free figure of 0 is "no device reported", never "no memory" — the CPU-only build
// says that on every machine, and a card that was not read is not a card that is full.
//
// The margin is the room a placement keeps beside the weights, added to what the start needs
// rather than subtracted from the free memory, so the two numbers in the caller's sentence
// stay the ones the panel shows.
func DeviceShortfall(offload string, need, free, margin int64) int64 {
	if offload != OffloadAll || free <= 0 || need <= 0 {
		return 0
	}
	if short := need + margin - free; short > 0 {
		return short
	}
	return 0
}
