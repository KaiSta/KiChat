package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"kichat/internal/config"
	"kichat/internal/ingest"
	rt "kichat/internal/runtime"
	"kichat/internal/store"
)

// pinnedApp is the small world these tests need: one llama.cpp entry, builds on disk, and
// a real store so a settings save is a save.
func pinnedApp(t *testing.T, runtimeDir string, settings config.Settings) *App {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a := newCleanupTestApp(t, settings, runtimeDir)
	a.store, a.extractor = st, ingest.New()
	return a
}

// TestAPinnedFileRunsItsOwnBuild is the case the pin exists for: Qwen4 on the Vulkan build
// while everything else stays on ROCm. The running row is the proof — two builds of one
// tag report the same version number — and a custom launcher is named beside the pin to
// show that one binary cannot be two families: the pin wins, and the start still works.
func TestAPinnedFileRunsItsOwnBuild(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	writeFakeBuild(t, root, "b11541-rocm-10.0")
	writeFakeBuild(t, root, "b11541-vulkan")
	custom := filepath.Join(t.TempDir(), "llama-server")
	if err := os.WriteFile(custom, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	model := writeModelFile(t, root)
	settings := config.Default()
	settings.Runtime.Tag = "b11541-rocm-10.0"
	settings.Runtime.Accelerator = config.AccelROCm
	settings.Runtime.BinaryPath = custom
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {
			Enabled: true, ModelPath: model, CtxSize: 4096,
			Runtime: map[string]string{model: config.AccelVulkan},
		},
	}
	a := pinnedApp(t, root, settings)

	status, err := a.GetRuntimeStatus()
	if err != nil {
		t.Fatalf("GetRuntimeStatus: %v", err)
	}
	if got := status.Models[0].BuildTag; got != "b11541-vulkan" {
		t.Errorf("build a start would run = %q, want the pinned Vulkan build", got)
	}
	if got := status.Models[0].BuildProblem; got != "" {
		t.Errorf("buildProblem = %q, want none: the pinned build is installed", got)
	}
	if got := status.Models[0].BuildFamily; got != config.AccelVulkan {
		t.Errorf("buildFamily = %q, want the pinned family", got)
	}

	if err := a.StartManagedModel("llamacpp"); err != nil {
		t.Fatalf("StartManagedModel: %v", err)
	}
	defer func() { _ = a.StopManagedModel("llamacpp") }()
	waitForRunning(t, a)

	builds, err := a.ListLlamaBuilds()
	if err != nil {
		t.Fatalf("ListLlamaBuilds: %v", err)
	}
	if vulkan := rowFor(t, builds, "b11541-vulkan"); !vulkan.Running || !vulkan.InUse {
		t.Errorf("the pinned build is %+v, want in use and running", vulkan)
	}
	if rocm := rowFor(t, builds, "b11541-rocm-10.0"); rocm.Running {
		t.Errorf("the default build is %+v, want not running: the file is pinned elsewhere", rocm)
	}
}

// TestAnUnpinnedFileFollowsTheDefault is the other half of the pin: a file nobody bound
// runs on the build the pickers name, so a pin on one file cannot drag the others with it.
func TestAnUnpinnedFileFollowsTheDefault(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	writeFakeBuild(t, root, "b11541-rocm-10.0")
	writeFakeBuild(t, root, "b11541-vulkan")

	settings := config.Default()
	settings.Runtime.Tag = "b11541-rocm-10.0"
	settings.Runtime.Accelerator = config.AccelROCm
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {Enabled: true, ModelPath: writeModelFile(t, root), CtxSize: 4096},
	}
	a := pinnedApp(t, root, settings)

	status, err := a.GetRuntimeStatus()
	if err != nil {
		t.Fatalf("GetRuntimeStatus: %v", err)
	}
	if got := status.Models[0].BuildTag; got != "b11541-rocm-10.0" {
		t.Errorf("build a start would run = %q, want the default ROCm build", got)
	}
	if err := a.StartManagedModel("llamacpp"); err != nil {
		t.Fatalf("StartManagedModel: %v", err)
	}
	defer func() { _ = a.StopManagedModel("llamacpp") }()
	waitForRunning(t, a)

	builds, err := a.ListLlamaBuilds()
	if err != nil {
		t.Fatalf("ListLlamaBuilds: %v", err)
	}
	if rocm := rowFor(t, builds, "b11541-rocm-10.0"); !rocm.Running {
		t.Errorf("the default build is %+v, want running", rocm)
	}
}

// TestAMissingPinIsRefusedAndNamed: a pinned build that is not installed is a refusal that
// names what to download, never a quiet start on another family — the substitution the
// whole source/family resolution avoids.
func TestAMissingPinIsRefusedAndNamed(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	writeFakeBuild(t, root, "b11541-rocm-10.0")

	model := writeModelFile(t, root)
	settings := config.Default()
	settings.Runtime.Tag = "b11541-rocm-10.0"
	settings.Runtime.Accelerator = config.AccelROCm
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {
			Enabled: true, ModelPath: model, CtxSize: 4096,
			Runtime: map[string]string{model: config.AccelVulkan},
		},
	}
	a := pinnedApp(t, root, settings)

	status, err := a.GetRuntimeStatus()
	if err != nil {
		t.Fatalf("GetRuntimeStatus: %v", err)
	}
	if got := status.Models[0].BuildProblem; got != "err.runtime.buildNotInstalled" {
		t.Errorf("buildProblem = %q, want the missing pinned build", got)
	}
	if got := status.Models[0].BuildTag; got != "" {
		t.Errorf("buildTag = %q, want nothing: no installed build answers the pin", got)
	}

	err = a.StartManagedModel("llamacpp")
	if err == nil {
		t.Fatal("a model was started on the default family while its file pins another")
	}
	if msg := err.Error(); !strings.Contains(msg, "runtime.buildNotInstalled") || !strings.Contains(msg, config.AccelVulkan) {
		t.Errorf("refusal = %q, want it to name the missing Vulkan build", msg)
	}
}

// TestAFamilyTheSourceDoesNotPublishIsRefused: the pair can be a family the source has no
// build for at all — PrismML publishes no OpenVINO. That is a different sentence from a
// missing download, and neither is a reason to run something else.
func TestAFamilyTheSourceDoesNotPublishIsRefused(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	model := writeModelFile(t, root)
	settings := config.Default()
	settings.Runtime.Distribution = config.DistPrism
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {
			Enabled: true, ModelPath: model, CtxSize: 4096,
			Runtime: map[string]string{model: config.AccelOpenVINO},
		},
	}
	a := pinnedApp(t, root, settings)

	status, err := a.GetRuntimeStatus()
	if err != nil {
		t.Fatalf("GetRuntimeStatus: %v", err)
	}
	if got := status.Models[0].BuildProblem; got != "err.runtime.buildUnpublished" {
		t.Errorf("buildProblem = %q, want the family the source does not publish", got)
	}
	err = a.StartManagedModel("llamacpp")
	if err == nil {
		t.Fatal("a model was started on a family its source does not publish")
	}
	if msg := err.Error(); !strings.Contains(msg, "runtime.buildUnpublished") {
		t.Errorf("refusal = %q, want it to name the unpublished family", msg)
	}
}

// TestATernaryFileRunsOnTheForkWithoutAPin: a file whose tensor table carries PQ2_0/PTQ1_0
// cannot be loaded by mainline llama.cpp at all, so the source is a fact about the file.
// The default source and the default build stay upstream; the start is the fork's, and the
// version line is the proof it really ran.
func TestATernaryFileRunsOnTheForkWithoutAPin(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	writeFakeBuild(t, root, "b11541-cpu")
	writeFakeBuild(t, root, "prism-b10770-6684606-cpu")

	settings := config.Default()
	settings.Runtime.Tag = "b11541-cpu"
	// A custom launcher is not evidence of the fork's kernels: a ternary file must still
	// start the fork's build, so the box is ignored for it.
	settings.Runtime.BinaryPath = filepath.Join(t.TempDir(), "llama-server")
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {Enabled: true, ModelPath: ternaryModel(t, root), CtxSize: 4096},
	}
	a := pinnedApp(t, root, settings)

	status, err := a.GetRuntimeStatus()
	if err != nil {
		t.Fatalf("GetRuntimeStatus: %v", err)
	}
	if got := status.Models[0].BuildSource; got != config.DistPrism {
		t.Errorf("buildSource = %q, want the fork a ternary file forces", got)
	}
	if got := status.Models[0].BuildTag; got != "prism-b10770-6684606-cpu" {
		t.Errorf("buildTag = %q, want the fork build on disk", got)
	}
	// The default is untouched: nothing was adopted, so the panel still names upstream's
	// build as the one Settings runs.
	if status.Tag != "b11541-cpu" {
		t.Errorf("status.tag = %q, want the upstream build the settings record", status.Tag)
	}

	if err := a.StartManagedModel("llamacpp"); err != nil {
		t.Fatalf("StartManagedModel: %v", err)
	}
	defer func() { _ = a.StopManagedModel("llamacpp") }()
	waitForRunning(t, a)
	// RuntimeStatus.Version is the default launcher's, so the running row is what proves
	// which build the process is: the fork's directory, not upstream's beside it.
	builds, err := a.ListLlamaBuilds()
	if err != nil {
		t.Fatalf("ListLlamaBuilds: %v", err)
	}
	if fork := rowFor(t, builds, "prism-b10770-6684606-cpu"); !fork.Running {
		t.Errorf("the fork build is %+v, want the build the ternary file started", fork)
	}
	if upstream := rowFor(t, builds, "b11541-cpu"); upstream.Running {
		t.Errorf("the upstream build is %+v, want not running: mainline cannot load the file", upstream)
	}
}

// TestARowsDevicesComeFromItsOwnBuild: the header's device list describes the default
// launcher, which under a CPU default is no card at all. A file pinned to Vulkan has its
// own build, and everything that asks about the device for that row — the free-memory
// warning, the expert suggestion and the start's over-commit guard — has to read it.
func TestARowsDevicesComeFromItsOwnBuild(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	// Two builds that answer --list-devices differently: the CPU one sees no device, the
	// Vulkan one has a card with little free memory on it.
	writeDeviceBuild(t, root, "b11541-cpu", "")
	writeDeviceBuild(t, root, "b11541-vulkan", "Test0: A Card (20464 MiB, 600 MiB free)")

	model := writeModelFile(t, root)
	settings := config.Default()
	settings.Runtime.Tag = "b11541-cpu"
	settings.Runtime.Accelerator = config.AccelCPU
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {
			Enabled: true, ModelPath: model, CtxSize: 4096, Offload: "all",
			Runtime: map[string]string{model: config.AccelVulkan},
		},
	}
	a := pinnedApp(t, root, settings)

	status, err := a.GetRuntimeStatus()
	if err != nil {
		t.Fatalf("GetRuntimeStatus: %v", err)
	}
	if len(status.Devices) != 0 || status.DeviceFreeBytes != 0 {
		t.Errorf("the default reading = %v / %d bytes, want no device on a CPU build",
			status.Devices, status.DeviceFreeBytes)
	}
	row := status.Models[0]
	if len(row.Devices) == 0 {
		t.Fatal("the row's own build reported no device, want the card the pinned Vulkan build sees")
	}
	if row.DeviceFreeBytes <= 0 {
		t.Errorf("row free memory = %d bytes, want the pinned build's card", row.DeviceFreeBytes)
	}
	if row.DevicesMissingLibs == nil {
		t.Error("devicesMissingLibs is nil, want an empty list: the window reads it as an array")
	}

	// The start reads the same build. 600 MiB free cannot hold the model plus the KV
	// reserve, and the guard used to see the default's empty reading and wave it through.
	err = a.StartManagedModel("llamacpp")
	if err == nil {
		_ = a.StopManagedModel("llamacpp")
		t.Fatal("a start was allowed on the default build's empty device reading")
	}
	if !strings.Contains(err.Error(), "runtime.vramShort") {
		t.Errorf("refusal = %q, want the over-commit guard of the build being started", err.Error())
	}
}

// TestStatusAsksEachLauncherOnce: the header and the rows share one reading cache, keyed
// by launcher, so a poll asks each distinct build once and then answers from the cache.
// A pinned file must not add a `--list-devices` process to every status call.
func TestStatusAsksEachLauncherOnce(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	counter := filepath.Join(t.TempDir(), "probes")
	writeCountingDeviceBuild(t, root, "b11541-cpu", "", counter)
	writeCountingDeviceBuild(t, root, "b11541-vulkan", "Test0: A Card (20464 MiB, 600 MiB free)", counter)

	model := writeModelFile(t, root)
	settings := config.Default()
	settings.Runtime.Tag = "b11541-cpu"
	settings.Runtime.Accelerator = config.AccelCPU
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {
			Enabled: true, ModelPath: model, CtxSize: 4096,
			Runtime: map[string]string{model: config.AccelVulkan},
		},
	}
	a := pinnedApp(t, root, settings)

	for i := 0; i < 3; i++ {
		if _, err := a.GetRuntimeStatus(); err != nil {
			t.Fatalf("GetRuntimeStatus: %v", err)
		}
	}
	// One probe for the default build the header reads, one for the pinned build the row
	// reads — over three polls.
	if got := countLines(t, counter); got != 2 {
		t.Errorf("three polls asked a launcher %d times, want one probe per build (2)", got)
	}
}

// writeCountingDeviceBuild is writeDeviceBuild with one addition: every `--list-devices`
// probe appends a line to a counter, so a test can assert how often a launcher is asked.
func writeCountingDeviceBuild(t *testing.T, runtimeDir, buildDir, device, counter string) {
	t.Helper()
	dir := filepath.Join(runtimeDir, buildDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--list-devices\" ]; then\n" +
		"  echo probe >> " + shellQuote(counter) + "\n" +
		"  echo 'Available devices:'\n" +
		deviceLine(device) +
		"  exit 0\n" +
		"fi\n" +
		"echo 'version: 0.6.0-dev (build 1, commit deadbeef0)'\n"
	if err := os.WriteFile(filepath.Join(dir, "llama-server"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read the probe counter: %v", err)
	}
	return strings.Count(string(data), "\n")
}

// TestCleanupKeepsTheBuildAPinRuns: one press on the cleanup must leave every build a
// configured file would start, not only the default one. The unpinned run is the control:
// with the pin gone the same build is an ordinary old one and goes.
func TestCleanupKeepsTheBuildAPinRuns(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	root := t.TempDir()
	writeFakeBuild(t, root, "b11541-rocm-10.0")
	writeFakeBuild(t, root, "b11541-vulkan")

	model := writeModelFile(t, root)
	settings := config.Default()
	settings.Runtime.Tag = "b11541-rocm-10.0"
	settings.Runtime.Accelerator = config.AccelROCm
	settings.Runtime.Models = map[string]config.ManagedModel{
		"llamacpp": {
			Enabled: true, ModelPath: model, CtxSize: 4096,
			Runtime: map[string]string{model: config.AccelVulkan},
		},
	}
	a := pinnedApp(t, root, settings)

	removed, err := a.RemoveOldLlamaBuilds()
	if err != nil {
		t.Fatalf("RemoveOldLlamaBuilds: %v", err)
	}
	if removed != 0 {
		t.Errorf("the cleanup removed %d builds, want none: the pin and the default are both in use", removed)
	}
	for _, dir := range []string{"b11541-rocm-10.0", "b11541-vulkan"} {
		if _, err := os.Stat(filepath.Join(root, dir, "llama-server")); err != nil {
			t.Fatalf("the cleanup deleted %s: %v", dir, err)
		}
	}

	// The pin was the protection: unpinned, the same build is old and goes while the
	// recorded default stays. The mutation is direct — the panel's save is not what this
	// test is about, and it would need a secret store for keys it never touches.
	a.settingsMu.Lock()
	entry := a.settings.Runtime.Models["llamacpp"]
	entry.Runtime = nil
	a.settings.Runtime.Models["llamacpp"] = entry
	a.settingsMu.Unlock()
	removed, err = a.RemoveOldLlamaBuilds()
	if err != nil {
		t.Fatalf("RemoveOldLlamaBuilds after unpinning: %v", err)
	}
	if removed != 1 {
		t.Errorf("the cleanup removed %d builds, want the unpinned Vulkan build only", removed)
	}
	if _, err := os.Stat(filepath.Join(root, "b11541-vulkan")); !os.IsNotExist(err) {
		t.Errorf("the unpinned build survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "b11541-rocm-10.0", "llama-server")); err != nil {
		t.Errorf("the default build was deleted: %v", err)
	}
}

// writeDeviceBuild writes a launcher that answers the two probes the panel makes and
// nothing else: `--list-devices` prints the device line it was given (none for a CPU
// build), anything else answers the version probe. It never starts a server, which is all
// the status row and the over-commit guard need.
func writeDeviceBuild(t *testing.T, runtimeDir, buildDir, device string) {
	t.Helper()
	dir := filepath.Join(runtimeDir, buildDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--list-devices\" ]; then\n" +
		"  echo 'Available devices:'\n" +
		deviceLine(device) +
		"  exit 0\n" +
		"fi\n" +
		"echo 'version: 0.6.0-dev (build 1, commit deadbeef0)'\n"
	if err := os.WriteFile(filepath.Join(dir, "llama-server"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// deviceLine is the echoed device entry. The two leading spaces are the format: the parser
// ends the list at the first unindented line, which is what makes an unrelated sentence
// after the header not look like hardware.
func deviceLine(device string) string {
	if device == "" {
		return ""
	}
	return "  echo '  " + strings.ReplaceAll(device, "'", `'\''`) + "'\n"
}

// TestOnlyTheDefaultPairIsAdopted: a model row's download is recorded as the default when
// it is the default pair's own build — the one the tag and the update comparison read, and
// the one the panel has to name after a download nobody pressed the picker's button for. A
// pinned (or ternary-forced) pair is one file's runtime and is not adopted.
func TestOnlyTheDefaultPairIsAdopted(t *testing.T) {
	dir := t.TempDir()
	plain := writeModelFile(t, dir)
	settings := config.Default()
	settings.Runtime.Distribution = config.DistLlamaCPP
	settings.Runtime.Accelerator = config.AccelROCm

	unpinned := config.ManagedModel{ModelPath: plain}
	if !adoptInstalledPair(settings, pairFor(settings, unpinned)) {
		t.Error("the default pair's own download was not adopted: the tag and the update check would lose it")
	}

	pinned := config.ManagedModel{
		ModelPath: plain,
		Runtime:   map[string]string{plain: config.AccelVulkan},
	}
	if adoptInstalledPair(settings, pairFor(settings, pinned)) {
		t.Error("a pinned family was adopted as the default")
	}

	// A pin that names the family the default already runs is the same pair, so the
	// download is still the default's own and still recorded.
	sameAsDefault := config.ManagedModel{
		ModelPath: plain,
		Runtime:   map[string]string{plain: config.AccelROCm},
	}
	if !adoptInstalledPair(settings, pairFor(settings, sameAsDefault)) {
		t.Error("a pin naming the default family was treated as a separate runtime")
	}

	// A ternary file forces the fork while the default source stays upstream: that is one
	// file's source, not the app's.
	ternary := config.ManagedModel{ModelPath: ternaryModel(t, dir)}
	if adoptInstalledPair(settings, pairFor(settings, ternary)) {
		t.Error("the source a ternary file forces was adopted as the default")
	}
}

// TestAnInstallForAPinLeavesTheDefaultAlone: the build a pin downloads is that file's
// runtime. Recording it as the default would move every other model onto the family one
// file asked for, which is the substitution the pin exists to avoid.
func TestAnInstallForAPinLeavesTheDefaultAlone(t *testing.T) {
	root := t.TempDir()
	settings := config.Default()
	settings.Runtime.Distribution = config.DistLlamaCPP
	settings.Runtime.Accelerator = config.AccelROCm
	settings.Runtime.Tag = "b11541-rocm-10.0"
	a := pinnedApp(t, root, settings)

	asset := rt.Asset{
		Tag:     "b11541",
		Variant: config.AccelVulkan,
		Name:    "llama-b11541-bin-ubuntu-vulkan-x64.tar.gz",
	}
	pinnedPath := writeModelFile(t, root)
	pinned := config.ManagedModel{ModelPath: pinnedPath, Runtime: map[string]string{pinnedPath: config.AccelVulkan}}
	if err := a.recordInstall(rt.LlamaCPP, asset, "", adoptIfStillDefault(pairFor(a.Settings(), pinned))); err != nil {
		t.Fatalf("recordInstall for a pin: %v", err)
	}
	if got := a.Settings().Runtime; got.Accelerator != config.AccelROCm || got.Tag != "b11541-rocm-10.0" {
		t.Errorf("a pinned install moved the default to %+v", got)
	}

	if err := a.recordInstall(rt.LlamaCPP, asset, "", adoptAlways); err != nil {
		t.Fatalf("recordInstall for the picker: %v", err)
	}
	got := a.Settings().Runtime
	if got.Accelerator != config.AccelVulkan || got.Tag != "b11541-vulkan" {
		t.Errorf("the picker's own install recorded %+v, want the build it fetched", got)
	}
}

// TestADownloadAdoptsOnlyADefaultStillInForce: the adoption rule is asked when the archive
// has landed, not when it was requested. A download runs for minutes, and a default the
// user moved to a different family meanwhile is not put back to the build that was fetched.
func TestADownloadAdoptsOnlyADefaultStillInForce(t *testing.T) {
	root := t.TempDir()
	settings := config.Default()
	settings.Runtime.Distribution = config.DistLlamaCPP
	settings.Runtime.Accelerator = config.AccelROCm
	settings.Runtime.Tag = "b11541-rocm-10.0"
	a := pinnedApp(t, root, settings)

	// The row asks for the default pair's own ROCm build, so the old answer would have
	// been to adopt it.
	pair := pairFor(a.Settings(), config.ManagedModel{ModelPath: writeModelFile(t, root)})
	adopt := adoptIfStillDefault(pair)
	if !adopt(a.Settings()) {
		t.Fatal("the pair is not the default: this test would not cover the race")
	}

	// While it downloads, the user moves the default to Vulkan.
	a.settingsMu.Lock()
	a.settings.Runtime.Accelerator = config.AccelVulkan
	a.settings.Runtime.Tag = "b11541-vulkan"
	a.settingsMu.Unlock()

	asset := rt.Asset{
		Tag:     "b11541",
		Variant: config.AccelROCm,
		Name:    "llama-b11541-bin-ubuntu-rocm-6.2-x64.tar.gz",
	}
	if err := a.recordInstall(rt.LlamaCPP, asset, "", adopt); err != nil {
		t.Fatalf("recordInstall: %v", err)
	}
	if got := a.Settings().Runtime; got.Accelerator != config.AccelVulkan || got.Tag != "b11541-vulkan" {
		t.Errorf("a download requested under the old default moved it to %+v", got)
	}

	// The same fetch, with the default it was requested against still in force, is the
	// build the app runs and is recorded.
	a.settingsMu.Lock()
	a.settings.Runtime.Accelerator = config.AccelROCm
	a.settings.Runtime.Tag = "b11541-rocm-10.0"
	a.settingsMu.Unlock()
	if err := a.recordInstall(rt.LlamaCPP, asset, "", adopt); err != nil {
		t.Fatalf("recordInstall: %v", err)
	}
	if got := a.Settings().Runtime; got.Accelerator != config.AccelROCm || got.Tag != asset.Dir() {
		t.Errorf("the default's own install recorded %+v, want %s", got, asset.Dir())
	}
}

// ternaryModel writes a GGUF whose only tensor is stored in the fork's PQ2_0 type, which
// is what a ternary file says about itself. Everything else is the smallest header the
// probe accepts.
func ternaryModel(t *testing.T, dir string) string {
	t.Helper()
	var b []byte
	u32 := func(v uint32) { b = binary.LittleEndian.AppendUint32(b, v) }
	u64 := func(v uint64) { b = binary.LittleEndian.AppendUint64(b, v) }
	text := func(s string) {
		u64(uint64(len(s)))
		b = append(b, s...)
	}
	b = append(b, "GGUF"...)
	u32(3) // GGUF version
	u64(1) // one tensor
	u64(1) // one metadata key
	text("general.architecture")
	u32(8) // the key's type: string
	text("qwen3")
	text("token_embd.weight")
	u32(1)   // one dimension
	u64(16)  // of sixteen elements
	u32(142) // PQ2_0, the fork's private type
	u64(0)   // data offset
	path := filepath.Join(dir, "bonsai.gguf")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
