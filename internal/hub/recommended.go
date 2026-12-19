package hub

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	rt "kichat/internal/runtime"
)

// The store's recommendation table, and the arithmetic that turns it into rows for one
// machine.
//
// Curated, hard-coded, shipped in the binary (documentation/STORE.md §7): a newer KiChat
// recommends newer models, and the list is part of the version rather than fetched from a
// server, because a local-first app that asks somewhere what to like has an exception in
// it from the first run. Every row is a repo and a *pattern*, resolved against the same
// tree, header probe and installer a search result uses — a pick never gets its own
// download path.
//
// This literal is the single copy of the picks. The README and documentation/STORE.md §7
// explain the tiers and point here, and neither repeats a row. Moving a pick between tiers is
// an edit to this file alone, and the reason key travels with the row. Nothing here is sized:
// the tree is the authority, so a re-upload changes the bytes and never the table (§7.4).
//
// Three fields answer three different questions, and a row the shelf draws is those
// answers plus the tree's own sizes — nothing in the window decides where a pick runs:
//
//   - Kind says what happens on a card too small for the weights: a dense model runs on
//     the CPU, slowly, while a mixture keeps its experts in system RAM and stays fast;
//   - MinVRAM says which machines a row is worth offering to. It is a floor rather than a
//     range, matched against the cards' size rather than the free figure, and the only row
//     offered above its floor is a mixture that still overflows;
//   - Needs says what an install has to bring beside the model: a projector in the same
//     click, or a runtime the machine may not have (PrismML's fork), which Blocked turns
//     into a row whose Install stays shut.

// Kind is what a pick's architecture means for where its weights can go.
type Kind string

const (
	// KindDense puts every weight on the card or none of them.
	KindDense Kind = "dense"
	// KindMixture can hold its expert weights in system RAM while attention and the KV
	// cache stay on the card — the one case where a model larger than the free device
	// memory still runs well, and the reason this app bothers with the header at all.
	KindMixture Kind = "mixture"
)

// GiB is one gibibyte, the unit the table's tiers and the free-memory figure share.
const GiB int64 = 1 << 30

// VRAMMargin is the room a pick leaves on the card beside its weights.
//
// One gibibyte, the figure llama.cpp's own `--fit` reserves. The KV cache is not in any
// number here — measured at ~62 KiB per token on a 27B (documentation/LLAMACPP.md §3.7),
// so a 32K window is another ~2 GB — and the row says so rather than pretending the
// weights are the whole footprint (§4).
const VRAMMargin int64 = GiB

// KVReserve is the context room a spilling mixture keeps on the card.
//
// A dense row that does not fit runs on the CPU, where the cache lives with it; a mixture
// keeps attention and the KV cache on the card while its experts leave, so weights alone
// are not the question — the same measurement VRAMMargin cites, ~62 KiB per token on a
// 27B (documentation/LLAMACPP.md §3.7), is ~2 GB at 32K, and a row that filled every
// usable byte with weights would install and then fail to start (a cache has to be
// allocated). Two gibibytes is that 32K window; a row needing more states the rest as
// system RAM, which is the one lever that buys cache back.
const KVReserve int64 = 2 * GiB

// TierTolerance is how far under a tier floor a reported card size may fall and still
// reach that tier.
//
// Launchers report a card's total in MiB and a driver keeps a little of it, so the figure
// is a hair under the nominal size: the reading this repo measured is 20464 MiB for a card
// sold as 20 GB (internal/runtime/devices.go), 16 MiB short, and the same shape puts an
// 8 GiB card at 8188 MiB and a 24 GiB one at 24560. Compared exactly, those sizes fell a
// whole tier and the row written for the card was never offered to it.
//
// 256 MiB is many times the largest such shortfall and a sixteenth of the smallest gap
// between floors (4 GiB), so a size can never be rounded up into a tier its card is not.
const TierTolerance int64 = GiB / 4

// Recommendation is one curated row: a repository, a pattern for the file worth having,
// and why it is on the list.
//
// Pattern is never an exact file name. Publishers re-upload with a new prefix and keep
// the quant suffix, so `*Q4_K_M.gguf` survives where `Qwen3.8-27B-UD-Q4_K_M.gguf` becomes
// a dead link; a pattern that matches nothing hides the row instead of offering an
// Install that would 404 (§7.4).
type Recommendation struct {
	// ID is stable and is the root of the row's i18n keys: "qwen38-27b".
	ID string
	// Repo is the Hugging Face repository, `org/name`.
	Repo string
	// Pattern matches a file's base name as path.Match does.
	Pattern string
	// TablePattern matches a standalone engram table's full repository path when the
	// model is one shard short of its split set and the publisher keeps one table in a
	// shared folder (`ngram/*Q8_0.gguf`). Empty means the set must be complete on its own.
	TablePattern string
	// LazyShard is the 1-based index of the shard llama.cpp reads from disk per token
	// instead of holding — Qwen4's 11.52 GB engram table, which is its whole second file —
	// and 0 when every file is held. It is what makes a row's memory figure smaller than
	// its download, so it is a fact about the publisher's layout and sits here beside the
	// pattern rather than being guessed from a shard's size.
	LazyShard int
	// MinVRAM is the tier floor in GiB. 0 would mean the CPU tier, which this table does
	// not have yet: a pick with no measured memory is a guess.
	MinVRAM int64
	Kind    Kind
	// Needs names what a row cannot deliver on its own: "mmproj" is a projector file
	// beside the model and "dflash" is its speculative-decoding drafter, and the row is
	// not offered without either (§7.3).
	Needs []string
	// Why is an i18n key (hub.why.*), because a recommendation without a reason is an
	// advert.
	Why string
	// Since is the version the row entered the list in, for the release notes and for a
	// reader who wants to know how old the taste is.
	Since string
}

// NeedProjector is the Need an install has to act on: a vision pick brings its
// projector as a second download.
const NeedProjector = "mmproj"

// NeedDrafter is the Need for a DFlash drafter beside the model: Muse Glimmer 1.5
// installs it as a second download and starts llama.cpp with it.
const NeedDrafter = "dflash"

// NeedPrism marks a pick only PrismML's fork of llama.cpp can load.
//
// Ternary quants are the fork-private GGML types `PQ2_0` and `PTQ1_0`
// (documentation/LLAMACPP.md §3), and a mainline build refuses the file rather than
// running it slowly — a runtime the user does not have, not a warning about speed.
const NeedPrism = "prism"

// Blocked returns the i18n key of the reason this pick cannot be installed, and "" when
// nothing stands in the way. prismInstalled says whether a build of PrismML's fork is on
// disk for this platform.
//
// The one place that turns a Need into a shut Install: the shelf marks the row with this
// sentence and disables the button, and neither has to rediscover that upstream's build
// refuses a ternary file (§7.3). It asks about an installed build rather than the source
// the settings name, because with per-file pins the source a model runs on is a fact
// about the file: a ternary download can be installed while the default stays upstream.
func (p Pick) Blocked(prismInstalled bool) string {
	if !prismInstalled && slices.Contains(p.Needs, NeedPrism) {
		return "hub.needPrismHint"
	}
	return ""
}

// recommended is the table itself. Order is the row order inside a tier: the pick for
// people who do not want to choose comes first.
//
// Every repository here was resolved against the Hub when the row was written: the pattern
// matched exactly one file, and the projector existed beside it. The live test
// (recommended_live_test.go) is what keeps that true; without it this list is dead links
// in about six months.
var recommended = []Recommendation{
	// The 4 GiB floor leaves about 3.2 GB usable, so every row here has to sit on that
	// card. Qwen3.5-4B and Spark-X2.6-4B both left for that reason — at 3.4 and 3.5 GB a
	// 4 GiB card reads them *CPU only* — and the comparison that replaced the first of
	// them is in STORE.md §7.2 rather than repeated here.
	{
		ID:      "lfm3-1.7b",
		Repo:    "LiquidAI/LFM3-1.7B-GGUF",
		Pattern: "*LFM3-1.7B-Q4_K_M.gguf",
		MinVRAM: 4,
		Kind:    KindDense,
		Why:     "hub.why.tiny",
		Since:   "0.9.0",
	},
	{
		// 1.10 GB of weights plus the smallest projector the repository has (0.20 GB,
		// `Q8_0`) is 1.30 GB, so the vision row fits the 4 GiB floor with room for a
		// context; it reads video as well as images.
		ID:      "lfm3-vl-2b",
		Repo:    "LiquidAI/LFM3-VL-2B-GGUF",
		Pattern: "*LFM3-VL-2B-Q4_K_M.gguf",
		MinVRAM: 4,
		Kind:    KindDense,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.video",
		Since:   "0.9.0",
	},
	{
		// The large row that still fits the floor, and the 4B a 6 GB card gets: 2.60 GB
		// inside the 3.22 GB usable, about 0.6 GB to spare.
		ID:      "spark-x25-4b",
		Repo:    "XHToken/Spark-X2.5-4B-GGUF",
		Pattern: "*Spark-X2.5-4B-Q4_K_M.gguf",
		MinVRAM: 4,
		Kind:    KindDense,
		Why:     "hub.why.fitting",
		Since:   "0.9.0",
	},
	{
		ID:      "ornith-9b",
		Repo:    "ornith-ai/Ornith-1.5-9B-GGUF",
		Pattern: "*Ornith-1.5-9B-Q4_K_M.gguf",
		MinVRAM: 8,
		Kind:    KindDense,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.coding",
		Since:   "0.9.0",
	},
	{
		// A 27B in 6 GB, and the one row on the list a mainline build cannot load at
		// all: ternary quants are the fork's private types (documentation/LLAMACPP.md §3,
		// measured on the installed build). The 2.5 build's 5.99 GB `PTQ1_0` and its
		// 0.63 GB projector are 6.62 GB, inside the 7.5 GB an 8 GiB card leaves, where the
		// 7.25 GB `PQ2_0` and its projector would be 7.88 GB and miss the tier. The 4 GiB
		// floor below leaves 3 GiB usable, less than either quant, so the floor is 8.
		ID:      "ternary-bonsai-27b",
		Repo:    "prism-ml/Ternary-Bonsai-2.5-27B-GGUF",
		Pattern: "*Ternary-Bonsai-2.5-27B-PTQ1_0.gguf",
		MinVRAM: 8,
		Kind:    KindDense,
		Needs:   []string{NeedPrism, NeedProjector},
		Why:     "hub.why.ternary",
		Since:   "0.9.0",
	},
	{
		// The refresh of the 2.5 row at the 4 GiB floor, one tier up because of its size:
		// `Q4_K_M` is 3.54 GB and upstream publishes no smaller quant, where this card's
		// 7.5 GB usable holds it with room for a long context.
		ID:      "spark-x26-4b",
		Repo:    "XHToken/Spark-X2.6-4B-GGUF",
		Pattern: "*Spark-X2.6-4B-Q4_K_M.gguf",
		MinVRAM: 8,
		Kind:    KindDense,
		Why:     "hub.why.agent",
		Since:   "0.9.0",
	},
	{
		ID:      "ornith-9b-q8",
		Repo:    "ornith-ai/Ornith-1.5-9B-GGUF",
		Pattern: "*Ornith-1.5-9B-Q8_0.gguf",
		MinVRAM: 12,
		Kind:    KindDense,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.lossless",
		Since:   "0.9.0",
	},
	{
		// The mixture tier: 22.1 GB of weights and a 3B active path, so the experts run
		// from system RAM while attention and the KV cache stay on the card. It is
		// listed at the 12 GiB floor precisely because its size is not its cost — a
		// table that only offered files smaller than the card would never show the
		// model this app is unusually good at running (§1, §4).
		ID:      "qwen36-35b-a3b",
		Repo:    "unsloth/Qwen3.6-35B-A3B-GGUF",
		Pattern: "*Qwen3.6-35B-A3B-UD-Q4_K_M.gguf",
		MinVRAM: 12,
		Kind:    KindMixture,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.mixture",
		Since:   "0.9.0",
	},
	{
		// Two files: 23.66 GB of weights, attention and the MTP head in shard 1, and 11.52 GB of
		// n-gram table in shard 2, which llama.cpp reads per token (LazyShard) instead of
		// holding. So it installs 35.18 GB and occupies 24.56 GB with the projector: 13 GiB on
		// a 16 GiB card beside its 32K window, 10.6 GB in system RAM. Why this model at this
		// floor, and what its 3.4B active path is worth, is §7.3's.
		ID:        "qwen4-35b-a3b",
		Repo:      "unsloth/Qwen4-35B-A3B-GGUF",
		Pattern:   "*UD-Q4_K_M-00001-of-*.gguf",
		LazyShard: 2,
		MinVRAM:   16,
		Kind:      KindMixture,
		Needs:     []string{NeedProjector},
		Why:       "hub.why.qwen4",
		Since:     "0.9.1",
	},
	{
		// ISTA-DASLab's non-uniform GSQ-RCO build keeps the same 35B MoE in a 15.54 GB
		// file and publishes one shared n-gram table for every quant in `ngram/`; the
		// Q8_0 table is 21.76 GB, so the install is 37.30 GB and the resident set with
		// its projector is 16.44 GB — 13 GiB on a 16 GiB card and only ~3.4 GB in RAM.
		// IQ3_XXS reaches 100.2% of the base model's task average on the publisher's
		// benchmarks, which is why it is the row rather than the smaller IQ2_S.
		ID:           "qwen4-35b-a3b-gsq",
		Repo:         "ISTA-DASLab/Qwen4-35B-A3B-GSQ-RCO-GGUF",
		Pattern:      "*GSQ-RCO-IQ3_XXS-00001-of-*.gguf",
		TablePattern: "ngram/*Q8_0.gguf",
		MinVRAM:      16,
		Kind:         KindMixture,
		Needs:        []string{NeedProjector},
		Why:          "hub.why.qwen4",
		Since:        "unreleased",
	},
	{
		ID:      "qwen38-27b-gsq",
		Repo:    "ISTA-DASLab/Qwen3.8-27B-GSQ-RCO-GGUF",
		Pattern: "*IQ3_S.gguf",
		MinVRAM: 16,
		Kind:    KindDense,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.compact",
		Since:   "0.9.0",
	},
	{
		// A mixture that fits: 12.1 GB against a 16 GiB card, so nothing has to leave the
		// card and the row is placed like any dense pick. Its 3.6B active path is why it
		// is here, not its expert layout.
		ID:      "gpt-oss-20b",
		Repo:    "ggml-org/gpt-oss-20b-GGUF",
		Pattern: "*gpt-oss-20b-MXFP4.gguf",
		MinVRAM: 16,
		Kind:    KindMixture,
		Why:     "hub.why.speed",
		Since:   "0.9.0",
	},
	{
		// The 24 GiB row below, at the floor where a mixture earns its keep: 17.25 GB of
		// weights and projector against this card's 15 GiB usable leaves 3.29 GB of experts in
		// system RAM once KVReserve keeps a 32K window on the card, and a 26.4B model that
		// fires 3.4B per token runs with that offloaded, slowly, where a dense 27B of the same
		// size would not be offered at all. Its own row rather than one carried: a mixture
		// carried up that fits entirely is dropped, so one literal cannot be both the 16 and
		// the 24 GiB answer.
		ID:      "inkling-2-mini-16",
		Repo:    "unsloth/Inkling-2-Mini-GGUF",
		Pattern: "*Inkling-2-Mini-UD-Q4_K_M.gguf",
		MinVRAM: 16,
		Kind:    KindMixture,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.inkling",
		Since:   "0.9.0",
	},
	{
		// The 20 GiB answer for the same model, text only: Unsloth's UD-Q4_K_XL is
		// 15.69 GB (14.61 GiB) and installs no projector, leaving 4.39 GiB of a 20 GiB
		// card's 19 GiB usable for the KV cache and runtime buffers. A 16 GiB card's
		// 15 GiB usable leaves only 0.39 GiB after the weights, not enough for the
		// 2.5–3.5 GiB buffers Meta measures and a context, so the floor is 20. The
		// 24 GiB row below keeps Meta's official model and projector for images and
		// video; this row takes the lighter build with its closer match to Meta's
		// trained INT4 weights, and its pattern does not match the dflash drafter.
		ID:      "muse-glimmer-1.5-30b-20",
		Repo:    "unsloth/Muse-Glimmer-1.5-30B-GGUF",
		Pattern: "Muse-*-UD-Q4_K_XL.gguf",
		MinVRAM: 20,
		Kind:    KindDense,
		Needs:   []string{NeedDrafter},
		Why:     "hub.why.glimmerText",
		Since:   "unreleased",
	},
	{
		ID:      "qwen38-27b",
		Repo:    "unsloth/Qwen3.8-27B-GGUF",
		Pattern: "*Qwen3.8-27B-UD-Q4_K_M.gguf",
		MinVRAM: 24,
		Kind:    KindDense,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.allround",
		Since:   "0.9.0",
	},
	{
		// The same tier's faster answer, and the one row that shows a mixture does not need
		// system RAM to earn its place: 26.4B of experts with 3.4B active per token (5.4B
		// over its three loop passes), so `UD-Q4_K_M` at 16.61 GB plus the 0.64 GB projector
		// is 17.25 GB inside the card's 23 GiB usable. Unsloth's measurements put it ahead of
		// the dense 27B above on coding — 48.2 DeepSWE v1.1, 77.9 SWE-bench Pro v2 Hard —
		// with vision, a 1M window and Apache 2.0.
		ID:      "inkling-2-mini",
		Repo:    "unsloth/Inkling-2-Mini-GGUF",
		Pattern: "*Inkling-2-Mini-UD-Q4_K_M.gguf",
		MinVRAM: 24,
		Kind:    KindMixture,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.inkling",
		Since:   "0.9.0",
	},
	{
		// Meta's official INT4 GGUF from `meta-models/Muse-Glimmer-1.5-30B-GGUF`: the
		// 15.69 GB model plus its 1.66 GB projector is 17.35 GB, inside a 24 GiB card's
		// 23 GiB usable and over the 15 GiB usable of a 16 GiB card, so the floor is 24.
		// The pattern must not start with `*`: the repository also ships a 1.88 GB
		// `dflash-…-Q4_K.gguf` drafter that would match too, and it is not installed.
		ID:      "muse-glimmer-1.5-30b",
		Repo:    "meta-models/Muse-Glimmer-1.5-30B-GGUF",
		Pattern: "Muse-*-INT4-Q4_K.gguf",
		MinVRAM: 24,
		Kind:    KindDense,
		Needs:   []string{NeedProjector, NeedDrafter},
		Why:     "hub.why.glimmer",
		Since:   "unreleased",
	},
	{
		ID:      "qwen38-27b-q8",
		Repo:    "unsloth/Qwen3.8-27B-GGUF",
		Pattern: "*Qwen3.8-27B-Q8_0.gguf",
		MinVRAM: 48,
		Kind:    KindDense,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.memory",
		Since:   "0.9.0",
	},
}

// Recommended returns the table.
//
// A copy, because the table is a package-level slice and a caller that appended to it
// would change what the next window sees.
func Recommended() []Recommendation {
	out := make([]Recommendation, len(recommended))
	copy(out, recommended)
	return out
}

// TierGigabytes lists the tier floors the table uses, ascending and unique.
//
// This is what the view's "Show all tiers" draws: the floors are the table's own MinVRAM
// values, so a machine is never pushed into a tier the table does not have.
func TierGigabytes() []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(recommended))
	for _, rec := range recommended {
		if seen[rec.MinVRAM] {
			continue
		}
		seen[rec.MinVRAM] = true
		out = append(out, rec.MinVRAM)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TierFor is the floor of the tier a machine with this much device memory gets: the
// largest MinVRAM that fits, within TierTolerance so a card reporting a hair under its
// nominal size still reaches its own tier. 0 means nothing was measured, which is not the
// CPU tier and is never answered with an invented one (§7.2).
func TierFor(memoryBytes int64) int64 {
	if memoryBytes <= 0 {
		return 0
	}
	var tier int64
	for _, floor := range TierGigabytes() {
		if floor*GiB-TierTolerance <= memoryBytes {
			tier = floor
		}
	}
	return tier
}

// CarriesOver reports whether a row is offered on a tier above its own floor.
//
// Only a mixture does, and only because its floor is the smallest card the row makes
// sense on rather than the only one: 22.1 GB of experts with a 3B active path runs well
// on a 16 GiB card with its experts in system RAM, so the row that was written for the 12
// GiB tier is still the answer one tier up. A dense row is a size — offering 9.8 GB of
// Ornith Q8 to a 48 GB card would push aside the pick that spends that memory better.
func (r Recommendation) CarriesOver(tier int64) bool {
	return r.Kind == KindMixture && tier > r.MinVRAM
}

// RecommendationsFor returns the rows a machine with this much device memory may be
// offered, in table order.
//
// memoryBytes is the cards' size — or the free figure when the launcher named none —
// because a tier is a card size. Empty when nothing was measured: the view then shows the
// prerequisite line and the tiers, not a guess. A dense row belongs to the tier its floor
// names and to no other; a mixture row also stays available above it (CarriesOver).
func RecommendationsFor(memoryBytes int64) []Recommendation {
	tier := TierFor(memoryBytes)
	if tier == 0 {
		return []Recommendation{}
	}
	out := []Recommendation{}
	for _, rec := range recommended {
		if rec.MinVRAM == tier || rec.CarriesOver(tier) {
			out = append(out, rec)
		}
	}
	return out
}

// Placement is where a resolved pick's weights can go on this machine.
type Placement string

const (
	// PlacementFits: all of it on the card.
	PlacementFits Placement = "fits"
	// PlacementCPU: a dense model larger than the card, labelled with its cost rather
	// than hidden — it runs, slowly.
	PlacementCPU Placement = "cpu"
	// PlacementExpertsRAM: a mixture larger than the card whose experts go to system
	// RAM. Not "CPU only": a non-zero expert offload is the definition of "runs here"
	// for a mixture (§4).
	PlacementExpertsRAM Placement = "experts-ram"
	// PlacementUnchecked: nothing was measured, so nothing is claimed.
	PlacementUnchecked Placement = "unchecked"
)

// ErrNoMatch reports that a recommended pattern matched no file in its repository.
//
// The row is then dropped, never offered: the Hub has re-uploaded or renamed it, and an
// Install that 404s is worse than an absence.
var ErrNoMatch = errors.New("hub: the recommended pattern matched no file")

// TreeLister is the slice of the Hub client a pick needs: one repository's files.
//
// It is an interface so the table's resolution is testable against a fixture, and so a
// caller that caches trees (the bridge keeps them for the session) can be substituted
// without touching the table.
type TreeLister interface {
	Tree(ctx context.Context, repo, revision string) ([]File, error)
}

// Pick is one recommendation resolved against its repository.
type Pick struct {
	Recommendation
	// Path is the first file the pick installs, and Name its base name: what `-m` gets and
	// what llama.cpp loads the rest of a set from.
	Path   string
	Name   string
	Digest string
	// Files is every file the pick installs, in order. One entry for a single-file quant,
	// the shards of a split set otherwise, and the first is Path.
	Files []PickFile
	// Size is the model file, or the sum of a split set's shards: the model's own download,
	// which is what an install of the model passes. Resident is what the machine has to
	// hold — Size less the lazy shard, plus the projector and DFlash drafter a row brings —
	// and is 24.56 GB against a 35.18 GB download for Qwen4. Placement, OnCard and InRAM all
	// speak about Resident: a download figure would claim memory the model never takes.
	Size      int64
	Resident  int64
	LazyBytes int64
	// Placement says what a row may claim about this machine; OnCard and InRAM split what
	// the pick occupies between device and system memory (InRAM is 0 when everything
	// fits). They cover what the pick installs beside the model — its projector and DFlash
	// drafter — because a card that cannot hold them does not hold the pick: a machine
	// with 7 GiB free holds the ternary row's 5.99 GB of weights alone and not the
	// 6.62 GB it installs with the projector.
	Placement Placement
	OnCard    int64
	InRAM     int64
	// Projector is the projector file's path when the pick needs one and the repository
	// has one, and empty otherwise. A vision row without it is not offered.
	Projector       string
	ProjectorName   string
	ProjectorSize   int64
	ProjectorDigest string
	// Drafter is the matching DFlash drafter when a row needs one, and empty otherwise.
	// A row that needs one is not offered without it.
	Drafter       string
	DrafterName   string
	DrafterSize   int64
	DrafterDigest string
}

// PickFile is one file of a pick: the entry StartHubDownload takes.
type PickFile struct {
	Path   string
	Size   int64
	Digest string
	// Lazy marks the shard llama.cpp reads from disk per token rather than holding.
	Lazy bool
}

// Resolve turns one recommendation into a row for a machine with freeBytes of free device
// memory.
//
// It reads the repository's tree, picks the file whose base name matches — the largest
// when several do, because a pattern that matches two quants is a pattern that will be
// fixed, and the bigger one is the one worth mentioning — finds the projector and
// DFlash drafter a pick needs, and computes the placement. A pattern that matches
// nothing is ErrNoMatch, and a pick that needs a companion the repository does not have
// is ErrNoMatch too: a recommendation that delivers half a set is the same 404 one step
// later.
func Resolve(ctx context.Context, lister TreeLister, rec Recommendation, freeBytes int64) (Pick, error) {
	files, err := lister.Tree(ctx, rec.Repo, "main")
	if err != nil {
		return Pick{}, err
	}
	model, ok := matchFile(files, rec.Pattern)
	if !ok {
		return Pick{}, fmt.Errorf("%w: %s %q", ErrNoMatch, rec.Repo, rec.Pattern)
	}
	set := []File{model}
	tablePath := ""
	if rt.IsSplitShard(path.Base(model.Path)) {
		shards, ok := shardSet(files, model)
		if ok {
			set = shards
		} else if rec.TablePattern != "" {
			partial, partialOK := partialSet(files, model)
			table, tableOK := sharedTableFor(files, model, rec.TablePattern)
			if !partialOK || !tableOK {
				return Pick{}, fmt.Errorf("%w: %s %s needs its shared table", ErrNoMatch, rec.Repo, model.Path)
			}
			set = append(partial, table)
			tablePath = table.Path
		} else {
			return Pick{}, fmt.Errorf("%w: %s %s is one shard of an incomplete set", ErrNoMatch, rec.Repo, model.Path)
		}
	}
	if rec.LazyShard > len(set) {
		// A row naming a shard its set does not have would report memory it never saves,
		// so it is not offered rather than offered with a figure that is wrong.
		return Pick{}, fmt.Errorf("%w: %s names shard %d of a %d-file set", ErrNoMatch, rec.ID, rec.LazyShard, len(set))
	}
	pick := Pick{
		Recommendation: rec,
		Path:           set[0].Path,
		Name:           path.Base(set[0].Path),
		Digest:         set[0].Digest,
	}
	for i, file := range set {
		entry := PickFile{Path: file.Path, Size: file.Size, Digest: file.Digest}
		lazy := rec.LazyShard == i+1 || (tablePath != "" && file.Path == tablePath)
		if lazy {
			entry.Lazy = true
			pick.LazyBytes += file.Size
		}
		pick.Size += file.Size
		pick.Files = append(pick.Files, entry)
	}
	pick.Resident = pick.Size - pick.LazyBytes
	// Zero when the pick has no projector, which is what makes one sum cover both cases.
	var projector File
	if slices.Contains(rec.Needs, NeedProjector) {
		found, ok := projectorForModel(files, path.Base(model.Path))
		if !ok {
			return Pick{}, fmt.Errorf("%w: %s has no projector", ErrNoMatch, rec.Repo)
		}
		projector = found
		pick.Projector = projector.Path
		pick.ProjectorName = path.Base(projector.Path)
		pick.ProjectorSize = projector.Size
		pick.ProjectorDigest = projector.Digest
	}
	// The projector is a second file the pick installs and the vision encoder runs on the
	// card, so it has to fit beside the weights: a row that weighed only the model could
	// say "every layer on the card" over a pair that does not fit on it.
	// Size stays the model's own bytes — the figure an install of the model file passes —
	// and the projector keeps its own fields. Resident is the memory question, so it
	// takes both.
	pick.Resident += projector.Size
	// The DFlash drafter is a second model loaded beside the target, so it counts on the
	// card the same way the projector does. A row that asks for one is refused when the
	// repository no longer ships a matching file: half a speculative pair is not a pick.
	if slices.Contains(rec.Needs, NeedDrafter) {
		found, ok := drafterForModel(files, path.Base(model.Path))
		if !ok {
			return Pick{}, fmt.Errorf("%w: %s has no dflash drafter", ErrNoMatch, rec.Repo)
		}
		pick.Drafter = found.Path
		pick.DrafterName = path.Base(found.Path)
		pick.DrafterSize = found.Size
		pick.DrafterDigest = found.Digest
		pick.Resident += found.Size
	}
	pick.Placement, pick.OnCard, pick.InRAM = placementFor(pick.Resident, freeBytes, rec.Kind)
	return pick, nil
}

// matchFile is the file in a repository a pattern names: the largest when several match,
// then by name so a tie is stable.
func matchFile(files []File, pattern string) (File, bool) {
	pattern = strings.ToLower(pattern)
	var matches []File
	for _, file := range files {
		ok, err := path.Match(pattern, strings.ToLower(path.Base(file.Path)))
		if err != nil {
			// A malformed pattern matches nothing rather than everything; the table's
			// own test parses every one, so this is a guard and not a code path.
			return File{}, false
		}
		if ok {
			matches = append(matches, file)
		}
	}
	if len(matches) == 0 {
		return File{}, false
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Size != matches[j].Size {
			return matches[i].Size > matches[j].Size
		}
		return matches[i].Path < matches[j].Path
	})
	return matches[0], true
}

// shardSet is the split set a matched file belongs to, ordered by index, when the whole of
// it is in the repository beside that file.
//
// The match may be any shard — matchFile takes the largest — so the set is rebuilt from
// the names: one directory, one prefix, one total, indices 1..N with no gap. Deriving it
// from the names rather than from a count in the row is what keeps a re-split upstream
// from needing a table edit. A set that fails any of those checks is not returned, and
// Resolve refuses the row: half a 35 GB model downloads perfectly and cannot load, which
// is a worse answer than an absent one.
func shardSet(files []File, matched File) ([]File, bool) {
	prefix, _, count, ok := rt.SplitShard(path.Base(matched.Path))
	if !ok {
		return nil, false
	}
	dir := path.Dir(matched.Path)
	byIndex := make(map[int]File, count)
	for _, file := range files {
		if path.Dir(file.Path) != dir {
			continue
		}
		candidatePrefix, candidateIndex, candidateCount, ok := rt.SplitShard(path.Base(file.Path))
		if !ok || candidatePrefix != prefix || candidateCount != count {
			continue
		}
		byIndex[candidateIndex] = file
	}
	if len(byIndex) != count {
		return nil, false
	}
	out := make([]File, 0, count)
	for i := 1; i <= count; i++ {
		file, ok := byIndex[i]
		if !ok {
			return nil, false
		}
		out = append(out, file)
	}
	return out, true
}

// projectorFor chooses the projector a vision pick installs beside its model: the
// smallest one, by name on a tie.
//
// The publishers that ship several spell them by precision
// (`mmproj-…-BF16.gguf`, `mmproj-…-F16.gguf`, `mmproj-…-F32.gguf`), and one of them also
// publishes a `Q8_0` that is smaller than any of those (`mmproj-LFM3-VL-2B-Q8_0.gguf` is
// 0.20 GB against 0.38), so the smallest is taken by size rather than by a name: the
// larger ones buy nothing the model can see. Projectors that
// carry another model's name are left alone — `runtime.IsProjector` is the same token
// rule the folder scan uses, so `mmproject-7B` is a model here too.
func projectorFor(files []File) (File, bool) {
	return projectorForModel(files, "")
}

// projectorForModel is projectorFor narrowed to projectors whose name can belong to
// modelName. An empty modelName keeps the old repository-wide choice for a caller that
// has only a list of files.
func projectorForModel(files []File, modelName string) (File, bool) {
	return smallestCandidate(files, func(name string) bool {
		return rt.IsProjector(name) && (modelName == "" || rt.ProjectorFitsModel(modelName, name))
	})
}

// drafterForModel chooses the DFlash drafter a model installs beside itself: the
// smallest matching one, by name on a tie. A drafter carrying another model's tokens is
// left alone, so an unrelated model's helper is never paired with this one.
func drafterForModel(files []File, modelName string) (File, bool) {
	return smallestCandidate(files, func(name string) bool {
		return rt.DraftFitsModel(modelName, name)
	})
}

// smallestCandidate is the companion both selectors pick: the smallest file keep
// accepts, by path on a tie.
func smallestCandidate(files []File, keep func(string) bool) (File, bool) {
	var candidates []File
	for _, file := range files {
		if keep(path.Base(file.Path)) {
			candidates = append(candidates, file)
		}
	}
	if len(candidates) == 0 {
		return File{}, false
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].Size != candidates[j].Size {
			return candidates[i].Size < candidates[j].Size
		}
		return candidates[i].Path < candidates[j].Path
	})
	return candidates[0], true
}

// partialSet is the shards 1..N-1 of a split set whose last shard is kept out of the
// repository and replaced by a shared engram table. The returned slice is ordered by
// shard index and begins with index 1; false means it is not a normal partial set.
func partialSet(files []File, matched File) ([]File, bool) {
	prefix, index, count, ok := rt.SplitShard(path.Base(matched.Path))
	if !ok || index != 1 || count < 2 {
		return nil, false
	}
	dir := path.Dir(matched.Path)
	byIndex := make(map[int]File, count-1)
	for _, file := range files {
		if path.Dir(file.Path) != dir {
			continue
		}
		candidatePrefix, candidateIndex, candidateCount, ok := rt.SplitShard(path.Base(file.Path))
		if !ok || candidatePrefix != prefix || candidateCount != count || candidateIndex >= count {
			continue
		}
		byIndex[candidateIndex] = file
	}
	if len(byIndex) != count-1 {
		return nil, false
	}
	out := make([]File, 0, count-1)
	for i := 1; i < count; i++ {
		file, ok := byIndex[i]
		if !ok {
			return nil, false
		}
		out = append(out, file)
	}
	return out, true
}

// sharedTableFor finds a standalone engram table for the model among the repository's
// files. A non-empty pattern matches the table's full repository path, which is how a
// curated row asks for one precision; without a pattern the smallest matching table wins
// (Q8_0 over BF16), so a store download does not fetch a 41 GB table when 21.76 GB serves.
func sharedTableFor(files []File, model File, pattern string) (File, bool) {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	var matches []File
	for _, file := range files {
		name := path.Base(file.Path)
		if !rt.TableFitsModel(path.Base(model.Path), name) {
			continue
		}
		if pattern != "" {
			ok, err := path.Match(pattern, strings.ToLower(file.Path))
			if err != nil || !ok {
				continue
			}
		}
		matches = append(matches, file)
	}
	if len(matches) == 0 {
		return File{}, false
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Size != matches[j].Size {
			return matches[i].Size < matches[j].Size
		}
		return matches[i].Path < matches[j].Path
	})
	return matches[0], true
}

// InstallSet is every file an install of one repository file queues: a split set's
// shards, a shared engram table in place of a missing last shard, and the matching
// projector and DFlash drafter. A projector, drafter or table chosen on its own stays a
// single file.
func InstallSet(files []File, model File) []PickFile {
	first := PickFile{Path: model.Path, Size: model.Size, Digest: model.Digest}
	name := path.Base(model.Path)
	if rt.IsProjector(name) || rt.IsDrafter(name) {
		return []PickFile{first}
	}
	if rt.IsEngramTable(name) {
		first.Lazy = true
		return []PickFile{first}
	}
	chain := []PickFile{first}
	if _, index, _, ok := rt.SplitShard(name); ok {
		if shards, complete := shardSet(files, model); complete {
			chain = pickFiles(shards)
		} else if index == 1 {
			if partial, complete := partialSet(files, model); complete {
				if table, ok := sharedTableFor(files, model, ""); ok {
					chain = append(pickFiles(partial), PickFile{
						Path: table.Path, Size: table.Size, Digest: table.Digest, Lazy: true,
					})
				}
			}
		}
	}
	if projector, ok := projectorForModel(files, path.Base(chain[0].Path)); ok {
		chain = append(chain, PickFile{Path: projector.Path, Size: projector.Size, Digest: projector.Digest})
	}
	if drafter, ok := drafterForModel(files, path.Base(chain[0].Path)); ok {
		chain = append(chain, PickFile{Path: drafter.Path, Size: drafter.Size, Digest: drafter.Digest})
	}
	return chain
}

// pickFiles converts a resolved set into its download entries.
func pickFiles(set []File) []PickFile {
	out := make([]PickFile, 0, len(set))
	for _, file := range set {
		out = append(out, PickFile{Path: file.Path, Size: file.Size, Digest: file.Digest})
	}
	return out
}

// OverSystemRAM reports whether a pick that has to keep inRAM bytes in system memory needs
// more than a machine with systemRAM has.
//
// The split placementFor works out stays what it is — the card holds what it holds — so
// this is a verdict beside it, not a third number: a mixture whose experts do not fit in
// the machine's memory is not a fit however small the card's share is. A dense row spills
// nothing, so its 0 is already below any machine; the one guard is the machine's own "not
// reported", which is not a verdict, the same rule the placement follows.
//
// The operating system's own share is not subtracted, because there is no measured figure
// to subtract; a row that lands just under the total is possible rather than comfortable,
// and the shelf says how much it needs beside how much there is rather than guessing.
func OverSystemRAM(inRAM, systemRAM int64) bool {
	if systemRAM <= 0 {
		return false
	}
	return inRAM > systemRAM
}

// placementFor splits what a pick occupies between the card and system RAM.
//
// No measurement claims nothing (`unchecked`), which is the rule the panel already
// follows for an unreadable local file: silence is not evidence. A mixture over the card
// is `experts-ram` and never `cpu` — that is the one row whose size is not its cost, and
// labelling it "CPU only" would hide the case this app is unusually good at running.
// What stays on the card for such a row is the usable figure less KVReserve, so the
// in-RAM figure the shelf shows is what has to be offloaded *to keep a context window*
// rather than what merely does not fit. A dense model over the card is `cpu`, labelled
// rather than hidden: it runs, slowly.
func placementFor(size, freeBytes int64, kind Kind) (Placement, int64, int64) {
	// size is every file the pick installs, not only its weights: Resolve sums the
	// projector and DFlash drafter in before calling.
	if freeBytes <= 0 {
		return PlacementUnchecked, 0, 0
	}
	usable := freeBytes - VRAMMargin
	if usable < 0 {
		usable = 0
	}
	// A mixture that spills still runs its context window on the card, so its weights may
	// fill the usable figure only while KVReserve fits beside them: a row that used every
	// usable byte would leave nothing to allocate the cache in and fail at start, not run.
	if kind == KindMixture {
		if size+KVReserve <= usable {
			return PlacementFits, size, 0
		}
		onCard := max(usable-KVReserve, 0)
		return PlacementExpertsRAM, onCard, size - onCard
	}
	if size <= usable {
		return PlacementFits, size, 0
	}
	return PlacementCPU, 0, size
}
