package hub

import (
	"context"
	"os"
	"path"
	"testing"
	"time"

	rt "kichat/internal/runtime"
)

// TestRecommendedRowsStillExist is the whole maintenance story for the table, as
// documentation/STORE.md §7.4 puts it: every curated row is walked against the real Hub
// and fails when its repository, pattern, shards or projector is gone.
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
		// Resolved at its own floor, which is the machine the row was written for: the same
		// call the shelf makes, so a set, a projector and a placement are checked as the
		// user would meet them.
		pick, err := Resolve(ctx, client, rec, rec.MinVRAM*GiB)
		if err != nil {
			t.Errorf("%s: %v", rec.ID, err)
			continue
		}
		if pick.Size <= 0 {
			t.Errorf("%s: %s reports no size", rec.ID, pick.Path)
		}
		if pick.Resident <= 0 {
			t.Errorf("%s: %s reports no resident figure", rec.ID, pick.Path)
		}
		if rt.IsSplitShard(path.Base(pick.Path)) {
			// A split row has to stay a whole set: every shard installs, and the first one
			// is what llama.cpp is given. A re-split upstream fails here rather than in a
			// row whose figures were derived from a layout that no longer holds.
			if len(pick.Files) < 2 || pick.Files[0].Path != pick.Path {
				t.Errorf("%s: a split set resolved to %d files, first %q", rec.ID, len(pick.Files), pick.Path)
			}
			// A lazy row names the engram's shard: Unsloth publishes it as the last file of
			// the set, so a count that no longer matches means the figure is wrong, not
			// that the row is a little stale.
			if rec.LazyShard > 0 && len(pick.Files) != rec.LazyShard {
				t.Errorf("%s: %d shards, but LazyShard says the read-from-disk file is shard %d",
					rec.ID, len(pick.Files), rec.LazyShard)
			}
		} else if len(pick.Files) != 1 || rec.LazyShard != 0 {
			t.Errorf("%s: a single file resolved with %d entries and LazyShard %d", rec.ID, len(pick.Files), rec.LazyShard)
		}
		if rec.TablePattern != "" {
			lazy := 0
			for _, file := range pick.Files {
				if file.Lazy {
					lazy++
				}
			}
			if lazy != 1 || pick.LazyBytes <= 0 {
				t.Errorf("%s: shared table resolved with %d lazy files and %d lazy bytes", rec.ID, lazy, pick.LazyBytes)
			}
		}
		// A dense row has to fit the card its own floor names — weights plus the projector it
		// installs — or that tier reads the pick *CPU only*: the defect `PTQ1_0` and the
		// Spark 2.5 row exist to avoid. A mixture is exempt, its cost being the active path.
		if rec.Kind == KindDense && pick.Placement != PlacementFits {
			t.Errorf("%s: %d bytes resident reads %q on its own %d GiB floor",
				rec.ID, pick.Resident, pick.Placement, rec.MinVRAM)
		}
	}
}
