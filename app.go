package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	goruntime "runtime"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"kichat/internal/backup"
	"kichat/internal/chat"
	"kichat/internal/config"
	"kichat/internal/dbkey"
	"kichat/internal/events"
	"kichat/internal/gateway"
	"kichat/internal/hub"
	"kichat/internal/images"
	"kichat/internal/ingest"
	"kichat/internal/llm"
	"kichat/internal/peer"
	"kichat/internal/research"
	rt "kichat/internal/runtime"
	"kichat/internal/secret"
	"kichat/internal/store"
	"kichat/internal/terminal"
	"kichat/internal/tools"
	"kichat/internal/trace"
	"kichat/internal/uimsg"
	"kichat/internal/update"
	"kichat/internal/version"
	"kichat/internal/workspace"
)

// Event names live in internal/events so the emitters and the frontend's
// subscriber list cannot drift apart; see that package for why.

// App is the bound Wails application object.
type App struct {
	ctx context.Context

	initOnce sync.Once
	initErr  error

	store    *store.Store
	registry *llm.Registry

	// dbPath, keys and dbKey are the encryption state of the database: where it is,
	// where its key may be kept, and the key this process opened it with (nil while
	// locked). dbMu guards the switch from locked to open, which happens on a bound
	// call while other bound calls may be arriving.
	dbPath string
	keys   *dbkey.Store
	// newKeys and newSecrets are seams for tests. The real constructors probe the
	// per-user keyring, and a test must never reach it: doing so once replaced a
	// user's stored key with a fixture.
	newKeys      func(dir string) *dbkey.Store
	newSecrets   func(dir string) (*secret.Store, error)
	dbKey        []byte
	dbMu         sync.Mutex
	locked       bool
	lockSetup    bool
	staleKeyring bool
	lockReason   string
	engine       *chat.Engine
	toolSvc      *tools.Service
	chain        *research.Chain
	scraper      *research.Scraper
	extractor    *ingest.Extractor
	secrets      *secret.Store
	// imageProvider is the picture server generate_image draws through, nil when
	// image generation is switched off. It is rebuilt with the other services and
	// read under the same lock, for the same reason: a settings save replaces it
	// while a bound call may be using it.
	imageProvider images.Provider

	// peerServer is this instance's sharing listener, nil when the switch is off or
	// the start failed. peerStarted is what it was started from: a settings save
	// replaces the services wholesale, and a save that changed nothing about
	// sharing must not drop a guest's running generation by restarting the
	// listener. peerErr is why it is not running, for the panel.
	peerServer  *peer.Server
	peerStarted *peerStart
	peerErr     error

	// peerTokens is the guest list the listener authenticates against, read from
	// the secret store once rather than once per request: that Get is a keyring
	// round trip on Linux and can prompt on macOS. peerVersion is what a writer of
	// the guest list bumps to drop the cache (see invalidatePeerTokens), so a
	// revocation or a re-pairing is read the next time a request is authorised.
	peerTokensMu sync.Mutex
	peerTokens   []peer.Client
	peerTokensAt uint64
	peerVersion  uint64

	// servicesMu guards the six services above that a settings save replaces
	// wholesale: registry, chain, scraper, toolSvc, engine and imageProvider. A bound method can be
	// running on another goroutine while that replacement happens, so reading the
	// field as it was being assigned was a data race; every read goes through one of
	// the accessors below and every write happens inside rebuildServices.
	//
	// Replacing the engine is safe for a reply in flight only because the turn state
	// is not part of it — see turns.
	servicesMu sync.RWMutex

	// turns is the turn state every engine this app builds shares, so a rebuild
	// cannot orphan a generation that is already running. See chat.TurnState.
	turns *chat.TurnState

	settingsMu    sync.RWMutex
	settings      config.Settings
	gatewayMu     sync.Mutex
	gateway       *gateway.Server
	gatewayConfig config.GatewaySettings
	gatewayError  string

	// pendingBackup is the archive OpenBackup decrypted and BackupImport writes. It is
	// held between the two calls because the user chooses from it in between, and it is
	// dropped as soon as the import finishes: a decrypted history should not outlive
	// the sheet it was opened for.
	backupMu      sync.Mutex
	pendingBackup *backup.Archive

	// changes are the project-folder changes waiting for a person's answer; see
	// api_changes.go. One mutex covers both maps because they are read and written from
	// different goroutines than the turn that asks — the question is emitted from a
	// turn's goroutine and answered on the one Wails reads the click on.
	//
	// allowedKinds is the "always" clicked on one of those cards, remembered per chat *and per
	// kind* (consentKey): somebody who answered "always" to a file change has not thereby said
	// anything about their machine, which is the same distinction the settings switch makes
	// (config.AutoApproveSettings). A single flag per chat was the first version and it granted
	// both — a permission nobody was asked for, one click away from the one that was.
	changesMu    sync.Mutex
	changes      map[string]*pendingChange
	allowedKinds map[consentKey]bool

	// openTerminal starts a terminal in a folder. Nil means runtime.OpenTerminal, which
	// is what the window gets; a test sets it to record the folder without opening
	// anything on the machine running the suite.
	openTerminal func(dir string) error

	// hubMu guards the model store's client and its download queue. Both are built on
	// first use, because the queue's rows live in the database and the window starts
	// before it is open (see hubServices). A nil hubAPI is the real client; a test sets
	// it to one pointed at an httptest server, which is the only reason it is a field.
	hubMu    sync.Mutex
	hubAPI   *hub.Client
	hubQueue *hub.Manager

	// systemMemory is how much physical memory this machine reports, 0 when it cannot be
	// read. The shelf asks it once per call to tell a mixture whose spill exceeds the
	// machine's memory from one that fits; nil is the real reading, and a test sets it so
	// the answer does not depend on the machine running the suite.
	systemMemory func() int64

	dataDir string
	// trace is the content-free diagnostic log beside the encrypted database. It is
	// created before the database is opened, so a start that cannot open the database
	// still leaves a line saying so.
	trace *trace.Logger

	// installer fetches llama-server; servers holds one supervisor per backend
	// entry that KiChat runs itself. The two are separate because the binaries
	// are shared by every managed entry.
	installer *rt.Installer

	// upscalerInstaller fetches Real-ESRGAN into a directory of its own, not into
	// the runtime directory: ListLlamaBuilds walks that one and would list the
	// upscaler as a llama.cpp build that cannot be started. It is the same
	// Installer because what it does — verify a digest, unpack, make the archive's
	// launcher executable, move it into place — is the same job; only the asset's
	// tagged directory and its launcher's name differ.
	upscalerInstaller *rt.Installer
	// upscalerBuild is the pinned archive for one platform. It is a field rather
	// than a direct call so a test can serve a small fixture archive instead of
	// 46 MB from GitHub; nothing but a test ever replaces it.
	upscalerBuild func(goos, goarch string) (images.UpscalerBuild, error)
	// upscalerMu guards the one download and the progress the panel polls through
	// GetUpscalerInstall. It is separate from installMu so a llama.cpp download and
	// an upscaler download cannot overwrite each other's phase or error.
	upscalerMu    sync.Mutex
	upscalerBusy  bool
	upscalerPhase string
	upscalerDone  int64
	upscalerTotal int64
	upscalerErr   string

	// sdInstaller fetches stable-diffusion.cpp into `<dataDir>/sd`, again outside the
	// runtime directory for the same reason. It downloads what locate.go used to only
	// describe: the Vulkan archive, so a picture draws on the card.
	sdInstaller *rt.Installer
	// sdBuild is the pinned archive for one platform, a field for the same reason as
	// upscalerBuild: a test serves a fixture instead of 46 MB from GitHub.
	sdBuild func(goos, goarch string) (images.SDRuntimeBuild, error)
	// sdMu guards the one engine download, the progress GetSDInstall reports, and the cached
	// answer to whether upstream is ahead.
	sdMu    sync.Mutex
	sdBusy  bool
	sdDone  int64
	sdTotal int64
	sdErr   string
	// sdRelease is the last answer to "has upstream released a newer build?" and the moment
	// it was read. It is cached for an hour, so the card can be opened without spending
	// GitHub's unauthenticated budget; sdReleaseLookup is the question itself, a field for
	// the same reason sdBuild is.
	sdRelease       SDRelease
	sdReleaseAt     time.Time
	sdReleaseLookup func(context.Context) (update.Release, error)
	// sdLatest is the release document the last successful reading returned, kept so an
	// install of a newer build uses exactly what the card was shown instead of asking again.
	sdLatest update.Release

	serversMu sync.Mutex
	servers   map[string]*rt.Server

	// imageSpec is the command line the managed picture server was last started
	// with, empty when nothing was started. It is what tells a settings change that
	// swapped the model from one that did not, and it is compared as a whole rather
	// than field by field: the argv is the entire input of a start, so a second list
	// of "the fields that matter" is a list that can drift from the one that builds
	// the line.
	imageMu   sync.Mutex
	imageSpec string

	// versions caches what each llama-server reported about itself. The status is
	// polled while a model loads, so asking the binary again on every call would
	// start a process every 1.2 seconds for an answer that does not change; a path
	// is probed once and kept until a save says the binary may have been replaced.
	versionMu sync.Mutex
	versions  map[string]string

	// deviceCache holds the other per-binary reading, for the same reason: which
	// compute devices a launcher can use is a question for a process, and the
	// answer does not change while the app runs.
	deviceMu    sync.Mutex
	deviceCache map[string]deviceReading

	// update is the last look at llama.cpp's releases. It is cached because it is
	// the one question in the runtime panel that costs a request to a rate-limited
	// API: the panel would otherwise ask it again on every poll, and the answer
	// changes once a day.
	updateMu sync.Mutex
	update   RuntimeUpdate

	// appUpdate is the last look at KiChat's own releases, cached for the reason above
	// and read by Settings -> About. appUpdateLookup is the seam a test replaces with a
	// release instead of reaching GitHub; nil is the real lookup.
	appUpdateMu     sync.Mutex
	appUpdate       AppUpdate
	appUpdateLookup func(ctx context.Context) (update.Release, error)

	// install tracks a download in progress. It is read by the UI through a
	// bound method rather than pushed, because a download outlives the call that
	// asked for it and polling cannot miss the end of one.
	installMu    sync.Mutex
	installBusy  bool
	installPhase string
	installDone  int64
	installTotal int64
	installErr   string
	// mlx tracks the mlx-lm environment install. It is separate from installMu for
	// the reason upscalerMu is: two downloads must not overwrite each other's phase
	// or error, and this one is not an archive at all but a virtual environment.
	mlxMu    sync.Mutex
	mlxBusy  bool
	mlxPhase string
	mlxErr   string
	// check tracks a model availability sweep. Like a download it is read by the
	// UI through a bound method rather than pushed: it outlives the call that asked
	// for it, and polling cannot miss the end of one. checkHidden is how many
	// models the sweep that just finished put on the blacklist.
	checkMu      sync.Mutex
	checkBackend string
	checkBusy    bool
	checkDone    int
	checkTotal   int
	checkErr     string
	checkReason  string
	checkHidden  int

	// draws is every image draw in flight, keyed by the attachment it was redrawn from,
	// so a Stop can end the wait on the picture the user is looking at. Each entry
	// carries a token as well as the cancel function: a func value cannot be compared in
	// Go, so the token is what tells a finishing draw whether the entry is still its own.
	// Without it, a second draw of the same picture that started while the first was
	// unwinding would have its entry deleted by the first one's cleanup, and Stop would
	// then find nothing to cancel while a picture was still being drawn.
	drawsMu   sync.Mutex
	draws     map[string]inflightDraw
	drawToken uint64

	// drawSlot is held for the length of every draw this app starts, whichever path started
	// it. One picture at a time is a property of the machine rather than of one path into the
	// feature: every backend here draws on the same GPU, and the CLI and managed kinds pay a
	// model load per draw, so a second draw beside a first is either a queue on the server or
	// two copies of one checkpoint in memory. A TryLock rather than a queue, because the
	// second caller wants an answer it can act on ("one is already running") rather than a
	// picture minutes later that it cannot tell apart from the first.
	drawSlot sync.Mutex

	// installCompleted records that a build was downloaded during this session.
	// A server that was already running keeps the binary it was started from, so
	// without it the panel's "restart the model" line would disappear exactly when
	// the update landed — the moment the restart is owed. A managed start clears
	// it, because that server is running the new build.
	installCompleted bool

	// emitFn, when set, replaces the Wails runtime call in emit. It exists for tests:
	// EventsEmit given a context that is not the one from the lifecycle hooks calls
	// log.Fatalf, which no test can recover from — and a draw now announces itself the
	// moment it starts, so a test that sets a.ctx to run a bound call would otherwise
	// die as soon as a picture began. A test helper installs a no-op.
	emitFn func(name string, payload any)

	// logfFn, when set, replaces the Wails logger in logInfo. It is here for the same
	// reason emitFn is: the runtime's logger calls log.Fatalf when the context did not
	// come from the Wails lifecycle hooks, and a test that runs a bound call sets a.ctx
	// itself. A test helper installs a no-op.
	logfFn func(format string, args ...any)
}

// inflightDraw is one image draw this app is waiting for.
type inflightDraw struct {
	token  uint64
	cancel context.CancelFunc
	// reported is whether the window was told anything about this draw while it ran. It is
	// what makes the end-of-draw event conditional: the event exists to clear a progress row
	// off the screen, and a draw nobody reported on has no row to clear. Guarded by the
	// app's drawsMu rather than by a mutex of its own, because it is only ever read and
	// written under that one.
	reported bool
	// service is the tool service the draw was started on, kept so that Stop asks the
	// same provider that is drawing. A settings save mid-draw replaces the app's
	// toolSvc, and interrupting the replacement would ask a provider that never
	// received this request — while the one that did keeps drawing.
	service *tools.Service
	// stopping closes after the server interrupt finishes, before the draw slot is released.
	stopping chan struct{}
}

// NewApp creates the application.
func NewApp() *App { return &App{} }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	if err := a.ensureInit(); err != nil {
		runtime.LogErrorf(ctx, "Initialisierung fehlgeschlagen: %v", err)
		return
	}
	a.dbMu.Lock()
	locked := a.locked
	a.dbMu.Unlock()
	if locked {
		// A locked start is a prompt, not a failure: the unlock screen is the window,
		// and the unlock itself starts what the settings ask for once a key is there.
		return
	}
	a.startEnabledModels()
	// The picture server is off unless the user asked for it, so this does nothing on
	// most installs; see ImageSettings.StartWithApp for why it is not implied by
	// choosing the kind.
	a.startEnabledImages()
	a.applyGateway()
	// The daily release check, when the user switched it on. It runs in the background
	// because nobody is waiting for its answer: the badge appears when it lands.
	a.startUpdateCheck()
}

// peerStart is the part of the sharing settings the listener is started from.
//
// Only these four fields restart it. The allowlist and the guest list are read
// per request, so changing either takes effect at once without a restart — and
// restarting on every settings save would cut a guest's answer because somebody
// changed the theme.
type peerStart struct {
	enabled bool
	id      string
	name    string
	port    int
}

// applyPeer starts, restarts or stops the sharing listener for one settings
// snapshot. It is called on every save and at start; see peerStart for why most
// saves do nothing.
func (a *App) applyPeer(settings config.Settings) {
	want := peerStart{
		enabled: settings.Peer.Enabled,
		id:      strings.TrimSpace(settings.Peer.ID),
		name:    strings.TrimSpace(settings.Peer.Name),
		port:    settings.Peer.Port,
	}
	a.servicesMu.RLock()
	previous := a.peerServer
	started := a.peerStarted
	a.servicesMu.RUnlock()
	// Running() is part of the comparison: a listener whose Serve() returned is
	// stopped, and the next save is the moment to try again rather than keep a
	// dead one that the panel correctly reports as off.
	if previous != nil && started != nil && *started == want && previous.Running() {
		return
	}
	a.servicesMu.Lock()
	a.peerServer = nil
	a.peerStarted = nil
	a.peerErr = nil
	a.servicesMu.Unlock()
	if previous != nil {
		previous.Stop()
	}
	if !want.enabled {
		return
	}
	// An installation that has never been paired has no identity yet. It is
	// written here as well as on save, because a hand-edited blob that switches
	// sharing on must not present a new identity on every launch.
	if want.id == "" {
		want.id = uuid.New().String()
		if a.store != nil {
			persisted := a.Settings()
			persisted.Peer.ID = want.id
			if err := a.sanitize(persisted).Save(a.store); err == nil {
				a.settingsMu.Lock()
				a.settings.Peer.ID = want.id
				a.settingsMu.Unlock()
			}
		}
	}
	name := want.name
	if name == "" {
		if host, err := os.Hostname(); err == nil {
			name = strings.TrimSpace(host)
		}
		if name == "" {
			name = "KiChat"
		}
	}
	server := peer.New(peer.Options{
		Dir:      a.dataDir,
		ID:       want.id,
		Name:     name,
		Version:  version.Version,
		Port:     want.port,
		Resolver: peerResolver{a},
		Logf: func(format string, args ...any) {
			if a.ctx != nil {
				runtime.LogWarningf(a.ctx, format, args...)
			}
		},
	})
	if err := server.Start(); err != nil {
		// Not fatal to the app: the panel shows the reason beside the switch, the
		// same way a managed model that will not start reports on its own row.
		a.servicesMu.Lock()
		a.peerErr = err
		a.servicesMu.Unlock()
		if a.ctx != nil {
			runtime.LogErrorf(a.ctx, "Peer-Listener starten: %v", err)
		}
		return
	}
	startedFrom := want
	a.servicesMu.Lock()
	a.peerServer = server
	a.peerStarted = &startedFrom
	a.servicesMu.Unlock()
}

// currentPeerServer is the running listener, or nil, with the start error beside
// it so the panel can say why sharing is on but not listening.
func (a *App) currentPeerServer() (*peer.Server, error) {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	return a.peerServer, a.peerErr
}

func (a *App) shutdown(ctx context.Context) {
	a.stopGateway()
	// The sharing listener is stopped before the database closes: it answers from
	// the settings snapshot and the secret store, and a request landing after the
	// store is gone would fail in a goroutine nothing is watching.
	a.servicesMu.Lock()
	peerListener := a.peerServer
	a.peerServer = nil
	a.servicesMu.Unlock()
	if peerListener != nil {
		peerListener.Stop()
	}
	// Cancelling is not enough on its own: a turn that is between two writes would
	// go on to write to a database that is about to be closed. The wait is short
	// because it is a courtesy, not a guarantee — a tool call stuck in a syscall
	// cannot be waited out.
	if engine := a.currentEngine(); engine != nil {
		if !engine.StopAllAndWait(3 * time.Second) {
			runtime.LogWarningf(ctx, "laufende Generierungen wurden nach dem Abbruch nicht rechtzeitig beendet")
		}
	}
	// Stopping the managed servers is not optional: they are child processes, and
	// a llama-server left behind holds its model in memory with nothing left in
	// the UI to stop it.
	a.stopAllManaged()
	// Before the store: closing the queue is what pauses what is running and writes its
	// rows through that store.
	a.closeHub()
	if a.store != nil {
		a.store.Close()
	}
	a.trace.Record(trace.Event{Event: trace.EvAppStop})
	a.trace.Close()
}

// ensure performs one-time initialisation. Every bound method calls it, so the
// app works even if startup has not completed yet.
func (a *App) ensure() error {
	if err := a.ensureInit(); err != nil {
		return err
	}
	a.dbMu.Lock()
	locked := a.locked
	a.dbMu.Unlock()
	if locked {
		// Every binding but the unlock screen refuses to work on a history it cannot
		// read. The screen translates this key; see api_database.go.
		return uimsg.Errorf("db.locked")
	}
	return nil
}

// ensureInit runs initialisation without requiring the database to be open. It is
// what the unlock bindings call, and the only difference from ensure.
func (a *App) ensureInit() error {
	a.initOnce.Do(func() {
		a.initErr = a.init()
	})
	return a.initErr
}

func (a *App) init() error {
	dir, err := config.DataDir()
	if err != nil {
		// No printable config directory: keep the fallback beside the working
		// directory rather than refusing to start at all.
		dir = "kichat"
	}
	a.dataDir = dir
	// Owner-only: the directory holds the encrypted database, the passphrase-wrapped key
	// beside it, the encrypted secret fallback and the log. store.Open repairs the mode
	// of an installation that predates this, since MkdirAll leaves an existing directory
	// alone.
	if err := os.MkdirAll(a.dataDir, 0o700); err != nil {
		return fmt.Errorf("Datenverzeichnis anlegen: %w", err)
	}
	a.trace = trace.New(a.dataDir)
	a.trace.Record(trace.Event{Event: trace.EvAppStart, Version: version.Version})
	// The bot check's answer is filed for whoever reads a bug report: the reply that explains a
	// refusal is otherwise shown once in a dialog and gone.
	research.SetAnswerRecorder(a.recordDuckDuckGoAnswer)

	a.dbPath = filepath.Join(a.dataDir, "kichat.db")
	if a.newKeys == nil {
		a.newKeys = dbkey.New
	}
	a.keys = a.newKeys(a.dataDir)
	// A migration interrupted between its two renames left the database under
	// another name. Putting it back first is what makes the next start the one that
	// completes the work instead of reporting a missing database.
	if err := store.RecoverMigration(a.dbPath); err != nil {
		return err
	}
	if err := a.openDatabase(); err != nil {
		a.trace.Record(trace.Event{Event: trace.EvDBOpen, Level: trace.LevelError, Kind: trace.KindOf(err)})
		return err
	}
	a.dbMu.Lock()
	dbOpen := !a.locked
	a.dbMu.Unlock()
	dbPhase := "open"
	if !dbOpen {
		dbPhase = "locked"
	}
	a.trace.Record(trace.Event{Event: trace.EvDBOpen, Phase: dbPhase, OK: &dbOpen})
	if a.locked {
		// Defaults, so the unlock screen has a language and a theme. Everything that
		// needs the history stays unbuilt until a key is available.
		a.settingsMu.Lock()
		a.settings = config.Default()
		a.settingsMu.Unlock()
		return nil
	}
	return a.finishInit()
}

// finishInit builds what needs an open database: the secret store, the settings it
// holds, and every service derived from them. The app is not usable until this has
// run, which is why the unlock path ends here too.
func (a *App) finishInit() error {
	if a.newSecrets == nil {
		a.newSecrets = secret.New
	}
	secrets, err := a.newSecrets(filepath.Join(a.dataDir, "secrets"))
	if err != nil {
		return err
	}
	a.secrets = secrets

	settings, err := config.Load(a.store, secrets)
	if err != nil {
		// A corrupt settings blob should not stop the app from starting.
		settings = config.Default()
	}

	a.settingsMu.Lock()
	a.settings = settings
	a.settingsMu.Unlock()

	a.extractor = ingest.New()
	a.installer = rt.NewInstaller(filepath.Join(a.dataDir, "runtime"))
	a.installer.OnProgress = a.recordInstallProgress
	a.upscalerInstaller = rt.NewInstaller(filepath.Join(a.dataDir, "upscalers", "realesrgan-ncnn-vulkan"))
	a.upscalerInstaller.OnProgress = a.recordUpscalerProgress
	a.upscalerBuild = images.UpscalerBuildFor
	a.sdInstaller = rt.NewInstaller(filepath.Join(a.dataDir, "sd"))
	a.sdInstaller.OnProgress = a.recordSDProgress
	a.sdBuild = images.SDRuntimeBuildFor
	a.servers = map[string]*rt.Server{}
	a.turns = chat.NewTurnState()
	a.rebuildServices(settings)
	// Sharing is off unless the user turned it on, so this does nothing on most
	// installs; see PeerSettings for why it ships that way.
	a.applyPeer(settings)
	// Callers own dbMu (init runs under initOnce, the unlock path holds it for the
	// whole switch), so this only clears the state it was waiting on.
	a.locked = false
	a.lockSetup = false
	a.lockReason = ""
	return nil
}

// startEnabledModels starts every managed model the user left switched on. It is
// what makes "the app runs the model" true across restarts: nothing else has to
// be started by hand.
func (a *App) startEnabledModels() {
	settings := a.Settings()
	for id, mm := range settings.Runtime.Models {
		if !mm.Enabled || mm.ModelPath == "" {
			continue
		}
		// A blob restored from a Mac can name an MLX model on a machine that cannot
		// run one. Skipping it keeps the launch log free of a failure for a card that
		// is not even shown; a manual start still reports the reason.
		if backendKind(settings, id) == "mlx" && !mlxAvailable() {
			continue
		}
		if err := a.startManagedModel(id); err != nil {
			// Not fatal to the app: the failure is on the entry's status, where
			// the user can read what to fix. startManagedModel records it itself.
			runtime.LogErrorf(a.ctx, "Modell %s starten: %v", id, err)
		}
	}
}

// startEnabledImages starts the managed picture server if the user asked KiChat to.
//
// It is the only place that starts it without being asked, and it is a setting rather than a
// consequence of the kind: a resident model holds the memory it was loaded into, so an app
// that loaded one on every launch because a folder was configured would be spending the
// user's VRAM on a decision they never made.
func (a *App) startEnabledImages() {
	settings := a.Settings()
	if !settings.Images.Enabled || !config.IsImageSD(settings.Images.Kind) || !settings.Images.StartWithApp {
		return
	}
	if err := a.startImageServer(); err != nil {
		// Not fatal to the app, like a managed chat model that will not start: the
		// reason lands on the row the user can read and fix.
		runtime.LogErrorf(a.ctx, "Bildserver starten: %v", err)
		a.trace.Record(trace.Event{
			Event: trace.EvServerStart, Level: trace.LevelError, Backend: "images", Kind: trace.KindOf(err),
		})
		return
	}
	yes := true
	a.trace.Record(trace.Event{Event: trace.EvServerStart, Backend: "images", OK: &yes})
}

// startManagedModel starts the server of one managed backend.
//
// The trace line is written from a deferred call, so the three ways this can fail
// before the process exists — no entry, no launcher, no projector — are recorded too.
// The error itself is classified, never copied: it can name the model's path.
func (a *App) startManagedModel(backendID string) (err error) {
	started := time.Now()
	defer func() {
		ok := err == nil
		ev := trace.Event{
			Event: trace.EvServerStart, Backend: backendID, MS: time.Since(started).Milliseconds(), OK: &ok,
		}
		if err != nil {
			ev.Level = trace.LevelError
			ev.Kind = trace.KindOf(err)
		}
		a.trace.Record(ev)
	}()
	if err := a.ensure(); err != nil {
		return err
	}
	settings := a.Settings()
	mm, ok := settings.Runtime.Models[backendID]
	if !ok {
		return uimsg.Errorf("model.notConfigured", backendID)
	}
	// MLX is not llama.cpp: its launcher is a Python environment and its model is
	// a directory, so the command line is a different program's. The two halves
	// meet at the supervisor, which is the same one for both.
	if backendKind(settings, backendID) == "mlx" {
		return a.startManagedMLX(backendID, settings, mm)
	}
	binary, err := a.llamaServerPath(settings, mm)
	if err != nil {
		return err
	}

	srv := a.serverFor(backendID, settings)
	// The projector is resolved here rather than at save time: it is a file on disk that
	// can be downloaded, moved or replaced after the model was picked, and what a start
	// loads has to be what is there now.
	projector, err := managedProjector(mm)
	if err != nil {
		return err
	}
	// The shard files llama.cpp has to be pointed at with `--shard`: a set installed whole
	// needs none, and the engram table on another disk needs one.
	shards, err := managedShards(mm, settings, a.hubDownloadDir())
	if err != nil {
		return err
	}
	// A set whose last shard is the read-from-disk engram table keeps that tensor off the
	// card: the placement counts it as absent (Resident excludes LazyBytes), and llama.cpp
	// would otherwise place it with the weights, which is the shortfall §13.1 of STORE.md
	// works out for a card sized around the pinned set.
	lazyTable := rt.LazyTableSize(mm.ModelPath, a.hubDownloadDir(), settings.Runtime.EngramDir) > 0
	// The expert placement belongs to the file, not to the entry: a count tuned for a
	// 48-layer mixture is the wrong answer for a 32-layer one, and the chat's picker
	// moves only the path. A file with no stored choice gets llama.cpp's own placement.
	experts := mm.ExpertFor(mm.ModelPath)
	// DFlash uses a separate drafter model beside the target. The drafter is found by
	// name like the projector, and a stored 0 turns speculation off without removing it.
	// Absent means undecided, so a folder with a matching drafter starts with the
	// recommendation (15 tokens); that is what makes a pick in the chat agree with the
	// panel. A missing drafter sends nothing, which is the honest answer after the helper
	// was deleted or replaced.
	draftModel := rt.MatchDrafter(mm.ModelPath)
	dflashDraft := 0
	if draftModel != "" {
		path := strings.TrimSpace(mm.ModelPath)
		drafts, decided := mm.DFlash[path]
		if !decided {
			drafts = rt.SuggestedDFlashDraftTokens
		}
		dflashDraft = drafts
		if dflashDraft == 0 {
			draftModel = ""
		}
	}
	// Multi-token prediction is per file as well, and the header decides whether the
	// flag can be used at all: `--spec-type draft-mtp` on a file without the heads is
	// not ignored, it stops the server. A stored count on a file that was replaced
	// therefore sends nothing, and an unreadable header does the same, so the model
	// loads as it would have.
	//
	// An entry nobody has written is not "off": it is undecided, and a file whose header
	// has the heads starts with the recommendation — which is what makes a pick in the chat
	// get the same numbers the panel shows. The stored 0 is the one that says off.
	// DFlash and MTP are alternatives, so an active DFlash drafter suppresses MTP: only
	// one speculative type can be sent.
	mtpDraft, mtpConfidence, mtpOverride := 0, 0.0, ""
	if dflashDraft == 0 {
		if info, err := rt.ProbeGGUF(mm.ModelPath); err == nil && info.MTP() {
			path := strings.TrimSpace(mm.ModelPath)
			drafts, decided := mm.MTP[path]
			if !decided {
				drafts = rt.SuggestMTPDraftTokens(info)
			}
			mtpDraft = drafts
			if mtpDraft > 0 {
				if floor, ok := mm.MTPConfidence[path]; ok {
					mtpConfidence = floor
				} else {
					mtpConfidence = rt.SuggestMTPConfidence(info)
				}
				// A file whose conversion kept the head tensors and dropped the count needs
				// that count back before llama.cpp will use them; the probe says so, and this
				// is the one line that carries it to the command line.
				mtpOverride = info.MTPKVOverride()
			}
		}
	}
	// Only the build this app installed is asked for its trace log. The placement
	// reading — which device, how many layers — is printed at that level and nowhere
	// else, but `-lv` is a flag an older binary a user points at may not know, and an
	// unknown argument stops the server rather than a report. A downloaded build is
	// days old and always has it; a path in BinaryPath is of unknown age.
	verboseTrace := strings.TrimSpace(settings.Runtime.BinaryPath) == ""
	opts := rt.Options{
		Binary:         binary,
		Model:          mm.ModelPath,
		MMProj:         projector,
		Shards:         shards,
		LazyTable:      lazyTable,
		Ctx:            mm.CtxSize,
		FlashAttention: mm.FlashAttention,
		CacheTypeK:     mm.CacheTypeK,
		CacheTypeV:     mm.CacheTypeV,
		Offload:        mm.Offload,
		FitTargetMiB:   mm.FitTargetMiB,
		ExpertOffload:  experts.Offload,
		ExpertLayers:   experts.Layers,
		MTPDraft:       mtpDraft,
		MTPConfidence:  mtpConfidence,
		MTPKVOverride:  mtpOverride,
		DraftModel:     draftModel,
		DFlashDraft:    dflashDraft,
		Trace:          verboseTrace,
		Parallel:       mm.Parallel,
		Extra:          rt.SplitArgs(mm.ExtraArgs),
	}
	// The card is checked before the server is asked for it: a start that hands the driver
	// more memory than the device has does not fail, it spills into system memory and takes
	// the desktop with it. The reading belongs to the launcher this start runs, not the
	// default one: a file pinned to another family has a device list the default build may
	// never report, and an empty reading would wave the start through. Only the whole-model
	// mode is refused, so only it needs the probe.
	var freeBytes int64
	if opts.Offload == rt.OffloadAll {
		freeBytes = int64(rt.FreeDeviceMemoryMiB(a.devicesFor(binary).devices)) << 20
	}
	if err := a.refuseOvercommittedCard(opts, settings, freeBytes); err != nil {
		return err
	}
	if err := srv.Start(opts); err != nil {
		return err
	}
	// The server that just came up runs the launcher that is on disk now, which
	// is what the panel's "restart the model" reminder is waiting for. A start
	// that failed leaves the reminder in place: that model is still on the old
	// build.
	a.clearInstallCompleted()
	// The catalogue and the providers' metadata describe the server that was
	// running before this one, and llama.cpp's loaded window is chosen at start:
	// switching from a model loaded at 16384 to one loaded at 4096 otherwise kept
	// the old window, and the turn was budgeted against a size the new server
	// refuses. Cheap here, and the alternative is a wrong number for 30 seconds.
	a.invalidateModels()
	return nil
}

// refuseOvercommittedCard refuses a start that asks the device for more memory than it has.
//
// The figures are the ones that froze a 20 GB card: Qwen4's 24.5 GB of weights and projector
// plus its 11.5 GB engram table is 36 GB, and the ROCm driver answers a request that size by
// spilling into system memory instead of failing, which stalls the desktop. The sum is what
// the start would place on the card — the table only when this start leaves it there — plus
// the context window the store's own placement reserves beside the weights.
//
// Only a start that puts every layer on the card is refused: the fitting mode is supposed to
// leave the rest of the model in system RAM, and refusing that would turn a slow start into
// no start. A machine that reported no device is not a full card, and a failed reading is not
// a reason to stop a start.
//
// freeBytes is the reading of the launcher this start runs, taken by the caller; reading the
// status instead answered with the default build's devices, which is a different card or none
// at all when the file is pinned to another family.
func (a *App) refuseOvercommittedCard(opts rt.Options, settings config.Settings, freeBytes int64) error {
	if opts.Offload != rt.OffloadAll {
		return nil
	}
	need := rt.CardBytes(opts.Model, opts.MMProj, opts.DraftModel, a.hubDownloadDir(), settings.Runtime.EngramDir, opts.KeepsTableOnCPU()) + hub.KVReserve
	if rt.DeviceShortfall(opts.Offload, need, freeBytes, hub.VRAMMargin) == 0 {
		return nil
	}
	return uimsg.Errorf("runtime.vramShort", gigabytes(need), gigabytes(freeBytes))
}

// gigabytes is a byte count in the unit the panel shows a device's memory in, so the two
// numbers in the refusal read as the same kind of figure.
func gigabytes(n int64) string {
	return fmt.Sprintf("%.1f GB", float64(n)/1e9)
}

// startManagedMLX starts the mlx_lm.server of one backend.
//
// The port is chosen here rather than inside Start because the argument list has
// to carry it: `mlx_lm.server` reads `--port`, unlike llama-server's supervisor-
// built list where the number is appended after Start has one. FreePort can lose
// the race between releasing the socket and the server binding it, and the
// readiness probe reports that as a failed start rather than a silent one.
func (a *App) startManagedMLX(backendID string, settings config.Settings, mm config.ManagedModel) error {
	if !mlxAvailable() {
		return uimsg.Errorf("runtime.mlxPlatform")
	}
	// What mlx_lm.server can load is a snapshot folder, and a GGUF it cannot open at
	// all. Asked before the process exists, so the wrong folder is a sentence about
	// the folder rather than a start that fails in Python's words.
	if err := rt.MLXModelRefusal(mm.ModelPath); err != nil {
		return err
	}
	port, err := rt.FreePort()
	if err != nil {
		return uimsg.Errorf("runtime.freePort", err)
	}
	binary, args, err := a.mlxLauncher(settings, mm, port)
	if err != nil {
		return err
	}
	srv := a.serverFor(backendID, settings)
	err = srv.Start(rt.Options{
		Binary:   binary,
		Args:     args,
		Model:    strings.TrimSpace(mm.ModelPath),
		ModelDir: true,
		// The server's own health route: it answers 200 once the generation
		// thread is alive, which is before the weights are resident. A start
		// therefore means "the process answers", and the first request pays the
		// load — which is the server's design, not something a probe can see past.
		ReadyPath: "/health",
		Label:     rt.MLXLabel,
		Port:      port,
	})
	if err == nil {
		a.invalidateModels()
	}
	return err
}

// mlxLauncher resolves the program and its argument list: the user's own
// mlx_lm.server when they named one, otherwise the Python inside the environment
// KiChat installed. An absent environment is a refusal, not a fallback to a system
// package: installing a different mlx-lm behind the user's back is the one thing a
// managed runtime must not do.
func (a *App) mlxLauncher(settings config.Settings, mm config.ManagedModel, port int) (string, []string, error) {
	opts := rt.MLXOptions{ModelDir: strings.TrimSpace(mm.ModelPath), Port: port}
	if mm.MLX != nil {
		opts.KVBits = mm.MLX.KVBits
		opts.PrefillStep = mm.MLX.PrefillStep
		opts.MaxTokens = mm.MLX.MaxTokens
		opts.DraftModel = mm.MLX.DraftModel
		opts.ChatTemplate = mm.MLX.ChatTemplate
		opts.TrustRemoteCode = mm.MLX.TrustRemoteCode
	}
	opts.Extra = rt.SplitArgs(mm.ExtraArgs)
	if server := strings.TrimSpace(settings.Runtime.MLX.ServerPath); server != "" {
		return server, rt.MLXArgs(opts), nil
	}
	python, ok := rt.MLXVenvPython(rt.MLXVenvDir(a.dataDir))
	if !ok {
		return "", nil, uimsg.Errorf("runtime.mlxNotInstalled")
	}
	return python, rt.MLXModuleArgs(opts), nil
}

// backendKind names the kind of one configured backend, empty when the id is not
// configured. It is the question the start path and the status rows both ask.
func backendKind(settings config.Settings, id string) string {
	for _, b := range settings.Backends {
		if b.ID == id {
			return b.Kind
		}
	}
	return ""
}

// mlxAvailable reports whether this build runs on a machine MLX supports at all.
func mlxAvailable() bool { return rt.MLXSupported(goruntime.GOOS, goruntime.GOARCH) }

// invalidateModels drops the model catalogue and every provider's cached metadata, so the
// next listing describes the server that is running now. It is a no-op before the services
// exist — a start that happens that early has no catalogue to be wrong about.
func (a *App) invalidateModels() {
	if registry := a.currentRegistry(); registry != nil {
		registry.Invalidate()
	}
}

// managedShards names the shard files a start has to point llama.cpp at, `--shard`: the
// ones that are not beside the model.
//
// llama.cpp loads a split set's other shards from the first shard's directory itself, so a
// set installed whole needs nothing here. What it cannot find is a file kept elsewhere —
// Qwen4's 11.5 GB engram table, installed under Runtime.EngramDir when that names a folder
// — and naming it is what that folder is for: the same repository layout, under the other
// root. That layout is rt.EngramCounterpart's rule, shared with the folder scan rather than
// spelled a second time here. A set in neither place stops the start here, by name, rather
// than after the weights have taken twenty seconds to load.
func managedShards(mm config.ManagedModel, settings config.Settings, modelsRoot string) ([]string, error) {
	model := strings.TrimSpace(mm.ModelPath)
	prefix, index, count, ok := rt.SplitShard(filepath.Base(model))
	if !ok {
		return nil, nil
	}
	shards := make([]string, 0, count-1)
	for i := 1; i <= count; i++ {
		if i == index {
			continue
		}
		name := rt.ShardName(prefix, i, count)
		if _, err := os.Stat(filepath.Join(filepath.Dir(model), name)); err == nil {
			continue
		}
		// The same repository layout under the engram folder, which is where the store
		// installs that file when the setting names one. Empty means there is no second
		// place to look — no folder is set, or this model is outside the store's own — and
		// then the set has to stay together.
		counterpart := rt.EngramCounterpart(modelsRoot, filepath.Dir(model), settings.Runtime.EngramDir)
		if counterpart != "" {
			elsewhere := filepath.Join(counterpart, name)
			if _, err := os.Stat(elsewhere); err == nil {
				shards = append(shards, elsewhere)
				continue
			}
		}
		// A publisher that keeps one shared table in `ngram/` or `engram/` names it
		// differently from the shard; llama.cpp's --shard/--ple takes that file directly.
		if i == count {
			if table, _, ok := rt.EngramTable(model, modelsRoot, settings.Runtime.EngramDir); ok {
				shards = append(shards, table)
				continue
			}
		}
		if counterpart == "" {
			return nil, uimsg.Errorf("runtime.shardMissing", name)
		}
		return nil, uimsg.Errorf("runtime.shardMissing", filepath.Join(counterpart, name))
	}
	return shards, nil
}

// managedProjector resolves the multimodal projector for a managed model: the file the
// user named, or the one sitting beside the model when they named none.
//
// A detected file is deliberately *not* written back into the settings. An empty field
// keeps meaning "whatever is beside the model", so a projector replaced by another quant
// — or a whole model folder moved with its projector — is picked up on the next start
// without anyone clearing a stale path first.
func managedProjector(mm config.ManagedModel) (string, error) {
	if named := strings.TrimSpace(mm.MMProj); named != "" {
		// Named but unusable. llama-server would load the whole language model first and
		// only then fail to open the projector, so the answer belongs here, where the
		// sentence can name what the user typed — and say which of the two things is
		// wrong with it, since a path that is there but is a folder sends the reader
		// looking for a file they can see.
		info, statErr := os.Stat(named)
		if statErr != nil {
			return "", uimsg.Errorf("runtime.mmprojMissing", named)
		}
		if info.IsDir() {
			return "", uimsg.Errorf("runtime.mmprojIsFolder", named)
		}
		return named, nil
	}
	return rt.MatchProjector(strings.TrimSpace(mm.ModelPath)), nil
}

// projectorReading is what a status row says about the projector: the file a start would
// load, and whether the app found it beside the model rather than being given it.
//
// An empty path is the honest answer for a text-only model, and it is one the panel says
// out loud — a model that cannot see is worth knowing before an image is attached to a
// turn, since the failure otherwise arrives as the server's own 500.
func projectorReading(mm config.ManagedModel) (path string, detected bool) {
	if named := strings.TrimSpace(mm.MMProj); named != "" {
		return named, false
	}
	found := rt.MatchProjector(strings.TrimSpace(mm.ModelPath))
	return found, found != ""
}

// buildPair is the release source and build family one start runs on: the two values
// that together name an installed launcher.
type buildPair struct {
	dist   rt.Distribution
	family string
	// ternary is set when the file's own tensor table forced dist: not a preference
	// anyone can override with a launcher of unknown provenance.
	ternary bool
}

// defaultPair is the runtime Settings names, which every file without a pin runs on.
func defaultPair(settings config.Settings) buildPair {
	return buildPair{
		dist:   distributionFor(settings),
		family: installAccelerator(settings.Runtime.Accelerator, rt.AcceleratorCPU),
	}
}

// pairFor is the pair one managed model starts on: the family its file pins, otherwise
// the one in Settings; and on the source in Settings, unless the file is ternary — those
// weights are stored in the fork's private quantisation types, which mainline llama.cpp
// refuses to load, so the source is a fact about the file rather than a preference.
func pairFor(settings config.Settings, mm config.ManagedModel) buildPair {
	pair := defaultPair(settings)
	if family := strings.TrimSpace(mm.RuntimeFor(mm.ModelPath)); family != "" {
		pair.family = family
	}
	if info, err := rt.ProbeGGUF(mm.ModelPath); err == nil && info.Ternary {
		pair.dist = resolvedDistribution(config.DistPrism)
		pair.ternary = true
	}
	return pair
}

// adoptInstalledPair reports whether a build downloaded for one pair should be recorded as
// the default. It is the default pair's own download when nothing else answers it — the
// same build the picker's button fetches — so the tag, the status and the update comparison
// have to see it. A pinned or ternary-forced pair is one file's runtime instead: adopting it
// would move every other model onto the family that file asked for.
func adoptInstalledPair(settings config.Settings, pair buildPair) bool {
	def := defaultPair(settings)
	return pair.dist.ID == def.dist.ID && pair.family == def.family
}

// adoptRule answers, against the settings as they stand now, whether a build that has just
// finished downloading becomes the default. It is a question for the end of the download,
// not its start: an archive takes minutes, and a default the user changed while it ran must
// not be put back to the family that was fetched before the change.
type adoptRule func(config.Settings) bool

// adoptAlways is the picker's own download: the user named that build, so it is the build
// the app runs from then on even if the pickers were changed while it downloaded.
func adoptAlways(config.Settings) bool { return true }

// adoptIfStillDefault is one model row's download: it becomes the default only while the
// pair it was fetched for is still the pair Settings names. Otherwise the file's build is
// on disk where its pin looks, and the default the user moved to stays where they put it.
func adoptIfStillDefault(pair buildPair) adoptRule {
	return func(settings config.Settings) bool { return adoptInstalledPair(settings, pair) }
}

// pairPublished reports whether the pair's source publishes that family on this
// platform. A value the source does not have — OpenVINO under the fork, ROCm on macOS —
// is refused with its own sentence rather than reported as a missing download.
func pairPublished(pair buildPair) bool {
	return slices.Contains(pair.dist.PublishedAccelerators(goruntime.GOOS, goruntime.GOARCH), pair.family)
}

// customBinaryAnswers reports whether the launcher the user supplied is what a start of
// this file runs. A custom path belongs to no family, so it answers every file that pins
// none — but not a ternary file, whose weights need the fork's kernels and which no
// supplied path can be known to carry, and not a file with a pin, which is the more
// specific instruction of the two.
func customBinaryAnswers(settings config.Settings, mm config.ManagedModel, pair buildPair) bool {
	return strings.TrimSpace(settings.Runtime.BinaryPath) != "" &&
		strings.TrimSpace(mm.RuntimeFor(mm.ModelPath)) == "" &&
		!pair.ternary
}

// launcherProblem is why no launcher answers a pair; the zero value is a resolved one.
// It is an enum rather than an i18n key so both callers name the condition literally —
// the dictionary's own check requires an emission it can see in the source.
type launcherProblem int

const (
	launcherUnpublished launcherProblem = iota + 1
	launcherMissing
)

// resolvedLauncher is what a start of one file runs, or the refusal when nothing installed
// answers its pair.
type resolvedLauncher struct {
	binary  string
	tag     string
	problem launcherProblem
}

// resolveLauncher answers one file's pair once, for both the start and the status row.
func (a *App) resolveLauncher(settings config.Settings, mm config.ManagedModel, pair buildPair) resolvedLauncher {
	if customBinaryAnswers(settings, mm, pair) {
		return resolvedLauncher{binary: strings.TrimSpace(settings.Runtime.BinaryPath)}
	}
	if !pairPublished(pair) {
		return resolvedLauncher{problem: launcherUnpublished}
	}
	if tag, binary := a.managedLauncherFor(settings, pair); tag != "" {
		return resolvedLauncher{binary: binary, tag: tag}
	}
	return resolvedLauncher{problem: launcherMissing}
}

// llamaServerPath resolves the launcher a start of one managed model runs: the user's
// own copy when it answers the file, otherwise the build the installer fetched for the
// pair this file runs on.
func (a *App) llamaServerPath(settings config.Settings, mm config.ManagedModel) (string, error) {
	pair := pairFor(settings, mm)
	resolved := a.resolveLauncher(settings, mm, pair)
	switch resolved.problem {
	case launcherUnpublished:
		return "", uimsg.Errorf("runtime.buildUnpublished", pair.dist.ID, pair.family)
	case launcherMissing:
		return "", uimsg.Errorf("runtime.buildNotInstalled", pair.dist.ID, pair.family)
	}
	return resolved.binary, nil
}

// managedLauncher resolves the build a managed start would run for the selected
// source, and is the one place that answers "which build is installed".
//
// The recorded build is preferred over the newest one. Install writes the tag of
// what it just fetched, and that is the build the picker shows; falling straight
// through to Find's newest would run a different family than the panel names the
// moment two families are installed. A tag whose directory is gone falls back, so
// a deleted build is not a dead end.
//
// A recorded tag of the *other* source or the *other* family does not count:
// upstream's `b11541-cpu` is not a build the fork's selection can run, and a Vulkan
// build is not what a saved ROCm choice asked for. Measured: selecting ROCm over an
// installed Vulkan build kept starting Vulkan, because the recorded `…-vulkan`
// directory passed the source test while its family was never compared. Switching
// either picker and saving therefore does not keep running the launcher the switch
// moved away from — it says no build is installed until one is, which is what the
// download button next to the picker is for.
//
// The status the panel reads and the update comparison go through here too, so the
// build the panel names, the build an update is weighed against, and the build a
// start runs cannot be three different answers. Reading Find's newest for the panel
// while a start ran the recorded tag was exactly that: when the two disagreed, the
// header showed the build that was on disk while the start ran the older one the
// settings still named — and an update the newer build already was could never be
// offered.
func (a *App) managedLauncher(settings config.Settings) (tag, binary string) {
	return a.managedLauncherFor(settings, defaultPair(settings))
}

// managedLauncherFor resolves the build one pair runs on: the recorded build when it
// belongs to that source and family, otherwise the newest installed one of the pair.
// The recorded tag is preferred rather than always taking Find's newest, because Install
// writes the tag of what it just fetched and that is the build the picker shows; a tag
// of the other source or family does not count, which is what keeps a switch from
// silently running the launcher it moved away from.
func (a *App) managedLauncherFor(settings config.Settings, pair buildPair) (tag, binary string) {
	if recorded := strings.TrimSpace(settings.Runtime.Tag); pair.dist.VariantOfDir(recorded) == pair.family {
		if path, ok := a.installer.Launcher(recorded); ok {
			return recorded, path
		}
	}
	return a.installer.Find(pair.dist, pair.family)
}

// serverFor returns the supervisor of one backend, creating it if needed.
func (a *App) serverFor(backendID string, settings config.Settings) *rt.Server {
	a.serversMu.Lock()
	defer a.serversMu.Unlock()
	if a.servers == nil {
		a.servers = map[string]*rt.Server{}
	}
	srv, ok := a.servers[backendID]
	if !ok {
		srv = rt.NewServer(backendID)
		// The id is captured rather than read back from the status: the handler
		// outlives the settings snapshot it was created from.
		id := backendID
		srv.SetStateHandler(func(st rt.Status) { a.onManagedState(id, st) })
		a.attachServerLog(srv, "llama", backendID)
		a.servers[backendID] = srv
	}
	srv.SetReadyTimeout(time.Duration(settings.Runtime.ReadySeconds) * time.Second)
	return srv
}

// onManagedState follows a managed server's address into its backend entry.
//
// A managed server listens on a port chosen when it starts, so the backend the
// user set up cannot hold its address in advance: it has to be written when the
// server is up, and persisted, so the row in Settings and the chat's registry
// both name the server that is actually running. Nothing happens on the way down:
// the address stays as the last one, and the health check reports what it finds.
func (a *App) onManagedState(backendID string, st rt.Status) {
	if st.State != rt.StateRunning || st.URL == "" {
		return
	}
	a.settingsMu.Lock()
	changed := false
	for i := range a.settings.Backends {
		if a.settings.Backends[i].ID != backendID {
			continue
		}
		if a.settings.Backends[i].BaseURL != st.URL || !a.settings.Backends[i].Enabled {
			a.settings.Backends[i].BaseURL = st.URL
			a.settings.Backends[i].Enabled = true
			changed = true
		}
	}
	// Cloned under the lock, and it is the whole point: this function persists the
	// settings, which marshals the value, and marshalling a shallow copy would walk the
	// live maps while the next setter writes them — the managed-model map most of all,
	// since SetManagedModel is what a save does. See config.Settings.Clone.
	settings := a.settings.Clone()
	a.settingsMu.Unlock()
	if !changed {
		return
	}
	if err := a.sanitize(settings).Save(a.store); err != nil {
		runtime.LogErrorf(a.ctx, "Adresse des laufenden Servers speichern: %v", err)
	}
	a.rebuildServices(settings)
}

// versionFor returns the version a llama-server reports, asking it once per path.
//
// An empty answer means the binary could not be read — a damaged download, a
// launcher that hangs, a path that is no longer there. That is kept as "no answer"
// rather than raised: which version is installed is not something a user can act
// on, the reason goes to the log, and the panel says unknown.
func (a *App) versionFor(binary string) string {
	if strings.TrimSpace(binary) == "" {
		return ""
	}
	a.versionMu.Lock()
	version, known := a.versions[binary]
	a.versionMu.Unlock()
	if known {
		return version
	}

	// Long enough for a cold binary on a slow disk, short enough that a launcher
	// which cannot start does not hold a status call open.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	version, err := rt.BinaryVersion(ctx, binary)
	if err != nil {
		version = ""
		if a.ctx != nil {
			runtime.LogWarningf(a.ctx, "Version von %s nicht lesbar: %v", binary, err)
		}
	}

	a.versionMu.Lock()
	if a.versions == nil {
		a.versions = map[string]string{}
	}
	a.versions[binary] = version
	a.versionMu.Unlock()
	return version
}

// forgetVersions drops the cached version readings. Saving settings is what calls
// it: the binary may have been replaced, and the refresh control next to the
// backends is where a user says "look again".
//
// The device readings go with them: they are the same kind of answer about the
// same process, and a save is the moment the launcher may have become a different
// build — one with an accelerator where the last had none.
func (a *App) forgetVersions() {
	a.versionMu.Lock()
	a.versions = map[string]string{}
	a.versionMu.Unlock()
	a.deviceMu.Lock()
	a.deviceCache = map[string]deviceReading{}
	a.deviceMu.Unlock()
}

// cachedUpdate returns the last release lookup, and whether one was made at all.
func (a *App) cachedUpdate() RuntimeUpdate {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	return a.update
}

// setUpdate records one release lookup. An empty reading means "not checked", which
// is what a user-supplied launcher gets: there is nothing on disk this app installed
// to compare a published build against.
func (a *App) setUpdate(reading RuntimeUpdate) {
	a.updateMu.Lock()
	a.update = reading
	a.updateMu.Unlock()
}

// deviceReading is one cached `--list-devices` answer: the devices, why they could
// not be read, and — when there are none — the shared objects the build's own
// accelerator backend cannot resolve.
//
// The three are kept apart because "this build uses no GPU", "this build did not
// answer" and "this build cannot load its backend here" are different things to a
// user: the first is a working CPU setup, the second is a launcher to look at, and
// the third has a cause worth naming.
type deviceReading struct {
	devices []rt.Device
	// missingLibs is what the loader cannot give the accelerator backend, e.g.
	// "libamdhip64.so.7" for a ROCm 10 build on a ROCm 5.7 machine. It is read only
	// when the device list came back empty, which is the only case where it says
	// anything.
	missingLibs []string
	err         string
}

// devicesFor returns the compute devices a launcher reports, asking it once per
// path. Neither list is ever nil, because the panel reads them as arrays.
func (a *App) devicesFor(binary string) deviceReading {
	if strings.TrimSpace(binary) == "" {
		return deviceReading{devices: []rt.Device{}, missingLibs: []string{}}
	}
	a.deviceMu.Lock()
	reading, known := a.deviceCache[binary]
	a.deviceMu.Unlock()
	if known {
		return reading
	}

	// Long enough for a cold binary on a slow disk, short enough that a launcher
	// which cannot start does not hold a status call open.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	devices, err := rt.BinaryDevices(ctx, binary)
	reading = deviceReading{devices: devices, missingLibs: []string{}, err: ""}
	if err != nil {
		reading.devices, reading.err = []rt.Device{}, err.Error()
		if a.ctx != nil {
			runtime.LogWarningf(a.ctx, "Geräte von %s nicht lesbar: %v", binary, err)
		}
	} else if len(devices) == 0 {
		// A build that answered "no devices" has said everything it is going to
		// say: a backend that failed to load is not an error to llama.cpp, it just
		// is not there. The loader's own dependency check is where the reason is,
		// and it is what tells a ROCm 10 build apart from a ROCm 5.7 machine.
		reading.missingLibs = rt.MissingLibraries(ctx, filepath.Dir(binary))
		if a.ctx != nil && len(reading.missingLibs) > 0 {
			runtime.LogWarningf(a.ctx, "Backend von %s nicht ladbar: %s fehlen",
				binary, strings.Join(reading.missingLibs, ", "))
		}
	}

	a.deviceMu.Lock()
	if a.deviceCache == nil {
		a.deviceCache = map[string]deviceReading{}
	}
	a.deviceCache[binary] = reading
	a.deviceMu.Unlock()
	return reading
}

// adoptManagedAddresses restores the address of every backend whose model the app
// is running itself.
//
// A managed server picks its port when it starts, and it is the app that writes
// the address it settled on into the backend entry. A settings view opened before
// that start still holds the previous one, so its Save would put a dead address
// back and the running model would look unreachable until it was started again.
// While the app owns the server it owns the address, so the field is restored here
// rather than trusted from the caller. Nothing happens for a backend the app is not
// running, which is where a hand-started server's address belongs to the user.
func (a *App) adoptManagedAddresses(s config.Settings) config.Settings {
	a.serversMu.Lock()
	defer a.serversMu.Unlock()
	for i := range s.Backends {
		srv := a.servers[s.Backends[i].ID]
		if srv == nil {
			continue
		}
		st := srv.Status()
		if st.State != rt.StateRunning || st.URL == "" {
			continue
		}
		s.Backends[i].BaseURL = st.URL
		s.Backends[i].Enabled = true
	}
	return s
}

// stopAllManaged stops every server the app started.
func (a *App) stopAllManaged() {
	a.serversMu.Lock()
	servers := make([]*rt.Server, 0, len(a.servers))
	for _, srv := range a.servers {
		servers = append(servers, srv)
	}
	a.serversMu.Unlock()
	for _, srv := range servers {
		if err := srv.Stop(); err != nil {
			// The program's own name: this map holds the chat backends' llama-server
			// *and* the picture server, and "llama-server beenden" about a failed
			// sd-server would send a reader looking at the wrong process.
			runtime.LogErrorf(a.ctx, "%s beenden: %v", srv.Program(), err)
		}
	}
}

// managedStatus is one managed entry as the UI asks for it.
type managedStatus struct {
	BackendID string    `json:"backendId"`
	Running   bool      `json:"running"`
	Status    rt.Status `json:"status"`
	Model     string    `json:"model"`
}

// rebuildServices (re)creates the objects that depend on settings.
//
// It runs under servicesMu because a bound method may be reading one of them on
// another goroutine — that is what makes it safe to reach them through the
// accessors below. The engine it installs shares a.turns with the one it replaces,
// so a reply that is streaming right now keeps its claim on its chat: Stop still
// finds it and a second message is still refused.
func (a *App) rebuildServices(settings config.Settings) {
	registry := llm.NewRegistry(settings.Backends, peer.ProviderFor)
	chain := research.NewChain(a.store, research.Options{
		ProviderOrder: settings.Search.ProviderOrder,
		BraveAPIKey:   settings.Search.BraveAPIKey,
		Country:       settings.Search.Country,
		SearchLang:    settings.Search.SearchLang,
		ResultCount:   settings.Search.ResultCount,
		ExtraSnippets: settings.Search.ExtraSnippets,
		CacheMinutes:  settings.Search.CacheMinutes,
	}, "")
	// The sentences this package writes into a tool result or an error follow the window's
	// language (config.ModelLanguage), and the supplier is read per call so a save reaches
	// the next search rather than the next restart.
	chain.Lang = func() string { return a.Settings().Language }
	// A DuckDuckGo refusal that carries a solvable check is shown rather than only reported: the
	// error keeps its classification, and this is how the window hears about it without the
	// research package knowing what a window is.
	chain.SetChallengeHandler(func(challenge research.Challenge) {
		a.emit(events.SearchChallenge, challenge)
	})

	scraper := research.NewScraper(a.store, research.ScrapeOptions{
		MaxBytes:          settings.Search.ScrapeMaxBytes,
		Timeout:           time.Duration(settings.Search.ScrapeTimeoutSeconds) * time.Second,
		RespectRobots:     settings.Search.ScrapeRespectRobots,
		AllowPrivateHosts: settings.Search.ScrapeAllowPrivateHosts,
		CacheHours:        settings.Search.ScrapeCacheHours,
	}, a.extractor.PDFExtractorFunc())
	// Same rule as the chain above: the scraper words a refusal in the window's language.
	scraper.Lang = func() string { return a.Settings().Language }
	// And so does the extractor: an attachment's warnings are read in the row it is listed in.
	a.extractor.Lang = func() string { return a.Settings().Language }

	// The image backend is built from the same snapshot. Off means nil, and nil is
	// what removes generate_image from the model's tool list rather than leaving a
	// tool that can only ever fail.
	var imageProvider images.Provider
	if settings.Images.Enabled {
		imageProvider = a.newImageProvider(settings, a.runningImageServerURL())
	}
	toolService := tools.New(a.store, chain, scraper)
	toolService.Images = imageProvider
	toolService.Settings = a.Settings
	// The same size rule the attachment path uses, so a document is inlined or
	// indexed by its size and not by how it arrived.
	toolService.IndexThreshold = AutoIndexThreshold
	// A draw is watched and stoppable wherever it starts. The tool path registers itself here
	// (under the message the call belongs to, which is the row the view shows it on); a redraw
	// registers in RegenerateImage under its attachment. One registry, so one Stop works for
	// a picture that does not exist yet as well as for one that does.
	toolService.Draws = a.registerDraw
	toolService.Progress = a.reportDrawProgress
	toolService.Caption = a.captionImage
	toolService.TryDraw = a.tryDraw
	// A change to a project folder stops here and asks the person at the window; see
	// api_changes.go. It is set on every rebuild because the rebuilt service is the one
	// the engine gets, and a service without a confirmer refuses every change.
	toolService.Confirm = a.confirmChange
	// A nil turns is only possible before init has run; NewEngineWithState makes its
	// own in that case, so a half-initialised app cannot panic here.
	engine := chat.NewEngineWithState(a.store, registry, toolService, a.Settings, a.emit, a.turns)

	a.servicesMu.Lock()
	engine.Trace = a.trace
	toolService.Trace = a.trace

	a.registry, a.chain, a.scraper, a.toolSvc, a.engine = registry, chain, scraper, toolService, engine
	a.imageProvider = imageProvider
	a.servicesMu.Unlock()

	// Servers survive a settings save: rebuilding services must not restart a
	// model that is already loaded, it only updates the settings each one runs
	// with. So this creates the supervisors that are missing and touches nothing
	// else.
	for id, mm := range settings.Runtime.Models {
		if mm.Enabled || mm.ModelPath != "" {
			a.serverFor(id, settings)
		}
	}
}

// currentEngine is the engine in use, read under the lock that guards it.
func (a *App) currentEngine() *chat.Engine {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	return a.engine
}

// currentRegistry is the provider registry in use.
func (a *App) currentRegistry() *llm.Registry {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	return a.registry
}

// newImageProvider builds the backend the settings select.
//
// Three kinds, one settings section: the difference is where the work happens, not what the
// panel configures. The server kind contacts an HTTP endpoint the user runs, the two local
// kinds run their binary, and the hosted kind calls build.nvidia.com. Everything downstream —
// the tool, the recipe, the attachment — is written against images.Provider and cannot tell
// them apart, which is what makes this a switch rather than a second feature.
//
// The CLI fields are named one per flag and are passed straight through, empty ones omitted,
// so "which files does this pipeline load" is answered by the same panel that names them. The
// extra arguments go through rt.SplitArgs, the shell-free splitter the managed llama.cpp
// server already uses: this text is a command line the user typed, and the one thing the app
// must never do with it is hand it to a shell. CPU offload travels beside them as a typed
// switch rather than as text, because a user flips it per model and a checkbox says that
// better than remembering a flag.
func (a *App) newImageProvider(settings config.Settings, serverURL string) images.Provider {
	// The hosted kind answers with no local process at all, so its one prerequisite is a
	// key: without one the provider is nil and the tool disappears, which is the same
	// honest state a stopped managed server produces rather than a tool that can only fail.
	// Every provider words its own failures, so each one is told which language to write
	// them in. WithLang returns the provider unchanged, so this stays one expression per kind.
	lang := func() string { return a.Settings().Language }
	if config.IsImageNIM(settings.Images.Kind) {
		key := a.imageAPIKey(settings)
		if key == "" {
			return nil
		}
		return images.WithLang(
			images.NewNIM("images", "NVIDIA NIM", images.NIMBaseURL, key, settings.Images.NIMModel), lang)
	}
	if config.IsImageCLI(settings.Images.Kind) {
		return images.WithLang(imageCLI(settings), lang)
	}
	if config.IsImageSD(settings.Images.Kind) {
		// The server KiChat runs itself, while it runs. Stopped, there is no provider at
		// all — and that is the honest state rather than a technicality: a backend that
		// could only answer with "nothing is listening" would put a tool in front of the
		// model that costs a wasted round every time it is called. The panel says so where
		// the Start button is, and starting the server is what brings the tool back, with
		// no restart of the app: the services are rebuilt on every state change.
		//
		// The address is the running server's own rather than the stored BaseURL. A port
		// is picked when the process starts, and the one field that could hold a stale
		// address must not become a way to draw from somebody else's server —
		// 127.0.0.1:1234 is sd-server's own default *and* LM Studio's.
		if strings.TrimSpace(serverURL) == "" {
			return nil
		}
		return images.WithLang(
			images.NewSDWebUI("images", "sd-server", serverURL, settings.Images.APIKey), lang)
	}
	return images.NewSDWebUI("images", "Stable Diffusion WebUI",
		settings.Images.BaseURL, settings.Images.APIKey)
}

// imageAPIKey resolves the credential an image backend draws with.
//
// The hosted kind reads the *NVIDIA backend's* key and nothing else. Its field in the panel is
// the one the user already pasted in the Backends tab, so there is a single token to rotate;
// and the image section's own stored value is not a candidate, because it is the WebUI's
// "user:pass" — sending that pair as a bearer token would produce a 401 from a setup that
// looks configured. The local kinds read nothing here: their credential is that same pair.
func (a *App) imageAPIKey(settings config.Settings) string {
	if !config.IsImageNIM(settings.Images.Kind) {
		return strings.TrimSpace(settings.Images.APIKey)
	}
	if a.secrets == nil {
		return ""
	}
	// Found by *kind* rather than by the id "nvidia": the id is the user's to change, and a
	// row they added themselves (a second account, a self-hosted NIM container on another
	// port) is the same vendor and the same key format. The first row of that kind holding a
	// stored key is what a chat draw would use, so it is what a picture uses.
	for _, backend := range settings.Backends {
		if backend.Kind != "nvidia" {
			continue
		}
		if key, ok := a.secrets.Get(llm.BackendAPIKeyName(backend.ID)); ok {
			if trimmed := strings.TrimSpace(key); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// imageCLI builds the local-build client the *two* local kinds are described by: the
// one-shot program, and the server KiChat starts from the same folder and the same model
// set. One constructor for both, because everything but the lifetime is the same object —
// which is what makes the server's command line the model half of the CLI's own (see
// images.ServerSpec).
func imageCLI(settings config.Settings) *images.CLI {
	return images.NewCLI("images", "sd-cli", settings.Images.CLIBinary,
		images.ModelFiles{
			Model:          settings.Images.CLIModel,
			DiffusionModel: settings.Images.CLIDiffusionModel,
			VAE:            settings.Images.CLIVAE,
			LLM:            settings.Images.CLILLM,
			ClipL:          settings.Images.CLIClipL,
			ClipG:          settings.Images.CLIClipG,
			T5XXL:          settings.Images.CLIT5XXL,
		}, images.Options{
			// Where the program is, when the user pointed KiChat at the folder a
			// release archive unpacked into. The executable is found inside it, so
			// the path nobody has to type is the one nobody can get wrong.
			Folder: settings.Images.CLIFolder,
			// A mode, and the only one this app models itself: the rest of a moving
			// command line's surface stays in the user's own arguments.
			OffloadToCPU: settings.Images.CLIOffloadToCPU,
			Extra:        rt.SplitArgs(settings.Images.CLIExtraArgs),
			// A large second pass is exactly the draw whose latent a small card can
			// sample but not decode in one piece, so the tiling switches belong here
			// with the other load-time options rather than in the extra arguments.
			VaeTiling:   settings.Images.CLIVaeTiling,
			VaeTileSize: settings.Images.CLIVaeTileSize,
			// The profile of the configured model set, so Health can name a missing part by
			// role instead of failing on the first draw with the model already loaded.
			Pipeline: images.PipelineFor(settings.Images.Pipeline, settings.Images.CLIDiffusionModel),
		})
}

// --- the managed picture server ---------------------------------------------

// imageServerID keys the supervised picture server in a.servers. It is not a backend
// id, and nothing that iterates Backends sees it; the map is keyed by string only
// because one supervisor per thing is all the app ever needs.
const imageServerID = "images"

// captionImage asks the turn's own model for the caption a caption-trained image model
// draws from.
//
// The backend and model come from the tool context rather than from a field on the app,
// because two chats can be drawing at once and the service outlives a turn. The provider
// is resolved through the registry that is current at call time for the same reason the
// image backend is rebuilt on every settings change: a save takes effect on the next call,
// not on the next start.
//
// A failure here is never a failed draw — the tool falls back to the user's own request —
// so the errors are plain and meant to be read in a tool result.
func (a *App) captionImage(ctx context.Context, req images.CaptionRequest) (images.CaptionResult, error) {
	turn, ok := tools.TurnFrom(ctx)
	if !ok {
		return images.CaptionResult{}, uimsg.Errorf("image.noCaptionModel")
	}
	provider, ok := a.currentRegistry().Provider(turn.BackendID)
	if !ok {
		return images.CaptionResult{}, uimsg.Errorf("model.backendUnavailable", turn.BackendID)
	}
	return chat.Caption(ctx, provider, turn.ModelID, req)
}

// attachServerLog gives a supervisor the file its program's whole output is kept in.
//
// The panel shows twelve lines and the failure message quotes six, which is right for
// a status row and wrong for a crash: llama.cpp's abort handler adds a twenty-frame
// backtrace after the line that explains the abort. The file holds all of it, so the
// row can name something that outlives the row. Failing to open it is a warning, not
// a failed start: the server works without it.
func (a *App) attachServerLog(srv *rt.Server, program, id string) {
	if a.dataDir == "" {
		return
	}
	path := a.serverLogPath(program, id)
	if err := srv.SetServerLog(path); err != nil {
		runtime.LogWarningf(a.ctx, "Serverprotokoll %s anlegen: %v", path, err)
	}
}

// serverLogPath names that file inside the data directory. The id is sanitised
// because it reaches this from saved settings, and a separator in it would put the
// file outside the directory that is allowed to hold it.
func (a *App) serverLogPath(program, id string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, id)
	return filepath.Join(a.dataDir, program+"-"+safe+".log")
}

// imageServerFor returns the supervisor of the managed picture server, creating it if
// this is the first time it is needed.
func (a *App) imageServerFor() *rt.Server {
	a.serversMu.Lock()
	defer a.serversMu.Unlock()
	if a.servers == nil {
		a.servers = map[string]*rt.Server{}
	}
	srv, ok := a.servers[imageServerID]
	if !ok {
		srv = rt.NewServer(imageServerID)
		srv.SetStateHandler(a.onImageServerState)
		a.attachServerLog(srv, "sd", imageServerID)
		a.servers[imageServerID] = srv
	}
	// A diffusion model plus its VAE and text encoder is several gigabytes, and the CLI
	// kind pays exactly that load on every single picture — which is why its own bound
	// is half an hour. A start is given the same patience for the same reason.
	srv.SetReadyTimeout(images.DefaultServerReadyTimeout)
	return srv
}

// runningImageServerURL is the address of the supervised server, empty when it is not
// running. It is read when the picture backend is built, so a draw can only ever reach a
// server this app is really running.
func (a *App) runningImageServerURL() string {
	srv := a.existingServer(imageServerID)
	if srv == nil {
		return ""
	}
	st := srv.Status()
	if st.State != rt.StateRunning {
		return ""
	}
	return st.URL
}

// onImageServerState rebuilds the services on every state change.
//
// That is what makes the *tool* follow the process: generate_image is offered only while a
// backend can answer it, so a stop takes the tool away and a start brings it back without a
// restart of the app.
//
// The address is deliberately *not* written into the settings, which is where this differs
// from the managed chat models' own handler. There the address belongs to the backend that
// server serves, so adopting it is exactly how the entry comes to name the running process;
// here ImageSettings.BaseURL is the address of the *other* picture backend, and adopting a
// chosen port into it would rewrite the user's WebUI address as a side effect of running a
// local program. Nothing here needs it: the provider is built from the running server's own
// URL (newImageProvider), which is also what keeps a stale address from ever being drawn
// from, and the panel's row shows that URL out of the process status.
func (a *App) onImageServerState(rt.Status) {
	a.rebuildServices(a.Settings())
}

// startImageServer starts the managed picture server, or restarts it when it is already
// running.
//
// Restarting is the same call because it has to be: sd-server loads one pipeline when it
// starts and documents no way to change it afterwards, so a different model is a different
// process. The app therefore never has to decide between "start" and "restart" — a start
// replaces whatever was running, which is what a user who pressed it meant either way.
func (a *App) startImageServer() error {
	if err := a.ensure(); err != nil {
		return err
	}
	settings := a.Settings()
	if !config.IsImageSD(settings.Images.Kind) {
		return uimsg.Errorf("image.notLocalServer")
	}
	port, err := rt.FreePort()
	if err != nil {
		return fmt.Errorf("freien Port finden: %w", err)
	}
	cli := imageCLI(settings)
	// The `-h` probe happens here, before a process is spawned for real: a build without
	// a server mode has to be refused rather than started on its own default port.
	ctx := a.ctx
	if ctx == nil {
		// A bound call before startup completed has no app context yet; the probe still
		// needs one, and a background context is the right parent for a question that is
		// not part of any user request.
		ctx = context.Background()
	}
	spec, err := cli.ServerSpec(ctx, port)
	if err != nil {
		return err
	}
	err = a.imageServerFor().Start(rt.Options{
		Binary:    spec.Program,
		Model:     spec.Model,
		Args:      spec.Args,
		ReadyPath: images.ServerReadyPath,
		Label:     "sd-server",
		Port:      port,
	})
	if err != nil {
		return err
	}
	a.imageMu.Lock()
	a.imageSpec = cli.ServerKey()
	a.imageMu.Unlock()
	return nil
}

// stopImageServer stops the managed picture server. It is safe when nothing runs.
func (a *App) stopImageServer() error {
	if err := a.ensure(); err != nil {
		return err
	}
	srv := a.existingServer(imageServerID)
	if srv == nil {
		return nil
	}
	return srv.Stop()
}

// imageServerStatus is the managed picture server as the Settings panel reads it.
func (a *App) imageServerStatus(settings config.Settings) ImageServerStatus {
	// A kind with no process of its own reports a stopped row with no address rather
	// than an empty one: the panel renders the same row in both cases, and "stopped" is
	// what a server that was never started is.
	out := ImageServerStatus{
		State:        rt.StateStopped,
		Log:          []string{},
		StartWithApp: settings.Images.StartWithApp,
	}
	srv := a.existingServer(imageServerID)
	if srv == nil {
		return out
	}
	st := srv.Status()
	out.State, out.URL, out.Port, out.PID, out.Error = st.State, st.URL, st.Port, st.PID, st.Error
	if st.Log != nil {
		out.Log = st.Log
	}
	out.RestartNeeded = a.imageServerRestartNeeded()
	return out
}

// imageServerRestartNeeded reports whether the running server was started from a different
// command line than the settings now describe.
//
// It is answered rather than acted on. Saving settings must not restart a server that may
// have spent minutes loading — the same rule the managed chat models follow — so the panel
// is told, and the restart is a click. A server that is not running needs nothing: the next
// start reads the settings anyway.
func (a *App) imageServerRestartNeeded() bool {
	srv := a.existingServer(imageServerID)
	if srv == nil || srv.Status().State != rt.StateRunning {
		return false
	}
	a.imageMu.Lock()
	started := a.imageSpec
	a.imageMu.Unlock()
	if started == "" {
		return false
	}
	settings := a.Settings()
	if !config.IsImageSD(settings.Images.Kind) {
		// The kind was switched away from the local server while it was running. That is
		// a restart's worth of difference in itself: the process is doing a job nothing
		// is asking it to do any more.
		return true
	}
	return started != imageCLI(settings).ServerKey()
}

// imageDrawTimeout bounds one draw by the backend that performs it and the picture it will
// produce.
//
// The two backends are minutes apart because the work is: a server that already holds its
// model in memory spends the whole bound on sampling, while the CLI backend pays a model load
// before the first step — a bound that would be generous for the first cuts the second off
// mid-load and reports it as a failure. Both are guards against a wedged process rather than
// a promise to the user: Stop is what ends a draw that is merely slow.
//
// Both also scale with the output, for the same reason: a picture large enough that the
// backend falls back to CPU sampling is hours of work rather than minutes, and a bound
// written for the card would kill it after the sampling had already been paid for. See
// images.DrawTimeout.
//
// The hosted kind is the exception to the scaling: its bound is about a *network* wait, not
// about arithmetic on this machine, and a request the vendor accepted answers in seconds or
// not at all (measured: one that returned no headers in 240 s). Three minutes is generous for
// the slow case and short enough that a stuck queue reports itself instead of holding the draw
// slot for ten.
func imageDrawTimeout(settings config.Settings, req images.Request) time.Duration {
	if config.IsImageNIM(settings.Images.Kind) {
		return 3 * time.Minute
	}
	if config.IsImageCLI(settings.Images.Kind) {
		return images.DrawTimeout(images.DefaultCLITimeout, req)
	}
	return images.DrawTimeout(10*time.Minute, req)
}

// currentImageProvider is the picture server in use, nil when image generation is
// switched off.
func (a *App) currentImageProvider() images.Provider {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	return a.imageProvider
}

// currentToolService is the tool service in use. A redraw goes through it rather than
// through the provider directly, because filing a picture as an attachment is the
// service's job and that is exactly what a redraw has to do with the result.
func (a *App) currentToolService() *tools.Service {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	return a.toolSvc
}

// currentChain is the search chain in use.
func (a *App) currentChain() *research.Chain {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	return a.chain
}

// currentScraper is the page scraper in use.
func (a *App) currentScraper() *research.Scraper {
	a.servicesMu.RLock()
	defer a.servicesMu.RUnlock()
	return a.scraper
}

// logInfo writes one line to the Wails log, or to whatever a test put in logfFn.
func (a *App) logInfo(format string, args ...any) {
	if a.logfFn != nil {
		a.logfFn(format, args...)
		return
	}
	runtime.LogInfof(a.ctx, format, args...)
}

func (a *App) emit(name string, payload any) {
	if a.ctx == nil {
		return
	}
	if a.emitFn != nil {
		a.emitFn(name, payload)
		return
	}
	runtime.EventsEmit(a.ctx, name, payload)
}

// Settings returns a snapshot of the current settings — a real one, sharing no map or
// slice with the live value (config.Settings.Clone). It has to be a copy of the contents
// and not merely of the struct: callers marshal it (the bridge, the settings blob), iterate
// its maps and build a registry from it, all on their own goroutines, while a setter under
// settingsMu writes the next entry.
func (a *App) Settings() config.Settings {
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	return a.settings.Clone()
}

// --- chat API --------------------------------------------------------------

// SendMessageRequest is the payload for SendMessage.
type SendMessageRequest struct {
	ChatID        string   `json:"chatId"`
	Text          string   `json:"text"`
	AttachmentIDs []string `json:"attachmentIds"`
	Backend       string   `json:"backend"`
	Model         string   `json:"model"`
	NumCtx        *int     `json:"numCtx,omitempty"`
	Regenerate    bool     `json:"regenerate"`
}

// SendMessage starts a generation.
func (a *App) SendMessage(req SendMessageRequest) error {
	if err := a.ensure(); err != nil {
		return err
	}
	if req.Regenerate {
		return a.Regenerate(req.ChatID, req.Backend, req.Model)
	}
	return a.currentEngine().Send(chat.TurnRequest{
		ChatID:        req.ChatID,
		Text:          req.Text,
		AttachmentIDs: req.AttachmentIDs,
		Backend:       req.Backend,
		Model:         req.Model,
		NumCtx:        req.NumCtx,
	})
}

// Regenerate re-runs the last user turn, optionally on a different model.
func (a *App) Regenerate(chatID, backend, model string) error {
	if err := a.ensure(); err != nil {
		return err
	}
	return a.currentEngine().Send(chat.TurnRequest{
		ChatID:     chatID,
		Backend:    backend,
		Model:      model,
		Regenerate: true,
	})
}

// DropQueuedMessage removes one message waiting behind a running turn. A false answer means it
// was already gone — that entry's turn had started — which is not an error, in the same way
// StopToolCommand's false is not.
func (a *App) DropQueuedMessage(chatID, id string) (bool, error) {
	if err := a.ensure(); err != nil {
		return false, err
	}
	return a.currentEngine().DropQueued(chatID, id), nil
}

// StopGeneration cancels a running generation, keeping the partial reply.
func (a *App) StopGeneration(chatID string) bool {
	if err := a.ensure(); err != nil {
		return false
	}
	return a.currentEngine().Stop(chatID)
}

// ActiveGenerations lists chats currently generating.
func (a *App) ActiveGenerations() []string {
	if err := a.ensure(); err != nil {
		return nil
	}
	return a.currentEngine().ActiveChats()
}

// ListChats returns all chats, most recent first.
func (a *App) ListChats(includeArchived bool) ([]store.Chat, error) {
	if err := a.ensure(); err != nil {
		return nil, err
	}
	return a.store.ListChats(includeArchived)
}

// chatDefaults is the starting state every new conversation of either kind shares: the
// sampler values from the configuration and the compaction defaults.
//
// Extracted so a new chat and a new project cannot drift apart on the settings nobody
// is looking at. What differs between them is set by each caller: the prompt, the mode,
// and — for a project — the folder.
func chatDefaults(settings config.Settings) store.Chat {
	now := time.Now()
	return store.Chat{
		CreatedAt:        now,
		UpdatedAt:        now,
		Temperature:      settings.Sampler.Temperature,
		TopP:             settings.Sampler.TopP,
		AutoCompact:      true,
		CompactThreshold: settings.Compact.Threshold,
		KeepRecentTurns:  settings.Compact.KeepRecentTurns,
		Mode:             store.ModeChat,
	}
}

// CreateChat makes a new chat, starting on the model the settings name and
// falling back to the first available one when nothing is configured.
func (a *App) CreateChat(backend, model string) (store.Chat, error) {
	if err := a.ensure(); err != nil {
		return store.Chat{}, err
	}
	settings := a.Settings()
	if backend == "" || model == "" {
		backend, model = a.defaultChatModel(settings.DefaultModel)
	}
	newChat := chatDefaults(settings)
	newChat.ID = newID()
	newChat.Backend = backend
	newChat.Model = model
	newChat.SystemPrompt, newChat.SystemPromptPreset = chatPrompt(settings)
	if err := a.store.CreateChat(newChat); err != nil {
		return store.Chat{}, err
	}
	a.emit(events.ChatsChanged, map[string]any{})
	return newChat, nil
}

// CreateProject makes a new coding project: a chat that works in a folder the user
// picked, on the prompt chosen for code.
//
// The folder is resolved *here* rather than on the first tool call, and the resolved
// path is what is stored. Three things follow from that. The user finds out immediately
// when the folder cannot be used, instead of after writing a message and waiting for a
// tool call to fail. The path in the row is the path on disk, so the window shows what
// the app will actually read, even when the user picked a symlink. And it is stable
// while the chat lives: a path that resolves differently later — a symlink re-pointed, a
// folder renamed onto another one — would silently move the project somewhere else, and
// the file tools resolve against this stored string rather than against a fresh answer.
//
// The title starts as the folder's own name, because a project's identity *is* the
// folder: an empty title would leave the sidebar showing "New chat" for a project the
// user can already name.
func (a *App) CreateProject(workspacePath string) (store.Chat, error) {
	if err := a.ensure(); err != nil {
		return store.Chat{}, err
	}
	root, err := workspace.Open(workspacePath)
	if err != nil {
		return store.Chat{}, uimsg.Errorf("project.badFolder", strings.TrimSpace(workspacePath))
	}
	settings := a.Settings()
	backend, model := a.defaultChatModel(settings.DefaultModel)

	// One project per folder, because a project *is* its conversation (`/clear` exists so a
	// second one is never needed). A second chat on the same folder would carry its own undo
	// records and its own history of writes to files the first one believes it knows, and the
	// two would contradict each other in exactly the place a coding agent must be reliable. The
	// check is by folder rather than by path string, so a symlink and its target are one project
	// and a folder that was renamed is still the same one.
	//
	// Archived chats are left out of the query as well as out of the rule: an archived project
	// is one the user has finished with, and it must not keep a folder unusable.
	chats, err := a.store.ListChats(false)
	if err != nil {
		// Not a duplicate check that can be skipped: without the list, the one invariant this
		// method enforces would be unenforced, and a failure to read the store is worth saying.
		return store.Chat{}, err
	}
	if existing, claimed := projectClaimingFolder(chats, root.Path()); claimed {
		return store.Chat{}, uimsg.Errorf("project.alreadyOpen", existing.Title)
	}

	project := chatDefaults(settings)
	project.ID = newID()
	project.Title = filepath.Base(root.Path())
	project.Backend = backend
	project.Model = model
	project.SystemPrompt, project.SystemPromptPreset = projectPrompt(settings)
	project.Mode = store.ModeCoding
	project.Workspace = root.Path()

	if err := a.store.CreateChat(project); err != nil {
		return store.Chat{}, err
	}
	a.emit(events.ChatsChanged, map[string]any{})
	return project, nil
}

// CreateRepair makes a new repair session: a conversation that fixes this computer with
// the terminal, including sudo. Its starting folder is the user's home, resolved the same
// way a project's folder is; every command the model asks for still passes the confirmation
// card, and administrator rights are requested through the graphical password dialog.
func (a *App) CreateRepair() (store.Chat, error) {
	if err := a.ensure(); err != nil {
		return store.Chat{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return store.Chat{}, uimsg.Errorf("project.badFolder", "~")
	}
	root, err := workspace.Open(home)
	if err != nil {
		return store.Chat{}, uimsg.Errorf("project.badFolder", home)
	}
	settings := a.Settings()
	backend, model := a.defaultChatModel(settings.DefaultModel)

	repair := chatDefaults(settings)
	repair.ID = newID()
	repair.Title = config.Text(config.ModelLanguage(settings.Language), "Reparatur", "Repair")
	repair.Backend = backend
	repair.Model = model
	repair.SystemPrompt, repair.SystemPromptPreset = repairPrompt(settings)
	repair.Mode = store.ModeRepair
	repair.Workspace = root.Path()

	if err := a.store.CreateChat(repair); err != nil {
		return store.Chat{}, err
	}
	a.emit(events.ChatsChanged, map[string]any{})
	return repair, nil
}

// repairPrompt is the prompt a new repair session starts on: the user's edited repair
// preset when they changed it, the shipped body otherwise — the same seam projectPrompt
// has to Settings → Prompts.
func repairPrompt(settings config.Settings) (string, string) {
	return namedPresetPrompt(settings, config.PresetRepair)
}

// namedPresetPrompt returns a built-in preset's prompt when the user has edited it to
// something non-empty, and the shipped body otherwise.
func namedPresetPrompt(settings config.Settings, id string) (string, string) {
	for _, preset := range settings.PromptPresets {
		if preset.ID == id && strings.TrimSpace(preset.Prompt) != "" {
			return preset.Prompt, preset.ID
		}
	}
	return config.PromptBody(id, settings.Language), id
}

// projectClaimingFolder reports the project that already works in path, if there is one.
//
// Archived projects do not claim a folder: an archived chat is one the user has finished with,
// and refusing forever because of it would make the folder unusable with nothing on screen to
// explain why. A chat-mode conversation never claims one, because it has no folder.
func projectClaimingFolder(chats []store.Chat, path string) (store.Chat, bool) {
	for _, existing := range chats {
		if !existing.IsProject() || existing.Archived {
			continue
		}
		if sameFolder(existing.Workspace, path) {
			return existing, true
		}
	}
	return store.Chat{}, false
}

// codingAgentPrompt is the prompt a new project starts on: the user's own version of the
// coding-agent preset when they have edited it, the shipped body otherwise.
//
// Reading the preset rather than the shipped constant matters because that is the textarea
// Settings → Prompts offers: somebody who rewrote the instructions for their own projects
// expects the next project to start with what they wrote, not with what the app ships. A
// preset that has been emptied is treated as absent, because an empty prompt on a coding
// project is a worse default than the one the app knows works.
func codingAgentPrompt(settings config.Settings) string {
	prompt, _ := namedPresetPrompt(settings, config.PresetCodingAgent)
	return prompt
}

// chatPrompt is the prompt a new chat starts on: the preset the settings name for chat. The
// fallback is the default prompt field, which only a blob normalise could not repair still
// carries (an older settings row opened without a normalise pass); an edited one of those has
// a name by then, so the fallback is a safety net rather than a choice.
//
// A selected preset's text is used even when it is empty: "Empty" is a preset somebody can
// choose, and a chat with no system prompt is exactly what choosing it asks for.
func chatPrompt(settings config.Settings) (string, string) {
	for _, preset := range settings.PromptPresets {
		if settings.ChatPromptPreset != "" && preset.ID == settings.ChatPromptPreset {
			return preset.Prompt, preset.ID
		}
	}
	return settings.DefaultSystemPrompt, config.PresetResearch
}

// projectPrompt is the prompt a new project starts on, selected the same way. An empty
// selection is the coding-agent preset, so a project created before the selector existed
// starts on exactly the text it used to.
func projectPrompt(settings config.Settings) (string, string) {
	for _, preset := range settings.PromptPresets {
		if settings.CodingPromptPreset != "" && preset.ID == settings.CodingPromptPreset {
			return preset.Prompt, preset.ID
		}
	}
	return codingAgentPrompt(settings), config.PresetCodingAgent
}

// sameFolder reports whether two paths name the same directory on this machine.
//
// The string comparison alone is wrong in both directions: a symlink and its target are one
// folder with two names, and a case-insensitive filesystem gives one folder two spellings.
// os.SameFile asks the filesystem, which is the only thing that knows.
func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(left, right)
}

// PickProjectFolder asks for the folder a project works in.
//
// The title comes from the UI so it follows the interface language, as the other
// dialogs' do. An empty answer is a cancelled dialog — neither success nor failure — and
// is left for the caller to ignore. The folder is not inspected here: whether it can be
// used is CreateProject's answer to give, once, rather than twice with two wordings.
func (a *App) PickProjectFolder(title string) (string, error) {
	if err := a.ensure(); err != nil {
		return "", err
	}
	return runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: title})
}

// TerminalStatus is the terminal the hand-off would open.
//
// Two fields rather than one because they answer two questions: the program's name is what a
// person recognises in the About row, and the resolved path is what a bug report needs when
// the name resolves to a wrapper script that turns out to be broken.
type TerminalStatus struct {
	Program string `json:"program"`
	Path    string `json:"path"`
}

// StopToolCommand ends one running command without ending the turn.
//
// A command has its own stop for a reason the turn's stop cannot serve: killing a `go test`
// that was started with the wrong flags should not also throw away the answer being written.
// The tool reports the stop to the model as a result, so the turn carries on and the model can
// ask what to do next.
//
// It reports whether there was a command to stop: a click that arrives a moment after the
// command finished is not an error, and a toast about it would be noise.
func (a *App) StopToolCommand(chatID, toolCallID string) bool {
	if err := a.ensure(); err != nil || a.toolSvc == nil {
		return false
	}
	return a.toolSvc.StopCommand(chatID, toolCallID)
}

// DetectTerminal reports which terminal this machine has, without opening one.
//
// It exists because the launcher's platform lists are the part of coding mode nobody can
// test for on another operating system: the suite runs on one machine, and CI compiles the
// others. A row in About that names the resolved program turns "it should work on Windows"
// into something the person on Windows can check in one glance — and it lets the hand-off's
// button be honest before the click rather than after it.
func (a *App) DetectTerminal() (TerminalStatus, error) {
	if err := a.ensure(); err != nil {
		return TerminalStatus{}, err
	}
	program, err := terminal.Detect()
	if err != nil {
		if errors.Is(err, terminal.ErrNoTerminal) {
			// No terminal is a state, not a failure: the About row says so in the user's
			// language, and the hand-off's own sentence covers the click.
			return TerminalStatus{}, nil
		}
		return TerminalStatus{}, uimsg.Errorf("project.terminalFailed", err)
	}
	return TerminalStatus{Program: program.Name, Path: program.Path}, nil
}

// OpenProjectTerminal opens the user's own terminal in a project's folder.
//
// The app runs no terminal and is not getting one; what needs a terminal is something the
// app *cannot* do — a command that asks for administrator rights, where a password prompt
// has nowhere to go. The honest hand-off for that is the program the user already has,
// opened at the folder they are working in. Nothing is executed by this call: the window
// opens, the prompt waits, and whatever gets typed there is theirs.
//
// The folder is checked before a terminal is started in it. A terminal opened "somewhere
// nearby" because the directory is gone would be a window in a folder the person never
// asked for, which is worse than the sentence saying the folder cannot be used.
func (a *App) OpenProjectTerminal(chatID string) error {
	if err := a.ensure(); err != nil {
		return err
	}
	chat, err := a.store.GetChat(chatID)
	if err != nil {
		return uimsg.Errorf("chat.gone")
	}
	if !chat.IsProject() && !chat.IsRepair() {
		return uimsg.Errorf("tools.noWorkspace")
	}
	root, err := workspace.Open(chat.Workspace)
	if err != nil {
		return uimsg.Errorf("project.badFolder", chat.Workspace)
	}
	// The launcher is a field so a test can watch what it is handed without a terminal
	// appearing on somebody's desktop.
	start := a.openTerminal
	if start == nil {
		start = terminal.Open
	}
	if err := start(root.Path()); err != nil {
		if errors.Is(err, terminal.ErrNoTerminal) {
			return uimsg.Errorf("project.noTerminal")
		}
		return uimsg.Errorf("project.terminalFailed", err)
	}
	return nil
}

// defaultChatModel picks the model a new chat opens on: the one the settings name
// if it is still in the catalogue, otherwise a loaded model, otherwise the first
// one listed.
//
// The configured default is checked against the catalogue rather than trusted,
// because a model can stop being there without the user touching this setting —
// its backend gets switched off, its server stops publishing it, or the
// availability check hides it. A chat created on a ref nothing serves would answer
// its first message with an error and put a name in the picker that is not in the
// list; the fallback is the behaviour every older install already had.
//
// The catalogue *in hand* answers this, not a fresh listing. Pressing "new chat" is a
// local act and used to wait on every configured backend (20 s each) before the row was
// even written, because the default was resolved by asking them all — the same mistake
// chat.Engine.resolveModelCached names for the budget preview. The one exception is a
// process that has listed nothing yet, a chat created before the first refresh finished,
// where one bounded listing is still cheaper than opening on no model at all.
func (a *App) defaultChatModel(preferred llm.Ref) (string, string) {
	models := a.visibleModelsCached()
	if len(models) == 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		models = a.visibleModels(ctx)
	}
	if preferred.Backend != "" && preferred.Model != "" {
		for _, m := range models {
			if m.Backend == preferred.Backend && m.ID == preferred.Model {
				return m.Backend, m.ID
			}
		}
	}
	for _, m := range models {
		if m.State == llm.StateLoaded && m.Type != "embeddings" {
			return m.Backend, m.ID
		}
	}
	for _, m := range models {
		if m.Type != "embeddings" {
			return m.Backend, m.ID
		}
	}
	return "", ""
}

// visibleModels is the merged catalogue with user overrides applied and
// embedding-only models filtered out of the picker.
//
// It lists the backends when the catalogue is older than the registry's TTL. That is
// right for a picker the user asked for and wrong for anything the window is waiting
// on, which is what visibleModelsCached is for.
func (a *App) visibleModels(ctx context.Context) []llm.ModelInfo {
	return a.pickerModels(a.currentRegistry().ListModels(ctx, false))
}

// visibleModelsCached is visibleModels over the catalogue already listed this run,
// without a request, and empty when nothing has been listed yet.
//
// A stale catalogue is the right answer for deciding a *starting* model: which model a
// new chat opens on does not have to be the one a backend published a minute ago, and
// the alternative is opening no chat at all until every backend has answered.
func (a *App) visibleModelsCached() []llm.ModelInfo {
	return a.pickerModels(a.currentRegistry().Snapshot())
}

// pickerModels is the filtering both entry points share, so a cached answer cannot
// disagree with a listed one.
//
// It drops the blacklist the availability check wrote. That filtering happens here
// rather than in the provider on purpose: every listing path — the picker, the budget
// preview, the default model of a new chat — comes through this function, so one filter
// covers all of them, and a backend keeps reporting the models it really publishes. A
// chat that is already pinned to a hidden model still resolves it, because resolving
// goes to the registry; hiding is a statement about the picker, not a revocation.
func (a *App) pickerModels(listed []llm.ModelInfo) []llm.ModelInfo {
	settings := a.Settings()
	hidden := make(map[string]bool, len(settings.HiddenModels))
	for _, key := range settings.HiddenModels {
		hidden[key] = true
	}
	models := llm.MergeOverrides(listed, settings.ModelOverrides)
	out := make([]llm.ModelInfo, 0, len(models))
	for _, m := range models {
		if m.Type == "embeddings" {
			continue
		}
		if hidden[m.Backend+"/"+m.ID] {
			continue
		}
		// Fill in capability hints when a backend reports none, so the UI can
		// still show something useful instead of a blank badge row.
		if len(m.Capabilities) == 0 {
			m.Capabilities = inferCapabilities(m)
		}
		out = append(out, m)
	}
	return out
}

// inferCapabilities guesses capabilities when a backend does not report them.
// The guess only affects the badges and whether native tool calling is used; the
// text-protocol fallback still works either way.
func inferCapabilities(m llm.ModelInfo) []string {
	caps := []string{}
	if m.Type == "vlm" {
		caps = append(caps, llm.CapVision)
	}
	return caps
}

// GetChat loads one chat.
func (a *App) GetChat(chatID string) (store.Chat, error) {
	if err := a.ensure(); err != nil {
		return store.Chat{}, err
	}
	return a.store.GetChat(chatID)
}

// UpdateChat persists chat settings (model, system prompt, samplers, flags).
func (a *App) UpdateChat(c store.Chat) (store.Chat, error) {
	if err := a.ensure(); err != nil {
		return store.Chat{}, err
	}
	existing, err := a.store.GetChat(c.ID)
	if err != nil {
		return store.Chat{}, err
	}
	// A model or backend change invalidates the recorded prompt size, because a
	// different tokenizer makes the old count meaningless.
	if existing.Backend != c.Backend || existing.Model != c.Model {
		a.currentEngine().InvalidateMeasurement(c.ID)
	}
	if err := a.store.UpdateChat(updateFromWindow(c, existing)); err != nil {
		return store.Chat{}, err
	}
	a.emit(events.ChatsChanged, map[string]any{})
	return a.store.GetChat(c.ID)
}

// updateFromWindow is the chat a window's update is allowed to produce: everything it shows
// and edits, and neither of the two fields that decide what a chat *is*.
//
// `Mode` and `Workspace` are settled where a project is created (the folder is resolved on
// disk there, and refused if another project works in it). A value echoed back from the window
// is a value nobody validated: accepting it would let a stale or foreign caller point the file
// tools at any absolute path, or make a project out of a chat that was never given a folder —
// which is the boundary `internal/workspace` exists to keep, defeated one layer above it. Both
// fields are preserved rather than compared, because neither is editable in the window.
func updateFromWindow(incoming, existing store.Chat) store.Chat {
	incoming.ID = existing.ID
	incoming.Mode = existing.Mode
	incoming.Workspace = existing.Workspace
	incoming.CreatedAt = existing.CreatedAt
	// A thinking level belongs to the model that advertised it. Every model
	// change, including a provider change, starts on the new model's default.
	if incoming.Backend != existing.Backend || incoming.Model != existing.Model {
		incoming.ThinkingLevel = ""
	}
	return incoming
}

// RenameChat sets a chat title.
func (a *App) RenameChat(chatID, title string) error {
	if err := a.ensure(); err != nil {
		return err
	}
	if err := a.store.SetChatTitle(chatID, title); err != nil {
		return err
	}
	a.emit(events.ChatsChanged, map[string]any{})
	return nil
}

// DeleteChat removes a chat and its data.
func (a *App) DeleteChat(chatID string) error {
	if err := a.ensure(); err != nil {
		return err
	}
	// The queue goes first: a message waiting for this conversation belongs to it, and Stop no
	// longer empties a queue — left there, it would start a turn for a chat that is gone.
	a.currentEngine().DropAllQueued(chatID)
	a.currentEngine().Stop(chatID)
	if err := a.store.DeleteChat(chatID); err != nil {
		return err
	}
	a.currentEngine().InvalidateMeasurement(chatID)
	// A permission was given for this conversation, so it goes with it: leaving it behind
	// would keep a chat id that no longer exists able to write to a folder unprompted.
	a.forgetConsent(chatID)
	a.emit(events.ChatsChanged, map[string]any{})
	return nil
}

// ClearChat empties a conversation and keeps the chat: its folder, prompt, model and
// title stay, and the next turn starts like the first one. The window offers it as
// `/clear`, and the reason it has to exist rather than "just open a new chat" is the
// project: one project is one conversation about one folder, so a second project would
// duplicate the settings that make it that project.
//
// What it does *not* do is clear a chat mid-turn. A running turn appends its reply and its
// tool results as it goes, so clearing underneath it would delete the messages and then
// watch them come back — a chat that is neither cleared nor whole. The refusal is a
// sentence rather than a silent queue: the user is looking at the answer being written and
// can press Stop, and "cleared" would be a lie about what happened to it.
func (a *App) ClearChat(chatID string) error {
	if err := a.ensure(); err != nil {
		return err
	}
	if a.currentEngine().IsRunning(chatID) {
		// Not a queued command: a second *send* waits in the queue, but there is no "cleared"
		// to defer — the clear is either done now or not at all.
		return uimsg.Errorf("chat.turnRunning")
	}
	// An id nothing in the database knows is a refusal, not a no-op: a stale window would
	// otherwise be told the context was cleared when there was nothing to clear.
	if _, err := a.store.GetChat(chatID); err != nil {
		return uimsg.Errorf("chat.gone", chatID)
	}
	if err := a.store.ClearChat(chatID); err != nil {
		return err
	}
	// The same two pieces of state DeleteChat drops, for the same reasons: the measured
	// prompt size describes messages that are gone, and a permission granted for this
	// conversation belonged to a conversation that has ended.
	a.currentEngine().InvalidateMeasurement(chatID)
	a.forgetConsent(chatID)
	a.emit(events.ChatsChanged, map[string]any{})
	return nil
}

// ChatState bundles everything the UI needs for one chat in a single call,
// which keeps the message list, budget, compactions and attachments consistent.
type ChatState struct {
	Chat        store.Chat         `json:"chat"`
	Messages    []store.Message    `json:"messages"`
	Compactions []store.Compaction `json:"compactions"`
	Attachments []store.Attachment `json:"attachments"`
	Documents   []store.Document   `json:"documents"`
	Budget      chat.ContextBudget `json:"budget"`
	// Cache is the chat-wide prompt-cache summary: weighted hit rate, totals and
	// the latest reply's rate, over the replies that reported a count.
	Cache   chat.CacheSummary `json:"cache"`
	Running bool              `json:"running"`
	// Queue is the messages waiting behind the running turn, oldest first. It travels with
	// the state rather than being asked for separately because a chat opened while another
	// message waits has to show that message: a queue nobody can see is a message the user
	// would send again.
	Queue []chat.QueuedTurn `json:"queue"`
	// Consent is what this chat answers without a card, from the "always" clicked on one of
	// its own. It travels with the state rather than being asked for separately because the
	// window has to show it: a grant that only shows up as a card *not* appearing is one the
	// user cannot confirm, and cannot take back either (RevokeChatConsent).
	Consent ChatConsent `json:"consent"`
}

// GetChatState returns the full state of a chat.
func (a *App) GetChatState(chatID string) (ChatState, error) {
	if err := a.ensure(); err != nil {
		return ChatState{}, err
	}
	c, err := a.store.GetChat(chatID)
	if err != nil {
		return ChatState{}, err
	}
	messages, err := a.store.ListMessages(chatID)
	if err != nil {
		return ChatState{}, err
	}
	compactions, err := a.store.ListCompactions(chatID)
	if err != nil {
		return ChatState{}, err
	}
	attachments, err := a.store.ListAttachments(chatID)
	if err != nil {
		return ChatState{}, err
	}
	documents, err := a.store.ListDocuments(chatID)
	if err != nil {
		return ChatState{}, err
	}
	budget, err := a.GetBudget(chatID, "", "")
	if err != nil {
		budget = chat.ContextBudget{}
	}
	return ChatState{
		Chat:        c,
		Messages:    messages,
		Compactions: compactions,
		Attachments: attachments,
		Documents:   documents,
		Budget:      budget,
		Cache:       chat.SummariseCache(messages),
		Running:     a.currentEngine().IsRunning(chatID),
		Queue:       a.currentEngine().Queued(chatID),
		Consent:     a.chatConsent(chatID),
	}, nil
}

// GetBudget computes the context budget for a chat, optionally for a different
// model than the one currently selected. That is what lets the model switcher
// warn about a smaller window before the user commits to the switch.
//
// The budget is computed from the catalogue already in hand, never by asking the
// backends: this is a preview that the UI awaits while a chat opens, and a listing
// request there could stall the window behind a slow one (see
// chat.Engine.PreviewBudget).
func (a *App) GetBudget(chatID, backend, model string) (chat.ContextBudget, error) {
	if err := a.ensure(); err != nil {
		return chat.ContextBudget{}, err
	}
	return a.currentEngine().PreviewBudget(context.Background(), chatID, backend, model)
}

// GetBudgetWithContext previews the proposed context window without saving it.
func (a *App) GetBudgetWithContext(chatID, backend, model string, numCtx int) (chat.ContextBudget, error) {
	if err := a.ensure(); err != nil {
		return chat.ContextBudget{}, err
	}
	return a.currentEngine().PreviewBudgetWithContext(context.Background(), chatID, backend, model, numCtx)
}

// newID returns a fresh identifier.
func newID() string { return uuid.New().String() }
