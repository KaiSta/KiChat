package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	rt "kichat/internal/runtime"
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

type localFile struct {
	abs       string
	rel       string
	targetDir string
	info      os.FileInfo
}

// UpdateFile is one file whose cloud version differs from the installed copy, or a
// file a newly split or renamed set needs.
type UpdateFile struct {
	Path   string
	Size   int64
	Digest string
	// TargetDir is empty for the store's own folder, and names the engram folder
	// when the lazy shard or table lives away from its siblings.
	TargetDir string
}

// Update is an installed model whose upstream repository now offers a different file
// set: changed bytes, a renamed file, or a set with more shards.
type Update struct {
	// Path is the installed model's identity, the same value Uninstall receives.
	Path string
	Repo string
	// Size is the bytes the changed and new files need to download.
	Size  int64
	Files []UpdateFile
	// Remove lists the old local files that leave after the new set is in place.
	Remove []string
}

type remoteSet struct {
	main  File
	files []PickFile
}

type repoTree struct {
	files []File
	byRel map[string]File
	sets  []remoteSet
}

// CheckUpdates compares every installed model with its repository's main revision.
//
// An installed model is matched by its `<org>/<repo>/` layout. Files are compared by
// size first, so an obvious re-upload needs no local read; when the size is the same,
// the local SHA-256 is compared with the Hub's digest. A repository that cannot be
// read is skipped rather than failing the whole list: an offline check must not hide
// the models on disk or the updates found for other repositories. A local read or
// cache failure is returned, because then the check did not get an answer it can trust.
//
// A missing path is not ignored: the installed name is matched against the current
// repository files by its stem or its quant folder, so a renamed file and a re-split
// set with another shard are found too. Files no longer in the new set are returned
// in Remove for CleanupUpdate to delete after the downloads land.
func CheckUpdates(ctx context.Context, lister TreeLister, modelsRoot, engramDir string, models []Installed, cache DigestCache) ([]Update, error) {
	roots := []repoRoot{{modelsRoot, ""}}
	engramDir = strings.TrimSpace(engramDir)
	if engramDir != "" && filepath.Clean(engramDir) != filepath.Clean(modelsRoot) {
		roots = append(roots, repoRoot{engramDir, engramDir})
	}

	// A nil tree means that repository could not be read; its other installed quants
	// skip the second request without treating it as a different answer.
	trees := map[string]*repoTree{}
	var out []Update
	for _, model := range models {
		repo := installedRepo(model.Model)
		if repo == "" {
			continue
		}
		tree, loaded := trees[repo]
		if !loaded {
			files, err := lister.Tree(ctx, repo, "main")
			if err != nil {
				trees[repo] = nil
				continue
			}
			tree = newRepoTree(files)
			trees[repo] = tree
		}
		if tree == nil {
			continue
		}
		update, ok, err := checkModelUpdate(roots, repo, engramDir, model, tree, cache)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, update)
		}
	}
	return out, nil
}

func newRepoTree(files []File) *repoTree {
	tree := &repoTree{
		files: files,
		byRel: make(map[string]File, len(files)),
	}
	for _, file := range files {
		tree.byRel[file.Path] = file
		name := path.Base(file.Path)
		if rt.IsProjector(name) || rt.IsDrafter(name) || rt.IsEngramTable(name) {
			continue
		}
		if _, index, _, ok := rt.SplitShard(name); ok && index != 1 {
			continue
		}
		set, ok := completeRemoteSet(files, file)
		if !ok {
			continue
		}
		tree.sets = append(tree.sets, remoteSet{main: file, files: set})
	}
	sort.Slice(tree.sets, func(i, j int) bool {
		return tree.sets[i].main.Path < tree.sets[j].main.Path
	})
	return tree
}

// completeRemoteSet is InstallSet for an update candidate. A split shard without
// every shard (or its shared table in place of the last shard) is not a set to update to.
func completeRemoteSet(files []File, candidate File) ([]PickFile, bool) {
	name := path.Base(candidate.Path)
	if rt.IsProjector(name) || rt.IsDrafter(name) || rt.IsEngramTable(name) {
		return nil, false
	}
	set := InstallSet(files, candidate)
	if _, _, count, ok := rt.SplitShard(name); ok {
		shards := 0
		lazy := false
		for _, file := range set {
			if _, _, _, ok := rt.SplitShard(path.Base(file.Path)); ok {
				shards++
			}
			if file.Lazy {
				lazy = true
			}
		}
		if shards < count && !(shards == count-1 && lazy) {
			return nil, false
		}
	}
	return set, true
}

func checkModelUpdate(roots []repoRoot, repo, engramDir string, model Installed, tree *repoTree, cache DigestCache) (Update, bool, error) {
	var locals []localFile
	byRel := map[string]localFile{}
	for _, abs := range model.Files {
		rel, targetDir, ok := repoRelativeFile(roots, repo, abs)
		if !ok {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil {
			return Update{}, false, err
		}
		if info.IsDir() {
			continue
		}
		local := localFile{abs: abs, rel: rel, targetDir: targetDir, info: info}
		locals = append(locals, local)
		byRel[rel] = local
	}
	main, ok := byRel[relativeInstalledMain(roots, repo, model.Path)]
	if !ok {
		return Update{}, false, nil
	}
	set, ok := chooseRemoteSet(tree, main.rel)
	if !ok {
		return Update{}, false, nil
	}

	var order []string
	desired := map[string]UpdateFile{}
	add := func(file UpdateFile) {
		if _, ok := desired[file.Path]; ok {
			return
		}
		desired[file.Path] = file
		order = append(order, file.Path)
	}
	for _, file := range set.files {
		add(UpdateFile{
			Path:      file.Path,
			Size:      file.Size,
			Digest:    file.Digest,
			TargetDir: targetDirFor(file.Path, locals, byRel, engramDir),
		})
	}
	// A companion that still sits at its old path is kept even when the model file was
	// renamed and the installer no longer pairs it from the new name.
	for _, local := range locals {
		if _, ok := desired[local.rel]; ok {
			continue
		}
		remote, ok := tree.byRel[local.rel]
		if !ok {
			continue
		}
		name := path.Base(local.rel)
		if rt.IsProjector(name) || rt.IsDrafter(name) || rt.IsEngramTable(name) {
			add(UpdateFile{Path: remote.Path, Size: remote.Size, Digest: remote.Digest, TargetDir: local.targetDir})
		}
	}

	var files []UpdateFile
	var total int64
	for _, rel := range order {
		want := desired[rel]
		local, exists := byRel[rel]
		if exists {
			differs := local.info.Size() != want.Size
			if !differs && want.Digest != "" {
				digest, err := localDigest(local.abs, local.info, cache)
				if err != nil {
					return Update{}, false, err
				}
				differs = !strings.EqualFold(digest, want.Digest)
			}
			if !differs {
				continue
			}
			want.TargetDir = local.targetDir
		}
		files = append(files, want)
		total += want.Size
	}
	if len(files) == 0 {
		return Update{}, false, nil
	}

	var remove []string
	for _, local := range locals {
		if _, keep := desired[local.rel]; !keep {
			remove = append(remove, local.abs)
		}
	}
	return Update{Path: model.Path, Repo: repo, Size: total, Files: files, Remove: remove}, true, nil
}

func relativeInstalledMain(roots []repoRoot, repo, local string) string {
	rel, _, ok := repoRelativeFile(roots, repo, local)
	if !ok {
		return ""
	}
	return rel
}

// chooseRemoteSet matches an installed main file to one complete set in the current
// repository. Exact path first, then the name without its shard suffix, then the same
// folder narrowed by quantization when the folder holds more than one quant.
func chooseRemoteSet(tree *repoTree, mainRel string) (remoteSet, bool) {
	if file, ok := tree.byRel[mainRel]; ok {
		for _, set := range tree.sets {
			if set.main.Path == file.Path {
				return set, true
			}
		}
	}
	localDir := path.Dir(mainRel)
	localStem := modelStem(mainRel)
	var stemMatches []remoteSet
	for _, set := range tree.sets {
		if modelStem(set.main.Path) == localStem {
			stemMatches = append(stemMatches, set)
		}
	}
	if set, ok := narrowRemoteSet(stemMatches, localDir, mainRel); ok {
		return set, true
	}
	var dirMatches []remoteSet
	for _, set := range tree.sets {
		if path.Dir(set.main.Path) == localDir {
			dirMatches = append(dirMatches, set)
		}
	}
	return narrowRemoteSet(dirMatches, localDir, mainRel)
}

func narrowRemoteSet(sets []remoteSet, localDir, mainRel string) (remoteSet, bool) {
	if len(sets) == 0 {
		return remoteSet{}, false
	}
	if len(sets) == 1 {
		return sets[0], true
	}
	var sameDir []remoteSet
	for _, set := range sets {
		if path.Dir(set.main.Path) == localDir {
			sameDir = append(sameDir, set)
		}
	}
	if len(sameDir) == 1 {
		return sameDir[0], true
	}
	if len(sameDir) > 0 {
		sets = sameDir
	}
	localQuant := quantLabel(mainRel)
	if localQuant != "" {
		var quantMatches []remoteSet
		for _, set := range sets {
			if quantLabel(set.main.Path) == localQuant {
				quantMatches = append(quantMatches, set)
			}
		}
		if len(quantMatches) == 1 {
			return quantMatches[0], true
		}
	}
	return remoteSet{}, false
}

var quantTail = regexp.MustCompile(`(?i)(?:^|[-_.])((?:iq|q|bf|fp|f)\d+(?:[-_.][a-z0-9]+)*)$`)

// quantLabel is the precision at the end of a file name, without its shard suffix.
func quantLabel(name string) string {
	base := path.Base(name)
	if len(base) > len(".gguf") && strings.EqualFold(base[len(base)-len(".gguf"):], ".gguf") {
		base = base[:len(base)-len(".gguf")]
	}
	match := quantTail.FindStringSubmatch(base)
	if len(match) < 2 {
		return ""
	}
	return strings.ToLower(match[1])
}

// modelStem is a file name without its extension and its `-NNNNN-of-MMMMM` suffix.
func modelStem(name string) string {
	base := path.Base(name)
	if prefix, _, _, ok := rt.SplitShard(base); ok {
		return strings.ToLower(prefix)
	}
	if len(base) > len(".gguf") && strings.EqualFold(base[len(base)-len(".gguf"):], ".gguf") {
		base = base[:len(base)-len(".gguf")]
	}
	return strings.ToLower(base)
}

func targetDirFor(rel string, locals []localFile, byRel map[string]localFile, engramDir string) string {
	if local, ok := byRel[rel]; ok {
		return local.targetDir
	}
	if engramDir == "" {
		return ""
	}
	name := path.Base(rel)
	if rt.IsEngramTable(name) {
		return engramDir
	}
	_, index, _, isShard := rt.SplitShard(name)
	if !isShard {
		return ""
	}
	dir := path.Dir(rel)
	for _, local := range locals {
		if local.targetDir != engramDir || path.Dir(local.rel) != dir {
			continue
		}
		if _, oldIndex, _, ok := rt.SplitShard(path.Base(local.rel)); ok && oldIndex == index {
			return engramDir
		}
	}
	return ""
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

// CleanupUpdate deletes the old files of an update after every new file is in place.
//
// The window sends back the update it applied, so nothing in that request is trusted:
// the model is found in the current folder scan, every file to remove must belong to
// that installed model, and a file another installed quant still uses is kept. When a
// new file is missing or has the wrong size the answer is done=false: the old model
// stays intact and the cleanup can run again after the download continues.
func CleanupUpdate(modelsRoot, engramDir string, update Update) (freed int64, done bool, err error) {
	if len(update.Remove) == 0 {
		return 0, true, nil
	}
	engramDir = strings.TrimSpace(engramDir)
	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, true, nil
		}
		return 0, false, err
	}
	var row *Installed
	for i := range models {
		if models[i].Path == update.Path {
			row = &models[i]
			break
		}
	}
	if row == nil {
		return 0, true, nil
	}
	repo := installedRepo(row.Model)
	if repo == "" {
		return 0, true, nil
	}

	newTargets := map[string]bool{}
	for _, file := range update.Files {
		root := modelsRoot
		if file.TargetDir != "" {
			if engramDir == "" || filepath.Clean(file.TargetDir) != filepath.Clean(engramDir) {
				return 0, false, fmt.Errorf("hub: update target %q is not the engram folder", file.TargetDir)
			}
			root = engramDir
		}
		target, err := TargetPath(root, repo, file.Path)
		if err != nil {
			return 0, false, err
		}
		info, err := os.Stat(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return 0, false, nil
			}
			return 0, false, err
		}
		if file.Size > 0 && info.Size() != file.Size {
			return 0, false, nil
		}
		newTargets[filepath.Clean(target)] = true
	}

	allowed := map[string]bool{}
	for _, file := range row.Files {
		allowed[filepath.Clean(file)] = true
	}
	for _, file := range update.Remove {
		clean := filepath.Clean(file)
		if !allowed[clean] {
			return 0, false, fmt.Errorf("hub: %q is not part of installed model %q", file, update.Path)
		}
		if newTargets[clean] {
			return 0, false, fmt.Errorf("hub: %q is part of the new file set", file)
		}
	}
	shared := map[string]bool{}
	for i := range models {
		if models[i].Path == row.Path {
			continue
		}
		for _, file := range models[i].Files {
			shared[filepath.Clean(file)] = true
		}
	}

	var removed []string
	for _, file := range update.Remove {
		clean := filepath.Clean(file)
		if shared[clean] {
			continue
		}
		if info, err := os.Stat(clean); err == nil {
			freed += info.Size()
		} else if !errors.Is(err, os.ErrNotExist) {
			return 0, false, err
		}
		if err := os.Remove(clean); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, false, err
		}
		removed = append(removed, clean)
	}
	for _, file := range removed {
		pruneEmpty(filepath.Dir(file), modelsRoot)
		pruneEmpty(filepath.Dir(file), engramDir)
	}
	return freed, true, nil
}
