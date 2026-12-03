package peer

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"kichat/internal/llm"
)

// fakeResolver is the app as the server sees it: two shared models, and a
// provider whose answer a test can hold open to observe the queue.
type fakeResolver struct {
	mu     sync.Mutex
	shared []llm.Ref
	// gone names a backend that is still in the sharing list but cannot be
	// resolved, which is what a server that was stopped looks like: the entry is
	// configured, and there is nothing behind it to offer.
	gone    string
	block   chan struct{}
	clients []Client
}

func (f *fakeResolver) Shared() []llm.Ref {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.Ref(nil), f.shared...)
}

func (f *fakeResolver) Resolve(_ context.Context, ref llm.Ref) (llm.Provider, llm.ModelInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, candidate := range f.shared {
		if candidate == ref && candidate.Backend != f.gone {
			return &scriptedProvider{block: f.block}, llm.ModelInfo{
				ID:           ref.Model,
				Backend:      ref.Backend,
				ContextLimit: 32768,
				State:        llm.StateLoaded,
			}, true
		}
	}
	return nil, llm.ModelInfo{}, false
}

func (f *fakeResolver) Clients() []Client {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Client(nil), f.clients...)
}

func (f *fakeResolver) Paired(client Client) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clients = append(f.clients, client)
	return nil
}

type scriptedProvider struct {
	block chan struct{}
}

func (p *scriptedProvider) ID() string                                          { return "local" }
func (p *scriptedProvider) Name() string                                        { return "Local" }
func (p *scriptedProvider) Health(context.Context) error                        { return nil }
func (p *scriptedProvider) ListModels(context.Context) ([]llm.ModelInfo, error) { return nil, nil }

func (p *scriptedProvider) Chat(ctx context.Context, _ llm.ChatRequest) (<-chan llm.StreamEvent, error) {
	events := make(chan llm.StreamEvent)
	go func() {
		defer close(events)
		if p.block != nil {
			select {
			case <-p.block:
			case <-ctx.Done():
				return
			}
		}
		events <- llm.StreamEvent{Type: llm.EventDelta, Text: "hallo"}
		events <- llm.StreamEvent{Type: llm.EventDone, Stats: &llm.GenerationStats{Source: llm.SourceLlamaCpp}}
	}()
	return events, nil
}

func startServer(t *testing.T, resolver Resolver) *Server {
	t.Helper()
	server := New(Options{
		Dir:      t.TempDir(),
		ID:       "host-id",
		Name:     "Werkstatt",
		Version:  "test",
		Port:     0,
		Resolver: resolver,
	})
	if err := server.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(server.Stop)
	if server.Port() == 0 {
		t.Fatal("the listener did not report a port")
	}
	return server
}

// peerClient trusts the test server's own certificate: the pinning check is the
// provider's job (internal/llm), and this client only has to reach the handler.
func peerClient() *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
}

func peerURL(server *Server, path string) string {
	return fmt.Sprintf("https://127.0.0.1:%d%s", server.Port(), path)
}

func pair(t *testing.T, server *Server) string {
	t.Helper()
	code, _, err := server.BeginPairing()
	if err != nil {
		t.Fatalf("BeginPairing: %v", err)
	}
	body := fmt.Sprintf(`{"wire":%d,"code":%q,"peerId":"guest","peerName":"Gast"}`, Wire, code)
	resp, err := peerClient().Post(peerURL(server, PathPair), "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("pair = %s: %s", resp.Status, raw)
	}
	var out PairResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode pair: %v", err)
	}
	return out.Token
}

func chatBody(t *testing.T, backend, model string) string {
	t.Helper()
	raw, err := json.Marshal(ChatRequest{
		Backend:  backend,
		Model:    model,
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "hallo"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPairingIssuesATokenOnce(t *testing.T) {
	resolver := &fakeResolver{shared: []llm.Ref{{Backend: "llamacpp", Model: "m"}}}
	server := startServer(t, resolver)
	code, expires, err := server.BeginPairing()
	if err != nil {
		t.Fatalf("BeginPairing: %v", err)
	}
	if !expires.After(time.Now()) {
		t.Fatal("the code expires in the past")
	}
	if len(code) != 6 {
		t.Fatalf("code = %q, want six digits", code)
	}
	token := pair(t, server)
	if token == "" {
		t.Fatal("pairing returned no token")
	}
	// The same code again is refused: a redeemed code is spent, which is what
	// makes it safe to read aloud.
	resp, err := peerClient().Post(peerURL(server, PathPair), "application/json",
		strings.NewReader(fmt.Sprintf(`{"wire":%d,"code":%q}`, Wire, code)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("second pairing with the same code = %s, want 403", resp.Status)
	}
	if got := len(resolver.Clients()); got != 1 {
		t.Fatalf("clients = %d, want one", got)
	}
}

func TestAWrongCodeIsRefusedAndBurnsTheCodeEventually(t *testing.T) {
	resolver := &fakeResolver{shared: []llm.Ref{{Backend: "llamacpp", Model: "m"}}}
	server := startServer(t, resolver)
	code, _, err := server.BeginPairing()
	if err != nil {
		t.Fatal(err)
	}
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	for i := 0; i < codeAttempts; i++ {
		resp, err := peerClient().Post(peerURL(server, PathPair), "application/json",
			strings.NewReader(fmt.Sprintf(`{"wire":%d,"code":%q}`, Wire, wrong)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("attempt %d = %s, want 403", i+1, resp.Status)
		}
	}
	// The right code no longer works either: the guesses spent it. Otherwise a
	// million-value code would be guessable one attempt at a time.
	resp, err := peerClient().Post(peerURL(server, PathPair), "application/json",
		strings.NewReader(fmt.Sprintf(`{"wire":%d,"code":%q}`, Wire, code)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("pairing after the attempts were spent = %s, want 403", resp.Status)
	}
}

func TestAMismatchedWireVersionIsRefusedBeforeATokenExists(t *testing.T) {
	resolver := &fakeResolver{shared: []llm.Ref{{Backend: "llamacpp", Model: "m"}}}
	server := startServer(t, resolver)
	code, _, err := server.BeginPairing()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := peerClient().Post(peerURL(server, PathPair), "application/json",
		strings.NewReader(fmt.Sprintf(`{"wire":%d,"code":%q}`, Wire+1, code)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatched wire = %s, want 400", resp.Status)
	}
	if got := len(resolver.Clients()); got != 0 {
		t.Fatalf("clients = %d, want none", got)
	}
}

func TestChatRefusesAModelThatIsNotShared(t *testing.T) {
	resolver := &fakeResolver{shared: []llm.Ref{{Backend: "llamacpp", Model: "shared"}}}
	server := startServer(t, resolver)
	token := pair(t, server)

	req, err := http.NewRequest(http.MethodPost, peerURL(server, PathChat),
		strings.NewReader(chatBody(t, "llamacpp", "not-shared")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := peerClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unshared model = %s, want 403", resp.Status)
	}
}

func TestChatNeedsAToken(t *testing.T) {
	resolver := &fakeResolver{shared: []llm.Ref{{Backend: "llamacpp", Model: "m"}}}
	server := startServer(t, resolver)
	pair(t, server)

	resp, err := peerClient().Post(peerURL(server, PathChat), "application/json",
		strings.NewReader(chatBody(t, "llamacpp", "m")))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token = %s, want 401", resp.Status)
	}
}

func TestASharedModelStreamsThrough(t *testing.T) {
	resolver := &fakeResolver{shared: []llm.Ref{{Backend: "llamacpp", Model: "m"}}}
	server := startServer(t, resolver)
	token := pair(t, server)

	req, err := http.NewRequest(http.MethodPost, peerURL(server, PathChat),
		strings.NewReader(chatBody(t, "llamacpp", "m")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := peerClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("chat = %s: %s", resp.Status, raw)
	}
	raw, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(raw), `"text":"hallo"`) {
		t.Fatalf("stream = %s, want the provider's delta", raw)
	}
	found := false
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimPrefix(line, "data: ")
		var frame Frame
		if json.Unmarshal([]byte(line), &frame) != nil || frame.Event == nil {
			continue
		}
		if frame.Event.Type == llm.EventDone && frame.Event.Stats != nil &&
			frame.Event.Stats.Source == llm.SourceLlamaCpp {
			found = true
		}
	}
	if !found {
		t.Fatalf("the stats frame did not survive the proxy: %s", raw)
	}
}

// TestASecondRequestWaitsAndSaysItsPosition pins the queue contract: a guest
// behind another gets a queued frame with its one-based position *before*
// anything is generated, and the answer still arrives.
func TestASecondRequestWaitsAndSaysItsPosition(t *testing.T) {
	resolver := &fakeResolver{
		shared: []llm.Ref{{Backend: "llamacpp", Model: "m"}},
		block:  make(chan struct{}),
	}
	server := startServer(t, resolver)
	token := pair(t, server)

	send := func() (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPost, peerURL(server, PathChat),
			strings.NewReader(chatBody(t, "llamacpp", "m")))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		return peerClient().Do(req)
	}

	first, err := send()
	if err != nil {
		t.Fatalf("first chat: %v", err)
	}
	defer first.Body.Close()

	second, err := send()
	if err != nil {
		t.Fatalf("second chat: %v", err)
	}
	defer second.Body.Close()

	// The queue frame is written and flushed before the slot is acquired, so it is
	// readable while the first request still holds the slot.
	buffer := make([]byte, 64)
	n, err := second.Body.Read(buffer)
	if err != nil && err != io.EOF {
		t.Fatalf("read queue frame: %v", err)
	}
	payload := string(buffer[:n])
	if !strings.Contains(payload, `"queued":1`) {
		t.Fatalf("second request's first frame = %q, want a queued position of 1", payload)
	}

	close(resolver.block)
	rest, _ := io.ReadAll(second.Body)
	if !strings.Contains(string(rest), `"text":"hallo"`) {
		t.Fatalf("the waiting request never got its answer: %s", rest)
	}
}

// TestIdentityKeepsOnlyWhatAnIDMayContain is the rule applied to every id that
// arrives from another machine: it becomes a key in the secret store, so its
// shape is decided here.
func TestIdentityKeepsOnlyWhatAnIDMayContain(t *testing.T) {
	for raw, want := range map[string]string{
		" ../A B:SECRET": "absecret",
		"a1b2-c3d4":      "a1b2-c3d4",
		"../../etc":      "etc",
		"9c8e...":        "9c8e",
		" ":              "",
	} {
		if got := Identity(raw); got != want {
			t.Errorf("Identity(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestAGuestIDFromTheNetworkIsStoredInAUsableShape pins the whole path: what a
// host records is the reduced id, and a guest that sends nothing usable is
// recorded under its token, which is still a key that can be revoked.
func TestAGuestIDFromTheNetworkIsStoredInAUsableShape(t *testing.T) {
	resolver := &fakeResolver{shared: []llm.Ref{{Backend: "llamacpp", Model: "m"}}}
	server := startServer(t, resolver)

	pairWith := func(peerID string) string {
		t.Helper()
		code, _, err := server.BeginPairing()
		if err != nil {
			t.Fatalf("BeginPairing: %v", err)
		}
		body := fmt.Sprintf(`{"wire":%d,"code":%q,"peerId":%q,"peerName":"Gast"}`, Wire, code, peerID)
		resp, err := peerClient().Post(peerURL(server, PathPair), "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("pair: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("pair = %s", resp.Status)
		}
		var out PairResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode pair: %v", err)
		}
		return out.Token
	}

	pairWith(" ../A B:SECRET")
	token := pairWith("///")
	clients := resolver.Clients()
	if len(clients) != 2 {
		t.Fatalf("clients = %+v, want two", clients)
	}
	if clients[0].ID != "absecret" {
		t.Fatalf("id = %q, want the sent value reduced to letters and digits", clients[0].ID)
	}
	if clients[1].ID != token[:12] {
		t.Fatalf("id = %q, want the token prefix %q", clients[1].ID, token[:12])
	}
}

func TestTheCertificateIsStableAcrossStarts(t *testing.T) {
	dir := t.TempDir()
	_, first, err := EnsureCert(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := EnsureCert(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" || first != second {
		t.Fatalf("fingerprints %q and %q, want one stable value", first, second)
	}
	if len(first) != 64 {
		t.Fatalf("fingerprint = %q, want 64 hex characters", first)
	}
	grouped := GroupFingerprint(first)
	if NormaliseFingerprint(grouped) != first {
		t.Fatalf("grouping changed the value: %q -> %q", grouped, NormaliseFingerprint(grouped))
	}
}

func TestInfoOnlyListsResolvableSharedModels(t *testing.T) {
	resolver := &fakeResolver{
		shared: []llm.Ref{
			{Backend: "llamacpp", Model: "m"},
			{Backend: "gone", Model: "missing"},
		},
		gone: "gone",
	}
	server := startServer(t, resolver)
	token := pair(t, server)

	req, err := http.NewRequest(http.MethodGet, peerURL(server, PathInfo), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := peerClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info Info
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.Wire != Wire || info.ID != "host-id" || info.Name != "Werkstatt" {
		t.Fatalf("manifest = %+v", info)
	}
	if len(info.Models) != 1 || info.Models[0].Model.ID != "m" {
		t.Fatalf("models = %+v, want only the resolvable one", info.Models)
	}
	if info.Models[0].Model.ContextLimit != 32768 {
		t.Errorf("context window = %d, want the host's 32768", info.Models[0].Model.ContextLimit)
	}
}
