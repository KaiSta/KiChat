package hub

import (
	"context"
	"errors"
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
