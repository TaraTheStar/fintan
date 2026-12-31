// SPDX-License-Identifier: AGPL-3.0-or-later

// Package agent runs the conversation loop: a person's words in, tool rounds
// until quiescent, the persona's words out.
package agent

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/bus"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// Conduct is how every persona behaves, whatever its character: what it may
// do with the tools it is handed, how it treats what it reads, and what it
// says about its own limits. A persona's character is written by its person
// and is appended to this; it does not replace it.
//
//go:embed prompt.md
var Conduct string

// Store is what the loop needs of a person's store: the messages of the
// conversations it is told about, and nothing else a person's store holds.
type Store interface {
	ConversationPersona(id string) (persona string, ended bool, err error)
	Messages(conversation string) ([]person.Message, error)
	Said(conversation string) ([]person.Message, error)
	AppendWithPictures(conversation string, m person.Message, pics []person.NewPicture) (person.Message, error)
	Picture(conversation string, number int) (person.Picture, []byte, error)
	LastMessageID(conversation string) (int64, error)
	AppendCompaction(conversation, summary string, covers int64) error
}

// Agent owns one conversation against one registry.
type Agent struct {
	client       llm.ChatClient
	registry     *tools.Registry
	store        Store
	bus          *bus.Bus
	toolCtx      *tools.Context
	maxTurns     int
	system       string
	situation    *Situation // volatile per-turn context; nil ⇒ none appended
	conversation string     // this agent's chat id: persistence key + bus tag
	persona      string     // the persona this conversation was opened under

	// contextWindow and maxTokens are the model's ceiling and this daemon's
	// output reservation, and together they are what compaction budgets against
	// (compact.go). A zero window leaves compaction off.
	contextWindow int
	// roundLeft is how many bytes of tool results the round being run may
	// still hold. See fit.
	roundLeft  int
	maxTokens  int
	compactAt  int
	modelLabel string
	// vision says the model can see. Without it every picture is a line of
	// words in the request.
	vision bool
	// looker is what the conversation's tools open pictures through. nil
	// where they cannot.
	looker *looker

	mu      sync.Mutex // serializes Submit; one turn at a time in this chat
	history []llm.Message
	// histIDs is the stored row id of each message in history, parallel to it,
	// and zero for anything that was never persisted — the synthetic compaction
	// summary at the front, and every message in a storeless conversation.
	// Compaction needs it to say which stored message its summary reaches,
	// since a summary row is appended *after* the tail it precedes and so
	// cannot name that point by its own id.
	histIDs []int64
	// pics is the pictures of the messages in history, by their row ids. It
	// holds what each is called and how large it is; the picture itself is
	// read from the store for each request and not kept here.
	pics map[int64][]person.Picture
	// lastUsage is the prompt-token count the provider reported for the last
	// request, and lastUsageAt the length of history when it was reported.
	// Together they anchor the size estimate on a real measurement: the
	// heuristic in llm.Estimate never sees the tool-definition JSON that rides
	// every request, so it reads low by however large the tool set is. Zero
	// means no measurement yet — some llama.cpp builds report no usage — and
	// the estimate falls back to counting everything by hand.
	lastUsage   int
	lastUsageAt int
	// toolDefTokens caches the estimated size of the tool definitions, which
	// are fixed for this agent's lifetime. Only the unanchored estimate needs
	// it; a provider-reported count already includes them.
	toolDefTokens int

	// meter is the last measure taken of this chat's context. It has its own
	// lock because a turn holds mu for as long as it runs, and a page asking
	// how full the context is should not wait for the answer to finish.
	meterMu sync.Mutex
	meter   Meter
	// compactRetryAfter suppresses summarisation after a failure. A summariser
	// that is failing — the endpoint is down, the model is wedged — would
	// otherwise be retried at the top of every round for the rest of the turn,
	// turning one bad call into a stall. The turn continues over budget, which
	// is a degraded context rather than a hung daemon.
	compactRetryAfter time.Time
}

// Options configures New.
type Options struct {
	Client       llm.ChatClient
	Registry     *tools.Registry
	Store        Store // nil ⇒ nothing is persisted
	Bus          *bus.Bus
	ToolCtx      *tools.Context
	MaxTurns     int    // 0 → DefaultMaxTurns
	System       string // "" → Conduct alone
	Conversation string
	// Persona is the persona the conversation was opened under. Live
	// reads it from the conversation's own row; it is carried here for the
	// situation block, not chosen here.
	Persona string
	// ContextWindow is the model's context window in tokens. 0 → compaction
	// is off and the whole conversation is replayed every turn, because there
	// is no budget to compare against.
	ContextWindow int
	// MaxTokens is the per-generation output reservation. It is subtracted
	// from the window because the reply has to fit in the same space the
	// prompt does.
	MaxTokens int
	// CompactAt is the share of the window, in percent, at which the older
	// parts are condensed. 0 → as late as the window allows.
	CompactAt int
	// ModelLabel is what the page calls the model behind Client. It is kept
	// beside each answer so the page can say which model wrote it.
	ModelLabel string
	// Vision says the model can see pictures.
	Vision bool
	// Situation supplies the volatile context appended after history on every
	// turn. nil ⇒ nothing is appended and the request is the system prompt and
	// history alone.
	Situation *Situation
}

// New builds the agent, loading prior history from the store.
func New(o Options) (*Agent, error) {
	if o.MaxTurns == 0 {
		o.MaxTurns = DefaultMaxTurns
	}
	if o.System == "" {
		o.System = Conduct
	}
	a := &Agent{
		client:        o.Client,
		registry:      o.Registry,
		store:         o.Store,
		bus:           o.Bus,
		toolCtx:       o.ToolCtx,
		maxTurns:      o.MaxTurns,
		system:        o.System,
		situation:     o.Situation,
		conversation:  o.Conversation,
		persona:       o.Persona,
		contextWindow: o.ContextWindow,
		maxTokens:     o.MaxTokens,
		compactAt:     o.CompactAt,
		modelLabel:    o.ModelLabel,
		vision:        o.Vision,
		pics:          map[int64][]person.Picture{},
	}
	a.see()
	a.keepWords()
	if a.store != nil {
		stored, err := a.store.Messages(a.conversation)
		if err != nil {
			return nil, err
		}
		for _, m := range stored {
			a.history = append(a.history, fromStored(m))
			a.histIDs = append(a.histIDs, m.ID)
			if len(m.Pictures) > 0 {
				a.pics[m.ID] = m.Pictures
			}
		}
	}
	a.measure()
	return a, nil
}

// Submit runs one user message to quiescence. It blocks; the daemon calls it
// from a goroutine and watches the bus, where the reply arrives, so Submit
// reports only whether the turn completed.
func (a *Agent) Submit(ctx context.Context, text string, pics ...person.NewPicture) error {
	_, err := a.Once(ctx, text, pics...)
	return err
}

// Once runs one message, and any pictures sent with it, to quiescence and
// returns the final assistant text.
func (a *Agent) Once(ctx context.Context, text string, pics ...person.NewPicture) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	// The person's message is persisted before anything is published or
	// asked of the model. If the conversation was ended while this turn
	// waited its place, the message is refused here and nothing else
	// happens: no event, no model call, no tool.
	kept, err := a.appendWith(llm.Message{Role: "user", Content: text}, nil, pics)
	if err != nil {
		return "", a.fail(err)
	}
	a.publish(bus.KindUserMessage, map[string]any{"text": text, "pictures": PicturesOut(kept)})

	// How long the turn took and how many tools it used go out with its
	// end, so a page that joined late, or lost its connection for a while,
	// can still say the turn finished and what it amounted to. A turn that
	// was stopped or failed ends without them.
	began, used := time.Now(), 0
	a.looker.begin()

	for turn := 0; turn < a.maxTurns; turn++ {
		// Before the request, not after the submission: a single message can
		// open dozens of rounds of tool calls, and a tool returning a page
		// each time will walk into the window without another word from the
		// person. Checking here is what protects a long *run*, not just a
		// long *conversation*.
		a.maybeCompact(ctx)

		content, calls, finish, err := a.oneTurn(ctx, false)
		if err != nil && errors.Is(ctx.Err(), context.Canceled) {
			// Stopped by its person. What was written so far is theirs to
			// keep, and nothing it was about to do is done.
			return "", a.stopped("person", content, ctx.Err())
		}
		if err != nil {
			return "", a.fail(err)
		}
		if finish == llm.FinishRepetition {
			// The model was going round in circles and the client cut it
			// off. Whatever it called for in that state is not run.
			return "", a.stopped("repeating", content, ErrRepeating)
		}
		if err := a.append(llm.Message{Role: "assistant", Content: content, ToolCalls: calls}); err != nil {
			return "", a.fail(err)
		}
		if len(calls) == 0 {
			a.publish(bus.KindAssistantDone, map[string]any{"text": content})
			a.publish(bus.KindTurnDone, map[string]any{"tools": used, "ms": time.Since(began).Milliseconds()})
			return content, nil
		}
		a.roundLeft = 2 * ResultBudget(a.contextWindow, a.budget())
		for i, call := range calls {
			// A turn that was stopped does not go on to act. Without this a
			// tool that never looks at its context, remember or remind,
			// would still write after its person ended the conversation.
			if err := ctx.Err(); err != nil {
				a.notRun(calls[i:])
				if errors.Is(err, context.Canceled) {
					return "", a.stopped("person", "", err)
				}
				return "", a.fail(err)
			}
			if err := a.runTool(ctx, call); err != nil {
				return "", a.fail(err)
			}
			used++
		}
	}
	return a.windUp(ctx)
}

// DefaultMaxTurns is how many model calls one message may run to before the
// turn is wound up. It is a backstop, not a judgement that the work is done:
// a model looping inside one answer is cut off by the client's loop guard,
// and its person can stop a turn at any time. What it bounds is a model that
// keeps finding something else to look at, which holds the one model call
// the household shares.
const DefaultMaxTurns = 100

// ErrOutOfRounds is returned for a turn that used every round it was allowed
// and was wound up before its work was done.
var ErrOutOfRounds = errors.New("the turn used every tool round it was allowed")

// windUpNote is put to the model, with no tools offered, once a turn has used
// its rounds.
const windUpNote = "You have used every tool call this message allows, and no more can be made. " +
	"Tell your person, briefly, what you have done so far, what is left, and that they can say to go on. " +
	"Do not call a tool."

// windUp ends a turn that ran out of rounds with an answer rather than an
// error. Everything the tools returned is already in the conversation, so
// the person's next message carries on from where this stopped; what they
// need from this turn is to know where that is.
func (a *Agent) windUp(ctx context.Context) (string, error) {
	a.maybeCompact(ctx)
	content, _, finish, err := a.oneTurn(ctx, true)
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return "", a.stopped("person", content, ctx.Err())
	}
	if err != nil {
		return "", a.fail(err)
	}
	if finish == llm.FinishRepetition {
		return "", a.stopped("repeating", content, ErrRepeating)
	}
	if strings.TrimSpace(content) != "" {
		// Any call the model wrote anyway is dropped: a call kept without
		// its result is one a model server refuses on every later turn.
		if err := a.append(llm.Message{Role: "assistant", Content: content}); err != nil {
			return "", a.fail(err)
		}
		a.publish(bus.KindAssistantDone, map[string]any{"text": content})
	}
	// Like any turn cut short, it does not claim to have finished: the
	// work it was doing is not done.
	a.publish(bus.KindStopped, map[string]any{"reason": "rounds"})
	a.publish(bus.KindTurnDone, map[string]any{})
	return content, ErrOutOfRounds
}

// notRun answers each call a stopped turn never made. The message that asked
// for them is already kept, and a model server that matches every call to
// its result refuses a conversation holding one without the other, on that
// turn and on every one after it. An answer that says nothing was done is
// also the truth the model needs if the conversation goes on.
func (a *Agent) notRun(calls []llm.ToolCall) {
	for _, call := range calls {
		// A conversation ended to stop it takes no more messages, and then
		// has no later turn for the pairing to matter to.
		_ = a.append(llm.Message{Role: "tool", ToolCallID: call.ID, Name: call.Function.Name,
			Content: "not run: the turn was stopped before this call was made"})
	}
}

// ErrRepeating is returned for a turn cut short because the model's output
// had collapsed into repeating itself.
var ErrRepeating = errors.New("the model began repeating itself and was stopped")

// stopped closes a turn that was cut short on purpose. It is not a failure
// to report: the page is told the turn was stopped and why, and what the
// model had written is kept as its answer.
func (a *Agent) stopped(reason, partial string, err error) error {
	if strings.TrimSpace(partial) != "" {
		// A conversation ended to stop it takes no more messages; the
		// partial answer is then simply not kept.
		if a.append(llm.Message{Role: "assistant", Content: partial}) == nil {
			a.publish(bus.KindAssistantDone, map[string]any{"text": partial})
		}
	}
	a.publish(bus.KindStopped, map[string]any{"reason": reason})
	a.publish(bus.KindTurnDone, map[string]any{})
	return err
}

// fail closes a turn that could not finish: whoever is watching is told why
// and that the turn is over, so a page never waits on one that died.
func (a *Agent) fail(err error) error {
	message := err.Error()
	if errors.Is(err, ErrNotKept) {
		// What the disk said names files on the box. It is for the log.
		message = ErrNotKept.Error()
	}
	if te := (*llm.FirstTokenTimeoutError)(nil); errors.As(err, &te) {
		// The person sees a turn that never started. What they can do is
		// try again, and what is wrong is for whoever looks after the box.
		message = fmt.Sprintf("The model server sent nothing back in %s, so this was given up. Try again; if it keeps happening, whoever looks after this box should check the model server.", waited(te.Wait))
	}
	a.publish(bus.KindError, map[string]any{"message": message})
	a.publish(bus.KindTurnDone, map[string]any{})
	return err
}

// oneTurn streams one completion, returning accumulated text and calls. A
// last call offers no tools and tells the model why (windUp).
//
// On an error it still returns the text that had arrived, so that a turn its
// person stopped keeps what was written.
func (a *Agent) oneTurn(ctx context.Context, last bool) (content string, calls []llm.ToolCall, finish string, err error) {
	msgs := make([]llm.Message, 0, len(a.history)+2)
	msgs = append(msgs, llm.Message{Role: "system", Content: a.system})
	msgs = append(msgs, a.replay()...)
	// The situation goes *after* the conversation, not into the system prompt
	// above it. Both placements reach the model, but only this one leaves the
	// prefix — prompt plus history — byte-identical from turn to turn, and a
	// prefix that changes every turn is one a provider's cache cannot reuse.
	// The model is typically a local llama.cpp whose KV cache is the
	// difference between a reply in seconds and a reply in a minute, so a
	// clock in the system prompt would cost the whole conversation's cache to
	// report the time. It is also why this is built here rather than appended
	// to history: nothing volatile is persisted, so yesterday's clock never
	// comes back out of the store as though it were current.
	if block := a.situation.Block(a.persona); block != "" {
		msgs = append(msgs, llm.Message{Role: "system", Content: block})
	}
	if last {
		msgs = append(msgs, llm.Message{Role: "system", Content: windUpNote})
	}

	var text strings.Builder
	req := llm.ChatRequest{Messages: msgs}
	if a.registry != nil && !last {
		req.Tools = a.registry.ToolDefs()
	}
	for ev, err := range llm.Stream(ctx, a.client, req) {
		if err != nil {
			return text.String(), nil, "", err
		}
		switch ev.Type {
		case llm.EventTextDelta:
			text.WriteString(ev.Text)
			a.publish(bus.KindAssistantDelta, map[string]any{"text": ev.Text})
		case llm.EventReasoningDelta:
			// Shown as it arrives and kept nowhere.
			a.publish(bus.KindReasoningDelta, map[string]any{"text": ev.Text})
		case llm.EventDone:
			finish = ev.FinishReason
			if t := ev.Timings; t != nil {
				a.publish(bus.KindTimings, map[string]any{
					"first_ms": t.FirstChunk.Milliseconds(), "total_ms": t.Elapsed.Milliseconds(),
					"reported": t.Reported, "read": t.PromptTokens, "reused": t.CachedTokens,
					"read_ms": t.PromptTime.Milliseconds(), "wrote": t.OutputTokens, "wrote_ms": t.OutputTime.Milliseconds(),
				})
			}
		case llm.EventToolCallComplete:
			calls = append(calls, ev.ToolCalls...)
		case llm.EventUsage:
			// The provider's own count of this prompt, which is the only
			// number that includes the tool-definition JSON and whatever
			// framing the server adds. Anchoring on it costs nothing — the
			// event already arrives — and is the difference between a budget
			// that tracks the real prompt and one that reads low by the size
			// of the tool set. EffectiveInputTokens normalises the
			// cache-accounting divergence between providers; an endpoint that
			// reports nothing leaves the anchor at zero and the estimate falls
			// back to counting by hand.
			//
			// lastUsageAt is a length of *history*, not of the request: the
			// system prompt, the situation block and the tool definitions are
			// rebuilt every turn and are already inside the reported figure.
			// History does not move during a turn — oneTurn runs under the
			// same lock that serialises appends — so this is the length the
			// request was built from.
			if u := ev.Usage; !u.Empty() {
				a.lastUsage = u.EffectiveInputTokens()
				a.lastUsageAt = len(a.history)
			}
		}
	}
	return text.String(), calls, finish, nil
}

// runTool executes one call and appends what came of it, with any pictures
// it opened. Tool failures become tool-role messages, not errors: the model
// gets to read the failure and decide what to do about it. An error is
// append's: the conversation is over.
func (a *Agent) runTool(ctx context.Context, call llm.ToolCall) error {
	name := call.Function.Name
	a.publish(bus.KindToolStart, map[string]any{"name": name, "arg": summarizeArgs(call.Function.Arguments)})
	output, ok := a.invoke(ctx, call)
	again, fresh := a.looker.take()
	if !ok {
		again, fresh = nil, nil
	}
	m := llm.Message{Role: "tool", Content: output, ToolCallID: call.ID, Name: name}
	kept, err := a.appendWith(m, again, fresh)
	if errors.Is(err, ErrNotKept) {
		// The model is told there is nothing to see, and not left with a
		// result that says there is.
		output, ok = "error: the box could not keep that picture, so it cannot be shown", false
		m.Content = output
		kept, err = a.appendWith(m, nil, nil)
	}
	a.publish(bus.KindToolEnd, map[string]any{"name": name, "ok": ok, "output": clip(output, 400), "pictures": PicturesOut(kept)})
	return err
}

func (a *Agent) invoke(ctx context.Context, call llm.ToolCall) (string, bool) {
	// Looked up in the same registry the offer came from, so a tool the
	// model names without being offered it is "no such tool" rather than run.
	if a.registry == nil {
		return fmt.Sprintf("no such tool %q", call.Function.Name), false
	}
	tool, found := a.registry.Get(call.Function.Name)
	if !found {
		return fmt.Sprintf("no such tool %q", call.Function.Name), false
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return fmt.Sprintf("malformed arguments: %v", err), false
	}
	res, err := tool.Run(ctx, args, a.toolCtx)
	if err != nil {
		return fmt.Sprintf("error: %v", err), false
	}
	return a.fit(res.LLMOutput), true
}

// fit cuts one tool result down to what ResultBudget allows and says so.
//
// A result is stored before the next model call and compaction keeps the
// newest messages whole, so one that is larger than the window would fail
// that call and every retry after it. ResultBudget says what share it gets.
func (a *Agent) fit(output string) string {
	limit := ResultBudget(a.contextWindow, a.budget())
	if limit <= 0 {
		return output
	}
	// One round's results share twice what one may hold. A model may ask
	// for many things at once, and each held only to its own share would
	// together fill the window in a single round, with condensing unable to
	// help: the newest rounds are the ones it leaves whole.
	shared := a.roundLeft < limit
	if shared {
		limit = a.roundLeft
	}
	if len(output) <= limit {
		a.roundLeft -= len(output)
		return output
	}
	if shared && limit < minResultShown {
		a.roundLeft = 0
		return fmt.Sprintf("[not shown: %d bytes, and the other results asked for at the same time already fill what one round may hold. Ask for this one again, by itself]", len(output))
	}
	a.roundLeft -= limit
	return strings.ToValidUTF8(output[:limit], "") +
		fmt.Sprintf("\n\n[cut here: %d of %d bytes shown, the most this result may hold]", limit, len(output))
}

// minResultShown is the least of a result worth showing cut. Below it the
// model is told to ask again, since a few lines of a long page read as the
// whole of a short one.
const minResultShown = 1024

// ResultBudget is how many bytes one tool result may hold for a model with
// the given window in tokens, or zero when the window is not known. A tool
// that returns something long in parts is told it, so that its parts fit
// and are never cut here.
//
// budget is the size in tokens at which the conversation is condensed. One
// result is held to about an eighth of it, at four bytes to a token.
//
// An eighth, because condensing clears old tool output but always leaves the
// newest few rounds whole (reclaimProtectTail). At a quarter each, those
// rounds alone add up to the whole level, and a long read in parts sits at
// or over it for as long as it goes on. At an eighth they come to half.
//
// The limit is in bytes and the budget in tokens, so half the budget in bytes
// is the eighth. Three quarters of the window in bytes, about three
// sixteenths of it in tokens, is the ceiling when there is no budget to hold
// to, as when condensing is off.
//
// Whatever the window, a result is never more than maxResult.
func ResultBudget(contextWindow, budget int) int {
	if contextWindow <= 0 {
		return 0
	}
	limit := contextWindow * 3 / 4
	if budget > 0 && budget/2 < limit {
		limit = budget / 2
	}
	return min(limit, maxResult)
}

// maxResult is the most bytes one tool result may hold however large the
// window is. A share of the window says what fits, and not how long it takes
// to read: on a small machine a window of a million tokens has room for a
// result that keeps its person waiting for minutes.
const maxResult = 32 * 1024

// append adds to in-memory history and persists.
//
// It returns an error only when the conversation has been ended. That is the
// one persistence failure the turn must stop for: a finished conversation is
// read-only, and a turn that carried on in memory would be answering into
// something its person has closed. The message is not kept in that case.
// Any other failed write is reported and the turn continues, because a reply
// the person is waiting on is worth more than a transcript with no gap.
//
// histIDs is kept in step with history whether or not the write lands: a
// message that failed to persist, or one in a storeless conversation, gets a
// zero id. The two slices staying the same length is what lets compaction
// index one by the other without a bounds check at every use.
func (a *Agent) append(m llm.Message) error {
	_, err := a.appendWith(m, nil, nil)
	return err
}

// ErrNotKept is returned for a message whose pictures could not be written
// down.
var ErrNotKept = errors.New("the box could not keep the pictures, so the message was not sent")

// appendWith is append for a message that holds pictures: some the
// conversation has already, some new. A message whose new pictures cannot be
// kept is not appended at all, since it is from the store that the model is
// shown them.
func (a *Agent) appendWith(m llm.Message, again []person.Picture, pics []person.NewPicture) ([]person.Picture, error) {
	if a.store == nil {
		a.history = append(a.history, m)
		a.histIDs = append(a.histIDs, 0)
		return nil, nil
	}
	sm := person.Message{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID, Name: m.Name, Pictures: again}
	if m.Role == "assistant" {
		sm.Model = a.modelLabel
	}
	if len(m.ToolCalls) > 0 {
		raw, err := json.Marshal(m.ToolCalls)
		if err == nil {
			sm.ToolCalls = raw
		}
	}
	kept, err := a.store.AppendWithPictures(a.conversation, sm, pics)
	if errors.Is(err, person.ErrEnded) || errors.Is(err, person.ErrNotFound) {
		return nil, err
	}
	if err != nil && len(pics) > 0 {
		return nil, fmt.Errorf("%w: %v", ErrNotKept, err)
	}
	if err != nil {
		a.publish(bus.KindError, map[string]any{"message": "persist message: " + err.Error()})
	}
	a.history = append(a.history, m)
	a.histIDs = append(a.histIDs, kept.ID)
	if len(kept.Pictures) > 0 {
		a.pics[kept.ID] = kept.Pictures
	}
	return kept.Pictures, nil
}

// publish tags every event with this agent's conversation, so a page showing
// one chat renders only its stream.
func (a *Agent) publish(kind string, data any) {
	if a.bus == nil {
		return
	}
	switch kind {
	case bus.KindTurnDone, bus.KindCompacted, bus.KindCleared:
		// These are the moments the context changes size for good: a turn
		// has added to it, or a compaction or a clear has taken from it.
		// The measure goes out first, so a page hearing the turn is over
		// already has the figure that goes with it.
		m := a.measure()
		a.bus.PublishFor(a.conversation, bus.KindContext, map[string]any{
			"used": m.Used, "limit": m.Limit, "window": m.Window,
		})
	}
	a.bus.PublishFor(a.conversation, kind, data)
}

// Meter is how much of the model's window a chat fills. Limit is where the
// older parts are condensed without being asked; it and Window are zero when
// no window is configured, which is compaction being off.
type Meter struct {
	Used   int
	Limit  int
	Window int
}

// measure takes the context's size now and keeps it for Meter. It reads the
// history, so it is called by whoever holds the turn lock, or before the
// Agent is shared.
func (a *Agent) measure() Meter {
	m := Meter{Used: a.used(), Limit: a.budget()}
	if m.Limit > 0 {
		m.Window = a.contextWindow
	}
	a.meterMu.Lock()
	a.meter = m
	a.meterMu.Unlock()
	return m
}

// Meter reports the last measure taken. During a turn it is the figure from
// before the turn began; the next one arrives on the bus when the turn ends.
func (a *Agent) Meter() Meter {
	a.meterMu.Lock()
	defer a.meterMu.Unlock()
	return a.meter
}

func fromStored(m person.Message) llm.Message {
	out := llm.Message{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID, Name: m.Name}
	if len(m.ToolCalls) > 0 {
		var calls []llm.ToolCall
		if json.Unmarshal(m.ToolCalls, &calls) == nil {
			for i := range calls {
				if calls[i].Type == "" {
					calls[i].Type = "function"
				}
			}
			out.ToolCalls = calls
		}
	}
	return out
}

// summarizeArgs reduces a call's arguments to the one line a reader wants: the
// thing the call is *about*. It is what a tool card shows in its parentheses.
//
// The keys are the arguments that name a target, ordered so the most specific
// wins when a tool takes several. Anything else falls back to the clipped raw
// JSON, which is ugly but never wrong.
func summarizeArgs(raw string) string {
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return clip(raw, 80)
	}
	for _, key := range []string{"url", "query", "title", "body"} {
		if v, ok := m[key].(string); ok {
			return clip(v, 80)
		}
	}
	return clip(raw, 80)
}

// clip shortens s to at most n bytes without cutting a character in half.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// waited says a length of time the way a person would: "10 minutes", "90
// seconds".
func waited(d time.Duration) string {
	switch {
	case d >= time.Minute && d%time.Minute == 0:
		if d == time.Minute {
			return "a minute"
		}
		return fmt.Sprintf("%d minutes", d/time.Minute)
	case d >= time.Second:
		return fmt.Sprintf("%d seconds", d/time.Second)
	}
	return d.String()
}
