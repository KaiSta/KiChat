package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"kichat/internal/config"
	"kichat/internal/images"
	rt "kichat/internal/runtime"
	"kichat/internal/update"
)

// sdArchive stands in for the published 46 MB Vulkan zip: the two programs, the backend
// library that says which build this is, and the wrapper directory the real archive uses.
// withoutBackend is the wrong archive that arrived under the right name.
func sdArchive(t *testing.T, withBackend bool) []byte {
	t.Helper()
	const root = "sd-master-8dfbec8-bin-Linux-Ubuntu-24.04-x86_64-vulkan/"
	entries := map[string]string{
		root + "sd-cli":    "#!/bin/sh\ntrue\n",
		root + "sd-server": "#!/bin/sh\ntrue\n",
	}
	if withBackend {
		entries[root+"libggml-vulkan.so"] = "vk"
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// newSDTestApp is an App whose engine installer and pinned table point at the fixture
// archive the server serves: the download, the digest check, the unpack, the verification
// and the settings write are the real ones.
func newSDTestApp(t *testing.T, archive []byte, srv *httptestServer) *App {
	t.Helper()
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.ctx = context.Background()
	a.logfFn = func(string, ...any) {}
	a.emitFn = func(string, any) {}
	a.sdInstaller = rt.NewInstaller(t.TempDir())
	a.sdInstaller.Client = srv.srv.Client()
	sum := sha256.Sum256(archive)
	a.sdBuild = func(goos, goarch string) (images.SDRuntimeBuild, error) {
		return images.SDRuntimeBuild{
			Version:     images.SDVersion,
			Name:        "sd-master-8dfbec8-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip",
			URL:         srv.srv.URL + "/archive.zip",
			Size:        int64(len(archive)),
			Digest:      "sha256:" + hex.EncodeToString(sum[:]),
			Binary:      images.SDProgram,
			Accelerator: images.AcceleratorVulkan,
		}, nil
	}
	return a
}

// waitForSDInstall polls the bound method the card polls, so the test waits the way the UI
// does rather than by sleeping a guessed amount.
func waitForSDInstall(t *testing.T, a *App) SDInstall {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, err := a.GetSDInstall()
		if err != nil {
			t.Fatalf("GetSDInstall: %v", err)
		}
		if !status.Busy {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("the install never finished: %+v", status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestInstallSDUnpacksTheVulkanBuildAndPointsTheFolderAtIt walks the button: the archive
// is fetched and checked against its digest, unpacked with its wrapper removed, verified to
// hold both programs and the Vulkan backend, and written into the setting the draw reads.
func TestInstallSDUnpacksTheVulkanBuildAndPointsTheFolderAtIt(t *testing.T) {
	archive := sdArchive(t, true)
	srv := newFixtureServer(t, "/archive.zip", archive, nil)
	a := newSDTestApp(t, archive, srv)

	if folder := a.Settings().Images.CLIFolder; folder != "" {
		t.Fatalf("CLIFolder = %q before any install", folder)
	}
	if err := a.InstallSD(); err != nil {
		t.Fatalf("InstallSD: %v", err)
	}
	status := waitForSDInstall(t, a)
	if status.Error != "" {
		t.Fatalf("install failed: %s", status.Error)
	}

	want := filepath.Join(a.sdInstaller.Dir, images.SDVersion+"-"+images.AcceleratorVulkan)
	if folder := a.Settings().Images.CLIFolder; folder != want {
		t.Fatalf("CLIFolder = %q, want %q", folder, want)
	}
	if _, err := images.FindProgram(want, "en"); err != nil {
		t.Errorf("the recorded folder has no program to run: %v", err)
	}
	// The status the card draws agrees without a second read of the settings.
	if !status.Installed || status.Accelerator != images.AcceleratorVulkan {
		t.Errorf("status = %+v, want the folder installed on vulkan", status)
	}
	if want := images.SDVersion; status.Version != want {
		t.Errorf("version = %q, want %q", status.Version, want)
	}
	// The card prints this one, and it comes from the folder this app named.
	if status.Build != images.SDVersion {
		t.Errorf("build = %q, want the name of the installed folder %q", status.Build, images.SDVersion)
	}
	// The folder just written is the one in use, so the card has nothing to offer removing.
	if status.StaleFolders != 0 || status.StaleBytes != 0 {
		t.Errorf("stale = %d folders, %d bytes after a fresh install; want nothing", status.StaleFolders, status.StaleBytes)
	}
}

// TestInstallSDChoosesAKindOnlyWhereItCanDraw is the other half of the button: the build
// that arrived is the one that draws, without a second trip to Settings → Images. The switch
// is the one-shot CLI and not the managed server, because an unstarted server fails the next
// picture — so a set that had chosen the server is moved too.
func TestInstallSDChoosesAKindOnlyWhereItCanDraw(t *testing.T) {
	model := filepath.Join(t.TempDir(), "model.gguf")
	cases := []struct {
		name        string
		kind        string
		model       string
		withApp     bool
		wantKind    string
		wantEnabled bool
	}{
		{"another backend, a local model named", "", model, false, config.ImageKindCLI, true},
		{"the managed server was chosen", config.ImageKindSD, model, false, config.ImageKindCLI, true},
		{"the server starts with the app", config.ImageKindSD, model, true, config.ImageKindSD, false},
		{"no local model to draw", "", "", false, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archive := sdArchive(t, true)
			srv := newFixtureServer(t, "/archive.zip", archive, nil)
			a := newSDTestApp(t, archive, srv)
			a.settingsMu.Lock()
			a.settings.Images.Kind = tc.kind
			a.settings.Images.CLIDiffusionModel = tc.model
			a.settings.Images.StartWithApp = tc.withApp
			a.settingsMu.Unlock()

			if err := a.InstallSD(); err != nil {
				t.Fatalf("InstallSD: %v", err)
			}
			if status := waitForSDInstall(t, a); status.Error != "" {
				t.Fatalf("install failed: %s", status.Error)
			}
			got := a.Settings().Images
			if got.Kind != tc.wantKind {
				t.Errorf("kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if got.Enabled != tc.wantEnabled {
				t.Errorf("enabled = %v, want %v", got.Enabled, tc.wantEnabled)
			}
			if got.CLIFolder == "" {
				t.Error("the installed folder was not written")
			}
			if got.CLIDiffusionModel != tc.model {
				t.Errorf("the local model was changed: %q", got.CLIDiffusionModel)
			}
		})
	}
}

// TestInstallSDLatestFetchesTheReleaseTheCardNamed is the newer-release button: the tag,
// the file and the digest come from the release document rather than the pinned table, and
// the download runs through the pinned install's own code. Once that build is the one in
// use, the card must stop calling it newer.
func TestInstallSDLatestFetchesTheReleaseTheCardNamed(t *testing.T) {
	if goruntime.GOOS != "linux" || goruntime.GOARCH != "amd64" {
		t.Skip("the fixture names the Linux Vulkan archive")
	}
	archive := sdArchive(t, true)
	srv := newFixtureServer(t, "/archive.zip", archive, nil)
	a := newSDTestApp(t, archive, srv)
	sum := sha256.Sum256(archive)
	const tag = "master-1300-0a1b2c3"
	release := update.Release{Tag: tag, Assets: []update.Asset{{
		Name:   "sd-master-0a1b2c3-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip",
		URL:    srv.srv.URL + "/archive.zip",
		Size:   int64(len(archive)),
		Digest: "sha256:" + hex.EncodeToString(sum[:]),
	}}}

	// The card asked this question when it opened, and the answer is cached for an hour.
	tasks := 0
	a.sdReleaseLookup = func(context.Context) (update.Release, error) {
		tasks++
		return release, nil
	}
	if reading, err := a.CheckSDRelease(); err != nil || !reading.Newer {
		t.Fatalf("the newer tag was not reported before the install: %+v, %v", reading, err)
	}

	if err := a.InstallSDLatest(); err != nil {
		t.Fatalf("InstallSDLatest: %v", err)
	}
	status := waitForSDInstall(t, a)
	if status.Error != "" {
		t.Fatalf("install failed: %s", status.Error)
	}
	want := filepath.Join(a.sdInstaller.Dir, tag+"-"+images.AcceleratorVulkan)
	if folder := a.Settings().Images.CLIFolder; folder != want {
		t.Fatalf("CLIFolder = %q, want %q", folder, want)
	}
	if !status.OlderPinned {
		t.Error("the installed build does not read as newer than the pinned table")
	}

	// The cached answer was about the build that no longer draws, so this must ask again.
	if reading, err := a.CheckSDRelease(); err != nil || reading.Newer {
		t.Errorf("the card still calls the installed %s newer: %+v, %v", tag, reading, err)
	}
	if tasks != 2 {
		t.Errorf("the lookup ran %d times, want once before the install and once after", tasks)
	}
}

// TestAnArchiveWithoutTheVulkanBackendIsNotRecorded: the digest proves the bytes are the
// published ones, not that they unpack into a graphics-card build. A folder with no
// Vulkan library would draw on the processor while the store said the card was set up, so
// it is refused and nothing is written down.
func TestAnArchiveWithoutTheVulkanBackendIsNotRecorded(t *testing.T) {
	archive := sdArchive(t, false)
	srv := newFixtureServer(t, "/archive.zip", archive, nil)
	a := newSDTestApp(t, archive, srv)

	if err := a.InstallSD(); err != nil {
		t.Fatalf("InstallSD: %v", err)
	}
	status := waitForSDInstall(t, a)
	if status.Error == "" {
		t.Fatalf("a build with no Vulkan library was accepted: %+v", status)
	}
	if folder := a.Settings().Images.CLIFolder; folder != "" {
		t.Errorf("CLIFolder = %q, want it left alone", folder)
	}
	if status.Installed {
		t.Error("the card says installed for a build that was refused")
	}
}

// TestRemoveOldSDInstallsFreesOnlyTheUnusedFolders is the row's whole promise: the folders
// the settings no longer name go, the one they do name stays, the answer is the bytes that
// came back, and nothing is touched while a download is writing into that directory.
func TestRemoveOldSDInstallsFreesOnlyTheUnusedFolders(t *testing.T) {
	root := t.TempDir()
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.ctx = context.Background()
	a.logfFn = func(string, ...any) {}
	a.sdInstaller = rt.NewInstaller(root)
	a.sdBuild = images.SDRuntimeBuildFor

	build := func(name string, size int) string {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "sd-cli"), make([]byte, size), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	old := build("master-1226-8dfbec8-vulkan", 40)
	inUse := build("master-1377-0a1b2c3-vulkan", 10)
	a.settingsMu.Lock()
	a.settings.Images.CLIFolder = inUse
	a.settingsMu.Unlock()

	status, err := a.GetSDInstall()
	if err != nil {
		t.Fatalf("GetSDInstall: %v", err)
	}
	if status.StaleFolders != 1 || status.StaleBytes != 40 {
		t.Fatalf("stale = %d folders, %d bytes; want the one superseded build", status.StaleFolders, status.StaleBytes)
	}

	// A running download owns that directory: its own folder is not stale yet, and deleting
	// beside it is not a thing the card may do.
	a.sdMu.Lock()
	a.sdBusy = true
	a.sdMu.Unlock()
	if status, _ := a.GetSDInstall(); status.StaleFolders != 0 || status.StaleBytes != 0 {
		t.Errorf("stale = %d folders, %d bytes while a download runs; want nothing offered", status.StaleFolders, status.StaleBytes)
	}
	if _, err := a.RemoveOldSDInstalls(); err == nil {
		t.Error("RemoveOldSDInstalls ran while a download was under way")
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("the superseded build was deleted while a download ran: %v", err)
	}
	a.sdMu.Lock()
	a.sdBusy = false
	a.sdMu.Unlock()

	freed, err := a.RemoveOldSDInstalls()
	if err != nil {
		t.Fatalf("RemoveOldSDInstalls: %v", err)
	}
	if freed != 40 {
		t.Errorf("freed = %d bytes, want the size of the folder that went", freed)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the superseded build is still there")
	}
	if _, err := os.Stat(filepath.Join(inUse, "sd-cli")); err != nil {
		t.Errorf("the folder in use was removed: %v", err)
	}
	if status, _ := a.GetSDInstall(); status.StaleFolders != 0 || status.StaleBytes != 0 {
		t.Errorf("stale = %d folders, %d bytes after the prune; want nothing left", status.StaleFolders, status.StaleBytes)
	}
}

// TestCheckSDReleaseComparesAndCaches is the card's only network question: the newest tag is
// ordered against the pin, and a second look inside the hour reuses the first answer instead
// of spending another request out of GitHub's unauthenticated budget.
func TestCheckSDReleaseComparesAndCaches(t *testing.T) {
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.ctx = context.Background()
	tasks := 0
	a.sdReleaseLookup = func(context.Context) (update.Release, error) {
		tasks++
		return update.Release{Tag: "master-1300-0a1b2c3"}, nil
	}

	reading, err := a.CheckSDRelease()
	if err != nil {
		t.Fatalf("CheckSDRelease: %v", err)
	}
	if !reading.Newer || reading.Latest != "master-1300-0a1b2c3" || reading.Error != "" {
		t.Fatalf("reading = %+v, want the later release named as newer", reading)
	}
	if tasks != 1 {
		t.Fatalf("the lookup ran %d times, want once", tasks)
	}

	if again, err := a.CheckSDRelease(); err != nil || !again.Newer || tasks != 1 {
		t.Fatalf("second check = %+v, %v, %d lookups; want the cached answer and no request", again, err, tasks)
	}
}

// TestACheckThatCouldNotBeMadeIsNotCurrent: the two quiet states are different. A failed
// lookup says so in the reading, and the card prints that rather than nothing newer.
func TestACheckThatCouldNotBeMadeIsNotCurrent(t *testing.T) {
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.ctx = context.Background()
	a.sdReleaseLookup = func(context.Context) (update.Release, error) {
		return update.Release{}, errors.New("update.releaseQuery: no route to host")
	}

	reading, err := a.CheckSDRelease()
	if err != nil {
		t.Fatalf("CheckSDRelease: %v", err)
	}
	if reading.Newer || reading.Latest != "" || reading.Error == "" {
		t.Fatalf("reading = %+v, want an answer that says it could not ask", reading)
	}
}

// TestTheEngineCardSaysWhenThereIsNoArchive: the button cannot work everywhere, and the
// card says so before it is pressed. A Mac is the case that matters: upstream publishes a
// Metal build and no Vulkan one.
func TestTheEngineCardSaysWhenThereIsNoArchive(t *testing.T) {
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.ctx = context.Background()
	a.logfFn = func(string, ...any) {}
	a.sdInstaller = rt.NewInstaller(t.TempDir())
	a.sdBuild = func(goos, goarch string) (images.SDRuntimeBuild, error) {
		return images.SDRuntimeBuild{}, images.ErrSDNoArchive
	}

	status, err := a.GetSDInstall()
	if err != nil {
		t.Fatalf("GetSDInstall: %v", err)
	}
	if want := goruntime.GOOS + "/" + goruntime.GOARCH; status.Unsupported != want {
		t.Fatalf("Unsupported = %q, want %q", status.Unsupported, want)
	}
	if status.Size != 0 || status.Version != "" {
		t.Errorf("status = %+v, want no archive described", status)
	}
	if err := a.InstallSD(); !errors.Is(err, images.ErrSDNoArchive) {
		t.Errorf("InstallSD error = %v, want ErrSDNoArchive", err)
	}
}

// TestTheEngineCardReadsWhatTheSettingsPointAt: a folder set by hand is the same answer as
// one this app downloaded, which is what lets the card be a reading rather than a record of
// what the store did.
func TestTheEngineCardReadsWhatTheSettingsPointAt(t *testing.T) {
	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.ctx = context.Background()
	a.logfFn = func(string, ...any) {}
	dir := t.TempDir()
	for _, name := range []string{"sd-cli", "libggml-vulkan.so"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The table a running app has. It describes what the button would fetch, and nothing in
	// this test reads that part of the answer.
	a.sdBuild = images.SDRuntimeBuildFor
	a.settingsMu.Lock()
	a.settings.Images.CLIFolder = dir
	a.settingsMu.Unlock()

	status, err := a.GetSDInstall()
	if err != nil {
		t.Fatalf("GetSDInstall: %v", err)
	}
	if !status.Installed || status.Folder != dir {
		t.Fatalf("status = %+v, want the hand-set folder installed", status)
	}
	if status.Accelerator != images.AcceleratorVulkan {
		t.Errorf("accelerator = %q, want vulkan from the folder's own libraries", status.Accelerator)
	}
	// The path the card prints must be the one the draw would run.
	if program, err := images.FindProgram(status.Folder, "en"); err != nil || !strings.HasSuffix(program, "sd-cli") {
		t.Errorf("program = %q, %v; want an sd-cli under the recorded folder", program, err)
	}
	// This folder's name says nothing about a build, so the card may say nothing either:
	// the pinned version is the archive this app would fetch, not the one that is here.
	if status.Build != "" {
		t.Errorf("build = %q for a folder named %q, want no claim", status.Build, filepath.Base(dir))
	}

	// A later release, unzipped by hand: its wrapper directory names it, and that is what
	// the card prints — the pinned version would be a version this folder does not hold.
	later := filepath.Join(t.TempDir(), "sd-master-1377-0a1b2c3-bin-Linux-Ubuntu-24.04-x86_64-vulkan")
	if err := os.MkdirAll(later, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sd-cli", "libggml-vulkan.so"} {
		if err := os.WriteFile(filepath.Join(later, name), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a.settingsMu.Lock()
	a.settings.Images.CLIFolder = later
	a.settingsMu.Unlock()
	status, err = a.GetSDInstall()
	if err != nil {
		t.Fatalf("GetSDInstall: %v", err)
	}
	if !status.Installed || status.Build != "master-1377-0a1b2c3" {
		t.Fatalf("status = %+v, want the later build read from its folder", status)
	}
	if status.Build == status.Version {
		t.Errorf("build = %q is still the pinned version over a hand install", status.Build)
	}
}
