package main

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"kichat/internal/config"
	"kichat/internal/hub"
	rt "kichat/internal/runtime"
	"kichat/internal/uimsg"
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
	// Drafter marks a DFlash speculation drafter. Like a projector it is loaded beside
	// its target model, never started as one.
	Drafter bool `json:"drafter"`
	// Installed says this file already sits where the store would put it, so the row shows
	// that instead of offering a second download of the same bytes (§6.4).
	Installed bool `json:"installed"`
	// Files is every file an install queues: the model, split shards, a shared engram
	// table (marked lazy) and the matching projector or DFlash drafter. Never nil, because
	// the view maps it.
	Files []HubPickFile `json:"files"`
	// EngramDir is where lazy files go when Runtime.EngramDir names a folder.
	EngramDir string `json:"engramDir"`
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
	// Size and Digest come from the tree listing — HubRepoFiles or an update check.
	// Without them the download still lands, it just cannot be verified.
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
// file in the repository; only GGUFs are offered, and mmproj and dflash entries are marked
// so the view can offer one as an addition to a model rather than as a model. Every row
// carries the complete set an Install queues, including split shards, a shared engram
// table, the matching projector and a DFlash drafter.
func (a *App) HubRepoFiles(repo, revision string) ([]HubFile, error) {
	client, _, err := a.hubServices()
	if err != nil {
		return nil, err
	}
	files, err := client.Tree(context.Background(), repo, revision)
	if err != nil {
		return nil, err
	}
	// The other place a shard can be: an install names the engram folder for the one file
	// llama.cpp reads from disk, so the row for that file has to count it there too.
	engramFolder := strings.TrimSpace(a.Settings().Runtime.EngramDir)
	modelsRoot := a.hubDownloadDir()
	out := make([]HubFile, 0, len(files))
	for _, file := range files {
		name := path.Base(file.Path)
		if !strings.HasSuffix(strings.ToLower(name), ".gguf") {
			continue
		}
		parts := hub.InstallSet(files, file)
		engramDir := ""
		for _, part := range parts {
			if part.Lazy {
				engramDir = engramFolder
				break
			}
		}
		partFiles := hubPickFiles(parts)
		installed := len(partFiles) > 0
		for i := range partFiles {
			partFiles[i].Installed = hub.InstalledFile(modelsRoot, engramFolder, repo, parts[i].Path)
			if !partFiles[i].Installed {
				installed = false
			}
		}
		out = append(out, HubFile{
			Path:      file.Path,
			Name:      name,
			Size:      file.Size,
			Digest:    file.Digest,
			Projector: rt.IsProjector(name),
			Drafter:   rt.IsDrafter(name),
			Installed: installed,
			Files:     partFiles,
			EngramDir: engramDir,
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
		// The token is read from the secret store here, and replaced on the same client
		// by SetHFToken: the queue below holds this pointer, so a token saved after the
		// store was opened has to reach the downloads already in it.
		a.hubAPI = hub.NewClient(hub.WithToken(a.hubToken()))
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

// hubToken is the Hugging Face token from the secret store, empty when the user has not
// saved one. Nothing public needs it; a gated or private repository does.
func (a *App) hubToken() string {
	if a.secrets == nil {
		return ""
	}
	token, _ := a.secrets.Get(config.HFTokenKeyName)
	return token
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

// HubPick is one recommended model, resolved against its repository for this machine.
//
// The row is the bridge's own type for the reason every row here is: the window formats
// every number, and `hub.Kind`/`hub.Placement` are named strings the generator would
// reference without emitting.
type HubPick struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	// Digest is `sha256:<hex>` when the Hub reports one, so an install from the shelf is
	// verified like one from a search.
	Digest string `json:"digest"`
	// Kind is `dense` or `mixture`; Placement is `fits`, `cpu`, `experts-ram` or
	// `unchecked`. The view looks both up in its own dictionary.
	Kind      string `json:"kind"`
	Placement string `json:"placement"`
	// Files is every file the pick installs, in order: one for a single quant, the shards
	// of a split set otherwise, first shard first. The view starts one download per entry,
	// because the queue is per file and a set's progress is its files' (§6).
	Files []HubPickFile `json:"files"`
	// LazyBytes is the part of Size that llama.cpp reads from disk per token instead of
	// holding, 0 for a row that is held whole. OnCardBytes and InRamBytes split what the
	// machine does hold, never Size: a download figure would claim memory it never takes.
	LazyBytes int64 `json:"lazyBytes"`
	// EngramDir is where that lazy file is installed instead of beside its sibling —
	// Runtime.EngramDir when it names a folder, "" for the store's own. The view passes
	// it as the target of the lazy file only, because relocating the weights too would
	// lose the sibling llama.cpp loads them from.
	EngramDir string `json:"engramDir"`
	// OnCardBytes and InRamBytes split what the pick installs — the model and the projector
	// or DFlash drafter it brings — because that is what the card has to hold. InRamBytes
	// is 0 when everything fits, and both are 0 when nothing was measured.
	OnCardBytes int64 `json:"onCardBytes"`
	InRamBytes  int64 `json:"inRamBytes"`
	// Installed is true when every file this pick installs is already on disk, so the row
	// stops offering Install for a model the machine already has. Read at recommendation
	// time, which is when the store is opened and after a download finishes.
	Installed bool `json:"installed"`
	// OverRam is true when the row has to keep more in system memory than this machine
	// has (hub.OverSystemRAM): the split above is still the honest one, but the row cannot
	// run as shown and says so. False when nothing was measured.
	OverRam bool `json:"overRam"`
	// Why is an i18n key (hub.why.*), because a recommendation without a reason is an
	// advert. The table's own Since does not cross the bridge: no row shows it.
	Why string `json:"why"`
	// Needs is never nil: the view maps over it.
	Needs []string `json:"needs"`
	// Blocked is the i18n key of what stops this row from being installed on the runtime
	// the settings name, empty when nothing does. The view disables Install and shows the
	// sentence; it does not work the rule out for itself (hub.Pick.Blocked).
	Blocked string `json:"blocked"`
	// The projector a vision pick installs beside its model, when it has one.
	ProjectorPath   string `json:"projectorPath"`
	ProjectorName   string `json:"projectorName"`
	ProjectorSize   int64  `json:"projectorSize"`
	ProjectorDigest string `json:"projectorDigest"`
	// The DFlash drafter a pick installs beside its model, when it has one.
	DrafterPath   string `json:"drafterPath"`
	DrafterName   string `json:"drafterName"`
	DrafterSize   int64  `json:"drafterSize"`
	DrafterDigest string `json:"drafterDigest"`
}

// HubPickFile is one file of a pick or a repository row: what StartHubDownload takes.
type HubPickFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	// Lazy is the shard llama.cpp reads from disk per token instead of holding.
	Lazy bool `json:"lazy"`
	// Installed says this file already sits where the install would put it, so a
	// partly installed set fetches only the files it is missing.
	Installed bool `json:"installed"`
}

// hubPickFiles is Pick.Files as the bridge sends it: never nil, because the view maps
// over it.
func hubPickFiles(files []hub.PickFile) []HubPickFile {
	out := make([]HubPickFile, 0, len(files))
	for _, file := range files {
		out = append(out, HubPickFile{Path: file.Path, Size: file.Size, Digest: file.Digest, Lazy: file.Lazy})
	}
	return out
}

// HubShelfGroup is one tier's rows of one kind: the dense picks, and — when a mixture is
// larger than the card — the mixture picks in a group of their own, because that row is
// run differently and must not read as a dense model that fits.
type HubShelfGroup struct {
	Kind string    `json:"kind"`
	Rows []HubPick `json:"rows"`
}

// HubShelf is what the store's first screen shows: the picks for the tier the measured
// device memory falls into, and the tier floors for "Show all tiers".
type HubShelf struct {
	// Measured is false when no device reported a size or free memory — no runtime
	// installed, or none running yet. The view then asks for a runtime instead of
	// inventing a tier.
	Measured bool `json:"measured"`
	// MinVRAM is the tier floor in GiB that was answered, 0 when nothing was measured.
	MinVRAM int64 `json:"minVram"`
	// Tiers is every floor the table has, ascending, never nil.
	Tiers []int64 `json:"tiers"`
	// SystemRamBytes is the physical memory the machine reports, 0 when it did not say.
	// Each row's OverRam is judged against it, and the warning quotes it: "needs 13.4 GB,
	// this machine has 8 GB" is a limit a user can act on, where a bare flag is not.
	SystemRamBytes int64 `json:"systemRamBytes"`
	// Groups is never nil: groups dense first, then mixture.
	Groups []HubShelfGroup `json:"groups"`
	// Incomplete says at least one pick could not be checked just now (a tree that timed
	// out, a rate limit). The rows that did resolve are still there: hiding all of them
	// because one repository was slow is a worse answer than saying so.
	Incomplete bool `json:"incomplete"`
}

// HubRecommendations resolves the curated table for a machine whose cards are totalVRAM
// bytes and have freeVRAM free: the tier comes from the size and each row's placement from
// what is free, so an 8 GiB card reporting 7.6 GiB free is still the 8 GiB tier and gets
// the row written for it, labelled with the memory it really has.
// totalVRAM 0 means the launcher named devices without their size, and free stands in.
// Rows are resolved against their own repositories, because a hard-coded list that is
// never checked is a list that rots (§7.4): a pattern that matches nothing is dropped
// rather than offered, and a vision row without its projector is not offered.
//
// A mixture row is offered above its own floor as well (hub.Recommendation.CarriesOver),
// so a 16 GiB card is offered the 22 GB A3B with its experts in system RAM: the case the
// shelf exists for is not one tier wide.
//
// Each call reads one tree per repository — two or three requests for the shelf — and
// nothing is cached, because the shelf is drawn on the store's first screen and again
// when the user asks for another tier, not on a keystroke. `HubSearch`/`HubRepoFiles`
// cover the browsing half.
func (a *App) HubRecommendations(freeVRAM, totalVRAM int64) (HubShelf, error) {
	client, _, err := a.hubServices()
	if err != nil {
		return HubShelf{}, err
	}
	shelf := HubShelf{
		Tiers:  hub.TierGigabytes(),
		Groups: make([]HubShelfGroup, 0, 2),
	}
	// A tier is a card size, so it comes from the sizes and falls back to the free figure
	// only when the launcher named none; 0 from both is nothing measured, and then the
	// store asks for a runtime instead of guessing (§7.2).
	tierMemory := max(totalVRAM, freeVRAM)
	if tierMemory <= 0 {
		return shelf, nil
	}
	shelf.Measured = true
	shelf.MinVRAM = hub.TierFor(tierMemory)
	// The spill a mixture keeps in system memory is judged against what the machine has,
	// not against its card: a row can fit the card and still not run.
	systemRAM := a.systemMemoryBytes()
	shelf.SystemRamBytes = systemRAM
	settings := a.Settings()
	prismInstalled := a.prismBuildInstalled()
	engramFolder := strings.TrimSpace(settings.Runtime.EngramDir)
	// Where an installed file sits, read once for every row: the store's own folder, and the
	// engram folder for the one shard an install may put elsewhere.
	modelsRoot := a.hubDownloadDir()
	recs := hub.RecommendationsFor(tierMemory)
	dense := make([]HubPick, 0, len(recs))
	mixture := make([]HubPick, 0, 1)
	for _, rec := range recs {
		pick, err := hub.Resolve(context.Background(), client, rec, freeVRAM)
		if errors.Is(err, hub.ErrNoMatch) {
			// The repository renamed or re-uploaded the file. The row is gone rather than
			// offering an Install that would 404.
			continue
		}
		if err != nil {
			shelf.Incomplete = true
			continue
		}
		// Only a pick with a read-from-disk shard relocates a file; anything else is
		// installed beside its siblings whatever this setting says.
		engramDir := ""
		if pick.LazyBytes > 0 {
			engramDir = engramFolder
		}
		row := mapHubPick(pick, prismInstalled, engramDir)
		for i := range row.Files {
			row.Files[i].Installed = hub.InstalledFile(modelsRoot, engramFolder, pick.Repo, pick.Files[i].Path)
		}
		row.OverRam = hub.OverSystemRAM(pick.InRAM, systemRAM)
		row.Installed = hub.PickInstalled(pick, modelsRoot, engramFolder)
		if pick.Placement == hub.PlacementExpertsRAM {
			mixture = append(mixture, row)
			continue
		}
		if pick.CarriesOver(shelf.MinVRAM) {
			// A mixture carried up from a lower tier that fits entirely on this card. The
			// row is here for weights that have to leave the card; where they do not, the
			// tier's own picks spend the memory better and a mixture group with nothing in
			// system RAM would be a heading that lies.
			continue
		}
		dense = append(dense, row)
	}
	if len(dense) > 0 {
		shelf.Groups = append(shelf.Groups, HubShelfGroup{Kind: string(hub.KindDense), Rows: dense})
	}
	if len(mixture) > 0 {
		shelf.Groups = append(shelf.Groups, HubShelfGroup{Kind: string(hub.KindMixture), Rows: mixture})
	}
	return shelf, nil
}

// systemMemoryBytes is how much physical memory this machine has, 0 when it cannot be
// read.
//
// A field on the app rather than a call, so a test states the figure instead of depending
// on the memory of whichever machine runs the suite: the shelf's warning is then pinned
// without a 32 GB test host.
func (a *App) systemMemoryBytes() int64 {
	if a.systemMemory != nil {
		return a.systemMemory()
	}
	return rt.SystemMemoryBytes()
}

// mapHubPick converts one resolved recommendation for the window.
//
// The distribution is what makes a row installable or not, so the answer travels as a
// reason on the row rather than as a field the view has to compare against every pick.
func mapHubPick(pick hub.Pick, prismInstalled bool, engramDir string) HubPick {
	return HubPick{
		ID:              pick.ID,
		Repo:            pick.Repo,
		Path:            pick.Path,
		Name:            pick.Name,
		Size:            pick.Size,
		Digest:          pick.Digest,
		Kind:            string(pick.Kind),
		Placement:       string(pick.Placement),
		Files:           hubPickFiles(pick.Files),
		LazyBytes:       pick.LazyBytes,
		EngramDir:       engramDir,
		OnCardBytes:     pick.OnCard,
		InRamBytes:      pick.InRAM,
		Why:             pick.Why,
		Blocked:         pick.Blocked(prismInstalled),
		Needs:           append([]string{}, pick.Needs...),
		ProjectorPath:   pick.Projector,
		ProjectorName:   pick.ProjectorName,
		ProjectorSize:   pick.ProjectorSize,
		ProjectorDigest: pick.ProjectorDigest,
		DrafterPath:     pick.Drafter,
		DrafterName:     pick.DrafterName,
		DrafterSize:     pick.DrafterSize,
		DrafterDigest:   pick.DrafterDigest,
	}
}

// prismBuildInstalled reports whether a build of PrismML's fork is on disk, which is what
// a ternary model needs.
//
// The store asks this rather than the source the settings name: with per-file pins the
// source a model runs on is a fact about the file, so a ternary row is installable as
// soon as the fork's build is there, whatever the default picker says.
func (a *App) prismBuildInstalled() bool {
	for _, build := range a.installer.Builds() {
		if rt.PrismML.VariantOfDir(build.Dir) != "" {
			return true
		}
	}
	return false
}

// HubInstalledModel is one model already in the store's folder, as the installed list draws
// it: the file a start names, the name the row shows, the quant's folder under the models
// root, and what deleting it would free.
type HubInstalledModel struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Model string `json:"model"`
	Size  int64  `json:"size"`
}

// installedModels reads what the store's folder holds. A folder that does not exist
// yet is empty rather than an error: it is created at the first install (§3).
func (a *App) installedModels() (models []hub.Installed, modelsRoot, engramDir string, err error) {
	modelsRoot = a.hubDownloadDir()
	engramDir = strings.TrimSpace(a.Settings().Runtime.EngramDir)
	models, err = hub.InstalledModels(modelsRoot, engramDir)
	if err != nil && errors.Is(err, os.ErrNotExist) {
		return []hub.Installed{}, modelsRoot, engramDir, nil
	}
	return models, modelsRoot, engramDir, err
}

// HubInstalled lists the models the store's folder holds.
//
// The disk is the answer rather than a record of what this app downloaded, so a folder
// copied in by hand, a download that finished and a model installed before this list
// existed all read the same way (§6.4).
func (a *App) HubInstalled() ([]HubInstalledModel, error) {
	models, _, _, err := a.installedModels()
	if err != nil {
		return nil, err
	}
	out := make([]HubInstalledModel, 0, len(models))
	for _, model := range models {
		out = append(out, HubInstalledModel{
			Path:  model.Path,
			Name:  model.Name,
			Model: model.Model,
			Size:  model.Size,
		})
	}
	return out, nil
}

// HubModelUpdate is one installed model whose Hugging Face repository now offers
// different bytes, a renamed file, or a set with another shard.
type HubModelUpdate struct {
	// Path is the installed model's identity, matching HubInstalledModel.Path.
	Path string `json:"path"`
	Size int64  `json:"size"`
	// Files are the changed and new files to queue through StartHubDownload.
	Files []HubDownloadSpec `json:"files"`
	// Remove is never nil: old files the window asks HubCleanupModelUpdate to delete
	// once every file above is in place.
	Remove []string `json:"remove"`
}

// HubUpdateCleanup is the answer to deleting an update's old files.
type HubUpdateCleanup struct {
	// Done is false while a new file is not in place yet, so the old model stays whole.
	Done  bool  `json:"done"`
	Freed int64 `json:"freed"`
}

// HubInstalledUpdates checks the installed models against their Hugging Face
// repositories and lists the models with a newer file. A repository that cannot be
// reached is left out rather than failing the whole list, so an offline check shows
// the models and any updates it could still find.
func (a *App) HubInstalledUpdates() ([]HubModelUpdate, error) {
	client, _, err := a.hubServices()
	if err != nil {
		return nil, err
	}
	models, modelsRoot, engramDir, err := a.installedModels()
	if err != nil {
		return nil, err
	}
	var cache hub.DigestCache
	if a.store != nil {
		cache = a.store
	}
	updates, err := hub.CheckUpdates(context.Background(), client, modelsRoot, engramDir, models, cache)
	if err != nil {
		return nil, err
	}
	out := make([]HubModelUpdate, 0, len(updates))
	for _, update := range updates {
		files := make([]HubDownloadSpec, 0, len(update.Files))
		for _, file := range update.Files {
			files = append(files, HubDownloadSpec{
				Repo:      update.Repo,
				Revision:  "main",
				Path:      file.Path,
				TargetDir: file.TargetDir,
				Size:      file.Size,
				Digest:    file.Digest,
			})
		}
		out = append(out, HubModelUpdate{
			Path:   update.Path,
			Size:   update.Size,
			Files:  files,
			Remove: append([]string{}, update.Remove...),
		})
	}
	return out, nil
}

// HubCleanupModelUpdate deletes the old files of an update after its new files landed.
//
// The update came back from the window, so hub.CleanupUpdate checks it against the
// installed folder again: only files of that installed model are removed, and nothing
// is deleted until every new file is present at the expected size.
func (a *App) HubCleanupModelUpdate(update HubModelUpdate) (HubUpdateCleanup, error) {
	files := make([]hub.UpdateFile, 0, len(update.Files))
	for _, file := range update.Files {
		files = append(files, hub.UpdateFile{
			Path:      file.Path,
			Size:      file.Size,
			Digest:    file.Digest,
			TargetDir: file.TargetDir,
		})
	}
	freed, done, err := hub.CleanupUpdate(a.hubDownloadDir(), strings.TrimSpace(a.Settings().Runtime.EngramDir), hub.Update{
		Path:   update.Path,
		Files:  files,
		Remove: update.Remove,
	})
	if err != nil {
		return HubUpdateCleanup{}, err
	}
	return HubUpdateCleanup{Done: done, Freed: freed}, nil
}

// HubUninstall deletes one installed model and answers the bytes that freed.
//
// The path is the row's identity, and hub.Uninstall looks it up in the list of installed
// models before deleting anything: the binding can remove what the store reports, and
// nothing else. That lookup is also why a path that is no longer there is a sentence
// rather than a deletion that quietly did nothing.
func (a *App) HubUninstall(path string) (int64, error) {
	freed, err := hub.Uninstall(a.hubDownloadDir(), a.Settings().Runtime.EngramDir, path)
	if errors.Is(err, hub.ErrNotInstalled) {
		return 0, uimsg.Errorf("hub.notInstalled", path)
	}
	return freed, err
}
