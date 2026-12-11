package images

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"kichat/internal/uimsg"
)

// The stable-diffusion.cpp build the store installs: the Vulkan archive of the release
// that was latest when this was written.
//
// KiChat used to leave this step to the user — locate.go says why, and still does for
// every platform this table has no row for — but "which archive is mine, and where do I
// unzip it" is a question a store can answer by doing it. What the app adds is one click
// for the case that needs it most: a graphics card, through Vulkan, which is the build
// that works on an AMD and an NVIDIA card alike and ships no vendor runtime.
//
// The build is pinned rather than resolved from `latest`. GitHub publishes a sha256 for
// every asset, so the figures below are the release's own (read 11 December 2026) and
// not measured here: a replaced or truncated archive fails the digest and is never
// unpacked. A pinned release also means the numbers stay true when a `master-…` tag is
// pruned by a later build.
//
// Two rows, not four: macOS publishes a Metal archive and no Vulkan one, and an arm64
// Linux or Windows machine has no Vulkan build either. A row for those would download
// tens of megabytes that cannot load, so they answer ErrSDNoArchive and the release page
// instead (locate.go's builds list still names the archive by hand).
const (
	// SDVersion is the release the archives come from. It is also the install
	// directory's name (`<dataDir>/sd/master-1226-8dfbec8-vulkan`), because two
	// releases of one family are two installations.
	SDVersion = "master-1226-8dfbec8"

	// SDProgram is the executable the CLI kind runs, without Windows' `.exe`. Every
	// archive carries `sd-server` beside it, so one unpacked folder serves the one-shot
	// draw and the server the sdserver kind keeps loaded.
	SDProgram = "sd-cli"

	// sdRepo is the project itself: one name, because two addresses are built from it.
	sdRepo = "leejet/stable-diffusion.cpp"

	// sdRelease is where every archive below is downloaded from.
	sdRelease = "https://github.com/" + sdRepo + "/releases/download/" + SDVersion + "/"

	// SDReleaseURL is the one document a newer-release check reads: GitHub's newest
	// published release of the project. It is a question, not a download — the answer is a
	// tag of a few bytes.
	SDReleaseURL = "https://api.github.com/repos/" + sdRepo + "/releases/latest"
)

// SDRuntimeBuild is one downloadable stable-diffusion.cpp archive.
type SDRuntimeBuild struct {
	Version string
	Name    string
	URL     string
	Size    int64
	Digest  string // "sha256:<hex>"
	// Binary is the executable inside the archive, without the platform's extension, so
	// the installer knows which file to make runnable.
	Binary string
	// Accelerator is the build family the archive carries, in the vocabulary
	// AcceleratorOf answers with.
	Accelerator string
}

// sdRuntimeBuilds is keyed by `goos/goarch`, the pair the archive is published for.
var sdRuntimeBuilds = map[string]SDRuntimeBuild{
	"linux/amd64": {
		Version:     SDVersion,
		Name:        "sd-master-8dfbec8-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip",
		URL:         sdRelease + "sd-master-8dfbec8-bin-Linux-Ubuntu-24.04-x86_64-vulkan.zip",
		Size:        45942879,
		Digest:      "sha256:12f601284a97664ddfc38832f49e7e49eb490eaead08eb4234b27148137baa19",
		Binary:      SDProgram,
		Accelerator: AcceleratorVulkan,
	},
	"windows/amd64": {
		Version:     SDVersion,
		Name:        "sd-master-8dfbec8-bin-win-vulkan-x64.zip",
		URL:         sdRelease + "sd-master-8dfbec8-bin-win-vulkan-x64.zip",
		Size:        32653990,
		Digest:      "sha256:38932aa5a44f4bd5a5fe13f0193ee32e3e95e2bf90b7f817dbba83a19d73796a",
		Binary:      SDProgram,
		Accelerator: AcceleratorVulkan,
	},
}

// SDReleaseAsset is one file a release lists, in the words the installer needs.
type SDReleaseAsset struct {
	Name   string
	URL    string
	Size   int64
	Digest string
}

// sdReleaseMatches is what a platform's Vulkan archive is called in any release: the two
// parts of the name that do not change between builds. The pinned table names one whole
// file, but a later release changes its commit, its Ubuntu suite and sometimes its
// spelling, so the choice is made on the platform word and the tail alone.
var sdReleaseMatches = map[string][]string{
	"linux/amd64":   {"linux", "x86_64-vulkan.zip"},
	"windows/amd64": {"win", "vulkan-x64.zip"},
}

// ErrSDNoDigest marks a release file the app will not download. GitHub publishes a sha256
// for every asset, and that digest is the only proof the bytes are the ones it listed — the
// same check the pinned table exists for.
var ErrSDNoDigest = uimsg.Detailf("images.noSDReleaseDigest",
	"the release lists this file without a digest; download it by hand and choose its folder in Settings")

// SDRuntimeReleaseBuild answers the Vulkan archive of one release for one platform.
//
// It is the pinned table's counterpart for a release this app did not pin: the tag, the
// file, its size and its digest all come from the release's own document, so a newer build
// is installed with the same verification as the one in the table. A file listed without a
// digest is refused rather than downloaded unverified, and a platform with no matching file
// answers ErrSDNoArchive, which is also every platform the pinned table has no row for.
func SDRuntimeReleaseBuild(tag, goos, goarch string, assets []SDReleaseAsset) (SDRuntimeBuild, error) {
	parts, ok := sdReleaseMatches[goos+"/"+goarch]
	if !ok || strings.TrimSpace(tag) == "" {
		return SDRuntimeBuild{}, fmt.Errorf("%w (%s/%s)", ErrSDNoArchive, goos, goarch)
	}
	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		matched := true
		for _, part := range parts {
			if !strings.Contains(name, part) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		if strings.TrimSpace(asset.Digest) == "" || strings.TrimSpace(asset.URL) == "" {
			return SDRuntimeBuild{}, fmt.Errorf("%w: %s", ErrSDNoDigest, asset.Name)
		}
		return SDRuntimeBuild{
			Version:     tag,
			Name:        asset.Name,
			URL:         asset.URL,
			Size:        asset.Size,
			Digest:      asset.Digest,
			Binary:      SDProgram,
			Accelerator: AcceleratorVulkan,
		}, nil
	}
	return SDRuntimeBuild{}, fmt.Errorf("%w (%s/%s)", ErrSDNoArchive, goos, goarch)
}

// ErrSDNoArchive marks a platform with no Vulkan archive to download. The remedy is the
// release page and a folder, which is what locate.go already describes.
var ErrSDNoArchive = uimsg.Detailf("images.noSDRuntimeArchive",
	"there is no stable-diffusion.cpp Vulkan build for this platform; download the archive for your machine and choose its folder in Settings")

// SDRuntimeBuildFor answers the archive for one platform, or why there is none.
func SDRuntimeBuildFor(goos, goarch string) (SDRuntimeBuild, error) {
	build, ok := sdRuntimeBuilds[goos+"/"+goarch]
	if !ok {
		return SDRuntimeBuild{}, fmt.Errorf("%w (%s/%s)", ErrSDNoArchive, goos, goarch)
	}
	return build, nil
}

// ReleaseNewer reports whether latest names a later build than pinned.
//
// A tag is `master-<build>-<sha>` and only the number orders two of them: upstream also
// prunes old tags, so "different" is not "newer" and a check that said so would call a
// pruned build newer than the one that replaced it. Only the first two fields are read, so
// a suffix upstream may append does not change the order. A tag without a number at its
// front is not an answer and gives false: the card then says nothing rather than something
// wrong.
func ReleaseNewer(pinned, latest string) bool {
	p, ok := releaseNumber(pinned)
	if !ok {
		return false
	}
	l, ok := releaseNumber(latest)
	if !ok {
		return false
	}
	return l > p
}

// releaseNumber reads the build number out of a `master-<build>-…` tag.
func releaseNumber(tag string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(tag), "-")
	if len(parts) < 3 || parts[0] != "master" {
		return 0, false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

// BuildTokenOf reads the release token out of a folder's own name, or answers empty when
// the name does not carry one.
//
// The folder is the only thing left by an install that says which build it is: the shared
// libraries say which backend (AcceleratorOf), and nothing inside them says the commit.
// Both names the project publishes carry it in the same place — this app names its own
// install `<tag>-<accelerator>` (`master-1226-8dfbec8-vulkan`), and an archive unzipped by
// hand keeps its wrapper directory
// (`sd-master-8dfbec8-bin-Linux-Ubuntu-24.04-x86_64-vulkan`), whose token is the short
// commit the tag ends with.
//
// It is a reading and not a guess: a folder called `sd` says nothing, and answers empty,
// which is why the card has a sentence for a folder that does not name its build.
func BuildTokenOf(dir string) string {
	fields := strings.Split(filepath.Base(filepath.Clean(dir)), "-")
	for i, field := range fields {
		if field != "master" {
			continue
		}
		end := i + 1
		for end < len(fields) && (isBuildNumber(fields[end]) || isCommitToken(fields[end])) {
			end++
		}
		if end > i+1 {
			return strings.Join(fields[i:end], "-")
		}
	}
	return ""
}

func isBuildNumber(field string) bool {
	if field == "" {
		return false
	}
	for _, r := range field {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// isCommitToken is the short sha the release's asset names carry: hex, and long enough that
// a word in a folder's name does not pass for one.
func isCommitToken(field string) bool {
	if len(field) < 7 || len(field) > 40 {
		return false
	}
	for _, r := range strings.ToLower(field) {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// VerifySDRuntimeInstall checks that an unpacked archive really holds the two programs
// and the Vulkan backend, and answers the folder to point the settings at.
//
// The digest already proves the bytes are the published ones, but not that they unpacked
// where this app will look: the archive wraps everything in a directory of its own, and a
// Windows build puts the programs in a `bin` beside its libraries. So the folder is asked
// the same question the Images panel asks it (FindProgram), and the answer's own libraries
// are read (AcceleratorOf) — a CPU build that arrived under a Vulkan name would otherwise
// be written down as the graphics-card engine and draw on the processor.
//
// The backend library is looked for in the install directory and beside the program,
// because that is the difference the two platforms make: a Linux archive is flat, a
// Windows one keeps its DLLs in `bin`.
func VerifySDRuntimeInstall(dir, goos, lang string) (string, error) {
	binary, err := findProgram(dir, ProgramName(goos), lang)
	if err != nil {
		return "", err
	}
	if AcceleratorOf(dir) != AcceleratorVulkan && AcceleratorOf(filepath.Dir(binary)) != AcceleratorVulkan {
		return "", fmt.Errorf("%w: %s is not a Vulkan build", ErrUnavailable, dir)
	}
	return dir, nil
}
