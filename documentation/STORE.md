# STORE.md

A model store inside KiChat: search Hugging Face, see what actually runs on this
machine, install a GGUF with pause and resume, and land it in a folder the rest of the
app already understands. This document is the design behind it: the surfaces, the download
engine, the rules behind the recommendation table, and the boundary of what it will not do.

**Status: shipped, with the gaps §16 lists.** The store's engine, bridge and window are
in the tree (§1–§6, §8); the picks of §7 followed in 0.9.0. Where a number
is *measured* it says so and names where it came from; where the code and this document
disagree, §16 is the correction.

**Contents:** 1 what it is · 2 where it lives in the window · 3 the folder · 4 what a
row says about placement · 5 the list · 6 downloads · 7 recommendations · 8 the bridge ·
9 where the code goes · 10 what is stored · 11 the trust boundary · 12 failure modes ·
13 scope · 14 how this is verified · 15 open questions · 16 what building v1 changed

---

## 1. What it is

Not "a browser for Hugging Face". A shop that knows the machine it is running on.

The app already holds the fact no website has: how big the cards are and how much of them is
free (`RuntimeStatus.DeviceTotalBytes`, `.DeviceFreeBytes`), and how to read a GGUF's own header
(`internal/runtime`'s probe). So the store's default view is not "trending", it is *what
runs here* — with a mixture of experts that outgrows the card included, because that is
the case this app is unusually good at.

The second property is that **nothing downstream knows a file came from the store**. It
lands where `ScanModelFolder` already walks, so the folder list, the MoE/MTP badges, the
projector pairing and the start path all work unchanged — and the chat picker reads that
folder beside the one the empty field means (§3), which is the half the fallback alone does
not cover. There is no "installed models" registry and no second source of truth: the
folder is the truth.

Deliberately not this feature: diffusion checkpoints (`internal/images` and its three
server kinds), datasets, Spaces, and any model format llama.cpp or mlx-lm cannot load.

## 2. Where it lives in the window

A **view**, like Settings, not a modal.

The sidebar footer is one full-width row today (`frontend/src/App.tsx`, the `view ===
'settings'` button). A second row above it toggles `view === 'store'`:

```
┌──────────────────────────┐
│  ◫ Store           [2]   │   the badge counts rows queued or downloading
├──────────────────────────┤
│  ⚙ Settings              │
└──────────────────────────┘
```

Why a view and not a modal:

- **A download must outlive the surface that started it.** Navigating away keeps the
  queue running with the sidebar usable. A modal makes "where did my 7 GB go?" a real
  question.
- **The button is the progress indicator.** Same device as the update dot already on the
  Settings row: a count while anything is queued or downloading, nothing when idle, and
  one click back to the store.
- **A first-run user has a front door.** They have no reason to visit Settings → Backends
  and no model to look for in the picker; the sidebar is the only place they are
  guaranteed to be.

One component, two mounts — never two features:

| Door | Opens | Why this shape |
| --- | --- | --- |
| Sidebar **Store** | the full view | primary; works before anything is configured |
| Settings → Backends, managed card: **Find models** | the same store as an **overlay** | Settings holds an unsaved draft, and navigating to another view throws it away |
| Settings → Backends, empty folder list | the same overlay | the highest-intent moment in the app |
| Chat picker, local model section | the same overlay, bound to that backend and folder | the panel whose job is picking a model should be able to get one |
| The search field | — | accepts `hf.co/org/repo`, a `/blob/main/…gguf` URL, or `org/repo/file.gguf` and resolves it directly |

Downloads and the queue belong to neither mount: they are the Go engine's (`internal/hub`),
and each surface polls `GetHubStatus` while it is mounted (`useHubQueue` in
`frontend/src/components/store/StoreQueue.tsx`). Switching between the view and the
overlay is therefore free, and closing an overlay cancels nothing — measured by starting a
download in the overlay and watching it advance in the view afterwards.

The store has four tabs: **Text**, **Pictures**, **Installed** and **Migrate**. The
Installed tab lists the models already in the store's folder: one row per model with its
size and quant, an **Uninstall** that asks once (naming the bytes it would delete)
before it deletes, and — when Hugging Face has newer bytes for that model — an **Update**
button that queues the changed files (§6.8). A shelf row or repository file whose bytes
are already there says **Installed** in place of Install, because a second download of
the same file is not an offer anyone wants (§6.4).

The Migrate tab lists the models already in LM Studio's folders — the configured folder
first, then `~/.lmstudio/models` and the legacy `~/.cache/lm-studio/models`; LM Studio's
bundled-models folder is never offered. Each row has **Migrate**, which moves the complete
set (split shards, matching projector and DFlash drafter included) into the store's models
folder with the
same `<org>/<repo>/` layout, so it is directly usable without a new download, and **Delete**,
which asks once and removes the LM Studio copy. Migrate never overwrites a file already in
the store; a collision is refused and shown as an error. A projector shared by two LM
Studio quants is copied for the first migration and reused for the second, so the remaining
quant stays usable until it moves too. A shared projector also stays on delete while another
LM Studio quant still needs it. A folder that happens to be the store's own folder is not
listed, so KiChat's models are never offered to migrate into themselves.

Escape closes the overlay and, in the view, returns to the chat — the same handling the
settings view already has.

## 3. The folder

On a machine where nothing has been chosen yet, `defaultModelDir()`
(`api_runtime.go`) finds no remembered folder and no LM Studio folder and returns `""`;
`ScanModelFolder("")` answers an empty list; the card's path field is blank; the picker
says *"Noch kein Modellordner — in Einstellungen → Backends einen wählen"*. Sending a
first-run user to that setting is the problem: they cannot make a good decision about a
folder they have never filled.

So the app gets a models folder of its own, beside the runtime it already owns:

```
<dataDir>/models/<org>/<repo>/<file>.gguf      llama.cpp already installs to <dataDir>/runtime/<tag>
```

- `App.ModelFolders()` (`api_runtime.go`) offers it **last**, as its own `store` entry
  with an honest `Exists`, so the chips name *KiChat* from the first install on and a
  machine whose models are in LM Studio is untouched. The row draws a chip only for a
  folder that is there, so before that the entry is a name and not a click.
- `App.defaultModelDir()` gains it as the **last** fallback: remembered folder → LM
  Studio's folder → KiChat's own. A machine with LM Studio models is untouched.
- The **chat picker reads it as well as the default folder** (`ModelSwitcher.tsx`). The
  fallback alone is not enough, because the head of that chain is "a remembered folder
  that is there": on a machine with LM Studio installed the answer is LM Studio's folder,
  and a model downloaded into `<dataDir>/models` then sits in a folder nothing in the
  picker looks at. Measured on one: the download completed and was listed by the store,
  and the picker's local section offered only LM Studio's files. The second scan is
  skipped when the store folder *is* the default one, its rows join the same list (keyed
  by path, so a file held by both is one row), and a line names the folder they came from.
- It is created with `MkdirAll` at the first install, not at launch: no empty directory
  for people who never use local models.

The rule that makes this safe: **the first download names its destination before it
starts.** The top of the sheet reads *"Saving to `~/.config/kichat/models` — Change"*,
and *Change* is the existing folder dialog, which also records the choice in
`Runtime.ModelDirs`. Eight gigabytes never land somewhere the user learns about
afterwards, and the choice is made once, where it matters, instead of on a settings
screen with no models in it.

Layout matters beyond tidiness: `<org>/<repo>/` is HF's own layout, LM Studio's, and
what `relativeModel()` already renders as `unsloth/Qwen3-8B-GGUF` in the folder list.
Only the directory segments are sanitised for Windows; the published file name is kept,
because the name is what tells two quants apart.

## 4. What a row says about placement

A file's size alone cannot answer "does this run here" — a mixture of experts is the
counter-example, and it is the one this app is best at. So the store reads the **header
of the remote file** before it downloads it:

```
GET /api/models/{org}/{repo}/tree/main?recursive=true          names, sizes, LFS sha256
GET /{org}/{repo}/resolve/main/{file}.gguf    Range: bytes=0-1048575
      → general.architecture, {arch}.block_count, expert_count,
        expert_used_count, nextn_predict_layers
```

HF's resolver supports `Range`, the metadata table sits in the first few hundred bytes of
every published model, and `parseGGUFInfoTolerant` already keeps what it read when the
window ends mid-header. In `internal/runtime` this is a thin export —
`ProbeGGUFBytes(data []byte) (GGUFInfo, error)` around the existing parse — so the header
layout stays a vendor fact in one package and no parsing is duplicated.

That one request turns a row from a file size into what the model panel already shows
for local files: *20.4 GB, 128 experts, 8 fire per token → 3B active*.

**Three placements, and only VRAM is judged**, because only VRAM is measured:

| File | Free VRAM | Row says |
| --- | --- | --- |
| `Qwen3.6-35B-A3B-Q4_K_M`, 20.4 GB | 12 GB | **Runs here** · ~8 GB on the card, ~12 GB in system RAM · 3B active/token · suggested `--n-cpu-moe` count |
| `Qwen3.8-27B-IQ3_S`, 11.8 GB | 12 GB | **Fits** · dense, every layer on the card |
| `Qwen3.8-27B-Q8_0`, 29 GB | 12 GB | **CPU only** · dense, does not fit the card |

The middle case is the point, and the arithmetic is not new: it is
`rt.SuggestForModel(info, size, freeBytes, hub.VRAMMargin, hub.KVReserve)` — the same
function the panel and the chat picker already use — run *before* the 20 GB instead of
after, with `size` counting every shard but not the lazy engram table. A non-zero layer
count means the model is runnable here; that is the definition of "fits" for a mixture. A dense
model over VRAM is not "impossible" either, it is slow, so it is labelled with its cost
rather than hidden.

Two limits are stated, not papered over:

- **System RAM is unknown.** The app reads no RAM figure anywhere in `internal/` today.
  The row says how much would go to RAM (`file − free VRAM`) and leaves the verdict to
  the user.
- **The KV cache is not in these numbers.** Measured on a 27B: **~62 KiB per token**
  (`documentation/LLAMACPP.md` §3.7), so a 32K window is another ~2 GB. The tier
  therefore uses the same **1 GiB margin** llama.cpp's own `--fit` uses, and the row says
  "weights; the context cache comes on top".

An unreadable header — gated, timed out, metadata past the window — is **`not checked`**,
never "doesn't fit". Same rule the panel follows for an unreadable local file: silence
is not evidence.

## 5. The list

One row per **quant**, not per repo: a repo is a shelf, a file is the product. Each row:
file name, size, placement, vision badge when an `mmproj` sits beside it, and *Install*.

- **Recommended quant, one per repo**, badged: the largest quant in the fits tier,
  otherwise the mixture tier with the smallest suggested layer count, otherwise the
  smallest file. On a 35B-A3B repo that is `Q4_K_M`, not `Q8_0` — the row a user who does
  not know what `IQ3_S` means should be able to click blind.
- **Sort** by placement tier, then recommendation, then size. **Hide nothing by
  default.**
- **One chip, off by default:** *Runs on this machine* — tier 1 or 2, i.e. exactly what
  excludes a 235B. Narrowing is then a search the user made, not a truth the app asserted.
- **An `MoE` facet**, the inverse and just as useful: "show me mixtures", because those
  are the models whose size is not their cost. Same header, same cache.
- **Already on disk**: match by file name against every folder `ModelFolders()` returns,
  including LM Studio's. *"You already have this in `/mnt/…/lmstudio`"* is a better
  answer than a duplicate 12 GB download.
- **Projectors are not models**: `runtime.isProjector` already learned this the hard way
  (Bonsai's `…-mmproj-BF16.gguf` was offered as a model and refused by llama.cpp). Export
  that rule; do not write a second one. A vision install fetches the model **and** its
  projector, matched by the same token rule `MatchProjector` uses locally.
- **One row installs its whole set**: `HubRepoFiles` carries the expanded `InstallSet`
  (`Files` plus `EngramDir`), so a search row for a split quant or a shared-table quant
  queues every shard, the lazy table and the matching projector or DFlash drafter in one
  click. A shelf pick carries the same per-part `installed` flags. The view skips those parts, so a
  retry or a second quant that shares one `ngram/` table downloads only what is missing.

Header probes are **lazy and cached**: per repo as it is expanded (or the first ~12
quants of a 40-file repo), keyed by `(repo, revision, file)` for the session. The resolver
bucket is the generous one, but a 1 MiB read per row on every keystroke is not.

## 6. Downloads

Pause and resume are first-class state, not "a cancel that happens to keep the file".

### 6.1 The mechanics

- A download writes to `<file>.gguf.part` beside its target and is renamed only after
  verification — so the final name never exists half-written, and `ScanModelFolder`
  (which matches `.gguf`) never lists a partial file as a model.
- **Pause** closes the body and the file handle and keeps the `.part` and its progress.
- **Resume** re-issues `GET /resolve/{rev}/{path}` with `Range: bytes=<have>-` **and
  `If-Range: <etag>`**. If the file changed upstream the server answers 200 with the whole
  body instead of a 206 splice; without that header a resume produces a file that hashes
  to nothing and 12 GB of wasted disk. The total in `Content-Range` — not the remembered
  one — is the truth afterwards.
- Paths are re-checked at resume: free space has to still be there, because something else
  may have filled the disk in between.

### 6.2 The state machine

```
Queued → Downloading → Verifying → Placing → Done
             │  ↑
        pause│  │resume (Range + If-Range)
             ↓  │
           Paused
             │
   connection lost → auto-pause
   error / app quit mid-write → Paused with the bytes on disk
   retry → resumes from those bytes
```

`Paused` is a state the user chose or the app was forced into; both look the same and
both resume. Cancel is different: it deletes the `.part`, and the confirmation names what
is thrown away ("4.2 GB already downloaded").

A **split set** behaves as one install in both directions, because the folder scan hides a
set until every shard is there: pause marks the queued shards paused as well as stopping
the running one, resume queues the whole set, and cancel deletes every part *and every
shard already finished* — a finished shard left behind a cancelled set is tens of
gigabytes nobody can see (§13.1).

### 6.3 One slot

One download active at a time; the rest queued with their position shown. A 5 GB card and
one disk do not get better with three 20 GB streams fighting, and this is the same
argument as the picture draw's one slot. Pausing a queued row is just removing it.

### 6.4 What survives a restart

A `hub_downloads` row per file — repo, revision, path, size, digest, target dir, bytes
done, state — added as a **new migration** (the schema rule: a new table, never an edit of
an old one). The bytes live only in the `.part` file; the row is the intent.

On launch, any row still marked downloading becomes **paused**, with its byte count
re-read from the file, because the database's number can be ahead of what reached the
disk. That is what makes "quit during a 20 GB download" a shrug instead of a restart from
zero.

The installed list (the store's **Installed** tab) is not a table at all:
`hub.InstalledModels` scans the store's folder (and the engram folder's counterpart of each
quant folder) on every read, so a folder
copied in by hand, a download that finished and a model installed before the list existed
all appear the same way. An uninstall deletes the files `runtime.ModelFiles` names for
that model — every shard or shared table wherever it was installed, the projector
included — and then removes the folders it left empty, up to the models root and the
engram folder. A shared `ngram/` table another installed quant still names is kept.
The bridge accepts only a path that list already holds, so it cannot be asked to delete
something by name.

Both the installed list and a repository file row count a shard in either place a start
would look for it — beside its siblings, or under the engram folder — so a Qwen4 set whose
table was moved there reads installed instead of offering a second copy of it, and a set
downloaded whole before the folder was set does not read as missing a file.

### 6.5 Where progress is visible

A row inside the store is not enough, because pausing usually means leaving the store:

- the **sidebar Store button** carries a count while anything is queued or downloading;
- **Settings → Backends** gets a downloads row under the model path: file, `7.4 / 17.9 GB`,
  speed, ETA, Pause/Continue, queue count — next to the runtime installer's own row,
  which is already the place a long download reports itself;
- the **chat picker's local section** shows the same row compactly, so the panel you go to
  for switching models says a model is on its way;
- reopening the **store** puts paused and active items above search.

### 6.6 Progress transport

Polled, not pushed: `GetHubStatus` beside `GetRuntimeStatus`, at the same 1.2 s cadence,
for the reason `api_runtime.go` already records — a download outlives the call that
started it, and polling cannot miss its end. Polling stops when nothing is active **or
queued**: a paused row changes only when the user clicks. No new Wails event.

### 6.7 Verification

The tree reports each file's size and, for LFS blobs, a `sha256`: the digest is read from
the source instead of measured once and baked into a table (which is what
`internal/images/upscaler_install.go` had to do, and says so). Size is always checked.
The digest is checked when the API gives one — some Xet-backed files do not — and the row
says *verified* only for the checks that ran.

Disk pre-flight happens before the first byte and refuses with the numbers: "this quant is
17.9 GB, 6.1 GB free on `/`", the same shape as the panel refusing a model bigger than the
card.

### 6.8 Model updates

Hugging Face repositories can gain new uploads under the same file names, rename a file,
or replace a split set with one that has another number of shards, and a model already on
disk should say so. Opening the **Installed** tab asks `HubInstalledUpdates`, which reads
each installed model's `<org>/<repo>/` layout and compares its files with that repository's
`main` tree. A different size is enough to call it an update. When the size is the same,
the local file's SHA-256 is compared with the tree's digest. That hash is costly for a
multi-gigabyte file, so `hub_file_digests` remembers it beside the size and modification
time; a file that changes is hashed again, and an unchanged one is answered from the
table. The table is only a cache: losing it makes the next check read the file again, and
it never adds or hides an installed row. A repository that cannot be reached is left out
of that check rather than failing the whole list. A local file that cannot be read or
hashed fails the check with a message instead of guessing that it is current.

A missing path is not ignored. The installed name is matched against complete sets in
the current tree by its stem without the shard suffix, then by its quant folder and
quantization label when the folder holds several quants. This finds a renamed file and
a re-split set with an extra shard; an ambiguous match is left alone. A companion
(projector or drafter) that still exists at its old path is kept. Old files that the new
set does not contain are listed for removal, so a renamed file or old shard does not stay
behind. Each update carries the changed and new files and the old files to delete.

A row with an update shows **Update available** and an **Update (size)** button, where the
size is the bytes the changed and new files need. Clicking it queues those files through
the same `StartHubDownload` path an install uses: all changed and new shards and any
changed projector or drafter, with a lazy engram shard sent to the engram folder. Each
replacement downloads to its `.part` file and passes the usual size and digest checks
before it replaces the old file, so the old model stays usable until the new bytes are
verified. When the queue settles, the Installed tab calls `HubCleanupModelUpdate`, which
checks that every new file is present at the expected size and only then deletes the old
files of that installed model; a missing or short file leaves the old model whole and the
cleanup waits for a later retry. The Installed tab then reads the files and checks again;
the button disappears when no changed file is left.

## 7. Recommendations

Curated, hard-coded, shipped in the binary. A newer KiChat recommends newer models; the
list is part of the version, not fetched from a server. No phone-home, no remote list —
the app is local-first and a store that asks a server what to like is the first exception.

### 7.1 The table

One Go literal per pick, in `internal/hub/recommended.go`, and the type is `Recommendation`
in the same file. Every field carries the doc comment a reader needs, so read the type: the
copy that used to sit here was three fields behind it.

Not the frontend: it is a set of facts about a vendor's server, it needs a test, and the
store has to read it from Go to resolve a row. A curated row never bypasses the pipeline —
it resolves to a repo and a pattern, and then the tree, the header probe, the placement
labels and the installer are the same ones search results use.

The *why* of each pick is an i18n key (`hub.why.tiny`, `hub.why.speed`,
`hub.why.coding`), because a recommendation without a reason is an advert and because
every user-facing string lives in `frontend/src/lib/i18n.ts` in three languages.

### 7.2 The tiers

The rows are the literals in `internal/hub/recommended.go` (§7.1), and the measurement behind
them is dated **5 December 2026**. What follows is the reasoning: why a pick belongs to its
floor, and what a tier is worth. The paragraphs name tiers as they stood on the dates they
describe. The literal is the live list.

No size or quant is written down here. A row resolves those from the tree, which is the
authority (§7.4).

What the 4–6 GB rows changed on 5 December 2026: the tier led with Qwen3.5-4B — 2.7 GB of
weights and a 0.7 GB projector, 3.4 GB against the 3.22 GB a 4 GiB card has usable, so the
floor could not place the row that was written for it. LFM3-VL-2B installs 1.30 GB and reads
video as well as images, and LFM3-1.7B is 1.10 GB and leads Qwen3.5-4B on the agentic half
both vendors publish: 45.6 against 19.9 on LiveClaw, 71.4 against 55.1 on BFCL V4, 73.0
against 38.2 on IFBench (LiquidAI's card benchmarks the two directly). What that trade cost
is knowledge — GPQA Diamond 75.8 against 63.4 — and seven points of general vision, 73.0
against 66.0; both are why Qwen3.5-4B was a 6 GB card's row rather than this tier's.

Spark's row split in two in the same pass. The 2.6 refresh's `Q4_K_M` is 3.54 GB and upstream
publishes no smaller quant, so at this floor it could only read *CPU only*, 322 MB past the
usable figure. The 2.5 build is 2.60 GB, inside the floor's 3.22 GB with about 0.6 GB to
spare, so it stays as the tier's large-but-fitting row; 2.6 moved up to the 8 GiB tier,
whose 7.5 GB holds it with room for a long context. Without the split a 6 GB card — the top
of the 4–6 GB range — would see no 4B at all, because floor 8 hides 2.6 from it.

Whose numbers these are, since the rows are in Go now and no doc repeats them: the 4B
comparison and Ornith's coding score are the makers' own. LiquidAI's card benchmarks
LFM3-1.7B against Qwen3.5-4B, and XHToken's benchmarks its two 4B builds — Spark-X2.5-4B at
54.6 on MCP-Atlas and 44.4 on SWE-bench Pro, and Spark-X2.6-4B at 62.8 on SWE-bench Verified
and 62.4 on MCP-Atlas against 38.8 and 40.8. The 70.6 SWE-bench Verified is Ornith's own
figure for the 9B. The GSQ-RCO figures are the quantiser's, measured against the BF16 parent.
Inkling 2 Mini's 48.2 on DeepSWE v1.1 is Unsloth's measurement.

A mixture is the other way to spend 16 GB, and the store should say so on the 12–16 GB
tiers: `Qwen/Qwen3.6-35B-A3B` at `Q4_K_M` is 20.4 GB with 3B active per token, and
llama.cpp holds the experts in system RAM while attention and the KV cache stay on the
card — reported at 28–35 tok/s on a 12–16 GB card with 32 GB of RAM
(`documentation/LLAMACPP.md`).

A mixture can also fit a tier outright, and that is the 24 GiB tier's second row: Inkling 2
Mini is 26.4B with 3.4B active per token, and its `UD-Q4_K_M` plus the 0.64 GB projector is
17.25 GB, inside a 24 GiB card's 23 GiB usable. Grouping is by placement (§7.3a), so a
mixture that fits sits with the tier's own picks instead of under the system-RAM heading
and is dropped entirely one tier up, where it would fit on any card the tier serves.

**Muse Glimmer 1.5 is the 24 GiB tier's dense pick from Meta:** Meta's official INT4 QAD
GGUF (`meta-models/Muse-Glimmer-1.5-30B-GGUF`) is 15.69 GB, its 1.66 GB projector and its
1.88 GB `dflash-…-Q4_K.gguf` drafter bring the set to 19.23 GB — inside 23 GiB usable and
above the 15 GiB usable a 16 GiB card leaves, so the floor is 24. The row is dense,
multimodal (images and video), has a 1M+ context and is Apache 2.0. The drafter is installed
by the same click and loaded beside the model; its own pattern never matches the model row.

**Muse Glimmer 1.5 also has a 20 GiB text-only row:** Unsloth's
`Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf` (`unsloth/Muse-Glimmer-1.5-30B-GGUF`) is 15.69 GB
(14.61 GiB) and installs without a projector but with its 1.88 GB `dflash` drafter
(`dflash-Muse-Glimmer-1.5-30B-Q4_K_M.gguf`). The pair is 17.57 GB, leaving 2.83 GB of a
20 GiB card's 19 GiB usable for the KV cache and runtime buffers; a 16 GiB card's 15 GiB
usable is too small for the pair alone, so the floor is 20. It is dense, text only, has a 1M+
context and is Apache 2.0. Unsloth calls `UD-Q4_K_XL` a near-lossless conversion of Meta's
trained INT4 weights, and the model row's pattern does not match the repository's `dflash`
drafter; `Needs: ["dflash"]` makes the install carry it.

The same model has a row at 16 GiB, where it does **not** fit: 17.25 GB against 15 GiB
usable leaves 3.29 GB of experts in system RAM, and that is the card a 26.4B with a 3.4B
active path belongs to — it runs slowly rather than the card being told the class of model
it can run is one that fits whole. Not 1.14 GB, which is only what overflows: a mixture
keeps attention and its KV cache on the card, so the row holds 2 GiB back for a 32K window
(`KVReserve`, the same ~62 KiB per token measurement `VRAMMargin` cites) and offloads
experts until that fits. Weights that filled every usable byte would install and then fail
to start, because there is nowhere to allocate the cache. It is a second literal rather
than one carried row because the carry rule drops a mixture once it fits: a single row
cannot answer both tiers.

Which tier a machine gets is the **largest `MinVRAM` the cards' measured size reaches** —
the total the launcher reports, or the free figure when it names devices without their
size. A size within `TierTolerance` (256 MiB) of a floor reaches it, because a driver keeps
a few MiB of the card: the measured reading of a 20 GB card is 20464 MiB, 16 MiB under its
nominal figure, and compared exactly an 8 GiB card reporting 8188 MiB fell to the 4 GiB
tier. Free memory decides each row's *placement*, never which rows exist: an idle 8 GiB
card reports about 7.6 GiB free, so reading it for the tier put every card one down and
never offered the row written for an 8 GiB card. The row is then checked against that
file's own header, so a pick that has changed shape upstream is caught by the same probe as
everything else.

On a first run there is no launcher, so there is no device memory. Two rules, and neither
guesses:

- the store's **prerequisite line comes first** — install the 17.8 MB CPU build, read the
  devices, then recommend;
- with nothing measured, the panel says *"Install llama.cpp to see what fits your
  machine"* and offers **Show all tiers**. An invented tier is worse than a question;
- a **measured tier with no rows left** — every tree call failed, or every pattern has
  moved upstream — keeps the heading, the reason line and the tier list, because hiding
  the section would hide *Show all tiers*, which is the way out of a dead tier.

### 7.3 Rows that need a runtime the user has not got

- **`Needs: ["prism"]`** — a ternary model needs PrismML's fork; mainline llama.cpp
  refuses `PQ2_0`/`PTQ1_0`. The row either offers *"Switch the runtime and install"* as one
  action, or is hidden with a reason. Installing 6 GB of an unloadable file is the worst
  possible first experience of a store.
- **`Needs: ["mmproj"]`** — the projector is downloaded beside the model. A recommendation
  that says "vision" must deliver both halves.
- **`mtp`** needs no warning: the existing suggestion fills the entry at install.

### 7.3a What the code settled

Building the table (`internal/hub/recommended.go`, `HubRecommendations`) answered the
things this section left open:

- **A tier is a floor, not a range.** `MinVRAM` is the smallest card a pick makes sense
  on, and a machine gets the largest floor its cards' size reaches — the reported total,
  or the free figure when the launcher names devices without their size. So a 6 GB card is
  the 4 GiB tier and a 10 GB card is the 8 GiB tier — resolving §15's first question
  without a second table of ranges to keep in step with it.
- **A mixture over the card is its own group, and it carries up to bigger cards.** A dense
  row belongs to the tier its `MinVRAM` names and to no other; a mixture row is offered on
  every tier from its floor upward while its experts still have to leave the card
  (`Recommendation.CarriesOver`). So a 16 GB card is offered the 22 GB A3B with 13 GiB on
  the card, ~9.1 GB of experts in system RAM and 2 GiB kept for the context window, not
  only the 12 GB card below it — the row's floor is the smallest card it makes sense on
  rather than the only one. Grouping happens after
  resolution, by placement: rows that fit (or a dense row that does not) form the tier's
  group, rows whose experts leave form a second group headed *Mixture · experts in system
  RAM*, and each of those rows states the in-RAM figure for *this* card. A carried row that
  fits entirely on a bigger card is dropped rather than moved into the dense group: the
  group is a claim about system RAM, and the tier's own picks spend that memory better (a
  24 GiB card gets Qwen3.8-27B at `Q4_K_M`, not a 35B whose experts stay on the card).
- **A spilling mixture keeps its context window on the card.** `placementFor` gives a
  mixture that does not fit `onCard = usable - KVReserve` (2 GiB), not every usable byte:
  attention and the KV cache stay on the card while the experts leave, so the in-RAM figure
  a row shows is the offload that buys a 32K window, which is the number a user has to be
  able to act on. A mixture only counts as fitting when weights + `KVReserve` fit, and a
  dense row is unchanged — it has nothing to offload and gets the CPU label instead.
- **A spill bigger than the machine's memory is not a fit.** `OverSystemRAM` compares a
  row's in-RAM figure with the physical memory the machine reports
  (`runtime.SystemMemoryBytes`: `/proc/meminfo`, `hw.memsize`, `GlobalMemoryStatusEx`). The
  split stays the card's — `HubPick.OverRam` is a verdict beside it, and the row quotes
  both numbers so a user sees which limit was hit. Nothing measured is not a verdict, and
  the operating system's own share is not subtracted: a row just under the total is
  possible rather than comfortable, which the sentence is meant to convey.
- **A projector is the smallest one in the repository.** Publishers that ship several
  spell them by precision alone (`mmproj-BF16`, `-F16`, `-F32`), so the smallest is BF16
  and the larger ones buy nothing the model can see; a tie is broken by name. Projectors
  are found with `runtime.IsProjector`, the same token rule the folder scan uses. Its
  bytes count against the card: placement weighs the model, the projector and any DFlash
  drafter together, because a card that cannot hold all of them does not hold the pick — a
  machine with 7 GiB free holds the ternary row's 5.99 GB of weights alone and not the
  6.62 GB it installs with the projector, so that row reads *CPU only* there.
- **A row names the quant that fits the tier it is written for.** The 8 GiB ternary row
  took the smaller `PTQ1_0` (5.99 GB) rather than the larger `PQ2_0` (7.25 GB): with the
  0.63 GB projector the pair is 6.62 GB, inside the 7.5 GB an 8 GiB card leaves, where
  `PQ2_0` and its projector are 7.88 GB and would spend that tier on a CPU-only 27B.
  Moving the floor up instead was the other answer, and it loses the reason the row
  exists — a 27B fully on an 8 GB card; at 12 GiB it also competes with the near-lossless
  9B `Q8_0` that tier already offers. Both quant types need the fork, so the marking is
  unchanged. **When no smaller quant exists the floor moves up, and the older build can keep
  the floor it fits**: Spark-X2.6-4B's `Q4_K_M` is 3.54 GB in one file with nothing smaller
  upstream, so a 4 GiB card could only read it *CPU only* and that row went to the 8 GiB
  tier — while the 2.5 build, 2.60 GB, stays on the 4 GiB floor and is what gives a 6 GB card
  a 4B at all. The live test walks every dense row against the real Hub and fails one whose
  size does not fit its own floor.
- **A DFlash drafter is part of the set.** `Needs: ["dflash"]` finds the matching
  `dflash-…gguf` by model tokens, downloads it with the model, counts it in `Resident` and
  `OnCard` like the projector, and leaves it beside the model for the launch path to pair.
  A row that asks for one is not offered when the repository has no matching file; a
  drafter file is never listed as a model of its own.
- **A row with a `Need` nothing can satisfy is not offered.** `Needs: ["mmproj"]` fails
  resolution when the repository has no projector, the same way a pattern that matches
  nothing fails: half a vision model is a 404 one step later.
- **A projector needs no setting to be loaded.** The install puts the projector in the
  model's own repository folder (`<org>/<repo>/`, §3), and the launch path already pairs
  the two by name: `projectorReading` falls back to `runtime.MatchProjector`, which finds
  `mmproj-Ornith-1.5-9B-BF16.gguf` beside `Ornith-1.5-9B-Q8_0.gguf` and the nameless
  `mmproj-BF16.gguf` beside a Qwen3.5-4B quant. So "vision" is true the first time the
  pick is started, with no MMProj field to fill in — and a root-level test
  (`TestAStoreProjectorIsTheOneAStartWouldLoad`) pins that a downloaded pair is the pair a
  start loads, because a shelf that says "projector included" over a text-only server
  would be the worst kind of wrong.
- **A `Needs: ["prism"]` row is marked, not offered for install.** A ternary GGUF uses the
  fork-private GGML types `PQ2_0`/`PTQ1_0`, and a mainline build refuses the file outright
  (documentation/LLAMACPP.md §3) — so the shelf shows the row with *Needs PrismML*, and
  its Install stays disabled while no build of the fork is on disk, with the hint
  saying where the source is installed. That is §7.3's "hidden with a reason" with the
  row kept visible: a 27B in 6 GB is a good reason to install the fork, and hiding it
  would hide why the fork exists. The rule is `Pick.Blocked`: it asks whether a build of
  the fork is installed rather than which source the settings name — a ternary file
  forces that source itself (LLAMACPP.md §3.9), so a download is installable while the
  default picker stays upstream — and ships the sentence as the row's `blocked`, so the
  window renders a decision rather than making one.

The 96 GB+ pick is **not** in the table yet: `unsloth/Qwen3.8-Flash-Next-GGUF` publishes
only split GGUFs (`…-00001-of-00004.gguf`), which the engine installs since 0.9.1 (§13.1),
so that tier waits only for a row checked against the real tree.

**Qwen4-35B-A3B is a row** at 16 GiB since 0.9.1 — the model this section was written for.
Every Unsloth quant is two files, and the second is not a shard of the weights but the
20.5B-parameter n-gram table (`per_layer_token_embd.weight`), 11.52 GB from 1-bit to
4-bit: `UD-Q4_K_M` is 23.66 + 11.52 = 35.18 GB on disk and 24.56 GB with its projector —
13 GiB on a 16 GiB card beside a 32K window, 10.6 GB in system RAM. llama.cpp's default
`--lazy-mode auto` reads the table from disk per token, which is why the published numbers
are credible (32–34 tok/s on an 8–12 GB card with 32 GB of RAM, 40–65 with a 9 GiB MoE
cache on 16 GB). The table therefore says which shard that is (`LazyShard`): a row that
weighed all 35.18 GB would claim 11.5 GB of RAM the engine never uses, so `Resolve` places
`Resident` — the set less the engram, plus the projector and any DFlash drafter — and only
the download figure is the sum. A runtime older than Qwen4's tokenizer (b12774 and below) refuses the file with
`unknown pre-tokenizer type: 'qwen4'`; the distribution installs the latest build, so that
only bites a hand-installed binary.

**ISTA-DASLab's Qwen4 is a second 16 GiB row** (`qwen4-35b-a3b-gsq`, `Since:
"unreleased"`): `ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF` publishes the quant as
`…-IQ3_XXS-00001-of-00002.gguf` and no shard 2 at all. The shared table is one file for
every quant, `ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf` (21.76 GB; the BF16 one is 40.96 GB),
and the projector is `mmproj-Qwen4-35B-A3B-BF16.gguf` (0.90 GB). `Recommendation.TablePattern`
names it; `Resolve` fetches the smallest matching table, marks it `Lazy`, and treats it as
the set's missing companion, so the row is refused when no table resolves. The runtime
finds the table by model tokens in the repo or its `ngram/`/`engram/` folders (and the
engram-folder counterpart), `managedShards` passes it via `--shard`/`--ple` when there is
no `-00002-of-00002.gguf` to name, and the folder scan counts its bytes in the set and
hides it as a model. The row's weights are 15.54 GB, its resident set 16.44 GB, and on a
16 GiB card it sits in the mixture group with 13 GiB on the card.

### 7.4 Keeping a hardcoded list from rotting

- **Patterns, not names.** `*Q4_K_M.gguf` survives a re-upload with a new prefix; an exact
  name does not. A pattern that matches nothing hides the row (and records a trace event)
  instead of offering an Install that will 404.
- **Sizes are read, not stored.** The tree is the authority; a pinned 17.9 GB would be a
  lie a release later. A pinned digest is verification, never display.
- **A `Since` on every row**, so the release commit can say what is new and a reader can
  see how old the taste is. A row added while the tree is unreleased says `unreleased`, and
  the release commit replaces that with the version it ships in: a row that named a version
  before it was released was claiming a release that had not happened.
- **A live test that walks every row** (`KICHAT_LIVE=1`, per
  [`live-tests`](../.claude/skills/live-tests/SKILL.md)): the repo exists, the pattern
  matches at least one file, and each `Needs` still holds. A skip is not a pass. That test
  is the whole maintenance story — without it the list is dead links in about six months.
- **One authoritative table.** `recommended` in `internal/hub/recommended.go` is the only copy
  of the rows, so the docs and the app cannot recommend different things and a tier change is one
  edit. The README and §7.2 point at it. §7.2 quotes past placements, but only as history.

### 7.5 The picture shelf: a set, not a file

**In the tree, not released yet** (`internal/hub/pictures.go`, `api_hub_pictures.go`, the
store's Pictures tab). Nothing has shipped with it: the tree's `VERSION` is what it was
before this change, and a release is what names the number. The five rows therefore carry
`Since: "unreleased"`, which the release commit replaces with its own version.

The same store also sets up picture generation, and the shape is forced by
one fact: **a diffusion file cannot say which VAE or text encoder it needs.** Its GGUF
header carries its tensor layout, which `internal/images` already reads to decide how the
model draws, but no header names a file in another repository — and one transformer draws
with more than one VAE. A guessed VAE does not fail; it draws grey mush. So the pairing is
curated, exactly as §7 curates a chat model, and for the same reasons.

**One row is a set.** `PictureSet` is an id, a name, a `Why`, a `Since`, and a list of
parts. A `PicturePart` is a role, a repository and a pattern, and the repository is *per
part*:

| role | becomes | example (`qwen-image`) |
| --- | --- | --- |
| `diffusion` | `--diffusion-model` | `QuantStack/Qwen-Image-GGUF` → `*Q4_K_M.gguf` |
| `vae` | `--vae` | the same repository → `*VAE*.safetensors` |
| `llm` | `--llm` | `mradermacher/Qwen2.5-VL-7B-Instruct-GGUF` → `*Q4_K_M.gguf` |
| `checkpoint` | `-m` | `stabilityai/stable-diffusion-xl-base-1.0` → its own file |
| `clip_l`, `clip_g`, `t5xxl` | the same-named flags | a flux-style pipeline |

A set names exactly one of `checkpoint` and `diffusion`: both is the contradiction
`modelContradiction` already refuses, and neither is a set that cannot draw. That is what
`pictures_test.go` checks first.

Five rows ship: **Qwen-Image** (18.0 GB, three files in two repositories), **FLUX.1-schnell**
(12.36 GB, four files in three repositories), **FLUX 3 Image Klein** (10.77 GB, three files
in three repositories), **SDXL 1.0** (6.94 GB, one file) and **Stable Diffusion 1.5**
(4.27 GB, one file). Each was resolved against the Hub on 10–11 December 2026. The other
three rows are readable without a token; both FLUX rows need one, and they are why the
store has a token field at all. The field stays while a token is stored, and saving one over
it replaces what the keyring holds — that is how an expired token is refreshed without first
removing it.

**The engine is a card above the sets.** A set is weights; the program that draws them is
stable-diffusion.cpp, and a shelf of models with no program is a shelf that cannot draw. The
first card therefore fetches the **Vulkan** build of it — 46 MB on Linux x86-64 and 33 MB on
Windows x86-64, pinned to `master-1226-8dfbec8` with the release's own sha256 for each
archive (`internal/images/sd_install.go`) — and writes its folder into `CLIFolder`, the field
both the CLI kind and the managed server read. Vulkan is the build that draws on an AMD or an
NVIDIA card without a vendor runtime, which is the case the card exists for. macOS publishes
a Metal archive and no Vulkan one, and arm64 Linux and Windows have neither, so those machines
see `ErrSDNoArchive` and a sentence pointing at the release page; the hand install of
`IMAGES.md` §2 still works, and a folder set that way reads as installed on the same card.

The install moves the kind to the one-shot CLI wherever the settings name a local model, and
switches drawing on with it: `sd-cli` runs that model per picture, so the build just unpacked
draws on the next request with no server to start — the same choice `Use for drawing` makes
for a set. The managed server is deliberately not the target — it waits for a Start that the
install does not press (`StartWithApp` is opt-in), so naming it would fail the next picture,
and a setting that already asks for that server at launch keeps it. A set with no local model
keeps its kind, because a switch would stop a working setup to point at nothing, and a server
that was already running keeps its process, stopped from the Images panel's own row. What the
card does claim is the build: the
unpacked folder's own libraries are read back (`images.AcceleratorOf`), and an archive that
landed without a Vulkan backend is refused rather than recorded as a graphics-card setup.

**The card offers the newer release, and installs it under the release's own checksum.** One
request goes to `api.github.com` for the project's newest release (`images.SDReleaseURL`), and
its tag is compared with the build in use by its own number (`images.ReleaseNewer`): the
folder's own token when it names one, the pinned table's tag otherwise. A later tag gets a
line and a button, and the button installs that release's Vulkan archive — its name, size and
digest come from the release document (`images.SDRuntimeReleaseBuild`) and are checked exactly
as the pinned row's are, so the download runs through the same install code. The comparison is
by build number and not by tag text because upstream prunes old tags: a tag that is merely
different is not newer, and the card stays quiet rather than say something wrong. A release
that lists the file without a digest is refused (`ErrSDNoDigest`) rather than downloaded
unverified, and a lookup that could not be made is its own sentence, so "nothing newer" and
"could not ask" never look the same. The reading is cached for an hour, because the card is
read every time the store opens and GitHub allows 60 unauthenticated requests an hour.

**A superseded build is removable, and the card says what it takes.** One install is one
folder (`<dataDir>/sd/<tag>-<accelerator>`), so every upgrade leaves the previous 46 MB
behind. The card reads that: `Installer.Stale` counts the folders the settings do not point
at and their bytes, and `RemoveOldSDInstalls` deletes them and answers what came back, which
the shelf shows as the freed size. Only a folder directly under the engine's own directory is
a candidate, the one in use is never one of them (nor the folder holding a path the settings
name), and nothing is offered or removed while a download runs, because the folder being
written there is not stale yet.

**Neither reading is filled in when the folder is silent.** The card has a sentence for each
of the four states the readings can be in — build and backend, build only, backend only,
neither — because "CPU" used to stand in for a missing backend, which is a claim about the
processor that a folder whose libraries name nothing does not make.

**The version it prints is read from the folder, not from the table.** `images.BuildTokenOf`
takes the release token out of the installed folder's own name — this app's
`<tag>-<accelerator>`, or the wrapper directory an unzipped archive keeps — so a hand download
of a later release is printed as that release, and a folder whose name says nothing gets a
sentence that claims only the backend. `Version` still describes the archive the button would
fetch; the card prints `Build`.

**FLUX 3 is the row that draws from a caption.** Its checkpoint was trained on full scene
descriptions, so `internal/images` gives it a profile with a caption default (`IMAGES.md`
§9): the chat model that is already loaded writes that caption on the request of the draw
tool, and the picture is drawn from it. The row therefore installs **no prompt upsampler** —
BFL's own is 18.8 GB, a second model larger than this whole set, and it is the one part of
BFL's recipe this app replaces rather than ships. A failed caption does not fail the draw:
the request is drawn as typed and the result says so.

The Q8_0 builds are deliberate: they are the closest either publisher offers to the bf16
files the `sd.cpp` guide draws, and the transformer is 5.6 B, so a smaller quant saves little
of what this row costs.

**The token is the gate's half of the store.** `black-forest-labs/FLUX.1-schnell` puts its
`ae.safetensors` behind a licence and answers `401` anonymously (measured 11 December 2026),
as does `black-forest-labs/flux-3-image-klein` for its own `ae.safetensors` on the same day,
while its **file list is public** — which is why the row still resolves and still shows its
parts, and why the token is needed by the download and by nothing else. A token saved in the
store (`SetHFToken`, the store's own field) is a secret: it lives in `internal/secret` under
`config.HFTokenKeyName`, never in the settings blob or the bridge, which only ever reports
`hfKeySet`. It is sent as `Authorization: Bearer …` on every Hub request — search, tree and
download, because the shelf and the queue share one client — so it also buys the higher rate
limit an account gets. The client drops the header on any redirect to another origin, so it
cannot reach a file host, and an empty save removes it. Until one is saved, a gated row's
Install is disabled and says why (`hub.needsToken`); with one saved the download uses the
account that token belongs to. A `?` beside the field carries the way to get one — an account
on huggingface.co, then Settings → Access Tokens and a read token — because the page that
hands a token out is not guessable from the store, and a user who needs one is exactly a user
who has never done it. It is a `title`, the same as every other hint in this window.

**The folder is its own.** Parts install to `<dataDir>/image-models/<org>/<repo>/<path>` —
beside the chat models and never inside them. `hub.InstalledModels` lists the models folder
with `ScanModelFolder`, which lists every non-projector `.gguf`: a diffusion transformer and
a Qwen2.5-VL encoder would appear in the chat picker as models llama.cpp is offered and
cannot start. That separation covers the shelf only. A diffusion GGUF downloaded from the
search box still lands in `<dataDir>/models`: a search result names no folder, and
`StartHubDownload` falls back to the models root, so the chat picker still lists that file as
a model llama.cpp cannot start.

**A set's progress is its parts'.** One click starts one `StartHubDownload` per file, and
the queue runs them one at a time: a three-file row spends most of its life queued behind
itself. The shelf is handed the queue the store mounted, so each part's line shows that
row's state badge, its bytes done of its size, a bar, and Pause, Resume and Cancel. This is
the one surface that names those rows by role instead of by file name; the queue panel
beside it shows the same rows. Pause keeps the `.part`, Cancel deletes it, and Resume
continues from the bytes on disk — the queue's rules, not the shelf's. The shelf reads the
disks again when its own parts stop moving, so a finished set turns into `Use for drawing`
even while the rest of the queue is still busy with a chat model.

**The panel shows the press at once.** `ApplyHubImageSet` answers the settings it stored, and
the shelf adopts that answer into the window's copy (`useStore.setState`), which is what
Settings → Images builds its draft from. The engine card's reading does the same on a
condition rather than from the press: the download outlives the click, so the copy is taken
again whenever the status names a folder the window does not have, which is the moment the
install has written it. An uninstall reads the settings again because it answers bytes. The
window holds one copy of the settings, loaded at start: a press that saved on the Go side and
left that copy alone worked, and looked exactly like a button that did nothing.

**The row says how it will draw.** `HubPictureSets` resolves an installed row's diffusion
part through `images.PipelineFor`, the same call the Images panel makes for the configured
model, so the shelf prints the CFG and sampler the draw will use (`IMAGES.md` §9.5 has the
numbers). Only an installed set shows the line: before the download the only evidence is a
file name, and a sentence that read the same either way would hide which claim it is. An
empty profile name means nothing identified the file (a checkpoint set has no pipeline to
read), and a step count of 0 means the profile claims none; the view leaves that number out
rather than inventing one.

**One click finishes the job.** `ApplyHubImageSet` resolves the row again, refuses if a part
is not on disk, replaces the whole model group in `ImageSettings` (a carried path from the
previous set would be loaded beside the new one), selects `sdserver`, clears `Pipeline` to
"infer", turns generation on, and saves through `SaveSettings`. It starts nothing: a
multi-gigabyte model is the user's memory to spend, and the Images panel's Start button is
where that decision lives. Size, steps, sampler and negative prompt are untouched, because
none of them is a property of the model.

**An Uninstall takes the settings with it.** `HubUninstallPicture` deletes every file the row
names, prunes the folders it emptied, and then blanks the `ImageSettings` fields that held
one of those paths. Without that the panel would report a model that is gone, and the next
draw would fail on a path that no longer exists. It compares whole paths against that set's
files, so uninstalling one set cannot unconfigure another, and every other control is left
alone: an Uninstall is not a settings reset.

**Install needs the Hub; the apply and the Uninstall do not.** The file names come from its
tree and the table does not store them, so the download needs a connection. Writing the
settings and deleting the files do not: when the shelf read the set as installed, it wrote
down what its parts are in `<pictureRoot>/.picture-sets.json` (`hub.RememberPicture`), and
`pictureByID` falls back to that record when the Hub cannot be reached, so both the apply
and the uninstall work from the disk. With no connection the shelf itself is drawn from the record as well, so the
installed sets stay visible and both buttons stay reachable; a set that is not installed is
absent then, because nothing can be done to it.

**The record keeps names, and the folder wins.** It holds the role and the repository path
of each part — no sizes, no digests — and every use re-reads the disk: the row's sizes are
the figures on the disk, a recorded file that is gone leaves the set out (`RecordedPicture`
returns false), and a set the folder no longer holds is removed from the record by the next
shelf read (`hub.ForgetPicture`). When the Hub *can* answer, a shelf read rewrites the record with the tree's names but keeps
a part whose file is still on disk, and an uninstall merges the two
(`hub.WithRecordedFiles`), because a publisher who renamed a file must not orphan the copy
that was installed. The record cannot add a set to the shelf that is not on the disk:
`PictureInstalled` is always the disk's answer.

**Placement is simpler than §4's, on purpose.** The set's bytes against the free device
memory: `fits`, `cpu`, or `unchecked`. No `VRAMMargin`, no `KVReserve`, no
`SuggestForModel` — those describe llama.cpp's experts and its KV cache, and a diffusion
transformer has neither. A `cpu` row is still installable; `--offload-to-cpu` is how it runs.

**Nothing cross-repository is ever inferred.** A same-repository part is found by the row's
pattern; a file in another repository is only ever the one a row names. `internal/images`
can still repair a *profile* from the weights — that is how the model draws, not which
files it needs — and a set's profile is left to that reading.

**Maintenance is §7.4's, applied to parts.** Patterns, sizes read from the tree, a `Since`,
and a live test (`pictures_live_test.go`, `KICHAT_LIVE=1`) that resolves every row and
fails on any part whose pattern matches nothing. That test matters more here than for a chat
row: a set's VAE is in a different repository, so no other mechanism can find it again.

**A row is checked on its own, and a row that fails is left out.** Each row is resolved
against its own repositories, so one failed tree call or one publisher's rename costs that
row and nothing else: the shelf draws the rows that resolved. A failed row is dropped rather
than drawn with no parts, because half a set downloads perfectly and draws grey mush, and a
row with no parts has no button a user could use. When the set is installed on this machine
the record draws it instead, buttons and all, even with no connection; that is the only case
in which a row the Hub could not answer for still appears. The live test is what catches the
rot before a release does: a row that names a file nobody can fetch is a row nobody can
install.

The panel's own door is beside the model fields in Settings → Images (`Get a picture model
in the store`), which switches to the store's Pictures tab rather than duplicating it.

## 8. The bridge

A new `api_hub.go` (the store is a domain of its own, like `api_peer.go` and
`api_images.go`):

| Method | Answers |
| --- | --- |
| `HubSearch(query, sort, limit)` | repos: id, downloads, likes, lastModified, gated, tags |
| `HubRepoFiles(repo, revision)` | one entry per GGUF: name, size, sha256, plus the projector and DFlash drafter candidates |
| `HubInspect(repo, revision, path)` | the header probe: architecture, block count, experts, active experts, MTP heads, suggested layers |
| `HubRecommendations(freeVRAM, totalVRAM)` | the curated rows for a tier, each already resolved against the tree — built in 0.9.0; the tier comes from `totalVRAM`, placement from `freeVRAM`; returns the tier floors too, so the view can offer the others |
| `StartHubDownload(repo, revision, path, targetDir, withProjector)` | starts or resumes |
| `PauseHubDownload(id)` / `CancelHubDownload(id)` | pause keeps the `.part`; cancel deletes it — both act on a split set as a whole |
| `GetHubStatus()` | the queue: per row state, bytes done/total, speed, error |
| `SetHFToken(token)` and `GetSecretStatus().hfKeySet` | the token goes to the secret store, and only its presence ever comes back |

Return-type traps that are already known here: **a nil Go slice marshals to `null`**, so
every list is built with `make(..., 0, n)` and pinned in a root-level test, the way
`runtime_status_test.go` pins the runtime's. Progress is polled, so `GetHubStatus` is
cheap and must not do network I/O.

Built in v1 (`api_hub.go`, `api_hub_test.go`): `HubSearch`, `HubRepoFiles`,
`StartHubDownload`, `PauseHubDownload`, `ResumeHubDownload`, `CancelHubDownload` and
`GetHubStatus`; `HubRecommendations` followed in 0.9.0 and keeps the same rule about
nil slices — an unmeasured machine's groups and every tier list are `[]`/non-null.
`SetHFToken` came with the gated FLUX row (§7.5), and it is the one method here that writes
a secret rather than reading one. Three deliberate departures from the table above: `StartHubDownload`
takes no `withProjector` — a projector is one more file, so the view starts it with its
own row and its own pause — `GetHubStatus` carries no speed, because the engine keeps a
byte count and not a rate, and the rows are the bridge's own types rather than `hub.Repo`
and `hub.Status`: `LastModified` crosses as unix seconds so the view formats a date, and
`state` as a plain string the view looks up in its dictionary. The generator is the other
half of that reason — it resolves a field to its type's own name, and `hub.State` is a
named string it would reference without emitting. A file's `projector` flag comes from
`runtime.IsProjector`, the same rule the local folder scan uses, so a repository and a
downloaded folder classify a name the same way (`mmproject-7B` is a model). Not built:
`HubInspect` (needs the header probe) and the token calls.

The picture shelf's three methods live in `api_hub_pictures.go`: `HubPictureSets(freeVRAM)`
(each row resolved and its parts listed, with the folder each one lands in),
`ApplyHubImageSet(id)` (writes the settings, answers them) and `HubUninstallPicture(id)`.
All three take an id or a number and **never a path**: the paths come from the Hub's tree
and the app's own root, so the window cannot name a file to delete. `HubPictureSets`
follows the nil-slice rule — an empty shelf is `[]` — and a row whose pattern has rotted is
dropped rather than offered.

New strings go into `frontend/src/lib/i18n.ts` in `de`, `en` and `zh`: at least
`nav.store`, `hub.search`, `hub.pasteLink`, `hub.fits`, `hub.expertsInRam`, `hub.cpuOnly`,
`hub.notChecked`, `hub.activeParams`, `hub.install`, `hub.pause`, `hub.resume`,
`hub.cancel`, `hub.cancelKeepHint`, `hub.savingTo`, `hub.changeFolder`, `hub.startHere`,
`hub.recommendedFor`, `hub.showAllTiers`, `hub.needRuntime`, `hub.needPrism`, `hub.why.*`,
and the `settings.managed.findModels` label on the managed card.

## 9. Where the code goes

| Piece | Where | Notes |
| --- | --- | --- |
| HF client, search, tree, digests | `internal/hub/client.go` | `/api/models`, tree, resolve; `User-Agent` names KiChat; one 429 retry; cursor pagination; LFS `sha256` |
| Where a file lands | `internal/hub/target.go` | `<dir>/<org>/<repo>/<path>`, and the names a filesystem refuses |
| Resumable download and the queue | `internal/hub/manager.go` | `.part`, `Range` + `If-Range`, digest while copying, one slot, pause/cancel |
| Queue persistence | `internal/store/hub.go`, migration 17 | `hub_downloads`, including the `etag` §16 explains |
| Remote header read | `internal/runtime/gguf.go` | new export `ProbeGGUFBytes([]byte)`; suggest arithmetic stays `SuggestForModel` |
| Recommendations | `internal/hub/recommended.go` | the table in §7, the tier rule and the per-asset resolution; `recommended_test.go` offline, `recommended_live_test.go` under `KICHAT_LIVE=1` |
| Picture sets | `internal/hub/pictures.go`, `api_hub_pictures.go` | the table, roles and cross-repository resolution of §7.5; `pictures_test.go` offline, `pictures_live_test.go` under `KICHAT_LIVE=1` |
| Picture shelf | `frontend/src/components/store/StorePictures.tsx` | the Pictures tab of §7.5: a row per set, its parts by role with each part's own progress and Pause / Resume / Cancel, Install / Use for drawing / Uninstall; owns its own read of the shelf and draws the queue it is handed |
| Bridge | `api_hub.go`, `api_hub_pictures.go` | §8 |
| Sidebar button | `frontend/src/App.tsx` | `view === 'store'`, count badge |
| Store UI | `frontend/src/components/store/StoreView.tsx`, `HubSearch.tsx`, `HubRow.tsx`, `Downloads.tsx` | one component, `embedded` prop for the overlay |
| State | `frontend/src/store.ts` | `hub` slice: queue, search results, probe cache |

The dependency direction is one-way: `hub` imports `runtime` for the GGUF probe and the
suggestions; `runtime` never imports `hub`. That keeps "a vendor fact in one place" —
llama.cpp's header layout and placement arithmetic stay in `internal/runtime`.

## 10. What is stored

Almost nothing, on purpose:

| What | Where | Why there |
| --- | --- | --- |
| Destination folder | `Runtime.ModelDir` / `ModelDirs` | already exists, already remembered, already what the panel scans |
| Download queue | `hub_downloads` (new migration) | must survive a restart; the `.part` file holds the bytes |
| File hashes for update checks | `hub_file_digests` (new migration) | avoids rehashing unchanged models; size and modification time invalidate each row |
| HF token | `internal/secret`, name `hub:huggingface` | never in the settings blob, never in the window, never in a log |
| Everything else | nowhere | what is installed is what is in the folder |

No settings migration is needed: settings are decoded over a fully populated default, so a
new field is simply absent on an older blob. No field changes type.

## 11. The trust boundary

- **A token is optional and opt-in.** It buys gated and private repos and a higher rate
  limit; without one everything public works. `401`/`403` becomes one sentence and an
  *Open huggingface.co* button, not an error dump.
- **The token goes to `huggingface.co` and nowhere else.** `/resolve/` redirects to a CDN
  (302, or 307 for Xet); the HTTP client must not carry `Authorization` across that
  redirect. This gets a test, not an assumption — a leaked token is silent.
- **Nothing is executed.** A GGUF is data. It is still parsed by our code and by
  llama.cpp, so sizes and digests are verified before the rename, and a mismatch refuses
  rather than replacing a working file.
- **No background downloading.** Recommendations are a shelf, not a push.
- **No usage reporting.** The only outbound requests are the ones a search, an install
  or an update check needs.

## 12. Failure modes

| What happens | What the user sees |
| --- | --- |
| Repo gated, no token | "This repository needs access on huggingface.co" + open page |
| 429 | "Hugging Face is rate-limiting — retrying in Ns", then the retry |
| Pattern in a recommendation matches nothing | the row is gone; a trace event records it |
| Header probe fails | placement reads *not checked*; Install stays available |
| Disk full at start | refused with both numbers, before the first byte |
| Disk fills during a download | paused, with the sentence and the bytes kept |
| File changed upstream mid-download | `If-Range` forces a full body, so the result is one whole file |
| App quits mid-write | paused on next launch, bytes re-read from disk, Continue |
| `.part` deleted behind the app's back | Continue becomes a fresh download |
| Digest mismatch | `.part` discarded, the row says verification failed |
| Model installed but runtime absent | prerequisite line offers the 17.8 MB build |
| Update check's repository unreachable | that repository's rows stay listed without an update; other repositories still check |
| Ternary pick with the wrong runtime | the row offers the source switch before downloading |
| Model bigger than VRAM | labelled, never hidden; install still allowed |

## 13. Scope

**v1** — sidebar view + overlay, search and paste-a-link, quant list with placement and a
recommended quant, resumable verified download with pause, queue, downloads rows, landing
in the scanned folder, GGUF only, no token. Shipped.

**v1.1** — the recommendation table for the measured tier, the mixture row in its own
group, the ternary pick marked as needing the PrismML build, and "Show all tiers"
(§7.3a). Shipped in 0.9.0.

**v2** — the token for gated repos, "already on disk" matching across LM Studio folders,
the CPU-tier rows of the table, and multi-file (split) GGUFs so the 96 GB+ pick can join.
The split work is the one item here that changes the engine rather than the table, so it
is specified below.

**v3** — MLX snapshots for Apple silicon (same engine, whole-tree layout: `config.json`,
tokenizer files, safetensors shards; `MLXScanFolder` already lists snapshots), and
*"your peer already has this model"* through `documentation/PEERS.md` — the one
recommendation no website can make. The installed-GGUF update check (§6.8) shipped early.

**In the tree, not yet released** — the picture shelf of §7.5: four curated image sets, one
of them gated behind a Hugging Face licence that needs a token, installed into
`<dataDir>/image-models`, with one action that writes them into the image settings, and a
record of what was installed so a set can still be deleted with no connection. It waits for
the next release; it is not in one.
Diffusion checkpoints used to be on the "deliberately not done" list; what replaced that
rule is curation rather than a downloader — a row names every part, and the folder is the
app's own rather than the A1111/Forge library the user set up.

**Deliberately not done** — a remote recommendation feed, auto-download, ranking by HF
downloads or likes (it answers "what is popular", not "what runs here"), datasets,
Spaces, a free-form checkpoint browser for the A1111/Forge libraries, any model format
neither runtime can load, and **installing a picture set offline**: the file names come from
the Hub's tree and the table does not store them, so the download needs a connection. Only
the delete and the apply for a set already on disk work without one (§7.5).

### 13.1 Multi-file (split) GGUFs

The 96 GB+ pick (`unsloth/Qwen3.8-Flash-Next-GGUF`, three or four shards) and
Qwen4-35B-A3B (§7.3) are both published as shard sets, and the engine installs one file
per row. What it takes, in the order it matters:

**One row, several files, derived from names.** After a pattern matches, expand to
`^(.+)-(\d{5})-of-(\d{5})\.gguf$` in the same directory: same prefix, same `of-MMMMM`,
indices 1..N with no gaps. `Pick.Path` stays index 1 — it is what `-m` gets, what the
folder lists and what a display name comes from — `Pick.Size` becomes the sum, and
`Pick.Files` carries the rest with size and digest. Deriving from the names rather than a
count in the row means a re-split upstream needs no table edit; a set that crosses
directories is refused, not merged.

**The queue stays per file; the view becomes per set.** `Add` is idempotent per
`repo:path` already, and `Range` + `If-Range` + ETag + `.part` give per-shard resume with
no change. New: a set key on the request and status (repository plus prefix), summed
progress and `filesDone`/`filesTotal` in the bridge, and pause/resume/cancel that mean the
set — pause the active shard and mark the rest, resume every unfinished shard in order,
and **cancel deletes every part and every finished shard**, because a set minus one file
is tens of gigabytes that cannot load. The confirmation names the sum, which is §6.2's
cancel rule applied to the whole.

**"Installed" becomes a disk check.** A finished download deletes its row (§6.4), so
completeness is: every path present, at the tree's size, no `.part`, all from one
revision. A partial set must read as incomplete in the row and in the folder list, not as
a model that dies at load with *expected N shards*.

**The start line only changes for a shard that moved.** llama.cpp loads the siblings itself
once shard 1 is named and the rest sit beside it (`additional N GGUFs metadata loaded`), so
`supervise.go`'s single `-m` stands for a set installed whole. A file that is not there is
named with `--shard` instead, which is all phase 4 below adds — the engram folder's copy of
the shard. What changes for every set is the folder scan: `ScanModelFolder` lists every
non-projector `.gguf`, so shard 2+ would appear as its own model. It needs `IsShard`
(`-\d{5}-of-\d{5}\.gguf$`), listing only the first shard present, and a display name without
the shard suffix. It reads the engram folder as the second place a set's shards can be, so a
set with its table on another disk is one model rather than an incomplete one that vanishes
from the list.

**The lazy shard is a placement question, not a size one.** Qwen4's second file is its
20.5B-parameter n-gram table (`per_layer_token_embd.weight`, 11.52 GB), which llama.cpp
reads from disk per token under `--lazy-mode auto`; Unsloth's `UD-Q4_K_M` is 23.66 + 11.52
= 35.18 GB on disk and about 24.1 GB resident. A pick therefore needs two figures: `Disc`
(all shards plus projector — the download and the free-space check) and `Resident` (what
`placementFor`, `KVReserve` and `OverSystemRAM` use), with `LazyBytes` named in the row's
text ("11.5 GB read from disk per token").

How the engine learns which shard is lazy, in order of honesty:

- **the shard's GGUF header**, read with a ranged request (`runtime.ProbeGGUFBytes`
exists; `HubInspect` was never built): a shard whose tensors are only
`per_layer_token_embd` is lazy-capable, which is the property llama.cpp keys on and needs
no vendor fact in the table;
- **a `Lazy` pattern on the row** (`*-00002-of-00002.gguf`) with the measurement in its
comment — cheaper, but unverified until the live test checks it, and wrong for any set of
ordinary shards;
- **llama.cpp's `--ple`/`--shard`** (PR #31185), which lets the table be its own file
named at start — shipped in phase 4 for a table installed outside the model's folder, and
never as the way the figures are decided: it is a second start-flag surface and a
non-standard layout, and it does not avoid the multi-file install, so the declared shard
still names which file is lazy.

The start keeps that table in system RAM, which is the reading the row's figures depend on:
`runtime.LazyTableSize` asks the set's last shard for a `per_layer_token_embd` tensor, and a
start that finds one passes `-ot per_layer_token_embd=CPU`. Without it, the row's 13.96 GB on
a 16 GiB card plus an 11.5 GB table is a start that asks for more VRAM than the card has —
on ROCm that stalls the desktop instead of failing cleanly. A user's own `-ot` naming that
tensor wins, and asking the build for the lazy path itself (`--load-mode mmap --lazy-mode
on`) is still left to its default. What the start does when the card cannot hold even the
pinned model is the runtime's business: see the memory check in `documentation/LLAMACPP.md`.

**Phasing.**

1. *Install only* — shipped in 0.9.1: set expansion in `Resolve` (`shardSet`, derived from
   the names so a re-split needs no table edit), `Pick.Files` and one download per shard
   from the shelf, `IsSplitShard`/`ShardSetSize` in the folder scan (one row per set, at
   the set's size, and nothing at all for a set with a shard missing), and the live test's
   set assertion, and set-wide pause, resume and cancel in the queue (§6.2): one click
   stops or resumes every shard, and a cancel deletes the finished shard too, which is the
   file the folder scan was hiding. **Not** shipped: the disk pre-flight (§6.7 still claims
   one; the engine has none, and a full disk costs a resume rather than data).
2. *Lazy placement* — shipped in 0.9.1 as a **declared** shard
   (`Recommendation.LazyShard`) with `Resident`/`LazyBytes` on the pick and
   `residentBytes`/`lazyBytes` on the bridge, rather than the header probe: Unsloth's
   engram is the last shard of every set it publishes, and the live test fails when the
   count stops matching that. A shared standalone table (`TablePattern`, ISTA-DASLab's
   `ngram/…-Q8_0.gguf`) is the same idea without a shard count: it is matched by name
   token and marked `Lazy` directly. The probe remains the honest way to know without a
   vendor fact, and is what a second publisher would need.
3. *The rows themselves* — Qwen4-35B-A3B at 16 GiB shipped in 0.9.1; Flash-Next is §7.3.
4. *The ledger on another disk* — shipped in 0.9.1: `Runtime.EngramDir` (Settings →
   Backends → *Engram folder*) moves the lazy shard's download there, under the same
   `<org>/<repo>/<subdir>` layout, and only that file (`HubPick.EngramDir`, `targetDir` on
   the lazy entry alone — the weights have to stay where llama.cpp looks for their
   siblings). The start then names it: `rt.Options.Shards` → one `--shard <path>` per file
   that is not beside the model (PR #31185, alias `--ple`), resolved by `managedShards`,
   which accepts a sibling without a flag and refuses by name when the shard is in neither
   place rather than loading 24 GB and failing at the end. So a 35 GB set can keep its
   11.5 GB table where the disk is faster or has room. Not shipped: showing the resolved
   shard in the model panel (it is one directory in the row's text, and a second path there
   needs three languages of new string).
5. *Shared tables* — in the tree, not released: ISTA-DASLab's Qwen4 publishes no second
   shard; `runtime.EngramTable` finds the one `ngram/` table by model tokens, treats it as
   the set's companion for the folder scan, `ModelSetSize`, `LazyTableSize` and the card
   guard, and `managedShards` names it with `--shard` on start. `HubRepoFiles` now carries
   the expanded `InstallSet` so a repository row installs the weights, shared table and
   projector together, skipping parts already on disk.

**Risks.**

- **A partial set looks installed** — shard 1 on disk, shard 2 failed. The folder scan must
  not list it as a model; the row says which files are missing.
- **Cancel orphans or over-deletes** — 60 GB of shards after a cancelled 96 GB set, or a
  finished shard removed when the user only wanted to stop. Cancel removes the set; pause
  never does.
- **No disk pre-flight exists** — the summed check is part of this work, not an assumption;
  a set that runs out of room at shard 3 leaves the first two behind.
- **Revision mixing** — shard 1 from `main` weeks ago and shard 2 from a tag is a set
  llama.cpp refuses. All shards must share a revision, or the set is re-fetched.
- **Re-split upstream** — the count in `of-MMMMM` changes, so the set is re-derived on
  every resolve and a finished-but-mismatched set is re-fetched from sizes, not rows.
- **Half-migrated figures** — `Size` means "download" in the queue and "resident" in
  placement today; every test asserting `Size`/`OnCard`/`InRam` needs its meaning recorded,
  or the shelf quotes one number with the other's meaning. This is the silent one.
- **A wrong lazy claim understates RAM** — the dangerous direction for `OverSystemRAM`;
  header detection and a live assertion on the shard's tensor set are what make it safe.
- **The store's file list** — was a risk; fixed. `HubRepoFiles` carries the complete
  `InstallSet` (`Files` and `EngramDir`) and per-part installed flags, so a repository row
  installs its shards, shared table and projector in one click. File rows remain one per
  GGUF; a split shard row installs its whole set, while a table or projector row installs
  only that file.

## 14. How this is verified

- **Offline, `httptest` fake hub.** The pattern `internal/runtime`'s tests already use:
  build the archives and serve them, so no check downloads anything real. Covers: tree
  pagination, LFS digests, `Range`/`If-Range` (including the changed-file 200), `.part`
  naming and the rename, resume after interruption, cancel deleting the part, one slot
  and the queue order, disk pre-flight, and the redirect that must not carry the token.
- **Header over HTTP**: a real GGUF's first megabyte, truncated at every awkward offset,
  must yield the same `GGUFInfo` as the file probe.
- **Root-level bridge test** for `GetHubStatus` and every list: empty must be `[]`, not
  `null`.
- **Live test** (`KICHAT_LIVE=1`): every recommendation row resolves, every pattern
  matches, every `Needs` still holds. A skip is not a pass.
- **`tools/uiharness`** states: empty store (no runtime, no folder), recommendations with
  a measured tier, a download in progress, paused, verification failed, gated repo. The
  mock needs the `hub` bindings, or the console says `unmodelled binding called`.
  The picture shelf is reached through the store's **Pictures** tab; `?pictures=installed`
  draws it after an install (Use for drawing, Uninstall), `?pictures=broken` makes the
  apply answer `hub.pictureIncomplete`. `?hftoken=1` starts with a Hugging Face token
  saved, so the gated FLUX row's Install is enabled. `?vram=<gb>`
  supplies the free-memory figure the placement is measured against. The three picture
  bindings are modelled in the same mock — `HubPictureSets`, `ApplyHubImageSet`,
  `HubUninstallPicture` — because the tab calls all of them.
- **Not tested by any of this**: whether a 20 GB install looks right while it happens.
  That is a live run on a real machine, and the doc says so rather than implying a green
  suite covers it.

## 15. Open questions

1. **Tier boundaries** — the README's (4–6, 8, 12, 16, 24, 48–64, 96+) or wider, so a
   10 GB card is not pushed into the 8 GB row? The free-memory figure picks the row, not
   the card's nominal size, so this is only about where the boundaries sit.
2. **"Start here" once the folder is not empty** — keep it collapsed to one line
   ("Recommended for your machine · 3 picks"), or hide it entirely? The first-run screen
   needs a shelf; an established user needs a hint.
3. **The button's name** — `Store` next to `Settings` may read as a general store; *Models*
   / *Modelle* / *模型* is plainer and matches the job. The reason to settle it early is
   that it is the one string every user sees before they have used anything.
4. **System RAM** — state the requirement (today) or read total RAM per platform
   (`/proc/meminfo`, `GlobalMemoryStatusEx`, `sysctl hw.memsize`)? The judgement is only
   worth making once it can be made.

## 16. What building v1 changed

The v1 engine — `internal/hub` (client, tree, queue, resumable transfer), the
`hub_downloads` migration and their offline tests — was built after this document was
written. Six things here were wrong or incomplete, and the code is what settled them.
Where the two disagree, this section is the correction.

| § | Said | Turned out to be |
| --- | --- | --- |
| 6.4 | the row is repo, revision, path, size, digest, target, bytes, state | it also needs the response's **ETag**. `If-Range` is the only thing that stops a resume splicing two versions of a file together, and the validator has to survive the pause — a download that forgets it is a 12 GB file that hashes to nothing. |
| 6.2 | the states include `verifying` | there is no such phase to show. The digest is computed **while the bytes arrive**, and on a resume the part's prefix is rehashed once before the transfer continues, so the end of a download is a size comparison, a digest comparison and a rename — milliseconds. The engine has queued, downloading, paused, failed and done. A window that wants a "verifying" line has to invent it; better not to. |
| 6.4 | "any row still marked downloading becomes paused" at launch | **every** unfinished row does, queued included. A queued row that starts itself when the app opens is a 20 GB download nobody asked for at that moment, on a connection that may be metered. Continuing it is one click, with the bytes already on disk. |
| 6.4, §5 | a done row is kept | a finished download **deletes its row**. The folder is the truth; the queue is what is *not* finished, and a `done` row would either lie after the file was moved or accumulate forever. The engine keeps the item in memory for the session so the window can say a download it was watching ended. |
| 11 | the token must not cross the resolve redirect | true, and **not** what `net/http` does by itself: Go compares redirect destinations by hostname *without the port*, so a CDN endpoint on another port is "the same host" and keeps `Authorization`. The client compares scheme and host-with-port itself, and a test asserts the header is gone. |
| 3 | `<org>/<repo>/<file>.gguf` | a repository path that has directories keeps them (`sub/model.gguf` lands under `sub/`). Flattening to the base name would let two files of one repository overwrite each other, and a store that loses a 4 GB file to a name collision is worse than one extra directory level. |

Two vendor shapes the document did not record, found while writing the client:

- **`gated` is a union** — `false` for an open repository, `"auto"` or `"manual"` for one
  whose card must be accepted — inside one response array. Decoding it as a bool fails the
  whole listing at the first gated row.
- **A tree page's `Link` header repeats the query** with a cursor rather than carrying
  only the cursor, so the next URL is followed as it arrives and not rebuilt. 1 000
  entries per page, confirmed.

Two decisions the engine made that the document left open:

- **The queue's id is `repo:path`, without the revision.** Two revisions of one file write
  to the same local path, so a key that included the revision would let one download
  overwrite the other's bytes. `Add` is idempotent on it: a double click, a reopened
  overlay and a retried call all return the row that already exists. The exception is a
  **finished** row, which stands for the bytes it verified rather than for the name: a
  request naming another revision, folder or digest is downloaded again over the old file
  (same row), because `main` moves and a re-uploaded model keeps its path.
- **A rate limit gets exactly one retry** — `Retry-After` if it names a wait, two seconds
  if it does not, capped at thirty. A loop against a 429 is how a client earns a longer
  ban, and the user pressing the button again is a better signal than a machine doing it.

The bridge also closed one gap the engine left open by design: `StartHubDownload` with no
folder uses `<dataDir>/models`, so the view never has to know where models belong, and
`GetHubStatus` reports that folder as `dir` for the one sentence that says where a
download is going.

§3 is built: `defaultModelDir()` falls back to `<dataDir>/models` when that folder is
there, and `ModelFolders()` offers the same path last as its own `store` entry with an
honest `Exists` — so the empty field never scans a folder the row cannot click, and a
model fetched from the Hub is one chip away. A remembered folder that happens to be that
path stays the user's own `custom` entry instead of becoming a second one.

Two answers the bridge will read that the states list does not show: a **cancel** returns
a snapshot marked `cancelled` — the item and its row are already gone by then, and a
snapshot still saying "downloading" would be a lie — and a queue that has been **closed**
refuses new work with an error rather than holding a row that can never run.

Built since this document was written: the engine and its bridge (`internal/hub`,
`api_hub.go`, §8), the sidebar view (§2, `StoreView.tsx`), §2's overlay in
Settings → Backends (`StoreOverlay.tsx`), and the count on the sidebar button. The two
surfaces share `StoreBrowser`, `StorePictures` and `StoreQueue` rather than one being a
copy of the other.

The count is a shared number plus a conditional poll, not a timer in the sidebar: the
surface that is open publishes how many rows are queued or downloading, and the sidebar
polls only while that number is above zero and no store view is open to see the end
itself (`useHubDownloadCount` in `StoreQueue.tsx`). Idle means no timer at all. A paused
row is not counted — work, not a decision.

One gap in this section's own claim, found on the first machine that used it: §1 says a
store download lands where the folder scan already walks, and that is true of the folder —
but the picker walks **one** folder, and `defaultModelDir()` prefers a remembered one. With
LM Studio installed, a downloaded model was in `<dataDir>/models`, listed by the store, and
absent from the picker. The picker now reads KiChat's folder beside its own (§2 and §3
above); the Go side did not change, because the folder was never the lie — the one-folder
assumption in the picker was.

Built since: the recommendation table (§7). It reads one tree per row and nothing is
cached — two or three requests for a shelf drawn on the store's first screen, not on a
keystroke — and it resolved its own rows against the Hub when it was written, which is
what made the repository names honest: `Qwen/…-GGUF` answers `401` to an anonymous tree
call, so the picks name the `unsloth` mirrors wherever the Qwen org is gated, and
`gpt-oss-20b` names `ggml-org`'s MXFP4 file because `openai/gpt-oss-20b` publishes no
GGUF at all.

Three things the table does **not** do, and says so rather than implying otherwise:

- **No header probe.** §4's remote `ProbeGGUFBytes` is still unbuilt, so a row's
  placement is decided by the files' sizes — the model and its projector — and the table's
  `Kind`: a mixture over the card is known to be a mixture because the table says so, not
  because the file was read. The
  suggested `--n-cpu-moe` layer count therefore comes from the model panel after install,
  not from the shelf.
- **No system-RAM verdict.** The row states how much would leave the card and stops
  there, because the app still reads no RAM figure.
- **No trace event for a vanished row.** A pattern that matches nothing is dropped
  silently; recording it needs a new allowlisted event in `internal/trace`, which is a
  change of its own.
- **No one-click source switch.** A prism pick's Install is disabled with the reason
  rather than switching the runtime source and downloading the fork in the same press:
  that would be a settings write plus a runtime install behind one button in a store
  view, and the panel that owns both is one Escape away.

Not built, and still design: the remote GGUF header probe (`ProbeGGUFBytes`, §4), §2's
other two doors (Settings' empty folder list, and the chat picker's overlay bound to one
backend and folder), and the search field's accepting of `hf.co/org/repo`, a
`/blob/main/…` URL or `org/repo/file.gguf` — today it is a plain query
string.
