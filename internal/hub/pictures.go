package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// The picture shelf: the image counterpart of the chat table in recommended.go, and the
// one place that decides which files make a working set.
//
// A diffusion file cannot say which VAE or text encoder it needs. Its GGUF header carries
// its tensor layout, which decides *how* it draws (internal/images pipelineFromWeights),
// but no header names a file in another repository — and one transformer draws with more
// than one VAE. So a set is curated here: a repository and a pattern per part, resolved
// against the same Hub tree a chat pick uses. The alternative was tried on paper and
// rejected: a guessed VAE does not fail, it draws grey mush, which is the worst kind of
// wrong.
//
// Three rules differ from the chat table:
//
//   - a part names its own repository, because a set is normally split across two or
//     three of them (the transformer, its VAE, its encoder);
//   - a role is carried per part, and it is what a file is written into the settings by
//     (`--diffusion-model`, `--vae`, `--llm`, `-m`), so the pairing is a fact of the row
//     rather than something the window works out;
//   - the size is the sum of every part, because every part is downloaded and loaded.
//
// Every row was resolved against the Hub when it was written — the repository exists, the
// pattern names a file, and the repository is one an account without a token may read.
// pictures_live_test.go is what keeps that true (documentation/STORE.md §7.5).

// Picture roles: the setting a part becomes, and the flag it is passed as. The values
// are stable because they cross the bridge and the view looks them up in its dictionary.
const (
	// PictureRoleCheckpoint is a single-file checkpoint: UNet, text encoders and VAE in
	// one file, passed as `-m`. It is the sd1.x and sdXL shape.
	PictureRoleCheckpoint = "checkpoint"
	// PictureRoleDiffusion is a diffusion transformer with no text encoder and no VAE,
	// passed as `--diffusion-model`.
	PictureRoleDiffusion = "diffusion"
	// PictureRoleVAE is the variational autoencoder, passed as `--vae`.
	PictureRoleVAE = "vae"
	// PictureRoleLLM is a language model used as the text encoder, passed as `--llm`.
	PictureRoleLLM = "llm"
	// PictureRoleClipL and PictureRoleClipG are the two CLIP encoders an sdXL-style
	// pipeline can be given separately, passed as `--clip_l` and `--clip_g`.
	PictureRoleClipL = "clip_l"
	PictureRoleClipG = "clip_g"
	// PictureRoleT5XXL is the T5 encoder a flux pipeline takes, passed as `--t5xxl`.
	PictureRoleT5XXL = "t5xxl"
)

// PicturePart is one file of a set: what it is for, where it comes from, and how to
// recognise it.
type PicturePart struct {
	// Role is where the file's path is written: one of the constants above.
	Role string
	// Repo is the Hugging Face repository, `org/name`. It is per part rather than per set
	// because a set normally spans several.
	Repo string
	// Pattern matches a file's base name as path.Match does, at any depth of the tree.
	// Most are patterns (`*Q4_K_M.gguf`) because publishers re-upload with a new prefix and
	// keep the quant suffix. The two release checkpoints below name their file exactly: a
	// universal `sd_xl_base_1.0*` also matches the repository's `…_0.9vae` sibling at the
	// same size, and which of two files is the release is not a question a pattern can
	// answer.
	Pattern string
}

// PictureSet is one curated image model: the files that draw with it, and why it is on the
// list.
type PictureSet struct {
	// Gated marks a set with a file behind a licence gate, so its download needs a Hugging
	// Face token. The gate is on the file and not on the tree — a gated repository's file
	// list is public while its `resolve` answers 401 — so the row still resolves, and this
	// is the fact that tells the shelf the Install button needs a token first.
	Gated bool
	// ID is stable and is the root of the row's i18n keys: "qwen-image".
	ID string
	// Name is the model's own name. It is not translated: it is what the publisher calls
	// it, the same reason a GGUF's file name is not.
	Name string
	// Parts is every file the set installs.
	Parts []PicturePart
	// Why is an i18n key (hub.pictureWhy.*), because a recommendation without a reason is
	// an advert.
	Why string
	// Since is the version the row entered the list in, for the release notes. It reads
	// `unreleased` until the release that ships the row names the number: a row must not
	// claim a release that has not happened, and the version it will ship in is not known
	// while the tree still says otherwise.
	Since string
}

// pictureSets is the table. Order is the row order the store draws.
//
// Sizes are deliberately absent: the tree is the authority, so a re-quantisation changes
// the bytes and never the table. The figures in the comments below were read from the Hub
// on 10 December 2026 and are there to make the choice reviewable, not to be displayed.
var pictureSets = []PictureSet{
	{
		// 13.07 GB of transformer, a 0.25 GB VAE beside it in the same repository, and the
		// 4.68 GB Qwen2.5-VL encoder that gives it readable text: 18.0 GB installed. The
		// VAE sits in a `VAE/` subdirectory, which is why a part's path is kept whole.
		ID:   "qwen-image",
		Name: "Qwen-Image",
		Parts: []PicturePart{
			{Role: PictureRoleDiffusion, Repo: "QuantStack/Qwen-Image-GGUF", Pattern: "*Q4_K_M.gguf"},
			{Role: PictureRoleVAE, Repo: "QuantStack/Qwen-Image-GGUF", Pattern: "*VAE*.safetensors"},
			{Role: PictureRoleLLM, Repo: "mradermacher/Qwen2.5-VL-7B-Instruct-GGUF", Pattern: "*Q4_K_M.gguf"},
		},
		Why:   "hub.pictureWhy.qwen",
		Since: "unreleased",
	},
	{
		// FLUX.1 in its fastest form: 6.88 GB of transformer, the 0.34 GB autoencoder that
		// lives in the repository the licence gate is on, and the two encoders Flux reads —
		// a 0.25 GB CLIP-L and a 4.89 GB T5 at fp8 — 12.36 GB installed. Its tree is public
		// and its `resolve` answers 401 anonymously (measured 11 December 2026), which is
		// exactly what Gated records: the row resolves, the download needs a token.
		ID:   "flux-schnell",
		Name: "FLUX.1-schnell",
		Parts: []PicturePart{
			{Role: PictureRoleDiffusion, Repo: "leejet/FLUX.1-schnell-gguf", Pattern: "flux1-schnell-q4_k.gguf"},
			{Role: PictureRoleVAE, Repo: "black-forest-labs/FLUX.1-schnell", Pattern: "ae.safetensors"},
			{Role: PictureRoleClipL, Repo: "comfyanonymous/flux_text_encoders", Pattern: "clip_l.safetensors"},
			// The fp8 encoder and not the `_scaled` one beside it: both match `*t5xxl*fp8*`,
			// and only a name says which is the 4.89 GB release rather than its 5.16 GB
			// sibling.
			{Role: PictureRoleT5XXL, Repo: "comfyanonymous/flux_text_encoders", Pattern: "t5xxl_fp8_e4m3fn.safetensors"},
		},
		Gated: true,
		Why:   "hub.pictureWhy.flux",
		Since: "unreleased",
	},
	{
		// The newest family, in the shape sd.cpp's guide names: a 6.15 GB Q8_0 transformer, the
		// 4.28 GB Qwen3-VL 4B it reads text through (`--llm`) and the 0.34 GB autoencoder BFL
		// ships beside the checkpoint — 10.77 GB installed. Files, sizes and the transformer's
		// own header were read on 11 December 2026: 359 tensors with `ref_time_in.*`, so the
		// distilled profile comes from the weights and not from the file name (IMAGES.md §9.5).
		//
		// Q8_0 on both is the closest either publisher offers to the bf16 files the guide
		// draws, and the transformer is 5.6 B, so a smaller quant saves little of what this row
		// costs. A Q4 transformer would be the other defensible row; this one is the accurate
		// draw.
		//
		// The checkpoint is drawn from a caption, and the chat model that is already loaded
		// writes it: no prompt upsampler is installed, because BFL's is 18.8 GB — larger than
		// these three files together (IMAGES.md §9).
		ID:   "flux3-klein",
		Name: "FLUX 3 Image Klein",
		Parts: []PicturePart{
			{Role: PictureRoleDiffusion, Repo: "leejet/flux-3-image-klein-GGUF", Pattern: "flux3-image-klein-Q8_0.gguf"},
			{Role: PictureRoleVAE, Repo: "black-forest-labs/flux-3-image-klein", Pattern: "ae.safetensors"},
			{Role: PictureRoleLLM, Repo: "Qwen/Qwen3-VL-4B-Instruct-GGUF", Pattern: "Qwen3VL-4B-Instruct-Q8_0.gguf"},
		},
		Gated: true,
		Why:   "hub.pictureWhy.flux3",
		Since: "unreleased",
	},
	{
		// The all-in-one shape: one 6.94 GB safetensors file with its UNet, both CLIP
		// encoders and its VAE, passed as `-m`. No second download, no pairing to get
		// wrong, and the row a first-time user should reach for.
		ID:   "sdxl-base",
		Name: "SDXL 1.0",
		Parts: []PicturePart{
			{Role: PictureRoleCheckpoint, Repo: "stabilityai/stable-diffusion-xl-base-1.0", Pattern: "sd_xl_base_1.0.safetensors"},
		},
		Why:   "hub.pictureWhy.sdxl",
		Since: "unreleased",
	},
	{
		// 4.27 GB and the oldest pipeline in the table: it draws on a CPU in minutes and
		// needs nothing a 2015 model did not need. It is the row a 4 GB card gets.
		ID:   "sd15",
		Name: "Stable Diffusion 1.5",
		Parts: []PicturePart{
			{Role: PictureRoleCheckpoint, Repo: "stable-diffusion-v1-5/stable-diffusion-v1-5", Pattern: "v1-5-pruned-emaonly.safetensors"},
		},
		Why:   "hub.pictureWhy.classic",
		Since: "unreleased",
	},
}

// PictureSets returns the table.
//
// A copy, for the reason Recommended copies: a caller that appended to the package slice
// would change what the next window sees.
func PictureSets() []PictureSet {
	out := make([]PictureSet, len(pictureSets))
	for i, set := range pictureSets {
		copied := set
		copied.Parts = append([]PicturePart{}, set.Parts...)
		out[i] = copied
	}
	return out
}

// PictureSetByID finds one row by its stable id.
func PictureSetByID(id string) (PictureSet, bool) {
	wanted := strings.TrimSpace(id)
	for _, set := range PictureSets() {
		if set.ID == wanted {
			return set, true
		}
	}
	return PictureSet{}, false
}

// PictureFile is one part resolved against its repository.
//
// Repo and Path together are all an uninstall or a download needs, and Name is what a row
// shows: the file the user will find in the folder.
type PictureFile struct {
	Role   string
	Repo   string
	Path   string
	Name   string
	Size   int64
	Digest string
}

// Picture is a set resolved against every repository it names.
type Picture struct {
	PictureSet
	// Files is every part in table order, and never empty for a resolved set.
	Files []PictureFile
	// Size is the sum of the parts: the download, and the figures placement is measured
	// against it.
	Size int64
	// Placement is what may be claimed about this machine's free device memory. It is the
	// set's bytes against that figure and nothing else: a diffusion model's working set is
	// larger than its weights, so a fit is a statement about the files, not a promise
	// about the draw.
	Placement Placement
}

// ResolvePicture turns one row into a set for a machine with freeBytes of free device
// memory.
//
// Trees are read once per repository per call, because a set normally names two or three
// and two of them are usually the same. A part whose pattern matches nothing is
// ErrNoMatch: the Hub re-uploaded or renamed it, and half a set downloads perfectly and
// draws grey mush, which is a worse answer than an absent row.
func ResolvePicture(ctx context.Context, lister TreeLister, set PictureSet, freeBytes int64) (Picture, error) {
	pic := Picture{PictureSet: set, Files: make([]PictureFile, 0, len(set.Parts))}
	trees := make(map[string][]File, len(set.Parts))
	for _, part := range set.Parts {
		files, ok := trees[part.Repo]
		if !ok {
			read, err := lister.Tree(ctx, part.Repo, "main")
			if err != nil {
				return Picture{}, err
			}
			files = read
			trees[part.Repo] = read
		}
		file, ok := matchFile(files, part.Pattern)
		if !ok {
			return Picture{}, fmt.Errorf("%w: %s %q", ErrNoMatch, part.Repo, part.Pattern)
		}
		pic.Files = append(pic.Files, PictureFile{
			Role:   part.Role,
			Repo:   part.Repo,
			Path:   file.Path,
			Name:   path.Base(file.Path),
			Size:   file.Size,
			Digest: file.Digest,
		})
		pic.Size += file.Size
	}
	pic.Placement = PicturePlacement(pic.Size, freeBytes)
	return pic, nil
}

// PicturePlacement is where a set's bytes can go on this machine.
//
// Only two verdicts, because only two are honest: the files fit in the free memory that was
// measured, or they do not and `--offload-to-cpu` is the way to run them anyway. No
// measurement claims nothing (`unchecked`), the rule the shelf already follows for a card
// it cannot read. The margin and the cache arithmetic of the chat table are deliberately
// not reused: a mixture's experts and a llama.cpp KV cache describe a different engine.
func PicturePlacement(size, freeBytes int64) Placement {
	if freeBytes <= 0 || size <= 0 {
		return PlacementUnchecked
	}
	if size <= freeBytes {
		return PlacementFits
	}
	return PlacementCPU
}

// PicturePath is where one part of a set sits under root.
//
// It is the store's own layout (`<root>/<org>/<repo>/<path>`) rather than a flat set
// folder, because the path a part arrives with already names its repository, and the
// layout is what TargetPath already builds for every other download.
func PicturePath(root string, file PictureFile) (string, error) {
	return TargetPath(root, file.Repo, file.Path)
}

// PictureInstalled reports whether every part of a resolved set is on disk under root.
//
// Every part, not the transformer alone: a set missing its VAE is a set that cannot draw,
// and a row that reads Installed over that is the check that makes a user doubt the app
// rather than the file.
func PictureInstalled(root string, pic Picture) bool {
	if len(pic.Files) == 0 {
		return false
	}
	for _, file := range pic.Files {
		target, err := PicturePath(root, file)
		if err != nil {
			return false
		}
		info, err := os.Stat(target)
		if err != nil || info.IsDir() {
			return false
		}
	}
	return true
}

// UninstallPicture deletes the files of one resolved set and answers how many bytes that
// freed.
//
// The caller passes a picture it resolved itself, so the paths come from the Hub's tree and
// never from the window: the bridge takes an id, and this deletes exactly what that row
// installs. A file that is already gone is skipped, because a half-deleted set is still a
// set the user meant to remove. Folders it empties are removed up to root, as an uninstall
// of a chat model does.
func UninstallPicture(root string, pic Picture) (int64, error) {
	var freed int64
	for _, file := range pic.Files {
		target, err := PicturePath(root, file)
		if err != nil {
			return freed, err
		}
		info, err := os.Stat(target)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return freed, err
		}
		if info.IsDir() {
			continue
		}
		if err := os.Remove(target); err != nil {
			return freed, err
		}
		freed += info.Size()
		pruneEmpty(filepath.Dir(target), root)
	}
	return freed, nil
}

// --- the record of what an install left -------------------------------------

// pictureRecordFile is where the record lives: a dotfile in the picture root, so a user who
// opens the folder sees the models rather than the app's bookkeeping.
const pictureRecordFile = ".picture-sets.json"

// PictureRecord is what this machine installed, as the picture folder remembers it.
//
// It exists for the one case the Hub cannot answer: the file names come from its tree and
// the table does not store them, so with no connection a set whose files are sitting on the
// disk would be impossible to delete. The record therefore keeps names only — no sizes and
// no digests — and every use reads the disk again, so a folder the user edited wins over
// what was written here.
//
// It is a copy of the folder, not a ledger. An install is still read from the disk
// (PictureInstalled): the record never adds a set to the shelf that is not there.
type PictureRecord struct {
	Sets []PictureRecordSet `json:"sets"`
}

// PictureRecordSet is one installed set: the id the row is named by, and the parts an
// install wrote, which is what an uninstall has to remove.
type PictureRecordSet struct {
	ID    string              `json:"id"`
	Files []PictureRecordFile `json:"files"`
}

// PictureRecordFile is one part: the role that decides its settings field, and the
// repository path that says where it is.
type PictureRecordFile struct {
	Role string `json:"role"`
	Repo string `json:"repo"`
	Path string `json:"path"`
}

// RecordedPicture returns the set as this machine installed it, read from the record in
// root, with every size taken from the disk.
//
// ok is false when the record does not name the set, when a part it names is gone from the
// folder, and when the record cannot be read at all. All three are one answer: there is
// nothing here to act on, and the disk is the authority on what there is.
func RecordedPicture(root string, set PictureSet) (Picture, bool) {
	rec, err := readPictureRecord(root)
	if err != nil {
		return Picture{}, false
	}
	pic := Picture{PictureSet: set, Files: make([]PictureFile, 0, 2)}
	for _, entry := range rec.Sets {
		if entry.ID != set.ID {
			continue
		}
		if len(entry.Files) == 0 {
			return Picture{}, false
		}
		for _, file := range entry.Files {
			file := PictureFile{Role: file.Role, Repo: file.Repo, Path: file.Path, Name: path.Base(file.Path)}
			target, err := PicturePath(root, file)
			if err != nil {
				return Picture{}, false
			}
			info, err := os.Stat(target)
			if err != nil || info.IsDir() {
				return Picture{}, false
			}
			file.Size = info.Size()
			pic.Files = append(pic.Files, file)
			pic.Size += info.Size()
		}
		return pic, true
	}
	return Picture{}, false
}

// RememberPicture writes what one installed set consists of into the record in root.
//
// It is called while the Hub can still say what the files are — when the shelf reads the set
// as installed — because that is the only moment the names are known. A record that did not
// change is not written again: the shelf reads this on every visit.
//
// The parts an earlier install wrote are kept while their files are still on disk. A
// publisher who renamed a file would otherwise drop the copy this machine installed out of
// the record, and the next Uninstall would leave that file behind — the one case the record
// exists for.
func RememberPicture(root string, pic Picture) error {
	if len(pic.Files) == 0 {
		return nil
	}
	rec, err := readPictureRecord(root)
	if err != nil {
		return err
	}
	entry := PictureRecordSet{ID: pic.ID, Files: make([]PictureRecordFile, 0, len(pic.Files))}
	for _, file := range pic.Files {
		entry.Files = append(entry.Files, PictureRecordFile{Role: file.Role, Repo: file.Repo, Path: file.Path})
	}
	for i := range rec.Sets {
		if rec.Sets[i].ID != pic.ID {
			continue
		}
		for _, old := range rec.Sets[i].Files {
			if recordedFileNamed(entry, old) || !recordedFileLives(root, old) {
				continue
			}
			entry.Files = append(entry.Files, old)
		}
		rec.Sets[i] = entry
		return writePictureRecord(root, rec)
	}
	rec.Sets = append(rec.Sets, entry)
	return writePictureRecord(root, rec)
}

// recordedFileNamed reports whether the entry already names the same repository path.
func recordedFileNamed(entry PictureRecordSet, file PictureRecordFile) bool {
	for _, have := range entry.Files {
		if have.Repo == file.Repo && have.Path == file.Path {
			return true
		}
	}
	return false
}

// recordedFileLives reports whether a part the record names is still on disk under root.
func recordedFileLives(root string, file PictureRecordFile) bool {
	target, err := PicturePath(root, PictureFile{Role: file.Role, Repo: file.Repo, Path: file.Path})
	if err != nil {
		return false
	}
	info, err := os.Stat(target)
	return err == nil && !info.IsDir()
}

// ForgetPicture removes one set from the record.
//
// It is what a shelf read does for a set the folder no longer holds, so the record never
// claims a file that is not there. A record without the set, and one that cannot be read,
// both need nothing removed.
func ForgetPicture(root, id string) error {
	rec, err := readPictureRecord(root)
	if err != nil {
		return nil
	}
	kept := rec.Sets[:0]
	removed := false
	for _, entry := range rec.Sets {
		if entry.ID == id {
			removed = true
			continue
		}
		kept = append(kept, entry)
	}
	if !removed {
		return nil
	}
	rec.Sets = kept
	return writePictureRecord(root, rec)
}

// WithRecordedFiles returns pic with every file of recorded that pic does not already name.
//
// It is the set an uninstall removes. The Hub says what an install would fetch now; the
// record says what an install fetched then and the disk still holds — so a publisher who
// renamed a file leaves the old one in the set, instead of orphaning it in the folder
// forever.
func WithRecordedFiles(pic, recorded Picture) Picture {
	seen := make(map[string]bool, len(pic.Files)+len(recorded.Files))
	for _, file := range pic.Files {
		seen[file.Repo+"\x00"+file.Path] = true
	}
	out := pic
	out.Files = append([]PictureFile{}, pic.Files...)
	for _, file := range recorded.Files {
		key := file.Repo + "\x00" + file.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		out.Files = append(out.Files, file)
	}
	return out
}

// readPictureRecord reads the record in root. An absent record is an empty one, which is
// the state of a folder before its first install.
//
// A record that will not parse is also read as empty: it is a copy of what the folder
// holds, the folder is still there, and the next read of an installed set writes it again.
// Failing over a stale marker would turn it into a broken store. A record that cannot be
// opened for any other reason is an error, because that one will not heal by itself.
func readPictureRecord(root string) (PictureRecord, error) {
	empty := PictureRecord{Sets: []PictureRecordSet{}}
	body, err := os.ReadFile(filepath.Join(root, pictureRecordFile))
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return PictureRecord{}, err
	}
	var rec PictureRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return empty, nil
	}
	if rec.Sets == nil {
		rec.Sets = []PictureRecordSet{}
	}
	return rec, nil
}

// writePictureRecord writes the record, unless the file already holds exactly this.
//
// Written to a temporary file in the same folder and renamed over the old one, so a crash
// leaves the previous record rather than half of a new one. That matters because the file
// is read at exactly the moment a user has no connection and wants a set gone.
func writePictureRecord(root string, rec PictureRecord) error {
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	target := filepath.Join(root, pictureRecordFile)
	if current, err := os.ReadFile(target); err == nil && string(current) == string(body) {
		return nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(root, ".picture-sets-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, target); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
