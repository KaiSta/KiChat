package chat

import (
	"testing"
	"time"

	"kichat/internal/llm"
)

func TestThinkingLevelBelongsToTheTurnModelAndItsAdvertisedList(t *testing.T) {
	st := newTestStore(t)
	c := makeChat(t, st)
	replies := [][]llm.StreamEvent{
		{{Type: llm.EventDelta, Text: "one"}, {Type: llm.EventDone}},
		{{Type: llm.EventDelta, Text: "two"}, {Type: llm.EventDone}},
		{{Type: llm.EventDelta, Text: "three"}, {Type: llm.EventDone}},
	}
	provider := &fakeProvider{
		model: llm.ModelInfo{
			ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded,
			ThinkingLevels: []string{"off", "low", "xhigh"},
		},
		replies: replies,
	}
	engine, _ := newTestEngine(t, st, provider)

	setLevel := func(level string) {
		t.Helper()
		saved, err := st.GetChat(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		saved.ThinkingLevel = level
		if err := st.UpdateChat(saved); err != nil {
			t.Fatal(err)
		}
	}
	send := func(req TurnRequest) llm.ChatRequest {
		t.Helper()
		req.ChatID = c.ID
		req.Text = "hi"
		if err := engine.Send(req); err != nil {
			t.Fatalf("Send: %v", err)
		}
		if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning(c.ID) }) {
			t.Fatal("turn did not finish")
		}
		return provider.lastRequest()
	}

	setLevel("xhigh")
	if got := send(TurnRequest{}).ReasoningEffort; got != "xhigh" {
		t.Errorf("advertised level sent as %q, want xhigh", got)
	}

	setLevel("unadvertised")
	if got := send(TurnRequest{}).ReasoningEffort; got != "" {
		t.Errorf("unknown persisted level sent as %q, want empty", got)
	}

	// A one-turn model override uses another model, even on the same provider.
	// The chat keeps its own level for later turns.
	setLevel("xhigh")
	provider.mu.Lock()
	provider.model = llm.ModelInfo{
		ID: "other-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded,
		ThinkingLevels: []string{"off", "low", "xhigh"},
	}
	provider.mu.Unlock()
	if got := send(TurnRequest{Backend: "fake", Model: "other-model"}).ReasoningEffort; got != "" {
		t.Errorf("model override carried the chat's level as %q, want empty", got)
	}
	saved, err := st.GetChat(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ThinkingLevel != "xhigh" {
		t.Errorf("model override changed the saved chat level to %q", saved.ThinkingLevel)
	}
}
