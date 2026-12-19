// Package config holds user settings, their defaults, and the shipped system
// prompt presets.
package config

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kichat/internal/images"
	ilang "kichat/internal/lang"
	"kichat/internal/llm"
	"kichat/internal/peer"
	"kichat/internal/secret"
	"kichat/internal/store"
)

// settingsKey is the single row the whole settings blob lives under, so adding
// a field never requires a migration.
const settingsKey = "settings"

// DataDir is the directory every piece of KiChat's own state lives in: the SQLite
// file, the encrypted-secret fallback, the downloaded runtime and upscaler, and the
// startup log. It is named once, here, because a second spelling of `kichat` would
// put the log beside a directory nobody looks in — and a log nobody finds is the
// same as no log.
func DataDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "kichat"), nil
}

// Settings is the complete user configuration.
type Settings struct {
	Gateway        GatewaySettings              `json:"gateway"`
	Language       string                       `json:"language"`
	Location       string                       `json:"location"`
	Theme          string                       `json:"theme"`
	Backends       []llm.BackendConfig          `json:"backends"`
	ModelOverrides map[string]llm.ModelOverride `json:"modelOverrides"`
	Search         SearchSettings               `json:"search"`
	Compact        CompactSettings              `json:"compact"`
	Digest         DigestSettings               `json:"digest"`
	Sampler        SamplerSettings              `json:"sampler"`
	// DefaultModel is the model every new chat starts with, so a user with one
	// model they use for everything does not have to switch to it in each chat
	// they open. Empty — the zero ref — is "whatever is available": the first
	// loaded model, else the first one listed. That is also what an installation
	// predating this field carries, so it needs no migration, and it is the only
	// way to ask for the old behaviour back.
	//
	// It is a preference, not a pin: a chat stores the pair it was created with
	// (store.Chat), so changing this never moves a conversation that already
	// exists. A model that has disappeared since it was chosen is skipped in
	// favour of the available one rather than left to fail on the first message.
	DefaultModel        llm.Ref        `json:"defaultModel"`
	DefaultSystemPrompt string         `json:"defaultSystemPrompt"`
	PromptPresets       []PromptPreset `json:"promptPresets"`
	// ChatPromptPreset is the prompt a new chat starts on, named by preset id. Every prompt a
	// conversation can start on therefore has a name in the settings view. An empty value is
	// a blob from before the selector existed; normalise turns it into a named preset, moving
	// an edited default prompt into one of its own (PresetCustom) rather than dropping it.
	ChatPromptPreset string `json:"chatPromptPreset"`
	// CodingPromptPreset is the prompt a new project starts on. The coding-agent preset is
	// the default, so a project created before the selector existed starts on exactly the
	// text it used to, and a selection whose preset has been removed falls back to it.
	CodingPromptPreset string `json:"codingPromptPreset"`
	AutoTitle          bool   `json:"autoTitle"`
	// ToolIterations is the round budget of an ordinary chat's reply, and
	// CodingToolIterations the one a project replies on. There are two fields because
	// the two turns are different shapes: a chat's answer ends when the model stops
	// asking for tools, while a project's reply is a piece of work — read, edit, run
	// the tests, read the failure, edit again — that a figure tuned for questions
	// would cut short. Sharing one number meant exactly that: a chat set to ten
	// stopped a refactor at ten rounds. The mode picks (chat.maxToolRounds).
	ToolIterations       int  `json:"toolIterations"`
	CodingToolIterations int  `json:"codingToolIterations"`
	NativeTools          bool `json:"nativeTools"`
	// Runtime is the llama.cpp that KiChat runs itself, as opposed to the one a
	// user started and pointed a backend at. Every field here describes a
	// capability the app provides rather than a server it contacts, which is why
	// none of it lives on BackendConfig.
	Runtime RuntimeSettings `json:"runtime"`
	// HiddenModels lists models an availability check found this account cannot
	// call, keyed "backend/model" the way ModelOverrides is. It is stored rather
	// than guessed because the check that produces it costs one request per model
	// of a backend — eighty for build.nvidia.com — so re-deriving it on every
	// start would spend those requests to learn what the last sweep already knew.
	//
	// It is separate from ModelOverrides because the two are opposites: an
	// override corrects what a model *is*, and this records that the model could
	// not be reached at all.
	HiddenModels []string `json:"hiddenModels,omitempty"`
	// Images configures the picture generation the model can ask for, which is a
	// server the user runs rather than one of the chat backends above: an image
	// server has no conversation, no context window and no token accounting, so
	// almost nothing about a BackendConfig applies to it.
	Images ImageSettings `json:"images"`
	// ImageProfiles are the named picture configurations the Images tab offers as
	// a dropdown, one per checkpoint or per pipeline a user switches between.
	//
	// They sit next to Images rather than inside it because a profile *is* an
	// ImageSettings: nesting the type in itself would make the profile a user
	// picks and the configuration it restores two shapes able to drift apart. The
	// list is the same idea the system-prompt presets follow — a named set of saved
	// configurations, stored whole, so a field added later needs no migration.
	ImageProfiles []ImageProfile `json:"imageProfiles,omitempty"`
	// AutoApprove is which project tools run without asking. It is the standing answer to
	// the confirmation a project's tools otherwise need every time, and it exists because
	// the person answering has context the app does not: somebody working in their own
	// repository with a model they have learned to trust is not served by clicking a diff
	// forty times a day, and pretending otherwise only teaches them to click without
	// reading — which is worse than a switch they set deliberately.
	//
	// It ships off, both halves, for the reason the hosted backends do: an install that
	// starts out silent about what it changes is an install whose first surprise is a file
	// it did not expect.
	AutoApprove AutoApproveSettings `json:"autoApprove"`
	// Updates configures KiChat's own release check: at most one request a day, on by
	// default so a newer release is offered rather than waited for. It is the one switch
	// here that both costs a request and is on out of the box, and it earns that by being
	// cheap and silent — one unauthenticated request a day, no account, nothing about the
	// user sent — with a switch in Settings -> About for anyone who disagrees.
	Updates UpdateSettings `json:"updates"`
	// Peer is what this instance offers to other KiChat instances on the network,
	// and who may use it. It ships off: listening on an interface is the one thing
	// in this app that another machine can reach, and an install that starts out
	// silent about it is an install whose first surprise is a port somebody did not
	// open.
	Peer PeerSettings `json:"peer"`
}

// PeerSettings is the sharing side of the peer feature: the models this instance
// offers, its identity on the network, and the guests that have paired with it.
//
// The guest side is not here: a paired host is a backend entry like any other,
// because that is what it is — one more provider in the picker — and putting it
// somewhere else would mean a second place that decides which models exist.
type PeerSettings struct {
	// Enabled starts the listener. Nothing listens while it is off, and switching
	// it off stops the listener immediately rather than at the next launch.
	Enabled bool `json:"enabled"`
	// Name is what a guest sees in its picker. Empty means the machine's hostname,
	// read when the listener starts rather than stored — a laptop that is renamed
	// should not go on advertising the old name.
	Name string `json:"name"`
	// ID is this instance's stable identity. It is generated the first time sharing
	// is switched on and never edited in the panel: a guest stores it with the
	// pairing, and a value that changed would look like a different machine.
	ID string `json:"id"`
	// Port is the listener's port. It is carried in the pairing and advertised over
	// mDNS, so a non-default one still works.
	Port int `json:"port"`
	// Shared is the allowlist, as "backend/model" references. It is a list of models
	// rather than of backends because that is the decision a person makes: lending
	// one model on a card that holds it is a different act from lending everything
	// a server can load.
	Shared []string `json:"shared,omitempty"`
	// Guests are the paired instances. Their tokens are not here — they live in the
	// secret store, under a name derived from the id, exactly like a backend key.
	Guests []PeerGuest `json:"guests,omitempty"`
}

// PeerGuest is one paired instance, as the host lists it.
type PeerGuest struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"createdAt"` // Unix seconds, 0 when unknown
}

// DefaultPeerSettings is the sharing section an installation starts with.
func DefaultPeerSettings() PeerSettings {
	return PeerSettings{Port: peer.DefaultPort}
}

// PeerGuestTokenName is the secret-store name a guest's token lives under. It is
// spelled like a backend key's name for the same reason: one place decides how a
// credential is addressed, and the settings blob never holds one.
func PeerGuestTokenName(id string) string { return "peer-guest:" + strings.TrimSpace(id) }

// normalisePeer repairs the sharing section: a port outside the range, duplicate
// or empty entries, and a guest named twice. Nothing is generated here — a
// normalise runs while loading a blob and in tests, and an identity minted on
// every load would be a new peer each launch.
func normalisePeer(p *PeerSettings) {
	p.Name = strings.TrimSpace(p.Name)
	p.ID = strings.TrimSpace(p.ID)
	if p.Port < 1 || p.Port > 65535 {
		p.Port = peer.DefaultPort
	}
	shared := make([]string, 0, len(p.Shared))
	seen := make(map[string]bool, len(p.Shared))
	for _, ref := range p.Shared {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			continue
		}
		if _, ok := llm.ParseRef(ref); !ok {
			continue
		}
		seen[ref] = true
		shared = append(shared, ref)
	}
	if len(shared) == 0 {
		shared = nil
	}
	p.Shared = shared
	guests := make([]PeerGuest, 0, len(p.Guests))
	seenGuests := make(map[string]bool, len(p.Guests))
	for _, guest := range p.Guests {
		guest.ID = strings.TrimSpace(guest.ID)
		guest.Name = strings.TrimSpace(guest.Name)
		if guest.ID == "" || seenGuests[guest.ID] {
			continue
		}
		seenGuests[guest.ID] = true
		guests = append(guests, guest)
	}
	if len(guests) == 0 {
		guests = nil
	}
	p.Guests = guests
}

// UpdateSettings is the app's own release check: whether it looks on its own, and when
// it last did.
//
// It ships on, which is a deliberate exception to the rule that a switch costing a request
// ships off. The cost is one unauthenticated request a day, the answer is only "a newer
// version exists" plus its release page, and nothing about the user travels; the other
// side is a person sitting on a build with a fixed bug and no way to learn of the fix.
// A blob written before this object existed therefore arrives with it on — the default is
// the migration — and the switch in Settings -> About is how it is turned off. The manual
// Check works either way.
type UpdateSettings struct {
	// CheckDaily looks for a newer release at start, at most once a day. On by default;
	// see above for why this one is.
	CheckDaily bool `json:"checkDaily"`
	// LastCheckUnix is when the last look was made, in Unix seconds, 0 never. It is
	// the app's own record rather than a control in the panel, which is why
	// SaveSettings keeps it from the live snapshot instead of taking the draft's.
	LastCheckUnix int64 `json:"lastCheckUnix,omitempty"`
}

// AutoApproveSettings is which of a project's guarded tools skip the question.
//
// It is split by what a tool can do rather than by tool name, because that is the
// distinction a person is actually making: a file change is readable in a diff and
// recoverable from version control, and a command is neither — it runs with their rights,
// can leave the folder, and leaves nothing behind to review. Somebody who trusts the model
// with their files has not thereby said anything about their machine.
//
// The split is by *kind*, not by name, so a fourth file-writing tool inherits the file
// setting and a second command tool would inherit the command one. A tool that fits
// neither keeps asking (see App.autoApproved).
type AutoApproveSettings struct {
	// Files approves write_file and edit_file without showing the change.
	Files bool `json:"files"`
	// Commands approves run_command without showing the line.
	Commands bool `json:"commands"`
}

// ImageProfile is a named, saved picture configuration: what the Images tab
// holds, under a name the user can pick again.
//
// The credential is deliberately *not* part of one. A profile describes how a
// picture is drawn — a checkpoint or a pipeline's parts, a sampler, a step count,
// a size, a negative prompt — while the address and its "user:pass" belong to the
// server the user runs. That server is the thing every profile talks to, so a
// per-profile secret would mean one keyring entry per profile for a field most
// setups leave empty; the panel therefore keeps the credential with the feature
// and every profile applies under it. settings.normalise() clears the field and
// api.sanitize() blanks it again, so a hand-written blob cannot smuggle one in.
type ImageProfile struct {
	Name     string        `json:"name"`
	Settings ImageSettings `json:"settings"`
}

// ImageSettings configures text-to-image generation.
//
// Every generation field is deliberately omittable, and an empty value means
// "leave it to the server". A user who runs AUTOMATIC1111 has already chosen a
// checkpoint, a sampler, a step count and a picture size in its own settings, and
// a request that filled those in with this app's guesses would quietly replace
// their setup with something they never asked for. So an empty string or a zero
// number is left out of the request entirely, and the server's own configured
// default applies — which is also why the box in Settings is labelled as a hint
// rather than as a value.
type ImageSettings struct {
	Enabled bool `json:"enabled"`
	// BaseURL is the image server's address, e.g. http://127.0.0.1:7860 for
	// AUTOMATIC1111. It is empty until the feature is switched on, so nothing is
	// contacted on a machine that never asked for image generation.
	BaseURL string `json:"baseUrl"`
	// APIKey is the "user:pass" pair a WebUI started with `--api-auth` accepts as
	// HTTP basic auth. Like every other credential it is not part of the settings
	// blob: SaveSettings commits it to the secret store and the bridge only ever
	// sees whether one is stored.
	APIKey string `json:"apiKey"`
	// Model names a checkpoint to switch to for a request. Empty uses whatever the
	// server already has loaded.
	Model string `json:"model"`
	// Sampler is the sampler name to use, empty for the server's own.
	Sampler string `json:"sampler"`
	// Steps is the sampling step count, 0 for the server's own.
	Steps int `json:"steps"`
	// Width and Height are the picture size, 0 for the server's own.
	Width  int `json:"width"`
	Height int `json:"height"`
	// NegativePrompt is what the picture should avoid. Empty sends none, which
	// matters: an empty string sent explicitly would replace a negative prompt the
	// user configured in their WebUI, while omitting the field leaves it in force.
	NegativePrompt string `json:"negativePrompt"`
	// CfgScale is the guidance scale, 0 for the model's and the backend's own. It is a
	// float because the scale is one: 7.0 is what A1111 and sd-cli are shipped with,
	// and a distilled or flow-matching model is run at 1.0. Nothing here is "a default"
	// in the sense the empty size and step count used to be — every shared generation
	// field is the model's per picture, and one filled in here is a value the model
	// cannot overrule (see internal/tools/image.go).
	CfgScale float64 `json:"cfgScale"`
	// Captioning decides who writes the prompt a caption-trained model is drawn from.
	// Empty is off: the request goes to the backend as the user typed it, which is what
	// every pipeline that was not trained on captions wants and what every install that
	// predates this field has.
	//
	// "auto" is KiChat asking the model that is already loaded for one detailed caption
	// (see internal/images/caption.go); "model" is the chat model writing it into the
	// tool's own prompt argument. They are exclusive and never chained: expanding an
	// expansion drifts away from what the user asked for. A pipeline profile turns this
	// on by itself for the model that was trained this way, so the field is an override
	// rather than the switch a user has to find.
	Captioning string `json:"captioning"`
	// Pipeline names the model family the local kinds are configured for, so its numbers
	// and restrictions apply without the user typing them. Empty is "infer from the
	// diffusion model's own header, and from its file name only when that cannot be read",
	// which is the default and what every install that predates this field carries; an
	// explicit value overrides a wrong guess, and `generic` is the deliberate "no profile".
	Pipeline string `json:"pipeline"`
	// HiresEnabled asks for a second sampling pass: the picture is drawn at Width×Height,
	// enlarged, and repainted at HiresDenoise. It is off by default because it costs
	// roughly one more draw's time for the same picture at a larger size.
	//
	// HiresScale is how much larger the output is per side and HiresDenoise how far the
	// second pass may depart from the first — 0 for either means the app's own default
	// (1.5× at 0.4), not the backend's, because the numbers are bounded here (see
	// NormaliseImageClamps) and a WebUI's own 0.7 denoise is outside the range this app
	// will repaint in. Both stay stored while the switch is off, so turning it back on
	// returns the numbers the user chose rather than resetting them.
	HiresEnabled bool    `json:"hiresEnabled"`
	HiresScale   float64 `json:"hiresScale"`
	HiresDenoise float64 `json:"hiresDenoise"`
	// SaveFolder is where "Save as…" starts. It is remembered after a successful
	// save because a user who exports pictures to a folder wants the next one to
	// offer the same place, and re-picking it every time is the sort of friction
	// that makes a feature unused.
	SaveFolder string `json:"saveFolder"`

	// UpscalerEnabled turns on the Real-ESRGAN path. It is off by default and nothing is
	// downloaded or run until it is on: the binary is tens of megabytes, needs a Vulkan
	// driver, and is a second program to keep working. The classical resampler needs no
	// switch because it needs no installation.
	UpscalerEnabled bool `json:"upscalerEnabled"`
	// UpscaleDefaultMethod is what the Enlarge panel starts with: "lanczos" or "esrgan".
	// Empty means lanczos, which is what an installation predating this field has.
	UpscaleDefaultMethod string `json:"upscaleDefaultMethod"`
	// UpscaleSharpen is the unsharp amount applied after a classical resize, 0–1. Zero is
	// a real choice (no sharpening), not "nobody chose", which is why the default is a
	// number instead of the zero value: an enlarged picture without it looks softer than
	// the one it came from, and a user should not have to discover the slider to fix that.
	UpscaleSharpen float64 `json:"upscaleSharpen"`
	// ESRGANBinary is the realesrgan-ncnn-vulkan executable, or empty to look for it on
	// PATH. The portable release is a folder with the program and its models beside it.
	ESRGANBinary string `json:"esrganBinary"`
	// ESRGANModel is the weights to load, e.g. realesrgan-x4plus or
	// realesrgan-x4plus-anime. Empty uses x4plus.
	ESRGANModel string `json:"esrganModel"`
	// ESRGANTile bounds the program's VRAM use; zero is its own automatic choice.
	ESRGANTile int `json:"esrganTile"`

	// Kind is which backend draws. Empty is the server kind, which is what every
	// installation that predates this field is, so an old settings blob keeps
	// working without a migration — the same rule the other fields follow.
	Kind string `json:"kind"`
	// NIMModel names the hosted model build.nvidia.com draws with when Kind is
	// ImageKindNIM. Empty is FLUX.1 [schnell], which is the Apache-2.0 one and the
	// only model here that may sit behind a commercial feature by default; FLUX.3
	// Klein and FLUX.1 [dev] are offered in the panel but carry their own licences.
	//
	// The hosted address is deliberately *not* a setting beside it: it is the
	// vendor's own, never the user's, and a stored copy is one more value that can
	// go stale or point at something else.
	NIMModel string `json:"nimModel"`
	// StartWithApp asks KiChat to start the managed server (ImageKindSD) whenever the
	// app starts. It is off unless the user asks, and deliberately not implied by
	// choosing the kind: a loaded model holds the VRAM it was loaded into for as long
	// as it runs, so "KiChat can run this for me" and "KiChat starts this every time I
	// open the window" are two statements, and only the second one costs memory on a
	// machine whose user is about to do something else. Started by hand is the other
	// way, and nothing else starts it: an app that brought a multi-gigabyte model up
	// without being asked would be spending the user's memory on a choice they never
	// made.
	//
	// It says nothing about *stopping*: a server that was started stays up until the
	// user stops it or the app exits, because the point of it is that the model is
	// already loaded when the next picture is asked for.
	StartWithApp bool `json:"startWithApp"`

	// The CLI kind's own fields. They are named after the flags they become, because
	// that is the only thing a user can check them against: there is no server to ask
	// what it offers, and stable-diffusion.cpp's own README tells users to run `-h`
	// rather than publishing a stable list.
	//
	// CLIBinary is the executable run once per picture: `sd-cli`, or a wrapper script
	// that sets up an environment first. Absolute, because a Settings field is filled
	// in by hand and "which directory was the app started from" is not something a
	// user can see.
	CLIBinary string `json:"cliBinary"`
	// CLIFolder is the directory the program and its libraries live in — what a
	// `sd-cli` release archive unpacked (or the folder above it). It is the *primary*
	// way to supply stable-diffusion.cpp: the executable is found inside it
	// (images.FindProgram) instead of being typed, so the only path a user has to get
	// right is the one they downloaded into.
	//
	// A set folder does not fall back to CLIBinary when the lookup finds nothing.
	// Pointing at a place is a statement about where the program is, and drawing with
	// an older typed path instead would run a program nobody chose.
	//
	// Which accelerator build that folder holds is deliberately *not* a setting. It is
	// read off the folder's own backend libraries (images.AcceleratorOf), which is the
	// only thing that answers the question once the archive's name is gone — so a
	// stored copy could only ever disagree with reality, and the panel would have two
	// answers to print. The picker in the panel drives which archive the user is told
	// to fetch; the reading says which one they actually have.
	CLIFolder string `json:"cliFolder"`
	// CLIModel is a single-file checkpoint, passed as `-m`.
	CLIModel string `json:"cliModel"`
	// CLIDiffusionModel, CLIVAE and CLILLM are the standalone parts of a pipeline newer
	// than SD1.x — Qwen-Image, Flux, SD3 — passed as `--diffusion-model`, `--vae` and
	// `--llm`. A pipeline that names its parts has no single checkpoint, and passing a
	// `-m` as well would hand the binary two models to load.
	CLIDiffusionModel string `json:"cliDiffusionModel"`
	CLIVAE            string `json:"cliVae"`
	CLILLM            string `json:"cliLlm"`
	// CLIClipL, CLIClipG and CLIT5XXL are the separate text encoders some pipelines
	// ask for. The flags have underscores and so do these names, so one can be read
	// off the other.
	CLIClipL string `json:"cliClipL"`
	CLIClipG string `json:"cliClipG"`
	CLIT5XXL string `json:"cliT5xxl"`
	// CLIOffloadToCPU passes `--offload-to-cpu`: the sampling runs on the host CPU
	// while the weights stay where they were loaded. It is a *mode* a user flips per
	// model rather than a value — Flux on a card too small to hold it is the case it
	// was asked for — which is why it is a switch here and not only a line in
	// CLIExtraArgs. It is passed as a bare flag, spelled the way a working command line
	// spells it; a build that wants `--offload-to-cpu 1` can be spelled that way in the
	// extra arguments instead.
	//
	// It is deliberately not part of a picture's recipe: it changes where the work
	// happens, not what the picture is, so it is read from settings on every draw the
	// way the step count is, rather than stored with the picture.
	CLIOffloadToCPU bool `json:"cliOffloadToCpu"`
	// CLIExtraArgs is the rest of the user's command line as one string, split by
	// runtime.SplitArgs before it is used. It is placed before the arguments KiChat
	// builds, so a field with its own control — the prompt, the size, the seed, the
	// step count — wins over a flag typed twice, while anything KiChat has no control
	// for still reaches the binary.
	//
	// It exists because that binary documents that its options change between builds.
	// Modelling every flag here would mean shipping a new KiChat whenever
	// stable-diffusion.cpp renamed one, and a flag this app does not know — the
	// `--sigmas` schedule, `--diffusion-fa`, a `-v` log level — is exactly what a turbo
	// model needs.
	CLIExtraArgs string `json:"cliExtraArgs"`
	// CLIVaeTiling passes `--vae-tiling`: the VAE decodes the latent in tiles rather than
	// in one piece. It is what makes a large picture — in particular an enlarged second
	// pass — fit on a card that can sample the latent but cannot decode it in one go.
	// CLIVaeTileSize is `--vae-tile-size`, the tile's side in pixels, 0 for the build's
	// own.
	//
	// Both are passed only when the build's own `-h` lists them (images.Options), because
	// an unknown option fails the whole draw on this backend. They belong to the model
	// load rather than to one picture, so they are part of the managed server's key: a
	// change is a restart, and the row says so.
	CLIVaeTiling   bool `json:"cliVaeTiling"`
	CLIVaeTileSize int  `json:"cliVaeTileSize"`
}

// Who writes the caption a caption-trained image model is drawn from, as stored in
// ImageSettings.Captioning. Empty is off, and is the meaning of every value this app
// does not recognise: a typo in a hand-edited blob must degrade to the behaviour that
// used to exist rather than to a feature nobody asked for.
const (
	// ImageCaptioningPipeline is the empty value: the pipeline profile decides, because
	// the model knows whether it was trained on captions and the user does not.
	ImageCaptioningPipeline = images.CaptioningPipeline
	// ImageCaptioningOff is an explicit no, and the only value that can override a
	// profile that wants a caption.
	ImageCaptioningOff = images.CaptioningOff
	// ImageCaptioningAuto asks the model that is already loaded for a caption before
	// the draw. One non-streaming completion on the turn's own backend, never streamed
	// and never shown in the transcript.
	ImageCaptioningAuto = images.CaptioningAuto
	// ImageCaptioningModel leaves the writing to the chat model, which fills the tool's
	// prompt argument with a caption. No second call, at the cost of a long argument
	// that is replayed on every later turn.
	ImageCaptioningModel = images.CaptioningModel
)

// Image pipeline ids, as stored in ImageSettings.Pipeline. They are the images package's
// own ids rather than a second spelling: the profile table is the one place that decides
// what a pipeline is.
const (
	ImagePipelineAuto           = images.PipelineAuto
	ImagePipelineGeneric        = images.PipelineGeneric
	ImagePipelineFlux3Klein     = images.PipelineFlux3Klein
	ImagePipelineFlux3KleinBase = images.PipelineFlux3KleinBase
	ImagePipelineFlux1Schnell   = images.PipelineFlux1Schnell
	ImagePipelineQwenImage      = images.PipelineQwenImage
)

// Image backend kinds, as stored in ImageSettings.Kind.
const (
	// ImageKindServer is an HTTP server behind the /sdapi/v1/txt2img route that the
	// user runs themselves: AUTOMATIC1111, its Forge fork, or a stable-diffusion.cpp
	// server they started by hand.
	ImageKindServer = "server"
	// ImageKindCLI is a local binary run once per picture — stable-diffusion.cpp's
	// `sd-cli` — which needs no daemon and reaches flags the compatibility route does
	// not expose, at the cost of loading the model on every draw.
	ImageKindCLI = "cli"
	// ImageKindSD is the *same* local build, run as a server: stable-diffusion.cpp's
	// `sd-server`, started and stopped by KiChat, from the folder and with the model
	// flags the CLI kind already configures. It exists because the CLI kind pays a
	// model load per picture — minutes on a CPU for a q5 diffusion model — while a
	// server pays it once and then spends only the sampling per picture. The price is
	// the opposite one: a process, a port, and the VRAM a loaded model holds until it
	// is stopped.
	ImageKindSD = "sdserver"
	// ImageKindNIM is build.nvidia.com's hosted inference: no process, no folder and
	// no checkpoint to name, just an HTTPS call with the account's API key. It is the
	// one kind that costs nothing to try and nothing to leave switched off, which is
	// why it is a switch in the panel rather than a whole setup section.
	//
	// Its credential is the *NVIDIA backend's* key unless one was stored for images:
	// the Backends tab already holds it, and asking a user to paste the same token
	// twice would produce two rows that can disagree.
	ImageKindNIM = "nim"
)

// IsImageCLI reports whether the one-shot program is selected. An empty or
// unrecognised kind is the server backend, so a blob written by hand cannot leave the
// app with no backend at all.
func IsImageCLI(kind string) bool { return kind == ImageKindCLI }

// IsImageSD reports whether the build is run as a server KiChat starts and stops.
func IsImageSD(kind string) bool { return kind == ImageKindSD }

// IsImageNIM reports whether the hosted NVIDIA endpoint draws.
func IsImageNIM(kind string) bool { return kind == ImageKindNIM }

// GenerationModel is the model a draw asks for, which is one question with two different
// answers: the server's own checkpoint for the local kinds, and the hosted model id for the
// hosted one. It lives here rather than at each call site because `Model` is the checkpoint
// field of a server the user runs — sending a name like `sdxl.safetensors` to build.nvidia.com
// produces a 404 that reads as a broken address.
func (s ImageSettings) GenerationModel() string {
	if IsImageNIM(s.Kind) {
		return s.NIMModel
	}
	return s.Model
}

// DefaultImageBaseURL is AUTOMATIC1111's own default listen address, and is
// also what Forge and stable-diffusion.cpp's sd-server use when left alone. It is
// offered rather than probed: nothing is contacted until the feature is enabled.
// The address is declared in internal/images, which is where the client that dials
// it lives; this is the name the settings layer and its tests read it from. One
// string, one home: the address that is offered and the address that is dialled
// cannot drift apart.
const DefaultImageBaseURL = images.DefaultBaseURL

// ImageAPIKeyName is the secret-store key the image server's credential lives
// under. It is spelled like the backend keys so GetSecretStatus can report it in
// the same table.
const ImageAPIKeyName = "images"

// HFTokenKeyName is the secret-store name of the Hugging Face access token the model
// store sends. It is a secret and not a settings field, for the reason a backend key is
// not one: the blob — and the bridge — would otherwise carry it, and a token that a
// gated repository needs is the kind of credential a user pastes once and forgets.
const HFTokenKeyName = "huggingface"

// Image bounds. They exist to stop a hand-edited settings blob — or a model that
// passes a number it invented — from asking for a 20000-pixel picture, which a
// local machine would spend minutes and tens of gigabytes on rather than refuse.
//
// The values are declared in internal/images and only *named* here, because the
// providers are what a bound protects and what enforces it now (see
// images.Request.Normalised): a second copy in this package is how the two ends
// came apart before, with a size rounded by one backend and passed through by the
// other. The settings layer keeps the names because this is where the panel and
// the settings tests read them from.

const (
	// MaxImageDimension is the largest side a request may ask for.
	MaxImageDimension = images.MaxDimension
	// MinImageDimension is the smallest size worth drawing.
	MinImageDimension = images.MinDimension
	// MaxImageSteps bounds the sampling step count.
	MaxImageSteps = images.MaxSteps
	// MinImageCfgScale and MaxImageCfgScale bound the guidance scale, which is a float
	// and therefore has its own clamp below.
	MinImageCfgScale = images.MinCfgScale
	MaxImageCfgScale = images.MaxCfgScale
	// The second sampling pass's bounds, named the same way.
	MinImageHiresScale     = images.MinHiresScale
	MaxImageHiresScale     = images.MaxHiresScale
	MinImageHiresDenoise   = images.MinHiresDenoise
	MaxImageHiresDenoise   = images.MaxHiresDenoise
	DefaultImageHiresScale = images.DefaultHiresScale
	// DefaultImageHiresDenoise is what an enabled pass repaints at when nobody chose a
	// number — the value Request.Hires.Normalised would apply, named here so the panel
	// and the request cannot disagree about it.
	DefaultImageHiresDenoise = images.DefaultHiresDenoise
	// MaxImageOutputDimension is the largest side a hires picture may end up at.
	MaxImageOutputDimension = images.MaxOutputDimension
)

// NormaliseImageClamps repairs the numeric image fields in place, reporting
// whether anything changed. A value outside the bounds is clamped rather than
// rejected: the settings blob is edited by hand often enough that throwing an
// error would leave the field unopenable, and a clamped number is still a picture.
func NormaliseImageClamps(s *ImageSettings) bool {
	changed := false
	clamp := func(value, min, max int) int {
		if value <= 0 {
			return 0 // 0 is "the server's own", not a number to raise.
		}
		if value < min {
			return min
		}
		if value > max {
			return max
		}
		return value
	}
	if next := clamp(s.Width, MinImageDimension, MaxImageDimension); next != s.Width {
		s.Width = next
		changed = true
	}
	if next := clamp(s.Height, MinImageDimension, MaxImageDimension); next != s.Height {
		s.Height = next
		changed = true
	}
	if next := clamp(s.Steps, 1, MaxImageSteps); next != s.Steps {
		s.Steps = next
		changed = true
	}
	// The guidance scale is the one float among these, and it is read the same way: zero is
	// "the model decides", a negative or an unreadable number says the same thing as an
	// emptied box, and only a scale somebody actually chose is clamped to the range — below
	// the floor it is raised, above the ceiling capped. Not-a-number would pass every
	// comparison untouched and reach a JSON payload that cannot marshal one, so it folds to
	// zero here as well as in images.Request.Normalised, which is where a request that never
	// came through this function is bounded.
	cfg := s.CfgScale
	switch {
	case math.IsNaN(cfg) || cfg <= 0:
		cfg = 0
	case cfg < MinImageCfgScale:
		cfg = MinImageCfgScale
	case cfg > MaxImageCfgScale:
		cfg = MaxImageCfgScale
	}
	if cfg != s.CfgScale {
		s.CfgScale = cfg
		changed = true
	}
	// The second pass's two numbers, read with one difference from CfgScale above: they are
	// only repaired while the pass is on. An enabled pass cannot keep a "nobody chose one"
	// zero, because there is no backend default worth inheriting — the program's own hires
	// denoise is 0.7, and repainting at 0.7 is composing a new picture rather than
	// enlarging this one — so zero becomes this app's default and a typed number is clamped
	// to the range. A disabled pass keeps whatever was stored, so flipping the switch back
	// returns the numbers the user chose.
	if s.HiresEnabled {
		scale := s.HiresScale
		switch {
		case math.IsNaN(scale) || scale <= 0:
			scale = DefaultImageHiresScale
		case scale < MinImageHiresScale:
			scale = MinImageHiresScale
		case scale > MaxImageHiresScale:
			scale = MaxImageHiresScale
		}
		if scale != s.HiresScale {
			s.HiresScale = scale
			changed = true
		}
		denoise := s.HiresDenoise
		switch {
		case math.IsNaN(denoise) || denoise <= 0:
			denoise = DefaultImageHiresDenoise
		case denoise < MinImageHiresDenoise:
			denoise = MinImageHiresDenoise
		case denoise > MaxImageHiresDenoise:
			denoise = MaxImageHiresDenoise
		}
		if denoise != s.HiresDenoise {
			s.HiresDenoise = denoise
			changed = true
		}
	}
	// The VAE tile side is a pixel count like the two sizes above: zero is the build's
	// own, and a number outside what a card can hold is clamped. The floor is the smallest
	// tile the program documents; anything below it is a decode in more pieces than pixels.
	if next := clamp(s.CLIVaeTileSize, MinImageDimension, MaxImageDimension); next != s.CLIVaeTileSize {
		s.CLIVaeTileSize = next
		changed = true
	}
	// The caption switch has two spellings, and everything else — including the empty
	// string a fresh install carries — falls back to off. It is folded here rather than
	// refused so a hand-edited blob degrades to the behaviour the user already had,
	// which is the same rule the kind below follows.
	captioning := strings.TrimSpace(s.Captioning)
	switch captioning {
	case ImageCaptioningOff, ImageCaptioningAuto, ImageCaptioningModel:
	default:
		captioning = ImageCaptioningPipeline
	}
	if captioning != s.Captioning {
		s.Captioning = captioning
		changed = true
	}
	// Enlarging. The method has two spellings and the empty string, and an unknown value
	// folds to the classical one: a typo must not leave the panel with no method selected.
	// The sharpen amount is the one field where zero is a real choice, so it is clamped
	// rather than defaulted; a NaN would reach a JSON payload that cannot marshal one.
	method := strings.TrimSpace(s.UpscaleDefaultMethod)
	if method != images.MethodESRGAN {
		method = images.MethodLanczos
	}
	if method != s.UpscaleDefaultMethod {
		s.UpscaleDefaultMethod = method
		changed = true
	}
	if math.IsNaN(s.UpscaleSharpen) || s.UpscaleSharpen < 0 {
		s.UpscaleSharpen = 0
		changed = true
	} else if s.UpscaleSharpen > MaxUpscaleSharpen {
		s.UpscaleSharpen = MaxUpscaleSharpen
		changed = true
	}
	if s.ESRGANTile != 0 && (s.ESRGANTile < MinESRGANTile || s.ESRGANTile > MaxESRGANTile) {
		// Out of range means "the program's own", not a number to clamp to a tile the
		// user never chose; the same reading the empty size boxes get.
		s.ESRGANTile = 0
		changed = true
	}
	model := strings.TrimSpace(s.ESRGANModel)
	if model != images.ESRGANDefaultModel && model != images.ESRGANAnimeModel {
		model = images.ESRGANDefaultModel
	}
	if model != s.ESRGANModel {
		s.ESRGANModel = model
		changed = true
	}

	// The pipeline has six spellings and one of them is the empty string, so an unknown
	// value folds to it: the file name is then inferred, which is the behaviour a user
	// with a typo would have had anyway. Every id the table in `internal/images` can
	// resolve has to be here, or choosing it in Settings would last only until the next
	// load — the value would fold back to infer and the profile would change silently.
	pipeline := strings.TrimSpace(s.Pipeline)
	switch pipeline {
	case ImagePipelineGeneric, ImagePipelineFlux3Klein, ImagePipelineFlux3KleinBase,
		ImagePipelineFlux1Schnell, ImagePipelineQwenImage:
	default:
		pipeline = ImagePipelineAuto
	}
	if pipeline != s.Pipeline {
		s.Pipeline = pipeline
		changed = true
	}
	// Three kinds have a spelling. The HTTP server is the empty string, which is what
	// every installation predating the field already carries; the two local lifetimes are
	// stored under the names of the programs they run — `cli` for sd-cli and `sdserver`
	// for sd-server. Everything else, `server` written out in full included, folds to the
	// empty value, so a typo in a hand-edited blob degrades to the backend that used to
	// work rather than to no backend at all, and the selector keeps one value per option.
	//
	// The managed server is *kept* rather than folded away: it is a process this app
	// starts and stops, so losing the name on the next load would silently swap the user's
	// own sd-server for whatever answers on the HTTP address.
	kind := strings.TrimSpace(s.Kind)
	if kind != ImageKindCLI && kind != ImageKindSD && kind != ImageKindNIM {
		kind = ""
	}
	if kind != s.Kind {
		s.Kind = kind
		changed = true
	}
	// The hosted model has one spelling per vendor id and an empty value that means the
	// default; anything else is kept as typed, because the vendor adds models faster than
	// this app ships and refusing an id it has not heard of would be a setting the user
	// cannot set.
	if model := strings.TrimSpace(s.NIMModel); model != s.NIMModel {
		s.NIMModel = model
		changed = true
	}
	// A bare name becomes the publisher path the hosted route takes. The hosted model is a
	// path segment (`black-forest-labs/flux.1-schnell`), and an id without its publisher is a
	// 404 rather than a different model — so a value typed that way, or written by an early
	// build of this field, is completed instead of sent.
	if model := strings.TrimSpace(s.NIMModel); model != "" && !strings.Contains(model, "/") {
		if publisher := imageModelPublishers[model]; publisher != "" {
			s.NIMModel = publisher + "/" + model
			changed = true
		}
	}
	return changed
}

// imageModelPublishers maps a bare hosted model name to the publisher segment its route
// carries. Only the models this app ships a default or a picker entry for are listed; anything
// else is left exactly as typed, because the vendor's catalogue grows faster than this table.
var imageModelPublishers = map[string]string{
	"flux.1-schnell":     "black-forest-labs",
	"flux.1-dev":         "black-forest-labs",
	"flux-3-image-klein": "black-forest-labs",
}

// RuntimeSettings configures the llama.cpp binaries KiChat installs and the
// servers it starts.
//
// It is deliberately one section rather than fields on a backend: the binaries
// and the download are shared, while which model to run is per backend entry.
// ManagedModels is keyed by backend id for that reason.
type RuntimeSettings struct {
	// Distribution names which llama.cpp the app installs and runs managed models
	// with: upstream's releases, or PrismML's fork, which is the build that loads a
	// ternary model such as Bonsai 2. It is one setting for the whole runtime
	// rather than one per model because there is one runtime directory and one
	// installed launcher: the two sources publish different releases under
	// different tag schemes, so "which build is on disk" is a question about the
	// source as much as about the family. Empty means upstream.
	Distribution string `json:"distribution"`
	// Tag is the llama.cpp build whose binaries were installed, empty when none
	// is. It is the directory name in the runtime folder, so it is also how an
	// install is found again after a restart — and its name carries the source it
	// came from, so a recorded build of the other source is recognised as one this
	// app would not start for the selected distribution.
	Tag string `json:"tag"`
	// BinaryPath overrides the downloaded binary with one the user installed
	// themselves — a distro package, a build with an accelerator this app does
	// not fetch, or a copy on a network share.
	BinaryPath string `json:"binaryPath"`
	// Accelerator chooses which published build to fetch.
	Accelerator string `json:"accelerator"`
	// ReadySeconds is how long a started server may take to load its model before
	// it is given up on. Loading a large model from a slow disk is minutes, not
	// seconds, so this is generous by default and the wait is reported.
	ReadySeconds int `json:"readySeconds"`
	// ModelDir is the folder the model picker looks in. It is remembered rather
	// than derived because a user with a second drive would otherwise have to
	// find the folder again in every session; detection fills it when nothing was
	// chosen, and it is never used to start anything on its own.
	ModelDir string `json:"modelDir"`
	// EngramDir is the folder a split set's read-from-disk shard is installed into —
	// Qwen4's 11.5 GB n-gram table, which llama.cpp reads per token rather than
	// holding — so a 35 GB set can keep its table on the faster or roomier disk while
	// the weights stay with the other models. Empty means beside the model, which is
	// what every download did before this setting existed, and what a set installed
	// whole needs: llama.cpp finds a set's siblings from the first shard's folder.
	EngramDir string `json:"engramDir"`
	// ModelDirs is every folder the user has picked, most recently first, and
	// ModelDir is always one of them. One remembered folder is not enough to make
	// the choice cheap: the folder LM Studio downloads into and a library of the
	// user's own on another drive are two places, and reaching the second one out of
	// the first is the walk through the dialog this row exists to save. Bounded by
	// MaxRememberedModelDirs, the oldest falling off the end.
	ModelDirs []string `json:"modelDirs"`
	// MLX is the one mlx-lm environment KiChat can install and run on Apple
	// silicon. It sits beside the llama.cpp fields rather than inside one of them
	// because the two programs share a directory layout and nothing else.
	MLX MLXRuntime `json:"mlx"`
	// Models is one entry per backend KiChat starts itself.
	Models map[string]ManagedModel `json:"models"`
}

// ManagedModel is one model KiChat runs on its own.
type ManagedModel struct {
	// Enabled starts this model when the app starts, and is what makes the
	// backend reachable without the user running anything.
	Enabled bool `json:"enabled"`
	// ModelPath is the GGUF file to load.
	ModelPath string `json:"modelPath"`
	// MMProj is the multimodal projector loaded beside it, llama.cpp's `--mmproj`.
	// A vision model is two files — the language model and the vision tower — and a
	// server started with only the first refuses an image ("image input is not
	// supported"), so a multimodal GGUF that is selected without its projector is a
	// text-only server that looks like a vision one. Empty means "whatever sits
	// beside the model": that is where every download puts the pair, and the app
	// finds it itself. A path here pins it to that file instead.
	MMProj string `json:"mmproj"`
	// CtxSize is the context window to load it with; 0 lets the server choose,
	// which is llama.cpp's own `-c` default of "loaded from model".
	CtxSize int `json:"ctxSize"`
	// FlashAttention selects llama.cpp's flash attention, which speeds up long
	// contexts and shrinks the attention memory: "auto" (the server's own
	// default), "on" or "off". Empty is normalised to "auto".
	FlashAttention string `json:"flashAttention"`
	// CacheTypeK and CacheTypeV quantise the KV cache, trading precision for
	// memory: a q8_0 cache is roughly half an f16 one, q4_0 roughly a quarter.
	// They are separate because K tolerates more compression than V. "f16" is
	// llama.cpp's own default and is passed through as such.
	CacheTypeK string `json:"cacheTypeK"`
	CacheTypeV string `json:"cacheTypeV"`
	// Offload selects how much of the model runs on the GPU, llama.cpp's
	// `--gpu-layers`. "auto" is the server's own default and the right answer for
	// everything that fits: llama.cpp places as many layers in the device memory
	// as it can (`--fit on` with a 1024 MiB margin), so nothing has to be counted
	// here. "all" forces every layer onto the device; "off" runs the model on the
	// CPU, which is what a GPU busy with something else needs — and what a model
	// whose KV cache does not fit beside its own weights needs as well.
	// Empty is normalised to "auto".
	Offload string `json:"offload"`
	// FitTargetMiB is llama.cpp's `--fit-target`: the device memory the automatic
	// placement leaves free instead of claiming, in MiB. Zero is the server's own
	// 1024 — enough for the driver, not always for a desktop that draws its
	// windows from the same card. A larger number keeps that much back and places
	// the layers that then no longer fit in system RAM, which is the trade this
	// exists for: a somewhat slower model rather than a frozen session.
	//
	// It belongs to the entry rather than to the runtime because it is a property
	// of what else uses the card, and 0 is stored rather than the server's own
	// 1024 so an untuned blob sends no flag at all — llama.cpp may change its
	// default, and a hand-written 1024 here would pin the old one.
	FitTargetMiB int `json:"fitTargetMib"`
	// ExpertOffload and ExpertLayers are the pre-Experts pair: one placement for
	// the whole entry, written by a version that did not keep one per file. They
	// are read only so that blob keeps its setting — normalise moves the pair to
	// Experts under ModelPath and leaves these at "auto"/0, and nothing reads
	// them after that. Passing no flag leaves the placement to llama.cpp's own
	// `--fit`; "cpu" is `--cpu-moe`, every expert in system RAM; "layers" is
	// `--n-cpu-moe N`.
	ExpertOffload string `json:"expertOffload"`
	ExpertLayers  int    `json:"expertLayers"`
	// Experts keeps each file's expert placement, keyed by the GGUF's path, because
	// the placement is a property of the file: a layer count that fits a 48-layer
	// mixture is the wrong answer for a 32-layer one, and the chat's model picker
	// moves only ModelPath — one pair per entry would follow the next file picked
	// there. An absent path means the file has not been decided on yet — the panel
	// fills it with the count it suggests — while a stored "auto" is a decision of
	// its own: this file keeps llama.cpp's own `--fit` placement whatever the panel
	// would otherwise suggest for it.
	Experts map[string]ExpertChoice `json:"experts,omitempty"`
	// MTP keeps, per file, how many tokens multi-token prediction may draft before the
	// model verifies them — llama.cpp's `--spec-type draft-mtp` with
	// `--spec-draft-n-max N`. Keyed by path for the same reason as Experts: the ranks
	// are a property of the file, and the chat's picker moves only the path.
	//
	// Three states, and the difference matters: absent means nobody has decided, so a
	// file whose header declares the heads starts with the recommendation; a stored 0 is
	// a deliberate off — the only way to start such a file without the flags; and a stored
	// count is used as it is. The start still checks the header, because the flag on a
	// file without MTP heads stops the server rather than being ignored.
	MTP map[string]int `json:"mtp,omitempty"`
	// MTPConfidence keeps, per file, the `--spec-draft-p-min` floor: the probability
	// below which the MTP head stops drafting instead of guessing. It is a second value
	// rather than a field of one because the useful count and the useful floor move
	// together — a longer draft only pays with a floor — yet either can be set alone.
	// Absent follows the recommendation (0.75); a stored 0 is a deliberate "no floor".
	MTPConfidence map[string]float64 `json:"mtpConfidence,omitempty"`
	// DFlash keeps, per file, how many tokens a DFlash drafter may propose before the
	// model verifies them — llama.cpp's `--model-draft` with `--spec-type draft-dflash`
	// and `--spec-draft-n-max N`. Keyed by path like MTP, and with the same three states:
	// absent follows the recommendation (15) when a matching drafter sits beside the
	// model, 0 is a deliberate off, and a stored count is used as it is.
	DFlash map[string]int `json:"dflash,omitempty"`
	// Runtime keeps, per file, the build family a start runs it with — the preference a
	// global picker cannot express: Qwen4 on the Vulkan build while everything else stays
	// on ROCm. Keyed by path for the same reason as Experts: the chat's picker moves only
	// ModelPath, and a family chosen for one file is the wrong answer for the next.
	//
	// An absent path means the file follows Settings → Backends, which is what every blob
	// written before this field existed says. The release source is not part of it: a
	// ternary file forces PrismML because mainline cannot load it at all, and every other
	// file uses the source in Settings rather than a second pin of its own.
	Runtime map[string]string `json:"runtime,omitempty"`
	// ExtraArgs is the rest of the command line, for the flags this app has no
	// field for (--n-gpu-layers 24, a chat template).
	ExtraArgs string `json:"extraArgs"`
	// Parallel keeps llama.cpp's own several server slots. Left off — which is what every
	// entry decodes to, including those written before the field existed — a start passes
	// `--parallel 1`, so a machine that serves one session at a time pays for one slot's
	// buffers instead of four: measured at 1.35 GiB on a 27B file with MTP
	// (documentation/LLAMACPP.md), and the context window is unaffected because `-c`
	// sizes the pool once rather than per slot. Turning it on passes no slot flag at all,
	// which is llama.cpp's auto default of four, and lets a second simultaneous request
	// run beside the first instead of waiting.
	//
	// Stored this way round, and not as a "single slot" switch, because the default has to
	// be the one-slot answer while an absent bool decodes to false: the field can only be
	// the opt-in for concurrency.
	Parallel bool `json:"parallel"`
	// MLX carries the options only an Apple-silicon run has, because the program
	// is not llama.cpp and its flags are not llama.cpp's. Nil for every other
	// kind, which is what keeps a llama.cpp entry from growing a section of
	// fields that mean nothing to it.
	MLX *MLXOptions `json:"mlx,omitempty"`
}

// RuntimeFor is the family this entry runs one file with, empty when the file follows
// Settings. An unknown path deliberately gets no family of its own — the default is the
// safe answer for a file nobody has pinned, and the alternative is running a model with
// a build chosen for a different one.
func (m ManagedModel) RuntimeFor(path string) string {
	return strings.TrimSpace(m.Runtime[strings.TrimSpace(path)])
}

// ExpertChoice is one file's expert placement: the mode and, for the layer mode, the
// count that goes with it. It is a type rather than two fields because the pair has to
// travel together — a count left beside another file's mode is the bug keying by path
// exists to stop.
type ExpertChoice struct {
	Offload string `json:"offload"`
	Layers  int    `json:"layers"`
}

// ExpertFor is the placement this entry uses for one file: the choice stored for that
// path, or "auto" when the file has none. An unknown path deliberately does not get the
// last file's setting — llama.cpp's own `--fit` placement is the safe answer for a model
// nobody has tuned, and the alternative is a layer count built for a different number of
// layers.
func (m ManagedModel) ExpertFor(path string) ExpertChoice {
	if choice, ok := m.Experts[strings.TrimSpace(path)]; ok {
		return choice
	}
	return ExpertChoice{Offload: ExpertOffloadAuto}
}

// MLXOptions is how mlx_lm.server is started for one model.
//
// The model itself is ManagedModel.ModelPath: a directory holding config.json
// and the weights, because that is what `--model` takes. A Hugging Face repo id
// is deliberately not accepted here — the server would download it on the first
// request, which is a multi-gigabyte side effect of pressing Start — so the
// folder picker is the way in and an existing snapshot is what it points at.
type MLXOptions struct {
	// KVBits quantises the KV cache, `--kv-bits`; 0 leaves it unquantised, which
	// is the server's default and the only mode that batches. The server's
	// documentation warns that a quantised cache is not fused and can need more
	// memory than it saves at a large prefill step, which is why PrefillStep is
	// beside it rather than buried in ExtraArgs.
	KVBits int `json:"kvBits,omitempty"`
	// PrefillStep is `--prefill-step-size`; 0 leaves the server's default alone.
	PrefillStep int `json:"prefillStep,omitempty"`
	// DraftModel is `--draft-model`, a smaller local model used for speculative
	// decoding. Empty means none.
	DraftModel string `json:"draftModel,omitempty"`
	// MaxTokens is `--max-tokens`, the server's default output cap for a request
	// that names none. 0 leaves its own default (512) in place.
	MaxTokens int `json:"maxTokens,omitempty"`
	// ChatTemplate overrides the template baked into the tokenizer,
	// `--chat-template`; empty uses the model's own.
	ChatTemplate string `json:"chatTemplate,omitempty"`
	// TrustRemoteCode passes `--trust-remote-code`, which some repositories need
	// to load their own modelling code. It stays off unless the user says so.
	TrustRemoteCode bool `json:"trustRemoteCode,omitempty"`
}

// MLXRuntime is the one mlx-lm installation KiChat can own. It is a section of
// its own rather than an entry in Models because there is one Python environment
// for every model, exactly as there is one runtime directory for llama.cpp.
type MLXRuntime struct {
	// Version is the mlx-lm version in the environment KiChat installed, empty
	// when it has not installed one. It is read back from the package rather than
	// assumed, because pip resolves what it resolves.
	Version string `json:"version"`
	// ServerPath is a launcher the user supplied instead — a conda environment's
	// mlx_lm.server, or a checkout. An absolute path to an executable that speaks
	// the same CLI.
	ServerPath string `json:"serverPath"`
}

// The llama.cpp release sources the app can install from. Like the family names
// below, they are spelled here rather than imported from internal/runtime so the
// settings package stays free of it, and the two lists are pinned against each other
// by a test.
const (
	// DistLlamaCPP is upstream ggml-org/llama.cpp, the default.
	DistLlamaCPP = "llamacpp"
	// DistPrism is PrismML's fork, the build that can load a ternary model.
	DistPrism = "prism"
)

// Distributions is every source a settings blob may name, in the order a picker
// offers them: the default first.
func Distributions() []string {
	return []string{DistLlamaCPP, DistPrism}
}

// IsDistribution reports whether a value names a source this app knows. An
// unrecognised value is repaired to the default rather than passed on: a download
// URL built from it would ask for an archive that does not exist.
func IsDistribution(value string) bool {
	for _, d := range Distributions() {
		if d == value {
			return true
		}
	}
	return false
}

// The build families the installer can fetch. They are spelled here rather than
// imported from internal/runtime so the settings package stays free of it; the
// two lists are pinned against each other by a test.
const (
	AccelCPU      = "cpu"
	AccelVulkan   = "vulkan"
	AccelROCm     = "rocm"
	AccelCUDA     = "cuda"
	AccelSYCL     = "sycl"
	AccelOpenVINO = "openvino"
	AccelOpenCL   = "opencl"
)

// Accelerators is every family a settings blob may name. Which of them a given
// platform publishes is a question for the installer, not for the stored value:
// settings travel between machines.
func Accelerators() []string {
	return []string{AccelCPU, AccelVulkan, AccelROCm, AccelCUDA, AccelSYCL, AccelOpenVINO, AccelOpenCL}
}

// Flash attention modes. "auto" is llama.cpp's own default and is the value a
// missing or unrecognised field falls back to.
const (
	FlashAuto = "auto"
	FlashOn   = "on"
	FlashOff  = "off"
)

// KV cache types, spelled as llama.cpp's `--cache-type-k/-v` accepts them. F16 is
// the server's own default; the rest trade precision for memory.
const (
	CacheTypeF16    = "f16"
	CacheTypeBF16   = "bf16"
	CacheTypeQ8_0   = "q8_0"
	CacheTypeQ5_1   = "q5_1"
	CacheTypeQ5_0   = "q5_0"
	CacheTypeQ4_1   = "q4_1"
	CacheTypeQ4_0   = "q4_0"
	CacheTypeIQ4_NL = "iq4_nl"
	CacheTypeF32    = "f32"
)

// FlashAttentionModes is every value the flash-attention field may hold, in the
// order a picker should offer them: the server's own choice first.
func FlashAttentionModes() []string {
	return []string{FlashAuto, FlashOn, FlashOff}
}

// CacheTypes is every KV cache type, roughly from most to least precise, with
// F16 — the server default — first.
func CacheTypes() []string {
	return []string{
		CacheTypeF16, CacheTypeBF16, CacheTypeQ8_0, CacheTypeQ5_1, CacheTypeQ5_0,
		CacheTypeQ4_1, CacheTypeQ4_0, CacheTypeIQ4_NL, CacheTypeF32,
	}
}

// IsFlashAttention reports whether a value names a flash-attention mode.
func IsFlashAttention(value string) bool {
	for _, v := range FlashAttentionModes() {
		if v == value {
			return true
		}
	}
	return false
}

// IsCacheType reports whether a value names a KV cache type.
func IsCacheType(value string) bool {
	for _, v := range CacheTypes() {
		if v == value {
			return true
		}
	}
	return false
}

// normaliseFlashAttention maps an absent or unrecognised value onto the server's
// own default. An empty field is what an installation that predates this setting
// carries, and it must mean "auto" rather than a flag the server did not ask for.
func normaliseFlashAttention(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !IsFlashAttention(value) {
		return FlashAuto
	}
	return value
}

// normaliseCacheType maps an absent or unrecognised cache type onto F16, the
// server's own default. A stored type this build does not know would be passed to
// `--cache-type-k/-v` and rejected at startup, so it is repaired here instead.
func normaliseCacheType(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !IsCacheType(value) {
		return CacheTypeF16
	}
	return value
}

// GPU offload modes. "auto" is llama.cpp's own default — as many layers as fit in
// the device memory — and is what a missing or unrecognised field falls back to.
// The words are this app's: llama.cpp itself takes a layer count, `auto` or `all`,
// so `off` is the app's name for `--gpu-layers 0`.
const (
	OffloadAuto = "auto"
	OffloadAll  = "all"
	OffloadOff  = "off"
)

// OffloadModes is every value the offload field may hold, in the order a picker
// should offer them: the server's own choice first, the two explicit ones after
// it. An exact layer count is deliberately not among them — a number only one
// model needs stays a further argument (`--n-gpu-layers 24`), which is where the
// flags this app has no field for belong.
func OffloadModes() []string {
	return []string{OffloadAuto, OffloadAll, OffloadOff}
}

// IsOffload reports whether a value names an offload mode.
func IsOffload(value string) bool {
	for _, v := range OffloadModes() {
		if v == value {
			return true
		}
	}
	return false
}

// Expert-offload modes, for the routed experts of a mixture-of-experts model.
// "auto" is the default and passes no flag: llama.cpp's `--fit` already places the
// experts as far into the device as they go. The other two words are llama.cpp's
// own flag names (`--cpu-moe`, `--n-cpu-moe N`) rather than a vocabulary of this
// app's, because the hint has to teach the flags anyway, and a second name for the
// same thing would only be one more word to translate.
const (
	ExpertOffloadAuto   = "auto"
	ExpertOffloadCPU    = "cpu"
	ExpertOffloadLayers = "layers"
)

// MaxMTPDrafts bounds a stored `--spec-draft-n-max`. The model verifies every drafted
// token in one batch, so the useful range is single digits and a larger number is a
// typed mistake rather than a preference; a value past this is clamped, not rejected,
// because losing the setting would be worse than lowering it.
const MaxMTPDrafts = 16

// MaxDFlashDrafts bounds a stored DFlash draft count. The Muse Glimmer 1.5 drafter is
// trained for a 16-token block and llama.cpp clamps to it, so this matches MTP's limit.
const MaxDFlashDrafts = 16

// MaxFitTargetMiB bounds a stored `--fit-target`. It is a margin kept free beside a
// model, and no card is served by leaving more than half of a 32 GB one for the
// desktop — past this a start would be refusing itself the memory it was asked to
// use. A value past it is clamped rather than dropped for the same reason as the
// draft count above.
const MaxFitTargetMiB = 16384

// ExpertOffloadModes is every value the expert-offload field may hold, in the
// order a picker should offer them: the placement llama.cpp does on its own
// first, the two explicit ones after it.
func ExpertOffloadModes() []string {
	return []string{ExpertOffloadAuto, ExpertOffloadCPU, ExpertOffloadLayers}
}

// IsExpertOffload reports whether a value names an expert-offload mode.
func IsExpertOffload(value string) bool {
	for _, v := range ExpertOffloadModes() {
		if v == value {
			return true
		}
	}
	return false
}

// normaliseFitTarget repairs the `--fit-target` margin: a negative number is not an
// amount of memory to keep free, and a value past MaxFitTargetMiB is clamped rather
// than sent, because a server asked to reserve more than the card has would place
// nothing on it at all. Zero keeps its meaning — llama.cpp's own 1024 MiB — and is
// what every entry written before this field existed carries.
func normaliseFitTarget(mib int) int {
	if mib <= 0 {
		return 0
	}
	return min(mib, MaxFitTargetMiB)
}

// normaliseExpertOffload maps an absent or unrecognised value onto "auto" for the
// same reason as the other modes: a word nothing here knows would reach
// `--n-cpu-moe` as a layer count and stop the server from starting.
func normaliseExpertOffload(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !IsExpertOffload(value) {
		return ExpertOffloadAuto
	}
	return value
}

// normaliseExpertChoices repairs the per-file expert placement and moves a blob's single
// legacy pair onto the file it names.
//
// The entry-level pair is migration, not a default: it was written when one entry carried
// one placement, and leaving it in place would let it shadow a file's own choice the next
// time a different model was picked on the same backend. After this the placement lives
// in Experts, and an absent path means "auto". A stored auto is kept rather than dropped:
// the panel fills an undecided file with the count it suggests, so an empty slot and a
// deliberate "leave the placement to llama.cpp" have to stay distinguishable — otherwise
// choosing automatic would be overwritten by the next suggestion.
func normaliseExpertChoices(mm *ManagedModel) {
	mm.ExpertOffload = normaliseExpertOffload(mm.ExpertOffload)
	if mm.ExpertLayers < 0 {
		mm.ExpertLayers = 0
	}
	if path := strings.TrimSpace(mm.ModelPath); path != "" && len(mm.Experts) == 0 && mm.ExpertOffload != ExpertOffloadAuto {
		mm.Experts = map[string]ExpertChoice{path: {Offload: mm.ExpertOffload, Layers: mm.ExpertLayers}}
	}
	mm.ExpertOffload, mm.ExpertLayers = ExpertOffloadAuto, 0

	out := make(map[string]ExpertChoice, len(mm.Experts))
	for path, choice := range mm.Experts {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		stored := strings.TrimSpace(choice.Offload)
		choice.Offload = normaliseExpertOffload(stored)
		if choice.Layers < 0 || choice.Offload == ExpertOffloadAuto {
			// Automatic has no layer count: a number left beside it is sent by nothing
			// and shown by nothing, and the next reader would take it as current.
			choice.Layers = 0
		}
		// A literal auto is a decision and is kept. Anything else that fell back to it
		// is damage, not a choice — storing that would hide a corrupt value behind the
		// word that means "llama.cpp decides", and the panel would stop suggesting for
		// a file nobody ever chose anything for.
		if choice.Offload == ExpertOffloadAuto && stored != ExpertOffloadAuto {
			continue
		}
		out[path] = choice
	}
	if len(out) == 0 {
		out = nil
	}
	mm.Experts = out
}

// normaliseDraftChoices repairs the per-file draft counts for MTP and DFlash.
//
// Zero is kept: it is the stored "off", and the only way to say that about a file whose
// model or drafter is present without also turning the setting into "whatever the app
// recommends". A negative count is not a setting and drops out. A count past limit is
// clamped for the same reason the number field has a maximum — the value is still usable,
// and losing it over a typed extra digit would be worse.
func normaliseDraftChoices(choices map[string]int, limit int) map[string]int {
	out := make(map[string]int, len(choices))
	for path, drafts := range choices {
		path = strings.TrimSpace(path)
		if path == "" || drafts < 0 {
			continue
		}
		out[path] = min(drafts, limit)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normaliseRuntimeChoices repairs the per-file build families.
//
// An empty or unknown family is dropped rather than repaired to the default: the entry
// that is absent means "follow Settings", so writing the default in would turn a moved
// global picker into a pin nobody asked for. A valid family is kept even when the source
// in Settings does not publish it — the start refuses that pair by name, and the panel
// has to show the choice the user made rather than silently swap it.
func normaliseRuntimeChoices(mm *ManagedModel) {
	if len(mm.Runtime) == 0 {
		mm.Runtime = nil
		return
	}
	out := make(map[string]string, len(mm.Runtime))
	for path, family := range mm.Runtime {
		path, family = strings.TrimSpace(path), strings.TrimSpace(family)
		if path == "" || !IsAccelerator(family) {
			continue
		}
		out[path] = family
	}
	if len(out) == 0 {
		out = nil
	}
	mm.Runtime = out
}

// normaliseMTPConfidence repairs the per-file confidence floors.
//
// Zero is kept here for the same reason as a zero count — it is the stored "no floor",
// which an absent entry does not say, since that follows the recommendation. A floor of 1
// (or more) passes no draft at all and a negative one is not a probability: both drop
// out. A value in between is kept as entered — the flag takes a probability, and
// rounding it to a house grid would be a different number than the user asked for.
func normaliseMTPConfidence(mm *ManagedModel) {
	out := make(map[string]float64, len(mm.MTPConfidence))
	for path, floor := range mm.MTPConfidence {
		path = strings.TrimSpace(path)
		if path == "" || floor < 0 || floor >= 1 {
			continue
		}
		out[path] = floor
	}
	if len(out) == 0 {
		out = nil
	}
	mm.MTPConfidence = out
}

// NormaliseMLX repairs the MLX-only section: a number the server would refuse is
// dropped back to "its own default" rather than passed on, because an unknown
// `--kv-bits` is a server that exits instead of a setting that looks odd. The
// accepted widths are the ones mlx-lm documents (2, 3, 4, 6 and 8 bits).
func NormaliseMLX(in *MLXOptions) *MLXOptions {
	if in == nil {
		return nil
	}
	out := *in
	switch out.KVBits {
	case 2, 3, 4, 6, 8:
	default:
		out.KVBits = 0
	}
	if out.PrefillStep < 0 {
		out.PrefillStep = 0
	}
	if out.MaxTokens < 0 {
		out.MaxTokens = 0
	}
	out.DraftModel = strings.TrimSpace(out.DraftModel)
	out.ChatTemplate = strings.TrimSpace(out.ChatTemplate)
	// An all-default section is the same thing as no section. Keeping it would write
	// `"mlx": {}` into every llama.cpp entry the panel saves, which is noise in the
	// blob and one more shape a reader has to know is meaningless.
	if out.KVBits == 0 && out.PrefillStep == 0 && out.MaxTokens == 0 &&
		out.DraftModel == "" && out.ChatTemplate == "" && !out.TrustRemoteCode {
		return nil
	}
	return &out
}

// normaliseOffload maps an absent or unrecognised value onto the server's own
// default, for the same reason as the cache types: a word nothing here knows would
// otherwise reach `--gpu-layers` and be rejected at startup, which reads as a model
// that suddenly stopped loading rather than as a setting.
func normaliseOffload(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !IsOffload(value) {
		return OffloadAuto
	}
	return value
}

// Defaults for the managed runtime.
const (
	DefaultReadySeconds = 180
	// MinCtxSize is the smallest window worth starting a model with: below it a
	// chat with a system prompt and a scraped page cannot fit.
	MinCtxSize = 2048
	// MaxRememberedModelDirs bounds the folders the model row remembers. Eight is
	// more than anybody switches between — two or three libraries and a drive that
	// has moved since — and it is a bound at all because the list otherwise grows
	// once per folder ever picked, for a history nothing reads past the first few.
	MaxRememberedModelDirs = 8
)

// NormaliseModelDirs thins the list of folders the model row remembers: blanks go,
// duplicates go, the list is bounded, and the folder in use is in it.
//
// The folder in use is added rather than trusted to be in the list — a settings blob
// written before this list existed carries `modelDir` and nothing else, and a path
// typed into the text box never went through the picker at all — and it is added at
// the head, where a folder that was just named belongs. A list already at the limit
// makes room for it by dropping its last entry rather than leaving the folder in use
// out: which folder is being used is the one thing a history of them cannot lose.
//
// The rest of the order is left exactly as stored. The list is a record of what was
// picked, and reordering it on save would move a chip out from under the pointer that
// is about to click it.
func NormaliseModelDirs(dirs []string, active string) []string {
	active = strings.TrimSpace(active)
	out := make([]string, 0, len(dirs)+1)
	seen := make(map[string]bool, len(dirs)+1)
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" || seen[dir] {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
	}
	if len(out) > MaxRememberedModelDirs {
		out = out[:MaxRememberedModelDirs]
	}
	inList := false
	for _, dir := range out {
		inList = inList || dir == active
	}
	if active != "" && !inList {
		if len(out) == MaxRememberedModelDirs {
			out = out[:MaxRememberedModelDirs-1]
		}
		out = append([]string{active}, out...)
	}
	return out
}

// SearchProviders lists the search providers this build knows, in the order the shipped default
// uses them. A name in the stored order that is not in this list can do nothing — the chain has no
// provider behind it and the settings panel cannot draw it — so the order is filtered against this
// list on every load and every save.
//
// `brave` is the metered API; `duckduckgo` and `startpage` are scraped pages that cost no key.
var SearchProviders = []string{"brave", "duckduckgo", "startpage"}

// normaliseSearchProviders keeps the stored order while dropping names this build no longer knows
// and repeats of a name it does, and answers the shipped order when nothing is left. The order is
// a preference, so it is never re-sorted: the first entry is the provider the user chose first.
func normaliseSearchProviders(order []string) []string {
	known := make(map[string]bool, len(SearchProviders))
	for _, name := range SearchProviders {
		known[name] = true
	}
	out := make([]string, 0, len(order))
	seen := make(map[string]bool, len(order))
	for _, name := range order {
		name = strings.TrimSpace(name)
		if !known[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		return []string{"brave", "duckduckgo"}
	}
	return out
}

// SearchSettings configures web search and scraping.
type SearchSettings struct {
	ProviderOrder []string `json:"providerOrder"`
	BraveAPIKey   string   `json:"braveApiKey"`
	Country       string   `json:"country"`
	SearchLang    string   `json:"searchLang"`
	ResultCount   int      `json:"resultCount"`
	Freshness     string   `json:"freshness"`
	ExtraSnippets bool     `json:"extraSnippets"`
	CacheMinutes  int      `json:"cacheMinutes"`

	// UseLLMContext prefers Brave's LLM-context route, which returns whole page
	// chunks instead of headlines, so the model can read sources without a
	// second scrape round trip. It degrades to a plain search when unavailable.
	UseLLMContext bool `json:"useLlmContext"`
	// LLMContextTokens is the token budget requested from that route.
	LLMContextTokens int `json:"llmContextTokens"`

	ScrapeRespectRobots     bool  `json:"scrapeRespectRobots"`
	ScrapeMaxBytes          int64 `json:"scrapeMaxBytes"`
	ScrapeTimeoutSeconds    int   `json:"scrapeTimeoutSeconds"`
	ScrapeAllowPrivateHosts bool  `json:"scrapeAllowPrivateHosts"`
	ScrapeCacheHours        int   `json:"scrapeCacheHours"`
}

// CompactSettings configures automatic compaction.
type CompactSettings struct {
	Enabled bool `json:"enabled"`
	// MidTurnCheck asks the size question again between the tool rounds of one answer,
	// which is the only check a backend that publishes no per-request ceiling would
	// otherwise never get: the ceiling states itself again after every response, so that
	// check is free and always runs, while a local model has only its window — and folding
	// on a window mid-answer costs a summarisation the user is waiting for. Hence a switch,
	// and off by default. It is subordinate to Enabled and to the chat's own AutoCompact,
	// exactly like the threshold it asks about.
	MidTurnCheck    bool    `json:"midTurnCheck"`
	Threshold       float64 `json:"threshold"`
	KeepRecentTurns int     `json:"keepRecentTurns"`
	// KeepRecentTokens bounds the tail kept verbatim by size instead of by count. A
	// turn says how much of the conversation stays, not how much of the window it
	// costs, so six turns are a few hundred tokens of questions and several windows of
	// tool traffic. Zero derives the figure from the window (a quarter, clamped to
	// 2000-15000) — one number cannot mean the same thing on an 8k and a 131k model.
	// KeepRecentTurns still caps the count, so the smaller bound wins.
	KeepRecentTokens   int     `json:"keepRecentTokens"`
	ReserveForResponse int     `json:"reserveForResponse"`
	SummaryTemperature float64 `json:"summaryTemperature"`
	MaxSummaryTokens   int     `json:"maxSummaryTokens"`
	// SummaryModel runs the summarisation on a model other than the chat's own.
	// A reasoning model can spend the whole summary budget thinking before it
	// writes a word — measured on a local reasoning model: every one of the 48
	// output tokens went to reasoning and not a single message was produced — and
	// not every backend lets thinking be switched off. A small instruction model
	// sidesteps the question. Empty means the chat's own model, which is the
	// previous behaviour and the right default: it is already loaded.
	SummaryModel llm.Ref `json:"summaryModel"`
}

// DigestSettings condense an oversized tool result with a model of its own before
// the chat's model reads it, so a scraped page costs the chat a few hundred tokens
// instead of a few thousand — which on a backend that refuses an oversized request
// is the difference between reading the page and being told it was withheld.
//
// It is its own group rather than fields on CompactSettings: a fold rewrites a
// history the model has already read, while this decides what a tool result becomes
// on its way in. The two want different models and they fail differently — a fold
// that fails leaves the memory alone, a condensation that fails must still deliver
// the result.
type DigestSettings struct {
	// Model writes the condensation. Empty switches the feature off everywhere,
	// whatever the per-backend switches say — and it is deliberately the only way to
	// mean "off", because the one model this must not use is the chat's own: that is
	// the model whose request the condensation exists to make smaller, and on a
	// backend whose allowance is a shared per-minute bucket, asking it to read the
	// page first spends the budget the answer needs.
	Model llm.Ref `json:"model"`
	// Threshold is the size above which a tool result is condensed. Below it the
	// result is handed over verbatim: a second request costs more in latency than the
	// tokens it would save.
	Threshold int `json:"threshold"`
	// MaxTokens is the length the summary is aimed at — the length of what the chat's
	// model reads in place of the page, not the size at which condensing starts. It is
	// stated to the model as a target, and the request is given whatever room the
	// window leaves beside the text (up to MaxDigestMaxTokens), so a summary that needs
	// a little more finishes instead of being cut mid-sentence. It is a setting rather
	// than a constant because how short a summary can be before it loses the answer
	// depends on the model and the task, and no measurement here fixes it for everyone:
	// 600 is a starting point, not a finding.
	//
	// Read it through DigestMaxTokens, which answers the zero value as the default and
	// holds it to a range — a save persists the draft as it arrived, so an emptied
	// numeric field reaches the running app as 0.
	//
	// It is independent of Threshold: one is the least page worth a request, the other
	// is how long the answer should be, and a large page costs a large summary.
	MaxTokens int `json:"maxTokens"`
}

// DefaultDigestThreshold is the size a tool result has to reach before it is worth a
// second request. A few thousand tokens is where a page stops being a paragraph.
const DefaultDigestThreshold = 2000

const (
	// DefaultDigestMaxTokens is the summary length the feature ships with: roughly
	// 400–450 words of bullets, enough for the facts, numbers and URLs of a page
	// without becoming a second copy of it. It is a default, not a measurement — a
	// short summariser is free to go under it, since the prompt asks for bullets.
	DefaultDigestMaxTokens = 600
	// MinDigestMaxTokens is the floor. Below a hundred tokens the "summary" is a
	// sentence or two, which loses more than the request costs.
	MinDigestMaxTokens = 100
	// MaxDigestMaxTokens is the ceiling of one summary — the target's own upper bound
	// and the answer's hard stop. Past this the answer is no longer a condensation: it
	// is the page again, paid for twice.
	MaxDigestMaxTokens = 8000
)

// DigestThreshold is Threshold with the zero value answered as the default.
//
// The engine reads it instead of the field for one reason: a save persists the draft
// as it arrived, so a numeric field the user emptied reaches the running app as 0 —
// and 0 read literally would condense every tool result, including a five-token
// error message, which is a request per tool call nobody asked for. The load path
// repairs it too; this is what covers the window between the save and the restart.
func (d DigestSettings) DigestThreshold() int {
	if d.Threshold <= 0 {
		return DefaultDigestThreshold
	}
	return d.Threshold
}

// DigestMaxTokens is the cap on a summary, resolved from the field.
//
// Two rules, both here rather than at the call site so the save that arrives between
// two restarts and the value normalise() stores cannot disagree: the zero value means
// the default (an emptied field is not a request for a one-token summary), and the
// range is bounded.
//
// It is deliberately not capped by Threshold. The first version of this did that, on
// the reasoning that a summary should never be longer than what it replaces — but the
// threshold is the *smallest* page that is worth condensing, not the size of the page
// being condensed, so a 40k-token page above a 2000-token threshold can want far more
// than 2000 tokens out. Worse, normalise stored the capped value, so a chosen 3000 came
// back as 2000, was gone from the blob, and raising the threshold later did not bring
// it back. What bounds the result now is the same thing that bounds any other: the tool
// service's own byte cap and ageing, not a share of the request (see COMPACT.md §17.6).
func (d DigestSettings) DigestMaxTokens() int {
	max := d.MaxTokens
	if max <= 0 {
		max = DefaultDigestMaxTokens
	}
	if max < MinDigestMaxTokens {
		max = MinDigestMaxTokens
	}
	if max > MaxDigestMaxTokens {
		max = MaxDigestMaxTokens
	}
	return max
}

// SamplerSettings are the global generation defaults.
type SamplerSettings struct {
	Temperature float64 `json:"temperature"`
	TopP        float64 `json:"topP"`
	MaxTokens   int     `json:"maxTokens"`
	NumCtx      int     `json:"numCtx"`
}

// PromptPreset is a named, saved system prompt.
type PromptPreset struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
	Built  bool   `json:"builtIn"`
}

// DefaultLocation is the location substituted into {{location}} by default.
const DefaultLocation = "Karlsdorf-Neuthard, Landkreis Karlsruhe, Baden-Württemberg, Deutschland"

// Supported UI languages. English is the default; anything else in a stored
// settings blob is treated as unrecognised rather than trusted.
const (
	LangEnglish = "en"
	LangGerman  = "de"
	LangChinese = "zh"
)

// ModelLanguage resolves the language model-facing text is written in — tool descriptions,
// refusals, notices. It is the interface's language where a translation exists, which today
// means German for a German window and English for everything else, including a Chinese one:
// the same fallback PromptBody uses, because a sentence nobody wrote is worse than one in the
// wrong language. What a model is *told* therefore follows the person reading the window.
func ModelLanguage(lang string) string { return ilang.Resolve(lang) }

// Text picks the sentence for a resolved model language, and both halves sit at the call site
// rather than in a table so that a change to one rule changes both copies of it in one place: a
// refusal that contradicts itself across two languages is worse than one that is merely
// untranslated.
//
// The language is the *resolved* one (ModelLanguage), not a raw setting: every caller asks
// ModelLanguage once and then passes the same value to every Text below it, so one answer
// cannot end up in two languages.
func Text(lang, de, en string) string { return ilang.Text(lang, de, en) }

// LangOf is Text's companion for a package that carries a language *supplier* rather than a
// string: settings can be saved while a turn is running, so a service that stored the value at
// construction would keep answering in the old language until a restart.
//
// A nil supplier is English — config.Default()'s language, and what a package built by a test
// speaks.
func LangOf(lang func() string) string { return ilang.Of(lang) }

// The tool loop's round bound: how many model/tool rounds one reply may take.
//
// There are two figures because there are two shapes of reply. A chat's answer ends when
// the model stops asking for tools, so its figure is the guard against a model that never
// does. A project's reply is a piece of work: reading four files, editing two and running
// `make check` is six rounds before the first failure comes back, and the failure is then
// read and fixed. That is why the project's default is the larger one — and why it is a
// separate field rather than one shared number, which is what stopped a project at ten
// rounds when its chat setting said ten.
//
// How much tool text a round may add is not a figure here and never was: a result is
// bounded by the tool service's own byte cap, and a request that outgrows the window is
// folded and retried once rather than priced against an allowance.
//
// MaxToolIterations is the ceiling both round fields are repaired against, and it is a
// bound rather than a default because a long autonomous run is a choice — and because each
// round is a request the user pays for in time and tokens.
const (
	DefaultToolIterations       = 24
	DefaultCodingToolIterations = 60
	MaxToolIterations           = 100
)

// Default returns the shipped configuration.
func Default() Settings {
	return Settings{
		Gateway:        DefaultGateway(),
		Language:       LangEnglish,
		Location:       DefaultLocation,
		Theme:          "dark",
		Backends:       llm.DefaultBackendConfigs(),
		ModelOverrides: map[string]llm.ModelOverride{},
		Runtime: RuntimeSettings{
			Distribution: DistLlamaCPP,
			Accelerator:  AccelCPU,
			ReadySeconds: DefaultReadySeconds,
			Models:       map[string]ManagedModel{},
		},
		Search: SearchSettings{
			ProviderOrder:        []string{"brave", "duckduckgo"},
			Country:              "DE",
			SearchLang:           "de",
			ResultCount:          8,
			ExtraSnippets:        true,
			CacheMinutes:         60,
			UseLLMContext:        true,
			LLMContextTokens:     8192, // Brave's own default; range 1024-32768
			ScrapeRespectRobots:  true,
			ScrapeMaxBytes:       5 << 20,
			ScrapeTimeoutSeconds: 20,
			ScrapeCacheHours:     168,
		},
		Compact: CompactSettings{
			Enabled: true,
			// The mid-turn check ships off because it spends a request inside an
			// answer the user is waiting for, and only a chat that is already folding
			// at its threshold benefits from it.
			MidTurnCheck:    false,
			Threshold:       0.80,
			KeepRecentTurns: 6,
			// 0 derives the size bound from each model's window; see KeepRecentTokens.
			KeepRecentTokens:   0,
			ReserveForResponse: 1024,
			SummaryTemperature: 0.2,
			MaxSummaryTokens:   1200,
		},
		Digest: DigestSettings{
			// The model ships unset, so nothing is condensed until someone picks one:
			// this feature costs a request per oversized result and must be opted into.
			Threshold: DefaultDigestThreshold,
			MaxTokens: DefaultDigestMaxTokens,
		},
		Sampler: SamplerSettings{
			Temperature: 0.7,
			TopP:        0.9,
			MaxTokens:   0,
			NumCtx:      0,
		},
		AutoApprove: AutoApproveSettings{
			// Both off. See the field comment: an install that changes files silently
			// before anybody asked for that is the wrong first impression.
			Files:    false,
			Commands: false,
		},
		Updates: UpdateSettings{
			// On, once a day, and nothing checked yet: see UpdateSettings.
			CheckDaily: true,
		},
		Peer:                DefaultPeerSettings(),
		DefaultSystemPrompt: PromptBody(PresetResearch, LangEnglish),
		PromptPresets:       DefaultPresets(LangEnglish), // Both modes name a prompt from the list above, so everything a conversation can start
		// on is one of the named prompts the settings view shows.
		ChatPromptPreset:     PresetResearch,
		CodingPromptPreset:   PresetCodingAgent,
		AutoTitle:            true,
		ToolIterations:       DefaultToolIterations,
		CodingToolIterations: DefaultCodingToolIterations,
		NativeTools:          true,
		// Image generation ships switched off. It is a second server the user has
		// to be running — a WebUI is a several-gigabyte install of its own — so
		// offering an address and probing it would report a failure for a feature
		// nobody asked for yet, which is the same reason the hosted chat backends
		// ship disabled.
		Images: ImageSettings{
			BaseURL:              DefaultImageBaseURL,
			UpscaleDefaultMethod: images.MethodLanczos,
			UpscaleSharpen:       DefaultUpscaleSharpen,
			ESRGANModel:          images.ESRGANDefaultModel,
			NIMModel:             images.NIMModelSchnell,
		},
	}
}

// Enlarging defaults. The sharpen amount is deliberately small: it recovers the
// perceived crispness Lanczos gives up without the halos a larger amount produces.
const (
	DefaultUpscaleSharpen = 0.25
	MaxUpscaleSharpen     = 1.0
	MinESRGANTile         = 64
	MaxESRGANTile         = 4096
)

// Built-in preset identifiers. They are stable because a chat stores the one it
// was created with, and because the frontend translates a built-in's name by
// looking up "preset.<id>" — the Name field is only the fallback for a preset
// whose id has no translation yet.
const (
	PresetResearch   = "research"
	PresetSmallLocal = "small-local"
	PresetAssistant  = "assistant"
	PresetCoding     = "coding"
	// PresetCodingAgent is the prompt a *project* is created with: the same
	// engineering discipline, plus the tool discipline and the project-guidance rule a
	// chat that can read the user's folder needs. It is a separate id from PresetCoding
	// so an installation that edits one does not silently retype the other.
	PresetCodingAgent = "coding-agent"
	// PresetRepair is the prompt a repair session starts with: diagnose the machine
	// with commands, keep the user in the loop, and use administrator rights only when
	// the fix needs them.
	PresetRepair = "repair"
	PresetBlank  = "blank"
	// PresetCustom is not shipped. normalise creates it to keep an edited default prompt under
	// a name, because the mode selectors pick prompts by name; the settings view translates
	// that name through preset.custom.
	PresetCustom = "custom"
)

// DefaultPresets are the system prompts available out of the box, written in
// one UI language. The research prompt that shipped first stays first and stays
// the default; the small-model preset sits next to it because a local setup
// often starts on a small model. The names are the untranslated fallback — the
// settings view looks up "preset.<id>" first — so they do not follow lang.
func DefaultPresets(lang string) []PromptPreset {
	return []PromptPreset{
		{ID: PresetResearch, Name: "Research (default)", Prompt: PromptBody(PresetResearch, lang), Built: true},
		{ID: PresetSmallLocal, Name: "Small local models", Prompt: PromptBody(PresetSmallLocal, lang), Built: true},
		{ID: PresetAssistant, Name: "Neutral assistant", Prompt: PromptBody(PresetAssistant, lang), Built: true},
		{ID: PresetCoding, Name: "Code & engineering", Prompt: PromptBody(PresetCoding, lang), Built: true},
		// The project prompt sits beside the conversational coding one rather than
		// replacing it: one is for asking about code, the other for working in a folder,
		// and a user who edits one should not have to retype it in the other.
		{ID: PresetCodingAgent, Name: "Coding agent (project)", Prompt: PromptBody(PresetCodingAgent, lang), Built: true},
		// The repair prompt is for fixing this computer rather than a folder of code.
		{ID: PresetRepair, Name: "Repair / Modify (system)", Prompt: PromptBody(PresetRepair, lang), Built: true},
		{ID: PresetBlank, Name: "Empty", Prompt: PromptBody(PresetBlank, lang), Built: true},
	}
}

// Load reads the settings blob and folds the secrets back in from the secret
// store: the Brave key and each backend's API key, which the blob deliberately
// does not carry. Without this the keys a user typed in Settings would be gone on
// the next start. Load only reads the secret store; a missing key is not an error,
// so a first run with nothing stored still loads cleanly.
func Load(st *store.Store, ss *secret.Store) (Settings, error) {
	s := Default()
	found, err := st.GetSetting(settingsKey, &s)
	if err != nil {
		return s, err
	}
	if !found {
		return s, nil
	}
	if ss != nil {
		// The Brave key is a search-provider secret stored under its plain name;
		// each backend key is qualified with its backend id.
		if v, ok := ss.Get("brave"); ok {
			s.Search.BraveAPIKey = v
		}
		for i := range s.Backends {
			if v, ok := ss.Get(llm.BackendAPIKeyName(s.Backends[i].ID)); ok {
				s.Backends[i].APIKey = v
			}
		}
		// The image server's credential is a secret like the others, so it is read
		// back here rather than from the blob.
		if v, ok := ss.Get(ImageAPIKeyName); ok {
			s.Images.APIKey = v
		}
	}
	s.normalise()
	return s, nil
}

// Clone returns settings that share nothing with the receiver: every map and every
// slice is copied, and so is every slice inside one. A value that crosses a lock is
// therefore private, which is what lets it be marshalled, iterated or turned into a
// registry while another goroutine writes the live settings.
//
// A plain struct copy is not enough, and the difference is not academic. Each setter
// holds the settings lock, writes one entry of one map, and releases it *before*
// persisting — and persisting marshals the whole value. A caller that had copied the
// struct had copied the map header, so `json.Marshal` walked the live map on its own
// goroutine while the next setter wrote it. Measured with `-race` on a model save
// crossing a managed server's state callback: three pairs at once, on
// `Runtime.Models`, on the `Backends` slice the callback writes, and on the registry
// built from the same map (settings_snapshot_test.go in the root package).
//
// A field added here that holds a map, a slice or a pointer needs a line below it, and
// TestCloneSharesNothingWithTheOriginal fails when it does not.
func (s Settings) Clone() Settings {
	out := s
	out.Backends = cloneSlice(s.Backends)
	out.PromptPresets = cloneSlice(s.PromptPresets)
	out.HiddenModels = cloneSlice(s.HiddenModels)
	out.ImageProfiles = cloneSlice(s.ImageProfiles)
	out.Peer.Shared = cloneSlice(s.Peer.Shared)
	out.Peer.Guests = cloneSlice(s.Peer.Guests)
	out.Search.ProviderOrder = cloneSlice(s.Search.ProviderOrder)
	out.Runtime.ModelDirs = cloneSlice(s.Runtime.ModelDirs)
	if s.ModelOverrides != nil {
		out.ModelOverrides = make(map[string]llm.ModelOverride, len(s.ModelOverrides))
		for key, ov := range s.ModelOverrides {
			// The override carries the capabilities the user set, so the element is
			// copied too: two callers sharing one entry's slice is the same bug one
			// level down, and it is why the test above walks into map values.
			ov.Capabilities = cloneSlice(ov.Capabilities)
			out.ModelOverrides[key] = ov
		}
	}
	if s.Runtime.Models != nil {
		out.Runtime.Models = make(map[string]ManagedModel, len(s.Runtime.Models))
		for id, mm := range s.Runtime.Models {
			// The MLX section is a pointer, so the element copy above would leave
			// two settings values sharing one MLXOptions. Copy it as well.
			if mm.MLX != nil {
				mlx := *mm.MLX
				mm.MLX = &mlx
			}
			// The per-file expert choices are the entry's other map: a snapshot that
			// shared it would be written by a picker start while another goroutine
			// marshals the settings.
			if mm.Experts != nil {
				experts := make(map[string]ExpertChoice, len(mm.Experts))
				for path, choice := range mm.Experts {
					experts[path] = choice
				}
				mm.Experts = experts
			}
			// The MTP counts are the entry's third map, and the same rule applies: a
			// value-type map that the clone shares is written underneath the marshaller.
			if mm.MTP != nil {
				mtp := make(map[string]int, len(mm.MTP))
				for path, drafts := range mm.MTP {
					mtp[path] = drafts
				}
				mm.MTP = mtp
			}
			// And the fourth: the confidence floor that goes with the count.
			if mm.MTPConfidence != nil {
				floors := make(map[string]float64, len(mm.MTPConfidence))
				for path, floor := range mm.MTPConfidence {
					floors[path] = floor
				}
				mm.MTPConfidence = floors
			}
			// And the fifth: the DFlash draft counts, keyed per file like MTP.
			if mm.DFlash != nil {
				dflash := make(map[string]int, len(mm.DFlash))
				for path, drafts := range mm.DFlash {
					dflash[path] = drafts
				}
				mm.DFlash = dflash
			}
			// And the sixth: the build family pinned to a file. A shared map would be
			// written by a picker while another goroutine marshals the settings, the
			// same race the five above exist to avoid.
			if mm.Runtime != nil {
				runtimes := make(map[string]string, len(mm.Runtime))
				for path, family := range mm.Runtime {
					runtimes[path] = family
				}
				mm.Runtime = runtimes
			}
			out.Runtime.Models[id] = mm
		}
	}
	return out
}

// cloneSlice copies a slice, keeping a nil one nil rather than turning it into an empty
// one: the settings blob is JSON, where the two are `null` and `[]`, and a field whose
// shape changed because it was cloned would be a strange diff in a stored file.
func cloneSlice[T any](in []T) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	copy(out, in)
	return out
}

// Save writes the settings blob. Secrets are not part of it — SaveSettings
// commits the keys to the secret store and hands this a sanitised copy — so the
// blob only ever carries the non-secret shape of the configuration.
func (s Settings) Save(st *store.Store) error {
	return st.PutSetting(settingsKey, s)
}

// normalise repairs values that would otherwise break the app, e.g. a settings
// file from an older version or a hand-edited config with an empty backend list.
func (s *Settings) normalise() {
	s.Gateway = NormaliseGateway(s.Gateway)
	switch s.Language {
	case LangEnglish, LangGerman, LangChinese:
	default:
		s.Language = LangEnglish
	}
	if s.Location == "" {
		s.Location = DefaultLocation
	}
	if s.Updates.LastCheckUnix < 0 {
		// A clock that jumped, or a hand-edited blob. Zero is "never checked", which
		// a negative number would otherwise defer by decades.
		s.Updates.LastCheckUnix = 0
	}
	if len(s.Backends) == 0 {
		s.Backends = llm.DefaultBackendConfigs()
	}
	if strings.TrimSpace(s.Images.BaseURL) == "" {
		s.Images.BaseURL = DefaultImageBaseURL
	}
	normalisePeer(&s.Peer)
	// A crawled or hand-edited blob can carry a size or a step count no local
	// machine should be asked for; clamping here means the request builder never
	// has to trust the stored number.
	NormaliseImageClamps(&s.Images)
	// Each profile goes through the same clamp, because applying one writes these
	// numbers into the live fields: a profile that kept a 20000-pixel size would
	// re-arm the request the clamp above exists to prevent, once per pick. An
	// unnamed profile is dropped — the panel addresses one by its name, so nothing
	// could ever select it — and so is a repeated name, which would leave an
	// "update this profile" click with two candidates. The credential is cleared
	// for the reason it is never stored: profiles are configurations.
	profiles := make([]ImageProfile, 0, len(s.ImageProfiles))
	seenProfiles := map[string]bool{}
	for _, p := range s.ImageProfiles {
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" || seenProfiles[p.Name] {
			continue
		}
		seenProfiles[p.Name] = true
		NormaliseImageClamps(&p.Settings)
		p.Settings.APIKey = ""
		profiles = append(profiles, p)
	}
	if len(profiles) == 0 {
		profiles = nil
	}
	s.ImageProfiles = profiles
	// Ensure the shipped backends always exist, even if the user removed them
	// from an older settings blob. This is also how a backend shipped in a later
	// release — DeepSeek, then Mistral, then NVIDIA, then Groq — reaches an installation
	// that predates it.
	seen := map[string]bool{}
	for _, b := range s.Backends {
		seen[b.ID] = true
	}
	for _, def := range llm.DefaultBackendConfigs() {
		if !seen[def.ID] {
			s.Backends = append(s.Backends, def)
		}
	}
	for i := range s.Backends {
		if s.Backends[i].BaseURL == "" {
			switch s.Backends[i].Kind {
			case "lmstudio":
				s.Backends[i].BaseURL = "http://127.0.0.1:1234"
			case "ollama":
				s.Backends[i].BaseURL = "http://127.0.0.1:11434"
			case "deepseek":
				// Restored here as well as in the provider, so the settings field
				// shows the address the app would actually use.
				s.Backends[i].BaseURL = llm.DeepSeekDefaultBaseURL
			case "mistral":
				// Same reason. The /v1 prefix is part of the address, and the
				// provider completes it for a base URL saved without it.
				s.Backends[i].BaseURL = llm.MistralDefaultBaseURL
			case "nvidia":
				// Same reason again: /v1 is part of the vendor's address, and a
				// self-hosted NIM container on another port is the user's edit to
				// this field rather than a different kind.
				s.Backends[i].BaseURL = llm.NvidiaDefaultBaseURL
			case "groq":
				// Same reason once more, and this vendor's path is the longest of
				// them: the API lives under /openai/v1, so an empty field has to
				// show the whole address rather than a host.
				s.Backends[i].BaseURL = llm.GroqDefaultBaseURL
			case "llamacpp":
				// Same reason as DeepSeek: 9931 is llama-server's documented
				// default, and an empty field would otherwise hide it.
				s.Backends[i].BaseURL = llm.LlamaCppDefaultBaseURL
			case "mlx":
				// And 8080 is mlx_lm.server's. A managed start replaces this with
				// the port it really landed on.
				s.Backends[i].BaseURL = llm.MLXDefaultBaseURL
			}
		}
		if s.Backends[i].Name == "" {
			s.Backends[i].Name = s.Backends[i].ID
		}
	}
	if s.ModelOverrides == nil {
		s.ModelOverrides = map[string]llm.ModelOverride{}
	}
	// The blacklist is a set, and the picker counts it: a duplicate or a blank
	// key would make that count disagree with what is actually hidden.
	if len(s.HiddenModels) > 0 {
		kept := make([]string, 0, len(s.HiddenModels))
		seenHidden := map[string]bool{}
		for _, key := range s.HiddenModels {
			key = strings.TrimSpace(key)
			if key == "" || seenHidden[key] {
				continue
			}
			seenHidden[key] = true
			kept = append(kept, key)
		}
		if len(kept) == 0 {
			kept = nil
		}
		s.HiddenModels = kept
	}
	if !IsDistribution(s.Runtime.Distribution) {
		// An empty field is what every installation that predates this setting
		// carries, and it has to mean upstream rather than something else.
		s.Runtime.Distribution = DistLlamaCPP
	}
	s.Runtime.MLX.ServerPath = strings.TrimSpace(s.Runtime.MLX.ServerPath)
	s.Runtime.MLX.Version = strings.TrimSpace(s.Runtime.MLX.Version)
	if !IsAccelerator(s.Runtime.Accelerator) {
		// Anything unrecognised falls back to the build that needs no GPU
		// toolkit: shipping a stored value straight into a download URL would
		// make the installer ask for an archive that may not exist.
		s.Runtime.Accelerator = AccelCPU
	}
	if s.Runtime.ReadySeconds <= 0 {
		s.Runtime.ReadySeconds = DefaultReadySeconds
	}
	if s.Runtime.ReadySeconds < 15 {
		s.Runtime.ReadySeconds = 15
	}
	if s.Runtime.ReadySeconds > 1800 {
		s.Runtime.ReadySeconds = 1800
	}
	// A named folder is kept even when it is not there right now: a drive that is
	// not mounted during one session is still the folder the user means, and
	// clearing it would quietly undo their choice.
	s.Runtime.ModelDir = strings.TrimSpace(s.Runtime.ModelDir)
	s.Runtime.EngramDir = strings.TrimSpace(s.Runtime.EngramDir)
	s.Runtime.ModelDirs = NormaliseModelDirs(s.Runtime.ModelDirs, s.Runtime.ModelDir)
	if s.Runtime.Models == nil {
		s.Runtime.Models = map[string]ManagedModel{}
	}
	for id, mm := range s.Runtime.Models {
		// A window below the minimum is not a smaller budget, it is a model that
		// cannot hold a conversation; 0 keeps its own meaning of "let the server
		// choose", which is a valid choice rather than a missing one.
		if mm.CtxSize != 0 && mm.CtxSize < MinCtxSize {
			mm.CtxSize = MinCtxSize
		}
		mm.FlashAttention = normaliseFlashAttention(mm.FlashAttention)
		mm.CacheTypeK = normaliseCacheType(mm.CacheTypeK)
		mm.CacheTypeV = normaliseCacheType(mm.CacheTypeV)
		mm.Offload = normaliseOffload(mm.Offload)
		mm.FitTargetMiB = normaliseFitTarget(mm.FitTargetMiB)
		normaliseExpertChoices(&mm)
		mm.MTP = normaliseDraftChoices(mm.MTP, MaxMTPDrafts)
		mm.DFlash = normaliseDraftChoices(mm.DFlash, MaxDFlashDrafts)
		normaliseRuntimeChoices(&mm)
		normaliseMTPConfidence(&mm)
		mm.MLX = NormaliseMLX(mm.MLX)
		s.Runtime.Models[id] = mm
	}
	s.Search.ProviderOrder = normaliseSearchProviders(s.Search.ProviderOrder)
	if s.Search.ResultCount <= 0 {
		s.Search.ResultCount = 8
	}
	if s.Search.CacheMinutes <= 0 {
		s.Search.CacheMinutes = 60
	}
	// Ranges come from the Brave LLM-context reference; values outside them are
	// rejected by the API, so they are clamped rather than sent and failed.
	if s.Search.LLMContextTokens <= 0 {
		s.Search.LLMContextTokens = 8192
	}
	if s.Search.LLMContextTokens < 1024 {
		s.Search.LLMContextTokens = 1024
	}
	if s.Search.LLMContextTokens > 32768 {
		s.Search.LLMContextTokens = 32768
	}
	if s.Search.ScrapeMaxBytes <= 0 {
		s.Search.ScrapeMaxBytes = 5 << 20
	}
	if s.Search.ScrapeTimeoutSeconds <= 0 {
		s.Search.ScrapeTimeoutSeconds = 20
	}
	if s.Search.ScrapeCacheHours <= 0 {
		s.Search.ScrapeCacheHours = 168
	}
	if s.Compact.Threshold <= 0 || s.Compact.Threshold >= 1 {
		s.Compact.Threshold = 0.80
	}
	if s.Compact.KeepRecentTurns < 0 {
		s.Compact.KeepRecentTurns = 6
	}
	if s.Compact.KeepRecentTokens < 0 {
		s.Compact.KeepRecentTokens = 0
	}
	if s.Compact.ReserveForResponse <= 0 {
		s.Compact.ReserveForResponse = 1024
	}
	if s.Compact.MaxSummaryTokens <= 0 {
		s.Compact.MaxSummaryTokens = 1200
	}
	// A half-filled summary model — a backend without a model, or the reverse —
	// would look configured and then fail every compaction, so it counts as
	// unset and the chat's own model is used, as before.
	if s.Compact.SummaryModel.Backend == "" || s.Compact.SummaryModel.Model == "" {
		s.Compact.SummaryModel = llm.Ref{}
	}
	// A half-filled digest model is unset for the same reason, and the threshold is
	// kept in the range where the feature can pay for itself: below a few hundred
	// tokens the second request is all cost, and above the room a request has it could
	// never fire.
	if s.Digest.Model.Backend == "" || s.Digest.Model.Model == "" {
		s.Digest.Model = llm.Ref{}
	}
	// A half-filled default model is unset for the same reason, and here the empty
	// value is a real answer — "pick whatever is available" — so keeping half of a
	// pair would leave a new chat asking for a model no backend can resolve.
	if s.DefaultModel.Backend == "" || s.DefaultModel.Model == "" {
		s.DefaultModel = llm.Ref{}
	}
	if s.Digest.Threshold <= 0 {
		s.Digest.Threshold = DefaultDigestThreshold
	}
	if s.Digest.Threshold > 100000 {
		s.Digest.Threshold = 100000
	}
	// Stored resolved, so the next read and the picker show the cap that is really
	// used — including the reading where the threshold holds it down.
	s.Digest.MaxTokens = s.Digest.DigestMaxTokens()
	if s.Sampler.Temperature <= 0 {
		s.Sampler.Temperature = 0.7
	}
	if s.Sampler.TopP <= 0 {
		s.Sampler.TopP = 0.9
	}
	// A zero is "nobody chose yet" and takes the default; a number above the ceiling is
	// clamped rather than rejected, the same way every other bounded field is repaired —
	// a hand-edited blob should still open. The stored value is what the user chose, so a
	// settings row carrying the old default of 6 keeps it: guessing that 6 meant "not
	// chosen" would silently override the person who deliberately picked it.
	if s.ToolIterations <= 0 {
		s.ToolIterations = DefaultToolIterations
	}
	if s.ToolIterations > MaxToolIterations {
		s.ToolIterations = MaxToolIterations
	}
	// The project's figure is repaired the same way and against the same ceiling: zero is
	// "nobody chose yet" and takes the coding default, and a hand-edited 5000 is clamped
	// rather than rejected. A row written before this field existed carries none of it, so
	// the default is what every installation upgrading to it gets — including the project
	// that was being cut at its chat's ten rounds.
	if s.CodingToolIterations <= 0 {
		s.CodingToolIterations = DefaultCodingToolIterations
	}
	if s.CodingToolIterations > MaxToolIterations {
		s.CodingToolIterations = MaxToolIterations
	}
	if len(s.PromptPresets) == 0 {
		s.PromptPresets = DefaultPresets(s.Language)
	}
	// A settings blob stores the whole preset list, so a preset shipped in a
	// later version would never reach an existing installation. Append the ones
	// that are missing without touching the others, the same way the shipped
	// backends are re-added above: an edited or removed built-in keeps its edited
	// text, it is only the absence that is repaired.
	{
		have := map[string]bool{}
		for _, p := range s.PromptPresets {
			have[p.ID] = true
		}
		for _, def := range DefaultPresets(s.Language) {
			if !have[def.ID] {
				s.PromptPresets = append(s.PromptPresets, def)
			}
		}
	}
	// Last, so that a preset appended just above is left alone and only the
	// ones already stored are moved to the interface language.
	s.LocalisePrompts()
	// The default prompt used to be edited in a textarea that had no name, and it was the text
	// a new chat started on. Both modes now name a stored prompt, so an edited default is moved
	// into one — the preset that already holds exactly that text if there is one, a
	// PresetCustom otherwise — rather than being dropped. The field itself then goes back to the
	// shipped body, which is what makes the move run once: nothing in the settings view writes
	// this field any more, so finding it edited is an older blob and not a choice made since.
	// A default that is still a shipped body needs no preset; the research one already has a
	// name. The chat selection follows the text only while it is still the unnamed default: a
	// user who has named a prompt since keeps starting there.
	if s.DefaultSystemPrompt != "" && !isShippedPrompt(PresetResearch, s.DefaultSystemPrompt) {
		id := presetWithPrompt(s.PromptPresets, s.DefaultSystemPrompt)
		if id == "" && !hasPromptPreset(s.PromptPresets, PresetCustom) {
			s.PromptPresets = append(s.PromptPresets, PromptPreset{
				ID:     PresetCustom,
				Name:   "Custom prompt",
				Prompt: s.DefaultSystemPrompt,
			})
			id = PresetCustom
		}
		if id != "" && (s.ChatPromptPreset == "" || s.ChatPromptPreset == PresetResearch) {
			s.ChatPromptPreset = id
		}
		s.DefaultSystemPrompt = PromptBody(PresetResearch, s.Language)
	}
	// The mode selections are repaired against the list that was just completed: a stored
	// selection naming a preset this blob does not carry would leave a mode with no prompt at
	// all, and an absent one is the default.
	s.ChatPromptPreset = promptPresetChoice(s.ChatPromptPreset, PresetResearch, s.PromptPresets)
	s.CodingPromptPreset = promptPresetChoice(s.CodingPromptPreset, PresetCodingAgent, s.PromptPresets)
}

// LocalisePrompts moves the built-in system prompts into the language the
// interface is set to. It is the whole of the "the prompts follow the app
// language" rule, and it runs both when settings are loaded and when they are
// saved, so switching the language in the settings view changes the prompt next
// to it instead of waiting for a restart.
//
// Only a prompt that is still byte-identical to a shipped body is replaced. A
// prompt the user edited — and one they added themselves — is left exactly as
// it is: rewriting it would silently throw away their work, and a half-German
// half-English prompt is worse than an untranslated one.
func (s *Settings) LocalisePrompts() {
	for i := range s.PromptPresets {
		p := &s.PromptPresets[i]
		if p.Built && isShippedPrompt(p.ID, p.Prompt) {
			p.Prompt = PromptBody(p.ID, s.Language)
		}
	}
	if s.DefaultSystemPrompt == "" || isShippedPrompt(PresetResearch, s.DefaultSystemPrompt) {
		s.DefaultSystemPrompt = PromptBody(PresetResearch, s.Language)
	}
}

// promptPresetChoice repairs one mode's prompt selection: fallback is the shipped prompt that
// mode uses when nothing is chosen or the chosen preset is gone.
func promptPresetChoice(id, fallback string, presets []PromptPreset) string {
	if id == "" {
		return fallback
	}
	for _, p := range presets {
		if p.ID == id {
			return id
		}
	}
	return fallback
}

// presetWithPrompt is the id of the preset holding exactly this text, or "".
func presetWithPrompt(presets []PromptPreset, prompt string) string {
	for _, p := range presets {
		if p.Prompt == prompt {
			return p.ID
		}
	}
	return ""
}

// hasPromptPreset reports whether the list already carries this id.
func hasPromptPreset(presets []PromptPreset, id string) bool {
	for _, p := range presets {
		if p.ID == id {
			return true
		}
	}
	return false
}

// IsAccelerator reports whether a value names a build family this app knows.
func IsAccelerator(value string) bool {
	for _, a := range Accelerators() {
		if a == value {
			return true
		}
	}
	return false
}

// CurrentPeriod returns the "YYYY-MM" bucket used by the search quota counter.
func CurrentPeriod() string { return time.Now().Format("2006-01") }

// MarshalOverrides encodes a model override for storage.
func MarshalOverrides(o llm.ModelOverride) (string, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return "", fmt.Errorf("encode override: %w", err)
	}
	return string(raw), nil
}
