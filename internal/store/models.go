package store

import "time"

// Message status values. "interrupted" marks a generation the user stopped and
// "cancelled" a tool call that was abandoned; both are kept so the transcript
// stays honest about what happened. "failed" marks a reply the backend stopped
// delivering halfway through, which is a different story from a user pressing
// Stop — the text is kept, but it must not read as a finished answer.
const (
	StatusComplete    = "complete"
	StatusStreaming   = "streaming"
	StatusInterrupted = "interrupted"
	StatusFailed      = "failed"
	StatusCancelled   = "cancelled"
)

// Chat is one conversation.
type Chat struct {
	ID                 string    `json:"id"`
	Title              string    `json:"title"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
	Backend            string    `json:"backend"`
	Model              string    `json:"model"`
	SystemPrompt       string    `json:"systemPrompt"`
	SystemPromptPreset string    `json:"systemPromptPreset"`
	// Mode is what kind of conversation this is: ModeChat, ModeCoding for a
	// project that works in a folder (Workspace), or ModeRepair for fixing this
	// machine with the terminal. It decides which tools exist, so it is a stored
	// field rather than a derivation from the prompt preset — a preset is text the
	// user can edit, copy or delete, and the tool set must not change when
	// somebody retypes a textarea.
	Mode string `json:"mode"`
	// Workspace is the folder a coding chat works in, absolute and symlink-resolved
	// as it was when the project was created. Every path a file tool resolves goes
	// through it (internal/workspace), and an empty one means the chat has no files
	// to read, which is every chat in chat mode and every row written before this
	// column existed.
	Workspace   string  `json:"workspace"`
	Temperature float64 `json:"temperature"`
	TopP        float64 `json:"topP"`
	NumCtx      int     `json:"numCtx"`
	// ThinkingLevel is the reasoning effort selected for this chat, one of the
	// levels the model advertises ("off", "low", "xhigh", ...). Empty means
	// the model's own default, which is also every row written before the
	// column existed.
	ThinkingLevel    string  `json:"thinkingLevel"`
	Archived         bool    `json:"archived"`
	AutoCompact      bool    `json:"autoCompact"`
	CompactThreshold float64 `json:"compactThreshold"`
	KeepRecentTurns  int     `json:"keepRecentTurns"`
	SearchFirst      bool    `json:"searchFirst"`
}

// The modes a chat can be in.
const (
	// ModeChat is the research assistant: search, documents, pictures.
	ModeChat = "chat"
	// ModeCoding is a project: a folder, the file tools, and a prompt written for
	// working in a codebase.
	ModeCoding = "coding"
	// ModeRepair is a session that fixes this computer: the terminal, including
	// administrator rights through sudo, and a prompt written for diagnosing and
	// repairing an operating system.
	ModeRepair = "repair"
)

// IsProject reports whether this chat works in a folder, which is the one question the
// tool set, the prompt and the window all ask. Both halves are needed: a coding chat
// whose folder was never set has nothing to read, and a folder without the coding mode
// is a chat mode that must not see the file tools.
func (c Chat) IsProject() bool {
	return c.Mode == ModeCoding && c.Workspace != ""
}

// IsRepair reports whether this chat runs commands to fix the machine. The workspace
// is the starting folder (the user's home), and without one there is nowhere to run.
func (c Chat) IsRepair() bool {
	return c.Mode == ModeRepair && c.Workspace != ""
}

// NormaliseMode reports the mode a stored value means, so a row written by a newer
// build — or edited by hand — cannot put a chat in a mode no code knows about.
func NormaliseMode(mode string) string {
	switch mode {
	case ModeCoding:
		return ModeCoding
	case ModeRepair:
		return ModeRepair
	}
	return ModeChat
}

// Message is one turn in a chat.
//
// CacheHitTokens is how much of PromptTokens the backend served from its own prompt cache, and
// it is the half of a request a reader cannot infer: two rounds can send the same 200 000 tokens
// and cost an order of magnitude apart (DEEPSEEK.md §5). Zero means the backend reported no such
// number, which is not the same fact as a request that re-used nothing — which is why the window
// shows it only when it is positive.
type Message struct {
	ID               string    `json:"id"`
	ChatID           string    `json:"chatId"`
	Seq              int       `json:"seq"`
	Role             string    `json:"role"`
	Content          string    `json:"content"`
	Reasoning        string    `json:"reasoning"`
	Name             string    `json:"name"`
	ToolCallsJSON    string    `json:"toolCallsJson"`
	ToolCallID       string    `json:"toolCallId"`
	Status           string    `json:"status"`
	CreatedAt        time.Time `json:"createdAt"`
	Backend          string    `json:"backend"`
	Model            string    `json:"model"`
	PromptTokens     int       `json:"promptTokens"`
	CacheHitTokens   int       `json:"cacheHitTokens,omitempty"`
	CompletionTokens int       `json:"completionTokens"`
	TokensPerSecond  float64   `json:"tokensPerSecond"`
	TTFTMs           int64     `json:"ttftMs"`
	GenerationMs     int64     `json:"generationMs"`
	StopReason       string    `json:"stopReason"`
	StatsSource      string    `json:"statsSource"`

	// Attachments are populated when a message is loaded, not stored inline.
	Attachments []Attachment `json:"attachments,omitempty"`
	// ToolCalls are populated when a message is loaded.
	ToolCalls []ToolCallRecord `json:"toolCalls,omitempty"`
	// Sources is what an answer's citations number refer to: every web source the
	// turn consulted, numbered the way the model saw them. It is written once, when
	// the turn ends, because a turn's searches happen while its answer is being
	// written — an answer persisted before its last search would be numbered against
	// a list that is still growing.
	Sources []Source `json:"sources,omitempty"`
}

// Source is one numbered web source a turn consulted, as the model saw it: the
// numbering is the one in the search result it read, which is what makes a `[3]` in
// an answer point at one site rather than at the third hit of every search the turn
// made. Sources without a number are pages that were read directly.
type Source struct {
	Index int    `json:"index"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Attachment is a file the user added to a chat.
type Attachment struct {
	ID            string    `json:"id"`
	ChatID        string    `json:"chatId"`
	MessageID     string    `json:"messageId"`
	Kind          string    `json:"kind"`
	Filename      string    `json:"filename"`
	Mime          string    `json:"mime"`
	SizeBytes     int64     `json:"sizeBytes"`
	SHA256        string    `json:"sha256"`
	Pages         int       `json:"pages"`
	TokenEstimate int       `json:"tokenEstimate"`
	Placement     string    `json:"placement"`
	DocumentID    string    `json:"documentId"`
	Warning       string    `json:"warning,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	// SavedPath is where this attachment was exported to, empty when it was never saved to
	// a file. It is a fact about the *copy* rather than about the attachment: the picture
	// itself lives in the document either way, so an empty path means "the only copy is the
	// one in this database" and nothing more. That is what the pictures panel reads it for.
	SavedPath string `json:"savedPath,omitempty"`
	// ProjectPath is where a drawn picture's file sits inside the project folder it was
	// drawn in, as a path relative to that folder's root — empty for a picture drawn
	// outside a project and for one whose file could not be written. It is the copy this
	// app made itself, not one the user chose, which is why it is a field of its own rather
	// than a SavedPath: the card shows it so the file can be found without reading the tool
	// result, and a Save as elsewhere does not erase it.
	ProjectPath string `json:"projectPath,omitempty"`

	// Generation is the recipe a picture this app drew was made with, so it can be
	// drawn again. It is nil for a file the user attached: a photograph has no
	// prompt, and offering to redraw one would be offering to draw something
	// unrelated to it.
	Generation *GenerationRecipe `json:"generation,omitempty"`
	// Derivation records that this picture was enlarged from another attachment. It is
	// not a generation recipe: an upscaled copy has no prompt of its own, and giving it
	// one would make Redraw offer to invent a different picture. Keeping the two apart
	// is what lets an upscaled photo say where it came from without pretending it was
	// drawn.
	Derivation *Derivation `json:"derivation,omitempty"`
}

// Derivation is how a derived picture was made: which attachment it came from, by
// which method, and at what scale.
//
// It is stored rather than inferred so the card can answer "what is this, and why is
// it larger?" after a restart, and so two enlargements of one picture can be told
// apart. The source id is the attachment, not a filename: names are made unique per
// chat and a file may have been renamed since.
type Derivation struct {
	SourceAttachmentID string `json:"sourceAttachmentId"`
	SourceWidth        int    `json:"sourceWidth,omitempty"`
	SourceHeight       int    `json:"sourceHeight,omitempty"`
	// Method is "lanczos" or "esrgan".
	Method string `json:"method"`
	// Model is the Real-ESRGAN weights, empty for a resample.
	Model string `json:"model,omitempty"`
	// Scale is the enlargement per side, recorded from the pixels rather than from the
	// request so a capped target reports what really happened.
	Scale      float64 `json:"scale,omitempty"`
	Sharpen    float64 `json:"sharpen,omitempty"`
	DurationMs int64   `json:"durationMs,omitempty"`
}

// GenerationRecipe is what one text-to-image generation was made with, recorded so the
// picture can be drawn again from its own fields rather than from a prose description
// of them.
//
// It stores what the server *actually used*, not what was asked for, wherever the two
// differ. A request that left the seed open was given one by the server, and only that
// number reproduces the picture — the asked-for value was "none". A size or a step count
// the server filled in from its own settings stays 0 here, exactly as it does on the way
// in, so a redraw leaves that choice open again instead of freezing a number the user
// never picked.
//
// Seed 0 means the server reported none. Zero is not a usable seed in practice, which is
// why images.Result spells "not reported" the same way, and why a redraw of such a
// picture lets the server choose again.
type GenerationRecipe struct {
	// Prompt is the words the picture was drawn from. For a caption-trained model that is
	// the caption rather than the request, which is why a redraw replays it instead of
	// asking for a new one.
	Prompt string `json:"prompt"`
	// SourcePrompt is what the user asked for when a caption was drawn from instead of it,
	// empty when the two are the same. A picture has two true descriptions — the request,
	// and the words the model was really given — and recording only one of them makes
	// either the card or the redraw lie.
	SourcePrompt string `json:"sourcePrompt,omitempty"`
	// CaptionModel is the model that wrote the caption, empty when none did. Without it a
	// card cannot answer "why does this look nothing like my prompt?", which is the
	// question a caption is most often the answer to.
	CaptionModel   string `json:"captionModel,omitempty"`
	NegativePrompt string `json:"negativePrompt,omitempty"`
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	Steps          int    `json:"steps,omitempty"`
	Sampler        string `json:"sampler,omitempty"`
	// CfgScale is the guidance scale the picture was drawn at, zero when nobody chose
	// one. It belongs in the recipe for the same reason the size does: it is part of
	// what makes a picture reproducible, and two pictures of one prompt that look
	// different are most often a different scale. It lives in the recipe's own JSON, so
	// an older row simply has no such key.
	CfgScale float64 `json:"cfgScale,omitempty"`
	Seed     int64   `json:"seed,omitempty"`
	// Model is the checkpoint the server reported using, falling back to the one that
	// was requested. Empty is "whatever is loaded", which is what a redraw asks for
	// again rather than naming a checkpoint the server may no longer have.
	Model string `json:"model,omitempty"`
	// Hires says a second sampling pass ran, and the two numbers are what it ran with.
	// They live beside the base Width and Height rather than replacing them, because a
	// redraw has to ask for the same base and the same enlargement — recording only the
	// output size would draw a picture that is already large and then enlarge it again.
	Hires        bool    `json:"hires,omitempty"`
	HiresScale   float64 `json:"hiresScale,omitempty"`
	HiresDenoise float64 `json:"hiresDenoise,omitempty"`
	// DurationMs is how long the draw took, when the caller measured it. It is recorded so
	// the picture's card can show what it cost — both passes included, which is the best
	// predictor a redraw has — and a recipe from before this field simply carries zero.
	DurationMs int64 `json:"durationMs,omitempty"`
}

// Attachment placement modes.
const (
	PlacementInline  = "inline"
	PlacementIndexed = "indexed"
)

// Document is extracted text from an attachment or a scraped page.
type Document struct {
	ID           string    `json:"id"`
	AttachmentID string    `json:"attachmentId"`
	ChatID       string    `json:"chatId"`
	Title        string    `json:"title"`
	Text         string    `json:"text"`
	TokenCount   int       `json:"tokenCount"`
	PageCount    int       `json:"pageCount"`
	SHA256       string    `json:"sha256"`
	SourceURL    string    `json:"sourceUrl"`
	CreatedAt    time.Time `json:"createdAt"`
}

// Chunk is one indexed slice of a document.
type Chunk struct {
	ID         int64  `json:"id"`
	DocumentID string `json:"documentId"`
	ChatID     string `json:"chatId"`
	Ordinal    int    `json:"ordinal"`
	Heading    string `json:"heading"`
	Page       int    `json:"page"`
	Text       string `json:"text"`
	Tokens     int    `json:"tokens"`
}

// ChunkHit is a search result.
type ChunkHit struct {
	Chunk    Chunk   `json:"chunk"`
	Document string  `json:"documentTitle"`
	Score    float64 `json:"score"`
}

// Compaction records a summarisation event. Original messages are never
// removed, so a compaction is a reading instruction over history, not a
// replacement of it.
type Compaction struct {
	ID           string    `json:"id"`
	ChatID       string    `json:"chatId"`
	Trigger      string    `json:"trigger"` // auto | manual | too_large
	FromSeq      int       `json:"fromSeq"`
	ToSeq        int       `json:"toSeq"`
	Summary      string    `json:"summary"`
	Focus        string    `json:"focus"`
	TokensBefore int       `json:"tokensBefore"`
	TokensAfter  int       `json:"tokensAfter"`
	Model        string    `json:"model"`
	Backend      string    `json:"backend"`
	CreatedAt    time.Time `json:"createdAt"`
}

// Tool call status values.
const (
	ToolPending   = "pending"
	ToolOK        = "ok"
	ToolError     = "error"
	ToolCancelled = "cancelled"
	// ToolDenied is the user refusing a change a tool asked to make. It is its own status
	// rather than an error because it is not one: nothing failed, the app worked, and the
	// person decided. A card that showed "Error" for a decision the user just made would
	// read as the app breaking at the moment they took control of it.
	ToolDenied = "denied"
)

// ToolCallRecord is the persisted outcome of one tool invocation.
type ToolCallRecord struct {
	ID         string `json:"id"`
	MessageID  string `json:"messageId"`
	ChatID     string `json:"chatId"`
	Name       string `json:"name"`
	ArgsJSON   string `json:"argsJson"`
	ResultJSON string `json:"resultJson"`
	Status     string `json:"status"`
	DurationMs int64  `json:"durationMs"`
	Error      string `json:"error"`
	// SourceTokens is the size of what the tool returned; ContextTokens is the size
	// of the text the model was given instead. They differ when a second model
	// condensed the result, and Condensed says so — a number the user cannot
	// attribute is worse than no number.
	//
	// Withheld is historical: it recorded a result the app deliberately did not
	// deliver because the request had no room left for it, which is the ration the
	// chat no longer applies (COMPACT.md §17.6). Nothing writes it any more; rows
	// recorded before that were kept as they were, because their ContextTokens is
	// the exhausted notice's size rather than a size of the result and the card must
	// not print it as one.
	//
	// They are 0 on a record written before migration 8, and on a call that failed,
	// which is the honest reading of a row that never measured anything: a card
	// shows nothing rather than a zero.
	SourceTokens  int       `json:"sourceTokens"`
	ContextTokens int       `json:"contextTokens"`
	Condensed     bool      `json:"condensed"`
	Withheld      bool      `json:"withheld"`
	CreatedAt     time.Time `json:"createdAt"`
}

// FileSnapshot is what one file looked like before this chat first changed it, and what the
// app last wrote to it.
//
// It is the undo record for a coding project. The tool call's arguments say what was written;
// only this says what was there instead, which is the half a revert needs.
//
// BeforeText is the file's whole contents as they stood, and Existed says whether the file was
// there at all — a created file is restored by removing it, which BeforeText alone cannot
// express (an empty file and no file look the same in a string). AfterSHA is the digest of the
// last text the app wrote: a revert compares it with the file on disk so that an edit made in
// the user's own editor in the meantime is a refusal rather than a casualty.
//
// The text is not marshalled to the window: the panel shows a diff of it, built in Go, and a
// chat with fifty changed files would otherwise carry every one of them through the bridge.
type FileSnapshot struct {
	ChatID     string `json:"chatId"`
	Path       string `json:"path"`
	BeforeText string `json:"-"`
	Existed    bool   `json:"existed"`
	AfterSHA   string `json:"afterSha"`
	Revisions  int    `json:"revisions"`
	// RevertedAt is when the user put the file back, or the zero value for a change that
	// still stands. It is a marker rather than a deletion because the model's own history
	// still claims what the file contains: a reverted row is one the panel leaves out and
	// the next turn tells the model about, and then it is deleted.
	RevertedAt time.Time `json:"revertedAt"`
	// NotedSHA is the digest of an outside version of the file that a turn has already told
	// the model about, empty when it has not. It is what makes "this file changed behind
	// your back" a note rather than a permanent block: the same outside text is announced
	// once, and a version edited again gets its own note. A write resets it, because from
	// then on the file holds the model's own text again.
	NotedSHA  string    `json:"notedSha,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SearchCacheEntry caches a search provider response.
type SearchCacheEntry struct {
	QueryHash    string    `json:"queryHash"`
	Provider     string    `json:"provider"`
	Query        string    `json:"query"`
	ResponseJSON string    `json:"responseJson"`
	CreatedAt    time.Time `json:"createdAt"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// ScrapeCacheEntry caches extracted page content.
type ScrapeCacheEntry struct {
	URLHash   string    `json:"urlHash"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	ContentMD string    `json:"contentMd"`
	Tokens    int       `json:"tokens"`
	FetchedAt time.Time `json:"fetchedAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// DigestCacheEntry is a tool result already condensed by a model.
//
// Key is derived from the model, the prompt that asked for the condensation and a
// hash of the content, so the same page read twice — in this chat or another — costs
// one request. The content is not stored: scrape_cache already holds the page, and a
// second copy of the thing the condensation exists to shrink would defeat the point.
type DigestCacheEntry struct {
	Key          string    `json:"key"`
	Model        string    `json:"model"`
	SourceTokens int       `json:"sourceTokens"`
	Summary      string    `json:"summary"`
	DigestTokens int       `json:"digestTokens"`
	CreatedAt    time.Time `json:"createdAt"`
	ExpiresAt    time.Time `json:"expiresAt"`
}
