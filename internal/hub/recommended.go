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
// The tiers are the README's measured table ("Which local model fits your machine",
// checked 7 November 2026). Nothing here is sized: the tree is the authority, so a
// re-upload changes the bytes and never the table (§7.4).
//
// Three fields answer three different questions, and a row the shelf draws is those
// answers plus the tree's own sizes — nothing in the window decides where a pick runs:
//
//   - Kind says what happens on a card too small for the weights: a dense model runs on
//     the CPU, slowly, while a mixture keeps its experts in system RAM and stays fast;
//   - MinVRAM says which machines a row is worth offering to. It is a floor rather than a
//     range, matched against the cards' size instead of the free figure (TierMemory), and
//     the only row offered above its floor is a mixture that still overflows;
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
	// MinVRAM is the tier floor in GiB. 0 would mean the CPU tier, which this table does
	// not have yet: a pick with no measured memory is a guess.
	MinVRAM int64
	Kind    Kind
	// Needs names what a row cannot deliver on its own: "mmproj" is a projector file
	// beside the model, and the row is not offered without one (§7.3).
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

// NeedPrism marks a pick only PrismML's fork of llama.cpp can load.
//
// Ternary quants are the fork-private GGML types `PQ2_0` and `PTQ1_0`
// (documentation/LLAMACPP.md §3), and a mainline build refuses the file rather than
// running it slowly — a runtime the user does not have, not a warning about speed.
const NeedPrism = "prism"

// Blocked returns the i18n key of the reason this pick cannot be installed on the runtime
// distribution with that id (`llamacpp`, `prism`), and "" when nothing stands in the way.
//
// The one place that turns a Need into a shut Install: the shelf marks the row with this
// sentence and disables the button, and neither has to rediscover that upstream's build
// refuses a ternary file (§7.3). The key is the badge's, so the mark and the disabled
// button cannot say different things, and a pick with no such need is installable under
// either build.
func (p Pick) Blocked(distribution string) string {
	if distribution != rt.DistributionPrism && slices.Contains(p.Needs, NeedPrism) {
		return "hub.needPrismHint"
	}
	return ""
}

// recommended is the table itself. Order is the row order inside a tier: the pick for
// people who do not want to choose comes first.
//
// Every repository here was resolved against the Hub when the row was written — the
// pattern matched exactly one file and the projector existed beside it. The live test
// (recommended_live_test.go) is what keeps that true; without it this list is dead links
// in about six months.
var recommended = []Recommendation{
	{
		ID:      "qwen35-4b",
		Repo:    "unsloth/Qwen3.5-4B-GGUF",
		Pattern: "*Qwen3.5-4B-Q4_K_M.gguf",
		MinVRAM: 4,
		Kind:    KindDense,
		Needs:   []string{NeedProjector},
		Why:     "hub.why.vision",
		Since:   "0.9.0",
	},
	{
		ID:      "spark-x25-4b",
		Repo:    "XHToken/Spark-X2.5-4B-GGUF",
		Pattern: "*Spark-X2.5-4B-Q4_K_M.gguf",
		MinVRAM: 4,
		Kind:    KindDense,
		Why:     "hub.why.agent",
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
		// measured on the installed build). It names the 5.95 GB `PTQ1_0` rather than the
		// 7.21 GB `PQ2_0` so that it fits the card it is recommended for: weights and the
		// 0.63 GB projector are 6.58 GB, inside the 7.5 GB an 8 GiB card leaves, where
		// `PQ2_0` and its projector would be 7.84 GB. The 4 GiB tier below leaves 3 GiB
		// usable, less than either quant, so the floor is 8.
		ID:      "ternary-bonsai-27b",
		Repo:    "prism-ml/Ternary-Bonsai-2-27B-gguf",
		Pattern: "*Ternary-Bonsai-2-27B-PTQ1_0.gguf",
		MinVRAM: 8,
		Kind:    KindDense,
		Needs:   []string{NeedPrism, NeedProjector},
		Why:     "hub.why.ternary",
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

// TierMemory is the one figure a machine's tier is chosen from: the cards' combined size
// when the launcher reports it, and the free memory when it only reports that.
//
// A tier is a card size, so it is read from the card rather than from what is free right
// now. Those are not the same number: an idle 8 GiB card reports about 7.6 GiB free,
// because the desktop keeps the rest, and a rule that read the free figure placed every
// card one tier down — so the row written for an 8 GiB card was never offered to one.
// Free memory is what each row then reports about placement (placementFor), which is the
// honest use for it: a busy card sees its tier's picks with the cost of the moment rather
// than a shorter list of picks for a smaller card. capacity 0 means the launcher named
// devices without their size, and then free is the only measurement there is.
func TierMemory(capacity, free int64) int64 {
	if capacity > 0 {
		return capacity
	}
	if free > 0 {
		return free
	}
	return 0
}

// TierFor is the floor of the tier a machine with this much device memory gets: the
// largest MinVRAM that fits. 0 means nothing was measured, which is not the CPU tier and
// is never answered with an invented one (§7.2).
func TierFor(memoryBytes int64) int64 {
	if memoryBytes <= 0 {
		return 0
	}
	var tier int64
	for _, floor := range TierGigabytes() {
		if floor*GiB <= memoryBytes {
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
// memoryBytes is TierMemory's figure — the cards' size, not what is free — because a tier
// is a card size. Empty when nothing was measured: the view then shows the prerequisite
// line and the tiers, not a guess. A dense row belongs to the tier its floor names and to
// no other; a mixture row also stays available above it (CarriesOver).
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
	// Path is the file the pattern matched, and Name its base name.
	Path   string
	Name   string
	Size   int64
	Digest string
	// Placement says what a row may claim about this machine; OnCard and InRAM split what
	// the pick occupies between device and system memory (InRAM is 0 when everything
	// fits). They cover the whole download — the model file plus the projector a vision
	// pick brings — because a card that cannot hold both does not hold the pick: a
	// machine with 7 GiB free holds the ternary row's 5.95 GB of weights alone and not
	// the 6.58 GB it installs with the projector.
	Placement Placement
	OnCard    int64
	InRAM     int64
	// Projector is the projector file's path when the pick needs one and the repository
	// has one, and empty otherwise. A vision row without it is not offered.
	Projector       string
	ProjectorName   string
	ProjectorSize   int64
	ProjectorDigest string
}

// Resolve turns one recommendation into a row for a machine with freeBytes of free device
// memory.
//
// It reads the repository's tree, picks the file whose base name matches — the largest
// when several do, because a pattern that matches two quants is a pattern that will be
// fixed, and the bigger one is the one worth mentioning — finds the projector a vision
// pick needs, and computes the placement. A pattern that matches nothing is
// ErrNoMatch, and a pick that needs a projector the repository does not have is
// ErrNoMatch too: a recommendation that says "vision" and delivers half of it is the
// same 404 one step later.
func Resolve(ctx context.Context, lister TreeLister, rec Recommendation, freeBytes int64) (Pick, error) {
	files, err := lister.Tree(ctx, rec.Repo, "main")
	if err != nil {
		return Pick{}, err
	}
	model, ok := matchFile(files, rec.Pattern)
	if !ok {
		return Pick{}, fmt.Errorf("%w: %s %q", ErrNoMatch, rec.Repo, rec.Pattern)
	}
	pick := Pick{
		Recommendation: rec,
		Path:           model.Path,
		Name:           path.Base(model.Path),
		Size:           model.Size,
		Digest:         model.Digest,
	}
	// Zero when the pick has no projector, which is what makes one sum cover both cases.
	var projector File
	if slices.Contains(rec.Needs, NeedProjector) {
		found, ok := projectorFor(files)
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
	pick.Placement, pick.OnCard, pick.InRAM = placementFor(model.Size+projector.Size, freeBytes, rec.Kind)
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

// projectorFor chooses the projector a vision pick installs beside its model: the
// smallest one, by name on a tie.
//
// The publishers that ship several spell them by precision only
// (`mmproj-BF16.gguf`, `mmproj-F16.gguf`, `mmproj-F32.gguf`), so the smallest is BF16 and
// is the one to fetch; the larger ones buy nothing the model can see. Projectors that
// carry another model's name are left alone — `runtime.IsProjector` is the same token
// rule the folder scan uses, so `mmproject-7B` is a model here too.
func projectorFor(files []File) (File, bool) {
	var candidates []File
	for _, file := range files {
		if rt.IsProjector(path.Base(file.Path)) {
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

// placementFor splits what a pick occupies between the card and system RAM.
//
// No measurement claims nothing (`unchecked`), which is the rule the panel already
// follows for an unreadable local file: silence is not evidence. A mixture over the card
// is `experts-ram` and never `cpu` — that is the one row whose size is not its cost, and
// labelling it "CPU only" would hide the case this app is unusually good at running.
// A dense model over the card is `cpu`, labelled rather than hidden: it runs, slowly.
func placementFor(size, freeBytes int64, kind Kind) (Placement, int64, int64) {
	// size is every file the pick installs, not only its weights: Resolve sums the
	// projector in before calling.
	if freeBytes <= 0 {
		return PlacementUnchecked, 0, 0
	}
	usable := freeBytes - VRAMMargin
	if usable < 0 {
		usable = 0
	}
	if size <= usable {
		return PlacementFits, size, 0
	}
	if kind == KindMixture {
		return PlacementExpertsRAM, usable, size - usable
	}
	return PlacementCPU, 0, size
}
