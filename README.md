<p align="center">
  <img src="build/appicon.png" width="96" alt="KiChat app icon: a blue speech bubble with a spark">
</p>

# KiChat

**A local-first AI workspace for chat, research, image generation and code. Run models on your
own machine, or make the most of the subscription you already pay for.**

KiChat is a desktop app for **Linux, macOS and Windows**. It puts your whole AI toolkit in one
window. It runs open-weight models (GGUF) through **LM Studio**, **Ollama**, or a **llama.cpp**
server that KiChat installs and supervises. It also reaches the hosted providers you already pay
for: **Groq**, **NVIDIA build.nvidia.com**, **Mistral** and **DeepSeek**. Chats, sources,
documents, pictures and code changes stay in one offline history. That history is encrypted, and
the key lives in your OS keyring. There is no KiChat account and no telemetry. Nothing leaves the
machine unless you picked a hosted model or asked for a web search.

<p>
  <img alt="Go 1.27" src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white">
  <img alt="Wails v2" src="https://img.shields.io/badge/Wails-v2-E83524">
  <img alt="React 19" src="https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=white">
  <img alt="Linux, macOS and Windows" src="https://img.shields.io/badge/platforms-Linux%20%7C%20macOS%20%7C%20Windows-4c8dff">
  <img alt="Interface in English, German and Chinese" src="https://img.shields.io/badge/UI-English%20%C2%B7%20Deutsch%20%C2%B7%20%E4%B8%AD%E6%96%87-2f5fb0">
  <img alt="Licensed under the Apache License 2.0" src="https://img.shields.io/badge/licence-Apache%202.0-4c8dff">
</p>

## Download

CI builds each release from its tag. It attaches eight files to a
[GitHub Release](https://github.com/KaiSta/KiChat/releases): a `.deb` and an `.rpm` (each for
`amd64` and `arm64`), an Arch package for `amd64`, a Windows `Setup.exe` for `amd64` and
`arm64`, and a universal macOS `.dmg`.

| Platform | File | Install |
| --- | --- | --- |
| Debian, Ubuntu, Mint | `kichat_<version>_amd64.deb` (or `_arm64`) | `sudo apt install ./kichat_<version>_amd64.deb`. apt resolves webkit2gtk |
| Fedora 40 or later | `kichat-<version>-1.x86_64.rpm` (or `.aarch64`) | `sudo dnf install ./kichat-<version>-1.x86_64.rpm`. dnf resolves webkit2gtk4.1, which Fedora 40 and later ships |
| Arch Linux, CachyOS | `kichat-<version>-1.x86_64.pkg.tar.zst` | `sudo pacman -U ./kichat-<version>-1.x86_64.pkg.tar.zst`. pacman installs gtk3 and webkit2gtk-4.1 first if they are missing |
| Windows 10/11 | `kichat-amd64-installer.exe` (or `kichat-arm64-installer.exe`) | run it. WebView2 is already there on Windows 11, and on 10 from 21H2 |
| macOS | `kichat_<version>_universal.dmg` | drag it to Applications, then clear quarantine once. It is ad-hoc signed, not notarized |

No package for your system? [Build from source](#build-from-source).

## Which local model fits your machine

A `Q4_K_M` GGUF is roughly 4.8 bits per weight. That is about **0.6 GB per billion parameters**.
Add the KV cache for your context, and a gigabyte or two for the desktop. A vision model also
needs its `mmproj` projector on top.

The picks ship with the app. They are Go data in
[`internal/hub/recommended.go`](internal/hub/recommended.go), one row per pick, and the store's
shelf reads them. Open **Store**: the first row for your card is the one to start with.
[`STORE.md` §7](documentation/STORE.md#7-recommendations) explains each tier and names the
makers' figures.

A mixture of experts can also fit. [Qwen3.6-35B-A3B](https://huggingface.co/Qwen/Qwen3.6-35B-A3B)
is 20.4 GB at `Q4_K_M`, and only 3B parameters fire per token. Reported runs put it at 28–35 tok/s
on a 12–16 GB card with 32 GB of RAM. **MoE experts** sets *all in system RAM* (`--cpu-moe`) or
*first N layers* (`--n-cpu-moe N`). **Multi-token prediction** drafts three tokens behind a 0.75
confidence floor. Reported runs put it at 1.5–2× the output rate. Both take effect at the next
start.

KiChat shows the real placement, such as `34 of 34 layers on the GPU`, with the device and its
free memory. CPU-only is a real option too. A 4B at short context is usable on any laptop.

**Store** in the sidebar searches Hugging Face. *Find models* in Settings → Backends opens the
same view. A download installs into the models folder the panel already scans, and you can pause
and resume it. The shelf opens on the rows for *this* machine. An 8 GiB card with 7.6 GiB free is
still the 8 GiB tier. The ternary pick shows *Needs PrismML*. With nothing measured, the shelf
offers **Show all tiers**. The 96 GB row is absent, because its weights ship as split files.
[`STORE.md`](documentation/STORE.md) has the placement rules and the gaps.

## First run

1. **Start a backend.** Run LM Studio or Ollama, or let KiChat fetch its own. Go to
   **Settings → Backends → llama.cpp → Install runtime** and pick your accelerator: CUDA, ROCm,
   Vulkan or CPU. Press **Find models** for a GGUF that fits. Install it, press **Start**, and
   KiChat supervises `llama-server` on a free port.
2. **Pick a model and a prompt.** The preset row has *Research*, *Small local models*, *Code &
   engineering*, *Coding agent (project)*, *Neutral assistant* and *Empty*. You can edit all of
   them.
3. **Ask something.** Drop files on the window. KiChat extracts, chunks and indexes them, so the
   model searches them instead of you pasting chunks.
4. **Optional: a project.** *New project* asks for one folder. Changes then arrive as diffs you
   approve. See [Code](#code).
5. **Optional: search and pictures.** A Brave key gives the metered search route. An empty field
   uses DuckDuckGo. Settings → Images takes an AUTOMATIC1111 or Forge server (`--api`), a
   stable-diffusion.cpp folder that KiChat runs itself, or the hosted NVIDIA NIM.

## What it does

### Chat

Chat streams Markdown with highlighted code, tables, math and a collapsible reasoning pane. You
can switch the model per chat. A Stop button cancels the stream and the request. Each message
shows its tokens/s and its first-token time. Light and dark themes are included. The interface
speaks **English, German and Chinese**.

Tool calling works both ways: native where the model has it, and a parsed text protocol where it
does not. Only the tools the request declares are offered. A mangled name such as `scr scrape_url`
is repaired when one tool fits. Settings → External API serves a model locally:
[`GATEWAY.md`](documentation/GATEWAY.md).

### Research

Search runs on **Brave** with one metered key, or on **DuckDuckGo** with no key at all. Both sit
behind an SSRF guard and robots.txt handling, so a model cannot be talked into reading your
router's admin page. Sources are numbered once per answer, so a second search continues at `[11]`.
An oversized page is condensed once by a second model instead of replayed. The card then reads
`12,345 → 640 tokens`, measured by the app. [`RESEARCH.md`](documentation/RESEARCH.md)

### Images

AUTOMATIC1111, Forge and stable-diffusion.cpp's `sd-server` all speak the `/sdapi/v1/txt2img` route
that KiChat uses. A WebUI on `:7860` usually needs only `--api`. KiChat can also run `sd-server` or
`sd-cli` itself, or draw on **NVIDIA NIM** (FLUX.1 schnell, dev, FLUX.3 Klein). The model sets
size, steps, sampler, seed and guidance through `generate_image`. An empty field means the server's
default. One draw runs at a time, with a Stop button. The picture lands as an attachment you can
redraw from its recipe.

**Enlarging** works on any picture. *Enlarge…* asks for the target: FHD at 1920, 4K at 3840, or a
custom side. Then it asks for the method.

- **Resample (Lanczos3)** takes 0.13 s for 512²→1920² and 0.47 s for 512²→3840². It invents
  nothing.
- **Real-ESRGAN 4×** takes 1.4–2.3 s on a Vulkan GPU, or 22.6 s on llvmpipe, from an optional
  47 MB download. It can hallucinate.
- **Hires redraw** takes minutes.

A copy is filed beside its source. A scale past 8× warns first.
[`UPSCALING.md`](documentation/UPSCALING.md) · [`IMAGES.md`](documentation/IMAGES.md)

### Code

**New project** asks for one folder. The chat that opens is a coding agent. Writes stay inside
that folder; reads may open other folders without changing them.

- **The folder is the write boundary.** Every change resolves against that root. A path that
  leaves it, through a symlink too, is refused with the reason. Reads can open other folders by
  absolute path, so a chat can look at how another project solved something without changing it.
  A long file can be had as an **outline**: **1,597 tokens for `app.go` against 24,429**.
- **Every change is shown first.** `edit_file` and `write_file` arrive as a card with the diff.
  The **Changes** panel lists each file, with a **Revert** that refuses a file you changed yourself
  since. **Settings → Coding agent → Run without asking** survives a restart.
- **A terminal, one command at a time, behind the same gate.** `run_command` shows the exact line
  and runs it with no stdin. The limit is 120 s, or 600 s if the model asks, and the process tree
  is killed at the limit. Output is capped at 15 KiB per end. A line that would throw away
  uncommitted work (`git reset --hard`, `clean -f`) is refused before you are asked.

The prompt carries the branch, ahead/behind and up to 40 pending paths every turn. A project gets
60 tool rounds and 120,000 tokens of tool results, against a chat's 24 and 60,000. The folder's
own `AGENTS.md` arrives as project knowledge, never as permission.
[`CODING.md`](documentation/CODING.md)

### Documents and vision

Attach a **PDF, DOCX/DOC, XLSX/XLS/ODS** or text file. KiChat extracts it, with poppler's
`pdftotext` when installed and a built-in parser otherwise. It then chunks and indexes the text in
SQLite FTS5, and the model retrieves it with BM25 through `search_documents`. The model never
receives the whole file. A GGUF with a **vision projector** (`mmproj`) sees attached images.
KiChat passes `--mmproj` and badges the model `vision` only when the server confirms it.

## Backends and providers

Local backends ship enabled. Hosted backends ship **off**, so nothing metered is billed until you
turn one on and paste a key.

| Provider | Where it runs | Key | Shipped | Why pick it |
| --- | --- | --- | --- | --- |
| LM Studio | `127.0.0.1:1234` | none | enabled | easiest local GGUF |
| Ollama | `127.0.0.1:11434` | none | enabled | the models you already pulled |
| llama.cpp | local, or managed by KiChat | none | disabled | KiChat downloads `llama-server` and supervises it |
| MLX | local, managed on Apple silicon | none | disabled | KiChat installs `mlx-lm` privately |
| Groq | `api.groq.com` | yes, free tier | disabled | very fast, small free allowance |
| NVIDIA | `build.nvidia.com` | yes, free to create | disabled | one catalogue, several vendors |
| Mistral | `api.mistral.ai` | yes | disabled | a European host with cheap small models |
| DeepSeek | `api.deepseek.com` | yes | disabled | cheap reasoning models |

Local and hosted models share one dropdown. Each shows the window its backend reports. Where a
backend publishes none, the number is corrected rather than invented. The availability check asks
each model one token, then hides the ones your account cannot call.

## Making the most of a free tier

**KiChat reads the per-request ceiling. It does not guess.** Groq refuses any request above its
token-per-minute allowance: 8,000 tokens on a free account. KiChat takes that number from the
budget header on an ordinary answer, and from a refusal's own sentence. It then only ever tightens
it. A request that would exceed it is compacted before the refusal. The minute is paced. Both
refusals arrive as `rate_limit_exceeded`, and the words decide whether to fold once or wait out the
retry the provider names.

Results are cut against the number the backend stated. That is 3,776 tokens where the estimate
alone allowed 4,527, on a prompt reported at 1,200 under a 6,000-token ceiling. A page that is too
large is condensed once. That is Spotify's
[`shunt`](https://engineering.atspotify.com/2026/09/portal-by-spotify-cut-my-claude-code-token-usage-by-90/)
idea, measured at 82–94 % per large read on their 162k-line Java monorepo.
[`GROQ.md`](documentation/GROQ.md)

## GPU acceleration

KiChat installs `llama-server` from the families llama.cpp publishes: CPU, Vulkan, CUDA, ROCm, and
the smaller SYCL, OpenVINO and Adreno trees. NVIDIA wants `cuda-<major>`, matched to your driver.
AMD wants `vulkan`, which works everywhere RADV does. The faster AMD route is `rocm-<version>`,
with a matching user-space installed by hand. The panel names the device it got, such as
`ROCm0: AMD Radeon RX 7900 XT (20464 MiB, 20364 MiB free)`. If it found no device, it names the
libraries it could not resolve. **Measured here:** the same 9.8 GB `Q8_0` model answered at
**65 tok/s on the ROCm build**. On the CPU build it answered at **4.8 tok/s**. The log read
`offloaded 34/34 layers to GPU`. Details:
[`LLAMACPP.md` §3.14](documentation/LLAMACPP.md#314-the-libraries-the-archive-does-not-carry).

## Ternary models and vision

Mainline llama.cpp refuses **ternary weights** of GGML types `PQ2_0` and `PTQ1_0`. They need
[PrismML's fork](https://github.com/PrismML-Eng/llama.cpp), which KiChat offers as the **llama.cpp
source**. KiChat recognises a ternary file from its own tensor table, so the file runs on the fork
once that build is installed. The fork compiles its ternary kernels into the GPU backends. On
`Ternary-Bonsai-2-27B-PQ2_0.gguf`, 65 of 65 layers on the GPU ran at 53–57 tok/s. With the layers
left on the CPU, the same file ran at 4.6 tok/s
([`LLAMACPP.md` §4](documentation/LLAMACPP.md#4-ternary-models-on-the-gpu-measured)).

**Vision** is one file away. A multimodal GGUF carries only the language half, so a server started
without its `mmproj` refuses an image turn. When two projectors fit one model, KiChat answers
*none* rather than a guess.

## Privacy and where data lives

KiChat talks only to what you pointed it at: your backends, your search provider and your picture
server. It also talks to GitHub for a llama.cpp build or the Real-ESRGAN archive, and to Hugging
Face when you search the store.

`kichat.db` is **encrypted**. The key lives in your OS keyring. `kichat.key` beside the database
keeps a copy, protected by a passphrase. You choose that passphrase in **Settings → Data →
Database**, so a new machine can open the copy. An older, unencrypted database is converted on
first start. Synced into a cloud folder, the file is useless without the key. An unlocked machine
is not covered: [`ENCRYPTION.md`](documentation/ENCRYPTION.md).

| What | Location |
| --- | --- |
| Chats, messages, documents, attachments, settings | `~/.config/kichat/kichat.db` (`~/Library/Application Support/kichat/` on macOS, `%AppData%\kichat` on Windows), encrypted |
| Your API keys | the OS keyring, or an encrypted file beside the database |
| The database key | the OS keyring, or a passphrase-protected copy (`kichat.key`) beside it |
| Chat backups you export | one `.kichat` file, AES-256-GCM under a passphrase KiChat never stores |

Backups leave only when you ask. **Settings → Data** writes the chats you pick into one file, and
importing it offers the same list back. The newer copy of a chat wins, so an archive can add to a
machine but never roll it back. Two things do leave, and both are visible: **web search**, where
the query goes to Brave or DuckDuckGo, and **hosted models or pictures**. A local model plus no
search is fully offline.

## Build from source

KiChat is a Go + Wails v2 desktop app. The `Makefile` produces every artifact the releases use.
The prerequisites are Go 1.27+, the Wails CLI and Node 20.19+.
[`PLAN.md` §6](documentation/PLAN.md#6-build-and-environment) has those, and also the `webkit2_41`
tag, the full `make` matrix and the Node 18 / npm 9 trap.

## Development

```sh
make run                        # build and launch
wails dev -tags webkit2_41      # hot reload; on macOS: wails dev
```

The UI also runs in a browser with no backend. Run `make frontend`, then
`go run ./tools/uiharness`. It serves the UI against a mocked bridge on
<http://127.0.0.1:8791>, under a purple **MOCK BRIDGE** badge. `wails build` regenerates
`frontend/wailsjs/go/models.ts`, so build before type-checking after a Go struct change.
[`AGENTS.md`](AGENTS.md) is the contributor index.

## Tests and checks

```sh
make check            # gofmt, vet (linux/windows/darwin and both arm64 halves), tests, tsc
make build            # and a real build, into build/bin/kichat
```

Live tests are opt-in, because they touch metered services or gigabytes of weights:

```sh
KICHAT_LIVE=1 KICHAT_BRAVE_KEY=<key> go test ./internal/research/ -run TestLive -v
KICHAT_LIVE=1 KICHAT_GROQ_KEY=<key>  go test ./internal/llm/ -run TestLiveGroq -v
KICHAT_LIVE=1 go test ./internal/llm/ -run TestLiveEngineTurn -v   # needs LM Studio
```

[`.claude/skills/live-tests/SKILL.md`](.claude/skills/live-tests/SKILL.md) is the matrix of
variables. Never put a key in a tracked file. Two tests guard those numbers. One asserts that a
streamed LM Studio response reports a non-zero `promptTokens`. The other asserts that Groq's
ceiling and the rate-limit remainder are readable from a live response.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| "KiChat" cannot be opened because the developer cannot be verified | the `.dmg` is ad-hoc signed, not notarized, so Gatekeeper has no identity to trust. The download itself is intact. Run `xattr -dr com.apple.quarantine /Applications/KiChat.app`, or click **Open Anyway** under **System Settings → Privacy & Security** |
| Link error about webkit2gtk | built without `-tags webkit2_41` on a 4.1-only system |
| "no backend reachable" on first start | LM Studio and Ollama both stopped. Start one, or install the managed runtime |
| Answers are slow and no GPU is in the panel | the build cannot resolve its runtime (CUDA/ROCm), or the driver is too old. The panel names the missing libraries |
| A picture never appears | the WebUI was started without `--api`, or the checkpoint is missing |
| An enlarged picture is black | Real-ESRGAN ran without its `models/` folder. That build still exits 0 |
| A file tool answers "this chat has no project folder" | it is an ordinary chat. A folder comes from *New project* |
| The model wants to run a command and nothing runs | the confirmation card is waiting. **Settings → Coding agent → Run without asking** skips it per kind |
| Revert in the Changes panel is greyed out | the file changed since the chat wrote it, or it is not a text file |
| KiChat opens on a passphrase prompt instead of your chats | the OS keyring no longer holds the key. Enter the passphrase that wraps `kichat.key` |

## Roadmap

Chat, research, images, enlarging, coding and the model store are shipped. Still open:

- **A recommended pick that also starts.** The shelf installs the file. The window, GPU layers and
  sampler settings are still set by hand.
- **Video generation.** Short clips from open video models, with the same rules for parameters,
  progress and cancellation.
- **More picture backends and operations.** ComfyUI, more hosted image APIs, then `img2img` and
  inpainting.
- **Faster first draws.** The one-shot draw's model load is silent today. The managed server
  reports it as a bounded `starting` row.
- **A change that spans many files.** Today one file is one card and one question. A deletion
  through the terminal has no diff and no undo.

## Documentation

| Document | What it covers |
| --- | --- |
| [`PLAN.md`](documentation/PLAN.md) | the architecture, the reasoning, and the build manual |
| [`CODING.md`](documentation/CODING.md) | the folder boundary, the gate, the terminal, the undo record |
| [`LLAMACPP.md`](documentation/LLAMACPP.md) | the runtime, CUDA/ROCm, projectors, ternary models, MTP |
| [`STORE.md`](documentation/STORE.md) | search, the folder, the queue, the tiers, the full table |
| [`IMAGES.md`](documentation/IMAGES.md) | picture generation: server kinds, parameters, profiles |
| [`ENCRYPTION.md`](documentation/ENCRYPTION.md) | the encrypted database, the key, the limits |

The other documents are `COMPACT`, `RESEARCH`, `UPSCALING`, `IMAGES-CLOUD`, `GATEWAY`, `PEERS`,
`MLX`, the per-backend notes and `CODE_MAP`. [`AGENTS.md`](AGENTS.md) indexes them all. Each
document distinguishes what was observed from what is expected.

## Versioning

The version is authored once, in [`VERSION`](VERSION). `make build` links it into
`internal/version`, where Settings → About and `kichat --version` read it. The build also keeps the
Windows resource in `wails.json` in step. A pushed tag is what ships.

## License

KiChat is licensed under the **Apache License, Version 2.0**. The full text is in
[`LICENSE`](LICENSE), and the attribution is in [`NOTICE`](NOTICE). In short: you may use, modify,
redistribute and sell it. Keep the notices, and mark the files you changed. There is no warranty.
The name and the logo are not part of the trademark grant.

Third-party components ship under their own licences, with notices in
[`THIRD-PARTY-NOTICES.md`](THIRD-PARTY-NOTICES.md), regenerated with `go run ./tools/notices`.
Contributions are welcome under the [contributor licence agreement](CLA.md). You keep your
copyright, and what you contribute stays under Apache-2.0. [`CONTRIBUTING.md`](CONTRIBUTING.md)
has the process.
