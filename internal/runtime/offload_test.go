package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The app's word for a fully CPU-side model is `off`, and llama.cpp's spelling of
// that is a count of zero. Anything else is not a mode this app knows, and it must
// become the server's own default rather than a flag the server rejects.
func TestGpuLayersSpellsTheModesTheWayLlamaCppDoes(t *testing.T) {
	cases := []struct{ offload, want string }{
		{OffloadAll, "all"},
		{OffloadOff, "0"},
		{"  " + OffloadOff + " ", "0"},
		// "auto" is the server's own default — as many layers as fit — and asking
		// for it in words is a flag llama.cpp may not read the same way.
		{"", ""},
		{"auto", ""},
		{"gpu", ""},
		{"24", ""},
	}
	for _, c := range cases {
		if got := gpuLayers(c.offload); got != c.want {
			t.Errorf("gpuLayers(%q) = %q, want %q", c.offload, got, c.want)
		}
	}
}

// `--fit-target` is the room the automatic placement leaves on the card, in MiB. A
// number nobody chose sends nothing, so the build's own 1024 stands — this app does
// not pin a default llama.cpp may change — and a margin typed into the panel is what
// a start asks for.
func TestFitTargetIsSentOnlyWhenAsked(t *testing.T) {
	has := func(args []string, flag, value string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == value {
				return true
			}
		}
		return false
	}
	if untouched := (Options{Model: "/m.gguf"}).args(); strings.Contains(strings.Join(untouched, " "), "fit-target") {
		t.Errorf("a start with no margin sent a flag: %v", untouched)
	}
	// More than the build's own gibibyte: the case a desktop sharing the card needs.
	if kept := (Options{Model: "/m.gguf", FitTargetMiB: 2560}).args(); !has(kept, "--fit-target", "2560") {
		t.Errorf("fit target = %v, want --fit-target 2560", kept)
	}
}

// The flags themselves, on the builder that makes the command line. The user's own
// arguments stay last, which is what lets `--n-gpu-layers 24` in *Further
// arguments* win over the mode the picker set.
func TestOffloadAndTraceReachTheCommandLine(t *testing.T) {
	argsOf := func(o Options) []string { return o.args() }
	// The flag has to carry the value, in that order and next to each other.
	has := func(args []string, flag, value string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == value {
				return true
			}
		}
		return false
	}

	// A model with no offload setting gets the server's own default: no flag at
	// all, because "auto" is what llama.cpp already does.
	if auto := argsOf(Options{Model: "/m.gguf"}); strings.Contains(strings.Join(auto, " "), "gpu-layers") {
		t.Errorf("an auto offload sent a flag: %v", auto)
	}
	if all := argsOf(Options{Model: "/m.gguf", Offload: OffloadAll}); !has(all, "--gpu-layers", "all") {
		t.Errorf("offload all = %v, want --gpu-layers all", all)
	}
	if off := argsOf(Options{Model: "/m.gguf", Offload: OffloadOff}); !has(off, "--gpu-layers", "0") {
		t.Errorf("offload off = %v, want --gpu-layers 0", off)
	}
	if tr := argsOf(Options{Model: "/m.gguf", Trace: true}); !has(tr, "-lv", "4") {
		t.Errorf("a traced start = %v, want -lv 4", tr)
	}
	// The expert flags: nothing for "auto", llama.cpp's own two spellings for the
	// explicit modes, and the user's count still last.
	contains := func(args []string, want string) bool {
		for _, a := range args {
			if a == want {
				return true
			}
		}
		return false
	}
	if expertAuto := argsOf(Options{Model: "/m.gguf"}); contains(expertAuto, "--cpu-moe") || contains(expertAuto, "--n-cpu-moe") {
		t.Errorf("an auto expert offload sent a flag: %v", expertAuto)
	}
	if allExperts := argsOf(Options{Model: "/m.gguf", ExpertOffload: ExpertOffloadCPU}); !contains(allExperts, "--cpu-moe") {
		t.Errorf("expert offload cpu = %v, want --cpu-moe", allExperts)
	}
	someExperts := argsOf(Options{Model: "/m.gguf", ExpertOffload: ExpertOffloadLayers, ExpertLayers: 13})
	if !has(someExperts, "--n-cpu-moe", "13") {
		t.Errorf("expert offload layers = %v, want --n-cpu-moe 13", someExperts)
	}
	// A count of zero is llama.cpp's own "none of them", not a reason to drop the flag.
	if zero := argsOf(Options{Model: "/m.gguf", ExpertOffload: ExpertOffloadLayers}); !has(zero, "--n-cpu-moe", "0") {
		t.Errorf("expert offload layers 0 = %v, want --n-cpu-moe 0", zero)
	}
	// An explicit expert mode sets a tensor override, which makes `--fit` abort.
	// The manual start therefore asks for all non-expert layers on the card and
	// turns fitting off; the automatic margin is not sent because nothing reads it.
	manual := argsOf(Options{Model: "/m.gguf", FitTargetMiB: 2000, ExpertOffload: ExpertOffloadLayers, ExpertLayers: 13})
	if !has(manual, "--gpu-layers", "all") || !has(manual, "--fit", "off") {
		t.Errorf("manual expert placement = %v, want --gpu-layers all and --fit off", manual)
	}
	if contains(manual, "--fit-target") {
		t.Errorf("manual expert placement sent --fit-target, which --fit off ignores: %v", manual)
	}
	if allCPU := argsOf(Options{Model: "/m.gguf", FitTargetMiB: 2000, ExpertOffload: ExpertOffloadCPU}); !has(allCPU, "--gpu-layers", "all") || !has(allCPU, "--fit", "off") || contains(allCPU, "--fit-target") {
		t.Errorf("all-experts mode = %v, want --gpu-layers all, --fit off and no --fit-target", allCPU)
	}
	// Automatic expert placement keeps fitting on, so its margin still reaches the
	// command line and neither manual flag is added.
	autoFit := argsOf(Options{Model: "/m.gguf", FitTargetMiB: 2000})
	if !has(autoFit, "--fit-target", "2000") || contains(autoFit, "--fit") || contains(autoFit, "--gpu-layers") {
		t.Errorf("automatic placement = %v, want --fit-target 2000 and no manual flags", autoFit)
	}
	// Multi-token prediction needs both flags: the type turns the model's own heads on
	// and the count says how far ahead they draft. No count is llama.cpp's own default
	// of no speculation, so a start without one sends neither.
	if mtp := argsOf(Options{Model: "/m.gguf", MTPDraft: 2}); !has(mtp, "--spec-type", SpecTypeDraftMTP) {
		t.Errorf("an MTP start = %v, want --spec-type %s", mtp, SpecTypeDraftMTP)
	} else if !has(mtp, "--spec-draft-n-max", "2") {
		t.Errorf("an MTP start = %v, want --spec-draft-n-max 2", mtp)
	}
	if quiet := argsOf(Options{Model: "/m.gguf"}); contains(quiet, "--spec-type") || contains(quiet, "--spec-draft-n-max") {
		t.Errorf("a start without MTP sent a speculative flag: %v", quiet)
	}
	// The floor rides with the count, printed as the shortest probability that reads
	// back the same; without a count there is nothing to truncate, so it is not sent.
	if floored := argsOf(Options{Model: "/m.gguf", MTPDraft: 4, MTPConfidence: 0.75}); !has(floored, "--spec-draft-p-min", "0.75") {
		t.Errorf("an MTP start with a floor = %v, want --spec-draft-p-min 0.75", floored)
	}
	if stray := argsOf(Options{Model: "/m.gguf", MTPConfidence: 0.75}); contains(stray, "--spec-draft-p-min") {
		t.Errorf("a floor without a draft count was sent: %v", stray)
	}
	// A file whose conversion dropped the head count gets it back as a metadata
	// override, and only alongside the flags that use it — an override alone would
	// change how llama.cpp reads the block table for nothing.
	repaired := argsOf(Options{Model: "/m.gguf", MTPDraft: 3, MTPKVOverride: "qwen35.nextn_predict_layers=int:1"})
	if !has(repaired, "--override-kv", "qwen35.nextn_predict_layers=int:1") {
		t.Errorf("an MTP start on a file missing its count = %v, want the override", repaired)
	}
	if lone := argsOf(Options{Model: "/m.gguf", MTPKVOverride: "qwen35.nextn_predict_layers=int:1"}); contains(lone, "--override-kv") {
		t.Errorf("an override without a draft count was sent: %v", lone)
	}
	// llama.cpp applies the first matching `--override-kv`, so the app must not put a
	// duplicate in front of the user's own pair for the same key.
	theirs := argsOf(Options{Model: "/m.gguf", MTPDraft: 3,
		MTPKVOverride: "qwen35.nextn_predict_layers=int:1",
		Extra:         []string{"--override-kv", "qwen35.nextn_predict_layers=int:1"}})
	pairs := 0
	for _, arg := range theirs {
		if arg == "--override-kv" {
			pairs++
		}
	}
	if pairs != 1 {
		t.Errorf("the app's override doubled the user's: %v", theirs)
	}
	// Another key is another question: the app's pair still goes in.
	otherKey := argsOf(Options{Model: "/m.gguf", MTPDraft: 3,
		MTPKVOverride: "qwen35.nextn_predict_layers=int:1",
		Extra:         []string{"--override-kv", "qwen35.block_count=int:70"}})
	if !has(otherKey, "--override-kv", "qwen35.nextn_predict_layers=int:1") {
		t.Errorf("a different key suppressed the app's override: %v", otherKey)
	}
	// DFlash uses a separate drafter file: the model path, its own spec type and the
	// count, and the draft follows the model's side of the card when offload is explicit.
	dflash := argsOf(Options{Model: "/m.gguf", DraftModel: "/d.gguf", DFlashDraft: 15})
	if !has(dflash, "--model-draft", "/d.gguf") || !has(dflash, "--spec-type", SpecTypeDraftDFlash) || !has(dflash, "--spec-draft-n-max", "15") {
		t.Errorf("a DFlash start = %v, want --model-draft, --spec-type draft-dflash and --spec-draft-n-max 15", dflash)
	}
	if contains(dflash, "--spec-draft-ngl") {
		t.Errorf("automatic placement pinned the draft layers: %v", dflash)
	}
	if all := argsOf(Options{Model: "/m.gguf", Offload: OffloadAll, DraftModel: "/d.gguf", DFlashDraft: 15}); !has(all, "--spec-draft-ngl", "all") {
		t.Errorf("a fully offloaded DFlash start = %v, want --spec-draft-ngl all", all)
	}
	if cpu := argsOf(Options{Model: "/m.gguf", Offload: OffloadOff, DraftModel: "/d.gguf", DFlashDraft: 15}); !has(cpu, "--spec-draft-ngl", "0") {
		t.Errorf("a CPU DFlash start = %v, want --spec-draft-ngl 0", cpu)
	}
	if quiet := argsOf(Options{Model: "/m.gguf", DraftModel: "/d.gguf"}); contains(quiet, "--model-draft") || contains(quiet, "--spec-type") {
		t.Errorf("a drafter path with no count sent speculative flags: %v", quiet)
	}
	// Only one spec type can be sent; DFlash wins when both are present.
	bothSpec := argsOf(Options{Model: "/m.gguf", MTPDraft: 3, DraftModel: "/d.gguf", DFlashDraft: 15})
	if !has(bothSpec, "--spec-type", SpecTypeDraftDFlash) || contains(bothSpec, SpecTypeDraftMTP) {
		t.Errorf("both spec types in one start = %v, want only DFlash", bothSpec)
	}
	// Both new flags come before the user's own, so a verbosity or a layer count
	// typed into *Further arguments* is the one that counts.
	both := argsOf(Options{Model: "/m.gguf", Offload: OffloadAll, Trace: true, Extra: []string{"-ngl", "24"}})
	if len(both) < 2 || both[len(both)-2] != "-ngl" || both[len(both)-1] != "24" {
		t.Errorf("the user's arguments are not last: %v", both)
	}
	if !has(both, "--gpu-layers", "all") || !has(both, "-lv", "4") {
		t.Errorf("missing one of the app's own flags: %v", both)
	}
}

// llama.cpp applies the first matching tensor override. A user's `-ot` rule must come
// before the app's generated MoE flag, while the rest of Extra stays last so scalar flags
// such as `--gpu-layers` still win.
func TestUserTensorOverrideComesBeforeGeneratedMoE(t *testing.T) {
	cases := []struct {
		name          string
		offload       string
		layers        int
		moeFlag       string
		overrideToken string
		overrideValue string
		extra         []string
		tail          []string
	}{
		{
			name: "layers with -ot pair", offload: ExpertOffloadLayers, layers: 13, moeFlag: "--n-cpu-moe",
			overrideToken: "-ot", overrideValue: "blk.0.ffn_down_exps=CUDA0",
			extra: []string{"-ot", "blk.0.ffn_down_exps=CUDA0", "--gpu-layers", "24"},
			tail:  []string{"--gpu-layers", "24"},
		},
		{
			name: "cpu with -ot= form", offload: ExpertOffloadCPU, moeFlag: "--cpu-moe",
			overrideToken: "-ot=blk.1.ffn_up_exps=CUDA0",
			extra:         []string{"-ot=blk.1.ffn_up_exps=CUDA0", "--parallel", "2"},
			tail:          []string{"--parallel", "2"},
		},
		{
			name: "layers with long form", offload: ExpertOffloadLayers, layers: 8, moeFlag: "--n-cpu-moe",
			overrideToken: "--override-tensor", overrideValue: "blk.2.ffn_gate_exps=CPU",
			extra: []string{"--override-tensor", "blk.2.ffn_gate_exps=CPU", "--gpu-layers", "16"},
			tail:  []string{"--gpu-layers", "16"},
		},
		{
			name: "cpu with --override-tensor= form", offload: ExpertOffloadCPU, moeFlag: "--cpu-moe",
			overrideToken: "--override-tensor=blk.3.ffn_gate_up_exps=CPU",
			extra:         []string{"--override-tensor=blk.3.ffn_gate_up_exps=CPU"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := Options{Model: "/m.gguf", ExpertOffload: tc.offload, ExpertLayers: tc.layers, Extra: tc.extra}.args()
			count, overrideAt, moeAt := 0, -1, -1
			for i, arg := range args {
				if arg == tc.overrideToken {
					count++
					overrideAt = i
				}
				if arg == tc.moeFlag {
					moeAt = i
				}
			}
			if overrideAt < 0 || moeAt < 0 {
				t.Fatalf("args = %v, want both %q and %q", args, tc.overrideToken, tc.moeFlag)
			}
			if count != 1 {
				t.Errorf("%q appears %d times, want once: %v", tc.overrideToken, count, args)
			}
			if overrideAt > moeAt {
				t.Errorf("user override at %d comes after %s at %d: %v", overrideAt, tc.moeFlag, moeAt, args)
			}
			if tc.overrideValue != "" {
				if overrideAt+1 >= len(args) || args[overrideAt+1] != tc.overrideValue {
					t.Errorf("override value is not next to its flag: %v", args)
				}
				values := 0
				for _, arg := range args {
					if arg == tc.overrideValue {
						values++
					}
				}
				if values != 1 {
					t.Errorf("override value appears %d times, want once: %v", values, args)
				}
			}
			if len(tc.tail) > 0 {
				got := args[len(args)-len(tc.tail):]
				if strings.Join(got, " ") != strings.Join(tc.tail, " ") {
					t.Errorf("args end with %v, want the rest of Extra last: %v", got, tc.tail)
				}
			}
		})
	}
}

// One slot is this app's default and has to be asked for: llama.cpp's own default is
// auto, which resolves to four, so leaving the flag out is the parallel case. A slot
// count the user typed into *Further arguments* still wins, because theirs is last.
func TestAManagedStartAsksForOneSlotUnlessParallelIsChosen(t *testing.T) {
	argsOf := func(o Options) []string { return o.args() }
	// The pair rather than the bare flag: `--parallel` alone is a count llama.cpp would
	// read from the next argument, and a test that accepted the flag with no value would
	// pass on a command line that never had one.
	hasPair := func(args []string, flag, value string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == value {
				return true
			}
		}
		return false
	}

	one := argsOf(Options{Model: "/m.gguf"})
	if !hasPair(one, "--parallel", "1") {
		t.Errorf("a default start = %v, want --parallel 1", one)
	}
	// The opt-in sends no slot flag at all: naming a number would be this app inventing a
	// count llama.cpp owns, and its auto is the four this choice is asking for.
	if shared := argsOf(Options{Model: "/m.gguf", Parallel: true}); contains(shared, "--parallel") {
		t.Errorf("a parallel start sent a slot count of its own: %v", shared)
	}
	theirs := argsOf(Options{Model: "/m.gguf", Extra: []string{"-np", "2"}})
	if len(theirs) < 2 || theirs[len(theirs)-2] != "-np" || theirs[len(theirs)-1] != "2" {
		t.Errorf("the user's own slot count is not last: %v", theirs)
	}
}

// The measured lines, on both release sources. The device is named before the layer
// count, so the reading is carried forward rather than rebuilt from one line.
func TestThePlacementIsReadFromTheServersOwnLines(t *testing.T) {
	device := "0.00.479.028 I llama_prepare_model_devices: using device Vulkan0 (AMD Radeon RX 7900 XT (RADV NAVI31)) (0000:0c:00.0) - 18714 MiB free"

	var off Offload
	if off.Reported() {
		t.Error("an empty reading claims to be reported")
	}
	off = parseOffloadLine("0.00.044.416 I cmn common_param: verbosity = 3", off)
	if off.Reported() || off.Device != "" {
		t.Errorf("an unrelated line changed the reading: %+v", off)
	}
	off = parseOffloadLine(device, off)
	if off.Device != "Vulkan0" {
		t.Errorf("device = %q, want Vulkan0", off.Device)
	}
	if off.Reported() {
		t.Error("a device alone is not a placement: nothing has been said about layers yet")
	}
	off = parseOffloadLine("0.00.878.017 I load_tensors: offloaded 34/34 layers to GPU", off)
	if off.Layers != 34 || off.Total != 34 || off.Device != "Vulkan0" {
		t.Errorf("reading = %+v, want 34/34 on Vulkan0", off)
	}
	if !off.Reported() || !off.OnDevice() {
		t.Error("34/34 layers is a reported placement on a device")
	}

	// The CPU case is an answer, not a missing one: a `--gpu-layers 0` run still
	// names the device it would have used, which is what makes "off on a machine
	// that has a card" readable.
	var none Offload
	none = parseOffloadLine(device, none)
	none = parseOffloadLine("0.00.891.870 I load_tensors: offloaded 0/34 layers to GPU", none)
	if !none.Reported() || none.OnDevice() {
		t.Errorf("reading = %+v, want a reported placement with no layer on the device", none)
	}
	if none.Layers != 0 || none.Total != 34 || none.Device != "Vulkan0" {
		t.Errorf("reading = %+v, want 0/34 on Vulkan0", none)
	}

	// A partial placement: what a model too large for the card produces.
	var partial Offload
	partial = parseOffloadLine("load_tensors: offloading 24 repeating layers to GPU", partial)
	partial = parseOffloadLine("load_tensors: offloaded 26/42 layers to GPU", partial)
	if partial.Layers != 26 || partial.Total != 42 || partial.OnDevice() {
		t.Errorf("reading = %+v, want 26/42 and no device claimed", partial)
	}

	// The shape that makes the device line load-bearing: the fork's CPU-only build,
	// which lists nothing but the host CPU and still says every layer was offloaded.
	// Measured on prism-b10770-6684606's ubuntu-x64 archive at `-lv 4`; nothing in
	// its log says `using device`. Reading that as "34/34 on the GPU" would tell a
	// user their model is accelerated while it runs on the CPU — the silent
	// fallback this reading exists to expose.
	var cpuOnly Offload
	cpuOnly = parseOffloadLine("0.00.860.765 I cmn  common_param:   - CPU     : AMD Ryzen 7 5800X3D 8-Core Processor (31996 MiB, 31996 MiB free)", cpuOnly)
	cpuOnly = parseOffloadLine("0.00.860.768 I load_tensors: offloaded 34/34 layers to GPU", cpuOnly)
	if !cpuOnly.Reported() {
		t.Error("a CPU-only build reports a placement: 34/34 is what its log says")
	}
	if cpuOnly.Device != "" || cpuOnly.OnDevice() {
		t.Errorf("reading = %+v, want no device claimed for a build that named none", cpuOnly)
	}
}

// The reading has to survive the window being small, because it is printed early.
//
// Measured on a 9B model at trace level: `using device …` and `offloaded 34/34
// layers to GPU` sit about 80 lines before the end of a 250-line log, while the ring
// the panel shows holds 40 lines and the tail it returns is 12. Reading the tail
// afterwards would therefore report nothing for a model whose load went well, so the
// lines are consumed as they arrive.
func TestThePlacementIsKeptEvenWhenTheLogTailHasMovedPastIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	script := strings.Join([]string{
		"echo '0.00.479.028 I llama_prepare_model_devices: using device Vulkan0 (AMD Radeon RX 7900 XT (RADV NAVI31)) (0000:0c:00.0) - 18714 MiB free'",
		"echo '0.00.878.017 I load_tensors: offloaded 34/34 layers to GPU'",
		"i=0; while [ $i -lt 60 ]; do echo \"0.00.9$i.000 I load_tensors: graph $i built\"; i=$((i+1)); done",
		"sleep 30",
	}, "\n")
	binary, _ := fakeServer(t, script)

	srv := NewServer("test")
	srv.readyTimeout = 10 * time.Second
	srv.probe = func(context.Context, string) error { return nil }
	if err := srv.Start(Options{Binary: binary, Model: writeModel(t), Offload: OffloadAll, Trace: true}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()
	// Readiness and stdout consumption are independent goroutines. Wait for the
	// observation under test, including the output that pushes it out of the tail.
	if !waitFor(t, 5*time.Second, func() bool {
		st := srv.Status()
		return st.State == StateRunning && st.Offload.Reported() && strings.Contains(strings.Join(st.Log, "\n"), "graph 59 built")
	}) {
		t.Fatalf("server never became ready: %+v", srv.Status())
	}

	st := srv.Status()
	if !st.Offload.Reported() || st.Offload.Layers != 34 || st.Offload.Total != 34 || st.Offload.Device != "Vulkan0" {
		t.Errorf("offload = %+v, want 34/34 on Vulkan0", st.Offload)
	}
	// The same lines are gone from the tail, which is the point: the reading cannot
	// have come from there.
	for _, line := range st.Log {
		if strings.Contains(line, "offloaded 34/34") {
			t.Fatalf("the placement is still in the log tail, so this test proves nothing: %v", st.Log)
		}
	}
	if len(st.Log) == 0 {
		t.Fatal("no log tail at all, which means the ring is not being read")
	}

	// Stopped, the reading goes with the process it described: a row that says the
	// model is on a device it is no longer loaded on is worse than no reading.
	if err := srv.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if st := srv.Status(); st.Offload.Reported() || st.Offload.Device != "" {
		t.Errorf("a stopped server still reports its placement: %+v", st.Offload)
	}
}

// A server that dies takes its reading with it, whether it never became ready or
// answered requests for hours first. A failed row that still says which card the
// layers went to is a claim about a model that is not running.
func TestAFailedServerReportsNoPlacement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the launcher is a shell script")
	}
	// Prints a placement, then dies on its own — which is how a server whose model
	// was loaded and then crashed looks from the supervisor's side.
	binary, _ := fakeServer(t, strings.Join([]string{
		"echo 'llama_prepare_model_devices: using device Vulkan0 (A Card) - 18714 MiB free'",
		"echo 'load_tensors: offloaded 34/34 layers to GPU'",
		"sleep 2",
		"exit 4",
	}, "\n"))

	srv := NewServer("test")
	srv.readyTimeout = 10 * time.Second
	srv.probe = func(context.Context, string) error { return nil }
	if err := srv.Start(Options{Binary: binary, Model: writeModel(t), Trace: true}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop() }()
	if !waitFor(t, 5*time.Second, func() bool {
		st := srv.Status()
		return st.State == StateRunning && st.Offload.Reported()
	}) {
		t.Fatalf("server never became ready: %+v", srv.Status())
	}
	// While it is up the reading is there — otherwise the assertion below would
	// pass for the wrong reason.
	if st := srv.Status(); !st.Offload.Reported() {
		t.Fatalf("no reading while running: %+v", st)
	}
	if !waitFor(t, 10*time.Second, func() bool { return srv.Status().State == StateFailed }) {
		t.Fatalf("the server did not report its death: %+v", srv.Status())
	}
	if st := srv.Status(); st.Offload.Reported() || st.Offload.Device != "" {
		t.Errorf("a dead server still reports a placement: %+v", st.Offload)
	}
}

// A start that never happened must not leave a row saying it is loading.
//
// The status is marked "starting" before the process exists, which is what keeps the
// first line of its output from being discarded; if exec then fails, that has to be
// undone rather than left behind, because the panel polls a "starting" row until it
// turns into something else and nothing ever would.
func TestAFailedExecLeavesNoLoadingRow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the file-permission case is a Unix one")
	}
	// A launcher that exists and is not executable: the checks in Start pass, and
	// exec is the thing that refuses.
	dir := t.TempDir()
	binary := filepath.Join(dir, "llama-server")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := NewServer("test")
	srv.probe = func(context.Context, string) error { return nil }
	if err := srv.Start(Options{Binary: binary, Model: writeModel(t)}); err == nil {
		t.Fatal("want an error for a launcher that cannot be executed")
	}
	if st := srv.Status(); st.State != StateStopped || st.PID != 0 {
		t.Errorf("after a refused start the status is %+v, want a stopped row with no pid", st)
	}
}

// A reading written by a process that has already stopped must not come back.
//
// Output can arrive after exec has reaped the process — the pipe is closed late — and
// a placement written into a stopped or failed row is a claim about a model that is not
// loading. The supervisor therefore only takes lines from a server that is starting or
// running.
func TestLateOutputFromAStoppedServerIsIgnored(t *testing.T) {
	srv := NewServer("test")
	srv.log.add("load_tensors: offloaded 34/34 layers to GPU")
	if st := srv.Status(); st.Offload.Reported() {
		t.Errorf("a placement was recorded on a stopped server: %+v", st.Offload)
	}

	srv.mu.Lock()
	srv.status.State, srv.status.Offload = StateRunning, Offload{}
	srv.mu.Unlock()
	srv.log.add("load_tensors: offloaded 34/34 layers to GPU")
	if st := srv.Status(); !st.Offload.Reported() {
		t.Errorf("a running server's own line was ignored: %+v", st.Offload)
	}

	srv.markStopped()
	srv.log.add("load_tensors: offloaded 34/34 layers to GPU")
	if st := srv.Status(); st.Offload.Reported() {
		t.Errorf("a line that arrived after the stop was taken: %+v", st.Offload)
	}
}

// A log the app itself writes must not look like a placement: the ring carries the
// app's own lines next to the server's, and a message that happens to contain the
// words is not a device.
func TestOnlyTheServersOwnWordingCounts(t *testing.T) {
	lines := []string{
		"llama-server gestartet (PID 42) auf http://127.0.0.1:9931",
		"Aufruf: /x/llama-server -m /m.gguf --gpu-layers all",
		"0.00.973.000 W resolve_fused_ops: layer 0 is assigned to device CPU but fused Gated Delta Net (chunked) is assigned to device Vulkan0 (usually due to missing support)",
		fmt.Sprintf("Zeitüberschreitung: llama-server war nach %s nicht bereit", 180*time.Second),
	}
	var off Offload
	for _, line := range lines {
		off = parseOffloadLine(line, off)
	}
	if off.Reported() || off.Device != "" {
		t.Errorf("reading = %+v, want nothing from lines that are not a placement", off)
	}
}

// TestTheEngramTensorStaysOnTheCPU: a set that reads its table from disk must not have the
// table placed with the weights — 11.5 GB beside the 14 GB a 16 GiB card leaves is more VRAM
// than the card has, and on ROCm the desktop stalls instead of the start failing. A user's
// own override for that tensor is still theirs.
func TestTheEngramTensorStaysOnTheCPU(t *testing.T) {
	overrides := func(args []string) []string {
		var out []string
		for i := 0; i < len(args); i++ {
			switch {
			case args[i] == "-ot" || args[i] == "--override-tensor":
				if i+1 < len(args) {
					out = append(out, args[i+1])
				}
			case strings.HasPrefix(args[i], "-ot="), strings.HasPrefix(args[i], "--override-tensor="):
				_, value, _ := strings.Cut(args[i], "=")
				out = append(out, value)
			}
		}
		return out
	}

	pinned := overrides(Options{Model: "/m.gguf", LazyTable: true}.args())
	if len(pinned) != 1 || pinned[0] != engramTensor+"=CPU" {
		t.Errorf("a lazy-table start overrides %v, want %s=CPU", pinned, engramTensor)
	}
	if plain := overrides(Options{Model: "/m.gguf"}.args()); len(plain) != 0 {
		t.Errorf("a start without the table overrode a tensor: %v", plain)
	}

	// Their pattern is a regular expression to llama.cpp, so one that contains the name
	// counts as theirs and ours is not sent beside it.
	theirs := Options{Model: "/m.gguf", LazyTable: true,
		Extra: []string{"--override-tensor", engramTensor + ".*=CUDA0"}}
	if got := overrides(theirs.args()); len(got) != 1 || got[0] != engramTensor+".*=CUDA0" {
		t.Errorf("the user's own override = %v, want only theirs", got)
	}
	// The memory guard asks the same question the command line answers, so a table the user
	// placed themselves is not subtracted from what the card is asked for.
	if theirs.KeepsTableOnCPU() {
		t.Error("a table the user placed elsewhere was reported as pinned to the CPU")
	}
	if !(Options{Model: "/m.gguf", LazyTable: true}).KeepsTableOnCPU() {
		t.Error("a detected table without an override was not reported as pinned")
	}
	// A broad rule that does not name the tensor leaves the pin in place, and the pin
	// comes first even when the explicit expert mode moves user overrides forward.
	broad := Options{Model: "/m.gguf", LazyTable: true, ExpertOffload: ExpertOffloadCPU,
		Extra: []string{"-ot", ".*=CUDA0"}}
	args := broad.args()
	pinAt, userAt := -1, -1
	for i, arg := range args {
		if arg == "-ot" {
			if i+1 < len(args) && args[i+1] == engramTensor+"=CPU" {
				pinAt = i
			}
			if i+1 < len(args) && args[i+1] == ".*=CUDA0" {
				userAt = i
			}
		}
	}
	if pinAt < 0 || userAt < 0 {
		t.Fatalf("args = %v, want both the engram pin and the user's broad rule", args)
	}
	if pinAt > userAt {
		t.Errorf("engram pin at %d comes after the user's broad rule at %d: %v", pinAt, userAt, args)
	}
}
