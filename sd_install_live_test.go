package main

import (
	"net/http"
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

// TestLiveSDReleaseIsWhatTheCardComparesAgainst asks the endpoint the engine card asks: one
// unauthenticated request to GitHub for the project's newest release, and a tag the
// comparison can order. A renamed repository or a changed answer would leave the card silent
// forever, which is what this catches.
//
// Cost: one request out of GitHub's anonymous hourly budget, no key and no download.
//
//	KICHAT_LIVE=1 go test ./ -run TestLiveSDRelease -v
func TestLiveSDReleaseIsWhatTheCardComparesAgainst(t *testing.T) {
	if os.Getenv("KICHAT_LIVE") != "1" {
		t.Skip("set KICHAT_LIVE=1 to ask GitHub for the newest release")
	}
	release, err := defaultSDReleaseLookup(t.Context())
	if err != nil {
		t.Fatalf("the newest release could not be read: %v", err)
	}
	tag := release.Tag
	if !strings.HasPrefix(tag, "master-") {
		t.Fatalf("tag = %q, want a master-<build>-<sha> tag", tag)
	}
	// And the release has to list the file the install would fetch, with the digest it
	// verifies it against: a document that omits either is a button that cannot work.
	if _, err := images.SDRuntimeReleaseBuild(tag, "linux", "amd64", sdReleaseAssets(release)); err != nil {
		t.Errorf("the newest release cannot be installed on linux/amd64: %v", err)
	}
	// The comparison has to be able to order the tag it just read, or the card can never say
	// there is a newer build than the pinned one — the whole point of the line.
	if !images.ReleaseNewer("master-1-0000000", tag) {
		t.Errorf("ReleaseNewer(master-1-0000000, %q) = false, want a tag the order can read", tag)
	}
	if images.ReleaseNewer(tag, tag) {
		t.Errorf("ReleaseNewer(%q, %q) = true, want a tag to be no newer than itself", tag, tag)
	}
}

// TestLiveSDInstallFetchesThePinnedVulkanArchive drives the bound method the picture
// shelf's card calls, against the real release: the archive is fetched from GitHub,
// compared to the pinned size and sha256, unpacked, and checked for the two programs and
// the Vulkan backend before the folder is written into the settings.
//
// It is what keeps the pinned table honest. The digest is the release's own, so a fresh
// fetch is what catches a typo in one, an asset replaced under its tag, or a release whose
// tag was pruned. Cost: 33 to 46 MB and a few seconds; the program is never run, so no
// Vulkan driver is needed.
//
//	KICHAT_LIVE=1 go test ./ -run TestLiveSDInstall -v
//
// Nothing is written into the app's own settings or its `sd` directory: the store, the
// install and the app object are all temporary.
func TestLiveSDInstallFetchesThePinnedVulkanArchive(t *testing.T) {
	if os.Getenv("KICHAT_LIVE") != "1" {
		t.Skip("set KICHAT_LIVE=1 to download 33–46 MB from GitHub")
	}
	build, err := images.SDRuntimeBuildFor(goruntime.GOOS, goruntime.GOARCH)
	if err != nil {
		t.Skipf("no Vulkan archive is published for this platform: %v", err)
	}

	a := newSettingsTestApp(t, config.Default(), t.TempDir())
	a.ctx = t.Context()
	a.logfFn = func(string, ...any) {}
	a.emitFn = func(string, any) {}
	a.sdInstaller = rt.NewInstaller(t.TempDir())
	// The default client's timeout is 30 minutes, sized for a 590 MB CUDA build; this
	// download is 46 MB, and a bound that says so fails a dead network quickly.
	a.sdInstaller.Client = &http.Client{Timeout: 10 * time.Minute}
	a.sdBuild = images.SDRuntimeBuildFor

	status, err := a.GetSDInstall()
	if err != nil {
		t.Fatalf("GetSDInstall: %v", err)
	}
	if status.Size != build.Size || status.Version != build.Version {
		t.Fatalf("status = %+v, want the pinned %s of %d bytes", status, build.Version, build.Size)
	}
	if err := a.InstallSD(); err != nil {
		t.Fatalf("InstallSD: %v", err)
	}
	finished := waitForSDInstall(t, a)
	if finished.Error != "" {
		t.Fatalf("install failed: %s", finished.Error)
	}

	folder := a.Settings().Images.CLIFolder
	want := filepath.Join(a.sdInstaller.Dir, build.Version+"-"+images.AcceleratorVulkan)
	if folder != want {
		t.Fatalf("CLIFolder = %q, want %q", folder, want)
	}
	// The two programs the two kinds run, and the backend that makes this the card's build.
	for _, name := range []string{images.ProgramName(goruntime.GOOS), images.ServerProgramName(goruntime.GOOS)} {
		info, err := os.Stat(filepath.Join(folder, name))
		if err != nil {
			t.Fatalf("%s did not arrive: %v", name, err)
		}
		if os.PathSeparator != '\\' && info.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s is not executable: %v", name, info.Mode().Perm())
		}
	}
	if got := images.AcceleratorOf(folder); got != images.AcceleratorVulkan {
		t.Errorf("accelerator = %q, want vulkan from the unpacked folder", got)
	}
	if !finished.Installed || finished.Accelerator != images.AcceleratorVulkan {
		t.Errorf("status = %+v, want the folder installed on vulkan", finished)
	}
}
