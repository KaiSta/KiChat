package hub

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// TargetPath is where one repository file is written: `<dir>/<org>/<repo>/<path>`.
//
// The layout is not cosmetic. It is Hugging Face's own, LM Studio's, and what
// `runtime.ScanModelFolder`'s `relativeModel` already renders as `unsloth/Qwen3-8B-GGUF`
// in the model list — so a file installed from the store is listed with the name it has
// upstream, and two quants of one model sit together without the app inventing a folder
// scheme of its own.
//
// A repository path with directories keeps them (`subdir/model.gguf` lands under
// `subdir/`), because two files in one repository may share a base name and flattening
// would silently overwrite one with the other.
//
// It refuses rather than guesses: an empty folder, a repository that is not
// `org/name`, and a path that climbs out of the target (`..`) are errors, because the
// alternative is writing a model into somebody's home directory.
func TargetPath(dir, repo, path string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", errors.New("hub: no target folder")
	}
	if !filepath.IsAbs(dir) {
		// A bare name resolves against whatever directory the app was started from, which
		// has nothing to do with where the user keeps models — the same reason the folder
		// scan refuses one.
		return "", fmt.Errorf("hub: %q is not an absolute folder", dir)
	}
	repo = strings.Trim(strings.TrimSpace(repo), "/")
	if repo == "" {
		return "", errors.New("hub: a repository is required")
	}
	repoParts := strings.Split(repo, "/")
	if len(repoParts) < 2 {
		return "", fmt.Errorf("hub: %q is not an org/name repository", repo)
	}
	safeRepo := make([]string, 0, len(repoParts))
	for _, part := range repoParts {
		segment, err := safeSegment(part)
		if err != nil {
			return "", fmt.Errorf("hub: repository %q: %w", repo, err)
		}
		safeRepo = append(safeRepo, segment)
	}

	safePath, err := safeRepoPath(path)
	if err != nil {
		return "", err
	}
	parts := append([]string{dir}, safeRepo...)
	parts = append(parts, safePath...)
	return filepath.Join(parts...), nil
}

// safeRepoPath splits a repository path into segments that are safe to write.
func safeRepoPath(path string) ([]string, error) {
	path = strings.TrimPrefix(strings.TrimSpace(path), "/")
	if path == "" {
		return nil, errors.New("hub: a file path is required")
	}
	raw := strings.Split(path, "/")
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		switch part {
		case "", ".":
			// A doubled or trailing slash is a spelling, not a directory.
			continue
		case "..":
			return nil, fmt.Errorf("hub: %q climbs out of the target folder", path)
		}
		segment, err := safeSegment(part)
		if err != nil {
			return nil, fmt.Errorf("hub: %q: %w", path, err)
		}
		out = append(out, segment)
	}
	if len(out) == 0 {
		return nil, errors.New("hub: a file path is required")
	}
	return out, nil
}

// safeSegment makes one published name safe to create on every platform this app runs
// on, and leaves everything else exactly as published.
//
// The file name is the model: `Qwen3-8B-Q4_K_M.gguf` is what the folder list shows and
// what tells two quants apart, so it is not lowercased, shortened or reorganised. What
// changes is only what a filesystem refuses — the characters Windows reserves, a name
// that is nothing but dots, and the device names (`CON`, `NUL`, `LPT1`, …) that are
// files in every directory on Windows and cannot be created.
//
// A separator inside a segment becomes `_`: a repository path is split on `/` before
// this runs, so a backslash here is either a Windows path someone published by mistake
// or an attempt to escape, and neither should become a directory.
func safeSegment(name string) (string, error) {
	var b strings.Builder
	for _, r := range name {
		switch r {
		case '<', '>', ':', '"', '\\', '|', '?', '*':
			b.WriteByte('_')
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteByte('_')
				continue
			}
			b.WriteRune(r)
		}
	}
	out := strings.TrimRight(b.String(), " .")
	out = strings.TrimLeft(out, " ")
	if out == "" || out == "." || out == ".." {
		return "", fmt.Errorf("%q is not a usable name", name)
	}
	if isWindowsDevice(out) {
		out = "_" + out
	}
	return out, nil
}

// isWindowsDevice reports whether a name is one of Windows' reserved device names,
// with or without an extension (`NUL`, `nul.txt`).
func isWindowsDevice(name string) bool {
	base := name
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(strings.TrimSpace(base)) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	upper := strings.ToUpper(base)
	for _, prefix := range []string{"COM", "LPT"} {
		if rest, found := strings.CutPrefix(upper, prefix); found && len(rest) == 1 && rest[0] >= '1' && rest[0] <= '9' {
			return true
		}
	}
	return false
}
