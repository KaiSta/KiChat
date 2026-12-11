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
