package peer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kichat/internal/llm"
)

// peerServer is a peer that never runs this package's own listener: what is
// tested here is the client half — the pin, the manifest mapping and the frame
// translation — and a plain TLS server is the smallest thing that can put those
// on a real socket.
func peerServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, string) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	sum := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	return server, hex.EncodeToString(sum[:])
}

func TestClientListsThroughTheManifest(t *testing.T) {
	server, pin := peerServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(Info{
			Wire: Wire,
			ID:   "host",
			Name: "Werkstatt",
			Models: []SharedModel{{
				Backend: "llamacpp",
				Model: llm.ModelInfo{
					ID:           "qwen3-8b",
					ContextLimit: 8192,
					State:        llm.StateLoaded,
					Capabilities: []string{llm.CapTools},
				},
			}},
		})
	})

	guest := newClient("peer1", "Werkstatt", server.URL, "secret", pin)
	models, err := guest.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("models = %+v, want one", models)
	}
	// The model belongs to this provider, not to the host's backend: every other
	// part of the app addresses a model by the backend that serves it here, and the
	// host's own names would produce rows nothing can select.
	if models[0].Backend != "peer1" {
		t.Fatalf("backend = %q, want the peer entry", models[0].Backend)
	}
	if models[0].ContextLimit != 8192 || models[0].State != llm.StateLoaded {
		t.Fatalf("model = %+v, want the host's window and state", models[0])
	}
}

func TestClientRefusesAWrongKey(t *testing.T) {
	server, _ := peerServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(Info{Wire: Wire})
	})
	wrong := strings.Repeat("ab", 32)
	guest := newClient("peer1", "Werkstatt", server.URL, "secret", wrong)
	if err := guest.Health(context.Background()); err == nil {
		t.Fatal("a certificate that is not the pinned one was accepted")
	} else if !strings.Contains(err.Error(), "not the one that was paired") {
		t.Fatalf("error = %v, want the pinned-certificate sentence", err)
	}
}

func TestClientRefusesAProtocolItDoesNotSpeak(t *testing.T) {
	server, pin := peerServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(Info{Wire: Wire + 1})
	})
	guest := newClient("peer1", "Werkstatt", server.URL, "secret", pin)
	if err := guest.Health(context.Background()); err == nil {
		t.Fatal("a newer wire version was accepted")
	}
}

func TestClientStreamsFramesAndQueuePositions(t *testing.T) {
	var body ChatRequest
	server, pin := peerServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == PathInfo {
			_ = json.NewEncoder(w).Encode(Info{
				Wire: Wire,
				ID:   "host",
				Models: []SharedModel{{
					Backend: "llamacpp",
					Model:   llm.ModelInfo{ID: "qwen3-8b", State: llm.StateLoaded},
				}},
			})
			return
		}
		if r.URL.Path != PathChat {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, frame := range []Frame{
			{Queued: 2},
			{Event: &llm.StreamEvent{Type: llm.EventDelta, Text: "hallo"}},
			{Event: &llm.StreamEvent{Type: llm.EventDone, Stats: &llm.GenerationStats{Source: llm.SourceLlamaCpp}}},
		} {
			raw, _ := json.Marshal(frame)
			fmt.Fprintf(w, "data: %s\n\n", raw)
			if flusher != nil {
				flusher.Flush()
			}
		}
	})

	guest := newClient("peer1", "Werkstatt", server.URL, "secret", pin)
	if _, err := guest.ListModels(context.Background()); err != nil {
		t.Fatalf("ListModels: %v", err)
	}

	stream, err := guest.Chat(context.Background(), llm.ChatRequest{
		Model:          "qwen3-8b",
		Messages:       []llm.Message{{Role: llm.RoleUser, Content: "hallo"}},
		Temperature:    0,
		TemperatureSet: true,
		NumCtx:         4096,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	var text, queued string
	var stats *llm.GenerationStats
	for event := range stream {
		switch event.Type {
		case llm.EventDelta:
			text += event.Text
		case llm.EventQueued:
			queued = event.Text
		case llm.EventDone:
			stats = event.Stats
		}
	}
	if text != "hallo" {
		t.Fatalf("text = %q, want the streamed delta", text)
	}
	if queued != "2" {
		t.Fatalf("queue = %q, want the position the host sent", queued)
	}
	if stats == nil || stats.Source != llm.SourceLlamaCpp {
		t.Fatalf("stats = %+v, want the host's own measurement", stats)
	}
	// The request keeps the details the OpenAI wire would silently drop, which is
	// why the peer speaks this app's own shape rather than that one.
	if body.Backend != "llamacpp" || body.NumCtx != 4096 || !body.TemperatureSet {
		t.Fatalf("request = %+v, want the host's backend and the per-request details", body)
	}
}

// TestAPeerAddressWithoutTLSIsStillTLS pins the one thing that must not be
// negotiable: a peer link never travels in the clear, so an address typed as
// http:// is dialled as https:// rather than quietly working insecurely.
func TestAPeerAddressWithoutTLSIsStillTLS(t *testing.T) {
	guest := newClient("peer1", "Werkstatt", "http://192.168.1.20:9977", "secret", "ab")
	if !strings.HasPrefix(guest.baseURL, "https://") {
		t.Fatalf("baseURL = %q, want https", guest.baseURL)
	}
}

func TestProviderForRefusesAPeerWithoutAPin(t *testing.T) {
	if p := ProviderFor(llm.BackendConfig{ID: "p", Kind: "peer", BaseURL: "https://h:1"}); p != nil {
		t.Fatal("a peer without a pinned key was built")
	}
	if p := ProviderFor(llm.BackendConfig{ID: "p", Kind: "ollama"}); p != nil {
		t.Fatal("a non-peer kind was built by the peer factory")
	}
}
