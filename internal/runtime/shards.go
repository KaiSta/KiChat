package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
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

// ModelFiles lists every file one installed model occupies: the shards of a split set —
// beside the first shard, or in the engram folder's copy of that folder — the projector
// and the DFlash drafter that sit beside it.
//
// It is what an uninstall deletes, so a set installed across two roots leaves nothing behind,
// and a folder holding two quants of one model loses only the one that was asked for. The
// first path is always the file itself: the one a start names.
func ModelFiles(path, modelsRoot, engramDir string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return []string{}
	}
	files := []string{path}
	prefix, index, count, ok := SplitShard(filepath.Base(path))
	if ok && index == 1 && count > 1 {
		for i := 2; i <= count; i++ {
			if member, _, ok := setMember(path, prefix, count, i, modelsRoot, engramDir); ok {
				files = append(files, member)
			}
		}
	}
	// A projector or DFlash drafter belongs to the model it was installed with: the
	// store puts one beside the model file, and for a quant in its own folder
	// (`UD-Q4_K_M/`) at the repository root above it. An uninstall that left one behind
	// would keep a gigabyte for a model that is gone.
	for _, kind := range []func(string) bool{IsProjector, IsDrafter} {
		found := matchCompanionIn(filepath.Dir(path), path, kind)
		if found == "" && modelsRoot != "" {
			repoRoot := filepath.Dir(filepath.Dir(path))
			if strings.HasPrefix(repoRoot, filepath.Clean(modelsRoot)+string(filepath.Separator)) {
				found = matchCompanionIn(repoRoot, path, kind)
			}
		}
		if found != "" {
			files = append(files, found)
		}
	}
	return files
}

// LazyTableSize is the size of the split set's read-from-disk table, 0 when the set has
// none: its last shard is not installed — beside the model, or in the engram folder's copy
// of that folder — or that shard's header carries no per-layer token embedding.
//
// It is the question a start asks before pinning that tensor to the CPU. The store's
// placement counts the table as absent from the card (Resident excludes LazyBytes), and
// llama.cpp would otherwise place it with the weights: 11.5 GB beside the 14 GB a 16 GiB
// card leaves is a start that asks for more memory than the card has. The header answers,
// not the file name, because a set of ordinary shards has nothing to pin — and the size is
// what the memory guard takes off the card's share, so one answer serves both.
func LazyTableSize(modelPath, modelsRoot, engramDir string) int64 {
	path := strings.TrimSpace(modelPath)
	prefix, _, count, ok := SplitShard(filepath.Base(path))
	if !ok || count < 2 {
		return 0
	}
	last, size, ok := setMember(path, prefix, count, count, modelsRoot, engramDir)
	if !ok {
		return 0
	}
	info, err := ProbeGGUF(last)
	if err != nil || !info.EngramTensor {
		return 0
	}
	return size
}

// ModelSetSize is what one split model takes on disk. A publisher may keep the last
// shard out of the set and publish one shared engram table in a subfolder (`ngram/` or
// `engram/`) instead; that table counts when the last shard is absent.
func ModelSetSize(modelPath, modelsRoot, engramDir string) (int64, bool) {
	path := strings.TrimSpace(modelPath)
	prefix, _, count, ok := SplitShard(filepath.Base(path))
	if !ok || count < 1 {
		return 0, false
	}
	var total int64
	for i := 1; i <= count; i++ {
		_, size, ok := setMember(path, prefix, count, i, modelsRoot, engramDir)
		if !ok {
			return 0, false
		}
		total += size
	}
	return total, true
}

// setMember finds one shard of a split set: beside the model, in the engram folder's
// counterpart of that directory, or — for the last shard alone — as the shared engram
// table the publisher keeps in `ngram/` or `engram/`.
func setMember(modelPath, prefix string, count, index int, modelsRoot, engramDir string) (string, int64, bool) {
	dir := filepath.Dir(modelPath)
	name := ShardName(prefix, index, count)
	if p, size, ok := shardFile(dir, "", name); ok {
		return p, size, true
	}
	if elsewhere := EngramCounterpart(modelsRoot, dir, engramDir); elsewhere != "" {
		if p, size, ok := shardFile(elsewhere, "", name); ok {
			return p, size, true
		}
	}
	if index == count && count > 1 {
		return EngramTable(modelPath, modelsRoot, engramDir)
	}
	return "", 0, false
}

// EngramTable finds a standalone per-layer embedding table for a split set whose last
// shard is missing. Publishers such as ISTA-DASLab keep one table per model in `ngram/`
// and let every quant share it; the table is named by its model tokens, and the smallest
// matching file wins so a store download picks Q8_0 over a much larger BF16 copy.
func EngramTable(modelPath, modelsRoot, engramDir string) (string, int64, bool) {
	modelPath = strings.TrimSpace(modelPath)
	if modelPath == "" || !filepath.IsAbs(modelPath) {
		return "", 0, false
	}
	_, _, count, split := SplitShard(filepath.Base(modelPath))
	if !split || count < 2 {
		return "", 0, false
	}
	modelName := filepath.Base(modelPath)
	type candidate struct {
		path string
		size int64
	}
	var found []candidate
	seen := map[string]bool{}
	for _, dir := range engramTableDirs(modelPath, modelsRoot, engramDir) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !TableFitsModel(modelName, name) {
				continue
			}
			full := filepath.Join(dir, name)
			if seen[full] {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			seen[full] = true
			found = append(found, candidate{path: full, size: info.Size()})
		}
	}
	if len(found) == 0 {
		return "", 0, false
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].size != found[j].size {
			return found[i].size < found[j].size
		}
		return found[i].path < found[j].path
	})
	return found[0].path, found[0].size, true
}

// engramTableDirs lists the bounded folders that can hold a model's shared engram
// table: the model's repository folder and its `ngram`/`engram` subfolders, plus the
// same layout under the engram folder when one is configured.
func engramTableDirs(modelPath, modelsRoot, engramDir string) []string {
	dir := filepath.Dir(modelPath)
	var roots []string
	addRoot := func(p string) {
		p = filepath.Clean(p)
		if !slices.Contains(roots, p) {
			roots = append(roots, p)
		}
	}
	if root := strings.TrimSpace(modelsRoot); root != "" {
		if rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(dir)); err == nil &&
			rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) >= 2 {
				repo := filepath.Join(root, parts[0], parts[1])
				addRoot(repo)
				addRoot(dir)
				if engram := strings.TrimSpace(engramDir); engram != "" {
					addRoot(filepath.Join(engram, parts[0], parts[1]))
					addRoot(filepath.Join(engram, rel))
				}
			}
		}
	}
	if len(roots) == 0 {
		addRoot(dir)
		addRoot(filepath.Dir(dir))
	}
	dirs := make([]string, 0, len(roots)*3)
	seen := map[string]bool{}
	add := func(p string) {
		p = filepath.Clean(p)
		if seen[p] {
			return
		}
		seen[p] = true
		dirs = append(dirs, p)
	}
	for _, root := range roots {
		add(filepath.Join(root, "ngram"))
		add(root)
		add(filepath.Join(root, "engram"))
	}
	return dirs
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
