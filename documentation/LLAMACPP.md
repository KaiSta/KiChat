# LLAMACPP.md

Everything KiChat knows about llama.cpp: the provider that reads its metadata, the runtime
that installs and runs `llama-server`, the two release sources including PrismML's fork,
and the ternary models that need it. `PLAN.md` names the feature in one line; this document
is the detail behind it. It is a sibling of `MISTRAL.md` and `DEEPSEEK.md`, which do the
same for the two hosted services.

Everything here was read out of the code and, where marked *measured*, observed on this
machine against real builds. Claims that are design intent rather than verified behaviour
say so.

**Contents:** 1 two halves under one name · 2 the provider · 3 the managed runtime ·
4 ternary models on the GPU · 5 where the code is · 6 how this is verified · 7 known gaps ·
8 deliberately not done.

The code references are `file:line` for the revision this was written against. The symbol
names beside them (`enrichLlamaCpp`, `Distribution`, `Installer.Builds`, `ring.watch`, …)
are the durable anchor when the numbers drift.

---

## 1. Two halves under one name

`llamacpp` names two different things, and the settings entry is where they meet:

- **A server you point KiChat at.** `llama-server` is an OpenAI-compatible HTTP server, so
  the generic `custom` kind could already reach it. It could not reach its *metadata*,
  and this provider exists for that (§2).
- **A server KiChat installs and runs.** `internal/runtime` downloads `llama-server` into
  `~/.config/kichat/runtime/<tag>/` and starts it with a GGUF the user picked (§3). It is
  the one package in the app that installs software.

The two are joined by the address: when a managed server comes up, `app.go` writes the URL
it landed on into the `llamacpp` backend entry, enables it, and rebuilds the providers —
which is why a row reading "connection refused" becomes reachable and its model turns up in
the switcher. Nothing runs at startup unless a managed entry is switched on, and **no check
downloads anything**: the package's tests build their own archives and serve them from an
`httptest` server.

---

## 2. The provider

### 2.1 Why a provider of its own

The generic OpenAI-compatible path is deliberately metadata-blind, and two things the app
does depend on metadata it cannot get there: how large the context window actually is
(which decides when compaction has to run) and whether the model can be handed tools and
images. llama.cpp publishes both in a namespace of its own.

Every shape below was read off llama.cpp's server documentation (`tools/server/README.md`)
rather than guessed; the field names are quoted.

### 2.2 `/props` is the centre of gravity

```
GET /props
  "default_generation_settings": { "n_ctx": 1024, ... }
  "chat_template": "...", "chat_template_caps": {...}
  "modalities": { "vision": false }, "model_path": "...", "build_info": "..."
```

`n_ctx` is the window the model is loaded **with** — the number a prompt has to fit in —
and `/v1/models` cannot report it: it reports `meta.n_ctx_train`, the window the model was
trained *for*. The difference is not academic. `-c, --ctx-size N` documents its default as
`0, 0 = loaded from model`, so the loaded window is neither known client-side nor derivable
from the GGUF. Only the server can say it.

Reading `n_ctx_train` and calling it the context limit would promise a window the server
refuses, and the backend would then truncate the prompt **from the front** — losing the
system prompt. So:

| source | fills | why |
| --- | --- | --- |
| `/v1/models` `meta.n_ctx_train` | `MaxContext` only | the ceiling, not the loaded window |
| `/props` `n_ctx` | `ContextLimit` | the window the server actually allocated |
| neither | the app's own conservative default | the safe way round |

`propsFor` ([internal/llm/llamacpp.go:346](../internal/llm/llamacpp.go#L346)) caches the
reading, and treats the two failure shapes differently: a **404 is remembered**, because a
build without `/props` will not grow one, while **any other failure is not**, so a server
that was merely still loading its model is asked again instead of being written off for the
rest of the session.

### 2.3 Which row a reading belongs to

This is the part that is easy to get wrong, and it is **not the same question** for the two
shapes of server this kind reaches. `enrichLlamaCpp`
([internal/llm/llamacpp.go:237](../internal/llm/llamacpp.go#L237)) splits them:

- **A direct server** (`llama-server -m model.gguf`) serves exactly one model, does not
  answer before its weights are resident, and loads it with the window `/props` reports.
  That single row is loaded and gets the window.
- **A router** (`--models-dir`) serves every model it discovered and loads them on demand,
  up to `--models-max` at once. Several rows therefore do **not** mean all of them are
  loaded, and `/props` describes only the instance it names in `model_path`. Handing that
  one window to every row is exactly how a model gets promised a window the server will
  refuse, so with more than one row only the row `/props` names is marked loaded and only
  that row gets the window; the rest fall back to the conservative default.

`llamaCppLoadedIndex` ([internal/llm/llamacpp.go](../internal/llm/llamacpp.go)) names that
row: it matches `model_alias` first, even if no path was reported, then tries the model path
and its file name. An unmatched reading stays unused rather than being attached to another
model. `modelFileBase` splits on both separators, because a server on Windows reports
`C:\models\x.gguf` while the same model over a network share arrives as `/models/x.gguf`.

Failing to read `/props` never fails the listing: the models are what the caller asked for
and everything here is an enrichment.

### 2.4 Tools: absent is not false

`chat_template_caps` is decoded as a **map**, and that is the whole point.
llama.cpp's documentation shows the field as `{}` for a template it could not analyse;
decoding that into a struct would turn "the server did not say" into Go's `false` and
silently withdraw tool support from a server that never denied it.

So only an explicit `false` withholds tools:

- an absent, null or non-boolean value means the server did not give an explicit denial, and llama.cpp's own
  default for the field is true;
- the app answers a missing tool claim by never using the native protocol, so guessing
  **no** would cost a working model its tools silently, while guessing **yes** costs
  nothing when it is wrong — such a model simply answers in prose.

One assumption worth recording, because it is the opposite of the obvious one: tools do
**not** need `--jinja`. The flag reads `--jinja, --no-jinja (default: enabled)`, so a
current build parses the model's chat template by default, and `chat_template_caps` is how
it reports what that template can do.

Vision is read from **both** sources — `architecture.input_modalities` in the listing and
`modalities.vision` in `/props` — because either may be the one the build in front of us
fills in. `withCap` appends without duplicating, since two sources reporting one capability
would otherwise show it twice in the UI.

### 2.5 Thinking goes through the chat template

llama.cpp has no `enable_thinking` field of its own; it hands the parameter to the chat
template via `chat_template_kwargs`, which is why the toggle is nested rather than
top-level (`llamaCppThinkingKwargs`). And it is **guarded**: llama.cpp validates the parameters
a request hands to a template, so offering one the template never reads is a rejected
request rather than an ignored extra — a hard-coded toggle would break every model whose
template lacks it. `llamaCppTemplateTogglesThinking`
([internal/llm/llamacpp.go:390](../internal/llm/llamacpp.go#L390)) reads the template source and
looks for the parameter's own name, which a template that honours it has to mention.

A server that cannot be asked answers **false**, so the request goes out without the
parameter rather than with one the template may reject: an unreachable `/props` costs the
"do not think" optimisation, not the whole turn. Compaction adapts its output budget for
exactly this case.

Effort levels come from `/props` too: `reasoning_effort_options` (newer builds) or
`reasoning_effort_levels`, including names such as `xhigh` and `max`; a template that
names `enable_thinking` without levels offers the `off`/`on` pair. The selected level is
sent inside `chat_template_kwargs` with `enable_thinking: true` when the template has
that parameter. Off sends `enable_thinking: false` and, when the template lists an off
level, its own spelling (`none` or `off`). A template that names `enable_thinking` and
advertises only named levels gets the boolean alone: Qwen4 publishes
`reasoning_effort_levels: [low, high, xhigh]`, accepts `off` and rejects `none`. A
template with levels but no `enable_thinking` still gets `reasoning_effort: none`.

### 2.6 The address: 9931

`LlamaCppDefaultBaseURL` ([internal/llm/llamacpp.go:63](../internal/llm/llamacpp.go#L63)) is
`http://127.0.0.1:9931`, because `--host` defaults to `127.0.0.1` and `--port` to 9931.

The port was 8080 for years and moved in the b10240 build, to a number whose neighbours on a
developer machine are far less busy. A build from before that still answers on 8080, and the
Docker instructions still map 8080 — but the address the entry offers is the one a current
server actually listens on, because a stale default is what a user sees first: enable the
entry, ask for the model list, and get a connection error from a port nothing was ever going
to answer on. Correcting the address is the user's call, not a hurdle to get past before the
entry can work at all.

The chat paths are built rather than appended, which is a bug this file records: a base URL
that already names `/v1` would otherwise produce `/v1/v1/chat/completions` as the **first**
attempt — a request that is certain to 404, sent on the first message of every session, with
the fallback quietly hiding it afterwards. `/props` and `/v1/models` hang off the server
root, never off a `/v1` base, so the prefix is stripped for those.

### 2.7 Timings: the badge names the backend

The final frame of a chat completion carries a `timings` object, measured by the server, so
the speed badge can say **llama.cpp** instead of admitting to an estimate. `prompt_tokens`
already counts the cached part of the prompt, which is what `timings.cache_n` describes, so
it needs no mapping of its own into the usage object. `SourceLlamaCpp` is what the UI reads.

---

## 3. The managed runtime

### 3.1 What it installs

`internal/runtime` downloads `llama-server` from a build source into
`~/.config/kichat/runtime/<tag>/` and starts it for a model the user picked. Since the
ternary models arrived there are **two sources**, upstream `ggml-org/llama.cpp` and
PrismML's fork, selected in Settings → Backends (§3.3).

Measured while verifying it, in case a number is ever needed again:

- The Linux CPU asset is around **17.8 MB** whatever the build is — measured on
  `llama-b11534-bin-ubuntu-x64.tar.gz` (17,799,838 bytes, `sha256:d065dfb7…`) and again on
  `b11535` a day later, which is the point: the tag moves, the size does not. It unpacks to
  **50 files and 10 symlinks** and its launcher answers
  `version: 0.6.0-dev (build 11534, commit 50e3e3e48)`. The largest desktop builds are
  ~590 MB, which is why the download has a progress row rather than a blocker.
- **GitHub's `latest` release carries no binaries.** Since llama.cpp moved to versioned
  tags, `latest` points at a semver release whose only asset is a `nightly-tag.txt`; the
  archives live on the per-build releases (`b11534`). The listing is therefore scanned for
  the first release that actually publishes the asset. The lookup is unauthenticated and
  therefore limited to **60 requests an hour per address**: a 403 with
  `X-RateLimit-Remaining: 0` is reported as exactly that, not as "llama.cpp is down".
- **Every archive wraps its contents in its own directory** (`llama-b11528/`), and
  `llama-server` is a launcher whose code is in a sibling `libllama-server-impl.so`. The
  install flattens the wrapper and **keeps the siblings** — a build that lists models but
  cannot start is what the alternative produces. `launcherUnder`
  ([internal/runtime/install.go:463](../internal/runtime/install.go#L463)) is how the launcher
  is found, and it is also what the cleanup list and `RemoveBuild` use to decide a directory
  is a build at all.

### 3.2 The families, and why the picker is not a hard-coded list

**One release carries seven families, and the names are not a pattern you can guess.** Read
off `b11535` and confirmed on `b11537` two days later, which is the point — the families do
not change, the tag does:

```
ubuntu-x64 / ubuntu-arm64        win-cpu-x64
ubuntu-vulkan-*                  win-vulkan-*
ubuntu-rocm-*-x64 (10.0 today)   win-rocm-*-x64
ubuntu-cuda-*-x64 (12.8 & 13.4)  win-cuda-*-x64
ubuntu-sycl-fp16|fp32-x64        win-sycl-x64
ubuntu-openvino-*-x64            win-openvino-*-x64
                                 win-opencl-adreno-arm64
macos-arm64 / macos-x64 (no accelerator)
cudart-llama-… (a different asset, with the CUDA runtime folded in)
```

ROCm, SYCL and OpenVINO are **x64 only**, so the picker is filled from
`Distribution.PublishedAccelerators(goos, goarch)`
([internal/runtime/distribution.go:147](../internal/runtime/distribution.go#L147)) — the
*source's* own answer, since the two do not publish the same families — rather than from a
list of its own. A family's suite is matched with a `*`, and the newest match wins.

Every one of them was resolved against the live listing (linux/amd64): **CPU 17.8 MB,
Vulkan 31.8, ROCm 244.9, CUDA 152.8, SYCL 55.5, OpenVINO 110.7**, with the arm64 and macOS
rows correctly offering fewer.

**A CUDA suite has a card floor as well as a driver floor.** CUDA 13.0 removed offline
compilation and library support for Maxwell, Pascal and Volta — everything below Turing,
compute capability 7.5 — so a 13.x build carries no kernel for such a card. Measured on
this machine (GTX 860M, compute capability 5.0, driver 580.178.04): `b12224-cuda-13.5`
aborts inside `common_init_from_params` with `CUDA error: no kernel image is available for
execution on the device` at `ggml-cuda.cu:111`, called from `ggml_cuda_kernel_can_use_pdl`,
while the 12.8 suite of the same release runs. `SuiteUsable` therefore weighs the card's
capability as well as the driver (`cudaMinCapability`, `nvidiaComputeCapabilities`) and
refuses the suite with a sentence naming both numbers, instead of downloading 153 MB of a
backend whose first kernel aborts.

**Adding a family or a source means touching lists in step, and a test holds them
together.** For a family: `config.Accelerators()`, `runtime.Accelerators()` and the
`settings.managed.accel*` labels in all three dictionaries. For a source:
`config.Distributions()`, `runtime.Distributions()` and the `settings.managed.dist*`
labels. Both are checked by `accelerator_test.go` in the root package — a value that exists
in one and not another is a build nobody can ask for, an option that renders as a raw id, or
a stored setting that silently repairs itself to the default.

`runtime.Accelerators()` stays the **union** of both sources' families, because it is the
value space a settings blob may store; which of them a given source actually has is
`PublishedAccelerators`.

### 3.3 The two distributions: upstream, and PrismML's fork

A source is not a flag. Its releases live at a different repository, its build tags have a
different shape, and its archives have different names and contents — so *which source* is
part of every question `internal/runtime` answers: what is the newest build, what is
installed here, is there an update. All of it is one value, `Distribution`
([internal/runtime/distribution.go:71](../internal/runtime/distribution.go#L71)), and the two
instances are the whole difference (plus a per-source table of families).

- **The fork is what runs a ternary model, and a mainline build cannot.**
  [PrismML-Eng/llama.cpp](https://github.com/PrismML-Eng/llama.cpp) is a fork of
  `ggml-org/llama.cpp` (not of `ik_llama.cpp`) tracking it closely, and the ternary kernels
  are the additions: its build carries the **fork-private GGML types `PQ2_0` (142) and
  `PTQ1_0` (143)**, which mainline refuses to load, so a ternary GGUF such as
  [prism-ml/Ternary-Bonsai-2-27B-gguf](https://huggingface.co/prism-ml/Ternary-Bonsai-2-27B-gguf)
  (`PTQ1_0` 5.95 GB, `PQ2_0` 7.21 GB, plus `mmproj` projectors) needs this build and not a
  flag on the other one. Measured on the installed CPU archive: `PQ2_0` appears in
  `libllama.so` **and** in every `libggml-cpu-*.so`, `PTQ1_0` only in `libllama.so` — which
  is what `forkKernels` in the live test looks for.
- **The families differ, and so do the archive names.** Read off `prism-b10770-6684606`
  (26 assets, 2026-10-09): Linux CUDA is `linux-cuda-*-x64` where upstream says
  `ubuntu-cuda-*`; ROCm on Windows is `win-hip-radeon-x64` with no suite to match; there is
  **no OpenVINO build, no Adreno build, no Linux CUDA for arm64 and no Vulkan or SYCL for
  arm64 Windows**; macOS has an extra `macos-arm64-kleidiai`, which the exact `macos-arm64`
  row deliberately does not pick up. Sizes on linux/amd64: CPU 17.0 MB, Vulkan 34.2,
  ROCm 148.3, CUDA 175.3 (13.3) / 198.3 (12.8) / 311.3 (12.4), SYCL 38.5.
- **On Linux the fork publishes no CUDA runtime bundle, and its build needs one.** The
  archive is the build only: `ldd` on its extracted `libggml-cuda.so` answers
  `libcudart.so.13 => not found`, `libcublas.so.13 => not found`, `libcuda.so.1 => not
  found` — the same three upstream's CUDA build asks for. The fork's only `cudart-llama-…`
  assets are the **Windows** zips, so its Linux CUDA row has no companion to attach and a
  machine with the driver but no toolkit ends up with a backend that cannot load; the panel
  names exactly that, because `MissingLibraries`
  ([internal/runtime/libs.go:69](../internal/runtime/libs.go#L69)) reads the loader's answer for
  the build directory. Attaching upstream's Linux bundle would cross both sources and
  suites, so it is documented rather than done — a size reading of 175–311 MB is *not*
  evidence that the runtime is inside, which is the mistake this bullet was written from.
  Windows keeps a companion (`win-cuda-13.3-x64` 170.7 MB beside
  `cudart-llama-bin-win-cuda-13.3-x64.zip` 372.9 MB).
- **The fork's archive opens with a `./` entry, and that used to abort the install.** Its
  first tar entry is the extraction root itself (`.`), which `entryPath`
  ([internal/runtime/install.go:1128](../internal/runtime/install.go#L1128)) refused with
  "Archiv-Eintrag ohne Namen" — upstream's archives carry no such entry, so nothing had
  found it. The root entry now resolves to the extraction root and is skipped, while an
  entry that resolves there and is *not* a directory is still refused. Found by the live
  test on its first run, which is the argument for having one.

### 3.4 Tags, and the update check

**The tag scheme is the fork's own, and that is what broke the update row.** Its tags are
`prism-b10770-6684606` — the prefix, the build number *and* a short commit — while
upstream's are `b11541`. A helper that read a directory name as "everything before the first
`-`" therefore reduced `prism-b10770-6684606-cpu` to `prism`; compared against the published
`prism-b10770-6684606` that is "different, therefore newer", so the installed build was
offered as an update over itself on every poll.

`Distribution.TagOfDir` ([internal/runtime/distribution.go:250](../internal/runtime/distribution.go#L250))
therefore strips the family and suite by looking for the source's *whole* tag shape from the
right (`prism-b10770-6684606-cpu` → `prism-b10770-6684606`, `b11541-vulkan-10.0` →
`b11541`), and a name of the other source reduces to no tag at all — which is what keeps a
fork build out of an upstream comparison and the reverse. Pinned by
`TestAForkBuildIsNotOfferedItsOwnBuildAsAnUpdate` and, through the real bound method,
`TestCheckRuntimeUpdateReadsTheSelectedSource`.

**An update check is a request, and a release tag is per release, not per family.**
`CheckLlamaRuntimeUpdate` ([api.go:473](../api.go#L473)) asks the release list for the newest
build of the family the app installs and caches the reading; `GetRuntimeStatus`
([api.go:820](../api.go#L820)) only reports the cached copy, because that status is polled every
**1.2 s** while a model loads and the API allows 60 unauthenticated requests an hour per
address.

The comparison is between **build tags** (`b11535` against `b11541`), not between
installation directories: every family of one release shares its tag, so a tag comparison
cannot mistake a family switch for an update, while a directory comparison would flag
`b11541-cpu` against `b11541-vulkan` on every check. It is **numeric**, because `b1000`
sorts below `b999` as text. And a lookup that failed reports the API's reason rather than
"current" — "up to date" is a claim this app is not entitled to make when it could not ask.

### 3.5 Starting a model

- **A load is minutes, and readiness is the server's own answer.** `/health` is 503 while
  the weights come in and 200 once the server can serve.
- **The release tag is not the version, and asking the binary costs a process.** The panel
  shows what `llama-server --version` answers (`0.6.0-dev (build 11535, commit f39148a95)`
  for `b11535`), read once per path and again after a save, because the status it belongs to
  is polled every 1.2 s while a model loads. `BinaryVersion`
  ([internal/runtime/version.go:26](../internal/runtime/version.go#L26)) carries a deadline
  because a launcher that hangs must not hold a status call open, and a build that prints its
  version and exits non-zero still counts: what was asked for arrived. `parseVersionOutput`
  **searches** rather than reading the first line, because llama.cpp writes other things
  first (a build warning, the device list, a note about the missing API key), and it keeps
  the whole line rather than just the number, because the build and commit in it are exactly
  what makes two installations of "0.6.0-dev" distinguishable.
- **Stopping is a tree kill on both platforms, and the graceful half exists only on Unix.**
  `Server.Stop` calls `terminate(cmd, false)` first, which is a SIGTERM aimed at the process
  group on Unix (`proc_unix.go`) and `taskkill /T /F` on Windows (`proc_windows.go`). The tree
  is asked for because a child that outlived the server inherits its output pipes, and a pipe
  still open is what keeps `exec.Cmd.Wait` from returning — reported in the log as "the output
  channels of PID n are still open". That matters more now than when only llama.cpp ran under
  this supervisor: the *picture* server it also starts may be a build the user pointed a
  wrapper at. Windows has no SIGTERM and no supported signal delivery to a process, so there
  is no graceful first attempt there — the first call already ends it and `force` decides
  nothing — and the log line that reports a failed stop names the mechanism rather than
  claiming a signal that platform does not have (`stopRequestName`: `SIGTERM` here,
  `TerminateProcess` there).
- **Probing one that hangs needs `exec.Cmd.WaitDelay`**: cancelling the context kills the
  launcher but not a child it forked, and that child inherits the pipe the output is
  collected through, so `Wait` would sit there until it exits. Measured with a launcher that
  sleeps: without it the probe returned after **30 s**.
- The probe runs with the same environment a server is started with (`serverEnv`,
  [internal/runtime/gpu.go:407](../internal/runtime/gpu.go#L407)), because a HIP build cannot
  load its backend without the ROCm library path and a probe that answered "no version" would
  be reading its own environment rather than the build's. `serverEnv` adds `/opt/rocm/lib`
  for a build carrying `libggml-hip`.

### 3.6 Placement, and why the trace level is asked for

**The placement lines exist only at trace level, and only a named device makes them mean a
GPU.** Measured on `b11541` and on `prism-b10770-6684606`: at the default level (3, info) a
load of a 9B model writes 24–28 lines and **not one about a device**, while `-lv 4` (trace)
writes

```
llama_prepare_model_devices: using device Vulkan0 (…) (0000:0c:00.0) - 18678 MiB free
load_tensors: offloaded 34/34 layers to GPU
```

and a real managed start against both sources reports `34/34 on Vulkan0` through
`GetRuntimeStatus`. So a managed start asks for the trace level — but **only for a launcher
this app installed**, because `-lv` is a flag an older binary a user points at may not know
and an unknown argument stops the server rather than a report
(`TestACustomLauncherIsNotAskedForTheTraceLevel`). A build this app downloaded always has
it: the oldest upstream release GitHub still serves (`b11272`, `0.5.0-dev`) documents `-lv`,
and nothing older than that could have been installed through this app.

**Two traps in reading it.** A CPU-only build prints `offloaded 65/65 layers to GPU` too —
measured on the fork's `ubuntu-x64` archive, whose only device is the host CPU and whose log
never says `using device`, and on a GPU build started with `--device none`, which is the same
shape. So the app requires a **named** device before it says a layer is on the GPU, and
reports the CPU otherwise (`Offload.OnDevice`). The decision is made where the reading is
parsed, not in the panel: `GetRuntimeStatus` sends the device id only when layers are really
on it, and the panel reads "a name means the GPU, no name means the CPU". A
`--gpu-layers 0` run is the case that needs both halves: it *does* name `Vulkan0` while
reporting `0/65` layers, so the id is dropped.

**The lines are written while the weights load**, about 80 lines before the end of a 250-line
log, while the ring holds 40 and the status returns the last 12 — so the supervisor consumes
them as they arrive (the ring's `watch` hook, wired to `Server.observeOffload`
([internal/runtime/supervise.go:455](../internal/runtime/supervise.go#L455))) instead of
reading the tail afterwards, and only from a
server that is starting or running, because output can arrive after exec has reaped the
process and a reading on a stopped row is a claim about a model nothing is loading. The
status is cleared **before** the process is started, so a fast launcher cannot have its first
lines wiped by the reset, and a start whose exec fails puts the row back to stopped rather
than leaving a "loading" row the panel would poll forever
(`TestLateOutputFromAStoppedServerIsIgnored`, `TestAFailedExecLeavesNoLoadingRow`).

**The ring is a window, not a record.** On an abort llama.cpp forks gdb, so the line that
explains the crash is followed by twenty-odd frames and gdb's notes about sources it could
not find; the ring holds 40, the panel shows 12, and the failure message quotes six. Every
line is therefore also appended to `<dataDir>/llama-<backendID>.log` (the managed picture
server's to `sd-images.log`) — owner-only, rolled at 4 MiB with one previous file — and a
failed row names that path after its own quote of the reason
(`internal/runtime/serverlog.go`, `TestAFailedServerNamesTheFileHoldingItsWholeOutput`).
The message quotes the last line that looked like a failure, recorded as it arrived
because gdb's output outruns the ring, and drops gdb's shapes, so the assert is what a red
row shows instead of `__libc_start_call_main` or the `wait4` frame gdb stops on
(`failureTail`, `isReasonLine`, `Ring.failureReason`).

### 3.7 GPU offload

`-ngl, --gpu-layers, --n-gpu-layers` documents "either an exact number, 'auto', or 'all'
(default: auto)", with `--fit on` and a 1024 MiB target margin, so a GPU build offloads as
much as fits without KiChat sending anything — the same for the fork as for upstream.

A managed model carries a mode (`ManagedModel.Offload`):

| mode | what is sent |
| --- | --- |
| `auto` | nothing at all — the server's own default is the right answer |
| `all` | `-ngl all` |
| `off` | `-ngl 0`, because llama.cpp has no word for CPU only |

The margin that automatic placement leaves free is a setting of its own, because a
build's 1024 MiB is a driver's worth of room and not always a desktop's: a card filled
to that leaves nothing for a compositor drawing its windows from the same memory, which
is what froze a 20 GB card here. `ManagedModel.FitTargetMiB` is llama.cpp's
`--fit-target` in MiB — the panel calls it *Free VRAM* — and a start sends it only when
it is set. Zero keeps the server's own number rather than writing 1024 into the blob,
so a build that changes its default is followed instead of pinned. `--fit` reads it;
the two explicit modes place exactly what they are told, and `--gpu-layers all` is still
held to the over-commitment check in `documentation/STORE.md` §13.1.

**Mixture-of-experts models have a second placement knob.** `-cmoe, --cpu-moe` keeps every
routed-expert tensor in system RAM and `-ncmoe, --n-cpu-moe N` keeps the first N layers' worth,
while attention, the shared weights and the KV cache stay on the device. That is what makes a
model whose weights outgrow the card usable at all: Qwen3.6-35B-A3B is 20.4 GB at `Q4_K_M` but
fires 3B parameters per token, and reported runs put it at 28–35 tok/s on a 12–16 GB card with
32 GB of RAM. A managed entry keeps that placement per file — `Experts`, keyed by the GGUF's path,
each an `ExpertChoice` (`auto`, `cpu`, `layers`) with its layer count — because a count that
fits one mixture is the wrong answer for another, and the chat's picker moves only the path. A file
with no stored choice starts on `auto`: neither flag, because `--fit` already places the experts as
far into the device as they go. An explicit `cpu` or `layers` choice disables `--fit`
(`--fit off`) and sends `--gpu-layers all` when the offload mode is automatic, because the expert
flag is a tensor override and `--fit` aborts once one is set; `--fit-target` is not sent in that
mode because nothing reads it. A user's own `-ot`/`--override-tensor` argument is placed
before the generated MoE flag, because llama.cpp uses the first matching override. A stored
`auto` is a decision and survives, so a file set back to
automatic is not suggested at again. A dense model ignores the setting — it has no expert tensors
to move.

The panel does not make you guess whether a file is an MoE: it reads `general.architecture`,
`block_count`, `expert_count` and `expert_used_count` out of the selected GGUF's header (a bounded
read of the metadata block, cached by size and mtime), keeps the row only when the file has experts,
and shows the counts it found. It also measures the routed-expert share from the tensor table and
suggests a `--n-cpu-moe` count from the expert weights that do not fit after a 1 GiB fit margin and
a 2 GiB KV reserve, scaled by the block count, and fills the row with it as soon as an undecided
file is selected — the control then states what a start would do before anything is edited. A
header it cannot read leaves the row in place: silence is not evidence of a dense model, and a
header without tensor byte figures gets no suggested number.

The chat's model picker reads the same header when it starts a file that has no stored choice, so a
first start from the picker lands on the suggested count instead of waiting for Settings. A choice
already stored for that path is sent as it is — the picker fills a gap, it does not overrule one —
and a file it cannot parse starts on `--fit` like any other untuned model.

In the panel, *Use the suggestion (N)* returns that file to the recommended count — or to automatic
placement when it fits — because a count typed once survives a switch to another file and back. The
recommendation also needs no click: an undecided file is filled with it as soon as it is selected.
The chat's picker list does not repeat the number — it is a reading of the file and the free memory,
and a copy there would be one more thing to keep in step.

**Multi-token prediction (MTP)** is the other per-file capability, and the one that changes speed
rather than memory. A GGUF converted with the model's own MTP heads declares them as
`{arch}.nextn_predict_layers`, and llama.cpp 22673 turns them on with `--spec-type draft-mtp`
plus `--spec-draft-n-max N`: the model drafts N tokens itself and verifies them in one batch, so
every draft it rejects costs a verification pass. The suggestion is **3**, and the number has a
reason rather than a guess: 3 is llama.cpp's own default (`docs/speculative.md`) and the count the
published Qwen3.6 27B/35B runs use, and the one direct 2-against-3 comparison on a single machine
put 3 ahead — about 18–21 tok/s against 16, at 72% draft acceptance against 82%, because a draft
that is mostly accepted earns more per verification pass than a short one that always is. Unsloth's
2 is a starting point for smaller and older models, and its guide says to try 1–6; the measured
guides that run 4–6 all pair them with `--spec-draft-p-min`, which stops the head once it is
unsure. That floor is a per-file setting of its own, suggested at 0.75 — the value both measured
guides use — and sent as `--spec-draft-p-min P` only alongside a draft count, since a floor with
nothing to truncate describes nothing. Setting it is what makes the 1–6 range worth measuring:
without it, past four the drafts are mostly rejected, and with it the head simply stops talking.
The row appears only for a file whose header declares the heads, and the count is stored per
file like the expert placement. That map has three states, and the start treats them
differently: an absent entry means nobody has decided, so the file starts with the
recommendation — which is what makes a pick in the chat get the same numbers the panel shows;
a stored 0 is a deliberate off; a stored count is used as it is. The start checks the same
header again, because the flag on a file without the heads stops the server rather than being
ignored, so a count left on a replaced file sends nothing.

MTP also depends on where the count is written, not only on whether it is. ISTA-DASLab's
`Qwen3.8-27B-GSQ-RCO-IQ3_S-mtp.gguf` puts `tokenizer.ggml.tokens` at byte 1868 and
`qwen35.nextn_predict_layers` at 10 944 502, behind ten megabytes of tokenizer arrays, so a
read that stopped at the first tokenizer key never saw the heads — which is why the panel used
to say "no MTP" about a file that declares it, while llama.cpp, which reads the whole metadata
table, loaded it with them. The probe walks every key now, and then the tensor table as a
second answer: a conversion that keeps the `blk.N.nextn.*` tensors and drops the key is read
from the block index — one head, in the block after the trunk, is the layout llama.cpp
expects — and the start supplies the count as `--override-kv {arch}.nextn_predict_layers=int:N`,
since llama.cpp takes `n_layer_nextn` from that key alone and asserts it is positive before it
builds the draft graph. A file whose nextn tensors sit anywhere else is left alone: there the
override would make llama.cpp reinterpret trunk layers.

One caveat belongs with the flags: MTP is documented for a single slot, so a `--parallel` above 1
typed into the further arguments is outside what llama.cpp measures for it.

**A DFlash drafter is the separate-file version of the same idea.** Muse Glimmer 1.5 ships a
1.88 GB `dflash-…gguf` beside its model; llama.cpp turns it on with `--model-draft <file>`,
`--spec-type draft-dflash` and `--spec-draft-n-max 15` (`documentation/STORE.md` §7 installs
the matching one with either Muse row). 15 is what Meta's guide and the published runs use,
and it is the drafter's trained block size (16) less one: llama.cpp clamps a larger request
to that block. The start pairs the file by the same model-token rule as the projector, uses a
stored per-file count or 0 for off, and sends `--spec-draft-ngl all` or `0` when the model's
offload is explicit so draft and target stay on the same side of the card; in automatic
placement llama.cpp's own fit handles it. DFlash and MTP are alternatives — only one
`--spec-type` is sent. The 15 token value is also what the graphometer measurement on one
RTX 5090 reports for structured prompts (median 116.5 tok/s at the default 3 against 253.2
tok/s with the full block).

**Slots cost memory, but as buffers rather than as cache, and the price is large enough to matter.**
Measured in use on 2026-11-10, same 27B IQ3_S MTP file: the four slots of the auto default held
18.45 GiB after two or three messages, and `-np 1` held **17.10 GiB** through the same kind of
conversation and stayed there — **1.35 GiB, about 7 %**. Read straight after start-up the single slot
shows 15.80 GiB, but that is before any decode: the missing 1.3 GiB arrives with the first request,
so a load-time reading overstates the saving by exactly that much, which is worth knowing because it
is the reading everybody takes first. The gap is compute and scheduler buffers sized for a
multi-sequence graph, not KV — `-c` sizes the pool once, whatever the slot count, and with the
unified cache (the default when slots are auto) one slot may reach all of it, so `-np 1` gives back
memory without giving back usable context. It is the same allocation llama.cpp issue #23903 ran out
of, where a *second* slot wanted ~983 MiB of PP buffer on a 35B-A3B with MTP. What a single user pays
instead is concurrency: a second simultaneous request is deferred, not refused. The panel
sets it with *Single session (--parallel 1)* beside the context field and ships it **ticked** —
a managed start asks for one slot, so unticking it is the opt-in for concurrency — while a
`-np` typed into the further arguments still wins over either.

**`--ctx-checkpoints` buys time with host RAM, not VRAM.** `-ctxcp, --ctx-checkpoints` (alias
`--swa-checkpoints`, default 32, with `-cms` spacing it at 8 192 tokens) caps how many copies of the
state a prefix would otherwise lose one slot keeps: originally the sliding-window part of the cache
(PR #15293), extended to hybrid and recurrent models (PR #16382). One is taken when a prompt finishes
processing and restored when a later request shares that prefix, which is what keeps a SWA or hybrid
model from reprocessing thousands of tokens before every turn; they are made only when `--swa-full`
is unset, and `0` disables them. The copies live in system RAM — so this is the lever for the RAM
bloat and OOM that unchecked checkpointing caused (issue #21690, where 1 or 0 was the workaround),
not for a VRAM ceiling, which only the context size, the cache dtype and MTP move. A file with no
sliding-window or recurrent layers never creates one, and a small `-c` never reaches the 8 192-token
spacing, so on those the setting changes nothing either way.

**The prefill graph is the other allocation a flag moves, and it is the one `--ubatch-size` owns.**
`-ub, --ubatch-size` (default 512, against `-b, --batch-size` at 2048) is the physical batch,
and llama.cpp sizes the prompt-processing compute buffer from it — the same class of buffer each
slot was reserving, which is why the draft's twin is documented as "use a smaller value to spare
VRAM" (`--spec-draft-n-ubatch`). Halving `-ub` lowers the peak reached while a prompt is processed
and slows that processing, because the prompt is then fed in more passes; the weights, the KV cache
and the decode path are untouched, so it is a lever for a card that runs out of memory on a long
*first* turn rather than one short of cache. Not measured here — the honest read is the `compute
buffer size` line llama.cpp prints at load, before and after the change.

**MTP costs memory of its own, and a quantized V cache needs flash attention.** Measured on that 27B
IQ3_S file, CPU, 4096 tokens of context: 13 061 MiB without MTP and 15 213 with it — about 2.1 GiB
for the draft context — and the same gap at 16 384 tokens (13 803 against 16 029), so it is the
draft's own weights, buffers and KV rather than a share of the main cache. Flash attention `on`
with a q8_0 cache *saves* about 120 MiB (12 941), and MTP adds its 2.1 GiB on top of that (15 093).
The draft cache stays f16 whatever the main one is: `--spec-draft-type-k`/`-v` change it, and a
measured q8_0 pair came out no better here (15 110 MiB), so the app does not pass them. What it does
refuse is the one pair llama.cpp cannot load at all — a quantized V cache with flash attention
*off*, where the server answers `quantized V cache requires flash_attn to be enabled` and exits —
which is why that combination is a sentence in the panel rather than a failed load.

Those two readings also price one token of context on this file: 742 MiB across the 12 288 tokens
between 4 096 and 16 384 is **~62 KiB a token** (0.060 MiB) without MTP, and 816 MiB across the same
span with it (0.066 MiB, the draft's own cache included) — so the 1.35 GiB a one-slot start frees is
worth roughly **23 000 more tokens** of window, or about 21 000 with MTP on. A q8_0 cache with flash
attention on cuts that price to 8.5 bits a value, which is why the same memory buys about 43 000
tokens with K and V both quantized.

An exact count stays a *further argument* (`-ngl 24`), which is where a number only one
model needs belongs, and it wins over the mode because the user's arguments go last on the
command line. `-dev`, `-ts` and `-sm` live there too, and the device row, the free-memory
warning and the ROCm library path are source-agnostic.

The mode list is spelled in both `config` and `runtime` (the settings package owns the
stored value, the runtime package the flag value) and held together by
`TestOffloadModesAgreeEverywhere` in the root package, which also requires a label for each
mode in all three dictionaries.

### 3.8 Cleanup

**Nothing removes the build an update replaces, so the cleanup list has to.**
`Installer.Builds` ([internal/runtime/builds.go:47](../internal/runtime/builds.go#L47)) walks
the runtime directory, measures each build (a symlink is counted as the link it is, or the
versioned library beside it counts twice) and reports what an interrupted install left behind
— the `<dir>.installing` staging directory, which no other code will ever clean up.

`RemoveBuild` ([internal/runtime/builds.go:118](../internal/runtime/builds.go#L118)) refuses a
name that is not a single directory name and a directory with no launcher in it, and the App
refuses the build in use and the build a *running* server was started from — the latter is
why `Server` records the launcher it started
([internal/runtime/supervise.go:471](../internal/runtime/supervise.go#L471)), since the status
itself carries no path. A launcher the user supplied protects nothing: it lives outside the
runtime directory, and `buildDirOf` says so rather than matching on a substring of the path.

### 3.9 Which binary runs

**Switching the source or the build family changes which launcher runs, and the app says so
rather than substituting.** A managed start resolves the recorded build *only if it belongs
to the selected source and family*, then falls back to the newest build of that family, and
otherwise reports "llama-server ist noch nicht installiert" — it never runs another
llama.cpp or another family. Measured: selecting ROCm over an installed Vulkan build kept
reporting and starting Vulkan, because the recorded `…-vulkan` directory passed the source
test while its family was never compared.

`TestTheSelectedSourceDecidesWhichBuildKiChatStarts` pins both directions: with the fork selected and only an upstream build on disk, `installed` is false and a start is refused;
with a fork build on disk, that build is the one named and started (the version line proves
it) even while the recorded tag still names upstream's. `TestTheSelectedFamilyDecidesWhich
BuildKiChatStarts` does the same one level down: ROCm selected over an installed Vulkan
build is not installed until a ROCm build is there, and then the ROCm build is the one named,
started and marked running. The builds sit side by side in one runtime folder and the
cleanup list treats each on its own, so switching back and forth does not have to
re-download.

**One file can run a different family than the rest, and a ternary file forces its source.**
`ManagedModel.Runtime` keeps one family per GGUF path, the same shape as `Experts` and `MTP`
and for the same reason: the chat's picker moves only `ModelPath`, so a family chosen for
Qwen4 must not follow the next file started on that entry. Resolution is one function
parameterised by the pair — the recorded build when it belongs to that source and family,
otherwise the newest installed build of it (`Installer.Find`) — so `managedLauncherFor`
answers for a pin and `managedLauncher` is the same call with the pair Settings names. The
source is deliberately *not* part of the pin: a file whose tensor table carries `PQ2_0` or
`PTQ1_0` forces PrismML (`GGUFInfo.Ternary`, read where the probe already walks the table for
MTP), because mainline refuses those types outright, and every other file uses the source in
Settings. A pinned pair that is not installed is a refusal naming it, and the download beside
it (`InstallManagedModelBuild`) adopts the build only while the pair is still the default when
the download finishes (`adoptInstalledPair`, asked through `adoptIfStillDefault`): a file with
no pin and no installed build is asking for the picker's own download, so the recorded tag and
the update comparison have to see it, while a pin (or a ternary file's forced source) is one
file's runtime, and recording that would move every other model onto the family that file
asked for. The question is asked at the end and not when the button was pressed, because the
archive takes minutes: a default the user moved to another family meanwhile is their choice,
and the build that was requested under the old one must not overwrite it. A family the source does not publish (OpenVINO under the fork,
ROCm on macOS) is a different sentence from a missing download. A custom `BinaryPath` answers
only files that pin no family and that the fork does not have to load: one binary cannot be two
families, and a path nobody here installed cannot be known to carry the fork's kernels — so a
ternary file starts the fork's build even with a custom launcher configured. The status row
names the build a start would really run. That row also carries its own build's device reading
(`devices`, `devicesMissingLibs`, `deviceFreeBytes`), because the status-level list describes
the default launcher: a Vulkan-pinned file under a CPU default has a card the header never
mentions, and the free-memory warning, the expert suggestion and the start's over-commit guard
all read the row's answer rather than the header's. The probe is `devicesFor`, cached by
launcher path, so the header and a row that run the same build share one `--list-devices`
reading and a poll asks each distinct build at most once. The cleanup list keeps every build a configured file would
start, not only the default one, and a pinned build's update is the same "install that family
again", since the panel's update reading still compares the default pair.
*Measured in `runtime_pin_test.go`: a pinned file starts the pinned build while the default one
stays installed, its row reports that build's devices and the start is refused when the card it
sees cannot hold the model, a missing pin is refused by name, a ternary file starts the fork
with no pin and leaves the default untouched, one press on the cleanup keeps the build a pin
runs, `recordInstall` for a pin writes nothing global, and an install requested against a
default that changed while it downloaded leaves the new default alone.*

### 3.10 Where the GGUF comes from

**LM Studio's models folder is not where you think it is.** `~/.lmstudio/models` exists on
this machine and is **empty**, while `~/.lmstudio/settings.json` has `downloadsFolder`
pointing at `/mnt/<uuid>/lmstudio`, which holds six chat models —
`publisher/model/file.gguf`, two or three levels deep, each model's `mmproj-*.gguf`
projectors beside it.

So the folder to offer first is the one LM Studio's own setting names, not the first
candidate that exists. `LMStudioFolders`
([internal/runtime/discover.go:80](../internal/runtime/discover.go#L80)) returns them in order
and `ScanModelFolder` ([internal/runtime/discover.go:155](../internal/runtime/discover.go#L155))
reads one; the whole thing is unit-tested against temporary homes.

**And one remembered folder is not enough to make the choice cheap.** A user with LM Studio's
downloads on one drive and a library of their own on another — the ternary models the fork
exists for, say — had to walk the folder dialog again to get back to the first one, so the row
keeps the folders it was pointed at instead: `modelDirs` in the settings blob, most recently
picked first, drawn as one chip per folder, with the folder in use always one of them (it is
added at the head when a list arrives without it, which is what a blob written before the list
existed carries). `NormaliseModelDirs`
([internal/config/config.go:641](../internal/config/config.go#L641)) trims, drops duplicates and
bounds the list at eight, and is run both on load and in `SaveSettings` — a path typed straight
into the text box never went through the picker, and the store the row reads back has to
carry it. `ModelFolders` ([api.go:1140](../api.go#L1140)) then answers with those folders first
and LM Studio's after, one entry per path, and a fourth place models can come from is now
reachable in one click rather than a dialog.

Two smaller consequences of the same shape:

- **An empty field falls back to the remembered library**, not to LM Studio's directory
  (`defaultModelDir`, [api.go:1210](../api.go#L1210)): the panel's placeholder names that same
  folder, so scanning somewhere else would list one library under another one's path.
- **A folder can be forgotten**, and forgetting means the *list*, not the disk. The chips are
  drawn from the draft's list rather than from the backend's answer — a chip re-derived from
  the store's copy came straight back the moment it was clicked away, which reads as the
  button not working — while the place it came from, LM Studio's own folders, is detected
  rather than stored and so has no chip to remove.

**And the listing marks the file that is *in use*, not merely the one that is on disk.** A row
carries an `in use` badge — `loading` while the model is still coming in — when the running
`llama-server` was started with that file. The path is the one the supervisor keeps in
`rt.Status.Model`, and it crosses the bridge as `ManagedStatus.LoadedModel`
([api.go:302](../api.go#L302)), filled only while that server is running or starting.

It is deliberately **not** `ModelPath`, and the difference is the reason the field exists: a
save does not restart anything — the rule `PLAN.md` states as *Saving a model does not start
it* — so picking another model moves the stored path while the process keeps serving the file
it loaded, and the two differ until a start. A listing that marked the selection as loaded would
claim a switch that has not happened, which is why the row names the model the server *still*
serves once the two part ways.
`TestTheRowNamesTheFileTheRunningServerLoaded` ([loaded_model_test.go](../loaded_model_test.go))
drives a real managed start to pin all three states: nothing while idle, the started file while
running, and that file still after a re-pick — then stops the server, because the supervisor
keeps the model in its status once the process is gone and the state is what the field is
gated on.

A server nobody here started is not covered: an entry pointing at a `llama-server` the user
runs themselves has no supervisor, so no loaded model is reported for it. The provider's own
`/props` reading (§2) is what describes that case, and it is a different question — it is about
the backend's listing, not about a file in the folder row.

### 3.11 Starting a model from the chat

**A stopped managed server answers with nothing.** That is not a fault — `/v1/models` of a
process that is not running is empty — but it had a consequence the chat had no answer for:
the model picker lists what the backends report, so with no server up the row is simply
absent, and the only way to a local model was Settings → Backends, naming the file there,
waiting out the load, and coming back to pick the model. Three screens for one intention, in
the panel whose whole job is picking a model.

The picker carries that intention itself now, as a collapsed section at the head of its list
(`LocalModelStart`, [frontend/src/components/ModelSwitcher.tsx:908](../frontend/src/components/ModelSwitcher.tsx#L908)):
the entry KiChat runs (`kind == "llamacpp"`, the one kind whose server this app starts and
stops), the folder it would read — `ScanModelFolder("")`, so the same folder §3.10 describes,
loaded when the section is opened rather than when the panel is — and, on a click, the GGUFs
in it with their sizes. KiChat's own model folder is read beside it when that folder exists,
because it is where the store downloads to ([STORE.md §3](STORE.md)); the files from both
are one list, and the store's folder is named on its own line only when it contributed rows.
The state rides in the header while a load runs, because a load is
minutes long and a header that said nothing would read as a click that did nothing.

**The two clicks are not the same click.** A file that is not loaded goes through
`StartManagedModelWith` ([api.go:1303](../api.go#L1303)): the stored entry with another
`modelPath` and never a fresh entry, so a context size, a KV cache type or an offload choice
made in Settings survives a pick in the chat. The chat is then re-pointed at it **after** the
server reports `running` — a switch made while the weights are still coming in fails the next
request — and through the same path a click on a model in the list takes, including the
"next message only" checkbox, which is a choice the user already made about how a switch is
to be applied. A file that *is* already loaded is a selection, not a start: `Server.Start`
calls `Stop()` first (§3.5), so starting the file in memory would be minutes of loading for
the file the server is already serving. Measured in the harness: clicking the loaded row
called no start binding at all and the port stayed what it was.

**The start writes the entry, and that is the point.** Starting a file without storing it
would leave the chat on a model the panel does not name and the next launch on another one,
so a pick is a selection with a side effect: the entry KiChat would start at launch becomes
the file that was picked. `enabled` is left as it is — which is why a first pick from the
chat, an entry that does not exist yet, sends the panel's own defaults with `enabled: false`
(`defaultManagedModel`, [frontend/src/lib/api.ts:151](../frontend/src/lib/api.ts#L151)) and so
starts the model *now* without promising to start it on every launch. That switch stays a
Settings decision, and the entry's row there shows it.

The write is the reason a start from the chat re-reads the settings rather than only the
model list (`refreshSettings`, once when the file is stored and once when the server comes
up): the Settings panel renders the store's copy of the blob, and its Save writes that copy
back, so a stale one would put the previous file — and the previous server address, which
`onManagedState` rewrites on every start — back over what the pick had stored. Measured in
the harness: after starting Qwen3.8 from the picker, the panel's **Selected model** row names
that file, with `in use` on its row in the folder listing.

**The window is checked exactly as a click checks it** — the same `GetBudget` comparison the
picker makes — with one difference: a start that fits commits at once, because the user has
already named the file, while one that does not stops at the `Switch and compact` panel with
the numbers in front of it rather than failing on the next request.

A refusal is reported where it happened: the section keeps the backend's own message under
the list, and the rows come back enabled, so the file is one click away. Nothing is stored
by a start that failed, because a stored path that is not there fails every later start
too — including the automatic one at launch. `TestStartingFromThePickerNamesTheFileWithoutEnablingIt`,
`TestASecondPickRestartsOntoTheOtherFile` and `TestOnlyTheEntryKiChatRunsCanBeStartedThisWay`
([start_with_model_test.go](../start_with_model_test.go)) pin the three
that matter: the file is stored and `enabled` is not touched, a second pick restarts onto the
other file rather than storing a path the process is not serving, and an entry KiChat only
talks to — LM Studio — is refused with its name in the message rather than silently started.

**And the same section gives the memory back.** A managed server holds the whole file in
memory, and the panel whose click put it there is where releasing that belongs: the state
line at the top of the expanded section carries the state word, the file the process is
serving, and a **Stop** — `StopManagedModel` ([api.go:1358](../api.go#L1358)), the binding
Settings' own Stop button calls, so there is no second way to end a process. It is offered
whenever the state is not `stopped`, which is what makes it the way out of a load begun by
mistake as well: an abort is the same stop, and a 27B file takes minutes to come in.

**A stop writes nothing.** The entry keeps its file and its `enabled` flag, which is what
makes a stopped model one click from running again; `enabled` stays a Settings decision
about the next launch, and stopping a model is not that decision. What changes is the state
line's own reading: the mark, the port and the address go with the process, and the
"in use" badge in the file list goes with them. `TestStoppingFromThePickerKeepsTheEntryStartable`
([stop_model_test.go](../stop_model_test.go)) drives a real picker start and then a stop on the
stand-in launcher: the entry still names the file with `enabled` untouched, the loaded model
and the port are gone, a second stop answers nil — the stale reading a button can be offered
on — and the panel's own start works on what survived.
`TestStoppingSomethingThatIsNotRunningIsNotAnError` covers the never-started entry and an
unknown backend id, both of which have to answer without an error and without touching
anything.

The chat does not move. The conversation keeps naming the model it was using and its dot
reads as *not loaded*, exactly as after a stop in Settings — the stop is about the server's
memory, not about which model the chat is set to.

**The section polls while anything is loading, not only while its own click is.** The state
line is drawn from `GetRuntimeStatus`, and a load started in Settings — or one whose panel
was closed and opened again — reaches `running` in the picker rather than freezing at the
reading it opened with. Measured in the harness: a click on a file puts `loading …` on the
row and in the header within 300 ms, **Stop** beside them; pressing it mid-load leaves the
fixture `stopped` with every row enabled again, which is the pending ready timer being
cancelled the way a killed process cancels it.
### 3.12 A vision model is two files, and the app pairs them

**A multimodal GGUF is only half a model.** The vision tower lives in a separate `mmproj`
file, and `llama-server` started without it has nothing to hand an image to. It does not
answer text-only — it **refuses the turn**:

```
HTTP 500 {"error":{"code":500,"message":"image input is not supported - hint: if this is
unexpected, you may need to provide the mmproj","type":"server_error"}}
```

Measured on this machine's own Qwen3-VL-8B through the app's supervisor (the `Q4_K_M` weights
with the `F16` projector beside them), same build, same 64×64 PNG, one flag apart — first by
hand on `prism-b10777-e3de715-rocm-7.2`, and since then by
[`TestLiveProjectorIsWhatMakesAVisionModelSee`](../projector_live_test.go), which re-runs the whole
table on demand:

| start | `/props` `modalities` | image request |
| --- | --- | --- |
| without `--mmproj` | `{"vision": false, "video": false, "audio": false}` | **500**, the body above |
| with `--mmproj …F16.gguf` | `{"vision": true, "video": true, "audio": false}` | **200** |

So the app resolves it itself, at every start, and passes `--mmproj` just before the user's own
arguments. `ManagedModel.MMProj` is the override: empty means "whatever sits beside the model",
which is where every download puts the pair, and a path pins it to that file instead — the two
halves are not always downloaded together. A named file that is not there is refused **before**
the model loads, because llama.cpp would otherwise read five gigabytes of weights first and only
then fail to open the projector. A path that is there but is a *folder* is refused with that
word instead, because "not there" about a directory sends the reader looking for a file they can
see. A detected file is never written back into the settings: an empty field has to keep meaning
"the one beside the model" or a replaced quant would need the field cleared by hand.

**A shard on another disk is named, the rest are found.** `--shard <path>` (an alias of
`--ple`, PR #31185, from the release that added Qwen4) adds a file from outside the model's
folder to a split set. llama.cpp already loads the siblings it finds beside `-m`, so the app
passes no `--shard` at all for a set installed whole; it passes one per file that is not
there, which is how Qwen4's 11.5 GB engram table can live on a faster disk while the weights
stay in the models folder (STORE §13.1). `Runtime.EngramDir` is where the store installs the
lazy shard when it is set — empty means beside the model, and the path the start names is the
same repository layout under that folder. `ScanModelFolder` resolves that same second root,
so the model is still in the list while its table lives there. The flag goes just before the
user's own arguments, like every other one, so a typed `--shard` still wins; paths may be on
different drives.

The start also keeps the table itself out of VRAM: `LazyTableSize` reads the set's last
shard and, when it carries a `per_layer_token_embd` tensor, the command line gets
`-ot per_layer_token_embd=CPU`. Without it llama.cpp places the table like the weights, and
that is the arithmetic `STORE.md` §13.1 tells for a card sized around the pinned set: a start
asking for more memory than exists, which on ROCm stalls the desktop instead of failing. A
typed `-ot` for the same tensor wins over the built-in one.

Before a managed start the app also checks the card itself. `rt.CardBytes` counts the set's
shards, the projector and any DFlash drafter — adding the table only when this start leaves
it on the card — and
`hub.KVReserve` adds the context window the store's placement keeps beside the weights; a
start whose every layer is pinned to the device is refused with both figures when that sum
exceeds the free memory, because the ROCm driver answers an oversized request by spilling
into system memory and stalling the desktop instead of failing. The fitting mode is not
refused: there the rest of the model belongs in RAM, and a slow start is not a broken one. A
machine that reported no device, or a failed reading, is not refused either.

The folder is read, not guessed, and `MatchProjector`
([internal/runtime/discover.go:327](../internal/runtime/discover.go#L327)) answers `""` rather than
picking:

| folder | answer, and why |
| --- | --- |
| one projector, any name (`mmproj.gguf`) | it — position alone is unambiguous |
| several, one named for this model | that one: the model's own file name tokens decide, which is how a 4B sibling's projector in the same folder is passed over |
| two quants of one projector (`F16` and `BF16`) | **none** — a tie, and two quants of one file are the user's choice |
| a projector named for another model | **none**: a name that is not contained in the model's own name is that model's, and a vision tower that does not fit what it is loaded with is worse than none |
| nothing | **none**, which is what the panel warns about: this model cannot read an image |

`mmproj`, `f16`, `bf16`, `q4`/`iq4`-style tokens are dropped before two names are compared, so
the `Q4_K_M` weights and the `F16` projector of one model still look like the same model. Case
is folded away before that, and the extension is stripped: the two halves are not always
published by the same hand (`.GGUF` on one upload, `.gguf` on the other), and an extension that
survived into the tokens would be a token the other name does not have — the containment rule
would then reject the model's own projector. Only a *folder* is read: a bare file name resolves
against the process's working directory, wherever the app was started from, and has nothing to do
with where the model is, so a path with no folder is answered with nothing rather than looked up.

**The consequence upstream of this: the model reports itself as text-only, and the app believed
it.** `/props` `modalities.vision` is read by the provider
([internal/llm/llamacpp.go:294](../internal/llm/llamacpp.go#L294)), so a projector-less start is
listed as an `llm` with no `vision` capability — while the chat context attaches an image to a
turn regardless of capability
([internal/chat/context.go:255](../internal/chat/context.go#L255)), with only the ingest warning
as notice. That combination is how the 500 above reaches the transcript as the server's own
words instead of a sentence from the app.

### 3.13 A limitation, not a bug

**A managed server has no API key and allows all origins**, which its own log points out. It
binds to `127.0.0.1` only, so this is a local-origin exposure rather than a network one; it is
recorded as a limitation in `PLAN.md` §8.

### 3.14 The libraries the archive does not carry

The GPU archives ship the GPU code and not the vendor runtime, so which build runs is decided
by what the machine already has on disk. The README keeps the picker and the measured offload;
the prerequisites live here.

**CUDA: the runtime bundle, the driver floor, and why the build is not self-contained.**
The published CUDA build does **not** carry its runtime. Its `libggml-cuda.so` links
`libcudart.so.13`, `libcublas.so.13` and the driver's own `libcuda.so.1`; unpacked on its own,
`ldd libggml-cuda.so` answers `libcudart.so.13 => not found` on all of them (measured on b11538
and b11541: 152.8 MB, 62 entries, exactly one of them CUDA-named).

llama.cpp *does* publish the runtime separately, and KiChat fetches it in the same step under
one progress bar: 440.2 MB for CUDA 13.4, 594.4 MB for 12.8, against 152.8 MB and 172.0 MB for
the builds themselves. It is unpacked **beside** the launcher, because that `$ORIGIN` runpath is
the only place the build looks. A CUDA install is therefore **593 MB fetched by the app itself**,
and it is skipped when the machine already has a CUDA toolkit (`libcudart.so.<major>` and
`libcublas.so.<major>` in the loader's index).

The driver is the part no archive carries, and its version picks the build:

| CUDA | oldest driver |
| --- | --- |
| 13.x | 580 |
| 12.x | 525 |
| 11.x | 450 |

A release publishes several suites at once, and KiChat takes the newest one this machine can
run, reading the driver version from `/proc/driver/nvidia/version`. A 570 driver therefore gets
12.8 rather than a 13.4 build that would find no device and run the model on the CPU. A machine
with no driver at all is refused before the download starts, and told that the driver is what is
missing.

**ROCm: the version has to line up, and AMD's repo has to outrank Ubuntu's.**
The ROCm build has the same hole and no runtime bundle to fill it. Its `libggml-hip.so` links
`libamdhip64`, `libhipblas` and `librocblas`, and those come from the system.

**The versions have to line up.** Ubuntu 24.04 (noble, and Mint 22 on top of it) ships ROCm 5.7
— `libamdhip64.so.5` — while the published assets ask for `libamdhip64.so.7`,
`libhipblas.so.3` and `librocblas.so.5`. Those come from ROCm 7.x, so any 7.x or newer
user-space runs the `rocm-10.0` build. KiChat checks before it downloads anything: with no
matching HIP runtime it refuses the 245 MB build and names both versions instead of handing you
a model that silently runs on the CPU.

```sh
sudo mkdir -p /etc/apt/keyrings
curl -fsSL https://repo.radeon.com/rocm/rocm.gpg.key \
  | sudo gpg --dearmor -o /etc/apt/keyrings/rocm.gpg
echo "deb [arch=amd64 signed-by=/etc/apt/keyrings/rocm.gpg] https://repo.radeon.com/rocm/apt/7.2.4 noble main" \
  | sudo tee /etc/apt/sources.list.d/rocm.list
sudo apt-get update
sudo apt-get install -y --no-install-recommends rocm-hip-runtime hipblas rocblas
```

That is 17 packages — measured at **3.1 GB to download and 7.5 GB unpacked**, most of it
`rocm-llvm`, `comgr` and `rocblas`, and user-space only. The `amdgpu` module, `/dev/kfd` and
`/dev/dri/renderD128` are the kernel's and are already there; your user still has to be in the
`render` group (usually `video` too) to open them.

**AMD's repository has to outrank Ubuntu's.** Ubuntu also packages `rocminfo` at `5.7.1`, a
version that sorts *above* AMD's `1.0.0.70204`, so without a pin apt keeps Ubuntu's copy and the
two stacks mix. AMD's own installer writes the same pin:

```sh
printf 'Package: *\nPin: origin repo.radeon.com\nPin-Priority: 600\n' \
  | sudo tee /etc/apt/preferences.d/rocm-pin-600
```

Then check it, on the machine and in the app:

```sh
rocminfo | grep -E "Marketing Name|gfx11"   # -> AMD Radeon RX 7900 XT / gfx1100
```

The GPU has to be one that ROCm version supports (`gfx1100` is the 7900 XT). Restart KiChat or
press Save / the refresh arrow in Settings → Backends — a running instance caches its device
probe per binary path — then start the model.

AMD's packages unpack into `/opt/rocm-<version>/lib` and register nothing with the loader, so
KiChat resolves the directory itself (`ROCM_PATH`, then `/opt/rocm`, then the versioned trees,
newest first) and starts `llama-server` with it on `LD_LIBRARY_PATH`. The device, library and
version probes get the same environment, so the panel describes the build's situation rather than
the app's.

**If the panel still says it found no device**, it also names what the build cannot resolve
(`libamdhip64.so.7, libhipblas.so.3, …`): those sonames did not arrive, so the install above did
not land or the pin was skipped. Otherwise use **Vulkan** instead — it needs no ROCm and runs on
every card RADV supports.

---

## 4. Ternary models on the GPU (measured)

**The ternary kernels are in the fork's GPU backends, not only its CPU one.** That is what
makes offload worth anything for a ternary model — a backend without them would move the
layers but not the maths. Measured on the extracted `prism-b10770-6684606` archives:

| backend | kernel evidence |
| --- | --- |
| Vulkan (`libggml-vulkan.so`, 58 MB) | `dequant_pq2_0`, `matmul_pq2_0_f32_fp32_data`, `block_pq2_0_packed16`, `mul_mat_vec_id_ptq1_0_q8_1_f32_subgroup`, `get_rows_ptq1_0` — shader and kernel entry points, i.e. compiled kernels rather than a type name in a registry |
| CUDA 13.3 (`libggml-cuda.so`) | 100 × `pq2_0`, 259 × `ptq1_0`, 2 × `PQ2_0` |
| ROCm 7.2 (`libggml-hip.so`) | 1718 × `pq2_0`, 7178 × `ptq1_0` |

Note the **case**: the *type names* are uppercase (`PQ2_0`) and appear in the CPU objects and
in CUDA, while the Vulkan shaders and the HIP kernels name themselves lowercase — a grep for
the uppercase spelling alone would report the Vulkan build as missing them.

**And a ternary model on the GPU was measured, where the CPU comparison is the point.**
`Ternary-Bonsai-2-27B-PQ2_0.gguf` (6.71 GB, in the LM Studio folder's `prism-ml/` directory,
whose `Ternary-Bonsai-2-27B-mmproj-BF16.gguf` the scanner skips) loaded through the app's own
supervisor on the fork's `prism-b10770-6684606` builds, with `Offload: all` and the trace
level the app sets:

| build | placement | ready | speed | free memory |
| --- | --- | --- | --- | --- |
| Vulkan | 65/65 layers on `Vulkan0` | 4 s | **53.3 tok/s** | 11,087 MiB |
| ROCm 7.2 | 65/65 on `ROCm0` | 2 s | **57.0 tok/s** | 12,580 MiB |
| Vulkan, `--gpu-layers 0` (the app's `off` mode) | `0/65 on Vulkan0` | — | **4.6 tok/s** | — |

`/props` answered `n_ctx=4096` with an 8,952-character template, the answer was coherent and
the server reported `system_fingerprint: b10770-6684606ac`. That gap is what proves the
ternary kernels run *on the device*: a backend that had them only for the CPU would move the
layers and still produce the 4.6 tok/s number. The reading arrives the way a managed start
reports it in the panel — `On Vulkan0: 65 of 65 layers on the GPU`.

---

## 5. Where the code is

| file | symbol | what it does |
| --- | --- | --- |
| [internal/llm/llamacpp.go:63](../internal/llm/llamacpp.go#L63) | `LlamaCppDefaultBaseURL` | `http://127.0.0.1:9931`, and why not 8080 |
| [internal/llm/llamacpp.go:67](../internal/llm/llamacpp.go#L67) | `newLlamaCppProvider` | the two chat paths, `/v1/models`, `/props`, `flavourLlamaCpp` |
| [internal/llm/llamacpp.go:121](../internal/llm/llamacpp.go#L121) | `llamaCppProps` | the part of `/props` the app acts on, caps as a map |
| [internal/llm/llamacpp.go:182](../internal/llm/llamacpp.go#L182) | `fromLlamaCppEntry` | entry → `ModelInfo`, with `n_ctx_train` as the ceiling only |
| [internal/llm/llamacpp.go:237](../internal/llm/llamacpp.go#L237) | `enrichLlamaCpp` | folds `/props` in; direct server vs router |
| [internal/llm/llamacpp.go:310](../internal/llm/llamacpp.go#L310) | `llamaCppLoadedIndex` | which row a `/props` reading belongs to |
| [internal/llm/llamacpp.go:346](../internal/llm/llamacpp.go#L346) | `propsFor` | caches the reading; 404 remembered, other failures not |
| [internal/llm/llamacpp.go:390](../internal/llm/llamacpp.go#L390) | `llamaCppTemplateTogglesThinking` | the guard on sending `chat_template_kwargs` |
| [internal/runtime/distribution.go:71](../internal/runtime/distribution.go#L71) | `Distributions` | the two sources |
| [internal/runtime/distribution.go:147](../internal/runtime/distribution.go#L147) | `PublishedAccelerators` | the source's own answer per platform |
| [internal/runtime/distribution.go:167](../internal/runtime/distribution.go#L167) | `AssetName` | tag + platform + family → the archive |
| [internal/runtime/distribution.go:250](../internal/runtime/distribution.go#L250) | `TagOfDir` | the whole tag shape, from the right |
| [internal/runtime/install.go:150](../internal/runtime/install.go#L150) | `NewInstaller` | owns the runtime directory |
| [internal/runtime/install.go:642](../internal/runtime/install.go#L642) | `Installer.Install` | download, verify, extract, flatten, move into place |
| [internal/runtime/install.go:1128](../internal/runtime/install.go#L1128) | `entryPath` | tar entries; the fork's `./` root entry |
| [internal/runtime/builds.go:47](../internal/runtime/builds.go#L47) | `Installer.Builds` | the cleanup list, with sizes |
| [internal/runtime/builds.go:118](../internal/runtime/builds.go#L118) | `RemoveBuild` | refuses a non-build |
| [internal/runtime/supervise.go:149](../internal/runtime/supervise.go#L149) | `NewServer` | one supervisor per managed model |
| [internal/runtime/supervise.go:195](../internal/runtime/supervise.go#L195) | `Server.Start` | free port, `-lv 4`, readiness |
| [internal/runtime/supervise.go:375](../internal/runtime/supervise.go#L375) | `Server.Stop` | |
| [internal/runtime/supervise.go:471](../internal/runtime/supervise.go#L471) | `Server.Binary` | which launcher started it |
| [internal/runtime/gpu.go:407](../internal/runtime/gpu.go#L407) | `serverEnv` | the ROCm library path |
| [internal/runtime/libs.go:69](../internal/runtime/libs.go#L69) | `MissingLibraries` | the loader's answer for a build directory |
| [internal/runtime/discover.go:80](../internal/runtime/discover.go#L80) | `LMStudioFolders` | which folder to offer first |
| [internal/runtime/discover.go:155](../internal/runtime/discover.go#L155) | `ScanModelFolder` | the `.gguf` files in one |
| [internal/config/config.go:641](../internal/config/config.go#L641) | `NormaliseModelDirs` | the folders the row remembers: trimmed, deduped, bounded, and holding the folder in use |
| [api.go:1140](../api.go#L1140) | `ModelFolders` | the remembered folders first, then LM Studio's, one entry per path |
| [api.go:302](../api.go#L302) | `ManagedStatus.LoadedModel` | the file the running server was started with; empty unless one is running |
| [api.go:1210](../api.go#L1210) | `defaultModelDir` | which folder an empty field means |
| [api.go:1303](../api.go#L1303) | `StartManagedModelWith` | the chat picker's start: the stored entry with another file, checked, then started |
| [internal/runtime/discover.go:283](../internal/runtime/discover.go#L283) | `ProjectorsBeside` | the projector GGUFs sitting in the model's own folder |
| [internal/runtime/discover.go:327](../internal/runtime/discover.go#L327) | `MatchProjector` | which of them belongs to that model, or none when the folder does not answer |
| [app.go:350](../app.go#L350) | `managedProjector` | the typed projector, else the detected one; a typed file that is gone — or that is a folder — refuses the start |
| [internal/runtime/version.go:26](../internal/runtime/version.go#L26) | `BinaryVersion` | `--version`, with a deadline and `WaitDelay` |
| [api.go:473](../api.go#L473) | `CheckLlamaRuntimeUpdate` | one request, cached |
| [api.go:820](../api.go#L820) | `GetRuntimeStatus` | reports the cached copy; clears before start |

---

## 6. How this is verified

### Offline

The package's tests build their own archives and serve them from an `httptest` server, so
**no check downloads anything**: `install.go`, `builds.go`, `distribution.go`,
`offload.go`, `gpu.go`, `libs.go`, `discover.go` and `version.go` each have a test beside
them, and the root package's `accelerator_test.go` holds the family and source lists in
step across the settings package, the runtime package and the three dictionaries.

### Live

```
KICHAT_LIVE=1 go test ./internal/runtime/ -run TestLivePrism -v
#   optional: KICHAT_PRISM_MODEL=<path.gguf>, otherwise the smallest model in
#   the LM Studio folders; skips if there is none. Loads a real model: minutes.
```

`TestLivePrismForkRunsAModel` exercises the fork as a runtime rather than a table of names:
its release list, its tag scheme (`TagOfDir` round-trip, and that the tag is not offered as
an update over itself), its archive — whose `./` root entry aborted the install on the
test's first run — its ternary kernels (`PQ2_0`/`PTQ1_0` in the shared objects), then a real
GGUF loaded on its `llama-server` with `/props`, a real turn and a `system_fingerprint`
naming the release.

Measured: install **1 s**, model ready in **2 s** on this machine, `/props` `n_ctx=4096`, a
7,828-character chat template, and `--version` answering
`0.2.0-dev (build 10770, commit 6684606ac)` — the running server naming the release it was
built from. The same model that answers in 24 tokens of `reasoning_content` with an empty
`content` is why the turn accepts either field, the same trap DEEPSEEK.md §4 documents.
Everything it downloads is 17 MB and loadable in seconds, which is why this is cheap enough
to keep.

**A managed chat was measured, not assumed.** `LFM2.5-1.2B-Instruct-Q8_0.gguf` (1.25 GB,
from the folder above) started under `b11535`, `/health` went 200, the provider listed it as
`loaded` with a 4,096-token window, and a real turn came back in **5.4 s** with
`prompt=33 completion=26` and llama.cpp's own timings (**6.2 tok/s**, ttft 1366 ms,
`source llamacpp`). Models llama.cpp cannot load at all are a different matter: the bundled
`nomic-embed-text-v1.5` starts and answers `/health` but refuses `/v1/chat/completions` with
"the current context does not support logits computation".

**The projector's two rows are a test, not a memory.**

```
KICHAT_LIVE=1 KICHAT_VISION_MODEL=~/…/Qwen3-VL-8B-Instruct-Q4_K_M.gguf \
    go test ./ -run TestLiveProjectorIsWhatMakesAVisionModelSee -v
```

It starts *both* rows of the table in §3.12 through the app's own supervisor — the app pairs
the file beside the model for the first, and an otherwise empty folder holding a symlink to the
same weights gives the second — and asserts the four things that make the feature real:
`--mmproj` in the running process's argument list, `/props` reporting a vision modality, the
image turn answered, and the app's own `ListModels` offering the model with the `vision`
capability. On this machine (`b11620-21a19cd3b`, ROCm, `OffloadAuto`) both loads took **2 s**
(4.7 GB of weights, 37/37 layers on `ROCm0`), `/props` read
`{vision: true, video: true, audio: false}` with the projector against `{vision: false, …}`
without it, and a 64×64 PNG came back **HTTP 200 in 155 ms** with the model answering
`gradient` — against **500 in 2 ms** without the file. That is `image input is not supported`
as the server's own words, the one failure this feature exists to prevent.

### A test can start a server without llama.cpp installed

The root package's `TestMain` re-executes the test binary as a stand-in launcher when
`KICHAT_TEST_FAKE_LLAMA_SERVER=1` is in its environment: the script the tests write exports
that variable plus the build number, and the child then answers `/health` 200, `--version`
(`0.6.0-dev (build 11535, commit deadbeef0)`, the build its directory is named after) and
`--list-devices`, and exits by itself after a minute so a test that dies without stopping it
cannot leave a listener behind.

That is what makes the guard that refuses to delete the build a *running* server was started
from testable: the process and the readiness poll are real, and no python, netcat or
downloaded archive is needed. Nothing takes that path unless the variable is set, and a test
that skips on Windows (the launcher is a shell script) is the only user of it.

The same stand-in is what lets the picker's start
([start_with_model_test.go](../start_with_model_test.go)) and the loaded mark
([loaded_model_test.go](../loaded_model_test.go)) be asserted on a server that is really running
rather than on a stub: the file is written to a temporary directory, the start goes through
`Server.Start`, and what is checked is the *status* — the stored path, `enabled` untouched, the
`LoadedModel` of a running entry, the second pick that replaces it, and the refusal of an entry
KiChat only talks to.

### The harness fixtures

The mock-bridge harness (`AGENTS.md` explains what it is) carries the runtime's states as
query flags. **All of them install a launcher first, so the rows that depend on one are
actually there:**

| flag | what it renders |
| --- | --- |
| `?update=available` | a newer build published than the one on disk |
| `?update=error` | a lookup that could not be made — a rate limit |
| `?update=stale` | a reading taken for another family, which the panel must not show as an answer about the installed one |
| `?devices=` / `?fit=` with no flag | an installed build that is current |
| `?dist=prism` | the fork as the installed source: the build on disk is named `prism-b10770-6684606-cpu`, the tag column prints that whole tag rather than `prism`, the family list drops OpenVINO (the fork publishes five of upstream's six), and the update row is about `prism-…` releases. Without the flag the fixture is upstream. |
| `?offload=cpu` | a `--gpu-layers 0` start: the same placement sentence, about the CPU |
| `?devices=none` | a CPU-only build — every layer reported offloaded with **no device named**, which the panel must not present as a GPU |
| `?mmproj=auto` (the `?fit=` default) | the projector LM Studio downloaded beside the model, paired without being asked: the field is empty and its placeholder plus the row under it name `mmproj-Ministral-3-3B-Instruct-2512-F16` as what makes the model able to see |
| `?mmproj=typed` | a projector the user pointed at somewhere else: the path is in the field and the row says it is loaded rather than found |
| `?mmproj=none` | a multimodal GGUF with no projector beside it — the only state where the row warns, since this model answers every image with the 500 above |
| `?builds=old` | the cleanup list: a build an update replaced (31.8 MB) beside the staging directory of an interrupted download (612 MB, marked incomplete) and the build in use, which carries no remove button. Pressing `Update now` under `?update=available` produces the same shape on its own, because the mock's install leaves the replaced build in the list the way the real runtime directory does. |

The three placement shapes need the model started first: a stopped server reports no
placement, the way the real row clears it.

The model-folder row has no flag of its own, because it has no second state worth a flag:
the fixture is pointed at LM Studio's downloads **and remembers one library of its own**, so
the row opens with two custom chips beside LM Studio's two, and the folder picker answers with
a third path (`/media/usb/models`) that holds models — a pick that landed on a folder already
in the row would neither add a chip nor scan anything. `ModelFolders` in the mock is computed
from `settings.runtime.modelDirs` the way the backend computes it from the blob, so picking,
forgetting and saving all move the chips rather than only the draft.

The file whose header will not parse is in the folder every time: `…/Gemma-3-4B-Q4_K_M.gguf`
answers `InspectManagedModel` with an error and is absent from `InspectManagedModels`, the two
shapes `ProbeGGUF`'s callers produce. It is the expert controls' state without a reading —
selecting it keeps the row (silence is not evidence of a dense model) at `automatic` and 0, with
neither the suggested count nor the button that applies it, and the listing shows it without a
MoE badge. A probe failure is caught rather than reported, so nothing about the file appears in
the UI.

Beside the two plain quantisations of Qwen3.6-35B-A3B sits one converted with its MTP heads,
`…/Qwen3.6-35B-A3B-MTP-Q4_K_M.gguf`, and the mock answers its header with one `nextn_predict_layers`
and a suggested 2 draft tokens. That is what makes both halves visible at once: the list's `MTP`
badge and the panel's row appear on that file alone, and the two files without the heads show
neither — the row and the badge are readings of the header, not of the name they happen to share.

The loaded mark needs one flag and one click: `?fit=fits` installs a build and selects the
Ministral file, and pressing **Start** then loads it — so the listing carries the mark while
the row is `starting` and again once it is `running`. Clicking another file in the listing
produces the state the mark exists for, since a pick does not restart anything: the checkmark
and the header move to the new file, the mark stays on the loaded one, and the line under the
state badge names it.

The chat's picker is a second screen over the same two states, and `?fit=fits` is the flag for
it as well: the local section at the head of the picker lists the three GGUFs of the folder in
use, a click puts `loading …` on the row and the state in the section header, and once the mock
finishes its 800 ms start the file carries `in use` — while the panel closes, the chat's own
button moves to that file, and the Settings row's **Selected model** names it (the app re-reads
the settings the start wrote, so a Save there cannot put the old file back). Reopening the
panel shows the state in the collapsed header (`running`) and, expanded, the state line with
its **Stop**: pressing it clears the badge, the state line and the `in use` mark, leaves the
entry naming the file, and drops the catalogue row the running server had — while the chat's
own button keeps naming the model, without a window number. Pressing **Stop** while the
fixture's 800 ms load is still running is the abort path: the mock cancels the pending ready
timer the way a killed process does (`cancelManagedStart`), because a fixture that let it fire
would report a server coming up a second after it was stopped, which is a state the backend
cannot produce. The mock also writes the backend's address only on the way up, matching
`onManagedState`, which returns early for anything but a running server — so a stopped row keeps
the last address and reads as refused rather than blank. With no flag at all the launcher is missing and the section says so
(`No llama-server yet — download one, or name a path.`) instead of offering files, which is the
state a fresh install is in. The mock's `StartManagedModelWith` stores the entry and then calls
the same `startManagedServer` the Settings row's start calls, so a picker pick cannot land in a
state the backend would not produce. One caveat when reading that page: the catalogue's
`LLAMACPP` group carries a permanently `loaded` `Qwen3-8B-Q4_K_M` row, a label fixture for
"an id is a path", so it is not the managed server's state and does not move with it.

---

## 7. Known gaps

1. **No GPU family beyond the measured ones has been downloaded and run.** The
   platform → family mapping was resolved against the live release listing for every family,
   and Vulkan and ROCm were run on a real ternary model, but CUDA, SYCL and OpenVINO were
   never installed here — those rows are verified as *offered correctly*, not as *working*.
2. **The fork's Linux CUDA row has no runtime bundle to attach** (§3.3), so that combination
   is documented as broken-by-omission rather than fixed.
3. **A load takes minutes and no check performs one voluntarily.** The live Prism test loads
   a small GGUF; the ternary model sizes (6.71 GB) are measured by hand.
4. **`GET /props` has no authentication path here.** `authHeaders` is sent, so a keyed
   server works, but `--api-key` on a *managed* server is not configured by the app.

---

## 8. Deliberately not done

- **Attaching upstream's CUDA bundle to the fork's Linux CUDA build.** It would work often
  enough to look right and cross both sources and suites to do it; the size reading
  (175–311 MB) is not evidence that a runtime is inside, which is the mistake that produced
  the note in §3.3.
- **A directory comparison for the update check.** It would flag `b11541-cpu` against
  `b11541-vulkan` on every poll; tags are compared instead (§3.4).
- **Reading `n_ctx_train` as `ContextLimit`.** It is the trained-for window, not the loaded
  one, and using it promises a window the server refuses and silently truncates the prompt
  from the front (§2.2).
- **Sending `-lv 4` to a launcher the user supplied.** An older binary may not know the flag,
  and an unknown argument stops the server rather than producing a report (§3.6).

### A model already running when Settings opens

The Backends tab adopts the URL of every running managed model on its first status
read, including collapsed cards, then refreshes health and models. It changes only
the connection fields in the draft, preserving other unsaved edits. The harness
flag `?managedstartup=1` starts with a draft/health report for port 55000 while the
server is already running on 55001. Opening Backends must show 55001 and reachable
without saving or expanding the card. This reproduces the stale startup report
observed on macOS with a server answering `/health` 200 at its new port.
