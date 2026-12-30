package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"kichat/internal/config"
	"kichat/internal/events"
	"kichat/internal/images"
	"kichat/internal/llm"
	"kichat/internal/store"
	"kichat/internal/tools"
	"kichat/internal/trace"
	"kichat/internal/uimsg"
)

type generateInput struct {
	Chat        store.Chat
	Provider    llm.Provider
	BackendID   string
	ModelID     string
	Model       llm.ModelInfo
	Settings    config.Settings
	UseNative   bool
	MaxToolIter int
	// Turn is the trace's number for this turn, carried so a provider request and a
	// tool call can be read together with the turn they belong to.
	Turn string
	// Sources is the turn's numbering of the web sources, shared with the pre-flight
	// search so every list the model reads continues one sequence.
	Sources *tools.SourceList
}

type generateResult struct {
	PrimaryMessageID string
	LastMessageID    string
	Text             string
	Reasoning        string
	ToolCalls        []llm.ToolCall
	Stats            *llm.GenerationStats
	Usage            *llm.Usage
	// Status is the status of the last reply row that was written. It travels
	// back to the caller so the end-of-turn event can report the same thing the
	// database holds: reporting "complete" for a reply stored as failed made the
	// event and the row disagree until something else refreshed them.
	Status string
}

// persist reports a write that failed rather than dropping it on the floor. An
// answer the user can read but that never reached the database is gone at the
// next start, and discovering that later is worse than being told now. The turn
// carries on either way: the reply is already on screen, so a warning describes
// what happened more truthfully than aborting would. There is nothing to return
// — no caller can do anything about it, which is exactly why it used to be lost.
//
// what names the record that did not land, as a uimsg error whose code is one of the
// `chat.thing*` entries: the sentence is the window's, so the noun inside it has to be
// translatable too — a German noun in an English toast was the same bug one level down.
// Its payload is handed to the outer code as an argument, which translateError translates
// recursively (the same nesting a wrapped refusal uses).
func (e *Engine) persist(chatID string, what, err error) {
	if err == nil {
		return
	}
	e.emit(events.Warning, map[string]any{
		"chatId":  chatID,
		"warning": uimsg.Errorf("chat.saveFailed", what.Error(), err.Error()).Error(),
	})
}

// generate runs the model, executing tools until the model stops asking for
// them. Every model reply becomes its own assistant message, so a transcript
// replays exactly as it happened.
func (e *Engine) generate(ctx context.Context, in generateInput) (generateResult, error) {
	var result generateResult

	maxIter := in.MaxToolIter
	if maxIter <= 0 {
		maxIter = 1
	}
	// Tool results are handed over whole, bounded only by the size one result may reach
	// (tools.MaxToolResultBytes) and by ageing, which stubs a reply's older results
	// (toolhistory.go). There is deliberately no allowance measured against the request's
	// remaining room: that ration withheld results the turn had just asked for, and what it
	// protected was a refusal the turn now recovers from instead — a request the backend
	// refuses for its size is folded and sent once more (foldForSize).

	// A tool-heavy turn is many requests back to back, and the minute's *request*
	// allowance can be smaller than the rounds the model will ask for. Reading it before
	// the first request is what turns that into a plan (pace.go): the turn's rounds are
	// spaced at the rate the allowance grants, so it does not spend every slot of the
	// minute and then sit at the wall with the rest of the answer still to come. It is
	// empty — and this loop is exactly as it was — for every backend that publishes no
	// such rate and for every turn that fits in what the minute has left.
	pacing := planTurnRequests(in.Provider, in.ModelID, maxIter)

	// The files the user put back since this chat's last turn, if any. Their tool results are
	// still in the history and still claim what the model wrote, so the note travels with the
	// request that opens the turn — and the marker is cleared once a request carrying it has
	// actually reached the model, so a turn that never left the app keeps its correction.
	revertNote := e.revertNote(in.Chat)
	revertDelivered := false
	if revertNote != "" {
		defer func() {
			if revertDelivered {
				e.persist(in.Chat.ID, uimsg.Errorf("chat.thingRevertedFiles"), e.Store.ClearReverts(in.Chat.ID))
			}
		}()
	}

	// And the other way a tool result goes false: the file was edited outside this app, so the
	// text on disk is no longer what the model wrote, while its own results still say it is. The
	// note is spent per outside version rather than per turn (Engine.externalNote), and a turn
	// that never reaches the model keeps it, exactly like the revert note above.
	diskNote, diskNoted := e.externalNote(in.Chat)
	diskDelivered := false
	if diskNote != "" {
		defer func() {
			if !diskDelivered {
				return
			}
			for path, version := range diskNoted {
				e.persist(in.Chat.ID, uimsg.Errorf("chat.thingDiskNote"),
					e.Store.MarkFileSnapshotNoted(in.Chat.ID, path, version.disk, version.after))
			}
		}()
	}

	// A reply the output limit cuts short is continued rather than left half-written. The count
	// is for the whole reply, and nudge is the note the round after a truncation carries (see
	// truncation.go).
	continuations := 0
	nudge := ""

	for iteration := 0; iteration < maxIter; iteration++ {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		// The planned wait for this round, reported as a phase of its own while it lasts.
		// A turn whose rounds are spread is answering, not stuck: the allowance is not
		// spent and nothing was refused, which is why this wait says something else.
		if !e.holdRound(ctx, in.Chat.ID, pacing.waitFor(iteration, time.Now())) {
			return result, ctx.Err()
		}

		extraSystem := ""
		// The model-facing text follows the interface language, like the tool descriptions it
		// explains (config.ModelLanguage). One value for the whole block, so the protocol hint
		// and the rules under it cannot end up in two languages.
		modelLang := config.ModelLanguage(in.Settings.Language)
		imageToolOffered := e.Tools != nil && e.Tools.Images != nil
		// In `model` mode the chat model writes the caption itself, so the contract has
		// to be in force where it decides the argument. In `auto` mode it must not be: the
		// tool asks the same model for a caption afterwards, and instructing it to expand
		// its own prompt would expand it twice.
		captionRule := ""
		if imageToolOffered {
			// Resolved through the pipeline: an empty setting means "the model decides", and
			// a FLUX 3 profile says the model is drawn from captions. An explicit "off" is
			// the user overriding that, so it never becomes a rule.
			imageSettings := in.Settings.Images
			pipeline := images.PipelineFor(imageSettings.Pipeline, imageSettings.CLIDiffusionModel)
			if pipeline.CaptioningMode(imageSettings.Captioning) == images.CaptioningModel {
				captionRule = tools.ImageCaptionHint(modelLang)
			}
		}
		if !in.UseNative {
			extraSystem = tools.TextProtocolHint(modelLang)
			// Only the tools this request actually declares. The definitions are what the
			// engine filtered for this turn — no search provider, no index, no picture
			// server each remove a tool — and a hint that names one of those is a call
			// that can only come back as an error.
			if list := tools.TextProtocolTools(modelLang, e.toolDefinitions(ctx, &in.Chat, in.Model, in.Settings)); list != "" {
				extraSystem += "\n\n" + list
			}
			// The image tool is only listed when a picture server is configured, so
			// the hint that describes it travels with it rather than always being
			// part of the text protocol.
			if imageToolOffered {
				extraSystem += "\n\n" + tools.ImageProtocolHint(modelLang)
				if captionRule != "" {
					extraSystem += "\n\n" + captionRule
				}
			}
		}
		// A native-tool model reads the tool description once and then chooses; a
		// local one that was asked to "zeichne" something picks the tool whose name
		// sounds like drawing even when a diagram was meant. One rule beside the
		// prompt's own tool rules is what kept that from happening in the measured
		// case (see tools.ImageUseHint), and it travels only while the tool does.
		if in.UseNative && imageToolOffered {
			if extraSystem != "" {
				extraSystem += "\n\n"
			}
			extraSystem += tools.ImageUseHint(modelLang)
			if captionRule != "" {
				extraSystem += "\n\n" + captionRule
			}
		}
		// The two notes about the conversation rather than about this request are not prompt text:
		// they travel in the request's tail with the clock (Assemble). In message zero they would
		// invalidate the cache of the whole history twice per turn, because they are sent on the
		// round that opens it and gone from the next one. Only that round carries them; a later
		// round already has them in the history of the request before it. The revert goes first,
		// because a file that was both put back and edited since is the revert's to explain.
		turnNotes := ""
		if iteration == 0 {
			turnNotes = revertNote
			if diskNote != "" {
				if turnNotes != "" {
					turnNotes += "\n\n"
				}
				turnNotes += diskNote
			}
		}
		assembly, toolDefs, err := e.buildAssembly(ctx, &in.Chat,
			in.BackendID, in.ModelID, in.Settings, in.Model, extraSystem, turnNotes, nudge)
		if err != nil {
			return result, err
		}
		// A tool round is where a turn grows: the request that just finished was priced
		// against a history without the reply it produced and without the tool results the
		// round then appended. Those two are enough to make the *next* request unsendable,
		// and a refusal here costs the whole answer, not one request, because the fold that
		// answers it restarts the turn. So the check is made against the request that is
		// about to go out — which is why it sits here, after the assembly, rather than at
		// the top of the round where the growth did not exist yet.
		//
		// The ceiling is always asked: crossing it costs the whole answer. The user's
		// threshold is asked only when they switched the between-rounds check on, because
		// folding at it early pays a summarisation inside an answer somebody is waiting for.
		// The window itself is not a preference, though: a request already past the
		// effective limit cannot be sent at all, so that fold happens whether or not the
		// early check is on. Without it the round is refused and the answer is lost.
		if iteration > 0 {
			ceiling := e.ceilingFor(in.BackendID, in.ModelID).Tokens
			ceilingBound := ceilingRatio(ceiling, assembly.Budget.EffectiveLimit)
			ceilingHit := ceilingBound > 0 && assembly.Budget.ProjectedRatio >= ceilingBound
			threshold := autoFoldThreshold(in.Settings, in.Chat, true)
			thresholdHit := threshold > 0 && assembly.Budget.ProjectedRatio >= threshold
			windowHit := assembly.Budget.OverLimit && autoCompactOn(in.Settings, in.Chat)
			if ceilingHit || thresholdHit || windowHit {
				if err := e.autoFold(ctx, &in.Chat, in.Provider, in.BackendID, in.ModelID,
					in.Model, in.Settings, true, windowHit); err != nil {
					// Same contract as the fold before the turn: a failed summarisation is
					// reported, and the round is sent anyway. Refusing to send would turn a
					// fold that could not be written into an answer that never arrives.
					e.emit(events.Warning, map[string]any{"chatId": in.Chat.ID, "warning": err.Error()})
				} else {
					// The fold rewrote what the request carries, so price it again before
					// it goes out. Nothing folded leaves the assembly it was built from
					// valid; rebuilding is the same work either way, and only happens on
					// the round that reached a bound.
					assembly, toolDefs, err = e.buildAssembly(ctx, &in.Chat,
						in.BackendID, in.ModelID, in.Settings, in.Model, extraSystem, turnNotes, nudge)
					if err != nil {
						return result, err
					}
				}
			}
		}
		// Spent by the round it was written for: that reply either finishes the answer or is cut
		// short again, and the next one writes a fresh note with the next attempt number. A round
		// after a continuation (a tool round) carries nothing.
		nudge = ""
		e.emit(events.Budget, map[string]any{"chatId": in.Chat.ID, "budget": assembly.Budget})

		row, err := e.createAssistantMessage(in.Chat.ID, in.BackendID, in.ModelID)
		if err != nil {
			return result, err
		}
		if result.PrimaryMessageID == "" {
			result.PrimaryMessageID = row.ID
		}
		e.emit(events.Start, map[string]any{
			"chatId":    in.Chat.ID,
			"messageId": row.ID,
			"backend":   in.BackendID,
			"model":     in.ModelID,
			"iteration": iteration,
		})

		req := llm.ChatRequest{
			Model:           in.ModelID,
			Messages:        assembly.Messages,
			Temperature:     in.Chat.Temperature,
			TopP:            in.Chat.TopP,
			NumCtx:          in.Chat.NumCtx,
			MaxTokens:       in.Settings.Sampler.MaxTokens,
			ReasoningEffort: llm.AdvertisedThinkingLevel(in.Chat.ThinkingLevel, in.Model.ThinkingLevels),
		}
		if in.UseNative && len(toolDefs) > 0 {
			req.Tools = toolDefs
		}

		// The request carries a watcher, so a retry that has to wait out a backend's
		// own rate limit shows up as a phase instead of a turn that looks hung.
		// One line per round before it goes out, so a request that never returns is
		// still visible — the failure this trace exists for is usually the one that
		// leaves the window waiting.
		e.Trace.Record(trace.Event{
			Event: trace.EvLLMRequest, Turn: in.Turn, Chat: in.Chat.ID, Message: row.ID,
			Backend: in.BackendID, Model: in.ModelID, Count: iteration,
		})
		requestStart := time.Now()
		events, err := in.Provider.Chat(e.watchingRetries(ctx, in.Chat.ID), req)
		requestMS := time.Since(requestStart).Milliseconds()
		if err == nil && iteration == 0 {
			// The model has the request in hand, which is as good as the note being read. A
			// request that failed before this point leaves the markers alone, so the retry —
			// or the next turn — carries the correction instead of losing it.
			revertDelivered = revertNote != ""
			diskDelivered = diskNote != ""
		}
		if err != nil {
			e.traceReply(in, row.ID, requestMS, nil, err)
			// The request never produced a byte, so there is no partial answer to
			// keep: the row is a failure. It used to be stored as "cancelled",
			// which is the status of a tool call the *user* abandoned — a backend
			// that refused the request (a connection error, a 400, a missing key)
			// therefore read back as though the user had interrupted it.
			row.Status = store.StatusFailed
			row.StopReason = "request_error"
			row.Content = ""
			e.persist(in.Chat.ID, uimsg.Errorf("chat.thingAnswer"), e.Store.UpdateMessage(row))
			result.Status = row.Status
			return result, err
		}

		text, reasoning, calls, stats, usage, streamErr := e.consume(ctx, in.Chat.ID, row.ID, events)
		e.traceReply(in, row.ID, time.Since(requestStart).Milliseconds(), usage, streamErr)

		// A tool call may arrive in text form even from a model that can call tools natively:
		// the templates that name the tool in an attribute (`<tool_call><function=search_web>
		// {"query": …}</function></tool_call>`) are recognised by the backend only as far as
		// the name, so it hands back a call with no arguments and leaves the real ones in the
		// prose. The tool is then asked with `{}` — a search card reading "query is missing"
		// while the query sits in the message above it.
		//
		// So the text is parsed whichever protocol the request used, and it wins in the two
		// cases where it is the only complete record: no call arrived, or one arrived with
		// nothing usable in it for a tool the text names. A call that came back with real
		// arguments is the backend's answer and is left alone.
		//
		// The markup is stripped either way. A backend that also emitted the same calls as
		// tool calls leaves the template's text beside them — one real session showed the
		// search running correctly and the raw `<tool_call>` block printed underneath it —
		// so hiding the protocol is not conditional on which copy is executed.
		if parsed, visible := tools.ParseTextToolCalls(text); len(parsed) > 0 {
			if len(calls) == 0 || tools.ArgumentsLost(calls, parsed) {
				calls = parsed
			}
			text = visible
		}

		// Whatever the model named has to be a tool somebody can execute, before it is
		// written into the row every later turn replays. A mangled name is repaired
		// where the intent is unambiguous — `scr scrape_url` is the shape that reached
		// this app once — because the alternative is a chat that records a call it will
		// answer with `unbekanntes Tool` for the rest of its life.
		//
		// A native call no tool answers is dropped; a text-protocol call is kept and
		// answered with the executor's error, because no vendor validates a name the
		// model wrote in prose and the model can correct itself on the next round. The
		// reasoning is in toolhistory.go. A nil name list means there is no tool service
		// at all: no declared set to check against, so the executor's own error stands.
		//
		// The two sets differ on purpose: `known` is every tool the app can execute, and
		// `toolDefs` is what this request declares. A repaired name is checked against the
		// first, a borrowed one against both — an alias must not hand a turn a tool the
		// request withheld.
		if known := engineKnownTools(e, &in.Chat); len(calls) > 0 && known != nil {
			var notes, dropped []string
			calls, notes, dropped = resolveToolCalls(calls, known, definitionNames(toolDefs), in.UseNative)
			for _, note := range notes {
				e.warn(in.Chat.ID, note)
			}
			// Nothing left to execute: say it in the transcript rather than ending the
			// turn on an empty answer nobody can explain.
			if len(calls) == 0 && len(dropped) > 0 && strings.TrimSpace(text) == "" {
				text = fmt.Sprintf(droppedToolText, strings.Join(dropped, ", "))
			}
		}

		row.Content = text
		row.Reasoning = reasoning
		row.Status = store.StatusComplete
		if stats != nil {
			row.TokensPerSecond = stats.TokensPerSecond
			row.TTFTMs = stats.TimeToFirstTokenMs
			row.GenerationMs = stats.GenerationMs
			row.StatsSource = stats.Source
			row.StopReason = stats.StopReason
		}
		if usage != nil {
			row.PromptTokens = usage.PromptTokens
			row.CompletionTokens = usage.CompletionTokens
			// How much of that prompt the backend served from its own cache. It is
			// stored because it is the half of the request a reader cannot infer: two
			// rounds can send the same 200 000 tokens and cost an order of magnitude
			// apart (DEEPSEEK.md §5).
			if usage.CacheReported {
				hits := usage.CachedPromptTokens
				row.CacheHitTokens = &hits
			}
		}
		switch {
		case ctx.Err() != nil:
			row.Status = store.StatusInterrupted
			row.StopReason = "interrupted"
		case streamErr != nil:
			// The connection died mid-answer. The partial text is kept, but calling it
			// complete would leave a reply that simply stops with nothing to explain
			// it: neither the row nor the next request may claim it is finished.
			row.Status = store.StatusFailed
			row.StopReason = "stream_error"
		}
		// The model ran into its own output ceiling. The row stays complete — nothing failed —
		// but the answer is not finished, and the round after it asks for the rest.
		cutShort := streamErr == nil && ctx.Err() == nil && llm.Truncated(row.StopReason)
		// Persist the reply together with its tool calls before executing them, so
		// the transcript is replayable even if the process dies mid-tool.
		row.ToolCallsJSON = encodeToolCalls(calls)
		e.persist(in.Chat.ID, uimsg.Errorf("chat.thingAnswer"), e.Store.UpdateMessage(row))
		result.Status = row.Status

		result.Text = joinText(result.Text, text)
		result.Reasoning = joinText(result.Reasoning, reasoning)
		result.ToolCalls = append(result.ToolCalls, calls...)
		result.Stats = stats
		result.Usage = usage
		result.LastMessageID = row.ID

		if usage != nil && usage.PromptTokens > 0 {
			e.setMeasurement(in.Chat.ID, Measurement{
				Backend:         in.BackendID,
				Model:           in.ModelID,
				PromptTokens:    usage.PromptTokens,
				Seq:             assembly.MaxIncludedSeq,
				ReplayReasoning: assembly.ReplayReasoning,
			})
		}

		if streamErr != nil && ctx.Err() == nil {
			return result, streamErr
		}
		if len(calls) == 0 {
			// Ending the turn here is what leaves a sentence hanging with nothing to explain
			// it. The reply is continued instead, and because the text it already produced
			// stays in the history the retry costs the remainder rather than the whole answer.
			//
			// Only when there is text to continue from: a reasoning model that spent the whole
			// output budget thinking has nothing to resume, and what it needs is room — which
			// the warning names, rather than a nudge it cannot act on.
			if cutShort && strings.TrimSpace(text) != "" && continuations < maxTruncatedRetries {
				continuations++
				nudge = continuationNote(continuations)
				continue
			}
			if cutShort {
				e.warn(in.Chat.ID, uimsg.Errorf("chat.outputLimit", maxTruncatedRetries).Error())
			}
			return result, nil
		}
		if ctx.Err() != nil {
			// Close out every pending call so no assistant tool_calls is left
			// without a matching tool result. Backends reject such a history.
			e.cancelRemainingCalls(in.Chat.ID, row, calls, 0)
			return result, ctx.Err()
		}

		e.emitStatus(in.Chat.ID, "tool")
		if err := e.runRound(ctx, in.Chat.ID, row, calls, tools.TurnRef{
			BackendID: in.BackendID,
			ModelID:   in.ModelID,
			Turn:      in.Turn,
			Sources:   in.Sources,
		}); err != nil {
			return result, err
		}
		e.emitStatus(in.Chat.ID, "idle")
	}

	// Falling out of the loop means the iteration budget ran out while the model
	// was still calling tools, so the turn ends on tool results with no answer.
	// Saying so is better than a turn that appears to have produced nothing.
	//
	// Two sentences rather than one with an optional clause, and each written where it is
	// emitted: the clause is a warning of its own, and a translator reading a concatenated
	// string cannot tell where it starts. Both are literals at the call site because that is
	// what the dictionary test reads — a code behind a variable is one nothing checks.
	if result.Text != "" {
		e.emit(events.Warning, map[string]any{
			"chatId":  in.Chat.ID,
			"warning": uimsg.Errorf("chat.maxRoundsPartial", maxIter).Error(),
		})
	} else {
		e.emit(events.Warning, map[string]any{
			"chatId":  in.Chat.ID,
			"warning": uimsg.Errorf("chat.maxRounds", maxIter).Error(),
		})
	}
	return result, nil
}

// traceReply records one provider round: how long it took, what it cost and, when it
// failed, only the classified kind of the failure.
//
// A reply that died mid-stream is reported like any other failure — that is what a
// "the answer just stops" report is — while the text that did arrive is not touched.
func (e *Engine) traceReply(in generateInput, messageID string, ms int64, usage *llm.Usage, err error) {
	ok := err == nil
	ev := trace.Event{
		Event: trace.EvLLMResponse, Turn: in.Turn, Chat: in.Chat.ID, Message: messageID,
		Backend: in.BackendID, Model: in.ModelID, MS: ms, OK: &ok,
	}
	if usage != nil {
		ev.Tokens = usage.PromptTokens
		ev.Out = usage.CompletionTokens
	}
	if err != nil {
		ev.Level = trace.LevelError
		ev.Kind = trace.KindOf(err)
		ev.Status = trace.StatusOf(err)
	}
	e.Trace.Record(ev)
}

// runTool executes one tool call and records both the call and its result.
//
// The full result is stored for the UI, but only what fits the answer's tool
// budget is written into the tool message the model reads. The stored message is
// what is replayed on every later turn, so bounding it here is what actually
// keeps a large scrape out of the window.
// toolOutcome is one call's execution, before anything has been written about it.
//
// The split exists for concurrency: a round of six reads should cost one wait rather than six,
// and that means the executions can overlap while the records — and the cards — are still
// written in the order the model asked for them. Everything the window sees therefore happens
// in startTool and finishTool, on the round's own goroutine; executeCall touches nothing but
// the tool service.
type toolOutcome struct {
	result tools.Result
	err    error
	ms     int64
	// ran is "the call was executed". Cancellation can leave a call unstarted, and such a
	// call is recorded as cancelled rather than as a result nobody can explain.
	ran bool
}

// readParallelism bounds how many read-only calls run at once. It is a small number on
// purpose: these are file reads on one disk, and the win comes from overlapping the latency,
// not from a hundred goroutines contending for the same directory.
const readParallelism = 4

// startTool writes the call's pending record and tells the window the call exists. The record
// it returns is what finishTool updates, so the row keeps the time it was created at.
//
// A card that appears only when the result does is a card that arrives without warning in the
// middle of a long tool round; the pending row is what puts it on screen with "running" on it.
func (e *Engine) startTool(chatID string, row store.Message, call llm.ToolCall) store.ToolCallRecord {
	record := store.ToolCallRecord{
		ID:        call.ID,
		MessageID: row.ID,
		ChatID:    chatID,
		Name:      call.Name,
		ArgsJSON:  call.Arguments,
		Status:    store.ToolPending,
		CreatedAt: time.Now(),
	}
	e.persist(chatID, uimsg.Errorf("chat.thingToolCall"), e.Store.UpsertToolCall(record))
	e.emit(events.Tool, map[string]any{"chatId": chatID, "toolCall": record})
	return record
}

// executeCall runs one call and times it, and writes nothing.
func (e *Engine) executeCall(ctx context.Context, chatID string, row store.Message, call llm.ToolCall, turn tools.TurnRef) toolOutcome {
	start := time.Now()
	result, err := e.executeTool(ctx, chatID, row.ID, call, turn)
	return toolOutcome{result: result, err: err, ms: time.Since(start).Milliseconds(), ran: true}
}

// finishTool records what a call produced: the status, the two sizes, the text the model
// reads, and the trace line. It is the half that must stay in call order.
func (e *Engine) finishTool(ctx context.Context, chatID string, row store.Message, call llm.ToolCall, record store.ToolCallRecord, out toolOutcome, turn tools.TurnRef) {
	execErr := out.err
	output := out.result.Text
	record.DurationMs = out.ms

	// The tool's name, how long it took and how much it returned — the three things
	// that explain a slow or empty round. The result itself stays out of the trace.
	ok := execErr == nil
	toolEvent := trace.Event{
		Event: trace.EvToolCall, Turn: turn.Turn, Chat: chatID, Message: row.ID,
		Tool: call.Name, MS: record.DurationMs, Bytes: int64(len(output)), OK: &ok,
	}
	// How a read was shaped, when the tool said: the phase field is the only place this can go
	// without adding one, and it is what makes "did the model reach for the outline, or read
	// everything anyway?" countable after real use rather than an opinion. A word from a
	// closed set, so nothing the model wrote travels with it.
	if out.result.Shape != "" {
		toolEvent.Phase = out.result.Shape
	}
	if execErr != nil {
		toolEvent.Level = trace.LevelError
		toolEvent.Kind = trace.KindOf(execErr)
	}
	e.Trace.Record(toolEvent)

	// A tool that produced a picture filed it as an attachment of the message
	// that asked for it, and the frontend renders a message's attachments — so it
	// has to be told they changed. Emitting only on success is deliberate: a call
	// that failed wrote nothing, and a refresh that finds nothing new is a repaint
	// for no reason.
	if execErr == nil && call.Name == tools.ToolGenerateImage {
		e.emit(events.Attachments, map[string]any{"chatId": chatID})
	}

	summary := out.result.Summary
	switch {
	case execErr == nil:
		record.Status = store.ToolOK
	case errors.Is(execErr, tools.ErrDenied):
		// The user said no. The call is recorded as a decision rather than a fault, and
		// the sentence the model reads is written to stop it asking again — a declined
		// change that is retried every round is a loop the user has to escape by
		// stopping the turn, which is a worse outcome than the change not being made.
		record.Status = store.ToolDenied
		summary = nil
		output = fmt.Sprintf("Nicht ausgeführt: %s Die Änderung wurde nicht vorgenommen; frage nicht "+
			"erneut danach. Wenn sie nötig ist, beschreibe, was du ändern wolltest und warum, und "+
			"überlasse dem Nutzer die Entscheidung.", uimsg.Sentence(execErr))
	default:
		record.Status = store.ToolError
		// The card translates the code; the model gets the sentence the tool wrote for
		// it, because a payload is not something it can correct a call from. This is the
		// one place a message has two audiences, and uimsg carries both.
		record.Error = execErr.Error()
		summary = nil
		output = fmt.Sprintf("Tool error: %s", uimsg.Sentence(execErr))
	}
	record.ResultJSON = resultJSON(output, summary)
	e.persist(chatID, uimsg.Errorf("chat.thingToolCall"), e.Store.UpsertToolCall(record))
	e.emit(events.Tool, map[string]any{"chatId": chatID, "toolCall": record})

	// The condensation happens after the record: the tool card keeps what the tool
	// actually returned, while the message the model reads — and the one every later
	// turn replays — holds what it was given instead. Storing the summary as the
	// result would hide the page from the user; storing the page in the message is
	// the cost this exists to avoid.
	condensed := output
	condensedByModel := false
	if execErr == nil {
		normalized := call
		normalized.Arguments = tools.NormalizeArguments(call.Name, call.Arguments)
		condensed, condensedByModel = e.condenseToolOutput(ctx, chatID, normalized, output, turn, out.result.DocumentID)
	}
	// The summary is what the model read, so the page counts as read and a repeat request
	// for it is answered from the summary rather than paid for again.
	if condensedByModel && call.Name == tools.ToolScrapeURL {
		normalized := call
		normalized.Arguments = tools.NormalizeArguments(call.Name, call.Arguments)
		e.condensations().add(condensedIdentity(chatID, normalized, output))
	}
	// What the result cost and what of it the model actually reads is what makes the
	// condensation visible: without it the feature is indistinguishable from a page
	// that happened to be short. Both numbers are measured on the strings that travel —
	// the tool's own output and the exact text handed to the model — so a result the second
	// model shortened is reported as two sizes and one it left alone as one.
	//
	// The card is re-emitted rather than only stored: it was drawn before the second
	// model ran, and a count that appeared only after reopening the chat would be a
	// number the reader had to go looking for.
	if execErr == nil {
		record.SourceTokens = llm.EstimateTokens(output)
		record.ContextTokens = llm.EstimateTokens(condensed)
		record.Condensed = condensedByModel
		e.persist(chatID, uimsg.Errorf("chat.thingToolCall"), e.Store.UpsertToolCall(record))
		e.emit(events.Tool, map[string]any{"chatId": chatID, "toolCall": record})
	}
	e.appendToolResult(chatID, call, condensed, record.Status)
}

// runRound executes every call the model asked for in one round.
//
// The pending cards are written first, in the model's order, and then the calls run: the
// read-only ones together, because they touch nothing and each costs a disk wait, and then —
// after the last of them — the ones that need an answer, one after another, because each of
// those is a person reading a diff and two questions at once is a race for the same attention.
// Finishing is back in call order, so the transcript reads the way the model wrote it however
// the work overlapped.
func (e *Engine) runRound(ctx context.Context, chatID string, row store.Message, calls []llm.ToolCall, turn tools.TurnRef) error {
	records := make([]store.ToolCallRecord, len(calls))
	for i, call := range calls {
		records[i] = e.startTool(chatID, row, call)
	}

	outcomes := make([]toolOutcome, len(calls))
	var readers sync.WaitGroup
	slots := make(chan struct{}, readParallelism)
	for i, call := range calls {
		if tools.NeedsApproval(call.Name) {
			continue
		}
		readers.Add(1)
		slots <- struct{}{}
		go func(index int, c llm.ToolCall) {
			defer readers.Done()
			defer func() { <-slots }()
			outcomes[index] = e.executeCall(ctx, chatID, row, c, turn)
		}(i, call)
	}
	// The reads are finished before the gated calls start, and that is a correctness rule rather
	// than a tidiness one: every guarded tool invalidates what the chat remembers about files —
	// a command forgets all of it, `gofmt -w .` being why — so a read still running beside one
	// could remember a stamp for a file the command had just rewritten, and the next read of it
	// in this turn would answer "unchanged". It is also what the model meant: a round that runs
	// `gofmt -w .` and then reads a file expects the formatted text, not a race.
	readers.Wait()
	cancelled := false
	for i, call := range calls {
		if !tools.NeedsApproval(call.Name) {
			continue
		}
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		outcomes[i] = e.executeCall(ctx, chatID, row, call, turn)
	}

	// Finishing happens in call order whatever finished first, and a call that never ran is
	// written as cancelled: the assistant message already claims it, and a backend rejects a
	// history with a tool call that has no result at all.
	for i := range calls {
		if outcomes[i].ran {
			e.finishTool(ctx, chatID, row, calls[i], records[i], outcomes[i], turn)
			continue
		}
		e.cancelRemainingCalls(chatID, row, calls[i:i+1], 0)
	}
	if cancelled {
		return ctx.Err()
	}
	return nil
}

// runTool runs one call end to end. It is runRound for a single call, and it stays because a
// caller with one call in hand should not have to build a slice to say so.
func (e *Engine) runTool(ctx context.Context, chatID string, row store.Message, call llm.ToolCall, turn tools.TurnRef) {
	record := e.startTool(chatID, row, call)
	e.finishTool(ctx, chatID, row, call, record, e.executeCall(ctx, chatID, row, call, turn), turn)
}

// executeTool runs one tool call. The requesting message id travels with the
// call in the context, because that is what lets a tool which creates an
// attachment — generate_image is the only one — link it to the turn that asked
// for it. A field on the shared Service would be wrong: two chats can run turns
// at once, and the tool service is one value for the whole app.
func (e *Engine) executeTool(ctx context.Context, chatID, messageID string, call llm.ToolCall, turn tools.TurnRef) (tools.Result, error) {
	if e.Tools == nil {
		return tools.Result{}, uimsg.Detailf("chat.noTools", "no tools are available")
	}
	// The turn's backend and model travel with the call beside the message id, and so does
	// the call's own id: a tool that needs them must not read them from a field two
	// concurrent chats would share. The confirmation is the second reader — its answer comes
	// back naming the call whose buttons were pressed, which is how several waiting calls
	// stay told apart.
	ctx = tools.WithToolCall(tools.WithTurn(tools.WithCallingMessage(ctx, messageID), turn), call.ID)
	// A running command is the one tool whose result is minutes away and whose progress is
	// worth watching, so its output is reported as it arrives rather than only when it is
	// done. Told here, per call, rather than set on the service: it names the call the
	// window should draw the text on, and two chats can run commands at once.
	//
	// Only the terminal streams. A read answers once, and a reporter on every call would be
	// a channel nothing writes to.
	if call.Name == tools.ToolRunCommand {
		ctx = tools.WithCommandOutput(ctx, func(text string) {
			e.emit(events.ToolOutput, map[string]any{
				"chatId":     chatID,
				"toolCallId": call.ID,
				"text":       text,
			})
		})
	}
	return e.Tools.ExecuteWithSummary(ctx, chatID, call.Name, call.Arguments)
}

// cancelRemainingCalls writes a cancelled tool result for every call from index
// onwards. Without this, stopping a generation mid-tool leaves an assistant
// message referencing tool calls that never produced a result, and the next
// request would be rejected by the backend.
func (e *Engine) cancelRemainingCalls(chatID string, row store.Message, calls []llm.ToolCall, from int) {
	for i := from; i < len(calls); i++ {
		call := calls[i]
		record := store.ToolCallRecord{
			ID:         call.ID,
			MessageID:  row.ID,
			ChatID:     chatID,
			Name:       call.Name,
			ArgsJSON:   call.Arguments,
			ResultJSON: resultJSON(cancelledToolOutput, nil),
			Status:     store.ToolCancelled,
			CreatedAt:  time.Now(),
		}
		e.persist(chatID, uimsg.Errorf("chat.thingCancelledCall"), e.Store.UpsertToolCall(record))
		e.emit(events.Tool, map[string]any{"chatId": chatID, "toolCall": record})
		e.appendToolResult(chatID, call, cancelledToolOutput, store.ToolCancelled)
	}
}

const cancelledToolOutput = "Der Nutzer hat die Generierung abgebrochen. Dieses Tool wurde nicht ausgeführt."

// appendToolResult persists a tool result as a message so the next iteration of
// the loop sees it.
func (e *Engine) appendToolResult(chatID string, call llm.ToolCall, output, status string) {
	msg, err := e.Store.AppendMessage(store.Message{
		ID:         newID(),
		ChatID:     chatID,
		Role:       string(llm.RoleTool),
		Content:    output,
		Name:       call.Name,
		ToolCallID: call.ID,
		Status:     status,
		CreatedAt:  time.Now(),
	})
	if err != nil {
		// Not a cosmetic failure: the assistant message that asked for this tool is
		// already stored, so losing the result leaves a tool call without an answer
		// and every later request in this chat is rejected by the backend.
		e.persist(chatID, uimsg.Errorf("chat.thingToolResult"), err)
		return
	}
	e.emit(events.Message, map[string]any{"chatId": chatID, "message": msg})
}

func resultJSON(output string, summary *tools.Summary) string {
	payload := map[string]any{"content": output}
	// The window's half travels beside the model's rather than replacing it: the card shows a
	// translated sentence and keeps the exact text, so a person can read the summary at a
	// glance and still check what the turn was handed.
	if summary != nil && summary.Code != "" {
		payload["summary"] = summary
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// --- streaming -------------------------------------------------------------

// consume reads the stream, emits batched deltas to the UI, and accumulates the
// reply. Batching keeps a fast local model at 60+ tokens/s from flooding the
// webview with one event per token.
// The channel parameter is named stream rather than events so it cannot shadow
// the events package that names the payloads emitted from here.
func (e *Engine) consume(ctx context.Context, chatID, messageID string,
	stream <-chan llm.StreamEvent) (text, reasoning string, calls []llm.ToolCall,
	stats *llm.GenerationStats, usage *llm.Usage, err error) {

	const (
		flushInterval = 50 * time.Millisecond
		flushChars    = 200
	)

	var (
		// shown is how much of the visible answer has already been sent. The deltas carry
		// `tools.VisibleText(text)` rather than the raw stream: a local model writes its
		// tool call into the reply as markup, and the window used to print that template
		// for as long as the round took, even though the stored reply never contains it.
		shown        int
		reasoningBuf strings.Builder
		lastFlush    = time.Now()
		// queued marks a peer request that was told it is waiting. The first token that
		// arrives is what ends that wait, and the line has to go with it: a "waiting for
		// the peer" sentence beside text that is already streaming is a contradiction.
		queued bool
	)

	flush := func(force bool) {
		visible := tools.VisibleText(text)
		if shown > len(visible) {
			shown = len(visible)
		}
		pending := len(visible) - shown
		if pending == 0 && reasoningBuf.Len() == 0 {
			return
		}
		if !force && pending < flushChars && time.Since(lastFlush) < flushInterval {
			return
		}
		if pending > 0 {
			e.emit(events.Delta, map[string]any{
				"chatId": chatID, "messageId": messageID, "text": visible[shown:],
			})
			shown = len(visible)
		}
		if reasoningBuf.Len() > 0 {
			e.emit(events.Reasoning, map[string]any{
				"chatId": chatID, "messageId": messageID, "text": reasoningBuf.String(),
			})
			reasoningBuf.Reset()
		}
		lastFlush = time.Now()
	}

	for ev := range stream {
		switch ev.Type {
		case llm.EventQueued:
			queued = true
			e.emitQueued(chatID, ev.Text)
		case llm.EventDelta:
			if queued {
				e.emitStatus(chatID, "idle")
				queued = false
			}
			text += ev.Text
			flush(false)
		case llm.EventReasoning:
			if queued {
				e.emitStatus(chatID, "idle")
				queued = false
			}
			reasoning += ev.Text
			reasoningBuf.WriteString(ev.Text)
			flush(false)
		case llm.EventToolCall:
			if ev.ToolCall != nil {
				calls = append(calls, *ev.ToolCall)
			}
		case llm.EventUsage:
			usage = ev.Usage
		case llm.EventDone:
			stats = ev.Stats
		case llm.EventError:
			err = fmt.Errorf("%s", ev.Error)
		}
	}
	// Whatever ends the wait ends it here too: a turn that fails before its first
	// token (the peer went away, the model was unshared, the queue was full) must
	// not leave "waiting for the peer" standing over an error.
	if queued {
		e.emitStatus(chatID, "idle")
	}
	flush(true)
	return text, reasoning, calls, stats, usage, err
}

func joinText(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n\n" + b
	}
}
