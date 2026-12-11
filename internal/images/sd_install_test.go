package images

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestThePinnedSDBuildsAreComplete is the table's own check: a URL assembled in two
// places, a digest of the wrong shape or a size of zero are the ways a pinned download
// breaks, and each of them breaks at the user's click rather than here.
func TestThePinnedSDBuildsAreComplete(t *testing.T) {
	if len(sdRuntimeBuilds) == 0 {
		t.Fatal("the table is empty, so nothing was checked")
	}
	for platform, build := range sdRuntimeBuilds {
		if build.Version != SDVersion {
			t.Errorf("%s: version %q, want the pinned %q", platform, build.Version, SDVersion)
		}
		if want := sdRelease + build.Name; build.URL != want {
			t.Errorf("%s: url = %q, want %q", platform, build.URL, want)
		}
		if !strings.Contains(build.Name, "vulkan") {
			t.Errorf("%s: %q is not a Vulkan archive, which is the only build this table installs", platform, build.Name)
		}
		// The release's own tag is `master-1226-8dfbec8` and its file names carry the build
		// token alone, so the two spellings have to agree on that token.
		token := strings.TrimPrefix(SDVersion, "master-")
		if i := strings.LastIndex(token, "-"); i >= 0 {
			token = token[i+1:]
		}
		if !strings.HasPrefix(build.Name, "sd-master-"+token+"-") {
			t.Errorf("%s: %q does not name the pinned build %q", platform, build.Name, token)
		}
		if len(build.Digest) != len("sha256:")+64 || !strings.HasPrefix(build.Digest, "sha256:") {
			t.Errorf("%s: digest %q is not a sha256", platform, build.Digest)
		}
		if build.Size <= 0 {
			t.Errorf("%s: size %d, want the published figure", platform, build.Size)
		}
		if build.Binary != SDProgram {
			t.Errorf("%s: binary %q, want %q", platform, build.Binary, SDProgram)
		}
		if build.Accelerator != AcceleratorVulkan {
			t.Errorf("%s: accelerator %q, want vulkan", platform, build.Accelerator)
		}
	}
}

// TestANewerReleaseIsOrderedByItsBuildNumber: upstream tags are `master-<build>-<sha>`, and
// only the build number orders two of them. A pruned tag of an older build is different and
// not newer, and a tag of another shape is no answer at all.
func TestANewerReleaseIsOrderedByItsBuildNumber(t *testing.T) {
	cases := []struct {
		latest string
		want   bool
	}{
		{latest: "master-1300-0a1b2c3", want: true},
		{latest: "master-1227-8dfbec8", want: true},
		{latest: "master-1226-8dfbec8", want: false},
		{latest: "master-1000-60423ab", want: false},
		{latest: "master-1225-8dfbec8-dirty", want: false},
		// Only the number orders two tags: a suffix after the sha does not hide a later build.
		{latest: "master-1300-0a1b2c3-rc1", want: true},
		{latest: "v1.2.3", want: false},
		{latest: "", want: false},
	}
	for _, tc := range cases {
		if got := ReleaseNewer(SDVersion, tc.latest); got != tc.want {
			t.Errorf("ReleaseNewer(%q, %q) = %v, want %v", SDVersion, tc.latest, got, tc.want)
		}
	}
}

// TestTheBuildIsReadFromTheFoldersOwnName: the folder is the only thing left by an install
// that names the build, and both names the project publishes carry it — this app's
// `<tag>-<accelerator>`, and the wrapper directory an unzipped archive keeps. A name that
// carries none answers empty rather than borrowing the pinned one.
func TestTheBuildIsReadFromTheFoldersOwnName(t *testing.T) {
	cases := map[string]string{
		"master-1226-8dfbec8-vulkan":                                        "master-1226-8dfbec8",
		"/home/u/.config/kichat/sd/master-1226-8dfbec8-vulkan":              "master-1226-8dfbec8",
		"/home/u/sd/sd-master-8dfbec8-bin-Linux-Ubuntu-24.04-x86_64-vulkan": "master-8dfbec8",
		"sd-master-1377-0a1b2c3-bin-win-vulkan-x64":                         "master-1377-0a1b2c3",
		"sd":                       "",
		"manual-build-vulkan":      "",
		"master-vulkan":            "",
		"/home/u/Downloads/sd1234": "",
	}
	for dir, want := range cases {
		if got := BuildTokenOf(dir); got != want {
			t.Errorf("BuildTokenOf(%q) = %q, want %q", dir, got, want)
		}
	}
}

// TestPlatformsWithNoVulkanArchiveAreNamed: macOS publishes a Metal build and no Vulkan
// one, so a Mac has to be told where to get its own archive rather than offered tens of
// megabytes that cannot load.
func TestPlatformsWithNoVulkanArchiveAreNamed(t *testing.T) {
	for _, platform := range [][2]string{{"darwin", "arm64"}, {"linux", "arm64"}, {"windows", "arm64"}} {
		if _, err := SDRuntimeBuildFor(platform[0], platform[1]); !errors.Is(err, ErrSDNoArchive) {
			t.Errorf("%s/%s: err = %v, want ErrSDNoArchive", platform[0], platform[1], err)
		}
	}
}

// TestVerifyingAnUnpackedSDBuildChecksTheProgramAndTheBackend pins the two things that
// make the folder worth recording: the program is where FindProgram will look, and the
// libraries beside it say Vulkan. A CPU archive that arrived under a Vulkan name would
// otherwise draw on the processor while the store said the card was set up.
func TestVerifyingAnUnpackedSDBuildChecksTheProgramAndTheBackend(t *testing.T) {
	cases := []struct {
		name    string
		files   []string
		wantErr bool
	}{
		{name: "vulkan build", files: []string{"sd-cli", "sd-server", "libggml-vulkan.so"}},
		{name: "libraries in bin", files: []string{"bin/sd-cli", "bin/libggml-vulkan.so"}},
		{name: "no backend library", files: []string{"sd-cli"}, wantErr: true},
		{name: "another backend", files: []string{"sd-cli", "libggml-hip.so"}, wantErr: true},
		{name: "no program", files: []string{"libggml-vulkan.so"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range tc.files {
				path := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
					t.Fatalf("write: %v", err)
				}
			}
			got, err := VerifySDRuntimeInstall(dir, "linux", "en")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("verified %v", tc.files)
				}
				return
			}
			if err != nil {
				t.Fatalf("VerifySDRuntimeInstall: %v", err)
			}
			if got != dir {
				t.Errorf("folder = %q, want the install directory %q", got, dir)
			}
		})
	}
}

// TestSDRuntimeReleaseBuildPicksThePlatformArchive is the pinned table's counterpart for a
// release this app did not pin: the file is chosen by the platform's own words rather than
// by a name that changes with every build, and a file with no digest is refused instead of
// downloaded unverified.
func TestSDRuntimeReleaseBuildPicksThePlatformArchive(t *testing.T) {
	linux := []SDReleaseAsset{
		{Name: "sd-master-0a1b2c3-bin-Linux-Ubuntu-24.04-x86_64.zip", URL: "u-cpu", Size: 1, Digest: "sha256:aa"},
		{Name: "sd-master-0a1b2c3-bin-Linux-Ubuntu-26.04-x86_64-vulkan.zip", URL: "u-vk", Size: 2, Digest: "sha256:bb"},
	}
	build, err := SDRuntimeReleaseBuild("master-1300-0a1b2c3", "linux", "amd64", linux)
	if err != nil {
		t.Fatalf("linux: %v", err)
	}
	if build.URL != "u-vk" || build.Digest != "sha256:bb" || build.Accelerator != AcceleratorVulkan {
		t.Errorf("linux build = %+v, want the Vulkan archive beside the CPU one", build)
	}
	if build.Version != "master-1300-0a1b2c3" || build.Binary != SDProgram {
		t.Errorf("linux build = %+v, want the release's tag and the program inside it", build)
	}

	win := []SDReleaseAsset{{Name: "sd-master-0a1b2c3-bin-win-vulkan-x64.zip", URL: "u-win", Size: 3, Digest: "sha256:cc"}}
	if got, err := SDRuntimeReleaseBuild("master-1300-0a1b2c3", "windows", "amd64", win); err != nil || got.URL != "u-win" {
		t.Errorf("windows = %+v, %v", got, err)
	}

	undigested := []SDReleaseAsset{{Name: "sd-master-0a1b2c3-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip", URL: "u"}}
	if _, err := SDRuntimeReleaseBuild("master-1300-0a1b2c3", "linux", "amd64", undigested); !errors.Is(err, ErrSDNoDigest) {
		t.Errorf("err = %v, want ErrSDNoDigest", err)
	}

	// The platforms the pinned table has no row for answer the same way here.
	if _, err := SDRuntimeReleaseBuild("master-1300-0a1b2c3", "linux", "arm64", linux); !errors.Is(err, ErrSDNoArchive) {
		t.Errorf("err = %v, want ErrSDNoArchive", err)
	}
}
