package chat

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kichat/internal/config"
	"kichat/internal/events"
	"kichat/internal/llm"
	"kichat/internal/store"
	"kichat/internal/tools"
	"kichat/internal/uimsg"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// fakeProvider is a scripted backend. Each entry in replies is one generation.
type fakeProvider struct {
	// id and name let a test register a second backend, so it can pin that a
	// compaction runs on a model other than the chat's own.
	id   string
	name string

	replies [][]llm.StreamEvent
	model   llm.ModelInfo
	// refusals, indexed by call number, fails a generation before a single byte
	// streams — that is what a backend refusing the request looks like from the
	// engine's side, and what an oversized request arrives as. A nil entry answers
	// normally.
	refusals []error
	// ceiling, when > 0, publishes a per-request ceiling (llm.RequestCeiling).
	// Groq's is its per-minute token allowance: much smaller than the model's
	// window, and the largest request the account may send.
	ceiling int
	// allowance, when its limit is > 0, publishes what the minute has left for
	// *requests* (llm.RequestAllowance): the rate the vendor stated and this app's own
	// spend. It is the reading a tool-heavy turn is planned against, so a test about
	// the pacing of a turn sets it and every other test leaves it at the zero value —
	// which is the backend that has stated no rate, and therefore no plan at all.
	allowance llm.Allowance
	// ceilingSource is where that ceiling came from, defaulting to a refusal.
	ceilingSource string
	// blockAfter, when > 0, makes a generation stall after that many events until
	// the context is cancelled. That is how a Stop button feels to the engine.
	blockAfter int
	// toggleThinking marks a backend whose request accepts the thinking toggle
	// (LM Studio's `enable_thinking`), so compaction asks it not to think even
	// though the model advertises no thinking capability.
	toggleThinking bool

	mu       sync.Mutex
	calls    int
	requests []llm.ChatRequest
	started  chan struct{}
}

func (f *fakeProvider) ID() string {
	if f.id != "" {
		return f.id
	}
	return "fake"
}

func (f *fakeProvider) Name() string {
	if f.name != "" {
		return f.name
	}
	return "Fake"
}

// CanToggleThinking implements llm.ThinkingToggle.
func (f *fakeProvider) CanToggleThinking() bool { return f.toggleThinking }

// RequestAllowance implements llm.RequestAllowance, and answers the zero value unless a test
// stated one — which is the shape of a backend whose request rate nothing has measured, and
// the state every turn that is not paced is in.
func (f *fakeProvider) RequestAllowance(string) llm.Allowance { return f.allowance }

// RequestCeiling implements llm.RequestCeiling. It answers the zero value unless a
// test published a ceiling, which is the shape of a backend that reports a window and
// no budget. The source is a parameter rather than a constant so a test can pin that
// the two routes to a ceiling — the vendor's refusal and the budget header of an
// ordinary answer — are reported as what they are.
func (f *fakeProvider) RequestCeiling(string) llm.Ceiling {
	if f.ceiling <= 0 {
		return llm.Ceiling{}
	}
	source := f.ceilingSource
	if source == "" {
		source = llm.CeilingFromRefusal
	}
	return llm.Ceiling{Tokens: f.ceiling, Source: source}
}

func (f *fakeProvider) Health(context.Context) error { return nil }
func (f *fakeProvider) ListModels(context.Context) ([]llm.ModelInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []llm.ModelInfo{f.model}, nil
}

func (f *fakeProvider) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.StreamEvent, error) {
	f.mu.Lock()
	idx := f.calls
	f.calls++
	f.requests = append(f.requests, req)
	var events []llm.StreamEvent
	if idx < len(f.replies) {
		events = f.replies[idx]
	}
	var refusal error
	if idx < len(f.refusals) {
		refusal = f.refusals[idx]
	}
	block := f.blockAfter
	if f.started != nil && idx == 0 {
		close(f.started)
	}
	f.mu.Unlock()

	if refusal != nil {
		return nil, refusal
	}

	// The channel is buffered for every scripted event, so delivery never blocks.
	// A select against ctx.Done() would instead drop an already-scripted event
	// whenever Stop cancelled first — both cases become ready at once and Go
	// picks one at random — which is what made the "Stop keeps the partial
	// output" assertion flaky under the race detector.
	ch := make(chan llm.StreamEvent, len(events)+1)
	go func() {
		defer close(ch)
		for i, ev := range events {
			ch <- ev
			if block > 0 && i+1 >= block {
				<-ctx.Done()
				return
			}
		}
	}()
	return ch, nil
}

func (f *fakeProvider) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeProvider) lastRequest() llm.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return llm.ChatRequest{}
	}
	return f.requests[len(f.requests)-1]
}

// requestAt returns the nth request the provider was given, so a test can compare
// a retry against the attempt it followed.
func (f *fakeProvider) requestAt(i int) llm.ChatRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.requests) {
		return llm.ChatRequest{}
	}
	return f.requests[i]
}

type capturedEvent struct {
	name    string
	payload map[string]any
}

// eventLog collects the events a test engine emits. The engine emits from its
// own goroutine, so every read has to take the lock: reading the slice directly
// raced with the emitter, which `go test -race` caught.
type eventLog struct {
	mu     sync.Mutex
	events []capturedEvent
}

func (l *eventLog) emit(name string, payload any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m, _ := payload.(map[string]any)
	l.events = append(l.events, capturedEvent{name: name, payload: m})
}

// snapshot returns a copy of the events seen so far, so a caller can iterate
// without holding the lock.
func (l *eventLog) snapshot() []capturedEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]capturedEvent(nil), l.events...)
}

func newTestEngine(t *testing.T, st *store.Store, provider llm.Provider) (*Engine, *eventLog) {
	t.Helper()
	settings := config.Default()
	settings.AutoTitle = false
	settings.ToolIterations = 3

	registry := llm.NewRegistry(nil)
	registry.Register(provider)

	log := &eventLog{}
	engine := NewEngine(st, registry, nil, func() config.Settings { return settings }, log.emit)
	return engine, log
}

// gatedProvider is a backend whose model list is held open by the test. The listing every turn
// asks for is its slowest opening step, and only a listing stopped mid-flight shows what the
// window has to draw meanwhile.
type gatedProvider struct {
	*fakeProvider
	asked    chan struct{}
	release  chan struct{}
	askOnce  sync.Once
	goneOnce sync.Once
}

func (g *gatedProvider) ListModels(ctx context.Context) ([]llm.ModelInfo, error) {
	g.askOnce.Do(func() { close(g.asked) })
	<-g.release
	return g.fakeProvider.ListModels(ctx)
}

// release once, however often the test asks: a turn left waiting on the gate would hold the
// store open past the end of the test.
func (g *gatedProvider) open() { g.goneOnce.Do(func() { close(g.release) }) }

// TestTheUsersOwnMessageIsStoredBeforeTheBackendIsAsked pins the order the window depends on:
// the message is in the transcript while the backends are still being asked for their models.
//
// The bug was that order. The turn wrote the row itself, as its fourth step — after opening the
// chat and after a fresh listing of every configured backend — so on a machine where that listing
// is slow the composer turned into Stop and the person's own sentence was missing from the
// transcript until the model began to answer.
func TestTheUsersOwnMessageIsStoredBeforeTheBackendIsAsked(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	provider := &gatedProvider{
		fakeProvider: &fakeProvider{
			model:   llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded},
			replies: [][]llm.StreamEvent{{{Type: llm.EventDelta, Text: "Antwort"}, {Type: llm.EventDone}}},
		},
		asked:   make(chan struct{}),
		release: make(chan struct{}),
	}
	engine, captured := newTestEngine(t, st, provider)
	t.Cleanup(provider.open)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Hallo"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !waitFor(t, 3*time.Second, func() bool {
		select {
		case <-provider.asked:
			return true
		default:
			return false
		}
	}) {
		t.Fatal("the turn never asked the backend for its models")
	}

	// The listing is still waiting at this point, which is exactly the moment the message has to
	// be on screen: the window draws what the store holds once the backend has published it.
	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Content != "Hallo" || messages[0].Role != string(llm.RoleUser) {
		t.Fatalf("stored while the backend is still being asked = %+v, want the user's own message", messages)
	}
	var published bool
	for _, ev := range captured.snapshot() {
		if ev.name != events.Message {
			continue
		}
		if msg, ok := ev.payload["message"].(store.Message); ok && msg.Content == "Hallo" {
			published = true
		}
	}
	if !published {
		t.Fatal("the user's message was stored but never emitted")
	}

	provider.open()
	if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") }) {
		t.Fatal("the turn did not finish")
	}
}

// TestASendIntoAGoneBackendStoresNothing pins what the early write must not do. The turn refuses a
// backend that is no longer configured before it reaches the model, and it used to refuse before
// the message was written; because the row is now written first, the two had to be kept in step.
// Otherwise the transcript would keep a message the app never answered and never offered to resend.
func TestASendIntoAGoneBackendStoresNothing(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	gone := store.Chat{
		ID: "chat-2", Title: "Gone", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Backend: "gone", Model: "gone-model", SystemPrompt: "Du bist ein Assistent.",
		Temperature: 0.7, TopP: 0.9, AutoCompact: false,
	}
	if err := st.CreateChat(gone); err != nil {
		t.Fatalf("create chat: %v", err)
	}
	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded},
	}
	engine, captured := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-2", Text: "Hallo"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-2") }) {
		t.Fatal("the turn did not finish")
	}

	messages, err := st.ListMessages("chat-2")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 0 {
		t.Fatalf("stored %+v for a send the turn refused", messages)
	}
	// The refusal itself still reaches the window, which is the only thing that explains it.
	var told bool
	for _, ev := range captured.snapshot() {
		if ev.name == events.Error && ev.payload["chatId"] == "chat-2" && ev.payload["error"] != "" {
			told = true
		}
	}
	if !told {
		t.Fatal("the refusal was never reported")
	}
}

func makeChat(t *testing.T, st *store.Store) store.Chat {
	t.Helper()
	c := store.Chat{
		ID: "chat-1", Title: "Test", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		Backend: "fake", Model: "fake-model", SystemPrompt: "Du bist ein Assistent.",
		Temperature: 0.7, TopP: 0.9, AutoCompact: false,
	}
	if err := st.CreateChat(c); err != nil {
		t.Fatalf("create chat: %v", err)
	}
	return c
}

// TestStreamFailureMarksTheReplyIncomplete pins what a reply looks like when the
// backend stops delivering it halfway. The partial text is kept, but the row may
// not claim to be complete: nothing else would explain a sentence that simply
// ends, and the context meter would count a finished answer that never arrived.
func TestStreamFailureMarksTheReplyIncomplete(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded},
		replies: [][]llm.StreamEvent{{
			{Type: llm.EventDelta, Text: "Halbe Antwort"},
			{Type: llm.EventError, Error: "Die Verbindung wurde unterbrochen: unexpected EOF"},
		}},
	}
	engine, captured := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Hallo"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") }) {
		t.Fatal("turn did not finish")
	}

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	var assistant *store.Message
	for i := range messages {
		if messages[i].Role == string(llm.RoleAssistant) {
			assistant = &messages[i]
		}
	}
	if assistant == nil {
		t.Fatal("no assistant message persisted")
	}
	if assistant.Content != "Halbe Antwort" {
		t.Errorf("content = %q, want the partial text to be kept", assistant.Content)
	}
	if assistant.Status != store.StatusFailed {
		t.Errorf("status = %q, want %q", assistant.Status, store.StatusFailed)
	}
	if assistant.StopReason != "stream_error" {
		t.Errorf("stop reason = %q, want stream_error", assistant.StopReason)
	}

	sawError := false
	for _, ev := range captured.snapshot() {
		if ev.name == events.Error {
			sawError = true
		}
	}
	if !sawError {
		t.Error("the failed stream was never reported to the UI")
	}
}

// TestToolRoundLimitIsReportedToTheUser covers the end of a tool loop: when the
// iteration budget runs out while the model is still asking for tools, the chat
// ends on tool results with no answer. That used to be silent — the turn looked
// as though it had produced nothing at all.
func TestToolRoundLimitIsReportedToTheUser(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	call := "```tool_call\n{\"name\": \"search_web\", \"arguments\": {\"query\": \"mietrecht\"}}\n```"
	reply := []llm.StreamEvent{{Type: llm.EventDelta, Text: call}}
	provider := &fakeProvider{
		model: llm.ModelInfo{
			ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded,
			// A capability list without tools keeps the text protocol in play.
			Capabilities: []string{"vision"},
		},
		replies: [][]llm.StreamEvent{reply, reply, reply, reply, reply, reply},
	}
	engine, captured := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Recherchiere Mietrecht"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !waitFor(t, 5*time.Second, func() bool { return !engine.IsRunning("chat-1") }) {
		t.Fatal("turn did not finish")
	}

	// newTestEngine sets ToolIterations to 3.
	if n := provider.requestCount(); n != 3 {
		t.Errorf("generations = %d, want the 3-iteration cap", n)
	}
	var warning string
	for _, ev := range captured.snapshot() {
		if ev.name == events.Warning {
			if text, ok := ev.payload["warning"].(string); ok {
				warning = text
			}
		}
	}
	if warning == "" {
		t.Fatal("the user was never told the tool rounds ran out")
	}
	// A code rather than a sentence: the window words it, and the code is what the
	// dictionary test can check for a translation in all three languages.
	message, ok := uimsg.Parse(warning)
	if !ok || message.Code != "chat.maxRounds" {
		t.Errorf("warning = %q, want the chat.maxRounds code", warning)
	}
}

// TestAToolCallTheBackendSentWithoutArgumentsTakesThemFromTheText is the failure a local
// model hit and a user reported as "web search is broken": the model writes its template's
// own shape — the tool named in an attribute, the arguments as the body — and the backend
// recognises the name but not the body, so the engine is handed `search_web` with `{}` while
// the queries sit in the reply's text. The card read "query is missing" and two of the three
// searches were never made.
//
// The text protocol used to be parsed only for a request without native tools, which this
// model does have; now it is parsed either way, and a call that arrived empty is replaced by
// what the model actually asked for.
func TestAToolCallTheBackendSentWithoutArgumentsTakesThemFromTheText(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	const reply = "Ich suche.\n\n" +
		"<tool_call> <function=search_web> {\"query\": \"Nachrichten Deutschland heute\", \"count\": 8} </function> </tool_call>" +
		" <tool_call> <function=search_web> {\"query\": \"Nachrichten Europa aktuell\", \"count\": 8} </function> </tool_call>"
	provider := &fakeProvider{
		model: llm.ModelInfo{
			ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded,
			// A model the app may hand tools to natively, which is what the backend in the
			// report was: it parsed the name and nothing else.
			Capabilities: []string{llm.CapTools},
		},
		replies: [][]llm.StreamEvent{
			{
				{Type: llm.EventDelta, Text: reply},
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "call_1", Name: "search_web", Arguments: "{}"}},
			},
			{{Type: llm.EventDelta, Text: "Fertig."}},
		},
	}
	registry := llm.NewRegistry(nil)
	registry.Register(provider)
	settings := config.Default()
	settings.AutoTitle = false
	settings.ToolIterations = 3
	engine := NewEngine(st, registry, &tools.Service{Store: st},
		func() config.Settings { return settings }, (&eventLog{}).emit)

	turn(t, engine, "chat-1", "Nachrichten")

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	var calls []llm.ToolCall
	visible := ""
	for _, m := range messages {
		if m.Role != string(llm.RoleAssistant) || m.ToolCallsJSON == "" {
			continue
		}
		if err := json.Unmarshal([]byte(m.ToolCallsJSON), &calls); err != nil {
			t.Fatalf("decode stored calls: %v", err)
		}
		visible = m.Content
	}

	if len(calls) != 2 {
		t.Fatalf("stored %d calls, want the two searches the model asked for (%+v)", len(calls), calls)
	}
	for i, want := range []string{"Deutschland heute", "Europa aktuell"} {
		if !strings.Contains(calls[i].Arguments, want) {
			t.Errorf("call %d reached the tool as %q, want the query %q", i, calls[i].Arguments, want)
		}
	}
	// The user reads an answer, not the protocol that produced it.
	if strings.Contains(visible, "tool_call") || strings.Contains(visible, "function=") {
		t.Errorf("a tool call the app recovered still shows its markup: %q", visible)
	}
}

// TestTheStreamNeverCarriesTheProtocol is the half that the stored row cannot show: the
// window renders the delta stream as it arrives, so a template block printed there is on
// screen for as long as the round lasts — however clean the reply turns out to be once it is
// read back from the database.
func TestTheStreamNeverCarriesTheProtocol(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	const reply = "Ich suche.\n\n<tool_call> <function=search_web> {\"query\": \"Nachrichten\"} </function> </tool_call>"
	// Delivered in the small pieces a local model actually streams.
	var events []llm.StreamEvent
	for i := 0; i < len(reply); i += 7 {
		end := i + 7
		if end > len(reply) {
			end = len(reply)
		}
		events = append(events, llm.StreamEvent{Type: llm.EventDelta, Text: reply[i:end]})
	}
	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded},
		replies: [][]llm.StreamEvent{
			events,
			{{Type: llm.EventDelta, Text: "Fertig."}},
		},
	}
	registry := llm.NewRegistry(nil)
	registry.Register(provider)
	settings := config.Default()
	settings.AutoTitle = false
	settings.ToolIterations = 2
	log := &eventLog{}
	engine := NewEngine(st, registry, &tools.Service{Store: st},
		func() config.Settings { return settings }, log.emit)

	turn(t, engine, "chat-1", "Nachrichten")

	for _, ev := range log.snapshot() {
		if ev.name != "chat:delta" {
			continue
		}
		text, _ := ev.payload["text"].(string)
		if strings.Contains(text, "tool_call") || strings.Contains(text, "function=") {
			t.Errorf("a delta carried the protocol: %q", text)
		}
	}
}

// TestTheProtocolIsHiddenEvenWhenTheBackendParsedTheCall is the second half of the same
// report, from the reply that followed it: the searches ran, and the raw template was
// printed underneath them because the block is only hidden when the text *replaces* the
// backend's calls. A backend that understands the call leaves the text beside it, so the
// user reads "Die Suche ist fehlgeschlagen … {"query": …}" in the chat.
func TestTheProtocolIsHiddenEvenWhenTheBackendParsedTheCall(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	// The user's own message, copied as it appeared.
	const reply = "Ich versuche es erneut.\n\n" +
		"<tool_call> <function=search_web> {\"query\": \"Nachrichten Deutschland heute 01.11.2026\", \"freshness\": \"week\"} </function> </tool_call>" +
		" <tool_call> <function=search_web> {\"query\": \"Nachrichten Europa aktuell November 2026\", \"freshness\": \"week\"} </function> </tool_call>"
	provider := &fakeProvider{
		model: llm.ModelInfo{
			ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded,
			Capabilities: []string{llm.CapTools},
		},
		replies: [][]llm.StreamEvent{
			{
				{Type: llm.EventDelta, Text: reply},
				// The backend understood both calls, so these are the ones that run.
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "call_1", Name: "search_web",
					Arguments: `{"query": "Nachrichten Deutschland heute 01.11.2026", "freshness": "week"}`}},
				{Type: llm.EventToolCall, ToolCall: &llm.ToolCall{ID: "call_2", Name: "search_web",
					Arguments: `{"query": "Nachrichten Europa aktuell November 2026", "freshness": "week"}`}},
			},
			{{Type: llm.EventDelta, Text: "Fertig."}},
		},
	}
	registry := llm.NewRegistry(nil)
	registry.Register(provider)
	settings := config.Default()
	settings.AutoTitle = false
	settings.ToolIterations = 3
	engine := NewEngine(st, registry, &tools.Service{Store: st},
		func() config.Settings { return settings }, (&eventLog{}).emit)

	turn(t, engine, "chat-1", "Nachrichten")

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range messages {
		if strings.Contains(m.Content, "tool_call") || strings.Contains(m.Content, "function=") {
			t.Errorf("the template's markup was left in a %s message: %q", m.Role, m.Content)
		}
	}
}

// TestDoneEventReportsTheStoredStatus pins the status the turn ends with against
// the status actually written to the reply row. A stream that died half-way stores
// "failed"; the end-of-turn event used to say "complete" for it, so the event and
// the row disagreed until something else refreshed the view from the database.
func TestDoneEventReportsTheStoredStatus(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192, State: llm.StateLoaded},
		replies: [][]llm.StreamEvent{{
			{Type: llm.EventDelta, Text: "Halbe Antwort"},
			{Type: llm.EventError, Error: "Die Verbindung wurde unterbrochen: unexpected EOF"},
		}},
	}
	engine, captured := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Hallo"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") }) {
		t.Fatal("turn did not finish")
	}

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	stored := ""
	for _, m := range messages {
		if m.Role == string(llm.RoleAssistant) {
			stored = m.Status
		}
	}
	if stored != store.StatusFailed {
		t.Fatalf("stored status = %q, want %q", stored, store.StatusFailed)
	}

	reported := ""
	sawDone := false
	for _, ev := range captured.snapshot() {
		if ev.name == events.Done {
			sawDone = true
			reported, _ = ev.payload["status"].(string)
		}
	}
	if !sawDone {
		t.Fatal("no done event was emitted")
	}
	if reported != stored {
		t.Errorf("done reported status %q while the row holds %q", reported, stored)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// TestStopMidStreamKeepsPartialOutput is the Stop-button contract: the text that
// already arrived is preserved, the message is marked interrupted rather than
// complete, and the turn still terminates cleanly.
func TestStopMidStreamKeepsPartialOutput(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)

	provider := &fakeProvider{
		model:      llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192},
		blockAfter: 2,
		replies: [][]llm.StreamEvent{{
			{Type: llm.EventDelta, Text: "Erster Teil. "},
			{Type: llm.EventDelta, Text: "Zweiter Teil. "},
			// The provider now stalls until cancelled.
			{Type: llm.EventDelta, Text: "Nie gesendet."},
		}},
	}
	provider.started = make(chan struct{})
	engine, log := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Hallo"}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	// Wait until the stream is actually producing, then press Stop.
	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("generation never started")
	}
	if !waitFor(t, 2*time.Second, func() bool { return engine.IsRunning("chat-1") }) {
		t.Fatal("engine did not report a running turn")
	}
	if !engine.Stop("chat-1") {
		t.Fatal("Stop returned false for a running turn")
	}
	if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") }) {
		t.Fatal("turn did not finish after Stop")
	}

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	var assistant *store.Message
	for i := range messages {
		if messages[i].Role == string(llm.RoleAssistant) {
			assistant = &messages[i]
		}
	}
	if assistant == nil {
		t.Fatal("no assistant message persisted")
	}
	if assistant.Status != store.StatusInterrupted {
		t.Errorf("status = %q, want %q", assistant.Status, store.StatusInterrupted)
	}
	if assistant.Content == "" {
		t.Error("partial output was discarded; Stop must keep what already arrived")
	}
	if !contains(assistant.Content, "Erster Teil.") {
		t.Errorf("expected the streamed text to be kept, got %q", assistant.Content)
	}
	if assistant.StopReason != "interrupted" {
		t.Errorf("stop reason = %q", assistant.StopReason)
	}

	// A done event must still be emitted so the UI can stop showing a spinner.
	done := false
	for _, ev := range log.snapshot() {
		if ev.name == "chat:done" {
			done = true
			if status, _ := ev.payload["status"].(string); status != store.StatusInterrupted {
				t.Errorf("done status = %q, want interrupted", status)
			}
		}
	}
	if !done {
		t.Error("no done event emitted after Stop")
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		len(needle) == 0 || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

// TestCancelledToolCallsLeaveNoOrphan is the subtle one. If a generation is
// stopped between an assistant tool_calls message and its results, the history
// contains a dangling tool call and every subsequent request to the backend
// fails. Every call must therefore get a closed-out result.
func TestCancelledToolCallsLeaveNoOrphan(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	provider := &fakeProvider{model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192}}
	engine, _ := newTestEngine(t, st, provider)

	calls := []llm.ToolCall{
		{ID: "call-a", Name: "search_web", Arguments: `{"query":"a"}`},
		{ID: "call-b", Name: "scrape_url", Arguments: `{"url":"https://example.com"}`},
	}

	// Mirror the engine's order exactly: the assistant message is persisted with
	// its tool calls first, and only then are the calls executed. This is the
	// state a user's Stop button lands in.
	assistant := store.Message{
		ID: "m-assistant", ChatID: "chat-1", Seq: 1, Role: string(llm.RoleAssistant),
		Status: store.StatusComplete, CreatedAt: time.Now(),
		ToolCallsJSON: encodeToolCalls(calls),
	}
	if err := st.CreateMessage(assistant); err != nil {
		t.Fatal(err)
	}

	engine.cancelRemainingCalls("chat-1", assistant, calls, 0)

	// Every announced call must now have a matching tool result message.
	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	answered := map[string]bool{}
	for _, m := range messages {
		if m.Role == string(llm.RoleTool) {
			answered[m.ToolCallID] = true
			if m.Status != store.ToolCancelled {
				t.Errorf("tool result status = %q, want %q", m.Status, store.ToolCancelled)
			}
		}
	}
	for _, call := range calls {
		if !answered[call.ID] {
			t.Errorf("tool call %s has no result; the next request would be rejected", call.ID)
		}
	}

	records, err := st.ListToolCalls("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 tool call records, got %d", len(records))
	}
	for _, r := range records {
		if r.Status != store.ToolCancelled {
			t.Errorf("record %s status = %q, want cancelled", r.ID, r.Status)
		}
	}

	// The rebuilt request must contain a result for both calls.
	assembled := ToLLMMessages(messages)
	var announced, results int
	for _, m := range assembled {
		announced += len(m.ToolCalls)
		if m.Role == llm.RoleTool {
			results++
		}
	}
	if announced != results {
		t.Fatalf("%d tool calls announced but %d results present", announced, results)
	}
}

// TestGenerationsAreSerialisedPerChat guards against two turns interleaving and
// corrupting each other's message sequence. A message sent while a turn runs waits in the
// queue, and the serialisation is what makes that waiting safe: it is sent after the first
// turn has released the chat, never beside it.
func TestGenerationsAreSerialisedPerChat(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	provider := &fakeProvider{
		model:      llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192},
		blockAfter: 1,
		replies: [][]llm.StreamEvent{{
			{Type: llm.EventDelta, Text: "a"}, {Type: llm.EventDelta, Text: "b"},
		}},
	}
	engine, _ := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "erst"}); err != nil {
		t.Fatalf("first Send: %v", err)
	}
	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "zweite"}); err != nil {
		t.Fatalf("the second Send was refused instead of queued: %v", err)
	}
	if got := engine.Queued("chat-1"); len(got) != 1 || got[0].Text != "zweite" {
		t.Fatalf("Queued = %+v, want the second message waiting", got)
	}
	// Taken back out by hand: Stop leaves the queue alone now, and this test is about one chat
	// never running two turns at once.
	if waiting := engine.Queued("chat-1"); !engine.DropQueued("chat-1", waiting[0].ID) {
		t.Fatal("DropQueued did not find the message it had just listed")
	}
	engine.Stop("chat-1")
	waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") })
	// Nothing started behind the stopped turn: the transcript holds the question that was asked
	// and nothing else.
	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	var users int
	for _, m := range messages {
		if m.Role == string(llm.RoleUser) {
			users++
		}
	}
	if users != 1 {
		t.Errorf("the transcript holds %d user message(s), want 1", users)
	}
}

// TestAnAttachmentIsNotTakenOverByALaterMessage is the two-sends-one-file case: the second was
// typed while the first was still being answered, so the window had not yet heard that the file
// was queued. It goes with the message that stored it first; taking it over would leave that
// message without the file the user gave it.
func TestAnAttachmentIsNotTakenOverByALaterMessage(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	engine, _ := newTestEngine(t, st, &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192},
	})

	if err := st.CreateAttachment(store.Attachment{
		ID: "att-1", ChatID: "chat-1", Filename: "notes.txt", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("create attachment: %v", err)
	}

	if err := engine.appendUserMessage(TurnRequest{
		ChatID: "chat-1", Text: "erste Frage", AttachmentIDs: []string{"att-1"},
	}, "fake", "fake-model"); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if err := engine.appendUserMessage(TurnRequest{
		ChatID: "chat-1", Text: "zweite Frage", AttachmentIDs: []string{"att-1"},
	}, "fake", "fake-model"); err != nil {
		t.Fatalf("second send: %v", err)
	}

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("the transcript holds %d message(s), want 2", len(messages))
	}
	attachment, err := st.GetAttachment("att-1")
	if err != nil {
		t.Fatal(err)
	}
	if attachment.MessageID != messages[0].ID {
		t.Errorf("the file sits on message %q, want the first one %q",
			attachment.MessageID, messages[0].ID)
	}
}

// TestRegenerateDropsTrailingAssistant keeps a regenerate from appending a second
// answer on top of the first.
func TestRegenerateDropsTrailingAssistant(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192},
		replies: [][]llm.StreamEvent{
			{{Type: llm.EventDelta, Text: "erste Antwort"}},
			{{Type: llm.EventDelta, Text: "zweite Antwort"}},
		},
	}
	engine, _ := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Frage"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") })

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Regenerate: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") })

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	assistants := 0
	content := ""
	for _, m := range messages {
		if m.Role == string(llm.RoleAssistant) {
			assistants++
			content = m.Content
		}
	}
	if assistants != 1 {
		t.Fatalf("expected exactly 1 assistant message after regenerate, got %d", assistants)
	}
	if content != "zweite Antwort" {
		t.Fatalf("content = %q, want the regenerated answer", content)
	}
}

// TestEnginePersistsSpeedStats checks that the numbers the UI displays per
// message actually survive to the database.
func TestEnginePersistsSpeedStats(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 8192},
		replies: [][]llm.StreamEvent{{
			{Type: llm.EventDelta, Text: "Antwort"},
			{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 120, CompletionTokens: 8,
				TotalTokens: 128, CachedPromptTokens: 96, CacheReported: true}},
			{Type: llm.EventDone, Stats: &llm.GenerationStats{
				TokensPerSecond: 42.5, TimeToFirstTokenMs: 180, GenerationMs: 190,
				StopReason: "stop", Source: llm.SourceLMStudio,
			}},
		}},
	}
	engine, _ := newTestEngine(t, st, provider)

	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Frage"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") })

	messages, err := st.ListMessages("chat-1")
	if err != nil {
		t.Fatal(err)
	}
	var assistant *store.Message
	for i := range messages {
		if messages[i].Role == string(llm.RoleAssistant) {
			assistant = &messages[i]
		}
	}
	if assistant == nil {
		t.Fatal("no assistant message")
	}
	if assistant.TokensPerSecond != 42.5 {
		t.Errorf("tokens/s = %v, want 42.5", assistant.TokensPerSecond)
	}
	if assistant.TTFTMs != 180 {
		t.Errorf("ttft = %d, want 180", assistant.TTFTMs)
	}
	if assistant.PromptTokens != 120 || assistant.CompletionTokens != 8 {
		t.Errorf("tokens = %d/%d, want 120/8", assistant.PromptTokens, assistant.CompletionTokens)
	}
	// The cache split is stored with the rest of the numbers, because the window shows
	// it beside the prompt size and a reply's cost is not inferable without it.
	if assistant.CacheHitTokens == nil || *assistant.CacheHitTokens != 96 {
		t.Errorf("cache hits = %v, want the 96 the backend reported", assistant.CacheHitTokens)
	}
	if assistant.StatsSource != llm.SourceLMStudio {
		t.Errorf("stats source = %q", assistant.StatsSource)
	}
	if assistant.Status != store.StatusComplete {
		t.Errorf("status = %q, want complete", assistant.Status)
	}
}

// TestMeasurementIsModelScoped documents that the recorded prompt size is tied
// to the model that produced it.
func TestMeasurementIsModelScoped(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 4096},
		replies: [][]llm.StreamEvent{{
			{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 300, CompletionTokens: 1, TotalTokens: 301}},
			{Type: llm.EventDone, Stats: &llm.GenerationStats{Source: llm.SourceOllama}},
		}},
	}
	engine, _ := newTestEngine(t, st, provider)
	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Frage"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") })

	m, ok := engine.Measurement("chat-1")
	if !ok {
		t.Fatal("expected a measurement to be recorded")
	}
	if m.PromptTokens != 300 || m.Backend != "fake" || m.Model != "fake-model" {
		t.Fatalf("measurement = %+v", m)
	}
	if m.Seq != 1 {
		t.Errorf("measurement seq = %d, want 1 (the last message in the measured prompt)", m.Seq)
	}

	engine.InvalidateMeasurement("chat-1")
	if _, ok := engine.Measurement("chat-1"); ok {
		t.Error("measurement should be gone after invalidation")
	}
}

func TestMeasurementIncludesTheGeneratedAnswerInNextBudget(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	answer := strings.Repeat("A long answer with details. ", 500)
	provider := &fakeProvider{
		model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 10000},
		replies: [][]llm.StreamEvent{{
			{Type: llm.EventDelta, Text: answer},
			{Type: llm.EventUsage, Usage: &llm.Usage{PromptTokens: 300}},
			{Type: llm.EventDone, Stats: &llm.GenerationStats{StopReason: "stop"}},
		}},
	}
	engine, _ := newTestEngine(t, st, provider)
	if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Question"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") })
	budget, err := engine.PreviewBudget(context.Background(), "chat-1", "fake", "fake-model")
	if err != nil {
		t.Fatal(err)
	}
	if !budget.MeasuredValid || budget.DeltaSince < llm.EstimateTokens(answer) {
		t.Fatalf("next budget omits the generated answer: %+v", budget)
	}
}

type reasoningReplayProvider struct{ *fakeProvider }

func (*reasoningReplayProvider) ReplaysReasoning(withTools bool) bool { return withTools }

func TestMeasurementIsDiscardedWhenToolReasoningReplayChanges(t *testing.T) {
	st := newTestStore(t)
	chat := makeChat(t, st)
	message := msg(1, "user", "Question")
	message.ChatID = chat.ID
	if err := st.CreateMessage(message); err != nil {
		t.Fatal(err)
	}
	model := llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 10000, Capabilities: []string{llm.CapTools}}
	registry := llm.NewRegistry(nil)
	registry.Register(&reasoningReplayProvider{&fakeProvider{model: model}})
	settings := config.Default()
	settings.NativeTools = true
	engine := NewEngine(st, registry, &tools.Service{Store: st}, func() config.Settings { return settings }, nil)
	engine.setMeasurement(chat.ID, Measurement{Backend: "fake", Model: "fake-model", PromptTokens: 100, Seq: 1})
	assembly, defs, err := engine.buildAssembly(context.Background(), &chat, "fake", "fake-model", settings, model, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) == 0 || !assembly.ReplayReasoning {
		t.Fatal("test needs a tool-enabled reasoning replay request")
	}
	if assembly.Budget.MeasuredValid {
		t.Fatal("a tool-free measurement was reused for a tool-reasoning request")
	}
	engine.setMeasurement(chat.ID, Measurement{Backend: "fake", Model: "fake-model", PromptTokens: 100, Seq: 1, ReplayReasoning: true})
	settings.NativeTools = false
	assembly, _, err = engine.buildAssembly(context.Background(), &chat, "fake", "fake-model", settings, model, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if assembly.Budget.MeasuredValid {
		t.Fatal("a tool-reasoning measurement was reused for a tool-free request")
	}
}

// TestARestartResumesFromTheCountTheBackendGave pins the meter across a restart.
//
// The count a backend reports lives in the turn state, which is per process. A chat that had
// been measured all day was therefore priced by the estimator again after a restart — a heuristic
// rather than the backend's tokenizer, and one priced in the safe direction — and on a project's
// history that guess can read as over the window the conversation had been running inside, which
// is what stops the picker from starting a local model for it. Every measuring request stored its
// prompt_tokens on the reply row it produced, so the newest row is used instead of the guess.
func TestARestartResumesFromTheCountTheBackendGave(t *testing.T) {
	st := newTestStore(t)
	c := makeChat(t, st)
	base := time.Now().Add(-time.Hour)
	answer := strings.Repeat("Der Stand des Projekts in einem Absatz. ", 40)
	reasoning := strings.Repeat("Ich prüfe die Datei. ", 200)
	write := func(m store.Message) {
		t.Helper()
		m.ChatID = c.ID
		if m.Status == "" {
			m.Status = store.StatusComplete
		}
		if err := st.CreateMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	write(store.Message{ID: "m1", Seq: 1, Role: "user", Content: "Wie ist der Stand?", CreatedAt: base})
	write(store.Message{ID: "m2", Seq: 2, Role: "assistant", Content: answer, Reasoning: reasoning,
		CreatedAt: base.Add(time.Second), Backend: "fake", Model: "fake-model", PromptTokens: 5000})
	write(store.Message{ID: "m3", Seq: 3, Role: "user", Content: "Und weiter?", CreatedAt: base.Add(2 * time.Second)})

	provider := &fakeProvider{model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 64000}}
	// A new engine has an empty turn state, which is what starting the app gives.
	engine, _ := newTestEngine(t, st, provider)

	budget, err := engine.PreviewBudget(context.Background(), c.ID, "fake", "fake-model")
	if err != nil {
		t.Fatal(err)
	}
	if !budget.MeasuredValid || budget.Measured != 5000 {
		t.Fatalf("a restart priced the prompt by the estimator: %+v", budget)
	}
	if budget.DeltaSince <= 0 {
		t.Fatalf("the reply and the question after the count were not priced: %+v", budget)
	}
	if budget.Used != 5000+budget.DeltaSince {
		t.Errorf("used = %d, want %d (the count plus what was added after it)",
			budget.Used, 5000+budget.DeltaSince)
	}
	if budget.OverLimit {
		t.Errorf("a 5000-token prompt in a 64000-token window reads as over the limit: %+v", budget)
	}
}

// TestARestartIgnoresACountThatCannotDescribeThePrompt covers the rows a restart must not adopt:
// another model's count (a different tokenizer), a reply written before the newest fold (its
// request still carried the messages the fold replaced — the fold here ends before the reply, so
// only this rule can reject it), and a reply that never measured itself.
func TestARestartIgnoresACountThatCannotDescribeThePrompt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		replyModel string
		prompt     int
		foldAfter  bool
	}{
		{name: "another model's tokenizer", replyModel: "other-model", prompt: 5000},
		{name: "a count from before the fold", replyModel: "fake-model", prompt: 5000, foldAfter: true},
		{name: "a reply that never measured", replyModel: "fake-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newTestStore(t)
			c := makeChat(t, st)
			base := time.Now().Add(-time.Hour)
			write := func(m store.Message) {
				t.Helper()
				m.ChatID = c.ID
				if m.Status == "" {
					m.Status = store.StatusComplete
				}
				if err := st.CreateMessage(m); err != nil {
					t.Fatal(err)
				}
			}
			write(store.Message{ID: "m1", Seq: 1, Role: "user", Content: "Die alte Frage", CreatedAt: base})
			write(store.Message{ID: "m2", Seq: 2, Role: "assistant", Content: "Die alte Antwort",
				CreatedAt: base.Add(time.Second), Backend: "fake", Model: tc.replyModel, PromptTokens: tc.prompt})
			write(store.Message{ID: "m3", Seq: 3, Role: "user", Content: "Und weiter?", CreatedAt: base.Add(2 * time.Second)})
			if tc.foldAfter {
				if err := st.CreateCompaction(store.Compaction{
					ID: "k1", ChatID: c.ID, Trigger: "manual", FromSeq: 1, ToSeq: 1,
					Summary: "Erinnerung an die alte Frage", CreatedAt: base.Add(30 * time.Second),
				}); err != nil {
					t.Fatal(err)
				}
			}

			provider := &fakeProvider{model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 64000}}
			engine, _ := newTestEngine(t, st, provider)
			budget, err := engine.PreviewBudget(context.Background(), c.ID, "fake", "fake-model")
			if err != nil {
				t.Fatal(err)
			}
			if budget.MeasuredValid {
				t.Fatalf("a count that cannot describe this prompt was adopted: %+v", budget)
			}
		})
	}
}

// TestARestartOnlyAdoptsACountWhoseReasoningShapeItCanRead pins the recovery's one judgement call:
// a row records the count its request reported, not whether that request replayed a reply's
// reasoning. A provider whose answer cannot vary — Ollama always, every other local backend never
// — can vouch for the shape. DeepSeek beside tools cannot, so a count is adopted there only for a
// request that carries no reasoning either, where it can read too large but never too small.
func TestARestartOnlyAdoptsACountWhoseReasoningShapeItCanRead(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	reply := []store.Message{
		{ID: "m1", Seq: 1, Role: "user", Content: "Wie ist der Stand?", Status: store.StatusComplete,
			CreatedAt: base},
		{ID: "m2", Seq: 2, Role: "assistant", Content: "Antwort", Status: store.StatusComplete,
			CreatedAt: base.Add(time.Second), Backend: "fake", Model: "fake-model", PromptTokens: 5000},
		{ID: "m3", Seq: 3, Role: "user", Content: "Und weiter?", Status: store.StatusComplete,
			CreatedAt: base.Add(2 * time.Second)},
	}
	toolsOnly := &reasoningReplayProvider{&fakeProvider{}}
	always := &alwaysReasons{&fakeProvider{}}
	for _, tc := range []struct {
		name         string
		provider     llm.Provider
		toolsOffered bool
		adopted      bool
	}{
		{name: "tools offered, so the count may have left reasoning out", provider: toolsOnly, toolsOffered: true},
		{name: "no tools, so the count can only read too large", provider: toolsOnly, adopted: true},
		{name: "a shape that cannot vary", provider: always, toolsOffered: true, adopted: true},
		{name: "a backend that carries no reasoning", provider: &fakeProvider{}, toolsOffered: true, adopted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			measurement, ok := measurementFromHistory(reply, nil, "fake", "fake-model", tc.provider, tc.toolsOffered)
			if ok != tc.adopted {
				t.Fatalf("adopted = %v, want %v", ok, tc.adopted)
			}
			if tc.adopted && (measurement.PromptTokens != 5000 || measurement.Seq != 1) {
				t.Errorf("measurement = %+v, want the row's count and the message before it", measurement)
			}
		})
	}
}

// alwaysReasons is a backend whose message shape carries a reply's reasoning in every request,
// the way Ollama's `thinking` field does (llm.ReasoningReplayer).
type alwaysReasons struct{ *fakeProvider }

func (*alwaysReasons) ReplaysReasoning(bool) bool { return true }

// TestOnlyABackendThatCarriesReasoningPaysForIt pins the resolution the budget rests on: the same
// stored reasoning is priced on a backend that replays it and costs nothing on one that does not,
// which is every LM Studio, llama.cpp, Groq and NVIDIA request. The second half is the number the
// user reads — a project's thinking model was charged for text no request carried.
func TestOnlyABackendThatCarriesReasoningPaysForIt(t *testing.T) {
	st := newTestStore(t)
	chat := makeChat(t, st)
	reasoning := strings.Repeat("Ich prüfe die Datei. ", 300)
	for i, m := range []store.Message{
		{ID: "m1", Seq: 1, Role: "user", Content: "Frage", Status: store.StatusComplete},
		{ID: "m2", Seq: 2, Role: "assistant", Content: "Antwort", Reasoning: reasoning,
			Status: store.StatusComplete},
	} {
		m.ChatID = chat.ID
		m.CreatedAt = time.Now().Add(time.Duration(i) * time.Second)
		if err := st.CreateMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	model := llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 100000}
	settings := config.Default()
	settings.AutoTitle = false

	preview := func(provider llm.Provider) ContextBudget {
		t.Helper()
		registry := llm.NewRegistry(nil)
		registry.Register(provider)
		engine := NewEngine(st, registry, &tools.Service{Store: st},
			func() config.Settings { return settings }, nil)
		budget, err := engine.PreviewBudget(context.Background(), chat.ID, "fake", "fake-model")
		if err != nil {
			t.Fatalf("PreviewBudget: %v", err)
		}
		return budget
	}
	plain := preview(&fakeProvider{model: model})
	replayed := preview(&alwaysReasons{&fakeProvider{model: model}})

	if got, want := replayed.History-plain.History, llm.EstimateTokens(reasoning); got != want {
		t.Fatalf("reasoning priced at %d tokens, want %d on the backend that carries it and 0 "+
			"on the one that does not (plain=%d, replayed=%d)", got, want, plain.History, replayed.History)
	}
}

// TestBudgetReflectsTheModelSwitchRisk proves the pre-switch warning has the
// data it needs: the same conversation against two different context windows.
func TestBudgetReflectsTheModelSwitchRisk(t *testing.T) {
	st := newTestStore(t)
	makeChat(t, st)
	// A long conversation.
	for i := 1; i <= 40; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		_ = st.CreateMessage(store.Message{
			ID:     "m" + string(rune('A'+i%26)) + string(rune('0'+i/26)),
			ChatID: "chat-1", Seq: i, Role: role,
			Content:   "Das ist ein längerer Absatz über Mietrecht in Baden-Württemberg mit Details.",
			CreatedAt: time.Now(),
		})
	}
	provider := &fakeProvider{
		model: llm.ModelInfo{
			ID: "fake-model", Backend: "fake", ContextLimit: 262144,
			MaxContext: 262144, State: llm.StateLoaded,
		},
	}
	engine, _ := newTestEngine(t, st, provider)

	big, err := engine.PreviewBudget(context.Background(), "chat-1", "fake", "fake-model")
	if err != nil {
		t.Fatalf("PreviewBudget: %v", err)
	}
	if big.Limit != 262144 {
		t.Fatalf("limit = %d, want 262144", big.Limit)
	}
	if big.OverLimit {
		t.Errorf("a large window should not be reported as over budget: %+v", big)
	}
	if big.Used <= 0 {
		t.Error("expected a non-zero used-token figure")
	}
}

func TestProposedContextPreviewAndOneTurnOverride(t *testing.T) {
	st := newTestStore(t)
	c := makeChat(t, st)
	c.NumCtx = 4096
	if err := st.UpdateChat(c); err != nil {
		t.Fatal(err)
	}
	provider := &fakeProvider{model: llm.ModelInfo{ID: "fake-model", Backend: "fake", ContextLimit: 32768}, ceiling: 12000}
	engine, _ := newTestEngine(t, st, provider)
	for _, tc := range []struct{ proposed, limit, effective int }{{8192, 8192, 8192}, {16384, 16384, 12000}, {0, 32768, 12000}} {
		b, err := engine.PreviewBudgetWithContext(context.Background(), c.ID, c.Backend, c.Model, tc.proposed)
		if err != nil {
			t.Fatal(err)
		}
		if b.Limit != tc.limit || b.EffectiveLimit != tc.effective {
			t.Fatalf("proposed %d: budget = %+v", tc.proposed, b)
		}
	}
	for _, size := range []int{8192, 0} {
		if err := engine.Send(TurnRequest{ChatID: c.ID, Text: "Question", NumCtx: &size}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning(c.ID) })
		provider.mu.Lock()
		got := provider.requests[len(provider.requests)-1].NumCtx
		provider.mu.Unlock()
		if got != size {
			t.Fatalf("turn requested %d, got %d", size, got)
		}
	}
	saved, err := st.GetChat(c.ID)
	if err != nil || saved.NumCtx != 4096 {
		t.Fatalf("one-turn choice changed saved chat: %+v, %v", saved, err)
	}
}

// TestToolProtocolFollowsAdvertisedCapabilities pins the negotiation between
// native tool calling and the text protocol. Native `tools` are used only when
// the model advertises tool support; a model that advertises nothing at all — an
// Ollama modelfile without a capability list, or a custom endpoint — must fall
// back to the text protocol, because sending `tools` a backend cannot honour
// silently breaks tool calling instead of enabling it.
func TestToolProtocolFollowsAdvertisedCapabilities(t *testing.T) {
	cases := []struct {
		name         string
		capabilities []string
		wantHint     bool
	}{
		{name: "no capability list falls back", capabilities: nil, wantHint: true},
		{name: "tool support advertised stays native", capabilities: []string{llm.CapTools}, wantHint: false},
		{name: "capabilities without tools fall back", capabilities: []string{llm.CapVision}, wantHint: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newTestStore(t)
			makeChat(t, st)
			provider := &fakeProvider{
				model: llm.ModelInfo{
					ID: "fake-model", Backend: "fake", ContextLimit: 8192,
					State: llm.StateLoaded, Capabilities: tc.capabilities,
				},
				replies: [][]llm.StreamEvent{{{Type: llm.EventDelta, Text: "ok"}}},
			}
			engine, _ := newTestEngine(t, st, provider)

			if err := engine.Send(TurnRequest{ChatID: "chat-1", Text: "Hallo"}); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if !waitFor(t, 3*time.Second, func() bool { return !engine.IsRunning("chat-1") }) {
				t.Fatal("turn did not finish")
			}

			req := provider.lastRequest()
			if len(req.Messages) == 0 {
				t.Fatal("no request recorded")
			}
			system := string(req.Messages[0].Content)
			if got := strings.Contains(system, tools.TextProtocolHint(config.LangEnglish)); got != tc.wantHint {
				t.Errorf("text-protocol hint present = %v, want %v", got, tc.wantHint)
			}
		})
	}
}
