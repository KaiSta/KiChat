package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// DigestCache remembers a file's content hash beside its size and modification time.
//
// Hashing a multi-gigabyte model is too slow to repeat on every store visit, and the
// size and timestamp are what invalidate a remembered hash when the file changes.
type DigestCache interface {
	HubFileDigest(path string, size, mtimeNS int64) (string, bool, error)
	SaveHubFileDigest(path string, size, mtimeNS int64, digest string) error
}

type repoRoot struct {
	dir       string
	targetDir string
}

// UpdateFile is one file whose cloud version differs from the installed copy.
type UpdateFile struct {
	Path   string
	Size   int64
	Digest string
	// TargetDir is empty for the store's own folder, and names the engram folder
	// when the lazy shard lives away from its siblings.
	TargetDir string
}

// Update is an installed model whose upstream repository now offers different bytes
// for at least one of its files.
type Update struct {
	// Path is the installed model's identity, the same value Uninstall receives.
	Path string
	Repo string
	// Size is the bytes the changed files need to download.
	Size  int64
	Files []UpdateFile
}

// CheckUpdates compares every installed model with its repository's main revision.
//
// An installed model is matched by its `<org>/<repo>/` layout. Files are compared by
// size first, so an obvious re-upload needs no local read; when the size is the same,
// the local SHA-256 is compared with the Hub's digest. A repository that cannot be
// read is skipped rather than failing the whole list: an offline check must not hide
// the models on disk or the updates found for other repositories. A local read or
// cache failure is returned, because then the check did not get an answer it can trust.
func CheckUpdates(ctx context.Context, lister TreeLister, modelsRoot, engramDir string, models []Installed, cache DigestCache) ([]Update, error) {
	roots := []repoRoot{{modelsRoot, ""}}
	engramDir = strings.TrimSpace(engramDir)
	if engramDir != "" && filepath.Clean(engramDir) != filepath.Clean(modelsRoot) {
		roots = append(roots, repoRoot{engramDir, engramDir})
	}

	// A nil tree means that repository could not be read; its other installed quants
	// skip the second request without treating it as a different answer.
	trees := map[string]map[string]File{}
	var out []Update
	for _, model := range models {
		repo := installedRepo(model.Model)
		if repo == "" {
			continue
		}
		remote, loaded := trees[repo]
		if !loaded {
			files, err := lister.Tree(ctx, repo, "main")
			if err != nil {
				trees[repo] = nil
				continue
			}
			remote = make(map[string]File, len(files))
			for _, file := range files {
				remote[file.Path] = file
			}
			trees[repo] = remote
		}
		if remote == nil {
			continue
		}

		var changed []UpdateFile
		var total int64
		for _, local := range model.Files {
			rel, targetDir, ok := repoRelativeFile(roots, repo, local)
			if !ok {
				continue
			}
			file, ok := remote[rel]
			if !ok {
				continue
			}
			info, err := os.Stat(local)
			if err != nil {
				return nil, err
			}
			if info.IsDir() {
				continue
			}
			differs := info.Size() != file.Size
			if !differs && file.Digest != "" {
				digest, err := localDigest(local, info, cache)
				if err != nil {
					return nil, err
				}
				differs = !strings.EqualFold(digest, file.Digest)
			}
			if differs {
				changed = append(changed, UpdateFile{
					Path: file.Path, Size: file.Size, Digest: file.Digest, TargetDir: targetDir,
				})
				total += file.Size
			}
		}
		if len(changed) > 0 {
			out = append(out, Update{Path: model.Path, Repo: repo, Size: total, Files: changed})
		}
	}
	return out, nil
}

// installedRepo reads `<org>/<repo>` from the folder scan's model path.
func installedRepo(model string) string {
	parts := strings.Split(strings.Trim(filepath.ToSlash(model), "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" || parts[0] == "." || parts[1] == "." {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// repoRelativeFile maps one installed file to the path its repository uses, and says
// which folder an update has to download into.
func repoRelativeFile(roots []repoRoot, repo, local string) (string, string, bool) {
	for _, root := range roots {
		rel, err := filepath.Rel(root.dir, local)
		if err != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) < 3 || parts[0]+"/"+parts[1] != repo {
			continue
		}
		return strings.Join(parts[2:], "/"), root.targetDir, true
	}
	return "", "", false
}

func localDigest(path string, info os.FileInfo, cache DigestCache) (string, error) {
	size, mtime := info.Size(), info.ModTime().UnixNano()
	if cache != nil {
		digest, ok, err := cache.HubFileDigest(path, size, mtime)
		if err != nil {
			return "", err
		}
		if ok {
			return digest, nil
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if cache != nil {
		if err := cache.SaveHubFileDigest(path, size, mtime, digest); err != nil {
			return "", err
		}
	}
	return digest, nil
}
