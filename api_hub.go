package main

import (
	"context"
	"path"
	"path/filepath"
	"strings"

	"kichat/internal/hub"
	rt "kichat/internal/runtime"
)

// The model store's bridge: the Hugging Face catalogue, one repository's GGUF files, and
// the download queue behind a polled status. The engine is `internal/hub`; the window is
// not built yet, and documentation/STORE.md §8 is the surface this follows.
//
// Every list here is built with a non-nil slice. A nil Go slice marshals to `null`, and a
// view that maps over the answer on arrival — which is what an empty search result and an
// empty queue both are — throws on it. `runtime_status_test.go` records the day that took
// a whole Settings screen down; `api_hub_test.go` pins the same rule for these three.
//
// The rows are the bridge's own types rather than `hub.Repo` and `hub.Status`. That is
// partly shape — a `time.Time` and an `int64` unix second are different things to a view
// — and partly the generator: it emits a class per struct and resolves a field to the
// type's own name, so `hub.State` (a named string the engine needs) would arrive as a
// reference to something models.ts never defines.

// HubRepo is one search result, trimmed to what the store view shows.
type HubRepo struct {
	ID        string `json:"id"`
	Author    string `json:"author"`
	Downloads int    `json:"downloads"`
	Likes     int    `json:"likes"`
	// LastModified is unix seconds: the view formats a date in the interface language,
	// and a `time.Time` would cross the bridge as whatever Wails likes today.
	LastModified int64 `json:"lastModified"`
	Gated        bool  `json:"gated"`
	// NeedsAccess is the one thing the view cannot work out for itself: a private
	// repository is gated in the API's spelling but not in the licence one, and both
	// mean "a token is required" to the person clicking the row.
	NeedsAccess bool `json:"needsAccess"`
	// Tags is never nil, for the reason every list in this file is never nil.
	Tags []string `json:"tags"`
}

// HubFile is one downloadable file of a repository: a model, or the projector a vision
// model needs beside it.
type HubFile struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	// Digest is `sha256:<hex>` when the Hub reports one, empty when the file is too
	// small to be stored through LFS. Empty means "cannot be verified", never "checked".
	Digest string `json:"digest"`
	// Projector marks an mmproj file. It is not a model on its own: llama.cpp loads it
	// beside one, and a row offering to start it would start nothing. The rule is
	// runtime.IsProjector, shared with the folder scan that skips the same files — see
	// the comment there for how publishers spell the token.
	Projector bool `json:"projector"`
}

// HubDownloadSpec is one file the window asks for. It is the bridge's own type rather
// than the engine's `hub.DownloadRequest` so the window's shape is not the engine's.
type HubDownloadSpec struct {
	Repo     string `json:"repo"`
	Revision string `json:"revision"`
	Path     string `json:"path"`
	// TargetDir is where the `<org>/<repo>/` folder is created. Empty means the
	// store's own folder, `<dataDir>/models`.
	TargetDir string `json:"targetDir"`
	// Size and Digest come from HubRepoFiles. Without them the download still lands, it
	// just cannot be verified.
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// HubDownload is one row of the queue as the view reads it.
type HubDownload struct {
	ID        string `json:"id"`
	Repo      string `json:"repo"`
	Revision  string `json:"revision"`
	Path      string `json:"path"`
	TargetDir string `json:"targetDir"`
	Target    string `json:"target"`
	Size      int64  `json:"size"`
	Done      int64  `json:"done"`
	Digest    string `json:"digest"`
	// State is `queued`, `downloading`, `paused`, `failed` or `done`, and `cancelled`
	// only in the answer to a cancel. It is a plain string because the view looks it up
	// in its own dictionary; a named type buys nothing there.
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// HubStatus is the queue as the view polls it.
//
// Polled, not pushed, at the runtime panel's cadence: a download outlives the call that
// started it, and a poll cannot miss the end of one. Nothing here does network I/O —
// every number is already in memory.
type HubStatus struct {
	// Downloads is never nil: the view maps over it the moment an answer arrives.
	Downloads []HubDownload `json:"downloads"`
	// Dir is where a download goes when the caller names no folder, so the view can say
	// where the models land without guessing.
	Dir string `json:"dir"`
	// PersistError says the queue is not being written: the download works, and it will
	// not survive a restart. The view shows it beside the list rather than replacing it.
	PersistError string `json:"persistError,omitempty"`
}

// HubSearch lists GGUF repositories.
//
// The search is filtered to GGUF by the engine: this store installs GGUF files, and an
// unfiltered search would fill the list with checkpoints llama.cpp cannot load.
func (a *App) HubSearch(query, sort string, limit int) ([]HubRepo, error) {
	client, _, err := a.hubServices()
	if err != nil {
		return nil, err
	}
	repos, err := client.Search(context.Background(), hub.SearchOptions{Query: query, Sort: sort, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]HubRepo, 0, len(repos))
	for _, repo := range repos {
		out = append(out, HubRepo{
			ID:           repo.ID,
			Author:       repo.Author,
			Downloads:    repo.Downloads,
			Likes:        repo.Likes,
			LastModified: repo.LastModified.Unix(),
			Gated:        bool(repo.Gated),
			NeedsAccess:  repo.NeedsAccess(),
			// Appended rather than carried: the engine's slice may be nil for a
			// repository with no tags, and null is what the view cannot draw.
			Tags: append([]string{}, repo.Tags...),
		})
	}
	return out, nil
}

// HubRepoFiles lists the files of one repository worth downloading.
//
// The tree also holds READMEs, tokenizer configs and quantisation notes of every other
// file in the repository; only GGUFs are offered, and the mmproj entries are marked so
// the view can offer one as an addition to a model rather than as a model.
func (a *App) HubRepoFiles(repo, revision string) ([]HubFile, error) {
	client, _, err := a.hubServices()
	if err != nil {
		return nil, err
	}
	files, err := client.Tree(context.Background(), repo, revision)
	if err != nil {
		return nil, err
	}
	out := make([]HubFile, 0, len(files))
	for _, file := range files {
		name := path.Base(file.Path)
		if !strings.HasSuffix(strings.ToLower(name), ".gguf") {
			continue
		}
		out = append(out, HubFile{
			Path:      file.Path,
			Name:      name,
			Size:      file.Size,
			Digest:    file.Digest,
			Projector: rt.IsProjector(name),
		})
	}
	return out, nil
}

// StartHubDownload queues one file, or resumes the row that already holds it.
//
// It returns at once, with the row the queue made: the transfer runs in the queue's own
// goroutine and the view follows it through GetHubStatus.
func (a *App) StartHubDownload(spec HubDownloadSpec) (HubDownload, error) {
	_, queue, err := a.hubServices()
	if err != nil {
		return HubDownload{}, err
	}
	dir := strings.TrimSpace(spec.TargetDir)
	if dir == "" {
		dir = a.hubDownloadDir()
	}
	status, err := queue.Add(hub.DownloadRequest{
		Repo:      spec.Repo,
		Revision:  spec.Revision,
		Path:      spec.Path,
		TargetDir: dir,
		Size:      spec.Size,
		Digest:    spec.Digest,
	})
	return mapHubDownload(status), err
}

// PauseHubDownload stops a download and keeps its bytes, so resuming continues rather
// than starts over.
func (a *App) PauseHubDownload(id string) (HubDownload, error) {
	_, queue, err := a.hubServices()
	if err != nil {
		return HubDownload{}, err
	}
	status, err := queue.Pause(id)
	return mapHubDownload(status), err
}

// ResumeHubDownload continues a paused or failed download from the bytes on disk.
func (a *App) ResumeHubDownload(id string) (HubDownload, error) {
	_, queue, err := a.hubServices()
	if err != nil {
		return HubDownload{}, err
	}
	status, err := queue.Resume(id)
	return mapHubDownload(status), err
}

// CancelHubDownload removes a download and the part file it wrote. The answer says
// `cancelled`, because by the time it is read the row is gone.
func (a *App) CancelHubDownload(id string) (HubDownload, error) {
	_, queue, err := a.hubServices()
	if err != nil {
		return HubDownload{}, err
	}
	status, err := queue.Cancel(id)
	return mapHubDownload(status), err
}

// GetHubStatus reports the queue: every row, its state and its byte count.
func (a *App) GetHubStatus() (HubStatus, error) {
	_, queue, err := a.hubServices()
	if err != nil {
		return HubStatus{}, err
	}
	rows := queue.Statuses()
	status := HubStatus{
		Downloads: make([]HubDownload, 0, len(rows)),
		Dir:       a.hubDownloadDir(),
	}
	for _, row := range rows {
		status.Downloads = append(status.Downloads, mapHubDownload(row))
	}
	if persistErr := queue.PersistError(); persistErr != nil {
		status.PersistError = persistErr.Error()
	}
	return status, nil
}

// hubServices returns the store's API client and its download queue, building them once.
//
// They are built on first use rather than at startup because the queue's rows live in
// the database, which is opened after the window starts: a queue built at launch would
// hold no store and never persist a byte.
func (a *App) hubServices() (*hub.Client, *hub.Manager, error) {
	if err := a.ensure(); err != nil {
		return nil, nil, err
	}
	a.hubMu.Lock()
	defer a.hubMu.Unlock()
	if a.hubAPI == nil {
		a.hubAPI = hub.NewClient()
	}
	if a.hubQueue == nil {
		a.hubQueue = hub.NewManager(a.hubAPI, a.store)
	}
	return a.hubAPI, a.hubQueue, nil
}

// closeHub stops the queue. It is called before the store closes, because closing the
// queue is what writes the rows of the downloads it had to stop.
//
// The queue is kept rather than dropped: a binding that arrives after the window started
// closing then answers ErrClosed from the queue it knows, instead of building a second
// one that nothing would ever stop.
func (a *App) closeHub() {
	a.hubMu.Lock()
	queue := a.hubQueue
	a.hubMu.Unlock()
	if queue != nil {
		queue.Close()
	}
}

// hubDownloadDir is where the store's models go unless the caller names a folder.
//
// Beside the encrypted database rather than in the user's model library: the library is
// a folder the app is told about and may not even exist, and an uninstall of it must not
// take the store's downloads with it.
func (a *App) hubDownloadDir() string {
	return filepath.Join(a.dataDir, "models")
}

// mapHubDownload converts one queue row for the window.
func mapHubDownload(status hub.Status) HubDownload {
	return HubDownload{
		ID:        status.ID,
		Repo:      status.Repo,
		Revision:  status.Revision,
		Path:      status.Path,
		TargetDir: status.TargetDir,
		Target:    status.Target,
		Size:      status.Size,
		Done:      status.Done,
		Digest:    status.Digest,
		State:     string(status.State),
		Error:     status.Error,
	}
}
