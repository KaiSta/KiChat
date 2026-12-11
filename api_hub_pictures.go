package main

import (
	"context"
	"os"
	"path/filepath"

	"kichat/internal/config"
	"kichat/internal/hub"
	"kichat/internal/images"
	"kichat/internal/uimsg"
)

// The picture shelf's half of the store: the curated image sets (internal/hub/pictures.go)
// as the window reads them, the download that installs one, and the one action that turns
// an installed set into a working picture configuration.
//
// It is beside api_hub.go rather than inside it because the two shelves answer different
// questions. A chat pick installs a model in a folder llama.cpp scans, and nothing else
// happens. A picture set is a *configuration*: the files are only useful once their paths
// are the image settings, so this file owns the step that writes them.

// HubPictureFile is one part of a set, as the view downloads it.
type HubPictureFile struct {
	// Role is `checkpoint`, `diffusion`, `vae`, `llm`, `clip_l`, `clip_g` or `t5xxl`; the
	// view looks it up in its dictionary, so it crosses as a plain string.
	Role string `json:"role"`
	Repo string `json:"repo"`
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	// Digest is `sha256:<hex>` when the Hub reports one, so a part is verified like any
	// other install.
	Digest string `json:"digest"`
	// TargetDir is where the part lands, so the view starts its download without guessing
	// a folder. It is the picture root and not the models folder: a diffusion file in the
	// models folder would be listed by the chat picker as a model to start.
	TargetDir string `json:"targetDir"`
}

// HubPictureProfile is how an installed set will draw, as the Images panel resolves the
// configured model. It crosses the bridge rather than the engine's Pipeline because the
// window formats every number and looks up every word.
type HubPictureProfile struct {
	Name string `json:"name"`
	// Steps is 0 where the profile claims no step count, and the build's own default then
	// applies — Qwen-Image's guide prints none, so the row must not invent one.
	Steps   int     `json:"steps"`
	CFG     float64 `json:"cfg"`
	Sampler string  `json:"sampler"`
}

// HubPictureSet is one curated image model, resolved against its repositories.
type HubPictureSet struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Size is every part added up: the download, and what the row weighs against the card.
	Size int64 `json:"size"`
	// Placement is `fits`, `cpu` or `unchecked` — the set's bytes against the free device
	// memory the caller measured. The view looks it up in its own dictionary.
	Placement string `json:"placement"`
	// Why is an i18n key (hub.pictureWhy.*).
	Why string `json:"why"`
	// Installed is true when every part is on disk, so the row offers `Use for drawing`
	// instead of `Install`.
	Installed bool `json:"installed"`
	// NeedsAccess is true when a part sits behind a Hugging Face licence gate, so its
	// download needs a token. The view disables Install for it until one is saved and
	// says why; the row itself still resolves, because a gated repository's file list is
	// public.
	NeedsAccess bool `json:"needsAccess"`
	// Profile is how the set draws. An empty Name means nothing named the file: a
	// single-checkpoint set resolves no profile at all, and the shelf then says nothing
	// rather than claiming the generic numbers — which are not a profile's, they are the
	// settings' own.
	Profile HubPictureProfile `json:"profile"`
	// Files is never nil: the view maps over it.
	Files []HubPictureFile `json:"files"`
}

// hubPictureDir is where picture sets are installed: beside the database, like the chat
// models, and deliberately not in the same folder.
//
// The separation is not tidiness. `hub.InstalledModels` lists the models folder with
// `runtime.ScanModelFolder`, which lists every non-projector `.gguf` — a diffusion
// transformer and a Qwen2.5-VL text encoder would appear there as chat models that
// llama.cpp is offered and cannot start. A diffusion model is a file that belongs to a
// different program, so it gets a folder of its own.
func (a *App) hubPictureDir() string {
	return filepath.Join(a.dataDir, "image-models")
}

// HubPictureSets lists the curated picture sets, resolved against the Hub for this
// machine.
//
// freeVRAM is the device memory the runtime panel measured, 0 when nothing was. It decides
// only each row's placement, never whether the row exists: the set is a download, and a
// card too small for it draws with `--offload-to-cpu` rather than being told it cannot.
//
// A row is resolved on its own, and a row that cannot be resolved is left out, exactly as a
// pattern that matches nothing is: one tree call that fails costs its own row and nothing
// else. Hiding the rest of the shelf because one publisher cannot be reached is the failure
// this loop exists to avoid.
//
// A row the Hub cannot answer for — no connection, a timeout, a rate limit — is drawn from
// the record an install left in the folder (hub.RecordedPicture) when the folder still holds
// it: that is what keeps a set that is installed but cannot be checked visible, and with it
// the one action that still means something offline, Uninstall. A set that is not installed
// is left out, because nothing can be done to it without the files.
func (a *App) HubPictureSets(freeVRAM int64) ([]HubPictureSet, error) {
	client, _, err := a.hubServices()
	if err != nil {
		return nil, err
	}
	sets := hub.PictureSets()
	out := make([]HubPictureSet, 0, len(sets))
	root := a.hubPictureDir()
	for _, set := range sets {
		pic, err := hub.ResolvePicture(context.Background(), client, set, freeVRAM)
		if err != nil {
			recorded, ok := hub.RecordedPicture(root, set)
			if !ok {
				// Nothing on this machine answers for the row either: a pattern that no
				// longer matches, a repository that refused the request, or a tree read that
				// failed. The row is left out rather than drawn empty — a row with no parts
				// has no button a user could use, and the rows beside it are still good.
				continue
			}
			recorded.Placement = hub.PicturePlacement(recorded.Size, freeVRAM)
			pic = recorded
		}
		// One walk of the disk answers both the row's button and what the record should
		// say. The record is written or cleared only when the Hub answered: with no
		// connection its entries are the only thing that keeps a set visible.
		installed := hub.PictureInstalled(root, pic)
		switch {
		case err != nil:
		case installed:
			// The files are all there, and the Hub is answering: write down what they are
			// while the names can still be had. This record is what an uninstall reads on a
			// machine with no connection. The error is dropped on purpose: this is a listing,
			// the record is a copy of the disk that the next read writes again, and a folder
			// this app cannot write to would otherwise empty the shelf over bookkeeping. The
			// row is correct without it; only the offline Uninstall is not.
			_ = hub.RememberPicture(root, pic)
		default:
			if _, ok := hub.RecordedPicture(root, set); !ok {
				// Nothing of this set is on the disk any more, so the record must not claim
				// it was: the folder is the authority, and the record follows it. Dropped for
				// the same reason as the write above.
				_ = hub.ForgetPicture(root, set.ID)
			}
		}
		row := HubPictureSet{
			ID:          pic.ID,
			Name:        pic.Name,
			Size:        pic.Size,
			Placement:   string(pic.Placement),
			Why:         pic.Why,
			Installed:   installed,
			NeedsAccess: pic.Gated,
			Files:       make([]HubPictureFile, 0, len(pic.Files)),
		}
		for _, file := range pic.Files {
			row.Files = append(row.Files, HubPictureFile{
				Role:      file.Role,
				Repo:      file.Repo,
				Path:      file.Path,
				Name:      file.Name,
				Size:      file.Size,
				Digest:    file.Digest,
				TargetDir: root,
			})
			// Only a set with a diffusion model has numbers of its own: a checkpoint is
			// one file whose recipe nobody can read from it, so its row has no profile to
			// show and the settings' numbers apply.
			if file.Role == hub.PictureRoleDiffusion {
				row.Profile = pictureProfile(root, file)
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// pictureProfile is how one part draws: the profile `internal/images` resolves for the file
// the draw will load, or nothing when that file matches no profile.
//
// The path is resolved the same way the apply resolves it, so the row and the settings panel
// describe one file. A part that is not on disk still answers from its name, which is the
// weaker claim the profile's own Source reports; it is what lets the row say how a set will
// draw before it has been downloaded.
func pictureProfile(root string, file hub.PictureFile) HubPictureProfile {
	target, err := hub.PicturePath(root, file)
	if err != nil {
		return HubPictureProfile{}
	}
	p := images.PipelineFor(images.PipelineAuto, target)
	if p.ID == images.PipelineGeneric {
		return HubPictureProfile{}
	}
	return HubPictureProfile{
		Name:    p.Name,
		Steps:   p.Steps,
		CFG:     p.CFG,
		Sampler: p.Sampler,
	}
}

// ApplyHubImageSet makes one installed set the picture configuration, and answers the
// settings it stored.
//
// This is the step that turns four downloaded files into something that draws: it writes
// each part into the field its role names, selects the managed server as the kind, and
// leaves every generation control — size, steps, sampler, negative prompt — exactly as the
// user had it, because those are not properties of the model. It runs through SaveSettings,
// so a key, a clamp and a service rebuild behave as they do for any other save.
//
// A part that is not on disk is refused with the set's name rather than written into a
// setting that would fail at the first draw: the row says `Use for drawing` only when the
// list read the set as installed, and this is the check behind that claim.
func (a *App) ApplyHubImageSet(id string) (config.Settings, error) {
	pic, err := a.pictureByID(id)
	if err != nil {
		return config.Settings{}, err
	}
	root := a.hubPictureDir()
	paths := make(map[string]string, len(pic.Files))
	for _, file := range pic.Files {
		target, err := hub.PicturePath(root, file)
		if err != nil {
			return config.Settings{}, err
		}
		if info, err := os.Stat(target); err != nil || info.IsDir() {
			return config.Settings{}, uimsg.Errorf("hub.pictureIncomplete", pic.Name)
		}
		paths[file.Role] = target
	}
	settings := a.Settings()
	applyPictureSet(&settings, paths)
	return a.SaveSettings(settings)
}

// applyPictureSet writes one resolved set into the image settings.
//
// The whole model group is replaced, not merged. A set is one configuration, and a path the
// previous set named would otherwise survive it: switching from Qwen-Image to SDXL while
// keeping its `--llm` would hand stable-diffusion.cpp a checkpoint and a text encoder, and
// `-m` beside `--diffusion-model` is exactly the contradiction the backend refuses.
//
// The kind becomes the one-shot CLI, like the engine card's install: sd-cli runs the model
// when a picture is asked for, so "Use for drawing" ends in a draw that works instead of one
// that waits for a Start. The managed server stays a choice the Images panel offers, where a
// loaded model can be started and stopped on purpose. The pipeline is cleared to "infer", so
// a profile chosen for the previous model cannot be carried over to this one.
func applyPictureSet(settings *config.Settings, paths map[string]string) {
	settings.Images.CLIModel = paths[hub.PictureRoleCheckpoint]
	settings.Images.CLIDiffusionModel = paths[hub.PictureRoleDiffusion]
	settings.Images.CLIVAE = paths[hub.PictureRoleVAE]
	settings.Images.CLILLM = paths[hub.PictureRoleLLM]
	settings.Images.CLIClipL = paths[hub.PictureRoleClipL]
	settings.Images.CLIClipG = paths[hub.PictureRoleClipG]
	settings.Images.CLIT5XXL = paths[hub.PictureRoleT5XXL]
	settings.Images.Kind = config.ImageKindCLI
	settings.Images.Pipeline = ""
	settings.Images.Enabled = true
}

// HubUninstallPicture deletes every file of one set and answers the bytes that freed.
//
// The window names an id and nothing else. The paths are resolved here from the Hub's tree
// and joined to the picture root, so this cannot be talked into deleting a folder by name —
// the same rule HubUninstall follows for a chat model. When the Hub cannot be reached, the
// paths come from the record the install wrote instead (pictureByID), which is what makes
// this work with no connection.
//
// The image settings that named one of those files are blanked afterwards. A deleted model
// must not stay configured: the Images panel reads those fields and would report a model
// that is gone, and the next draw would fail on a path that no longer exists. Only the
// fields holding a path of *this* set are cleared (clearPicturePaths), so one uninstall
// cannot unconfigure another model.
func (a *App) HubUninstallPicture(id string) (int64, error) {
	pic, err := a.pictureByID(id)
	if err != nil {
		return 0, err
	}
	root := a.hubPictureDir()
	freed, err := hub.UninstallPicture(root, pic)
	if err != nil {
		// A file that could not be removed is still a file the settings may name, so nothing
		// is cleared here: the row is left as it was, and the error says what failed.
		return freed, err
	}
	gone := make(map[string]bool, len(pic.Files))
	for _, file := range pic.Files {
		if target, err := hub.PicturePath(root, file); err == nil {
			gone[target] = true
		}
	}
	settings := a.Settings()
	if clearPicturePaths(&settings, gone) {
		if _, err := a.SaveSettings(settings); err != nil {
			// The files are gone and the bytes are freed; the settings could not be written,
			// which is the failure to report rather than a deletion that did not happen.
			return freed, err
		}
	}
	if err := hub.ForgetPicture(root, pic.ID); err != nil {
		// The files and the settings are gone; only the record still names the set, and the
		// next shelf read drops it because its files are not there. Said rather than hidden.
		return freed, err
	}
	return freed, nil
}

// pictureByID resolves one table row for this machine: the id the window sent, the trees it
// names, and the paths its parts land at. The apply and the uninstall ask exactly this
// question, so it lives in one function rather than twice.
//
// The record is both the fallback and an addition. It is the fallback when the Hub does not
// answer and the folder still holds the set: then its files are the set, which is what lets
// an installed set be removed with no connection. It is an addition when the Hub does
// answer, because a set that was installed under an older name is still on this machine and
// an uninstall must not leave it behind (hub.WithRecordedFiles).
//
// Placement is not part of it (0 for the free figure): an installed set is judged by the
// disk, not by the card.
func (a *App) pictureByID(id string) (hub.Picture, error) {
	set, ok := hub.PictureSetByID(id)
	if !ok {
		return hub.Picture{}, uimsg.Errorf("hub.pictureUnknown", id)
	}
	root := a.hubPictureDir()
	recorded, haveRecord := hub.RecordedPicture(root, set)
	client, _, err := a.hubServices()
	if err != nil {
		return hub.Picture{}, err
	}
	pic, err := hub.ResolvePicture(context.Background(), client, set, 0)
	if err != nil {
		if haveRecord {
			return recorded, nil
		}
		return hub.Picture{}, err
	}
	if haveRecord {
		pic = hub.WithRecordedFiles(pic, recorded)
	}
	return pic, nil
}

// clearPicturePaths blanks the image settings whose value is one of the given paths, and
// reports whether anything changed.
//
// It compares whole paths against the files that were deleted, not against the picture
// folder: a field that names a file the uninstall did not touch is another model, and
// clearing it would turn one Uninstall into a silent reset of the configuration. It is a
// separate function so the rule is testable without a Hub, a disk or a settings save.
func clearPicturePaths(settings *config.Settings, gone map[string]bool) bool {
	fields := []*string{
		&settings.Images.CLIModel,
		&settings.Images.CLIDiffusionModel,
		&settings.Images.CLIVAE,
		&settings.Images.CLILLM,
		&settings.Images.CLIClipL,
		&settings.Images.CLIClipG,
		&settings.Images.CLIT5XXL,
	}
	changed := false
	for _, field := range fields {
		if *field != "" && gone[*field] {
			*field = ""
			changed = true
		}
	}
	return changed
}
