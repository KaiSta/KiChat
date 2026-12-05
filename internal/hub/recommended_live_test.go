package hub

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"
)

// TestRecommendedRowsStillExist is the whole maintenance story for the table, as
// documentation/STORE.md §7.4 puts it: every curated row is walked against the real Hub
// and fails when its repository, pattern or projector is gone.
//
// Gated by KICHAT_LIVE=1 like every live test here (`.claude/skills/live-tests`): offline
// tests never touch the network, and a skip is not a pass — this one has to be run before
// a release that ships the table, because the table is the only thing in the app that
// names another vendor's files.
func TestRecommendedRowsStillExist(t *testing.T) {
	if os.Getenv("KICHAT_LIVE") == "" {
		t.Skip("KICHAT_LIVE is not set")
	}
	client := NewClient(WithTimeout(45 * time.Second))
	ctx := context.Background()
	for _, rec := range recommended {
		files, err := client.Tree(ctx, rec.Repo, "main")
		if err != nil {
			t.Errorf("%s: %s: %v", rec.ID, rec.Repo, err)
			continue
		}
		model, ok := matchFile(files, rec.Pattern)
		if !ok {
			t.Errorf("%s: %q matches no file in %s", rec.ID, rec.Pattern, rec.Repo)
			continue
		}
		if model.Size <= 0 {
			t.Errorf("%s: %s reports no size", rec.ID, model.Path)
		}
		var projector File
		if slices.Contains(rec.Needs, NeedProjector) {
			found, ok := projectorFor(files)
			if !ok {
				t.Errorf("%s: needs a projector and %s has none", rec.ID, rec.Repo)
				continue
			}
			if found.Size <= 0 {
				t.Errorf("%s: projector %s reports no size", rec.ID, found.Path)
			}
			projector = found
		}
		// A dense row has to fit the card its own floor names — weights plus the projector it
		// installs — or that tier reads the pick *CPU only*: the defect `PTQ1_0` and the
		// Spark 2.5 row exist to avoid. A mixture is exempt, its cost being the active path.
		if rec.Kind == KindDense && model.Size > 0 {
			placed, _, _ := placementFor(model.Size+projector.Size, rec.MinVRAM*GiB, rec.Kind)
			if placed != PlacementFits {
				t.Errorf("%s: %d bytes with its projector reads %q on its own %d GiB floor",
					rec.ID, model.Size+projector.Size, placed, rec.MinVRAM)
			}
		}
	}
}
