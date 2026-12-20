// Package peer lets one KiChat instance use the models another instance runs.
//
// The shape is deliberately not a new inference protocol, and deliberately not
// the OpenAI-compatible one either: the wire carries this app's own request
// body, the only one that keeps num_ctx, an explicitly set temperature and the
// thinking switch. A peer is a small authenticated layer in front of the models
// an instance chooses to share: a manifest, a pairing ceremony, and one streaming
// chat request passed through to the provider the host already runs.
//
// Two rules hold the package together:
//
//   - The model server itself never leaves the loopback interface. KiChat starts
//     llama-server on 127.0.0.1 on purpose (internal/runtime/supervise.go), because
//     it has no authentication at all. What listens on the network is this
//     package, which owns the token, the allowlist and the queue.
//   - Nothing of the guest's is executed here. A peer's turn runs its tool loop
//     on its own machine; the host only does inference. So the worst a paired
//     guest can ask for is GPU time and an answer.
//
// The transport is TLS with a pinned self-signed certificate. The token
// authorizes a guest; the pin identifies the host. Neither substitutes for the
// other: encryption without the fingerprint comparison would protect the wire
// and still let a different machine claim the same name.
package peer

import (
	"context"
	"strings"
	"time"

	"kichat/internal/llm"
)

// Wire is the protocol version. Two instances of different versions refuse to
// pair rather than fail halfway through a turn: the request shape below is
// KiChat's own, and a field added or renamed on one side would surface as a
// model that answers nonsense.
const Wire = 1

// Route prefixes. `/peer/v1` rather than the bare root so a future version can
// live beside this one while paired guests migrate.
const (
	PathInfo = "/peer/v1/info"
	PathPair = "/peer/v1/pair"
	PathChat = "/peer/v1/chat"
)

// Info is the manifest a guest reads before it offers a single model: who this
// instance is, which protocol it speaks, its identity to pin, and the models it
// shares.
type Info struct {
	Wire    int           `json:"wire"`
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Version string        `json:"version"`
	Models  []SharedModel `json:"models"`
}

// SharedModel is one model this instance offers, with the backend it comes from.
//
// The pair is on the wire rather than only the model id because two backends can
// expose the same id — an `llama.cpp` server and a `custom` entry might both
// serve `qwen3-8b` — and a request that named only the id would be ambiguous at
// the host.
type SharedModel struct {
	Backend string        `json:"backend"`
	Model   llm.ModelInfo `json:"model"`
}

// PairRequest redeems a one-time code. The guest names itself so the host's
// panel can list who is connected rather than a row of ids.
type PairRequest struct {
	Wire     int    `json:"wire"`
	Code     string `json:"code"`
	PeerID   string `json:"peerId"`
	PeerName string `json:"peerName"`
}

// PairResponse carries the credential the guest keeps. The host's fingerprint is
// not part of it: the guest reads that from the TLS certificate it just verified
// itself, which is the only source that cannot be forged by whoever answers.
type PairResponse struct {
	PeerID   string `json:"peerId"`
	PeerName string `json:"peerName"`
	Token    string `json:"token"`
}

// Client is one paired guest, as the host keeps it.
//
// Token is the credential; it never crosses the bridge to the window and is
// never part of the settings blob. The bridge fills it from the secret store
// once per settings version (internal/main's peerClients) and blanks it on the
// way out to the window.
type Client struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Token     string    `json:"-"`
	CreatedAt time.Time `json:"createdAt"`
}

// ChatRequest is one generation asked of a peer. It mirrors llm.ChatRequest with
// JSON tags, which the internal type does not carry: that struct is the app's own
// vocabulary and renaming one of its fields for a wire format would tie two
// unrelated concerns together.
type ChatRequest struct {
	Backend         string               `json:"backend"`
	Model           string               `json:"model"`
	Messages        []llm.Message        `json:"messages"`
	Tools           []llm.ToolDefinition `json:"tools,omitempty"`
	Temperature     float64              `json:"temperature"`
	TemperatureSet  bool                 `json:"temperatureSet"`
	TopP            float64              `json:"topP"`
	MaxTokens       int                  `json:"maxTokens"`
	NumCtx          int                  `json:"numCtx,omitempty"`
	Seed            *int                 `json:"seed,omitempty"`
	KeepAlive       string               `json:"keepAlive,omitempty"`
	Think           *bool                `json:"think,omitempty"`
	ReasoningEffort string               `json:"reasoningEffort,omitempty"`
}

// Ref is the model this request names.
func (r ChatRequest) Ref() llm.Ref { return llm.Ref{Backend: r.Backend, Model: r.Model} }

// Identity reduces a value that came from another machine to what an id may
// contain here: lower case ASCII letters, digits, and the punctuation that
// survives a URL and a JSON key, at most 64 characters.
//
// It exists because a guest's claimed id arrives over the network and is stored
// as a key in the secret store and as a row in the settings blob. The shape of
// those is decided on this side, not by whoever sent the request.
func Identity(raw string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			out.WriteRune(r)
		case r == '-' || r == '_' || r == '.':
			out.WriteRune(r)
		}
		if out.Len() >= 64 {
			break
		}
	}
	return strings.Trim(out.String(), "-._")
}

// ToLLM converts a request from the wire into the provider's own shape.
func (r ChatRequest) ToLLM() llm.ChatRequest {
	return llm.ChatRequest{
		Model:           r.Model,
		Messages:        r.Messages,
		Tools:           r.Tools,
		Temperature:     r.Temperature,
		TemperatureSet:  r.TemperatureSet,
		TopP:            r.TopP,
		MaxTokens:       r.MaxTokens,
		NumCtx:          r.NumCtx,
		Seed:            r.Seed,
		KeepAlive:       r.KeepAlive,
		Think:           r.Think,
		ReasoningEffort: r.ReasoningEffort,
	}
}

// FromLLM converts a provider request into the wire shape.
func FromLLM(backend string, req llm.ChatRequest) ChatRequest {
	return ChatRequest{
		Backend:         backend,
		Model:           req.Model,
		Messages:        req.Messages,
		Tools:           req.Tools,
		Temperature:     req.Temperature,
		TemperatureSet:  req.TemperatureSet,
		TopP:            req.TopP,
		MaxTokens:       req.MaxTokens,
		NumCtx:          req.NumCtx,
		Seed:            req.Seed,
		KeepAlive:       req.KeepAlive,
		Think:           req.Think,
		ReasoningEffort: req.ReasoningEffort,
	}
}

// Frame is one server-sent event of a peer chat. Exactly one field is set.
//
// Queued is its own frame because a wait is not a phase of the answer: the guest
// has to be able to say "two requests ahead of yours" while nothing is being
// generated, and the shared StreamEvent vocabulary has no way to say a number
// that is not a token count.
type Frame struct {
	Queued int              `json:"queued,omitempty"`
	Event  *llm.StreamEvent `json:"event,omitempty"`
}

// Resolver is what the host needs from the rest of the app to answer a guest:
// which models it offers, and the provider that serves one of them.
//
// It is a callback rather than a registry field so this package never imports
// the app or the registry: a settings save replaces the registry wholesale, and a
// server holding yesterday's pointer would answer with a provider that no longer
// owns the model.
type Resolver interface {
	// Shared lists the models this instance offers right now, as "backend/model"
	// references.
	Shared() []llm.Ref
	// Resolve returns the provider for a shared model and its metadata, or ok
	// false when the reference is not one of Shared(). The allowlist is enforced
	// there rather than in this package's handlers so there is one place that
	// decides what a guest may reach.
	Resolve(ctx context.Context, ref llm.Ref) (llm.Provider, llm.ModelInfo, bool)
	// Clients lists the paired guests, with their tokens filled in from the
	// secret store — read once per settings change rather than once per request.
	Clients() []Client
	// Paired is called after a code is redeemed, so the caller can persist the
	// guest and its token.
	Paired(Client) error
}
