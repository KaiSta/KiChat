package hub

import (
	"context"
	"errors"
	"path"
	"strings"
	"testing"
)

// fakeTree serves one repository's file list, and fails the test if the table resolves a
// repository it was not given.
type fakeTree struct {
	t      *testing.T
	files  map[string][]File
	asked  []string
	failOn map[string]error
}

func (f *fakeTree) Tree(_ context.Context, repo, revision string) ([]File, error) {
	if revision != "main" {
		f.t.Errorf("resolved %s at revision %q, want main", repo, revision)
	}
	f.asked = append(f.asked, repo)
	if err, ok := f.failOn[repo]; ok {
		return nil, err
	}
	files, ok := f.files[repo]
	if !ok {
		f.t.Fatalf("the table asked for %s, which the fixture does not know", repo)
	}
	return files, nil
}

// gguf is one fixture file. The sizes are the real ones from the Hub's tree, so the
// placement arithmetic is exercised on the numbers the rows were written against.
func gguf(path string, size int64) File {
	return File{Path: path, Size: size, Digest: "sha256:" + strings.Repeat("0", 64)}
}

func TestTierForIsTheLargestFloorThatFits(t *testing.T) {
	cases := []struct {
		name string
		free int64
		want int64
	}{
		{name: "nothing measured", free: 0, want: 0},
		{name: "a negative answer is not a measurement", free: -1, want: 0},
		{name: "below the smallest tier", free: 3 * GiB, want: 0},
		{name: "exactly the floor", free: 4 * GiB, want: 4},
		{name: "a 6 GB card is the 4 GB tier", free: 6 * GiB, want: 4},
		{name: "an 8 GB card", free: 8 * GiB, want: 8},
		{name: "a 10 GB card stays in 8", free: 10 * GiB, want: 8},
		{name: "a 12 GB card", free: 12 * GiB, want: 12},
		// Drivers report a card a few MiB under its nominal size, so the floor has to
		// tolerate that or every one of these falls a whole tier.
		{name: "an 8 GiB card reporting 8188 MiB", free: 8188 << 20, want: 8},
		{name: "a 12 GiB card reporting 12276 MiB", free: 12276 << 20, want: 12},
		{name: "a 20 GB card", free: 20 * GiB, want: 20},
		{name: "a 20 GB card reporting 20464 MiB", free: 20464 << 20, want: 20},
		{name: "a 24 GiB card reporting 24560 MiB", free: 24560 << 20, want: 24},
		{name: "a 48 GiB card reporting 49088 MiB", free: 49088 << 20, want: 48},
		// The tolerance is a driver allowance, not padding: a size well under the floor
		// stays below it.
		{name: "half a gigabyte under the floor stays below", free: 8*GiB - 512<<20, want: 4},
		{name: "15 GB is still the 12 tier", free: 15 * GiB, want: 12},
		{name: "16 GB", free: 16 * GiB, want: 16},
		{name: "24 GB", free: 24 * GiB, want: 24},
		{name: "40 GB has no 40 tier", free: 40 * GiB, want: 24},
		{name: "48 GB", free: 48 * GiB, want: 48},
		{name: "a 128 GB card is the top tier", free: 128 * GiB, want: 48},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TierFor(tc.free); got != tc.want {
				t.Errorf("TierFor(%d) = %d, want %d", tc.free, got, tc.want)
			}
		})
	}
}

func TestTierGigabytesIsEveryFloorOnce(t *testing.T) {
	tiers := TierGigabytes()
	if len(tiers) == 0 {
		t.Fatal("no tiers: the table is empty")
	}
	for i := 1; i < len(tiers); i++ {
		if tiers[i] <= tiers[i-1] {
			t.Fatalf("tiers are not ascending and unique: %v", tiers)
		}
	}
	for _, floor := range tiers {
		if floor <= 0 {
			t.Errorf("a tier floor of %d is not a card size", floor)
		}
	}
}

// TestRecommendationsForKeepsMixturesSeparateAndCarriesThemUp: the 12 GiB tier holds both
// kinds, because a 22 GB mixture on a 12 GiB card is the case the store exists for. A
// mixture is not a size, so it is offered above its floor too — a 16 GB card sees the A3B
// whose experts leave the card — and never below it; a dense row is a size, so it stays on
// the tier its floor names.
func TestRecommendationsForKeepsMixturesSeparateAndCarriesThemUp(t *testing.T) {
	var dense, mixture int
	for _, rec := range RecommendationsFor(12 * GiB) {
		switch rec.Kind {
		case KindDense:
			dense++
		case KindMixture:
			mixture++
		}
	}
	if dense == 0 || mixture == 0 {
		t.Fatalf("the 12 GiB tier should hold one of each, got %d dense and %d mixture", dense, mixture)
	}

	for _, memory := range []int64{12 * GiB, 16 * GiB, 24 * GiB, 48 * GiB} {
		tier := TierFor(memory)
		var ids []string
		var carried bool
		for _, rec := range RecommendationsFor(memory) {
			ids = append(ids, rec.ID)
			if rec.ID == "qwen36-35b-a3b" {
				carried = true
			}
			if rec.Kind == KindDense && rec.MinVRAM != tier {
				t.Errorf("the %d GiB tier carried the dense %s from %d", tier, rec.ID, rec.MinVRAM)
			}
		}
		if !carried {
			t.Errorf("the mixture is missing from the %d GiB tier: %v", tier, ids)
		}
	}

	// Below its floor it is not offered at all: a 4 GiB card has no room for either half
	// of a 22 GB model.
	for _, rec := range RecommendationsFor(4 * GiB) {
		if rec.ID == "qwen36-35b-a3b" {
			t.Error("the mixture was offered below its own floor")
		}
	}
}

// TestRecommendationsForThe4GiBFloorHoldsALargeRowThatFits: this tier is what a 4-6 GB card
// sees, and its last row is why a 6 GB card gets a 4B at all. The floor card has 3.22 GB
// usable, so the row that names the floor has to be the 2.5 build at 2.60 GB: the 2.6
// refresh is 3.54 GB and sits one tier up.
func TestRecommendationsForThe4GiBFloorHoldsALargeRowThatFits(t *testing.T) {
	var ids []string
	for _, rec := range RecommendationsFor(4 * GiB) {
		ids = append(ids, rec.ID)
	}
	if got, want := strings.Join(ids, ","), "lfm3-1.7b,lfm3-vl-2b,spark-x25-4b"; got != want {
		t.Fatalf("the 4 GiB tier offered %q, want %q", got, want)
	}
}

func TestRecommendationsForWithoutAMeasurementIsEmptyAndNotNull(t *testing.T) {
	recs := RecommendationsFor(0)
	if recs == nil {
		t.Fatal("no tier answered with a nil slice, which reaches the view as null")
	}
	if len(recs) != 0 {
		t.Fatalf("a machine with nothing measured got %d picks", len(recs))
	}
}

func TestRecommendedIsACopy(t *testing.T) {
	first := Recommended()
	if len(first) != len(recommended) {
		t.Fatalf("Recommended returned %d rows, want %d", len(first), len(recommended))
	}
	first[0].Repo = "someone/else"
	if recommended[0].Repo == "someone/else" {
		t.Fatal("Recommended handed out the table itself")
	}
}

func TestResolveMatchesThePatternAndFindsTheProjector(t *testing.T) {
	lister := &fakeTree{t: t, files: map[string][]File{
		"ornith-ai/Ornith-1.5-9B-GGUF": {
			gguf("Ornith-1.5-9B-Q4_K_M.gguf", 5_780_000_000),
			gguf("Ornith-1.5-9B-Q8_0.gguf", 9_790_000_000),
			gguf("mmproj-Ornith-1.5-9B-BF16.gguf", 920_000_000),
			gguf("README.md", 0),
		},
	}}
	pick, err := Resolve(context.Background(), lister, row(t, "ornith-9b-q8"), 12*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Path != "Ornith-1.5-9B-Q8_0.gguf" {
		t.Errorf("path = %q, want the Q8_0 file", pick.Path)
	}
	if pick.Size != 9_790_000_000 {
		t.Errorf("size = %d, want the tree's size", pick.Size)
	}
	if pick.Projector != "mmproj-Ornith-1.5-9B-BF16.gguf" {
		t.Errorf("projector = %q", pick.Projector)
	}
	if pick.Placement != PlacementFits {
		t.Errorf("placement = %q, want fits", pick.Placement)
	}
}

func TestResolveLargestMatchWins(t *testing.T) {
	lister := &fakeTree{t: t, files: map[string][]File{
		"LiquidAI/LFM3-VL-2B-GGUF": {
			gguf("LFM3-VL-2B-Q4_K_M.gguf", 1_100_000_000),
			gguf("sub/LFM3-VL-2B-Q4_K_M.gguf", 1_200_000_000),
			gguf("mmproj-LFM3-VL-2B-Q8_0.gguf", 203_000_000),
		},
	}}
	pick, err := Resolve(context.Background(), lister, row(t, "lfm3-vl-2b"), 6*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Path != "sub/LFM3-VL-2B-Q4_K_M.gguf" {
		t.Errorf("path = %q, want the larger of the two matches", pick.Path)
	}
}

func TestResolvePrefersTheSmallestProjector(t *testing.T) {
	// The real repository ships a `Q8_0` projector (0.20 GB) beside F16 and BF16 builds
	// (0.38 GB each), so size decides, not a named precision.
	t.Run("the smallest by size wins", func(t *testing.T) {
		lister := &fakeTree{t: t, files: map[string][]File{
			"LiquidAI/LFM3-VL-2B-GGUF": {
				gguf("LFM3-VL-2B-Q4_K_M.gguf", 1_100_000_000),
				gguf("mmproj-LFM3-VL-2B-F16.gguf", 379_000_000),
				gguf("mmproj-LFM3-VL-2B-BF16.gguf", 379_000_000),
				gguf("mmproj-LFM3-VL-2B-Q8_0.gguf", 203_000_000),
			},
		}}
		pick, err := Resolve(context.Background(), lister, row(t, "lfm3-vl-2b"), 6*GiB)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if pick.ProjectorName != "mmproj-LFM3-VL-2B-Q8_0.gguf" {
			t.Errorf("projector = %q, want the smallest, the Q8_0 build", pick.ProjectorName)
		}
		if pick.ProjectorSize != 203_000_000 {
			t.Errorf("projector size = %d, want the file it named", pick.ProjectorSize)
		}
	})

	// BF16 and F16 are the same size, so the name breaks the tie.
	t.Run("a tie is broken by name", func(t *testing.T) {
		lister := &fakeTree{t: t, files: map[string][]File{
			"LiquidAI/LFM3-VL-2B-GGUF": {
				gguf("LFM3-VL-2B-Q4_K_M.gguf", 1_100_000_000),
				gguf("mmproj-LFM3-VL-2B-F16.gguf", 379_000_000),
				gguf("mmproj-LFM3-VL-2B-BF16.gguf", 379_000_000),
			},
		}}
		pick, err := Resolve(context.Background(), lister, row(t, "lfm3-vl-2b"), 6*GiB)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if pick.ProjectorName != "mmproj-LFM3-VL-2B-BF16.gguf" {
			t.Errorf("projector = %q, want the smallest by name on a tie", pick.ProjectorName)
		}
	})
}

func TestResolveAMixtureOverTheCardKeepsItsExpertsInRAM(t *testing.T) {
	const size = 22_130_000_000
	lister := &fakeTree{t: t, files: map[string][]File{
		"unsloth/Qwen3.6-35B-A3B-GGUF": {
			gguf("Qwen3.6-35B-A3B-UD-Q4_K_M.gguf", size),
			gguf("mmproj-BF16.gguf", 900_000_000),
		},
	}}
	pick, err := Resolve(context.Background(), lister, row(t, "qwen36-35b-a3b"), 12*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Placement != PlacementExpertsRAM {
		t.Fatalf("placement = %q, want experts-ram: a mixture twice the card still runs here", pick.Placement)
	}
	if want := 12*GiB - VRAMMargin - KVReserve; pick.OnCard != want {
		t.Errorf("onCard = %d, want the weights that stay with the context room, %d", pick.OnCard, want)
	}
	// The split covers the projector too: it is a second file the pick installs.
	if pick.OnCard+pick.InRAM != size+900_000_000 {
		t.Errorf("onCard %d + inRAM %d != the model and its projector, %d bytes", pick.OnCard, pick.InRAM, size+900_000_000)
	}
}

// TestAMixtureLeavesRoomForTheContextWindow pins what a spilling mixture gets: the card
// holds its weights **and** the window they need, so the in-RAM figure is the offload that
// buys a context, not merely the bytes that do not fit. Weights that filled the usable
// figure would install and fail to start.
func TestAMixtureLeavesRoomForTheContextWindow(t *testing.T) {
	const card = 16 * GiB
	usable := card - VRAMMargin
	roomy := usable - KVReserve

	if placement, onCard, inRAM := placementFor(roomy, card, KindMixture); placement != PlacementFits || onCard != roomy || inRAM != 0 {
		t.Errorf("a mixture that leaves %d bytes for the window = %q %d+%d, want fits", KVReserve, placement, onCard, inRAM)
	}
	placement, onCard, inRAM := placementFor(roomy+1, card, KindMixture)
	if placement != PlacementExpertsRAM {
		t.Fatalf("one byte over the roomy size = %q, want experts-ram", placement)
	}
	if onCard != roomy {
		t.Errorf("onCard = %d, want %d: the window is kept back before any expert leaves", onCard, roomy)
	}
	if onCard+inRAM != roomy+1 {
		t.Errorf("split %d+%d != the model and its projector, %d", onCard, inRAM, roomy+1)
	}
	if gap := card - onCard; gap < VRAMMargin+KVReserve {
		t.Errorf("the card keeps %d bytes free, want the margin and the window, %d", gap, VRAMMargin+KVReserve)
	}
	// A dense model has no experts to leave, so the reserve does not move it: over the card
	// is still the CPU, and how much context it gets is the user's setting, not the shelf's.
	if placement, _, _ := placementFor(roomy, card, KindDense); placement != PlacementFits {
		t.Errorf("dense at the roomy size = %q, want fits", placement)
	}
	if placement, _, _ := placementFor(usable+1, card, KindDense); placement != PlacementCPU {
		t.Errorf("dense over the card = %q, want cpu", placement)
	}
}

// TestOverSystemRAMLeavesWhatFitsAndWhatWasNotMeasuredAlone: the verdict is about the
// machine's memory, and an unmeasured machine gets no verdict at all.
func TestOverSystemRAMLeavesWhatFitsAndWhatWasNotMeasuredAlone(t *testing.T) {
	cases := []struct {
		name      string
		inRAM     int64
		systemRAM int64
		want      bool
	}{
		{"nothing measured", 13_366_323_584, 0, false},
		{"the A3B on 32 GiB", 13_366_323_584, 32 * GiB, false},
		{"the A3B on 8 GiB", 13_366_323_584, 8 * GiB, true},
		{"exactly what the machine has", 32 * GiB, 32 * GiB, false},
		{"one byte over", 32*GiB + 1, 32 * GiB, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := OverSystemRAM(c.inRAM, c.systemRAM); got != c.want {
				t.Errorf("OverSystemRAM(%d, %d) = %v, want %v", c.inRAM, c.systemRAM, got, c.want)
			}
		})
	}
}

func TestResolveADenseModelOverTheCardIsCPULabelled(t *testing.T) {
	lister := &fakeTree{t: t, files: map[string][]File{
		"unsloth/Qwen3.8-27B-GGUF": {
			gguf("Qwen3.8-27B-Q8_0.gguf", 29_050_000_000),
			gguf("mmproj-BF16.gguf", 930_000_000),
		},
	}}
	pick, err := Resolve(context.Background(), lister, row(t, "qwen38-27b-q8"), 16*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Placement != PlacementCPU {
		t.Errorf("placement = %q, want cpu — labelled, not hidden", pick.Placement)
	}
	if pick.OnCard != 0 || pick.InRAM != 29_050_000_000+930_000_000 {
		t.Errorf("a dense model over the card put %d on it and %d in RAM", pick.OnCard, pick.InRAM)
	}
}

func TestResolveWithoutAMeasurementClaimsNothing(t *testing.T) {
	lister := &fakeTree{t: t, files: map[string][]File{
		"XHToken/Spark-X2.6-4B-GGUF": {gguf("Spark-X2.6-4B-Q4_K_M.gguf", 3_543_441_312)},
	}}
	pick, err := Resolve(context.Background(), lister, row(t, "spark-x26-4b"), 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Placement != PlacementUnchecked {
		t.Errorf("placement = %q, want unchecked", pick.Placement)
	}
	if pick.OnCard != 0 || pick.InRAM != 0 {
		t.Errorf("an unchecked pick claimed a split: %d / %d", pick.OnCard, pick.InRAM)
	}
}

// TestResolveKeepsThePrismNeed: a ternary pick resolves like any other and carries the
// fork's requirement with it, because that is what the view marks and the installer
// refuses to run without.
func TestResolveKeepsThePrismNeed(t *testing.T) {
	lister := &fakeTree{t: t, files: map[string][]File{
		"prism-ml/Ternary-Bonsai-2.5-27B-GGUF": {
			gguf("Ternary-Bonsai-2.5-27B-PQ2_0.gguf", 7_253_354_848),
			gguf("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", 5_993_834_848),
			gguf("Ternary-Bonsai-2.5-27B-mmproj-BF16.gguf", 931_145_856),
			gguf("Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf", 629_246_976),
		},
	}}
	pick, err := Resolve(context.Background(), lister, row(t, "ternary-bonsai-27b"), 8*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	var prism, projector bool
	for _, need := range pick.Needs {
		switch need {
		case NeedPrism:
			prism = true
		case NeedProjector:
			projector = true
		}
	}
	if !prism {
		t.Fatalf("a ternary pick lost its Prism need: %v", pick.Needs)
	}
	if !projector || pick.ProjectorName != "Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf" {
		t.Errorf("projector = %q, want the smaller of the two", pick.ProjectorName)
	}
}

// TestResolveCountsTheProjectorAgainstTheCard: the projector is a second file the pick
// installs, and the card has to hold both, so the pair is what decides — including which
// quant the row names. On the 8 GiB tier the 5.99 GB `PTQ1_0` and its 0.63 GB projector
// are 6.62 GB inside the 7.5 GB the card leaves; a machine with 7 GiB free would hold
// those weights alone (6 GiB usable after the margin) but not the pair.
func TestResolveCountsTheProjectorAgainstTheCard(t *testing.T) {
	const (
		weights   = int64(5_993_834_848)
		projector = int64(629_246_976)
	)
	lister := &fakeTree{t: t, files: map[string][]File{
		"prism-ml/Ternary-Bonsai-2.5-27B-GGUF": {
			gguf("Ternary-Bonsai-2.5-27B-PQ2_0.gguf", 7_253_354_848),
			gguf("Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", weights),
			gguf("Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf", projector),
		},
	}}
	rec := row(t, "ternary-bonsai-27b")
	for _, tc := range []struct {
		name      string
		free      int64
		placement Placement
	}{
		{name: "the tier it is written for", free: 8 * GiB, placement: PlacementFits},
		{name: "a card the weights alone would fit", free: 7 * GiB, placement: PlacementCPU},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pick, err := Resolve(context.Background(), lister, rec, tc.free)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			// The smaller quant, out of the two the repository publishes: `PQ2_0`
			// would be 7.25 GB and miss the tier this row is written for.
			if pick.Size != weights {
				t.Fatalf("size = %d, want the PTQ1_0 weights; the projector has its own fields", pick.Size)
			}
			if pick.ProjectorSize != projector {
				t.Fatalf("projector = %d bytes, want %d", pick.ProjectorSize, projector)
			}
			if pick.OnCard+pick.InRAM != weights+projector {
				t.Errorf("the split covers %d bytes, want the model and its projector %d", pick.OnCard+pick.InRAM, weights+projector)
			}
			if pick.Placement != tc.placement {
				t.Errorf("placement = %q, want %q", pick.Placement, tc.placement)
			}
		})
	}
}

// TestBlockedIsTheRuntimeTheRowNeeds: a need and whether the fork's build is installed
// decide the marking, and a pick that needs no fork is installable either way.
func TestBlockedIsTheRuntimeTheRowNeeds(t *testing.T) {
	cases := []struct {
		name           string
		id             string
		prismInstalled bool
		want           string
	}{
		{name: "ternary without a fork build", id: "ternary-bonsai-27b", prismInstalled: false, want: "hub.needPrismHint"},
		{name: "ternary with the fork installed", id: "ternary-bonsai-27b", prismInstalled: true, want: ""},
		{name: "vision without the fork", id: "ornith-9b", prismInstalled: false, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pick := Pick{Recommendation: row(t, tc.id)}
			if got := pick.Blocked(tc.prismInstalled); got != tc.want {
				t.Errorf("Blocked = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveAPatternThatMatchesNothingIsNoMatch(t *testing.T) {
	lister := &fakeTree{t: t, files: map[string][]File{
		"XHToken/Spark-X2.6-4B-GGUF": {gguf("Spark-X2.6-4B-Q8_0.gguf", 4_375_021_824)},
	}}
	_, err := Resolve(context.Background(), lister, row(t, "spark-x26-4b"), 6*GiB)
	if !errors.Is(err, ErrNoMatch) {
		t.Fatalf("Resolve = %v, want ErrNoMatch so the row is dropped", err)
	}
}

func TestResolveAVisionPickWithoutAProjectorIsNoMatch(t *testing.T) {
	lister := &fakeTree{t: t, files: map[string][]File{
		"ornith-ai/Ornith-1.5-9B-GGUF": {gguf("Ornith-1.5-9B-Q4_K_M.gguf", 5_780_000_000)},
	}}
	_, err := Resolve(context.Background(), lister, row(t, "ornith-9b"), 8*GiB)
	if !errors.Is(err, ErrNoMatch) {
		t.Fatalf("Resolve = %v, want ErrNoMatch: half a vision model is not a pick", err)
	}
}

func TestResolvePassesARepositoryErrorThrough(t *testing.T) {
	boom := errors.New("the Hub is rate-limiting")
	repo := row(t, "lfm3-1.7b").Repo
	lister := &fakeTree{t: t, failOn: map[string]error{repo: boom}, files: map[string][]File{repo: nil}}
	if _, err := Resolve(context.Background(), lister, row(t, "lfm3-1.7b"), 6*GiB); !errors.Is(err, boom) {
		t.Fatalf("Resolve = %v, want the tree's error rather than a hidden row", err)
	}
}

// TestEveryRowIsShapedLikeItsComment pins what the table promises: a resolvable pattern,
// a reason, a version, a tier and a unique id. A row that fails this is a row nobody can
// draw.
func TestEveryRowIsShapedLikeItsComment(t *testing.T) {
	seen := map[string]bool{}
	for _, rec := range recommended {
		if rec.ID == "" || rec.Repo == "" || rec.Pattern == "" || rec.Why == "" || rec.Since == "" {
			t.Errorf("row %+v is missing a field", rec)
		}
		if seen[rec.ID] {
			t.Errorf("two rows share the id %q", rec.ID)
		}
		seen[rec.ID] = true
		if _, err := path.Match(rec.Pattern, "anything"); err != nil {
			t.Errorf("%s has a malformed pattern %q: %v", rec.ID, rec.Pattern, err)
		}
		if rec.TablePattern != "" {
			if _, err := path.Match(rec.TablePattern, "ngram/table.gguf"); err != nil {
				t.Errorf("%s has a malformed table pattern %q: %v", rec.ID, rec.TablePattern, err)
			}
		}
		if rec.MinVRAM <= 0 {
			t.Errorf("%s has no tier floor", rec.ID)
		}
		switch rec.Kind {
		case KindDense, KindMixture:
		default:
			t.Errorf("%s has the unknown kind %q", rec.ID, rec.Kind)
		}
		for _, need := range rec.Needs {
			if need != NeedProjector && need != NeedPrism && need != NeedDrafter {
				t.Errorf("%s needs %q, which no install can act on", rec.ID, need)
			}
		}
	}
}

// row looks a table row up by id, so a test fails loudly when the table is edited out
// from under it.
func row(t *testing.T, id string) Recommendation {
	t.Helper()
	for _, rec := range recommended {
		if rec.ID == id {
			return rec
		}
	}
	t.Fatalf("no recommendation with id %q", id)
	return Recommendation{}
}

// TestResolveInstallsASplitSet: a 35 GB quant is two files, and the row has to install
// both, name the first to llama.cpp, and place the part the machine holds rather than the
// part it downloads.
func TestResolveInstallsASplitSet(t *testing.T) {
	const (
		weights = int64(23_660_000_000)
		engram  = int64(11_520_000_000)
		project = int64(900_000_000)
	)
	rec := Recommendation{
		ID:        "qwen4-35b-a3b",
		Repo:      "unsloth/Qwen4-35B-A3B-GGUF",
		Pattern:   "*UD-Q4_K_M-00001-of-*.gguf",
		LazyShard: 2,
		MinVRAM:   16,
		Kind:      KindMixture,
		Needs:     []string{NeedProjector},
		Why:       "hub.why.qwen4",
	}
	lister := &fakeTree{t: t, files: map[string][]File{rec.Repo: {
		{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf", Size: weights, Digest: "sha256:aa"},
		{Path: "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00002-of-00002.gguf", Size: engram, Digest: "sha256:bb"},
		{Path: "mmproj-BF16.gguf", Size: project},
	}}}
	pick, err := Resolve(context.Background(), lister, rec, 16*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	// -m gets the first shard, which is the file the folder lists too.
	if pick.Path != "UD-Q4_K_M/Qwen4-35B-A3B-UD-Q4_K_M-00001-of-00002.gguf" {
		t.Errorf("path = %q, want the first shard", pick.Path)
	}
	if len(pick.Files) != 2 || pick.Files[0].Path != pick.Path || !pick.Files[1].Lazy {
		t.Fatalf("files = %+v, want both shards with the second lazy", pick.Files)
	}
	// The install is the whole set; the memory is the set less the engram, plus the
	// projector a vision row brings.
	if pick.Size != weights+engram {
		t.Errorf("size = %d, want the set's %d", pick.Size, weights+engram)
	}
	if pick.Resident != weights+project {
		t.Errorf("resident = %d, want weights and projector only (%d)", pick.Resident, weights+project)
	}
	if pick.LazyBytes != engram {
		t.Errorf("lazy = %d, want %d", pick.LazyBytes, engram)
	}
	// 24.56 GB against a 16 GiB card: 13 GiB stays beside its 32K window, the rest is RAM.
	if pick.Placement != PlacementExpertsRAM || pick.OnCard != 13*GiB {
		t.Errorf("placement = %q onCard %d, want experts-ram with 13 GiB", pick.Placement, pick.OnCard)
	}
}

// TestResolveInstallsASharedEngramTable: ISTA-DASLab's quant is shard 1 of 2 and the
// table lives once in ngram/; the pick has to fetch the smallest matching table, count
// its bytes as lazy, and place the weights plus projector rather than the download.
func TestResolveInstallsASharedEngramTable(t *testing.T) {
	const (
		weights = int64(15_540_000_000)
		table   = int64(21_760_000_000)
		big     = int64(40_960_000_000)
		project = int64(900_000_000)
	)
	rec := row(t, "qwen4-35b-a3b-gsq")
	lister := &fakeTree{t: t, files: map[string][]File{rec.Repo: {
		gguf("Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf", weights),
		gguf("ngram/Qwen4-35B-A3B-ngram-BF16.gguf", big),
		gguf("ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf", table),
		gguf("mmproj-Qwen4-35B-A3B-BF16.gguf", project),
	}}}
	pick, err := Resolve(context.Background(), lister, rec, 16*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Path != "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf" {
		t.Errorf("path = %q, want the first shard", pick.Path)
	}
	if len(pick.Files) != 2 || pick.Files[0].Path != pick.Path || !pick.Files[1].Lazy ||
		pick.Files[1].Path != "ngram/Qwen4-35B-A3B-ngram-Q8_0.gguf" {
		t.Fatalf("files = %+v, want the quant and the Q8_0 shared table as lazy", pick.Files)
	}
	if pick.Size != weights+table {
		t.Errorf("size = %d, want %d", pick.Size, weights+table)
	}
	if pick.LazyBytes != table {
		t.Errorf("lazy = %d, want %d", pick.LazyBytes, table)
	}
	if pick.Resident != weights+project {
		t.Errorf("resident = %d, want weights and projector only (%d)", pick.Resident, weights+project)
	}
	if pick.Placement != PlacementExpertsRAM || pick.OnCard != 13*GiB {
		t.Errorf("placement = %q onCard %d, want experts-ram with 13 GiB", pick.Placement, pick.OnCard)
	}
	// If a row ever names the table as its LazyShard as well, its bytes are still counted
	// once, not twice.
	rec.LazyShard = 2
	if again, err := Resolve(context.Background(), lister, rec, 16*GiB); err != nil {
		t.Fatalf("Resolve with LazyShard: %v", err)
	} else if again.LazyBytes != table {
		t.Errorf("LazyBytes = %d, want the table once (%d)", again.LazyBytes, table)
	}
}

func TestInstallSetExpandsEveryRowOfARepository(t *testing.T) {
	files := []File{
		gguf("Q-00001-of-00002.gguf", 10),
		gguf("Q-00002-of-00002.gguf", 20),
		gguf("ngram/Q-ngram-Q8_0.gguf", 30),
		gguf("mmproj-Q-F16.gguf", 5),
	}
	check := func(t *testing.T, set []PickFile, want []string) {
		t.Helper()
		if len(set) != len(want) {
			t.Fatalf("set = %+v, want paths %v", set, want)
		}
		for i := range want {
			if set[i].Path != want[i] {
				t.Errorf("set[%d] = %q, want %q", i, set[i].Path, want[i])
			}
		}
	}

	// Any shard row installs the complete set and the matching projector, not one part.
	check(t, InstallSet(files, files[1]), []string{files[0].Path, files[1].Path, files[3].Path})

	// A partial set gets its shared table (marked lazy) in place of the missing last shard.
	partial := []File{files[0], files[2], files[3]}
	set := InstallSet(partial, partial[0])
	check(t, set, []string{files[0].Path, files[2].Path, files[3].Path})
	if !set[1].Lazy || set[0].Lazy || set[2].Lazy {
		t.Errorf("partial set = %+v, want only the shared table lazy", set)
	}

	// A table or projector row stays that one file.
	table := InstallSet(files, files[2])
	check(t, table, []string{files[2].Path})
	if !table[0].Lazy {
		t.Errorf("table row = %+v, want it lazy", table)
	}
	check(t, InstallSet(files, files[3]), []string{files[3].Path})
}

// TestResolveMuseGlimmerUsesOfficialModelAndProjector: Meta's repository also carries a
// dflash drafter that matches a loose Q4_K pattern; the row installs the 30B model, its
// projector and the matching drafter, and its floor is 24 GiB because the 19.23 GB set
// does not fit 16 GiB.
func TestResolveMuseGlimmerUsesOfficialModelAndProjector(t *testing.T) {
	const (
		model   = int64(15_686_273_440)
		project = int64(1_664_293_760)
		draft   = int64(1_883_980_192)
	)
	rec := row(t, "muse-glimmer-1.5-30b")
	if rec.MinVRAM != 24 || rec.Kind != KindDense {
		t.Fatalf("row = %+v, want a 24 GiB dense pick", rec)
	}
	const draftName = "dflash-Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf"
	if ok, err := path.Match(strings.ToLower(rec.Pattern), strings.ToLower(draftName)); err != nil || ok {
		t.Errorf("pattern %q matches the drafter %q (%v), want only the model", rec.Pattern, draftName, err)
	}
	lister := &fakeTree{t: t, files: map[string][]File{rec.Repo: {
		gguf("Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf", model),
		gguf(draftName, draft),
		gguf("mmproj-Muse-Glimmer-1.5-30B-INT4.gguf", project),
	}}}
	pick, err := Resolve(context.Background(), lister, rec, 24*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Path != "Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf" || pick.Projector != "mmproj-Muse-Glimmer-1.5-30B-INT4.gguf" {
		t.Errorf("pick = %+v, want Meta's model and projector", pick)
	}
	if pick.Drafter != draftName || pick.DrafterSize != draft {
		t.Errorf("drafter = %q (%d), want %q (%d)", pick.Drafter, pick.DrafterSize, draftName, draft)
	}
	if pick.Size != model || pick.Resident != model+project+draft {
		t.Errorf("size/resident = %d/%d, want %d/%d", pick.Size, pick.Resident, model, model+project+draft)
	}
	if pick.Placement != PlacementFits || pick.OnCard != model+project+draft || pick.InRAM != 0 {
		t.Errorf("placement = %q onCard %d inRAM %d, want fits with model, projector and drafter", pick.Placement, pick.OnCard, pick.InRAM)
	}
	if low, err := Resolve(context.Background(), lister, rec, 16*GiB); err != nil {
		t.Fatalf("Resolve at 16 GiB: %v", err)
	} else if low.Placement != PlacementCPU {
		t.Errorf("placement on 16 GiB = %q, want CPU only: 19.23 GB exceeds 15 GiB usable", low.Placement)
	}
	// A row that needs the drafter is not offered when the repository no longer has one.
	without, err := Resolve(context.Background(), &fakeTree{t: t, files: map[string][]File{rec.Repo: {
		gguf("Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf", model),
		gguf("mmproj-Muse-Glimmer-1.5-30B-INT4.gguf", project),
	}}}, rec, 24*GiB)
	if !errors.Is(err, ErrNoMatch) {
		t.Errorf("Resolve without the drafter = %+v, %v; want ErrNoMatch", without, err)
	}
}

// TestResolveMuseGlimmerTextRowSkipsProjectorOnTwentyGiB: the 20 GiB row takes Unsloth's
// UD-Q4_K_XL text model with no projector and its matching DFlash drafter, so the pair
// still fits a 20 GiB card's 19 GiB usable. A 16 GiB card sees neither Muse row.
func TestResolveMuseGlimmerTextRowSkipsProjectorOnTwentyGiB(t *testing.T) {
	const (
		model   = int64(15_686_273_120)
		project = int64(1_664_293_824)
		draft   = int64(1_883_987_232)
	)
	rec := row(t, "muse-glimmer-1.5-30b-20")
	if rec.MinVRAM != 20 || rec.Kind != KindDense || len(rec.Needs) != 1 || rec.Needs[0] != NeedDrafter {
		t.Fatalf("row = %+v, want a 20 GiB dense pick that needs only a drafter", rec)
	}
	const draftName = "dflash-Muse-Glimmer-1.5-30B-Q4_K_M.gguf"
	if ok, err := path.Match(strings.ToLower(rec.Pattern), strings.ToLower(draftName)); err != nil || ok {
		t.Errorf("pattern %q matches the drafter %q (%v), want only the model", rec.Pattern, draftName, err)
	}
	lister := &fakeTree{t: t, files: map[string][]File{rec.Repo: {
		gguf("Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", model),
		gguf(draftName, draft),
		gguf("mmproj-Muse-Glimmer-1.5-30B-Q4_K_M.gguf", project),
	}}}
	pick, err := Resolve(context.Background(), lister, rec, 20*GiB)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if pick.Path != "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf" || pick.Projector != "" {
		t.Errorf("pick = %+v, want Unsloth's text model and no projector", pick)
	}
	if pick.Drafter != draftName || pick.DrafterSize != draft {
		t.Errorf("drafter = %q (%d), want %q (%d)", pick.Drafter, pick.DrafterSize, draftName, draft)
	}
	if pick.Size != model || pick.Resident != model+draft || len(pick.Files) != 1 || pick.Files[0].Path != pick.Path {
		t.Errorf("size/resident/files = %d/%d/%+v, want the model %d plus the drafter %d", pick.Size, pick.Resident, pick.Files, model, draft)
	}
	if pick.Placement != PlacementFits || pick.OnCard != model+draft || pick.InRAM != 0 {
		t.Errorf("placement = %q onCard %d inRAM %d, want fits with the model and drafter", pick.Placement, pick.OnCard, pick.InRAM)
	}

	var at20 []string
	for _, r := range RecommendationsFor(20 * GiB) {
		at20 = append(at20, r.ID)
		if r.ID == "muse-glimmer-1.5-30b" {
			t.Error("the 24 GiB Muse row was offered to a 20 GiB card")
		}
	}
	if !strings.Contains(strings.Join(at20, ","), "muse-glimmer-1.5-30b-20") {
		t.Errorf("20 GiB tier rows = %v, want the text-only Muse row", at20)
	}
	for _, r := range RecommendationsFor(16 * GiB) {
		if strings.HasPrefix(r.ID, "muse-glimmer-1.5-30b") {
			t.Errorf("16 GiB tier offered the Muse row %q", r.ID)
		}
	}
}

// TestInstallSetIncludesTheMatchingDrafter: a repository row for a Muse quant finds
// its dflash sibling by model tokens, and a drafter row stays a single file.
func TestInstallSetIncludesTheMatchingDrafter(t *testing.T) {
	model := gguf("Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", 100)
	draft := gguf("dflash-Muse-Glimmer-1.5-30B-Q4_K_M.gguf", 20)
	files := []File{model, draft, gguf("other-model.gguf", 50), gguf("dflash-other-model-Q4_K.gguf", 10)}
	set := InstallSet(files, model)
	if len(set) != 2 || set[0].Path != model.Path || set[1].Path != draft.Path {
		t.Errorf("set = %+v, want the model and its matching drafter only", set)
	}
	if alone := InstallSet(files, draft); len(alone) != 1 || alone[0].Path != draft.Path {
		t.Errorf("drafter row = %+v, want only itself", alone)
	}
}

func TestResolveRefusesASharedTableRowWithoutTheTable(t *testing.T) {
	rec := row(t, "qwen4-35b-a3b-gsq")
	lister := &fakeTree{t: t, files: map[string][]File{rec.Repo: {
		gguf("Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-00001-of-00002.gguf", 15_540_000_000),
		gguf("mmproj-Qwen4-35B-A3B-BF16.gguf", 900_000_000),
	}}}
	if _, err := Resolve(context.Background(), lister, rec, 16*GiB); !errors.Is(err, ErrNoMatch) {
		t.Errorf("Resolve without the shared table = %v, want ErrNoMatch", err)
	}
}

// TestResolveRefusesHalfASet: a set with a shard missing downloads perfectly and cannot
// load, so the row is dropped — the same answer a pattern that matched nothing gets.
func TestResolveRefusesHalfASet(t *testing.T) {
	rec := Recommendation{ID: "split", Repo: "org/split", Pattern: "*Q-00001-of-*.gguf", MinVRAM: 4, Kind: KindDense}
	lister := &fakeTree{t: t, files: map[string][]File{rec.Repo: {
		{Path: "Q-00001-of-00003.gguf", Size: 10},
		{Path: "Q-00003-of-00003.gguf", Size: 20},
	}}}
	if _, err := Resolve(context.Background(), lister, rec, 8*GiB); !errors.Is(err, ErrNoMatch) {
		t.Errorf("Resolve on a set with a gap = %v, want ErrNoMatch", err)
	}
}
