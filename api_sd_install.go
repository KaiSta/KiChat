package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"kichat/internal/config"
	"kichat/internal/images"
	rt "kichat/internal/runtime"
	"kichat/internal/uimsg"
	"kichat/internal/update"
)

// SDInstall is the state of the one download that turns a graphics card into a picture
// backend: the pinned stable-diffusion.cpp Vulkan archive.
//
// It crosses the bridge, so every field carries a json tag for the reason UpscalerInstall
// does: an untagged field arrives in the window under its Go name, and this would be the
// one status on the screen spelled in capitals.
type SDInstall struct {
	Busy  bool   `json:"busy"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Error string `json:"error"`
	// Unsupported is this machine's platform when there is no archive for it, empty when
	// there is one. The sentence that explains it is the window's.
	Unsupported string `json:"unsupported"`
	// ReleasePage is where every archive lives. It is handed over rather than written into
	// the window, so the card can offer a way out on a platform it cannot serve.
	ReleasePage string `json:"releasePage"`
	// OlderPinned is true when the folder in use names a later build than the pinned table —
	// what a newer release installed from this card leaves behind. The table's own build is
	// then not offered back over it.
	OlderPinned bool `json:"olderPinned"`
	// Size and Version describe the archive the button would fetch.
	Size    int64  `json:"size"`
	Version string `json:"version"`
	// Build is the build the installed folder says it is, read from its own name, and empty
	// when the name says nothing. It is deliberately not Version: a hand download of a later
	// release sits in a folder named after *that* release, and printing the pinned one over
	// it would be a claim the folder does not support (images.BuildTokenOf).
	Build string `json:"build"`
	// Installed, Folder and Accelerator describe what the settings point at now: whether
	// a program is found there, which folder that is, and which build its own libraries
	// say it is. A hand download reads the same way, which is why this is asked of the
	// setting rather than of this app's install directory.
	Installed   bool   `json:"installed"`
	Folder      string `json:"folder"`
	Accelerator string `json:"accelerator"`
	// StaleFolders and StaleBytes are the builds in the install directory that the settings
	// no longer point at: every install unpacks its own folder, so an upgrade leaves the
	// previous 46 MB behind until somebody removes it. Zero while a download runs, because
	// the folder being written is not a candidate and neither is anything else at that
	// moment.
	StaleFolders int   `json:"staleFolders"`
	StaleBytes   int64 `json:"staleBytes"`
}

// GetSDInstall reports that state. It does not touch the network: the archive is a table
// row, and a download's progress is what the installer has already reported.
func (a *App) GetSDInstall() (SDInstall, error) {
	if err := a.ensure(); err != nil {
		return SDInstall{}, err
	}
	status := SDInstall{ReleasePage: images.ReleasePage}
	build, err := a.sdBuildFor(goruntime.GOOS, goruntime.GOARCH)
	switch {
	case err == nil:
		status.Size, status.Version = build.Size, build.Version
	case errors.Is(err, images.ErrSDNoArchive):
		status.Unsupported = goruntime.GOOS + "/" + goruntime.GOARCH
	default:
		// A table that cannot answer is a broken build, not a state to render: the card
		// has no button for it and a sentence would only hide it.
		return SDInstall{}, err
	}
	lang := config.ModelLanguage(a.Settings().Language)
	folder := a.Settings().Images.CLIFolder
	status.Folder = folder
	if folder != "" {
		// The same call the draw makes, so "installed" here cannot mean something the
		// draw would refuse.
		if _, err := images.FindProgram(folder, lang); err == nil {
			status.Installed = true
			status.Accelerator = images.AcceleratorOf(folder)
			status.Build = images.BuildTokenOf(folder)
			status.OlderPinned = images.ReleaseNewer(build.Version, status.Build)
		}
	}
	a.sdMu.Lock()
	status.Busy = a.sdBusy
	status.Done, status.Total = a.sdDone, a.sdTotal
	status.Error = a.sdErr
	a.sdMu.Unlock()
	if a.sdInstaller != nil && !status.Busy {
		status.StaleFolders, status.StaleBytes = a.sdInstaller.Stale(folder)
	}
	return status, nil
}

// SDRelease is the answer to "has upstream released a newer stable-diffusion.cpp than the one
// this app pins?", as the engine card reads it.
//
// Error is kept apart from Newer=false for the reason AppUpdate keeps it: "nothing newer" and
// "could not ask" are different statements, and only one of them is a claim about upstream.
// There is no Checked field, unlike AppUpdate, because the card prints nothing for "current":
// the two states it renders are "newer" and "could not ask", and a reading that says neither
// is the quiet one.
type SDRelease struct {
	Newer  bool   `json:"newer"`
	Latest string `json:"latest"`
	Error  string `json:"error"`
}

// sdReleaseCheckInterval is how long one reading is reused. A release here is a master build
// every few weeks, and GitHub's unauthenticated budget is 60 requests an hour, so an hour is
// both often enough to be current and cheap enough to forget about.
const sdReleaseCheckInterval = time.Hour

// CheckSDRelease asks GitHub for the newest release and compares it with the build in use.
//
// Nothing is downloaded here: the answer is one JSON document, and the document itself is
// kept so InstallSDLatest installs exactly what the card named. A failed lookup is reported
// in the reading rather than as an error, because it is a line on a card and not a failure
// of the call, and a check that was answered once is not repeated for an hour so that
// opening the store often cannot spend the rate limit.
func (a *App) CheckSDRelease() (SDRelease, error) {
	if err := a.ensure(); err != nil {
		return SDRelease{}, err
	}
	a.sdMu.Lock()
	cached, at := a.sdRelease, a.sdReleaseAt
	a.sdMu.Unlock()
	if time.Since(at) < sdReleaseCheckInterval {
		return cached, nil
	}

	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, appUpdateTimeout)
	defer cancel()
	lookup := a.sdReleaseLookup
	if lookup == nil {
		lookup = defaultSDReleaseLookup
	}
	reading := SDRelease{}
	release, err := lookup(ctx)
	if err != nil {
		reading.Error = err.Error()
	} else {
		reading.Latest = release.Tag
		reading.Newer = images.ReleaseNewer(a.sdEngineBuild(), release.Tag)
	}
	a.sdMu.Lock()
	a.sdRelease, a.sdReleaseAt = reading, time.Now()
	if err == nil {
		a.sdLatest = release
	}
	a.sdMu.Unlock()
	return reading, nil
}

// sdEngineBuild is the build the "newer" line is about: the one the settings point at when
// its folder names it, and the pinned one otherwise. A build this card installed therefore
// stops reading as older than upstream the moment it is the one in use, which is what keeps
// the line from asking for a version that is already there.
func (a *App) sdEngineBuild() string {
	if token := images.BuildTokenOf(a.Settings().Images.CLIFolder); token != "" {
		return token
	}
	return images.SDVersion
}

// defaultSDReleaseLookup is the real question, and the seam a test replaces. The request is
// the one internal/update makes for this app's own releases: same client, same headers, same
// rate-limit reading — only the repository is another project's.
func defaultSDReleaseLookup(ctx context.Context) (update.Release, error) {
	return update.Latest(ctx, images.SDReleaseURL, nil)
}

// RemoveOldSDInstalls deletes the engine folders the settings no longer point at, and
// answers the bytes that frees.
//
// The installer unpacks one folder per build, so a superseded release stays on disk at 46 MB
// until somebody removes it — and the store's promise is one click, so removing it cannot be
// a trip to a file manager. Only a folder directly under the engine's own directory is a
// candidate, and the one the settings name is never one of them (Installer.Prune), so this
// cannot be talked into deleting the program that draws.
func (a *App) RemoveOldSDInstalls() (int64, error) {
	if err := a.ensure(); err != nil {
		return 0, err
	}
	if a.sdInstaller == nil {
		return 0, uimsg.Errorf("app.notReady")
	}
	a.sdMu.Lock()
	busy := a.sdBusy
	a.sdMu.Unlock()
	if busy {
		return 0, uimsg.Errorf("download.running")
	}
	folders, freed, err := a.sdInstaller.Prune(a.Settings().Images.CLIFolder)
	if err != nil {
		return freed, err
	}
	if folders > 0 {
		a.logInfo("stable-diffusion.cpp: %d alte Builds entfernt, %d Bytes", folders, freed)
	}
	return freed, nil
}

// InstallSD fetches the pinned Vulkan archive, checks that what arrived is really the
// build it claims, and points the picture settings at its folder.
//
// It returns as soon as the download is under way: the archive is 33 to 46 MB, and a
// bound method blocks the window that called it. GetSDInstall reports the progress and
// the outcome.
//
// The kind moves to the one-shot CLI wherever it can draw: sd-cli runs the model per
// picture, so the next request uses the build just unpacked and nothing has to be started.
// The managed server is not chosen here, because it waits for a Start this call does not
// press (StartWithApp is opt-in) and naming it would fail the next picture. A set that
// names no local model keeps its kind — there is nothing for the new program to draw — and
// so does a managed server the user asked KiChat to start at launch, because that server
// starts itself. A server started before the install keeps its process, stopped from the
// Images panel's own row.
func (a *App) InstallSD() error {
	if err := a.ensure(); err != nil {
		return err
	}
	if a.ctx == nil || a.sdInstaller == nil {
		return uimsg.Errorf("app.notReady")
	}
	build, err := a.sdBuildFor(goruntime.GOOS, goruntime.GOARCH)
	if err != nil {
		return err
	}
	a.sdMu.Lock()
	if a.sdBusy {
		a.sdMu.Unlock()
		return uimsg.Errorf("download.running")
	}
	a.sdBusy, a.sdErr = true, ""
	a.sdDone, a.sdTotal = 0, build.Size
	a.sdMu.Unlock()
	go a.installSD(build)
	return nil
}

// InstallSDLatest installs the release the card said is newer than the build in use.
//
// It is a second call rather than a flag on InstallSD because the archive is not in this
// app's table: the tag, the file, its size and its digest all come from the release document
// CheckSDRelease already read. The download, the check that the folder really draws through
// Vulkan, the settings write and the kind choice are the pinned install's own code
// (installSD), so the two paths cannot drift. A release that lists no digest is refused
// rather than downloaded unverified.
func (a *App) InstallSDLatest() error {
	if err := a.ensure(); err != nil {
		return err
	}
	if a.ctx == nil || a.sdInstaller == nil {
		return uimsg.Errorf("app.notReady")
	}
	a.sdMu.Lock()
	busy := a.sdBusy
	release := a.sdLatest
	a.sdMu.Unlock()
	if busy {
		return uimsg.Errorf("download.running")
	}
	if strings.TrimSpace(release.Tag) == "" {
		// Nothing was read yet, or the last reading failed: ask the question the card asks,
		// once, and use its answer rather than a second request.
		if _, err := a.CheckSDRelease(); err != nil {
			return err
		}
		a.sdMu.Lock()
		release = a.sdLatest
		a.sdMu.Unlock()
	}
	if strings.TrimSpace(release.Tag) == "" {
		return uimsg.Errorf("images.noSDRelease")
	}
	build, err := images.SDRuntimeReleaseBuild(release.Tag, goruntime.GOOS, goruntime.GOARCH, sdReleaseAssets(release))
	if err != nil {
		return err
	}
	a.sdMu.Lock()
	if a.sdBusy {
		a.sdMu.Unlock()
		return uimsg.Errorf("download.running")
	}
	a.sdBusy, a.sdErr = true, ""
	a.sdDone, a.sdTotal = 0, build.Size
	a.sdMu.Unlock()
	go a.installSD(build)
	return nil
}

// sdReleaseAssets translates one release document into the installer's own shape. The
// choice of file stays in internal/images, which is also where it is tested.
func sdReleaseAssets(release update.Release) []images.SDReleaseAsset {
	assets := make([]images.SDReleaseAsset, 0, len(release.Assets))
	for _, asset := range release.Assets {
		assets = append(assets, images.SDReleaseAsset{
			Name:   asset.Name,
			URL:    asset.URL,
			Size:   asset.Size,
			Digest: asset.Digest,
		})
	}
	return assets
}

// sdBuildFor answers the pinned archive for one platform, or why there is none. The
// table is a field of the app so a test can serve a fixture instead of 46 MB from GitHub.
func (a *App) sdBuildFor(goos, goarch string) (images.SDRuntimeBuild, error) {
	if a.sdBuild == nil {
		return images.SDRuntimeBuild{}, uimsg.Errorf("app.notReady")
	}
	return a.sdBuild(goos, goarch)
}

// installSD is the download itself, on its own goroutine.
func (a *App) installSD(build images.SDRuntimeBuild) {
	asset := rt.Asset{
		Tag:     build.Version,
		Name:    build.Name,
		URL:     build.URL,
		Size:    build.Size,
		Digest:  build.Digest,
		Variant: build.Accelerator,
		Binary:  build.Binary,
	}
	if _, err := a.sdInstaller.Install(a.ctx, asset); err != nil {
		a.finishSD(err)
		return
	}
	folder := filepath.Join(a.sdInstaller.Dir, asset.Dir())
	folder, err := images.VerifySDRuntimeInstall(folder, goruntime.GOOS, config.ModelLanguage(a.Settings().Language))
	if err != nil {
		a.finishSD(err)
		return
	}

	a.settingsMu.Lock()
	a.settings.Images.CLIFolder = folder
	// Why the CLI and not "Use for drawing"'s server choice is in InstallSD's comment, and
	// so is the one kind it does not move: a server the user starts at launch.
	img := &a.settings.Images
	local := img.CLIModel != "" || img.CLIDiffusionModel != ""
	if local && !(config.IsImageSD(img.Kind) && img.StartWithApp) {
		img.Kind = config.ImageKindCLI
		img.Enabled = true
	}
	updated := a.settings.Clone()
	a.settingsMu.Unlock()
	if err := a.sanitize(updated).Save(a.store); err != nil {
		a.finishSD(fmt.Errorf("Installation speichern: %w", err))
		return
	}
	// The tool service resolves the program when it is built, so without this the panel
	// and the next draw would keep using the folder from before the download.
	a.rebuildServices(updated)
	a.logInfo("stable-diffusion.cpp %s installiert: %s", build.Version, folder)
	a.finishSD(nil)
}

// recordSDProgress is the installer's progress callback. The installer also names the step
// it is on, which nothing here reports: the card draws a bar and the bytes, and a word for
// "unpacking" would be one more string to translate for a second of a 46 MB download.
func (a *App) recordSDProgress(p rt.Progress) {
	a.sdMu.Lock()
	a.sdDone, a.sdTotal = p.Done, p.Total
	a.sdMu.Unlock()
}

// finishSD ends the download, successfully or not.
func (a *App) finishSD(err error) {
	a.sdMu.Lock()
	a.sdBusy = false
	if err != nil {
		a.sdErr = err.Error()
	} else {
		a.sdErr = ""
		// The build in use just changed, so the cached "upstream is newer" answer is about a
		// build that no longer draws: the card asks again instead of printing the old line.
		a.sdRelease, a.sdReleaseAt = SDRelease{}, time.Time{}
	}
	a.sdMu.Unlock()
}
