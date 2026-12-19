package hub

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	rt "kichat/internal/runtime"
)

// ErrNotInstalled is what an uninstall of a model that is not on disk answers. It is its own
// error so the bridge can say it in the window's own words instead of returning a path error
// nobody can read.
var ErrNotInstalled = errors.New("hub: no such installed model")

// Installed is one model already on disk in the store's folder: what it is called, where it
// lives, and every file an uninstall has to delete for it to leave nothing behind.
type Installed struct {
	// Path is the file a start names (`-m`) and the row's identity: it is what the window
	// sends back to uninstall, and nothing else is ever deleted.
	Path string
	Name string
	// Model is the folder under the models root — `unsloth/Qwen4-35B-A3B-GGUF/UD-Q4_K_M` —
	// which is what tells two quants of one model apart in the list.
	Model string
	// Size is every file of the model, projector and DFlash drafter included: the figure
	// the row shows and the one an uninstall frees.
	Size int64
	// Files is what uninstall deletes: the shards wherever they were installed, and the
	// projector and DFlash drafter that belong to it.
	Files []string
}

// InstalledModels lists the models the store's folder holds, read from disk rather than
// remembered: a download that finished, a folder somebody copied in by hand and a model
// installed before this list existed must all read the same way, and only the disk knows
// about all three.
//
// A split set is one row at its first shard, complete when its other shards are beside it or
// in the engram folder (runtime.ScanModelFolder). A projector or DFlash drafter is not a row
// of its own: it belongs to the model beside it, and leaves with it.
func InstalledModels(modelsRoot, engramDir string) ([]Installed, error) {
	scan, err := rt.ScanModelFolder(modelsRoot, engramDir)
	if err != nil {
		return nil, err
	}
	out := make([]Installed, 0, len(scan.Files))
	for _, file := range scan.Files {
		files := rt.ModelFiles(file.Path, modelsRoot, engramDir)
		var size int64
		for _, path := range files {
			if info, err := os.Stat(path); err == nil {
				size += info.Size()
			}
		}
		out = append(out, Installed{
			Path:  file.Path,
			Name:  file.Name,
			Model: file.Model,
			Size:  size,
			Files: files,
		})
	}
	return out, nil
}

// InstalledFile reports whether one repository file already sits where an install would
// put it, so a search result does not offer Install for a file that is there.
//
// A shard also counts in the engram folder's copy of its folder: that is where the store
// installs the one shard llama.cpp reads from disk instead of holding, and a set whose
// table is there is installed, not missing a file. Only a shard is looked for there,
// because a shard is the only file an install ever moves.
func InstalledFile(modelsRoot, engramDir, repo, path string) bool {
	if fileAt(modelsRoot, repo, path) {
		return true
	}
	name := filepath.Base(path)
	if strings.TrimSpace(engramDir) == "" || !(rt.IsSplitShard(name) || rt.IsEngramTable(name)) {
		return false
	}
	return fileAt(engramDir, repo, path)
}

// fileAt reports whether path is a file under dir's copy of the repository.
func fileAt(dir, repo, path string) bool {
	target, err := TargetPath(dir, repo, path)
	if err != nil {
		return false
	}
	info, err := os.Stat(target)
	return err == nil && !info.IsDir()
}

// PickInstalled reports whether every file a pick installs is already on disk where an
// install puts it — the shards, the lazy one in the engram folder or beside its siblings,
// and the projector and DFlash drafter.
//
// It is the shelf's answer to "Install or Installed", and it has to agree with what a start
// needs: a row whose shard 2 is in the engram folder is installed, not half installed, and
// so is one downloaded whole before the engram folder was set, which managedShards finds
// beside the model.
func PickInstalled(pick Pick, modelsRoot, engramDir string) bool {
	engramDir = strings.TrimSpace(engramDir)
	for _, file := range pick.Files {
		found := fileAt(modelsRoot, pick.Repo, file.Path)
		if !found && file.Lazy && engramDir != "" {
			found = fileAt(engramDir, pick.Repo, file.Path)
		}
		if !found {
			return false
		}
	}
	if pick.Projector != "" && !fileAt(modelsRoot, pick.Repo, pick.Projector) {
		return false
	}
	return pick.Drafter == "" || fileAt(modelsRoot, pick.Repo, pick.Drafter)
}

// Uninstall deletes exactly the files InstalledModels lists for the model whose start file is
// path, and answers how many bytes that freed.
//
// The path is looked up in that list rather than deleted as it arrives: the only thing an
// uninstall may remove is something the store itself reports as installed, so the binding
// cannot be talked into deleting a folder by name. Folders it empties are removed up to the
// root they were under, which is what keeps the models folder from filling with husks.
func Uninstall(modelsRoot, engramDir, path string) (int64, error) {
	models, err := InstalledModels(modelsRoot, engramDir)
	if err != nil {
		return 0, err
	}
	var found *Installed
	for i := range models {
		if models[i].Path == path {
			found = &models[i]
			break
		}
	}
	if found == nil {
		return 0, ErrNotInstalled
	}
	// A shared engram table (ngram/) can belong to several quants of one model; keep it
	// while another installed row still uses it.
	shared := map[string]bool{}
	for i := range models {
		if models[i].Path == found.Path {
			continue
		}
		for _, file := range models[i].Files {
			shared[file] = true
		}
	}
	var freed int64
	for _, file := range found.Files {
		if shared[file] {
			continue
		}
		if info, err := os.Stat(file); err == nil {
			freed += info.Size()
		}
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	for _, file := range found.Files {
		if shared[file] {
			continue
		}
		pruneEmpty(filepath.Dir(file), modelsRoot)
		pruneEmpty(filepath.Dir(file), engramDir)
	}
	return freed, nil
}

// pruneEmpty removes dir and then its parents while they are empty and still below root. A
// folder that still holds something stops the walk: another quant, or a file the app does not
// own.
func pruneEmpty(dir, root string) {
	root = strings.TrimSpace(root)
	if root == "" {
		return
	}
	root = filepath.Clean(root)
	for {
		dir = filepath.Clean(dir)
		if dir == root || !strings.HasPrefix(dir, root+string(filepath.Separator)) {
			return
		}
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
