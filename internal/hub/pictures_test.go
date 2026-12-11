package hub

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"testing"
)

// fakeTrees serves a repository's file list from memory, so the table's resolution is
// pinned without the network.
type fakeTrees map[string][]File

func (f fakeTrees) Tree(_ context.Context, repo, revision string) ([]File, error) {
	files, ok := f[repo]
	if !ok {
		return nil, errors.New("fake: no such repository: " + repo)
	}
	return files, nil
}

// countingTrees answers the same way and records how often each repository was read. A set
// that names one repository twice must still cost one tree call: two of the three rows do.
type countingTrees struct {
	files map[string][]File
	reads map[string]int
}

func (c *countingTrees) Tree(_ context.Context, repo, revision string) ([]File, error) {
	c.reads[repo]++
	files, ok := c.files[repo]
	if !ok {
		return nil, errors.New("fake: no such repository: " + repo)
	}
	return files, nil
}

// TestPictureSetsAreWellFormed is the table's own shape check, and the reason a malformed
// row fails here instead of on a user's screen: an id is the bridge's key, a role is the
// setting the file is written into, and a pattern that does not parse matches nothing.
func TestPictureSetsAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, set := range PictureSets() {
		if set.ID == "" || set.Name == "" || set.Why == "" || set.Since == "" {
			t.Errorf("%q: an empty id, name, why or since", set.ID)
		}
		if seen[set.ID] {
			t.Errorf("%q: two rows share one id, and the id is what Use for drawing names", set.ID)
		}
		seen[set.ID] = true
		if len(set.Parts) == 0 {
			t.Fatalf("%q: no parts", set.ID)
		}
		// A set draws through exactly one of the two slots: `-m` for a checkpoint, and
		// `--diffusion-model` for a pipeline of parts. Both is the contradiction the
		// backend refuses, and neither is a set that cannot draw.
		checkpoints, diffusions := 0, 0
		for _, part := range set.Parts {
			switch part.Role {
			case PictureRoleCheckpoint:
				checkpoints++
			case PictureRoleDiffusion:
				diffusions++
			case PictureRoleVAE, PictureRoleLLM, PictureRoleClipL, PictureRoleClipG, PictureRoleT5XXL:
			default:
				t.Errorf("%q: unknown role %q, which no settings field would take", set.ID, part.Role)
			}
			if part.Repo == "" {
				t.Errorf("%q: a part names no repository", set.ID)
			}
			if _, err := path.Match(part.Pattern, "probe"); err != nil {
				t.Errorf("%q: pattern %q does not parse: %v", set.ID, part.Pattern, err)
			}
		}
		if checkpoints+diffusions != 1 {
			t.Errorf("%q: %d checkpoints and %d diffusion models, want exactly one of the two",
				set.ID, checkpoints, diffusions)
		}
	}
}

// TestResolvePictureReadsEveryPartWithItsRole walks a set across two repositories: the
// roles, the names, the sizes and the total are what the window and the settings are built
// from, so all four are pinned.
func TestResolvePictureReadsEveryPartWithItsRole(t *testing.T) {
	set := PictureSet{
		ID:   "test-set",
		Name: "Test",
		Parts: []PicturePart{
			{Role: PictureRoleDiffusion, Repo: "org/diffusion", Pattern: "*Q4_K_M.gguf"},
			{Role: PictureRoleVAE, Repo: "org/diffusion", Pattern: "*VAE*.safetensors"},
			{Role: PictureRoleLLM, Repo: "org/encoder", Pattern: "*Q4_K_M.gguf"},
		},
	}
	lister := &countingTrees{
		files: map[string][]File{
			"org/diffusion": {
				{Path: "Qwen_Image-Q4_K_M.gguf", Size: 13_000},
				{Path: "Qwen_Image-Q8_0.gguf", Size: 21_000},
				{Path: "VAE/Qwen_Image-VAE.safetensors", Size: 254, Digest: "sha256:abc"},
			},
			"org/encoder": {
				{Path: "Qwen2.5-VL-7B-Instruct.Q4_K_M.gguf", Size: 4_600},
			},
		},
		reads: map[string]int{},
	}

	pic, err := ResolvePicture(context.Background(), lister, set, 32*GiB)
	if err != nil {
		t.Fatalf("ResolvePicture: %v", err)
	}
	if len(pic.Files) != 3 {
		t.Fatalf("files = %d, want 3", len(pic.Files))
	}
	want := []struct {
		role, name string
		size       int64
	}{
		{PictureRoleDiffusion, "Qwen_Image-Q4_K_M.gguf", 13_000},
		{PictureRoleVAE, "Qwen_Image-VAE.safetensors", 254},
		{PictureRoleLLM, "Qwen2.5-VL-7B-Instruct.Q4_K_M.gguf", 4_600},
	}
	for i, expected := range want {
		got := pic.Files[i]
		if got.Role != expected.role || got.Name != expected.name || got.Size != expected.size {
			t.Errorf("file %d = %s %s %d, want %s %s %d",
				i, got.Role, got.Name, got.Size, expected.role, expected.name, expected.size)
		}
	}
	if wantTotal := int64(13_000 + 254 + 4_600); pic.Size != wantTotal {
		t.Errorf("size = %d, want %d", pic.Size, wantTotal)
	}
	if pic.Files[1].Digest != "sha256:abc" {
		t.Errorf("the VAE's digest was dropped: %q", pic.Files[1].Digest)
	}
	// A subdirectory is part of the path, not part of the name: the VAE is installed
	// under `VAE/`, which is where the repository publishes it.
	if pic.Files[1].Path != "VAE/Qwen_Image-VAE.safetensors" {
		t.Errorf("path = %q, want the repository's own path", pic.Files[1].Path)
	}
	if pic.Placement != PlacementFits {
		t.Errorf("placement = %s, want fits", pic.Placement)
	}
	// Two parts name one repository; reading its tree twice is a request nobody needs.
	if lister.reads["org/diffusion"] != 1 {
		t.Errorf("the shared repository was read %d times, want 1", lister.reads["org/diffusion"])
	}
}

// TestResolvePictureDropsASetWithAMissingPart: a pattern that matches nothing is ErrNoMatch,
// which is what hides the row instead of offering an Install that 404s — and half a set is
// worse than none.
func TestResolvePictureDropsASetWithAMissingPart(t *testing.T) {
	set := PictureSet{
		ID:   "test-set",
		Name: "Test",
		Parts: []PicturePart{
			{Role: PictureRoleCheckpoint, Repo: "org/ckpt", Pattern: "*checkpoint.safetensors"},
			{Role: PictureRoleVAE, Repo: "org/ckpt", Pattern: "*vae.safetensors"},
		},
	}
	lister := fakeTrees{"org/ckpt": {{Path: "model-checkpoint.safetensors", Size: 10}}}
	if _, err := ResolvePicture(context.Background(), lister, set, 0); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("err = %v, want ErrNoMatch", err)
	}
}

// TestPictureInstalledNeedsEveryPart: a set with its transformer but not its VAE is not
// installed. The row would otherwise say Use for drawing over a folder that cannot draw.
func TestPictureInstalledNeedsEveryPart(t *testing.T) {
	root := t.TempDir()
	pic := Picture{
		Files: []PictureFile{
			{Role: PictureRoleDiffusion, Repo: "org/repo", Path: "model.gguf"},
			{Role: PictureRoleVAE, Repo: "org/repo", Path: "vae/model-vae.safetensors"},
		},
	}
	if PictureInstalled(root, pic) {
		t.Fatal("an empty folder reads as installed")
	}
	writeFile(t, root, pic.Files[0])
	if PictureInstalled(root, pic) {
		t.Fatal("a set missing its VAE reads as installed")
	}
	writeFile(t, root, pic.Files[1])
	if !PictureInstalled(root, pic) {
		t.Fatal("a complete set does not read as installed")
	}
}

// TestUninstallPictureLeavesAFileItDoesNotOwn: the uninstall deletes exactly the parts a
// resolved set names, and prunes only folders that are then empty. A second model beside it
// survives.
func TestUninstallPictureLeavesAFileItDoesNotOwn(t *testing.T) {
	root := t.TempDir()
	pic := Picture{
		Files: []PictureFile{
			{Role: PictureRoleCheckpoint, Repo: "org/repo", Path: "model.safetensors"},
		},
	}
	writeFile(t, root, pic.Files[0])
	// A model the set does not name, in the same folder: the uninstall may not take it, and
	// the folders may not be pruned while it is there.
	stranger := filepath.Join(root, "org", "repo", "other-model.gguf")
	if err := os.WriteFile(stranger, []byte("another model"), 0o644); err != nil {
		t.Fatalf("write the stranger: %v", err)
	}
	freed, err := UninstallPicture(root, pic)
	if err != nil {
		t.Fatalf("UninstallPicture: %v", err)
	}
	if freed != int64(len("weights")) {
		t.Errorf("freed = %d, want %d", freed, len("weights"))
	}
	if _, err := os.Stat(filepath.Join(root, "org", "repo", "model.safetensors")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the set's own file is still there")
	}
	if _, err := os.Stat(stranger); err != nil {
		t.Errorf("a file the set does not name was deleted: %v", err)
	}
	// And a second call removes nothing and frees nothing, which is what a double click or
	// a stale row produces.
	again, err := UninstallPicture(root, pic)
	if err != nil || again != 0 {
		t.Errorf("second uninstall = %d, %v; want 0, nil", again, err)
	}
}

// TestPicturePlacement pins the one verdict a picture row makes. It is not the chat table's
// arithmetic: no KV cache, no experts, and no measured working figure — only the set's
// bytes against the free memory that was read.
func TestPicturePlacement(t *testing.T) {
	cases := []struct {
		name       string
		size, free int64
		want       Placement
	}{
		{"nothing measured", 8 * GiB, 0, PlacementUnchecked},
		{"no size", 0, 8 * GiB, PlacementUnchecked},
		{"inside the card", 6 * GiB, 8 * GiB, PlacementFits},
		{"exactly the card", 8 * GiB, 8 * GiB, PlacementFits},
		{"over it", 9 * GiB, 8 * GiB, PlacementCPU},
	}
	for _, tc := range cases {
		if got := PicturePlacement(tc.size, tc.free); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestTheFluxRowsNameTheirGatedVAE pins the rows whose download needs a token: each FLUX
// set's autoencoder answers 401 anonymously, and it is named exactly. A `*vae*` pattern here
// would also match the repository's `vae/` folder entry and its 0.17 GB sibling, and the
// licence a user accepted would buy the wrong file.
//
// The encoders are pinned beside it because a row that lost one draws nothing: FLUX 1 reads
// a CLIP and a T5 together, FLUX 3 one language model.
func TestTheFluxRowsNameTheirGatedVAE(t *testing.T) {
	want := map[string]struct {
		vae      string
		encoders []string
	}{
		"flux-schnell": {"black-forest-labs/FLUX.1-schnell", []string{PictureRoleClipL, PictureRoleT5XXL}},
		"flux3-klein":  {"black-forest-labs/flux-3-image-klein", []string{PictureRoleLLM}},
	}
	for id, gate := range want {
		set, ok := PictureSetByID(id)
		if !ok {
			t.Fatalf("the table lost its %s row", id)
		}
		if !set.Gated {
			t.Errorf("%s is not marked gated, so the store offers a download that answers 401", id)
		}
		parts := map[string]PicturePart{}
		for _, part := range set.Parts {
			parts[part.Role] = part
		}
		vae, ok := parts[PictureRoleVAE]
		if !ok {
			t.Fatalf("%s has no VAE", id)
		}
		if vae.Repo != gate.vae || vae.Pattern != "ae.safetensors" {
			t.Errorf("%s: vae = %s %q, want the gated autoencoder by its exact name", id, vae.Repo, vae.Pattern)
		}
		for _, role := range gate.encoders {
			if _, ok := parts[role]; !ok {
				t.Errorf("%s has no %s", id, role)
			}
		}
	}
	// Gated is a fact about the files, not a default: those two rows are the only ones behind
	// a licence.
	for _, other := range PictureSets() {
		if _, gated := want[other.ID]; gated {
			continue
		}
		if other.Gated {
			t.Errorf("%s is marked gated, and none of its files are behind a licence", other.ID)
		}
	}
}

// TestRecordedPictureNeedsItsFilesAndTakesTheirSizesFromTheDisk is the record's one rule:
// it names files, and the folder says whether they are there. A record that survived a
// manual delete must not offer an Uninstall of nothing, and a size the record wrote is
// worth less than the one the disk reports.
func TestRecordedPictureNeedsItsFilesAndTakesTheirSizesFromTheDisk(t *testing.T) {
	root := t.TempDir()
	set := PictureSet{ID: "test-set", Name: "Test"}
	pic := Picture{
		PictureSet: set,
		Files: []PictureFile{
			{Role: PictureRoleCheckpoint, Repo: "org/repo", Path: "model.safetensors", Size: 999},
		},
	}
	if _, ok := RecordedPicture(root, set); ok {
		t.Fatal("an empty folder has a set to record")
	}
	if err := RememberPicture(root, pic); err != nil {
		t.Fatalf("RememberPicture: %v", err)
	}
	if _, ok := RecordedPicture(root, set); ok {
		t.Fatal("the record claims a set whose file is not on disk")
	}
	writeFile(t, root, pic.Files[0])

	got, ok := RecordedPicture(root, set)
	if !ok {
		t.Fatal("a set that is on disk does not read from the record")
	}
	if len(got.Files) != 1 {
		t.Fatalf("files = %d, want 1", len(got.Files))
	}
	file := got.Files[0]
	if file.Role != PictureRoleCheckpoint || file.Name != "model.safetensors" || file.Path != "model.safetensors" {
		t.Errorf("file = %+v, want the recorded part with its name from its path", file)
	}
	// The record wrote 999; the file is 7 bytes of "weights".
	if file.Size != int64(len("weights")) || got.Size != int64(len("weights")) {
		t.Errorf("size = %d, set size = %d; want the figures on disk", file.Size, got.Size)
	}
	// The table's name and reason come with it, because the row still shows them.
	if got.Name != "Test" {
		t.Errorf("name = %q, want the table's", got.Name)
	}
	if err := ForgetPicture(root, "test-set"); err != nil {
		t.Fatalf("ForgetPicture: %v", err)
	}
	if _, ok := RecordedPicture(root, set); ok {
		t.Error("the set survived being forgotten")
	}
}

// TestRememberPictureKeepsTheOtherSets: the record holds every installed set, so writing one
// again must not take the others with it — the second visit to the shelf must not make the
// first set un-uninstallable.
func TestRememberPictureKeepsTheOtherSets(t *testing.T) {
	root := t.TempDir()
	sets := []PictureSet{{ID: "first", Name: "First"}, {ID: "second", Name: "Second"}}
	for _, set := range sets {
		pic := Picture{PictureSet: set, Files: []PictureFile{
			{Role: PictureRoleCheckpoint, Repo: "org/repo", Path: set.ID + ".safetensors"},
		}}
		writeFile(t, root, pic.Files[0])
		if err := RememberPicture(root, pic); err != nil {
			t.Fatalf("RememberPicture(%s): %v", set.ID, err)
		}
		// A second read of the shelf writes the same set again.
		if err := RememberPicture(root, pic); err != nil {
			t.Fatalf("RememberPicture(%s) again: %v", set.ID, err)
		}
	}
	rec, err := readPictureRecord(root)
	if err != nil {
		t.Fatalf("readPictureRecord: %v", err)
	}
	if len(rec.Sets) != 2 {
		t.Fatalf("recorded sets = %d, want 2: one set's write took the other's", len(rec.Sets))
	}
	for _, set := range sets {
		if _, ok := RecordedPicture(root, set); !ok {
			t.Errorf("%s is not in the record", set.ID)
		}
	}
}

// TestAnOlderRecordStillReads: the record outlives the build that wrote it, and the file an
// earlier build left still names its sets. JSON ignores the version key that used to be
// there, which is why dropping the field needs no migration.
func TestAnOlderRecordStillReads(t *testing.T) {
	root := t.TempDir()
	body := `{"version":1,"sets":[{"id":"old","files":[{"role":"checkpoint","repo":"org/repo","path":"model.safetensors"}]}]}`
	if err := os.WriteFile(filepath.Join(root, pictureRecordFile), []byte(body), 0o644); err != nil {
		t.Fatalf("write the old record: %v", err)
	}
	writeFile(t, root, PictureFile{Role: PictureRoleCheckpoint, Repo: "org/repo", Path: "model.safetensors"})
	if _, ok := RecordedPicture(root, PictureSet{ID: "old"}); !ok {
		t.Error("a record written before the version field was dropped no longer reads")
	}
}

// TestRememberPictureKeepsARenamedFile pins why the record merges rather than replaces. The
// Hub now names a new file for the set and the install's copy is still on disk, so an
// uninstall has to remove both; a part whose file is gone is dropped instead, because the
// folder is the authority on what is there.
func TestRememberPictureKeepsARenamedFile(t *testing.T) {
	root := t.TempDir()
	set := PictureSet{ID: "renamed", Name: "Renamed"}
	old := PictureFile{Role: PictureRoleDiffusion, Repo: "org/repo", Path: "old.gguf", Name: "old.gguf"}
	current := PictureFile{Role: PictureRoleDiffusion, Repo: "org/repo", Path: "new.gguf", Name: "new.gguf"}

	writeFile(t, root, old)
	if err := RememberPicture(root, Picture{PictureSet: set, Files: []PictureFile{old}}); err != nil {
		t.Fatalf("RememberPicture(old): %v", err)
	}
	writeFile(t, root, current)
	if err := RememberPicture(root, Picture{PictureSet: set, Files: []PictureFile{current}}); err != nil {
		t.Fatalf("RememberPicture(new): %v", err)
	}
	got, ok := RecordedPicture(root, set)
	if !ok {
		t.Fatal("the set is not in the record")
	}
	if len(got.Files) != 2 {
		t.Fatalf("files = %d, want the new name and the copy still on disk: %+v", len(got.Files), got.Files)
	}

	// The old copy is deleted by hand, so the next write drops it.
	oldTarget, err := PicturePath(root, old)
	if err != nil {
		t.Fatalf("PicturePath: %v", err)
	}
	if err := os.Remove(oldTarget); err != nil {
		t.Fatalf("remove the old part: %v", err)
	}
	if err := RememberPicture(root, Picture{PictureSet: set, Files: []PictureFile{current}}); err != nil {
		t.Fatalf("RememberPicture after the delete: %v", err)
	}
	got, ok = RecordedPicture(root, set)
	if !ok {
		t.Fatal("the set is gone from the record after one part left the disk")
	}
	if len(got.Files) != 1 || got.Files[0].Path != current.Path {
		t.Errorf("files = %+v, want only the part that is still there", got.Files)
	}
}

// TestWithRecordedFilesKeepsBothVersions pins the case a publisher's rename creates: the Hub
// names a file that is not here, the folder holds the one that was installed, and the set to
// delete is both — otherwise the old multi-gigabyte file is orphaned forever.
func TestWithRecordedFilesKeepsBothVersions(t *testing.T) {
	resolved := Picture{Files: []PictureFile{
		{Role: PictureRoleCheckpoint, Repo: "org/repo", Path: "new.safetensors"},
	}}
	recorded := Picture{Files: []PictureFile{
		{Role: PictureRoleCheckpoint, Repo: "org/repo", Path: "old.safetensors"},
		{Role: PictureRoleVAE, Repo: "org/repo", Path: "new.safetensors"},
	}}
	got := WithRecordedFiles(resolved, recorded)
	if len(got.Files) != 2 {
		t.Fatalf("files = %d (%+v), want the new file once and the old one beside it", len(got.Files), got.Files)
	}
	if got.Files[0].Path != "new.safetensors" || got.Files[1].Path != "old.safetensors" {
		t.Errorf("files = %+v, want the Hub's file first and the recorded one after", got.Files)
	}
	// The Hub's own picture is not changed behind the caller's back.
	if len(resolved.Files) != 1 {
		t.Errorf("the argument was written to: %d files", len(resolved.Files))
	}
}

// writeFile puts a part where an install would, with bytes so its size is not zero.
func writeFile(t *testing.T, root string, file PictureFile) {
	t.Helper()
	target := filepath.Join(root, "org", "repo", filepath.FromSlash(file.Path))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(target, []byte("weights"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}
