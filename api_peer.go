package main

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"kichat/internal/config"
	"kichat/internal/llm"
	"kichat/internal/peer"
	"kichat/internal/uimsg"
)

// PeerStatus is what Settings → Network shows about this instance: whether it is
// listening, where, which models it offers, and who has paired.
//
// The two halves are reported together because they are one switch to the person
// using it: an enabled listener with no shared model answers a guest's listing
// with nothing, which looks like a broken network until the panel says so.
type PeerStatus struct {
	Enabled bool   `json:"enabled"`
	Running bool   `json:"running"`
	Name    string `json:"name"`
	ID      string `json:"id"`
	Port    int    `json:"port"`
	// Addresses are what a guest can type, one per usable interface and the
	// loopback last. A slice, never nil: the panel iterates it, and a null would
	// be the `.find of null` failure this app has had once already.
	Addresses   []string `json:"addresses"`
	Fingerprint string   `json:"fingerprint"`
	// PairingCode is the live code, empty when none is active. It is shown on the
	// host's own screen because reading it to the other machine is the ceremony.
	PairingCode      string             `json:"pairingCode,omitempty"`
	PairingExpiresAt int64              `json:"pairingExpiresAt,omitempty"`
	Shared           []PeerSharedModel  `json:"shared"`
	Guests           []config.PeerGuest `json:"guests"`
	Error            string             `json:"error,omitempty"`
}

// PeerSharedModel is one model this instance offers, with what the panel needs
// to explain a row that cannot answer.
type PeerSharedModel struct {
	Ref     string `json:"ref"`
	Backend string `json:"backend"`
	Model   string `json:"model"`
	// Available is false for a shared entry whose backend is not configured or
	// whose server is not answering. The guest is not offered it either.
	Available    bool `json:"available"`
	Loaded       bool `json:"loaded"`
	ContextLimit int  `json:"contextLimit"`
}

// GetPeerStatus reports the sharing switch and what is behind it.
func (a *App) GetPeerStatus() (PeerStatus, error) {
	if err := a.ensure(); err != nil {
		return PeerStatus{}, err
	}
	settings := a.Settings()
	status := PeerStatus{
		Enabled: settings.Peer.Enabled,
		// The effective name, hostname fallback included: it is the panel's
		// placeholder, and an empty one would tell a user with the default name
		// that this instance has none.
		Name:      a.peerName(settings),
		ID:        settings.Peer.ID,
		Port:      settings.Peer.Port,
		Addresses: []string{},
		Shared:    []PeerSharedModel{},
		Guests:    append([]config.PeerGuest{}, settings.Peer.Guests...),
	}
	server, runningErr := a.currentPeerServer()
	if runningErr != nil {
		status.Error = runningErr.Error()
	}
	// Running() rather than "a server object exists": a listener whose Serve()
	// returned is stopped, and the panel must not offer an address nothing answers.
	if server != nil && server.Running() {
		status.Running = true
		status.Addresses = append(status.Addresses, server.Addresses()...)
		// Grouped for reading: this value is compared by eye with the one on the
		// other machine, and a run of 64 characters is not.
		status.Fingerprint = peer.GroupFingerprint(server.Fingerprint())
		if code, expires := server.PairingCode(); code != "" {
			status.PairingCode = code
			status.PairingExpiresAt = expires.Unix()
		}
		// Loopback last: useful for a second instance on this machine and useless
		// to anyone else, and it must not be the address a person reads first.
		if port := server.Port(); port > 0 {
			status.Addresses = append(status.Addresses, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		}
	}

	models := []llm.ModelInfo{}
	if registry := a.currentRegistry(); registry != nil {
		models = registry.Snapshot()
		if len(models) == 0 {
			// A panel opened before the first listing would otherwise show every
			// shared model as unavailable. The bound is short because this is a
			// status call the window waits for.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			models = registry.ListModels(ctx, false)
			cancel()
		}
	}
	models = llm.MergeOverrides(models, settings.ModelOverrides)
	for _, ref := range settings.Peer.Shared {
		parsed, ok := llm.ParseRef(ref)
		if !ok {
			continue
		}
		row := PeerSharedModel{Ref: ref, Backend: parsed.Backend, Model: parsed.Model}
		for _, model := range models {
			if model.Backend == parsed.Backend && model.ID == parsed.Model {
				row.Available = true
				row.Loaded = model.State == llm.StateLoaded
				row.ContextLimit = model.ContextLimit
				break
			}
		}
		status.Shared = append(status.Shared, row)
	}
	return status, nil
}

// BeginPeerPairing mints a code and returns the status that shows it.
//
// The code is minted by the listener rather than stored in settings: it lives for
// minutes, is single use, and a persisted one would be a credential sitting in a
// file for the next person who reads the blob.
func (a *App) BeginPeerPairing() (PeerStatus, error) {
	if err := a.ensure(); err != nil {
		return PeerStatus{}, err
	}
	server, _ := a.currentPeerServer()
	if server == nil {
		return PeerStatus{}, uimsg.Errorf("peer.notRunning")
	}
	if _, _, err := server.BeginPairing(); err != nil {
		return PeerStatus{}, err
	}
	return a.GetPeerStatus()
}

// RevokePeerGuest unpairs one guest. Its token is cleared first, so the decision
// takes effect on the next request rather than at the next launch: the listener
// authenticates against the guest list on every request, and the token cache in
// front of it is dropped before this returns.
func (a *App) RevokePeerGuest(id string) error {
	if err := a.ensure(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return uimsg.Errorf("peer.guestUnknown")
	}
	settings := a.Settings()
	guests := make([]config.PeerGuest, 0, len(settings.Peer.Guests))
	found := false
	for _, guest := range settings.Peer.Guests {
		if guest.ID == id {
			found = true
			continue
		}
		guests = append(guests, guest)
	}
	if !found {
		return uimsg.Errorf("peer.guestUnknown")
	}
	if err := a.secrets.Set(config.PeerGuestTokenName(id), ""); err != nil {
		return err
	}
	settings.Peer.Guests = guests
	if err := a.sanitize(settings).Save(a.store); err != nil {
		return err
	}
	a.settingsMu.Lock()
	a.settings.Peer.Guests = guests
	a.settingsMu.Unlock()
	// After the settings change, and after the token was cleared above: the next
	// authorised request rebuilds the list and finds nothing for this guest.
	a.invalidatePeerTokens()
	return nil
}

// DiscoverPeers looks for instances on the local network.
//
// An empty answer is not an error. Multicast is blocked on plenty of VLANs and
// guest networks, which is why Add by address exists and is not the fallback
// nobody can find.
func (a *App) DiscoverPeers() ([]peer.Discovered, error) {
	if err := a.ensure(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	found := peer.Discover(ctx, 3*time.Second)
	if found == nil {
		found = []peer.Discovered{}
	}
	return found, nil
}

// ProbePeer reads an instance's identity and the certificate it presents, so the
// user can compare the fingerprint with the one on the other screen. Nothing is
// trusted yet: this is the reading that gets compared, not the comparison itself.
func (a *App) ProbePeer(address string) (peer.Remote, error) {
	if err := a.ensure(); err != nil {
		return peer.Remote{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	remote, err := peer.Identify(ctx, address)
	if err != nil {
		return peer.Remote{}, err
	}
	// Grouped for the same reason the host's own value is: the two strings on the
	// two screens are what a person compares. PairPeer normalises the grouping
	// away before it pins it, and a test pins that round trip.
	remote.Fingerprint = peer.GroupFingerprint(remote.Fingerprint)
	return remote, nil
}

// PairPeer redeems a code against a peer, pinned to the fingerprint the user
// confirmed, and adds the peer as a backend entry.
//
// The pin is a parameter rather than something this method reads again: the
// confirmation happened between two screens, and a second reading would be the
// network answering the question the person just answered.
func (a *App) PairPeer(address, code, fingerprint string) (PeerStatus, error) {
	if err := a.ensure(); err != nil {
		return PeerStatus{}, err
	}
	address = strings.TrimSpace(address)
	fingerprint = peer.NormaliseFingerprint(fingerprint)
	if peer.Address(address) == "" {
		return PeerStatus{}, uimsg.Errorf("peer.addressInvalid")
	}
	if len(fingerprint) != 64 {
		return PeerStatus{}, uimsg.Errorf("peer.fingerprintInvalid")
	}
	settings := a.Settings()
	if strings.TrimSpace(settings.Peer.ID) == "" {
		// An installation that has never shared anything has no identity yet, and
		// the host records a guest under the id it is given. Without one the host
		// falls back to a token prefix, so pairing twice from this machine leaves a
		// first guest row whose token is still live and that nobody can revoke by
		// name. One id now, saved with the backend below.
		settings.Peer.ID = uuid.New().String()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	result, err := peer.Pair(ctx, address, code, fingerprint, settings.Peer.ID, a.peerName(settings))
	if err != nil {
		return PeerStatus{}, uimsg.Errorf("peer.pairFailed", err.Error())
	}

	entry := llm.BackendConfig{
		ID:      peerBackendID(result.PeerID, result.PeerName, address),
		Name:    strings.TrimSpace(result.PeerName),
		Kind:    "peer",
		BaseURL: peer.Address(address),
		APIKey:  result.Token,
		Enabled: true,
		Pin:     fingerprint,
	}
	if entry.Name == "" {
		entry.Name = entry.ID
	}
	// The token is a credential like any backend key's, so it is committed the
	// same way and never reaches the settings blob.
	if err := a.secrets.Set(llm.BackendAPIKeyName(entry.ID), result.Token); err != nil {
		return PeerStatus{}, err
	}
	replaced := false
	for i := range settings.Backends {
		if settings.Backends[i].ID == entry.ID {
			settings.Backends[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		settings.Backends = append(settings.Backends, entry)
	}
	if err := a.sanitize(settings).Save(a.store); err != nil {
		return PeerStatus{}, err
	}
	a.settingsMu.Lock()
	a.settings = settings
	a.settingsMu.Unlock()
	a.rebuildServices(settings)
	return a.GetPeerStatus()
}

// peerName is what this instance calls itself to a peer: the configured name, or
// the machine's hostname.
func (a *App) peerName(settings config.Settings) string {
	if name := strings.TrimSpace(settings.Peer.Name); name != "" {
		return name
	}
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return host
	}
	return "KiChat"
}

// peerBackendID derives a stable backend id from a host's identity, falling back
// to its address. It is bounded and stripped to what an id may contain, so a
// name with spaces or a UUID both produce something a model reference can carry.
func peerBackendID(hostID, hostName, address string) string {
	source := strings.TrimSpace(hostID)
	if source == "" {
		source = strings.TrimSpace(hostName)
	}
	if source == "" {
		source = peer.Address(address)
	}
	// The same rule the host applies to a guest's id: this value is a model
	// reference, so it is ASCII, lower case and bounded.
	id := peer.Identity(source)
	if len(id) > 24 {
		id = strings.TrimRight(id[:24], "-._")
	}
	if id == "" {
		id = "host"
	}
	return "peer-" + id
}

// peerResolver is the app as the peer listener sees it. It is an adapter rather
// than methods on *App because Wails binds every exported method of the app, and
// these are not window calls: they are what a guest's request is answered with.
type peerResolver struct{ app *App }

func (r peerResolver) Shared() []llm.Ref {
	settings := r.app.Settings()
	out := make([]llm.Ref, 0, len(settings.Peer.Shared))
	for _, ref := range settings.Peer.Shared {
		if parsed, ok := llm.ParseRef(ref); ok {
			out = append(out, parsed)
		}
	}
	return out
}

// Resolve enforces the allowlist and returns the provider that serves the model.
//
// The allowlist is checked here rather than in the handler so there is exactly
// one place that decides what a guest may reach, and a model that the registry
// cannot list is reported as not shared: offering a row nothing answers is how a
// guest's picker fills with failures.
func (r peerResolver) Resolve(ctx context.Context, ref llm.Ref) (llm.Provider, llm.ModelInfo, bool) {
	settings := r.app.Settings()
	allowed := false
	for _, candidate := range settings.Peer.Shared {
		if parsed, ok := llm.ParseRef(candidate); ok && parsed == ref {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, llm.ModelInfo{}, false
	}
	registry := r.app.currentRegistry()
	if registry == nil {
		return nil, llm.ModelInfo{}, false
	}
	provider, ok := registry.Provider(ref.Backend)
	if !ok {
		return nil, llm.ModelInfo{}, false
	}
	for _, model := range llm.MergeOverrides(registry.ListModels(ctx, false), settings.ModelOverrides) {
		if model.ID == ref.Model && model.Backend == ref.Backend {
			return provider, model, true
		}
	}
	return nil, llm.ModelInfo{}, false
}

func (r peerResolver) Clients() []peer.Client {
	return r.app.peerClients()
}

// peerClients is every paired guest and its token, which is what the listener
// authenticates a request against.
//
// The secret store is read here once per settings version, not once per request:
// a Get is a keyring round trip on Linux and can prompt on macOS, and a request
// may be the only thing happening while a model is generating. The cache is
// dropped by invalidatePeerTokens, never patched, so the list built after a
// revocation reads the store again — where the token has already been cleared,
// which is what keeps "revoked" meaning the next request and not the next launch.
//
// The slice is shared with the caller: elements are copied on the way out of the
// range in authorize, so nothing may append to or reorder it.
func (a *App) peerClients() []peer.Client {
	a.peerTokensMu.Lock()
	defer a.peerTokensMu.Unlock()
	if a.peerTokens != nil && a.peerTokensAt == a.peerVersion {
		return a.peerTokens
	}
	settings := a.Settings()
	out := make([]peer.Client, 0, len(settings.Peer.Guests))
	for _, guest := range settings.Peer.Guests {
		token, ok := a.secrets.Get(config.PeerGuestTokenName(guest.ID))
		if !ok || strings.TrimSpace(token) == "" {
			continue
		}
		out = append(out, peer.Client{
			ID:        guest.ID,
			Name:      guest.Name,
			Token:     token,
			CreatedAt: time.Unix(guest.CreatedAt, 0),
		})
	}
	a.peerTokens = out
	a.peerTokensAt = a.peerVersion
	return out
}

// invalidatePeerTokens drops the cached guest tokens. Every writer of the guest
// list calls it — a save, a pairing and a revocation — so the cache lives exactly
// one settings version.
//
// A caller must not hold settingsMu when it gets here: peerClients takes this
// mutex and then reads the settings inside it, so the order is one way only.
func (a *App) invalidatePeerTokens() {
	a.peerTokensMu.Lock()
	a.peerVersion++
	a.peerTokens = nil
	a.peerTokensMu.Unlock()
}

// Paired records a guest and its token. It is called from the listener's request
// goroutine, so it takes the settings lock, saves, and leaves the rebuild alone:
// a new guest does not change a single provider.
func (r peerResolver) Paired(client peer.Client) error {
	app := r.app
	if strings.TrimSpace(client.ID) == "" {
		return uimsg.Errorf("peer.guestUnknown")
	}
	if err := app.secrets.Set(config.PeerGuestTokenName(client.ID), client.Token); err != nil {
		return err
	}
	settings := app.Settings()
	guests := make([]config.PeerGuest, 0, len(settings.Peer.Guests)+1)
	for _, existing := range settings.Peer.Guests {
		if existing.ID == client.ID {
			continue
		}
		guests = append(guests, existing)
	}
	guests = append(guests, config.PeerGuest{
		ID:        client.ID,
		Name:      client.Name,
		CreatedAt: client.CreatedAt.Unix(),
	})
	settings.Peer.Guests = guests
	if err := app.sanitize(settings).Save(app.store); err != nil {
		return err
	}
	app.settingsMu.Lock()
	app.settings.Peer.Guests = guests
	app.settingsMu.Unlock()
	// A re-pairing of the same id carries a new token, so the cached one is stale
	// even though the list of ids is unchanged.
	app.invalidatePeerTokens()
	return nil
}
