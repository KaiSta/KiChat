package hub

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"testing"
)

type updateLister struct {
	calls int
	trees map[string][]File
}

func (l *updateLister) Tree(_ context.Context, repo, revision string) ([]File, error) {
	l.calls++
	if revision != "main" {
		return nil, errors.New("unexpected revision")
	}
	files, ok := l.trees[repo]
	if !ok {
		return nil, errors.New("offline")
	}
	return files, nil
}

type cachedDigest struct {
	size, mtime int64
	digest      string
}

type fakeDigestCache struct {
	entries map[string]cachedDigest
	saves   int
}

func (c *fakeDigestCache) HubFileDigest(path string, size, mtimeNS int64) (string, bool, error) {
	entry, ok := c.entries[path]
	if !ok || entry.size != size || entry.mtime != mtimeNS {
		return "", false, nil
	}
	return entry.digest, true, nil
}

func (c *fakeDigestCache) SaveHubFileDigest(path string, size, mtimeNS int64, digest string) error {
	if c.entries == nil {
		c.entries = map[string]cachedDigest{}
	}
	c.entries[path] = cachedDigest{size: size, mtime: mtimeNS, digest: digest}
	c.saves++
	return nil
}

func TestCheckUpdatesFindsChangedShardsAndCompanions(t *testing.T) {
	modelsRoot, engramDir, _ := writeSplitSet(t)
	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil || len(models) != 1 {
		t.Fatalf("InstalledModels = %+v, %v", models, err)
	}
	repo := "unsloth/Qwen4-35B-A3B-GGUF"
	lister := &updateLister{trees: map[string][]File{repo: {
		{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf", Size: 9, Digest: digestOf(make([]byte, 9))},
		{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf", Size: 4, Digest: digestOf([]byte("new!"))},
		{Path: "mmproj-F16.gguf", Size: 2, Digest: digestOf(make([]byte, 2))},
		{Path: "dflash-Qwen4-35B-A3B-Q4_K_M.gguf", Size: 2, Digest: digestOf(make([]byte, 2))},
	}}}
	cache := &fakeDigestCache{}

	updates, err := CheckUpdates(context.Background(), lister, modelsRoot, engramDir, models, cache)
	if err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %+v, want one model", updates)
	}
	u := updates[0]
	if u.Path != models[0].Path || u.Repo != repo || u.Size != 15 {
		t.Errorf("update = %+v, want path %q, repo %q, size 15", u, models[0].Path, repo)
	}
	if len(u.Files) != 3 {
		t.Fatalf("update files = %+v, want the first shard, second shard and drafter", u.Files)
	}
	byPath := map[string]UpdateFile{}
	for _, file := range u.Files {
		byPath[file.Path] = file
	}
	if file, ok := byPath["UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf"]; !ok || file.TargetDir != engramDir {
		t.Errorf("lazy shard = %+v, want target dir %q", file, engramDir)
	}
	if file, ok := byPath["mmproj-F16.gguf"]; ok {
		t.Errorf("unchanged projector was offered for update: %+v", file)
	}
	if lister.calls != 1 {
		t.Errorf("tree calls = %d, want one per repository", lister.calls)
	}
	if cache.saves != 2 {
		t.Errorf("cache saves = %d, want the two same-size files hashed once", cache.saves)
	}

	// The same check reads the cached hashes instead of hashing the files again.
	if got, err := CheckUpdates(context.Background(), lister, modelsRoot, engramDir, models, cache); err != nil || len(got) != 1 {
		t.Fatalf("second check updates = %+v, %v, want the same update", got, err)
	}
	if cache.saves != 2 {
		t.Errorf("cache saves after second check = %d, want 2", cache.saves)
	}
}

// TestCheckUpdatesFindsRenamedFileAndCleansOld: a file renamed in the same quant folder is
// found through the quantization label, and its old path is only removed after the new
// file is in place. A removal path outside the installed model is refused.
func TestCheckUpdatesFindsRenamedFileAndCleansOld(t *testing.T) {
	root := t.TempDir()
	modelsRoot := filepath.Join(root, "models")
	engramDir := filepath.Join(root, "engram")
	dir := filepath.Join(modelsRoot, "org", "repo", "quants")
	oldPath := filepath.Join(dir, "Old-Name-Q4_K_M.gguf")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte("old!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil || len(models) != 1 {
		t.Fatalf("InstalledModels = %+v, %v", models, err)
	}
	repo := "org/repo"
	lister := &updateLister{trees: map[string][]File{repo: {
		{Path: "quants/New-Name-Q4_K_M.gguf", Size: 7, Digest: digestOf([]byte("new!123"))},
		{Path: "quants/Other-Q8_0.gguf", Size: 9, Digest: digestOf([]byte("otherq8_"))},
	}}}
	updates, err := CheckUpdates(context.Background(), lister, modelsRoot, engramDir, models, nil)
	if err != nil || len(updates) != 1 {
		t.Fatalf("updates = %+v, %v, want one renamed file", updates, err)
	}
	u := updates[0]
	if u.Path != oldPath || u.Size != 7 || len(u.Files) != 1 || u.Files[0].Path != "quants/New-Name-Q4_K_M.gguf" {
		t.Fatalf("update = %+v, want the renamed file", u)
	}
	if len(u.Remove) != 1 || u.Remove[0] != oldPath {
		t.Fatalf("remove = %v, want [%q]", u.Remove, oldPath)
	}

	if _, done, err := CleanupUpdate(modelsRoot, engramDir, u); err != nil || done {
		t.Fatalf("cleanup before new file = done %v, err %v, want done=false", done, err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("old file left before the new file landed: %v", err)
	}

	newPath := filepath.Join(dir, "New-Name-Q4_K_M.gguf")
	if err := os.WriteFile(newPath, []byte("new!123"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "keep.gguf")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := u
	bad.Remove = append(append([]string{}, u.Remove...), outside)
	if _, done, err := CleanupUpdate(modelsRoot, engramDir, bad); err == nil || done {
		t.Fatalf("cleanup with an outside path = done %v, err %v, want an error", done, err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was removed: %v", err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("old file was removed by the refused cleanup: %v", err)
	}

	freed, done, err := CleanupUpdate(modelsRoot, engramDir, u)
	if err != nil || !done || freed != 5 {
		t.Fatalf("cleanup = %d bytes, done %v, err %v, want 5 bytes and done", freed, done, err)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old file still exists after cleanup: %v", err)
	}
	if info, err := os.Stat(newPath); err != nil || info.Size() != 7 {
		t.Errorf("new file = %v, %v, want the 7-byte file kept", info, err)
	}
}

// TestCheckUpdatesFindsAddedShardAndRemovesOldShards: replacing a two-shard set (one shard
// in the engram folder) with a three-shard set is found through the shard stem. Every new
// shard is queued, the new second shard stays in the engram folder, and both old shards
// leave only after all three new shards are present.
func TestCheckUpdatesFindsAddedShardAndRemovesOldShards(t *testing.T) {
	modelsRoot, engramDir, oldFiles := writeSplitSet(t)
	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil || len(models) != 1 {
		t.Fatalf("InstalledModels = %+v, %v", models, err)
	}
	repo := "unsloth/Qwen4-35B-A3B-GGUF"
	quant := filepath.Join("UD-Q4_K_M")
	prefix := "Qwen4-35B-A3B-UD-Q4_K_M"
	lister := &updateLister{trees: map[string][]File{repo: {
		{Path: path.Join(quant, prefix+"-00001-of-00003.gguf"), Size: 10, Digest: digestOf(make([]byte, 10))},
		{Path: path.Join(quant, prefix+"-00002-of-00003.gguf"), Size: 5, Digest: digestOf(make([]byte, 5))},
		{Path: path.Join(quant, prefix+"-00003-of-00003.gguf"), Size: 6, Digest: digestOf(make([]byte, 6))},
		{Path: "mmproj-F16.gguf", Size: 2, Digest: digestOf(make([]byte, 2))},
		{Path: "dflash-Qwen4-35B-A3B-Q4_K_M.gguf", Size: 1, Digest: digestOf(make([]byte, 1))},
	}}}
	updates, err := CheckUpdates(context.Background(), lister, modelsRoot, engramDir, models, nil)
	if err != nil || len(updates) != 1 {
		t.Fatalf("updates = %+v, %v, want one re-split set", updates, err)
	}
	u := updates[0]
	if u.Size != 21 || len(u.Files) != 3 {
		t.Fatalf("update = %+v, want 3 new shards totalling 21 bytes", u)
	}
	wantTargets := []string{"", engramDir, ""}
	for i, file := range u.Files {
		if file.TargetDir != wantTargets[i] {
			t.Errorf("file %d target dir = %q, want %q", i, file.TargetDir, wantTargets[i])
		}
	}
	if len(u.Remove) != 2 || u.Remove[0] != oldFiles[0] || u.Remove[1] != oldFiles[1] {
		t.Fatalf("remove = %v, want the two old shards %v", u.Remove, oldFiles[:2])
	}

	shardDir := filepath.Join(repo, quant)
	newPaths := []string{
		filepath.Join(modelsRoot, shardDir, prefix+"-00001-of-00003.gguf"),
		filepath.Join(engramDir, shardDir, prefix+"-00002-of-00003.gguf"),
		filepath.Join(modelsRoot, shardDir, prefix+"-00003-of-00003.gguf"),
	}
	for i := range 2 {
		if err := os.MkdirAll(filepath.Dir(newPaths[i]), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(newPaths[i], make([]byte, u.Files[i].Size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, done, err := CleanupUpdate(modelsRoot, engramDir, u); err != nil || done {
		t.Fatalf("cleanup with one shard missing = done %v, err %v, want done=false", done, err)
	}
	for _, old := range oldFiles[:2] {
		if _, err := os.Stat(old); err != nil {
			t.Fatalf("old shard %q left before the new set landed: %v", old, err)
		}
	}

	if err := os.WriteFile(newPaths[2], make([]byte, u.Files[2].Size), 0o644); err != nil {
		t.Fatal(err)
	}
	freed, done, err := CleanupUpdate(modelsRoot, engramDir, u)
	if err != nil || !done || freed != 12 {
		t.Fatalf("cleanup = %d bytes, done %v, err %v, want 12 bytes and done", freed, done, err)
	}
	for _, old := range oldFiles[:2] {
		if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("old shard %q still exists after cleanup: %v", old, err)
		}
	}
	for _, fresh := range newPaths {
		if _, err := os.Stat(fresh); err != nil {
			t.Errorf("new shard %q missing after cleanup: %v", fresh, err)
		}
	}
}

func TestCheckUpdatesSkipsUnreachableAndFlatModels(t *testing.T) {
	modelsRoot, engramDir, _ := writeSplitSet(t)
	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil {
		t.Fatal(err)
	}
	models = append(models, Installed{Path: "/tmp/copied.gguf", Model: "copied", Files: []string{"/tmp/copied.gguf"}})
	lister := &updateLister{trees: map[string][]File{}}

	if updates, err := CheckUpdates(context.Background(), lister, modelsRoot, engramDir, models, nil); err != nil || len(updates) != 0 {
		t.Fatalf("updates = %+v, %v, want none when the repository is unreachable", updates, err)
	}
	if lister.calls != 1 {
		t.Errorf("tree calls = %d, want only the model with an org/repo layout", lister.calls)
	}
}
