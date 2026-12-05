package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// SplitShard reads the suffix a split GGUF carries — `-00002-of-00003` before the
// extension — and returns the name before it, this file's 1-based index, and how many
// shards the set has.
//
// It is the one place this app knows a model can be more than one file: the folder scan
// and the store's set expansion both read the name through it, so a publisher's naming
// rule can never be right in one and wrong in the other. llama.cpp takes the first shard
// and loads the rest from the same folder by name, which is why the index matters and a
// count on its own does not.
//
// The numbers are fixed five digits, which is what keeps a name that merely contains
// `-of-` (`Llama-3-of-2026.gguf`) out of it, and why the tail is measured rather than
// split on the marker.
func SplitShard(name string) (prefix string, index, count int, ok bool) {
	if len(name) <= len(".gguf") || !strings.EqualFold(name[len(name)-len(".gguf"):], ".gguf") {
		return "", 0, 0, false
	}
	base := name[:len(name)-len(".gguf")]
	at := strings.LastIndex(base, "-of-")
	if at < 0 || len(base)-at != len("-of-")+5 {
		return "", 0, 0, false
	}
	count, err := strconv.Atoi(base[at+len("-of-"):])
	if err != nil || count <= 0 {
		return "", 0, 0, false
	}
	// The five digits before the marker are the index, with the dash that introduces them.
	start := at - 5
	if start < 1 || base[start-1] != '-' {
		return "", 0, 0, false
	}
	index, err = strconv.Atoi(base[start:at])
	if err != nil || index <= 0 || index > count {
		return "", 0, 0, false
	}
	return base[:start-1], index, count, true
}

// IsSplitShard reports whether a file name is one shard of a split GGUF.
func IsSplitShard(name string) bool {
	_, _, _, ok := SplitShard(name)
	return ok
}

// ShardName is the name one shard of a set carries: the prefix, the index and the total,
// five digits each. It is the inverse of SplitShard, so a caller that knows a set's
// prefix can name the files it owns — the folder scan checks them, and cancelling a set
// deletes them.
func ShardName(prefix string, index, count int) string {
	return fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, index, count)
}

// ShardSetSize is what a split set takes on disk, and false when any of its shards is
// missing from dir.
//
// Complete or nothing is the whole answer, because half a set is not a smaller model: a
// folder that lists shard 1 of a 35 GB quant with shard 2 still downloading offers a
// model that dies at load with *expected 2 shards*, which is a worse first experience
// than an empty list.
func ShardSetSize(dir, prefix string, count int) (int64, bool) {
	var total int64
	for i := 1; i <= count; i++ {
		// The extension is spelled as the Hub publishes it; a set that mixed `.GGUF` with
		// `.gguf` would be two sets to a case-sensitive folder, and no publisher does.
		info, err := os.Stat(filepath.Join(dir, ShardName(prefix, i, count)))
		if err != nil {
			return 0, false
		}
		total += info.Size()
	}
	return total, true
}
