package peer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"kichat/internal/llm"
)

// ProviderFor builds the guest side of a peer: another instance's shared
// models, presented through this app's own provider interface.
//
// It is a factory because the registry cannot construct it — that would make
// internal/llm depend on this package, which depends on internal/llm — and a
// backend kind the registry does not own is exactly what llm.NewRegistry's
// factory list is for. It returns nil for every other kind, and for a peer with
// no pin: a self-signed certificate with nothing pinned authenticates nothing,
// so such an entry is refused rather than trusted.
func ProviderFor(cfg llm.BackendConfig) llm.Provider {
	if cfg.Kind != "peer" || strings.TrimSpace(cfg.Pin) == "" {
		return nil
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = strings.TrimSpace(cfg.BaseURL)
	}
	return newClient(cfg.ID, name, cfg.BaseURL, cfg.APIKey, cfg.Pin)
}

// client is another KiChat instance's shared models.
//
// It is not an OpenAI-compatible client on purpose: the peer answers a manifest
// that already carries what the app needs from a model — the loaded context
// window, capabilities, whether it is resident — and it answers a request shape
// that keeps the per-request details (temperature set, num_ctx, think) the
// OpenAI wire would silently drop. What crosses the network is this app's own
// vocabulary, versioned by Wire.
//
// Transport is TLS with the host's certificate pinned at pairing time. The token
// authorizes this guest; the pin is what makes the certificate mean anything,
// since a self-signed one proves nothing by itself.
type client struct {
	id      string
	name    string
	baseURL string
	token   string
	// http is built around the pin, which is where that value lives from here on:
	// a second copy of it beside this client would be one more place to keep in
	// step for no reader.
	http *http.Client

	mu sync.Mutex
	// refs maps the model id this provider advertises to the host's own pair.
	// Two shared backends can expose the same id; the first one listed wins, and
	// the host resolves by the pair rather than by the id, so a request is never
	// ambiguous even when the listing had to drop a duplicate.
	refs map[string]peerRef
}

type peerRef struct{ backend, model string }

// errPin is what a certificate that is not the pinned one looks like.
var errPin = errors.New("the peer's certificate is not the one that was paired")

func newClient(id, name, baseURL, token, pin string) *client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !strings.HasPrefix(baseURL, "https://") {
		// A peer link is HTTPS or it is nothing: a plaintext entry would send
		// prompts and the token in the clear, which is the one thing this design
		// exists to avoid. Rewriting here means an address typed as http:// fails
		// with a reason instead of quietly working insecurely.
		baseURL = strings.Replace(baseURL, "http://", "https://", 1)
	}
	return &client{
		id:      id,
		name:    name,
		baseURL: baseURL,
		token:   token,
		http:    pinnedClient(pin),
		refs:    map[string]peerRef{},
	}
}

// pinnedClient builds an HTTP client that trusts exactly one key.
//
// InsecureSkipVerify is not "skip security": the chain is replaced by the pin
// compared below, not removed. The peer's certificate is self-signed, so there
// is no authority to check it against; the pin is the check, and it is the key a
// person confirmed on two screens during pairing. A different key fails the
// handshake before a request is written.
func pinnedClient(pin string) *http.Client {
	want := NormaliseFingerprint(pin)
	config := &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The chain is replaced by the pin compared in VerifyPeerCertificate.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errPin
			}
			cert, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
			if hex.EncodeToString(sum[:]) != want {
				return errPin
			}
			return nil
		},
	}
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig:     config,
			MaxIdleConnsPerHost: 4,
		},
		// No client timeout: a chat stream is held open for as long as the model
		// answers, and the turn's own context does the cancelling.
	}
}

func (c *client) ID() string   { return c.id }
func (c *client) Name() string { return c.name }

// Health asks the manifest, which is the same request the listing uses: a peer
// that answers one answers both.
func (c *client) Health(ctx context.Context) error {
	_, err := c.info(ctx)
	return err
}

// ListModels returns the peer's shared models, attributed to this provider so
// the rest of the app addresses them the way it addresses any backend's.
func (c *client) ListModels(ctx context.Context) ([]llm.ModelInfo, error) {
	info, err := c.info(ctx)
	if err != nil {
		return nil, err
	}
	refs := make(map[string]peerRef, len(info.Models))
	models := make([]llm.ModelInfo, 0, len(info.Models))
	for _, shared := range info.Models {
		model := shared.Model
		if _, exists := refs[model.ID]; exists {
			continue
		}
		refs[model.ID] = peerRef{backend: shared.Backend, model: model.ID}
		model.Backend = c.id
		models = append(models, model)
	}
	c.mu.Lock()
	c.refs = refs
	c.mu.Unlock()
	return models, nil
}

func (c *client) info(ctx context.Context) (Info, error) {
	var info Info
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+PathInfo, nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return info, c.transportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return info, c.statusError(resp)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&info); err != nil {
		return info, fmt.Errorf("%s answered something this app does not understand: %w", c.name, err)
	}
	if info.Wire != Wire {
		return info, fmt.Errorf("%s speaks peer protocol %d, this app speaks %d", c.name, info.Wire, Wire)
	}
	return info, nil
}

// Chat streams one request through the peer.
func (c *client) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.StreamEvent, error) {
	ref, ok := c.refFor(req.Model)
	if !ok {
		// The catalogue may not have been listed yet in this process (a chat
		// opened before the first refresh), so one listing settles it rather than
		// failing a turn over bookkeeping.
		if _, err := c.ListModels(ctx); err != nil {
			return nil, err
		}
		if ref, ok = c.refFor(req.Model); !ok {
			return nil, llm.ErrModelNotFound
		}
	}
	body, err := json.Marshal(FromLLM(ref.backend, req))
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+PathChat, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, c.transportError(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, c.statusError(resp)
	}

	events := make(chan llm.StreamEvent)
	go func() {
		defer close(events)
		defer resp.Body.Close()
		reader := llm.NewSSEReader(resp.Body)
		for {
			payload, err := reader.Next()
			if err != nil {
				if err != io.EOF && ctx.Err() == nil {
					events <- llm.StreamEvent{Type: llm.EventError, Error: err.Error()}
				}
				return
			}
			var frame Frame
			if err := json.Unmarshal(payload, &frame); err != nil {
				continue
			}
			if frame.Queued > 0 {
				events <- llm.StreamEvent{Type: llm.EventQueued, Text: strconv.Itoa(frame.Queued)}
				continue
			}
			if frame.Event == nil {
				continue
			}
			select {
			case events <- *frame.Event:
			case <-ctx.Done():
				return
			}
		}
	}()
	return events, nil
}

func (c *client) refFor(model string) (peerRef, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ref, ok := c.refs[model]
	return ref, ok
}

// transportError turns a dial or handshake failure into something a person can
// act on. The pin case is separated because it is not a network problem: the
// machine answered, and it is not the one that was paired.
func (c *client) transportError(err error) error {
	if errors.Is(err, errPin) {
		return errPin
	}
	return fmt.Errorf("%s: %w", c.name, err)
}

// statusError reads the peer's own sentence, which is more useful than an HTTP
// code: the host says which model is not shared or that the queue is full, and
// the guest shows that rather than a translation of "403".
func (c *client) statusError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	var payload struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &payload)
	message := strings.TrimSpace(payload.Error)
	if message == "" {
		message = strings.TrimSpace(string(raw))
	}
	if message == "" {
		message = resp.Status
	}
	return &llm.HTTPError{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Body:       message,
		URL:        c.baseURL,
	}
}
