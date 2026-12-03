package peer

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"kichat/internal/llm"
)

const (
	// DefaultPort is offered rather than fixed: it is beside llama.cpp's own 9931,
	// in a range nothing else here claims, and a user who needs another number can
	// type one. Pairing carries the port, so a non-default one still discovers.
	DefaultPort = 9977

	// maxQueue is how many requests may wait behind the one generating. A shared
	// model has one slot in the default configuration (llama.cpp's `--parallel 1`),
	// so the queue is what turns "the peer is busy" into "yours starts next" —
	// up to a point. Past this the honest answer is "busy now", because a wait
	// with no bound looks exactly like a hang.
	maxQueue = 8

	// maxChatBody bounds one request. A project turn carries a long history, tool
	// results and attachments' text; eight megabytes is several times the largest
	// context any local model here can read, and it is a refusal rather than a
	// memory event if something goes wrong.
	maxChatBody = 8 << 20

	// maxJSONBody bounds the small requests.
	maxJSONBody = 64 << 10

	// codeTTL is how long a pairing code lives. Pairing is a person walking to the
	// other machine, so minutes, not seconds.
	codeTTL = 5 * time.Minute

	// codeAttempts is how many wrong guesses a code survives. Six digits is a
	// million values; a live server that counts is what makes it a code and not a
	// key.
	codeAttempts = 5
)

// Options is what a server needs to run.
type Options struct {
	// Dir holds the TLS key pair.
	Dir string
	// ID and Name identify this instance. ID is stable and is what a guest stores;
	// Name is for people.
	ID      string
	Name    string
	Version string
	// Port is the listener's port; 0 picks a free one, which is what a test asks
	// for and what the bridge avoids by resolving an empty setting to DefaultPort.
	Port int
	// Resolver is the app, seen through the three questions a peer asks.
	Resolver Resolver
	// Logf is optional diagnostics. It must never be handed prompt content: the
	// point of the peer link is that the host sees a guest's prompt in order to run
	// it, not that it keeps a copy.
	Logf func(format string, args ...any)
}

// Server is the peer listener.
type Server struct {
	opts Options

	mu          sync.Mutex
	listener    net.Listener
	httpServer  *http.Server
	port        int
	fingerprint string
	cert        tls.Certificate
	advertise   func() // set by discovery.go; stops the mDNS registration
	stopped     bool

	pairMu       sync.Mutex
	code         string
	codeExpires  time.Time
	codeFailures int

	queueMu sync.Mutex
	slots   map[string]chan struct{}
	waiting map[string]int
}

// New builds a server. Nothing listens until Start.
func New(opts Options) *Server {
	return &Server{
		opts:    opts,
		slots:   map[string]chan struct{}{},
		waiting: map[string]int{},
	}
}

// Start loads the certificate and begins listening on every interface.
//
// Every interface is the feature: a peer on the same network has to reach this
// one. What makes that acceptable is that the listener only speaks TLS, only
// answers with a valid token, and only serves the models the user shared — the
// model server behind it stays on loopback.
func (s *Server) Start() error {
	cert, fingerprint, err := EnsureCert(s.opts.Dir)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", s.opts.Port))
	if err != nil {
		return fmt.Errorf("peer listener: %w", err)
	}
	port := s.opts.Port
	if addr, ok := listener.Addr().(*net.TCPAddr); ok {
		port = addr.Port
	}
	mux := http.NewServeMux()
	mux.HandleFunc(PathIdentify, s.handleIdentify)
	mux.HandleFunc(PathInfo, s.handleInfo)
	mux.HandleFunc(PathPair, s.handlePair)
	mux.HandleFunc(PathChat, s.handleChat)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		// No write timeout: a streaming answer legitimately holds the response open
		// for minutes, and a deadline here would cut long local-model replies.
	}
	tlsListener := tls.NewListener(listener, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	})

	s.mu.Lock()
	s.cert = cert
	s.fingerprint = fingerprint
	s.listener = listener
	s.port = port
	s.httpServer = srv
	s.stopped = false
	s.mu.Unlock()

	go func() {
		if err := srv.Serve(tlsListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logf("peer listener stopped: %v", err)
			// A listener that died is not running. The panel asks Running(), and a
			// switch that says "on" while nothing answers is worse than none.
			s.mu.Lock()
			if s.httpServer == srv {
				s.stopped = true
			}
			s.mu.Unlock()
		}
	}()
	s.startAdvertising()
	return nil
}

// Stop closes the listener. A generation in flight is ended by its guest's
// connection closing, which cancels the context the backend request was made
// with; there is nothing here to wait for.
func (s *Server) Stop() {
	s.mu.Lock()
	advertise := s.advertise
	s.advertise = nil
	srv := s.httpServer
	s.httpServer = nil
	s.stopped = true
	s.mu.Unlock()

	if advertise != nil {
		advertise()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// Running reports whether the listener is up.
func (s *Server) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.httpServer != nil && !s.stopped
}

// Port is the port actually bound, which differs from the requested one when 0
// asked for any.
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.port
}

// Fingerprint is the identity a guest pins.
func (s *Server) Fingerprint() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fingerprint
}

// Addresses are the addresses a guest can dial, one per usable interface. The
// loopback address is left out: a peer on this machine does not need the network.
func (s *Server) Addresses() []string {
	s.mu.Lock()
	port := s.port
	s.mu.Unlock()
	if port == 0 {
		return nil
	}
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP.IsLoopback() || ipNet.IP.To4() == nil {
				continue
			}
			out = append(out, net.JoinHostPort(ipNet.IP.String(), fmt.Sprint(port)))
		}
	}
	return out
}

// BeginPairing mints a one-time code and returns when it expires. A second call
// replaces the first, so a code read aloud and forgotten does not stay live
// beside its replacement.
func (s *Server) BeginPairing() (string, time.Time, error) {
	value, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", time.Time{}, err
	}
	code := fmt.Sprintf("%06d", value.Int64())
	expires := time.Now().Add(codeTTL)

	s.pairMu.Lock()
	s.code = code
	s.codeExpires = expires
	s.codeFailures = 0
	s.pairMu.Unlock()
	return code, expires, nil
}

// PairingCode is the live code and its expiry, for the host's own screen.
//
// It is the one place the code is readable, and it belongs there: showing it to
// the person who is about to read it aloud is the point of pairing.
func (s *Server) PairingCode() (string, time.Time) {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if s.code == "" || time.Now().After(s.codeExpires) {
		return "", time.Time{}
	}
	return s.code, s.codeExpires
}

func (s *Server) logf(format string, args ...any) {
	if s.opts.Logf != nil {
		s.opts.Logf(format, args...)
	}
}

// --- handlers --------------------------------------------------------------

// handleIdentify answers without a token, and says nothing that matters: no
// model list, no guests, no code. It is what a guest reads to learn which
// certificate it is being offered before it has anything to authenticate with.
func (s *Server) handleIdentify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, Info{
		Wire:    Wire,
		ID:      s.opts.ID,
		Name:    s.opts.Name,
		Version: s.opts.Version,
		// Empty rather than nil: a nil slice marshals to `null`, and this body is
		// read by a program rather than only by this app's own decoder.
		Models: []SharedModel{},
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.authorize(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "a paired token is required"})
		return
	}
	writeJSON(w, http.StatusOK, s.info(r.Context()))
}

// info builds the manifest. A model whose provider cannot be resolved is left
// out rather than listed as broken: the guest's picker would offer a row that
// cannot answer, and the host's own panel already says why its server is down.
func (s *Server) info(ctx context.Context) Info {
	out := Info{
		Wire:    Wire,
		ID:      s.opts.ID,
		Name:    s.opts.Name,
		Version: s.opts.Version,
		Models:  []SharedModel{},
	}
	if s.opts.Resolver == nil {
		return out
	}
	for _, ref := range s.opts.Resolver.Shared() {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, model, ok := s.opts.Resolver.Resolve(probe, ref)
		cancel()
		if !ok {
			continue
		}
		model.Backend = ref.Backend
		out.Models = append(out.Models, SharedModel{Backend: ref.Backend, Model: model})
	}
	return out
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req PairRequest
	if err := decodeJSON(w, r, maxJSONBody, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.Wire != Wire {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("wire version %d is not %d: update one of the two KiChat installations", req.Wire, Wire),
		})
		return
	}
	if !s.redeem(req.Code) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "that code is wrong or has expired"})
		return
	}
	token, err := randomToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not issue a token"})
		return
	}
	// The id and the name come off the network, and the id is stored as a key in
	// the secret store and a row in this instance's settings: both are reduced to
	// what they may contain here rather than in whatever shape a peer chose to
	// send.
	client := Client{
		ID:        Identity(req.PeerID),
		Name:      shortText(req.PeerName, 64),
		Token:     token,
		CreatedAt: time.Now(),
	}
	if client.ID == "" {
		client.ID = token[:12]
	}
	if client.Name == "" {
		client.Name = client.ID
	}
	if s.opts.Resolver == nil || s.opts.Resolver.Paired(client) != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not record the pairing"})
		return
	}
	writeJSON(w, http.StatusOK, PairResponse{PeerID: s.opts.ID, PeerName: s.opts.Name, Token: token})
}

// redeem checks a code without leaking which half was wrong, and burns it on
// success. Attempts are counted per live code, not per source: the point is to
// make guessing a million values through the network impossible, and a global
// counter does that with one number.
func (s *Server) redeem(code string) bool {
	s.pairMu.Lock()
	defer s.pairMu.Unlock()
	if s.code == "" || time.Now().After(s.codeExpires) {
		return false
	}
	if s.codeFailures >= codeAttempts {
		s.code = ""
		return false
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(code)), []byte(s.code)) != 1 {
		s.codeFailures++
		return false
	}
	s.code = ""
	s.codeFailures = 0
	return true
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.authorize(r); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "a paired token is required"})
		return
	}
	var req ChatRequest
	if err := decodeJSON(w, r, maxChatBody, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if s.opts.Resolver == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "nothing is shared"})
		return
	}
	ref := req.Ref()
	provider, _, ok := s.opts.Resolver.Resolve(r.Context(), ref)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "that model is not shared by this instance",
		})
		return
	}

	flusher, _ := w.(http.Flusher)
	started := false
	startStream := func() {
		if started {
			return
		}
		started = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if flusher != nil {
			flusher.Flush()
		}
	}
	writeFrame := func(frame Frame) {
		raw, err := json.Marshal(frame)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
	}

	// The position is written before the wait, not after it: a guest that is third
	// in line has to hear something, or the turn looks exactly like a hung server.
	release, err := s.acquire(r.Context(), ref.Backend, func(position int) {
		startStream()
		writeFrame(Frame{Queued: position})
	})
	if err != nil {
		if started {
			writeFrame(Frame{Event: &llm.StreamEvent{Type: llm.EventError, Error: err.Error()}})
			return
		}
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"error": "the peer is busy with other requests",
		})
		return
	}
	defer release()
	startStream()

	stream, err := provider.Chat(r.Context(), req.ToLLM())
	if err != nil {
		writeFrame(Frame{Event: &llm.StreamEvent{Type: llm.EventError, Error: err.Error()}})
		return
	}
	for event := range stream {
		copied := event
		writeFrame(Frame{Event: &copied})
	}
}

// acquire takes the model's one generation slot or queues behind it, reporting
// the position to queued *before* it blocks.
//
// The callback is not a convenience: a request that is third in line has to be
// able to say so while it waits, and a function that returned only after the wait
// could not. It is called without the lock held, because a caller writing to a
// socket must never block another request's bookkeeping.
//
// A disconnected guest gives its place back: the wait is on the request's context,
// so a closed tab never leaves a phantom in line.
func (s *Server) acquire(ctx context.Context, key string, queued func(position int)) (func(), error) {
	s.queueMu.Lock()
	slot := s.slots[key]
	if slot == nil {
		slot = make(chan struct{}, 1)
		s.slots[key] = slot
	}
	// The free slot is taken without counting: a request that never waits sends no
	// queue frame.
	select {
	case slot <- struct{}{}:
		s.queueMu.Unlock()
		return func() { <-slot }, nil
	default:
	}
	ahead := s.waiting[key]
	if ahead >= maxQueue {
		s.queueMu.Unlock()
		return nil, errors.New("queue full")
	}
	s.waiting[key] = ahead + 1
	s.queueMu.Unlock()

	// One-based, and the request holding the slot counts: "one ahead of you" is
	// what the guest shows for the first request that has to wait.
	queued(ahead + 1)

	select {
	case slot <- struct{}{}:
		s.queueMu.Lock()
		s.waiting[key]--
		s.queueMu.Unlock()
		return func() { <-slot }, nil
	case <-ctx.Done():
		s.queueMu.Lock()
		s.waiting[key]--
		s.queueMu.Unlock()
		return nil, ctx.Err()
	}
}

func (s *Server) authorize(r *http.Request) (Client, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if token == "" || s.opts.Resolver == nil {
		return Client{}, false
	}
	for _, client := range s.opts.Resolver.Clients() {
		if client.Token == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(client.Token)) == 1 {
			client.Token = ""
			return client, true
		}
	}
	return Client{}, false
}

// --- helpers ---------------------------------------------------------------

// shortText keeps a name that came from another machine readable in a panel:
// trimmed, and cut by runes so a multi-byte character is never split.
func shortText(raw string, limit int) string {
	raw = strings.TrimSpace(raw)
	if r := []rune(raw); len(r) > limit {
		return string(r[:limit])
	}
	return raw
}

func randomToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, out any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("could not read the request: %w", err)
	}
	return nil
}
