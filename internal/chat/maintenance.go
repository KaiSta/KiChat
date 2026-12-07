package chat

import (
	"context"
	"strings"
	"time"
	"uuid"

	"kichat/internal/config"
	"kichat/internal/events"
	"kichat/internal/llm"
	"kichat/internal/store"
	"kichat/internal/uimsg"
)

// newID returns a fresh identifier.
func newID() string { return uuid.New().String() }

// CompactOptions controls a compaction run.
type CompactOptions struct {
	// Force runs even when no threshold has been reached (manual compaction).
	Force bool
	// Threshold and Ceiling are the two bounds an automatic fold is decided by, resolved
	// by the caller because they are the caller's facts — this chat's own settings and
	// the provider's published number — and left to the planner to compare
	// (PlanCompaction). Both are 0 for a run somebody asked for: Force runs the fold
	// whatever they say.
	Threshold float64
	Ceiling   int
	// FitWindow adds the effective limit as a hard bound even when the threshold is
	// absent. It is the between-rounds fold that keeps a request from being sent
	// past the window when Compact.MidTurnCheck is off; see PlanInput.FitWindow.
	FitWindow bool
	// Focus is an optional instruction about what to preserve.
	Focus string
	// Target is a desired usage ratio afterwards, 0 for "as much as possible".
	Target float64
	// SummaryCeiling is the per-request budget the summariser's own call has to fit
	// under, in the app's estimated tokens, when the caller knows the app's estimate
	// undercounts the backend's tokenizer. 0 leaves the summariser budgeted against
	// the ceiling the provider publishes, which is the ordinary case.
	//
	// It exists because the summarisation is a request against the same limit as the
	// turn that was refused: sizing it to a ceiling the vendor counts at twice the
	// estimate makes the fold fail on the very call that was meant to make the chat
	// fit (internal/chat/oversize.go).
	SummaryCeiling int
	// FromSeq/ToSeq narrow the range to fold. Zero means "let the planner decide".
	FromSeq int
	ToSeq   int
	// Trigger overrides the name the transcript's card shows for this run. It
	// exists because two folds are forced without being the user's: the one that
	// answers a backend refusing the request for its own size, which has to be
	// explained rather than look like a button somebody pressed.
	Trigger string
	// ProtectNewestTurn keeps the fold off the message that started the turn, so a
	// run that has nothing older to fold folds nothing. Every fold that exists to
	// make a request smaller sets it; a manual run does not, because there the
	// alternative to folding the newest turn is folding nothing at all.
	ProtectNewestTurn bool
}

// CompactResult reports what a compaction run actually did. A run that finds
// nothing to fold is a normal outcome rather than a failure — asking to compact a
// short conversation is not an error — so it is reported rather than raised, and
// the caller can say "nothing to compact" instead of showing a failure.
//
// Created also distinguishes a new compaction from an older one that merely still
// exists: without it a no-op run would hand back the previous compaction as though
// it had just produced it.
type CompactResult struct {
	Created    bool             `json:"created"`
	Compaction store.Compaction `json:"compaction"`
}

// Compact folds older history into a memory summary. It is the single code path
// behind both automatic and manual compaction; only Force and the range differ.
//
// A manual run is refused while a turn is in flight. The turn owns the newest
// messages — an assistant row is written to as tokens arrive — so compacting now
// would summarise half an answer and freeze that fragment into memory. The
// automatic run is triggered by a turn and is the caller that may do it.
func (e *Engine) Compact(ctx context.Context, chatID string, opts CompactOptions) (CompactResult, error) {
	// A manual compaction is a turn in every way that matters: it reads the whole
	// transcript, it writes, it can run for minutes, and Stop has to be able to end
	// it. So it claims the chat like one. That claim is what refuses a chat that is
	// already generating — and, the other way round, what keeps a new message from
	// starting beside a compaction that is summarising the history it would be
	// appended to. It used to check IsRunning and then run unregistered, so Stop
	// could not reach it and a message sent during one landed in the fold.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	handle := &turnHandle{cancel: cancel, chatID: chatID}
	if !e.turns.claim(chatID, handle) {
		return CompactResult{}, uimsg.Errorf("chat.compactionWhileRunning")
	}
	defer e.turns.release(chatID, handle)

	settings := e.Settings()
	chat, err := e.Store.GetChat(chatID)
	if err != nil {
		return CompactResult{}, err
	}
	backendID, modelID := chat.Backend, chat.Model
	if backendID == "" || modelID == "" {
		return CompactResult{}, uimsg.Errorf("model.noneSelected")
	}
	provider, ok := e.Registry.Provider(backendID)
	if !ok {
		return CompactResult{}, uimsg.Errorf("chat.backendNotConfigured", backendID)
	}
	modelInfo := e.resolveModel(ctx, backendID, modelID, settings)

	created, err := e.compactWith(ctx, &chat, provider, backendID, modelID, modelInfo, settings, opts)
	if err != nil {
		return CompactResult{}, err
	}
	if created == nil {
		return CompactResult{Created: false}, nil
	}
	return CompactResult{Created: true, Compaction: *created}, nil
}

// DeleteCompaction restores the folded history while holding the same chat claim as
// generation and compaction, so a summary cannot be saved on top of deleted memory.
func (e *Engine) DeleteCompaction(chatID, compactionID string) error {
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	handle := &turnHandle{cancel: cancel, chatID: chatID}
	if !e.turns.claim(chatID, handle) {
		return uimsg.Errorf("chat.compactionWhileRunning")
	}
	defer e.turns.release(chatID, handle)
	compactions, err := e.Store.ListCompactions(chatID)
	if err != nil {
		return err
	}
	for _, c := range compactions {
		if c.ID == compactionID {
			if err := e.Store.DeleteCompactionsFrom(chatID, c.ToSeq); err != nil {
				return err
			}
			e.InvalidateMeasurement(chatID)
			return nil
		}
	}
	return uimsg.Errorf("compaction.gone", compactionID)
}

// autoFold folds a chat's history *before* the request goes out, which is the one place a
// turn decides to fold without anybody pressing anything. Both of the reasons that can
// happen are the planner's, not this function's: the user's threshold and a backend's
// published per-request ceiling are two bounds of one decision (PlanCompaction, through
// automaticBound), compared once instead of by two calls that each folded on their own.
//
// The two calls are what this replaces, and the cost they had was not only duplicated
// code: a chat that had crossed both folded twice in the same turn — the threshold run
// keeping its keep-turns boundary and the ceiling run then folding further for its target —
// so it paid for two summaries back to back to arrive where one fold reaches.
//
// What is left here is resolving the two facts the decision needs and leaving early where
// there is nothing to decide. Every send runs this, so the early return is also what keeps a
// chat with no bound at all from being assembled for an answer that cannot change.
//
// midTurn is the between-rounds call (generate.go). A tool round is exactly where a turn
// grows — the assert before the turn priced neither the reply nor the tool result that the
// previous round added — so the size has to be asked again before each request. The ceiling
// below is always asked: crossing it costs the whole answer. The user's threshold is asked
// when they switched the between-rounds check on — or always in a project, which has no
// moment between answers to fold at (autoFoldThreshold has the argument). A window fold pays
// for itself differently from a ceiling: it is one summary call inside an answer somebody is
// waiting for, and in a chat the alternative is ending the answer and folding before the
// next message.
func (e *Engine) autoFold(ctx context.Context, chat *store.Chat, provider llm.Provider,
	backendID, modelID string, modelInfo llm.ModelInfo, settings config.Settings,
	midTurn, fitWindow bool) error {

	// The user's bound exists only while they have automatic compaction switched on, and 0
	// is how its absence reaches the planner — which is why nothing defaults it here: the
	// planner's default belongs to the user's setting, not to a caller that switched the
	// feature off (effectiveThreshold is where it lives).
	threshold := autoFoldThreshold(settings, *chat, midTurn)
	// The backend's bound is a number it published, and it is not the window: Groq's
	// per-minute token allowance is also the largest single request the account may send.
	// Only a backend that publishes one has it (llm.RequestCeiling), learned from a
	// refusal's own sentence or from the budget header of an ordinary answer — or typed
	// in by the user, which is the one route that speaks before the backend has answered
	// anything (llm.ModelOverride.RequestCeiling). ceilingFor merges those, so the fold
	// decided here and the budget the meter paints cannot disagree about the limit.
	ceiling := e.ceilingFor(backendID, modelID).Tokens
	if threshold <= 0 && ceiling <= 0 && !fitWindow {
		return nil
	}
	// A window nobody reports cannot be folded *against*: the planner prices the kept
	// turns as a ratio of it, so it cannot be evaluated at all — compactWith refuses the
	// run for the same reason. That refusal is not forwarded here, and the reason is this
	// function's own contract: it runs before *every* send and an automatic run has nobody
	// to report back to, so forwarding it put the same warning in front of the user once
	// per message for as long as the model stayed undescribed. Measured: that is the
	// default state of the NVIDIA backend, whose listing reports no context window for any
	// of its models, so a backend that was working looked broken on every turn.
	//
	// The condition is a standing fact about the model, not an incident, and it is already
	// visible where it belongs: the context meter reads "unknown" and the inspector names
	// the source of the number. The manual path keeps the refusal with its reason, because
	// there the user asked and there is somebody to answer — pinned by
	// TestManualCompactStillRefusesAnUnknownWindow.
	//
	// limitFor is used rather than modelInfo.ContextLimit directly so the guard cannot
	// drift from the number compactWith will see: a per-chat NumCtx makes an otherwise
	// unknown window usable, and compacting against it must still work.
	if limit, _ := limitFor(*chat, modelInfo); limit <= 0 {
		return nil
	}
	// One call, and the planner decides: every bound is handed over rather than acted
	// on, so the fold that happens and the bound it was decided by cannot disagree. The
	// created compaction is irrelevant here — an automatic run has nobody to report back
	// to, and "nothing to fold" is already the silent outcome.
	opts := CompactOptions{Threshold: threshold, Ceiling: ceiling, FitWindow: fitWindow}
	// When the threshold is also the aim, and why two callers ask for it.
	//
	// Between the rounds of one answer the aim is what lets the planner fold a history
	// shorter than KeepRecentTurns. Without one it refuses any automatic fold whose cut
	// would keep every turn — so the between-rounds switch did nothing in the chats it
	// exists for, because a turn that grows through tool calls is usually one of a few long
	// turns and not one of many short ones. The growth then became a fold only after the
	// backend refused the request for its size, which costs that round the whole answer it
	// had already produced.
	//
	// A **project** asks for the aim before its turn as well, and for the same reason: it is
	// the shape whose history is a few long work sessions, so the targetless cut either finds
	// nothing older than its keep-turns boundary to fold or keeps turns that are over the
	// threshold. It cannot wait for a between-rounds check either, because a reply that never
	// calls a tool has no next round — and a project has no moment between answers to fold at.
	// A chat keeps the old rule before a turn: there the user has a fold point between two
	// messages, so a short chat is left alone rather than folded early.
	//
	// The fold still stops before the newest user turn, so the question being answered and
	// the tool results it is working from stay verbatim; only settled history becomes memory.
	if threshold > 0 && (midTurn || chat.IsProject()) {
		opts.Target = threshold
	}
	_, err := e.compactWith(ctx, chat, provider, backendID, modelID, modelInfo, settings, opts)
	return err
}

// inlineDocument is a document a fold has to carry with its message: the block as it is
// rendered into a transcript, kept so the fold can prove the whole document made it in.
type inlineDocument struct{ filename, text string }

// loadInlineDocuments reads the inline text documents of the messages a fold is about to
// summarise and appends each to its message, so the transcript renderer carries it.
//
// It is called for the transcript path only: the prefix path re-sends the request that
// already carried the text, so reading the document again would be a store round trip per
// attachment for nothing — and, when the document has gone, a failure the fold has no need
// to hit (TestThePrefixPathDoesNotReadTheDocumentAgain). It runs once per fold because it
// writes to the messages it is given; a retry with a smaller transcript renders from the
// same content.
func (e *Engine) loadInlineDocuments(messages []store.Message) ([]inlineDocument, error) {
	var documents []inlineDocument
	for i := range messages {
		m := &messages[i]
		for _, a := range m.Attachments {
			if a.Placement != store.PlacementInline {
				continue
			}
			// A text-only summary cannot see an image. Keep that turn verbatim rather than
			// replace the picture with an invented description.
			if isImageAttachment(a) {
				return nil, uimsg.Errorf("chat.compactionImage")
			}
			if a.DocumentID == "" {
				return nil, uimsg.Errorf("chat.compactionAttachmentMissing", a.Filename)
			}
			d, err := e.Store.GetDocument(a.DocumentID)
			if err != nil {
				return nil, uimsg.Errorf("chat.compactionAttachment", a.Filename, uimsg.Sentence(err))
			}
			block := "<attachment id=\"" + a.ID + "\">\n" + renderDocumentBlock(d, a) + "\n</attachment>"
			documents = append(documents, inlineDocument{a.Filename, block})
			m.Content += "\n\n" + block
		}
	}
	return documents, nil
}

// compactWith performs one compaction. It returns the compaction it created, or
// nil when there was nothing to fold — a planner that decided no compaction was
// needed, or a range that turned out to hold no messages.
func (e *Engine) compactWith(ctx context.Context, chat *store.Chat, provider llm.Provider,
	backendID, modelID string, modelInfo llm.ModelInfo, settings config.Settings,
	opts CompactOptions) (*store.Compaction, error) {

	assembly, _, err := e.buildAssembly(ctx, chat, backendID, modelID, settings, modelInfo, "", "", "")
	if err != nil {
		return nil, err
	}
	if assembly.Budget.Limit <= 0 {
		return nil, uimsg.Errorf("chat.contextUnknown")
	}

	messages, err := e.Store.ListMessages(chat.ID)
	if err != nil {
		return nil, err
	}
	compactions, err := e.Store.ListCompactions(chat.ID)
	if err != nil {
		return nil, err
	}

	plan := PlanCompaction(PlanInput{
		Messages:          messages,
		Compactions:       compactions,
		Budget:            assembly.Budget,
		Threshold:         opts.Threshold,
		Ceiling:           opts.Ceiling,
		FitWindow:         opts.FitWindow,
		KeepRecentTurns:   effectiveKeepTurns(*chat, settings),
		KeepRecentTokens:  effectiveKeepTokens(settings, assembly.Budget.EffectiveLimit),
		Reserve:           settings.Compact.ReserveForResponse,
		MaxSummaryTokens:  settings.Compact.MaxSummaryTokens,
		Force:             opts.Force,
		Target:            opts.Target,
		ProtectNewestTurn: opts.ProtectNewestTurn,
	})
	if !plan.Needed {
		return nil, nil
	}
	// The active memory covers a contiguous prefix. A requested range may end
	// only before another user turn (or at the end), and cannot skip its start.
	if opts.FromSeq < 0 || opts.ToSeq < 0 || (opts.FromSeq != 0 && opts.FromSeq != plan.FromSeq) {
		return nil, uimsg.Errorf("chat.compactionRange")
	}
	if opts.ToSeq != 0 {
		valid := false
		for i, m := range messages {
			if m.Seq != opts.ToSeq || m.Seq < plan.FromSeq {
				continue
			}
			valid = i == len(messages)-1 || messages[i+1].Role == "user"
			break
		}
		if start, streaming := runningTurn(messages); streaming && (start == 0 || opts.ToSeq >= start) {
			valid = false
		}
		if !valid {
			return nil, uimsg.Errorf("chat.compactionRange")
		}
		plan.ToSeq = opts.ToSeq
		plan.KeepFromSeq = opts.ToSeq + 1
	}

	var toFold []store.Message
	for _, m := range messages {
		if m.Seq >= plan.FromSeq && m.Seq <= plan.ToSeq {
			toFold = append(toFold, m)
		}
	}
	if len(toFold) == 0 {
		return nil, nil
	}

	e.emitStatus(chat.ID, "compacting")
	defer e.emitStatus(chat.ID, "idle")

	// Carry forward the summary in force, so compaction merges rather than
	// starting over.
	previous := ""
	for _, c := range compactions {
		if c.ToSeq < plan.FromSeq {
			previous = c.Summary
		}
	}
	if previous == "" && assembly.MemorySummary != "" {
		previous = assembly.MemorySummary
	}

	// The summariser may be a different model than the chat's own, in which case
	// its own window is what this call has to live in — the plan above stays
	// priced against the chat's window, because the plan is about the chat.
	target, err := e.summariser(ctx, provider, backendID, modelID, modelInfo,
		assembly.Budget.Limit, chat.NumCtx, settings)
	if err != nil {
		return nil, err
	}
	limit := target.Limit
	if limit <= 0 {
		// An unknown window for the summariser. The chat's own is the only honest
		// fallback, and it is reported: the alternative is a summary silently
		// written through a different budget than the one that was configured.
		limit = assembly.Budget.Limit
		if target.Configured {
			e.emit(events.Warning, map[string]any{
				"chatId":  chat.ID,
				"warning": uimsg.Errorf("chat.summaryWindowUnknown", target.Model).Error(),
			})
		}
	}
	// A ceiling the summariser is planned against is smaller than its window, and a
	// request sized to the window would be refused for its own size: Groq's per-minute
	// token allowance is that ceiling, so a transcript budgeted against a 131k window is
	// one more oversized request — which is how a compaction that exists to make a
	// chat fit ends up failing on the same refusal. The summary call is budgeted
	// against the ceiling instead, and the ceiling is the backend's own number or the
	// one the user typed for that model, whichever is tighter (ceilingFor).
	if ceiling := e.ceilingFor(target.Backend, target.Model).Tokens; ceiling > 0 && ceiling < limit {
		limit = ceiling
	}
	// And the caller's corrected reading of the same ceiling, when it has one: it
	// was measured for the chat's model, so it is only applied to a summariser that
	// is that model. A second model on the same backend has its own tokenizer as far
	// as this number is concerned, and the published ceiling is the honest budget for
	// it.
	if opts.SummaryCeiling > 0 && target.Backend == backendID && target.Model == modelID &&
		opts.SummaryCeiling < limit {
		limit = opts.SummaryCeiling
	}

	// The transcript's allowance comes from the window of the model that has to
	// read it, less the prompt that carries it and a reserve for the answer.
	// Measuring the prompt here, with the transcript left out, is what makes that
	// subtraction exact instead of a guess.
	// The memory is written in the app's language, not a guess at the conversation's:
	// the user chose this language for the interface, and a German memory in an
	// English chat is what made later answers German.
	lang := promptLanguage(settings.Language)
	overhead := llm.EstimateMessagesTokens([]llm.Message{
		{Role: llm.RoleSystem, Content: summarySystemPrompt(lang)},
		{Role: llm.RoleUser, Content: summarisePrompt(SummarizeOptions{
			PreviousSummary: previous,
			Focus:           opts.Focus,
			Lang:            lang,
		})},
	})

	// The reserve is the summariser's output cap, and that cap is deliberately
	// generous: `max_tokens` bounds a reasoning model's private thinking and its
	// answer together, so a cap sized to the summary alone is spent entirely on the
	// thinking and returns no summary at all. Cline caps its own summariser at 8192
	// for exactly this. A larger configured summary size raises it, and it is held
	// back only far enough to keep a minimal transcript and the request itself
	// inside the window — never to a fraction of the window, which would shrink the
	// cap on a small context for no reason. A slice is added on top as slack for the
	// estimator undershooting the backend's real tokenizer.
	answer := summaryOutputTokens
	if configured := settings.Compact.MaxSummaryTokens; configured > answer {
		answer = configured
	}
	margin := limit / 16
	// The most the answer may be given: everything the window has beyond the margin and a
	// transcript that is still worth reading. A fold that has already been trimmed to this
	// has nothing left to hand over, which is the case the retry below refuses in.
	maxAnswer := limit - overhead - margin - summaryMinTranscriptTokens
	if maxAnswer < 1 {
		maxAnswer = 1
	}
	if answer > maxAnswer {
		answer = maxAnswer
	}
	// The summarisation can re-send the chat's own request up to the fold boundary instead
	// of a transcript of it (summarisationPrefix), which is what turns a fold on a local
	// server from a full re-evaluation of the history into a cache hit. It is taken only
	// when the request it makes still fits beside the answer the call may write: fitting is
	// the one thing the transcript path guarantees unconditionally, so it stays the default
	// and the prefix is the improvement, never the requirement.
	// Only for the chat's own model. Another model never processed those bytes, so the
	// prefix would be a full evaluation of a request larger than the transcript — the
	// cache argument that justifies this path is exactly the argument against it there.
	prefix := summarisationPrefix(assembly, plan)
	if target.Backend != backendID || target.Model != modelID {
		prefix = nil
	}
	// Priced as it will be sent: the chat's messages, then the instruction alone, in the
	// prefix path's wording, which no longer repeats the memory. The shape retry needs no
	// allowance here — it carries the answer, not the transcript (summaryRestructure).
	prefixCost := 0
	if len(prefix) > 0 {
		tail := summariseTail(SummarizeOptions{PreviousSummary: previous, Focus: opts.Focus, Lang: lang}, lang, true)
		// The prefix is the chat's own request and carries no tools, so the chat's provider says
		// whether its reasoning travels — and where it does, those tokens are sent again.
		prefixCost = llm.EstimateMessagesTokensAs(prefix, replaysReasoning(target.Provider, false)) +
			llm.EstimateMessagesTokens([]llm.Message{
				{Role: llm.RoleUser, Content: tail + "\n\n" + noThinkTag},
			})
	}
	transcriptMessages := append([]store.Message(nil), toFold...)
	// Only the transcript path carries the attachment text — the prefix path re-sends a request
	// that already has it — and which path an attempt takes is decided in the loop, so the
	// documents are read by the first attempt that renders a transcript.
	var documents []inlineDocument
	documentsLoaded := false

	// Summarising is not a reasoning task, so the model is asked to skip thinking.
	// A model that advertises thinking gets the backend's own control; a backend
	// whose model metadata advertises none but whose request still accepts the
	// toggle (LM Studio's `enable_thinking`) is asked the same way. Either way the
	// in-prompt soft switch goes out, and Summarize's retry covers a model that
	// thinks regardless.
	disableThinking := target.withoutThinking()

	// The answer's allowance and the transcript's are one budget: what the answer does not
	// take, the transcript may. A summary cut off at the cap — the one failure more room
	// fixes — is therefore answered by shrinking the transcript and giving the answer that
	// room, instead of failing a fold that had everything but the space for its own memory.
	// The refusal stays for where that cannot help: a ceiling that is no real gain over the
	// cap (maxAnswer), or a transcript that can no longer be sent at all — there the guard
	// that failed is the error, because it names the one thing left to act on.
	var summaryOptions SummarizeOptions
	var summary string
	for {
		budget := PlanTranscriptBudget(limit, answer+margin, overhead)
		// Recomputed per attempt: a larger answer can no longer afford the prefix, which is
		// the right moment to fall back to the transcript it has to come from anyway.
		usePrefix := len(prefix) > 0 && prefixCost+answer+margin <= limit
		if !usePrefix && !documentsLoaded {
			var err error
			if documents, err = e.loadInlineDocuments(transcriptMessages); err != nil {
				return nil, err
			}
			documentsLoaded = true
		}
		if !usePrefix {
			// Leave room for the actual transcript, not merely its role headings. This
			// guard, the one below it and the document check are all about the transcript
			// path, so a run that re-sends the request instead is not refused by them.
			if budget.Total <= 0 || budget.Block <= llm.EstimateTokens(clipMarker) {
				return nil, uimsg.Errorf("chat.compactionNoTranscript")
			}
		}
		transcript := RenderTranscript(transcriptMessages, budget)
		if !usePrefix && !transcriptIsUsable(transcript) {
			return nil, uimsg.Errorf("chat.compactionNoTranscript")
		}
		if !usePrefix {
			for _, document := range documents {
				if !strings.Contains(transcript, document.text) {
					return nil, uimsg.Errorf("chat.compactionAttachmentTooLarge", document.filename)
				}
			}
		}
		// A cap, not a target: the model is told to be terse, so it stops far short of it.
		// The cap only stops a runaway generation from filling the window — the failure that
		// produced a 20k-token "memory" for a 13k-token fold. It is raised only by the retry
		// below, which takes that room from the transcript.
		summaryOptions = SummarizeOptions{
			PreviousSummary: previous,
			Transcript:      transcript,
			Prefix:          prefixOrNil(prefix, usePrefix),
			Focus:           opts.Focus,
			Lang:            lang,
			Temperature:     settings.Compact.SummaryTemperature,
			MaxTokens:       answer,
			NumCtx:          target.NumCtx,
			DisableThinking: disableThinking,
			ContextLimit:    limit,
		}
		written, err := Summarize(ctx, target.Provider, target.Model, summaryOptions)
		if err == nil {
			summary = written
			break
		}
		if !isSummaryTruncated(err) {
			return nil, err
		}
		// Straight to the largest answer the window allows, not a doubling ladder: the fold
		// already knows that ceiling, while every rung is a full summary generation that a
		// model running to the cap pays again and again. The quarter-more floor is what keeps
		// the refusal for a fold whose transcript already sits at that ceiling.
		if maxAnswer*retryGrowthDenominator < answer*retryGrowthNumerator {
			return nil, err
		}
		answer = maxAnswer
	}
	// A memory that ignored the structure it was asked for is prose, and prose is what
	// every later turn has to search instead of scan. One restructure is cheap against
	// that, and it is only half a validation: nothing here rejects or shortens a summary,
	// because a memory with the wrong shape still knows more than none. A retry that
	// also comes back shapeless leaves the first answer in place.
	//
	// The size gate is what stops this from doubling the cost of every fold: a second
	// request is minutes on a CPU-hosted model, and it buys nothing for an answer short
	// enough that its shape does not matter (summaryStructureMinTokens).
	//
	// The retry sends the first answer back, not the history (summaryRestructure): it asks
	// for headings the model can add to what it already wrote, so the request that asks a
	// second time carries a draft bounded by the output cap instead of a transcript bounded
	// by the window — the reason a fold on a long history no longer pays twice.
	if llm.EstimateTokens(summary) >= summaryStructureMinTokens && !summaryHasStructure(summary) {
		if second, retryErr := Restructure(ctx, target.Provider, target.Model, summary, summaryOptions); retryErr == nil &&
			summaryHasStructure(second) {
			summary = second
		}
	}

	trigger := triggerName(opts.Force)
	if opts.Trigger != "" {
		trigger = opts.Trigger
	}
	compaction := store.Compaction{
		ID:           newID(),
		ChatID:       chat.ID,
		Trigger:      trigger,
		FromSeq:      plan.FromSeq,
		ToSeq:        plan.ToSeq,
		Summary:      summary,
		Focus:        opts.Focus,
		TokensBefore: plan.TokensBefore,
		TokensAfter:  llm.EstimateTokens(summary),
		// The model that actually wrote the memory, which is not necessarily the
		// chat's own: the card in the transcript names it, and a memory written
		// by a different model is a fact worth being able to see.
		Model:   target.Model,
		Backend: target.Backend,
	}
	if err := e.Store.CreateCompaction(compaction); err != nil {
		return nil, err
	}

	// The prompt has changed shape, so the previous measurement no longer
	// describes it.
	e.InvalidateMeasurement(chat.ID)
	e.emit(events.Compaction, map[string]any{"chatId": chat.ID, "compaction": compaction})
	return &compaction, nil
}

// summaryTarget is the model that writes a compaction's memory: which provider and
// model to call, the window it has to work in, and the per-chat override to send.
type summaryTarget struct {
	Provider llm.Provider
	Backend  string
	Model    string
	Info     llm.ModelInfo
	// Limit is the context window the summarisation call is budgeted against.
	Limit int
	// NumCtx is a per-chat context override. It belongs to the chat's own model,
	// so it is carried over only when that is also the summariser.
	NumCtx int
	// Configured marks a model chosen in the settings instead of the chat's own.
	Configured bool
}

// summariser resolves which model writes the memory.
//
// The chat's own model is the default: it is already loaded, and chatLimit/numCtx
// already encode any per-chat context override. A configured summary model wins
// instead, and a choice that cannot be honoured is an error rather than a silent
// fallback — a user who picked a non-thinking model for this job has to hear that
// the choice was not applied, or the fix for an empty summary stays hidden.
// (Measured on a local reasoning model: 48 of 48 output tokens went to reasoning
// and not a single message was produced.)
// withoutThinking is how a background request asks a model not to reason. One rule rather
// than two because a fold and a title have the same failure: `max_tokens` bounds reasoning
// and answer together, so a model that thinks first produces nothing either job can use.
// The model's own claim decides; a backend whose request accepts the toggle is asked even
// when its listing says nothing (LM Studio's `enable_thinking`).
func (t summaryTarget) withoutThinking() bool {
	if t.Info.Has(llm.CapThink) {
		return true
	}
	if toggle, ok := t.Provider.(llm.ThinkingToggle); ok && toggle.CanToggleThinking() {
		return true
	}
	return false
}

func (e *Engine) summariser(ctx context.Context, provider llm.Provider, backendID, modelID string,
	modelInfo llm.ModelInfo, chatLimit, numCtx int, settings config.Settings) (summaryTarget, error) {

	own := summaryTarget{
		Provider: provider,
		Backend:  backendID,
		Model:    modelID,
		Info:     modelInfo,
		Limit:    chatLimit,
		NumCtx:   numCtx,
	}
	ref := settings.Compact.SummaryModel
	if ref.Backend == "" || ref.Model == "" {
		return own, nil
	}
	if ref.Backend == backendID && ref.Model == modelID {
		// Spelled out, but the same model: nothing to resolve, and the per-chat
		// override still applies to it.
		return own, nil
	}
	summaryProvider, ok := e.Registry.Provider(ref.Backend)
	if !ok {
		return summaryTarget{}, uimsg.Errorf("chat.summaryBackendUnknown", ref.Model, ref.Backend)
	}
	info := e.resolveModel(ctx, ref.Backend, ref.Model, settings)
	return summaryTarget{
		Provider:   summaryProvider,
		Backend:    ref.Backend,
		Model:      ref.Model,
		Info:       info,
		Limit:      info.ContextLimit,
		Configured: true,
	}, nil
}

// The names a compaction's card can carry. `auto` and `manual` are how the memory
// came to exist — a threshold nobody watched, or a button somebody pressed — and
// `too_large` is neither: the backend refused the request for its own size, so the
// history was folded because there was no other way to answer. A card that said
// "manual" there would credit the user with a fold they never asked for.
const (
	triggerAuto     = "auto"
	triggerManual   = "manual"
	triggerTooLarge = "too_large"
)

func triggerName(force bool) string {
	if force {
		return triggerManual
	}
	return triggerAuto
}

// autoFoldThreshold is the user's bound as one automatic fold may use it: 0 when their
// automatic compaction is off for this chat — or, mid-turn, when they have not asked for
// the between-rounds check.
//
// One function rather than the same two conditions written twice, so the fold before a
// turn and the fold between its rounds cannot disagree about what "switched on" means.
// The mid-turn switch is subordinate deliberately: a chat with automatic compaction off
// does not regain it between rounds, which is the reading a checkbox in the compaction
// panel has to have.
//
// A **project** is the one exception to the switch, and the reason it is written down here
// rather than as a second condition in the loop. `Compact.MidTurnCheck` is a choice a chat
// can make because a chat has an alternative: the answer ends, and the fold happens before
// the next message. A project has no such moment — its reply is one piece of work, and the
// round it is in the middle of *is* the answer, so a request that outgrows the window costs
// that work rather than delaying it. The assembly only measures an over-full request, it
// never trims one (Assemble, in context.go), so nothing else folds it either. A project therefore
// asks its threshold between rounds whatever the switch says; the master switches above are
// not overridden, so compaction switched off still means no fold.
func autoFoldThreshold(settings config.Settings, chat store.Chat, midTurn bool) float64 {
	if !autoCompactOn(settings, chat) {
		return 0
	}
	if midTurn && !settings.Compact.MidTurnCheck && !chat.IsProject() {
		return 0
	}
	return effectiveThreshold(chat, settings)
}

// autoCompactOn is whether this chat may fold quietly at all: the master switch and
// the chat's own opt-in. It is separate from autoFoldThreshold because the window fold
// between rounds is not a threshold: it happens while these two are on, whether or not
// the user asked for the early check.
func autoCompactOn(settings config.Settings, chat store.Chat) bool {
	return settings.Compact.Enabled && chat.AutoCompact
}

// effectiveThreshold prefers the per-chat value over the global one.
func effectiveThreshold(chat store.Chat, settings config.Settings) float64 {
	if chat.CompactThreshold > 0 && chat.CompactThreshold < 1 {
		return chat.CompactThreshold
	}
	if settings.Compact.Threshold > 0 {
		return settings.Compact.Threshold
	}
	return 0.80
}

// prefixOrNil is the prefix a run actually sends: nil when the transcript path was chosen,
// so Summarize has one condition to test rather than two.
func prefixOrNil(prefix []llm.Message, use bool) []llm.Message {
	if !use {
		return nil
	}
	return prefix
}

// effectiveKeepTokens is how much of the newest history a fold leaves verbatim, in
// tokens. A configured value wins; 0 derives it from the limit the plan is priced
// against, because the right figure is a share of what the model can hold rather than
// one number for every backend — 15 000 tokens is most of an 8k window and a tenth of a
// 131k one. Deriving it from EffectiveLimit rather than the window is what keeps the
// value and the plan from disagreeing on a backend whose request ceiling binds.
func effectiveKeepTokens(settings config.Settings, limit int) int {
	if configured := settings.Compact.KeepRecentTokens; configured > 0 {
		return configured
	}
	if limit <= 0 {
		return 0
	}
	quarter := limit / 4
	if quarter < keepTokensMin {
		return keepTokensMin
	}
	if quarter > keepTokensMax {
		return keepTokensMax
	}
	return quarter
}

func effectiveKeepTurns(chat store.Chat, settings config.Settings) int {
	if chat.KeepRecentTurns > 0 {
		return chat.KeepRecentTurns
	}
	if settings.Compact.KeepRecentTurns > 0 {
		return settings.Compact.KeepRecentTurns
	}
	return 6
}

// titleMaxTokens is the output cap for a title, and it is not a title's size. `max_tokens`
// bounds a reasoning model's private thinking and its answer together, so a cap sized to the
// words is a cap that thinking can spend before the first word: 32 was that mistake, and on
// a reasoning backend every title came back as `finish_reason: length` with an empty body.
// 256 fits any title this prompt can produce once thinking is off, and leaves it a
// background call.
const titleMaxTokens = 256

// titleMaxRunes is the longest title kept as it stands. A longer answer is cut rather than
// thrown away: the cut still names the chat, and discarding it would leave the title empty
// and the next turn asking again.
const titleMaxRunes = 80

// autoTitle names a chat from its first message. Best effort throughout: nothing here
// reports to the user, so every way it can fail has to end somewhere other than the next
// turn's copy of the same request.
//
// The model is the configured summariser's when one is set, because naming a chat is
// background work of the same kind as folding one — a user who pointed summaries at a cheap
// model meant this job too. A configured model that cannot be reached is not an error the
// way it is for a fold: a title is optional and has nobody to report to, so the chat's own
// model answers instead.
//
// Thinking is switched off wherever the backend allows it, for the same reason a summary
// switches it off. Both the backend's control and the in-prompt soft switch go out, since a
// local template with no reasoning parameter is only reachable by the tag.
func (e *Engine) autoTitle(ctx context.Context, chat *store.Chat, provider llm.Provider,
	backendID, modelID string, modelInfo llm.ModelInfo, settings config.Settings, firstMessage string) {

	source := strings.TrimSpace(firstMessage)
	if source == "" {
		return
	}
	if len(source) > 600 {
		source = source[:600]
	}
	target := e.titleTarget(provider, backendID, modelID, modelInfo, chat.NumCtx, settings)
	titleCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	req := llm.ChatRequest{
		Model: target.Model,
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "Du erzeugst einen kurzen Titel für einen Chat. " +
				"Antworte mit 3 bis 6 Wörtern, ohne Anführungszeichen, ohne Satzzeichen am Ende, " +
				"in der Sprache der Nachricht." + "\n\n" + noThinkTag},
			{Role: llm.RoleUser, Content: source},
		},
		Temperature: 0.2,
		MaxTokens:   titleMaxTokens,
		NumCtx:      target.NumCtx,
	}
	if target.withoutThinking() {
		off := false
		req.Think = &off
	}
	out, err := runToCompletion(titleCtx, target.Provider, req)
	if err != nil {
		return
	}
	// A backend with no reasoning channel inlines the deliberation in the content, so a
	// ` thinking` block has to go before the answer is read as a title.
	text, _ := stripThinking(out.text)
	title := strings.TrimSpace(text)
	title = strings.Trim(title, "\"'`*# ")
	title = strings.SplitN(title, "\n", 2)[0]
	if strings.TrimSpace(title) == "" {
		if !llm.Truncated(out.stopReason) {
			return
		}
		// Structural, and the shape a reasoning model produces when thinking it was not
		// asked about ate the whole budget: asking again produces the same nothing, on
		// every turn, for as long as the chat has no title. The opening of the message
		// names it instead, which ends that loop at the cost of a name nobody has to keep.
		title = titleFromMessage(source)
	}
	if runes := []rune(title); len(runes) > titleMaxRunes {
		title = titleFromMessage(title)
	}
	if title == "" {
		return
	}
	if err := e.Store.SetChatTitle(chat.ID, title); err != nil {
		return
	}
	chat.Title = title
	e.emit(events.Title, map[string]any{"chatId": chat.ID, "title": title})
}

// titleTarget is the model that names a chat: the configured summariser when one is set and
// its backend is reachable, the chat's own model otherwise.
func (e *Engine) titleTarget(provider llm.Provider, backendID, modelID string, modelInfo llm.ModelInfo,
	numCtx int, settings config.Settings) summaryTarget {

	own := summaryTarget{Provider: provider, Backend: backendID, Model: modelID, Info: modelInfo, NumCtx: numCtx}
	ref := settings.Compact.SummaryModel
	if ref.Backend == "" || ref.Model == "" || (ref.Backend == backendID && ref.Model == modelID) {
		return own
	}
	other, ok := e.Registry.Provider(ref.Backend)
	if !ok {
		return own
	}
	// No NumCtx, as for a fold: the per-chat override was chosen for the chat's model.
	return summaryTarget{
		Provider:   other,
		Backend:    ref.Backend,
		Model:      ref.Model,
		Info:       e.resolveModelCached(ref.Backend, ref.Model, settings),
		Configured: true,
	}
}

// titleFromMessage names a chat after the message it is about: whitespace collapsed, then
// either whole or cut to titleMaxRunes at a word boundary. It is the title a chat gets when
// the model could not give one, and it exists to end the retry rather than to be good.
func titleFromMessage(source string) string {
	line := strings.Join(strings.Fields(source), " ")
	runes := []rune(line)
	if len(runes) <= titleMaxRunes {
		return line
	}
	cut := string(runes[:titleMaxRunes-1])
	if i := strings.LastIndex(cut, " "); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimSpace(cut) + "…"
}
