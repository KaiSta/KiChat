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
// missing from both places it can be.
//
// Complete or nothing is the whole answer, because half a set is not a smaller model: a
// folder that lists shard 1 of a 35 GB quant with shard 2 still downloading offers a
// model that dies at load with *expected 2 shards*, which is a worse first experience
// than an empty list.
//
// beside is the folder the first shard sits in, which is where the set normally lives.
// elsewhere is the engram folder's counterpart of that folder (Runtime.EngramDir), where the
// store installs only the read-from-disk shard: a set split across the two is still one
// complete set, because llama.cpp is handed that file by name at the start (managedShards).
// Empty elsewhere means nothing was installed outside beside.
func ShardSetSize(beside, elsewhere, prefix string, count int) (int64, bool) {
	var total int64
	for i := 1; i <= count; i++ {
		// The extension is spelled as the Hub publishes it; a set that mixed `.GGUF` with
		// `.gguf` would be two sets to a case-sensitive folder, and no publisher does.
		_, size, ok := shardFile(beside, elsewhere, ShardName(prefix, i, count))
		if !ok {
			return 0, false
		}
		total += size
	}
	return total, true
}

// shardFile is where one shard of a set sits, and how big it is: beside the first shard, or
// in the engram folder's copy of that folder when it is not there.
//
// The completion check and the uninstall both read a shard through this, so a set spread
// across the two roots cannot be complete for one and short a file for the other.
func shardFile(beside, elsewhere, name string) (path string, size int64, ok bool) {
	for _, dir := range []string{beside, elsewhere} {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		return path, info.Size(), true
	}
	return "", 0, false
}
