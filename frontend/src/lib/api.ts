import * as WailsApp from '../../wailsjs/go/main/App'
import { EventsOn } from '../../wailsjs/runtime/runtime'
import * as Gen from '../../wailsjs/go/models'
// Type-only, and i18n.ts imports nothing itself, so this cannot make a cycle.
import type { Lang } from './i18n'

/**
 * Wails generates a class per Go struct, and gives every class that contains a
 * nested struct a `convertValues` helper method. That makes the generated types
 * awkward to use in the UI: a spread such as `{ ...state.chatState }` or a
 * hand-built budget object would have to fabricate that method.
 *
 * The UI therefore works with plain structural twins. Stripping the helper
 * recursively keeps every field — including nested structs and arrays — usable
 * as a literal, while generated values stay assignable to the twins, because a
 * class instance is allowed to carry extra members.
 */
type Plain<T> = 0 extends 1 & T
  ? T
  : T extends readonly unknown[]
    ? { [K in keyof T]: Plain<T[K]> }
    : T extends object
      ? { [K in keyof T as K extends 'convertValues' ? never : K]: Plain<T[K]> }
      : T

export namespace chat {
  export type ContextSegment = Plain<Gen.chat.ContextSegment>
  export type ContextBudget = Plain<Gen.chat.ContextBudget>
  /**
   * One message waiting behind a chat's running turn. The app owns the order — oldest first —
   * and `id` is what deleting it names.
   */
  export type QueuedTurn = Plain<Gen.chat.QueuedTurn>
}

export namespace config {
  export type SearchSettings = Plain<Gen.config.SearchSettings>
  export type CompactSettings = Plain<Gen.config.CompactSettings>
  export type AutoApproveSettings = Plain<Gen.config.AutoApproveSettings>
  export type SamplerSettings = Plain<Gen.config.SamplerSettings>
  export type PromptPreset = Plain<Gen.config.PromptPreset>
  export type Settings = Plain<Gen.config.Settings>
  /** The llama.cpp KiChat installs and runs itself. */
  export type RuntimeSettings = Plain<Gen.config.RuntimeSettings>
  export type ManagedModel = Plain<Gen.config.ManagedModel>
  /** The MLX-only half of a managed model: flags that are not llama.cpp's. */
  export type MLXOptions = Plain<Gen.config.MLXOptions>
  /** The picture server generate_image draws through. */
  export type ImageSettings = Plain<Gen.config.ImageSettings>
  /** A named, saved picture configuration: what the image section's dropdown applies. */
  export type ImageProfile = Plain<Gen.config.ImageProfile>
}

export namespace llm {
  export type BackendConfig = Plain<Gen.llm.BackendConfig>
  export type HealthStatus = Plain<Gen.llm.HealthStatus>
  export type ModelInfo = Plain<Gen.llm.ModelInfo>
  export type ModelOverride = Plain<Gen.llm.ModelOverride>

  /**
   * Token accounting for one request. These two types are not in the generated
   * bindings, because no bound method mentions them directly — they travel
   * inside the `chat:done` event payload, so they are declared here.
   */
  export interface Usage {
    promptTokens: number
    completionTokens: number
    totalTokens: number
    cachedPromptTokens?: number
    cacheReported?: boolean
  }

  /** Speed measurements for one generation. `source` is "estimated" when KiChat
   * timed the stream itself because the backend reported nothing. */
  export interface GenerationStats {
    tokensPerSecond: number
    ttftMs: number
    generationMs: number
    totalMs?: number
    loadMs?: number
    stopReason?: string
    source?: string
  }
}

export namespace runtime {
  export type ModelFolder = Plain<Gen.runtime.ModelFolder>
  export type ModelFile = Plain<Gen.runtime.ModelFile>
  export type ModelFolderScan = Plain<Gen.runtime.ModelFolderScan>
  /** One folder `mlx_lm.server` can load: a Hugging Face snapshot. */
  export type MLXSnapshot = Plain<Gen.runtime.MLXSnapshot>
  /** What a folder holds, for the MLX card's snapshot list. */
  export type MLXScan = Plain<Gen.runtime.MLXScan>
}

export namespace hub {
  export type Repo = Plain<Gen.main.HubRepo>
  export type File = Plain<Gen.main.HubFile>
  export type Download = Plain<Gen.main.HubDownload>
  export type DownloadSpec = Plain<Gen.main.HubDownloadSpec>
  export type Status = Plain<Gen.main.HubStatus>
  /** One curated pick, already resolved against its repository for this machine. */
  export type Pick = Plain<Gen.main.HubPick>
  /** One tier's rows of one kind: the dense picks, then the mixture picks. */
  export type ShelfGroup = Plain<Gen.main.HubShelfGroup>
  /** The store's first screen: the picks for the measured tier, and the tier floors. */
  export type Shelf = Plain<Gen.main.HubShelf>
  /** One model already in the store's folder, as the installed list draws it. */
  export type Installed = Plain<Gen.main.HubInstalledModel>
  /** One installed model with a newer file on Hugging Face. */
  export type ModelUpdate = Plain<Gen.main.HubModelUpdate>
  /** The answer to deleting an update's old files after its new files landed. */
  export type UpdateCleanup = Plain<Gen.main.HubUpdateCleanup>
  /** One model found in an LM Studio folder, as the Migrate tab draws it. */
  export type LMStudioModel = Plain<Gen.main.HubLMStudioModel>
  /** One part of a picture set: the model, its VAE, its text encoder. */
  export type PictureFile = Plain<Gen.main.HubPictureFile>
  /** One curated picture set, resolved against its repositories for this machine. */
  export type PictureSet = Plain<Gen.main.HubPictureSet>
}

export namespace main {
  export type AppInfo = Plain<Gen.main.AppInfo>
  /** Whether a newer release exists, and the release page its download is on. */
  export type AppUpdate = Plain<Gen.main.AppUpdate>
  /** The terminal the coding hand-off would open, or empty when there is none. */
  export type TerminalStatus = Plain<Gen.main.TerminalStatus>
  /**
   * One file a project chat changed, as the changes panel lists it.
   *
   * The two texts are clamped previews, not whole files, and `canRevert` is the app's own
   * answer to "would undo be safe": false comes with `blocked`, a code the panel translates
   * ("outside" for a file edited after the app wrote it, "not-text" for one it will not
   * rewrite).
   */
  export type FileChange = Plain<Gen.main.FileChange>
  export type ChatState = Plain<Gen.main.ChatState>
  export type SearchStatus = Plain<Gen.main.SearchStatus>
  export type SecretStatus = Plain<Gen.main.SecretStatus>
  export type PromptVariable = Plain<Gen.main.PromptVariable>
  export type CompactRequest = Plain<Gen.main.CompactRequest>
  export type AttachmentInput = Plain<Gen.main.AttachmentInput>
  export type RuntimeStatus = Plain<Gen.main.RuntimeStatus>
  export type ManagedStatus = Plain<Gen.main.ManagedStatus>
  /** What one GGUF's header says about itself: architecture, layers, expert layout. */
  export type ManagedModelTraits = Plain<Gen.main.ManagedModelTraits>
  /** The last look at llama.cpp's releases, carried inside RuntimeStatus. */
  export type RuntimeUpdate = Plain<Gen.main.RuntimeUpdate>
  /** One llama.cpp build on disk, as the cleanup list reads it. */
  export type InstalledBuild = Plain<Gen.main.InstalledBuild>
  /** A model availability sweep, as the picker follows it. */
  export type ModelCheckStatus = Plain<Gen.main.ModelCheckStatus>
  /** The picture server's reachability and what it offers. */
  export type ImageStatus = Plain<Gen.main.ImageStatus>
  /** The managed sd-server's process row, inside ImageStatus. */
  export type ImageServerStatus = Plain<Gen.main.ImageServerStatus>
  /** How much of KiChat's own storage is pictures it drew, and what a clear would free. */
  export type ImageCache = Plain<Gen.main.ImageCache>
  /** What clearing the unsaved pictures removed. */
  export type ImageCacheClear = Plain<Gen.main.ImageCacheClear>
  /**
   * The state of the one download the app can do for the neural upscaler: which archive
   * this machine would fetch (size, version), why there is none when there is none, and the
   * progress while one is running.
   */
  export type UpscalerInstall = Plain<Gen.main.UpscalerInstall>

  /** A backup export: which chats, with which passphrase, under which dialog title. */
  export type BackupExportRequest = Plain<Gen.main.BackupExportRequest>
  export type BackupExportResult = Plain<Gen.main.BackupExportResult>
  /** One chat inside an opened archive, with what importing it would do. */
  export type BackupEntry = Plain<Gen.main.BackupEntry>
  /** An opened archive waiting to be imported from. */
  export type BackupPreview = Plain<Gen.main.BackupPreview>
  export type BackupImportResult = Plain<Gen.main.BackupImportResult>

  /** Whether the database is readable, and where its key is kept when it is. */
  export type DatabaseStatus = Plain<Gen.main.DatabaseStatus>
}

export namespace research {
  export type SearchResult = Plain<Gen.research.SearchResult>
  /**
   * DuckDuckGo's bot check, as the `search:challenge` event carries it.
   *
   * Hand-written rather than generated: no bound method returns it — the answer is posted from
   * the backend's own copy — so there is no method signature for Wails to derive it from. It is
   * also deliberately less than the backend holds: the form's action and hidden token stay there.
   */
  export type Challenge = {
    query: string
    instruction: string
    tiles: Tile[]
  }
  /** One square of the check, named — its picture is asked for by that name. */
  export type Tile = { name: string }
  export type SearchOutcome = Plain<Gen.research.SearchOutcome>
  export type ScrapeResult = Plain<Gen.research.ScrapeResult>
}

export namespace tools {
  /** Whether the neural upscaler is switched on and where its program is. */
  export type UpscalerStatus = Plain<Gen.tools.UpscalerStatus>
}

export namespace store {
  export type Attachment = Plain<Gen.store.Attachment>
  /** What a picture this app drew was made with, so it can be drawn again. */
  export type GenerationRecipe = Plain<Gen.store.GenerationRecipe>
  /** How an enlarged copy was derived from another attachment. */
  export type Derivation = Plain<Gen.store.Derivation>
  /** One numbered web source an answer cites. */
  export type Source = Plain<Gen.store.Source>
  export type Chat = Plain<Gen.store.Chat>
  export type Chunk = Plain<Gen.store.Chunk>
  export type Compaction = Plain<Gen.store.Compaction>
  export type Document = Plain<Gen.store.Document>
  export type Message = Plain<Gen.store.Message>
  export type ToolCallRecord = Plain<Gen.store.ToolCallRecord>
}

/**
 * The bound backend API. Raw bindings are used as-is, except for the calls that take
 * a whole settings, chat or managed-model object: those are converted back into the
 * generated class instances, whose `convertValues` helper does the nested conversion
 * on the way in.
 */
export const App = {
  ...WailsApp,
  SaveSettings: (settings: config.Settings) =>
    WailsApp.SaveSettings(Gen.config.Settings.createFrom(settings)),
  ExportBackup: (req: main.BackupExportRequest) =>
    WailsApp.ExportBackup(Gen.main.BackupExportRequest.createFrom(req)),
  UpdateChat: (c: store.Chat) => WailsApp.UpdateChat(Gen.store.Chat.createFrom(c)),
  HubCleanupModelUpdate: (update: hub.ModelUpdate) =>
    WailsApp.HubCleanupModelUpdate(Gen.main.HubModelUpdate.createFrom(update)),
  // The generated class gained a `convertValues` helper with the nested MLX section,
  // so a plain draft can no longer be passed to the raw binding. The same conversion
  // StartManagedModelWith already does applies here for the same reason.
  SetManagedModel: (backendID: string, mm: config.ManagedModel) =>
    WailsApp.SetManagedModel(backendID, Gen.config.ManagedModel.createFrom(mm)),
  StartManagedModelWith: (backendID: string, mm: config.ManagedModel) =>
    WailsApp.StartManagedModelWith(backendID, Gen.config.ManagedModel.createFrom(mm)),
  // The header facts of a GGUF, plus the expert-offload layer count this app would
  // suggest for it from the file's size and the free device memory.
  InspectManagedModel: (path: string, modelBytes: number, freeBytes: number) =>
    WailsApp.InspectManagedModel(path, modelBytes, freeBytes),
  // The same facts for a whole folder listing, keyed by path, so the model list can
  // mark the files that have experts without a round trip per row.
  InspectManagedModels: (paths: string[]) => WailsApp.InspectManagedModels(paths),
}

/**
 * What a managed model entry starts as, for a backend that has none yet.
 *
 * One function rather than a literal in each place, because the two places have to
 * agree: the Settings panel shows these values for an entry that does not exist, and
 * the chat's picker sends them when it starts a local model for the first time. Two
 * copies would drift, and the drift would show up as a model that runs with one
 * context size and reports another the moment the panel is opened.
 */
export function defaultManagedModel(): config.ManagedModel {
  return {
    enabled: false,
    modelPath: '',
    // The projector the app pairs on its own: the empty string means "the one beside the
    // model", and a path pins it. It is here rather than only in Settings because a first
    // start from the chat picker sends this same entry.
    mmproj: '',
    ctxSize: 8192,
    flashAttention: 'auto',
    cacheTypeK: 'f16',
    cacheTypeV: 'f16',
    offload: 'auto',
    // The room `--fit` leaves on the card, in MiB. 0 means none of this app's own: a
    // start sends no `--fit-target` and llama.cpp keeps its own 1024 MiB.
    fitTargetMib: 0,
    // The pre-Experts pair, kept at its defaults: a placement is stored per file in
    // `experts` (keyed by path) because a layer count tuned for one mixture is the wrong
    // answer for the next file started on the same backend.
    expertOffload: 'auto',
    expertLayers: 0,
    experts: {},
    // The per-file build family, keyed by GGUF path. Empty for a new entry: the file
    // follows Settings, and only a file the user pinned gets an entry here.
    runtime: {},
    extraArgs: '',
    // llama.cpp's several slots, off: a managed start asks for one (`--parallel 1`),
    // which is what a single-session machine wants and the combination MTP is
    // documented for. Turning it on leaves the server's own count, so a second
    // simultaneous request runs beside the first.
    parallel: false,
    // The MLX-only section. Its zeros mean "the server's own default", and the
    // field is present for every entry because the bridge's JSON carries it; only
    // a kind that reads it acts on it.
    mlx: {
      kvBits: 0,
      prefillStep: 0,
      maxTokens: 0,
      draftModel: '',
      chatTemplate: '',
      trustRemoteCode: false,
    },
  }
}

/**
 * Whether this machine can run MLX at all. It is exactly Apple silicon: the
 * framework does not run on Intel Macs, and the card and the chat's local-model
 * picker both ask this one question rather than spelling the string twice.
 */
export function isAppleSilicon(platform?: string): boolean {
  return platform === 'darwin/arm64'
}

/* --------------------------------------------------------------------------
 * Event names, mirrored from the Go constants in internal/events. That package
 * exists because these pairs used to drift: a misspelled name silently leaves a
 * listener that never fires. The Go test in that package now reads this map and
 * fails when the two disagree.
 * ------------------------------------------------------------------------ */
export const EV = {
  delta: 'chat:delta',
  reasoning: 'chat:reasoning',
  start: 'chat:start',
  message: 'chat:message',
  tool: 'chat:tool',
  // A running tool's output, keyed to the call it belongs to. Its own name rather than a
  // shape inside `tool`, because a tool event carries a *record* — a status and a result —
  // and this one says the opposite: not finished yet.
  toolOutput: 'chat:tool-output',
  status: 'chat:status',
  done: 'chat:done',
  // A chat's queue of messages waiting behind its running turn. The whole list travels in
  // the event, so the window can set it rather than apply a delta.
  queue: 'chat:queue',
  error: 'chat:error',
  warning: 'chat:warning',
  budget: 'chat:budget',
  compaction: 'chat:compaction',
  title: 'chat:title',
  chatsChanged: 'chats:changed',
  // The result of a background look at the app's own releases; not a `chat:` name
  // because it is about the installation rather than a conversation.
  appUpdate: 'app:update',
  attachments: 'chat:attachments',
  approval: 'chat:approval',
  // Not a `chat:` name, because a draw is not something a chat engine does: it is the
  // picture backend talking about work it is doing right now, and the row it lands on can
  // be a picture that does not exist yet.
  imageProgress: 'image:progress',
  // DuckDuckGo refused a search with a bot check the reader can answer. The search itself
  // still failed — the model was told so — and this is the dialog that clears the way for
  // the next one.
  searchChallenge: 'search:challenge',
} as const

export interface DeltaPayload {
  chatId: string
  messageId: string
  text: string
}
export interface StartPayload {
  chatId: string
  messageId: string
  backend: string
  model: string
  iteration?: number
}
export interface ToolPayload {
  chatId: string
  toolCall: store.ToolCallRecord
}
/**
 * The output of a tool that is still running — today only `run_command`.
 *
 * `text` is the output so far, not a delta: the backend keeps a bounded tail and replaces
 * it, so the card can set one string and drop it when the call's own record arrives.
 */
export interface ToolOutputPayload {
  chatId: string
  toolCallId: string
  text: string
}

export interface StatusPayload {
  chatId: string
  phase: string
}
/** A chat's whole queue, oldest first, each time it gains, sends or loses a message. */
export interface QueuePayload {
  chatId: string
  queue: chat.QueuedTurn[]
}
export interface DonePayload {
  chatId: string
  messageId: string
  lastMessageId: string
  status: string
  stats?: llm.GenerationStats
  usage?: llm.Usage
}
export interface ErrorPayload {
  chatId: string
  messageId?: string
  error: string
}
export interface BudgetPayload {
  chatId: string
  budget: chat.ContextBudget
}
export interface CompactionPayload {
  chatId: string
  compaction: store.Compaction
}

/**
 * One report from a picture being drawn.
 *
 * The key is `drawId`, and there are two things a draw can be registered under: the
 * attachment a redraw works on, and the assistant message a draw the model asked for is
 * rendered on (its tool call lives there, and there is no picture to hang anything under
 * until the draw is over). It is one event for both because nothing downstream needs to know
 * which kind it is — the row is found by the id either way.
 *
 * `preview` is a complete `data:` URL rather than bytes or a path: a path would be blocked by
 * the same origin rule that stops any other local file from being read in the webview, and
 * the bytes are already in hand on the Go side — the router would be a request per step for
 * something the emitter has just read.
 */
export interface ImageProgressPayload {
  drawId: string
  chatId: string
  step: number
  steps: number
  /** Which sampling pass this step belongs to, 1-based. A hires draw restarts the counter. */
  pass: number
  /** How many passes the whole draw runs: 1 for an ordinary draw, 2 for a hires fix. */
  passes: number
  /**
   * A part of the draw that is not sampling — `captioning` — or absent for an ordinary step
   * report. It is its own field rather than a step with a magic number: the counter has not
   * started, and `0 of 0` is a progress bar pretending to have begun.
   */
  phase?: string
  preview?: string
  /** True for the report that ends a draw, which exists so a progress row cannot outlive it. */
  done?: boolean
}

/**
 * A change to a project folder that is waiting for the user's answer.
 *
 * The turn that asked is blocked until `App.ResolveToolApproval` answers this id, so the
 * card is not a notification: nothing else in that chat happens while it is on screen.
 *
 * The change is sent as fields rather than as a rendered diff, because the window is what
 * decides how to show it — and because a second rendering in Go would be a second opinion
 * about what is being approved. `hunks` is the comparison itself (see `DiffHunk`), `added`
 * and `removed` count its lines, and `truncated` says more change exists than those hunks
 * show. The comparison is computed in Go: it is the same one the changes panel draws, and a
 * byte budget at the transport is not a shape hunks can be cut from.
 */
export interface ApprovalChange {
  /** Workspace-relative, the form the model wrote. */
  path: string
  /** `create`, `overwrite` or `edit`. */
  operation: string
  /** Never null: a change with nothing to show is an empty list. */
  hunks: DiffHunk[]
  added: number
  removed: number
  truncated: boolean
  /**
   * The only difference is the newline at the end of the file: there are no hunks, and the card
   * says which it is instead of claiming no line differs.
   */
  newlineOnly: boolean
  /**
   * How many places an edit replaces; 0 for a write. The preview can only show one of them, so
   * the card says how many there are when it is more than one.
   */
  occurrences: number
  /** Folders that will be created to hold the file, outermost first. Never null. */
  createsDirs: string[]
}

/** One row of a diff: an unchanged line, one that goes, or one that arrives. */
export interface DiffLine {
  /** `context`, `removed` or `added`. */
  kind: string
  text: string
  /** The line's number before the change, or 0 for a line the old text did not have. */
  old: number
  /** The line's number after it, or 0 for a line that is no longer there. */
  new: number
}

/**
 * A run of changed lines with the unchanged lines around them, as the card draws it.
 *
 * Hunks rather than whole files is the point: a one-line change in a four-hundred-line file
 * arrives as that line and three either side, numbered on both sides. The unchanged span
 * between two hunks is not sent at all.
 */
export interface DiffHunk {
  lines: DiffLine[]
}

/** One command line waiting for an answer: what runs, where, for how long. */
export interface ApprovalCommand {
  /** Exactly what the shell will be given. */
  line: string
  /** Where it runs — the project folder. */
  dir: string
  timeoutSec: number
  /** The program that interprets the line, e.g. `/bin/sh -c` or `cmd.exe /C`. */
  shell: string
  /** True when the line asks for administrator rights and will open a password dialog. */
  elevation: boolean
}

/** What every confirmation carries, whichever of the two it is. */
interface ApprovalCommon {
  /** The identity the answer names, which is the tool call's own id. */
  approvalId: string
  chatId: string
  /** The assistant row the call is rendered on. */
  messageId: string
  toolCallId: string
  /** The tool's name — `write_file`, `edit_file` or `run_command`. */
  tool: string
}

/**
 * A change to a project folder that is waiting for the user's answer.
 *
 * The turn that asked is blocked until `App.ResolveToolApproval` answers this id, so the
 * card is not a notification: nothing else in that chat happens while it is on screen.
 *
 * There are two kinds of question and the union says so: a file change, which is answered by
 * reading a diff, and a command, which is answered by reading a line. Exactly one of the two
 * payloads is present; the other is null, and the compiler makes every reader say which kind
 * it is handling.
 */
export type ApprovalPayload = ApprovalCommon &
  (
    | { kind: 'change'; change: ApprovalChange; command: null }
    | { kind: 'command'; command: ApprovalCommand; change: null }
  )

/**
 * The answers a change can be given.
 *
 * `always` allows every later question *of the kind on the card* in that chat, and it lasts as
 * long as the chat is open in this process: a permission given for a task the user was
 * watching, remembered invisibly the next morning, is a permission nobody remembers giving.
 * The kind matters — a card about a file change grants the file tools and leaves the command
 * question standing, which is the distinction the settings switch makes one screen away.
 */
export type ApprovalDecision = 'once' | 'always' | 'deny'

/**
 * Subscribe to a backend event. Returns an unsubscribe function so React effect
 * cleanup cannot leak listeners across chat switches.
 */
export function on<T>(event: string, handler: (payload: T) => void): () => void {
  const off = EventsOn(event, (payload: T) => handler(payload))
  return typeof off === 'function' ? off : () => {}
}

/* --------------------------------------------------------------------------
 * Formatters
 * ------------------------------------------------------------------------ */

export function formatTokens(n: number | undefined | null): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '–'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 10_000) return `${Math.round(n / 1000)}k`
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k`
  return String(n)
}

export function formatNumber(n: number | undefined | null): string {
  if (n === undefined || n === null || Number.isNaN(n)) return '–'
  return n.toLocaleString()
}

/** A file size in the unit a model list needs: gigabytes for a GGUF, megabytes
 * below that. Decimal units rather than binary, because that is what LM Studio
 * and every model card report, so the same file does not appear as 4.37 GB in
 * one place and 4.07 GB in the other. */
export function formatBytes(n: number | undefined | null): string {
  if (n === undefined || n === null || Number.isNaN(n) || n <= 0) return '–'
  if (n >= 1e9) return `${(n / 1e9).toFixed(2)} GB`
  return `${Math.round(n / 1e6)} MB`
}

/**
 * The name a model is known by, without the path it happens to live at.
 *
 * A local model's id *is* its path: the managed llama.cpp server answers with the
 * GGUF file path unless it was started with `--alias`, and LM Studio keys its files
 * as `publisher/model/file.gguf`. A conversation is about which model answered, not
 * where the weights are stored, so the chat shows this name and keeps the id for
 * the tooltip and for the metrics detail where a path is what a user is after. An id
 * that is already a name — Ollama's `llama3:8b`, an alias, a hosted model — comes
 * back unchanged.
 */
export function modelLabel(id: string | undefined | null): string {
  if (!id) return ''
  const name = id.split(/[\\/]/).filter(Boolean).pop() ?? id
  // The extension is packaging, not identity: `Qwen3-8B-Q4_K_M.gguf` is the model.
  return name.replace(/\.(gguf|safetensors|bin|ggml|onnx|mlx)$/i, '') || name
}

/**
 * The folder a path-shaped model id sits in, empty for an id that is only a name.
 *
 * Used only to tell two models with the same file name apart — publishers ship the
 * same quantization under the same name — so a path does not appear in front of
 * every model that is not ambiguous.
 */
export function modelFolder(id: string | undefined | null): string {
  if (!id) return ''
  const parts = id.split(/[\\/]/).filter(Boolean)
  return parts.length > 1 ? parts[parts.length - 2] : ''
}

/**
 * The last segment of a path, which is what names a folder on its own: a chip or a row
 * reading "Chosen folder" says nothing about which folder it is, and the full path is in
 * the tooltip beside it.
 */
export function folderName(path: string | undefined | null): string {
  if (!path) return ''
  const segments = path.replace(/[/\\]+$/, '').split(/[/\\]/)
  return segments[segments.length - 1] || path
}

export function formatSpeed(tokensPerSecond: number | undefined | null): string {
  if (!tokensPerSecond || tokensPerSecond <= 0) return '–'
  if (tokensPerSecond >= 100) return `${Math.round(tokensPerSecond)}`
  return tokensPerSecond.toFixed(1)
}

export function formatDuration(ms: number | undefined | null): string {
  if (ms === undefined || ms === null || ms <= 0) return '–'
  if (ms < 1000) return `${ms} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`
  return `${Math.floor(ms / 60000)}m ${Math.round((ms % 60000) / 1000)}s`
}

/** Format a percentage defensively: a NaN from a missing limit must not render
 * as "NaN%". */
export function formatPercentSafe(percent: number | undefined | null, digits = 0): string {
  if (percent === undefined || percent === null || Number.isNaN(percent) || !Number.isFinite(percent)) {
    return '–'
  }
  return `${percent.toFixed(digits)}%`
}

/** Colour tone for a context-usage percentage. */
export function usageTone(percent: number | undefined | null): 'ok' | 'warn' | 'danger' {
  const p = percent ?? 0
  if (p >= 90) return 'danger'
  if (p >= 70) return 'warn'
  return 'ok'
}

export function toneVar(tone: 'ok' | 'warn' | 'danger'): string {
  return `var(--${tone})`
}

export function timeAgo(value: unknown, lang: Lang): string {
  const date = toDate(value)
  if (!date) return ''
  const seconds = Math.floor((Date.now() - date.getTime()) / 1000)
  if (seconds < 60) return lang === 'de' ? 'gerade eben' : lang === 'zh' ? '刚刚' : 'just now'
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return lang === 'de' ? `${minutes} Min.` : lang === 'zh' ? `${minutes} 分钟前` : `${minutes} min`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return lang === 'de' ? `${hours} Std.` : lang === 'zh' ? `${hours} 小时前` : `${hours} h`
  const days = Math.floor(hours / 24)
  if (days < 30) return lang === 'de' ? `${days} T.` : lang === 'zh' ? `${days} 天前` : `${days} d`
  return date.toLocaleDateString(lang === 'de' ? 'de-DE' : lang === 'zh' ? 'zh-CN' : 'en-GB')
}

export function toDate(value: unknown): Date | null {
  if (!value) return null
  if (value instanceof Date) return value
  if (typeof value === 'string' || typeof value === 'number') {
    const d = new Date(value)
    return Number.isNaN(d.getTime()) ? null : d
  }
  return null
}

export function hostOf(url: string): string {
  try {
    return new URL(url).hostname.replace(/^www\./, '')
  } catch {
    return url
  }
}

/** Escape text before it is embedded in a highlight pattern. */
export function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}
