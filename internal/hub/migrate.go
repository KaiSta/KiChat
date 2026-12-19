package hub

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	rt "kichat/internal/runtime"
)

// ErrNotLMStudioModel is what a migration or deletion of a model that is not in an
// LM Studio folder answers. Like ErrNotInstalled it lets the bridge translate the
// refusal instead of showing a path error.
var ErrNotLMStudioModel = errors.New("hub: no such LM Studio model")

// ErrMigrateTargetExists says the store's folder already holds a file at the place a
// migration would write. A migration never overwrites a model that is already there.
var ErrMigrateTargetExists = errors.New("hub: destination already holds the model")

// LMStudioModel is one model found in an LM Studio models folder. Its Path is the file
// a start names and the row's identity; Files is the complete set a migration moves or
// a deletion removes, including split shards and a matching projector.
type LMStudioModel struct {
	Path   string
	Name   string
	Model  string
	Folder string
	Kind   string
	Size   int64
	Files  []string
}

// LMStudioModels scans the folders LM Studio uses for models, most likely first, and
// returns one row per complete model set. The bundled-models folder is skipped: those
// files belong to LM Studio itself and deleting them would break its installation.
// The store's own folder is skipped too when LM Studio happens to be configured to it,
// so KiChat's models are not offered as something to migrate or delete from LM Studio.
func LMStudioModels(home, storeRoot string) []LMStudioModel {
	roots := lmStudioSources(home, storeRoot)
	out := []LMStudioModel{}
	for _, root := range roots {
		scan, err := rt.ScanModelFolder(root.Path, "")
		if err != nil {
			// One unreadable folder must not hide the models in another one; the
			// scan itself already skips unreadable subdirectories.
			continue
		}
		for _, file := range scan.Files {
			files := filesUnderRoot(file.Path, root.Path)
			if len(files) == 0 {
				continue
			}
			var size int64
			for _, path := range files {
				if info, err := os.Stat(path); err == nil {
					size += info.Size()
				}
			}
			out = append(out, LMStudioModel{
				Path:   file.Path,
				Name:   file.Name,
				Model:  file.Model,
				Folder: root.Path,
				Kind:   root.Kind,
				Size:   size,
				Files:  files,
			})
		}
	}
	return out
}

// lmStudioSources lists LM Studio folders that can hold user models, in the order
// LM Studio itself would look in them, without duplicates or the store's own folder.
func lmStudioSources(home, storeRoot string) []rt.ModelFolder {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	store := ""
	if strings.TrimSpace(storeRoot) != "" {
		store = canonicalDir(storeRoot)
	}
	seen := map[string]bool{}
	roots := []rt.ModelFolder{}
	for _, folder := range rt.LMStudioFolders(home) {
		if folder.Kind == rt.FolderLMStudioBundled || !folder.Exists {
			continue
		}
		clean := canonicalDir(folder.Path)
		if clean == store || seen[clean] {
			continue
		}
		seen[clean] = true
		roots = append(roots, folder)
	}
	return roots
}

// canonicalDir resolves a folder through any symlinks when it exists, so the store's
// own folder is recognised even when LM Studio reaches it under another path.
func canonicalDir(path string) string {
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	return clean
}

// filesUnderRoot returns every regular file the runtime associates with one model,
// limited to paths inside root. That boundary keeps a delete from touching a path
// outside the LM Studio tree, and refusing symlinks keeps a migration from moving a
// link to somewhere else.
func filesUnderRoot(path, root string) []string {
	root = filepath.Clean(root)
	files := []string{}
	for _, file := range rt.ModelFiles(path, root, "") {
		file = filepath.Clean(file)
		if !withinRoot(file, root) {
			continue
		}
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, file)
	}
	return files
}

func withinRoot(path, root string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func findLMStudioModel(models []LMStudioModel, path string) *LMStudioModel {
	for i := range models {
		if models[i].Path == path {
			return &models[i]
		}
	}
	return nil
}

// filesUsedByOthers reports the files another listed model still needs. A projector
// shared by two quants belongs to both rows, and deleting or moving it for one would
// break the other.
func filesUsedByOthers(models []LMStudioModel, path string) map[string]bool {
	shared := map[string]bool{}
	for i := range models {
		if models[i].Path == path {
			continue
		}
		for _, file := range models[i].Files {
			shared[file] = true
		}
	}
	return shared
}

type migrateMode int

const (
	migrateMove migrateMode = iota
	migrateCopy
	migrateDrop
)

type fileMove struct {
	from string
	to   string
	size int64
	mode migrateMode
}

// MigrateLMStudioModel moves one complete LM Studio model set into the store's models
// folder, preserving the layout below the LM Studio root so the result is an ordinary
// installed model that llama.cpp can start with no further setup. It answers how many
// bytes it moved or copied.
//
// The source is removed only after every file has arrived. If a file cannot be moved,
// files already moved in this call are put back and the error is returned. Existing
// files in the store are never overwritten. A file another LM Studio model still needs
// is copied instead, and a file the store already holds for an installed model is
// reused rather than written a second time.
func MigrateLMStudioModel(home, storeRoot, path string) (int64, error) {
	root := strings.TrimSpace(storeRoot)
	if root == "" {
		return 0, errors.New("hub: no target folder")
	}
	if !filepath.IsAbs(root) {
		return 0, fmt.Errorf("hub: %q is not an absolute folder", root)
	}
	root = filepath.Clean(root)
	models := LMStudioModels(home, root)
	found := findLMStudioModel(models, strings.TrimSpace(path))
	if found == nil || len(found.Files) == 0 {
		return 0, ErrNotLMStudioModel
	}
	shared := filesUsedByOthers(models, found.Path)
	storeFiles, err := installedFiles(root)
	if err != nil {
		return 0, err
	}

	moves := make([]fileMove, 0, len(found.Files))
	for _, source := range found.Files {
		rel, err := filepath.Rel(found.Folder, source)
		if err != nil {
			return 0, err
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return 0, fmt.Errorf("hub: %q is outside %q", source, found.Folder)
		}
		target := filepath.Join(root, rel)
		info, err := os.Lstat(source)
		if err != nil {
			return 0, err
		}
		if !info.Mode().IsRegular() {
			return 0, fmt.Errorf("hub: %q is not a regular file", source)
		}
		targetInfo, err := os.Lstat(target)
		if err == nil {
			if targetInfo.Mode().IsRegular() && targetInfo.Size() == info.Size() && storeFiles[filepath.Clean(target)] {
				if shared[source] {
					// The store already holds this file and another LM Studio model
					// still needs the source copy.
					continue
				}
				moves = append(moves, fileMove{from: source, to: target, size: info.Size(), mode: migrateDrop})
				continue
			}
			return 0, fmt.Errorf("%w: %s", ErrMigrateTargetExists, target)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		mode := migrateMove
		if shared[source] {
			mode = migrateCopy
		}
		moves = append(moves, fileMove{from: source, to: target, size: info.Size(), mode: mode})
	}

	placed := make([]fileMove, 0, len(moves))
	var total int64
	for _, mv := range moves {
		if mv.mode == migrateDrop {
			continue
		}
		var moveErr error
		if mv.mode == migrateCopy {
			moveErr = copyFileExclusive(mv.from, mv.to)
		} else {
			moveErr = moveFile(mv.from, mv.to)
		}
		if moveErr != nil {
			if rollbackErr := rollbackMoves(placed, root); rollbackErr != nil {
				return 0, errors.Join(moveErr, rollbackErr)
			}
			return 0, moveErr
		}
		placed = append(placed, mv)
		total += mv.size
	}
	var cleanupErrs []error
	for _, mv := range moves {
		switch mv.mode {
		case migrateDrop:
			if err := os.Remove(mv.from); err != nil && !errors.Is(err, fs.ErrNotExist) {
				cleanupErrs = append(cleanupErrs, err)
				continue
			}
			pruneEmpty(filepath.Dir(mv.from), found.Folder)
		case migrateMove:
			pruneEmpty(filepath.Dir(mv.from), found.Folder)
		}
	}
	if err := errors.Join(cleanupErrs...); err != nil {
		return 0, err
	}
	return total, nil
}

// installedFiles lists the files the store's installed models already use, which is
// what lets a second quant reuse a projector an earlier migration put there.
func installedFiles(root string) (map[string]bool, error) {
	out := map[string]bool{}
	info, err := os.Stat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("hub: %q is not a folder", root)
	}
	models, err := InstalledModels(root, "")
	if err != nil {
		return nil, err
	}
	for _, model := range models {
		for _, file := range model.Files {
			out[filepath.Clean(file)] = true
		}
	}
	return out, nil
}

// DeleteLMStudioModel deletes one LM Studio model set and answers the bytes it freed.
// A file another listed model still uses — a projector shared by two quants, for
// example — is kept until that model is deleted too.
func DeleteLMStudioModel(home, storeRoot, path string) (int64, error) {
	models := LMStudioModels(home, storeRoot)
	found := findLMStudioModel(models, strings.TrimSpace(path))
	if found == nil {
		return 0, ErrNotLMStudioModel
	}
	shared := filesUsedByOthers(models, found.Path)
	var freed int64
	for _, file := range found.Files {
		if shared[file] {
			continue
		}
		info, err := os.Stat(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return freed, err
		}
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return freed, err
		}
		freed += info.Size()
	}
	for _, file := range found.Files {
		if shared[file] {
			continue
		}
		pruneEmpty(filepath.Dir(file), found.Folder)
	}
	return freed, nil
}

// moveFile places src at dst with no overwrite: a hard link on one filesystem, a copy
// on another. The source is removed only after the destination is complete, and a
// failed move leaves neither a partial destination nor a missing source.
func moveFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hub: %q is not a regular file", src)
	}
	if err := os.Link(src, dst); err == nil {
		if err := os.Remove(src); err != nil {
			if removeErr := os.Remove(dst); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
				return errors.Join(err, removeErr)
			}
			return err
		}
		return nil
	}
	if err := copyFileExclusive(src, dst); err != nil {
		return err
	}
	if err := os.Remove(src); err != nil {
		if removeErr := os.Remove(dst); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			return errors.Join(err, removeErr)
		}
		return err
	}
	return nil
}

// copyFileExclusive creates dst from src without overwriting anything. A failed copy
// removes the partial destination and leaves the source untouched.
func copyFileExclusive(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hub: %q is not a regular file", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		if closeErr := in.Close(); closeErr != nil {
			return errors.Join(err, closeErr)
		}
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeOutErr := out.Close()
	closeInErr := in.Close()
	if err := errors.Join(copyErr, closeOutErr, closeInErr); err != nil {
		if removeErr := os.Remove(dst); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			return errors.Join(err, removeErr)
		}
		return err
	}
	return nil
}

// rollbackMoves undoes files already placed by a migration that failed later: a copied
// file is removed, a moved file is put back at its source, and folders the attempt
// created in the store are pruned.
func rollbackMoves(moved []fileMove, storeRoot string) error {
	var errs []error
	for i := len(moved) - 1; i >= 0; i-- {
		mv := moved[i]
		if mv.mode == migrateCopy {
			if err := os.Remove(mv.to); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("hub: roll back %q: %w", mv.to, err))
				continue
			}
			pruneEmpty(filepath.Dir(mv.to), storeRoot)
			continue
		}
		if err := moveFile(mv.to, mv.from); err != nil {
			errs = append(errs, fmt.Errorf("hub: roll back %q: %w", mv.from, err))
			continue
		}
		pruneEmpty(filepath.Dir(mv.to), storeRoot)
	}
	return errors.Join(errs...)
}
