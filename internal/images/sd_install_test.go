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
