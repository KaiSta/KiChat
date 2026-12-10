package hub

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestPictureSetsStillResolve is the maintenance story for the picture shelf, exactly as
// TestRecommendedRowsStillExist is for the chat table: every curated set is walked against
// the real Hub, and the test fails when a repository, a pattern or a part is gone.
//
// It matters more here than there, because a picture set spans two or three repositories and
// a part in another one is the half that cannot be inferred: the transformer's header never
// names its VAE, so a pattern that rotted is a row whose files cannot be found by any other
// means.
//
// Gated by KICHAT_LIVE=1 (`.claude/skills/live-tests`). A skip is not a pass: this has to be
// run before a release that ships the table.
func TestPictureSetsStillResolve(t *testing.T) {
	if os.Getenv("KICHAT_LIVE") == "" {
		t.Skip("KICHAT_LIVE is not set")
	}
	client := NewClient(WithTimeout(45 * time.Second))
	ctx := context.Background()
	for _, set := range PictureSets() {
		// Resolved with nothing measured: placement is not what this checks, and a figure
		// would make the result depend on the machine that ran it.
		pic, err := ResolvePicture(ctx, client, set, 0)
		if err != nil {
			t.Errorf("%s: %v", set.ID, err)
			continue
		}
		if len(pic.Files) != len(set.Parts) {
			t.Errorf("%s: %d parts resolved, %d in the table", set.ID, len(pic.Files), len(set.Parts))
		}
		var total int64
		for _, file := range pic.Files {
			if file.Size <= 0 {
				t.Errorf("%s: %s reports no size", set.ID, file.Name)
			}
			// A part in a gated repository fails for every user without a token, which is
			// the state this build ships — so the row must be readable anonymously, and the
			// tree call above is what proves it.
			if file.Name == "" {
				t.Errorf("%s: a part resolved to no name", set.ID)
			}
			total += file.Size
		}
		if pic.Size != total {
			t.Errorf("%s: size %d, parts add up to %d", set.ID, pic.Size, total)
		}
	}
}
