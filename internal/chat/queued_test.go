package chat

import (
	"context"
	"testing"
	"time"

	"kichat/internal/config"
	"kichat/internal/events"
	"kichat/internal/llm"
)

// queuedProvider is a backend with one generation slot: it says how many requests
// are ahead before it answers, which is the shape internal/peer sends.
type queuedProvider struct {
	model llm.ModelInfo
	fail  bool
}

func (p *queuedProvider) ID() string                   { return "fake" }
func (p *queuedProvider) Name() string                 { return "Peer" }
func (p *queuedProvider) Health(context.Context) error { return nil }

func (p *queuedProvider) ListModels(context.Context) ([]llm.ModelInfo, error) {
	return []llm.ModelInfo{p.model}, nil
}

func (p *queuedProvider) Chat(context.Context, llm.ChatRequest) (<-chan llm.StreamEvent, error) {
	// Buffered and then closed, so every scripted event survives a Stop that
	// arrives at the same moment.
	ch := make(chan llm.StreamEvent, 3)
	ch <- llm.StreamEvent{Type: llm.EventQueued, Text: "2"}
	if p.fail {
		ch <- llm.StreamEvent{Type: llm.EventError, Error: "the peer went away"}
	} else {
		ch <- llm.StreamEvent{Type: llm.EventDelta, Text: "Antwort"}
		ch <- llm.StreamEvent{Type: llm.EventDone}
	}
	close(ch)
	return ch, nil
}

func statusesOnQueuedProvider(t *testing.T, fail bool) []map[string]any {
	t.Helper()
	st := newTestStore(t)
	makeChat(t, st)

	provider := &queuedProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded},
		fail:  fail,
	}
	settings := config.Default()
	settings.AutoTitle = false
	registry := llm.NewRegistry(nil)
	registry.Register(provider)
	log := &eventLog{}
	engine := NewEngine(st, registry, nil, func() config.Settings { return settings }, log.emit)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Frage"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") }) {
		t.Fatal("the turn did not finish")
	}
	var statuses []map[string]any
	for _, ev := range log.snapshot() {
		if ev.name == events.Status {
			statuses = append(statuses, ev.payload)
		}
	}
	return statuses
}

// TestAWaitingPeerRequestShowsItsPosition pins the visible half of the queue: the
// position arrives as a phase with the count beside it, and the sentence goes as
// soon as the answer starts. Without it a queued turn is indistinguishable from a
// hung one, which is the whole reason the frame exists.
func TestAWaitingPeerRequestShowsItsPosition(t *testing.T) {
	statuses := statusesOnQueuedProvider(t, false)
	if len(statuses) < 2 {
		t.Fatalf("statuses = %v, want the wait and its retraction", statuses)
	}
	if statuses[0]["phase"] != "peerQueued" || statuses[0]["ahead"] != "2" {
		t.Fatalf("first status = %v, want peerQueued carrying the position", statuses[0])
	}
	if got := statuses[len(statuses)-1]["phase"]; got != "idle" {
		t.Fatalf("last status = %v, want idle once the answer started", statuses[len(statuses)-1])
	}
}

// TestAWaitingPhaseDoesNotOutliveAFailedTurn: the peer can fail before its first
// token — it went away, the model was unshared, the queue filled — and the wait
// must not be left standing over the error.
func TestAWaitingPhaseDoesNotOutliveAFailedTurn(t *testing.T) {
	statuses := statusesOnQueuedProvider(t, true)
	if len(statuses) < 2 {
		t.Fatalf("statuses = %v, want the wait and its retraction", statuses)
	}
	if last := statuses[len(statuses)-1]["phase"]; last == "peerQueued" {
		t.Fatalf("last status = %v, want the wait retracted after the error", statuses[len(statuses)-1])
	}
}
