// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/bus"
)

// Compaction — keeping the replayed conversation inside the model's window.
//
// Replaying the whole transcript on every turn is fine right up until it is
// not: a local llama.cpp's window is a hard
// ceiling, so a long-lived chat does not degrade, it stops. This file is the
// two things that keep it under the ceiling, cheapest first:
//
//  1. **Reclaim.** Old tool outputs are replaced with one line saying what the
//     call was and how much it returned, and old pictures with one line each.
//     No model call, and it is usually enough — a chat's bulk is tool output,
//     not conversation.
//  2. **Summarise.** If reclaim was not enough, the older turns are collapsed
//     into a single summary and the recent ones kept verbatim.
//
// The order matters and is not an optimisation: reclaim shrinks what the
// summariser has to read, so running it first makes the summary both cheaper
// and better. Most crossings never reach step 2.

const (
	// summaryRatio is the share of the compacted block the summary may spend.
	// Proportional rather than fixed because the amount worth writing down
	// scales with what is being written down — a fixed budget is either
	// wasteful on a short block or a straitjacket on a long one.
	summaryRatio = 0.20
	// summaryFloor keeps a small compaction from producing a summary too terse
	// to resume from. The ceiling is derived from the budget rather than fixed
	// — see summaryBudget.
	summaryFloor = 700

	// tailFloor is the least verbatim conversation worth keeping. Below this a
	// compaction has not left enough for the chat to read as continuous, and
	// the summary is doing all the work.
	tailFloor = 1500

	// reclaimMinBytes is the size a tool output has to reach before replacing
	// it is worth the cache invalidation. Below this the placeholder is not
	// much smaller than the output it replaces.
	reclaimMinBytes = 400
	// argShrinkChars is how much of a long string argument survives shrinking.
	// Enough to see which file or command a call was about.
	argShrinkChars = 200

	// compactCooldown is how long a failed summarisation suppresses the next
	// attempt.
	compactCooldown = 10 * time.Minute
)

// reclaimedPrefix marks a tool output this pass has already replaced, so a
// second crossing does not re-summarise a summary into nothing.
const reclaimedPrefix = "⟢ "

// summaryPreamble is what the model is told the summary *is*, and it is the
// most load-bearing prose in this file.
//
// A summary dropped into a conversation without framing reads as a live
// request. The model answers questions the summary merely reports having been
// asked, redoes work the summary says was finished, and greets the person
// again — the compaction makes the chat worse in exactly the way it was
// supposed to prevent. Every clause below is holding one of those doors shut:
// it says what happened, that this is a handoff rather than an instruction,
// that nothing described in it is outstanding, and that the live request is
// whatever comes after it.
const summaryPreamble = `[EARLIER CONVERSATION — BACKGROUND ONLY]

The turns before this point were compacted into the summary below to fit the
context window. Read it as a handoff from your earlier self: background you
already acted on, not a list of things to do.

Nothing described here is outstanding. Do not answer questions it mentions, do
not redo work it records, and do not greet or re-introduce yourself — that
already happened. The state of the world may already reflect what is described.

Your live instruction is the message that comes AFTER this summary.

`

// summariserSystem is the summariser's own prompt. It runs as a separate,
// toolless completion against the same endpoint.
const summariserSystem = `You are compacting the earlier part of a conversation so it can be dropped from the context window without losing what matters.

Write a summary under the following headings, omitting any that have no content:

## Active task
What is currently being worked on, and where it got to. If the work finished, say so.

## Decisions
Choices that were made and would be expensive to revisit, with the reason each was made.

## Facts established
Specifics discovered along the way — paths, names, values, error messages — that later turns would otherwise have to rediscover.

## Open threads
Anything genuinely unresolved.

Rules:
- Write for the assistant that continues this conversation, not for a human reader.
- Preserve specifics. A summary that says "fixed the bug" and drops which file is worthless.
- You are not shown the pictures of the conversation, only where each was. Where one mattered, say that it was sent, with its number, and keep what was said about it. Never describe one from anything else.
- Do not answer anything asked in the conversation. You are recording it, not continuing it.
- Do not invent anything not present in what you were given.
- If an earlier summary appears at the start, fold it in — the result replaces it, so anything it holds that still matters must survive into yours.`

// InputBudget is the largest prompt this agent may send before compaction
// triggers: the window, less the reply's reservation, less a margin.
//
// The margin absorbs what neither figure accounts for — the tool-definition
// JSON on an unanchored estimate, and drift on messages appended since the
// last provider-reported count. Getting it wrong in this direction costs a
// slightly early compaction; getting it wrong the other way costs the turn.
//
// A zero window returns zero, which callers read as "off". That is the state
// of any daemon whose operator has not set `[model] context_window`, and
// it replays the whole transcript every turn. A window too small to
// hold its own output reservation returns zero for the same reason: there is
// no budget to defend, and refusing to guess is better than compacting on
// every single turn.
func InputBudget(window, maxTokens int) int {
	if window <= 0 {
		return 0
	}
	margin := window / 16
	if margin < 1024 {
		margin = 1024
	}
	budget := window - maxTokens - margin
	if budget <= 0 {
		return 0
	}
	return budget
}

// TailBudget is how much conversation stays verbatim after a compaction: half
// of what the prompt is allowed to be.
//
// **Derived from the budget, not the window, and with no fixed ceiling.** An
// absolute cap is the wrong shape here, and mis-scales in the direction that
// hurts: on a 256K window a fixed 8K tail means the first compaction fires
// near 240K and discards ninety-five per cent of the conversation in one step
// — a "compaction" that loses almost everything is the failure this whole file
// exists to avoid, arrived at from the opposite side.
//
// Half the budget is the balance between the two costs. Too small a tail and
// each compaction is brutal; too large and the chat re-compacts constantly,
// paying for a model call and a whole prefix-cache invalidation each time.
// Halving means a conversation roughly doubles between compactions, whatever
// size window it is running in.
//
// The tail is measured with the message heuristic while the budget is measured
// against the provider's count, so this runs slightly under half in real
// terms. That gap sits inside the margin inputBudget already holds back.
func TailBudget(budget int) int {
	if half := budget / 2; half > tailFloor {
		return half
	}
	return tailFloor
}

// summaryBudget is what the summariser may spend: a share of the block being
// compacted, floored so it can still say something and capped relative to the
// budget so a very large compaction gets a proportionally larger summary
// instead of the same terse paragraph a small one gets.
func summaryBudget(block, budget int) int {
	ceiling := budget / 16
	if ceiling < 2000 {
		ceiling = 2000
	}
	return clamp(int(float64(block)*summaryRatio), summaryFloor, ceiling)
}

// clamp bounds v to [lo, hi].
func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// Budget is InputBudget brought down to compactAt percent of the window, when
// that is set and lower.
//
// InputBudget is the latest a conversation can be condensed and still fit.
// Condensing earlier is a choice its box may make: a prompt near the window
// is slow on a small machine, a model reads the middle of a very long context
// less well than the ends, and a summary written with room to spare is a
// better one.
func Budget(window, maxTokens, compactAt int) int {
	budget := InputBudget(window, maxTokens)
	if compactAt > 0 {
		if early := window / 100 * compactAt; early < budget {
			budget = early
		}
	}
	return budget
}

func (a *Agent) budget() int { return Budget(a.contextWindow, a.maxTokens, a.compactAt) }

// used estimates the size of the prompt this agent is about to send.
//
// Anchored on the provider's own last count when there is one, adding only
// what has been appended since. Unanchored it counts everything by hand,
// including the tool definitions the message heuristic never sees.
func (a *Agent) used() int {
	if a.lastUsage > 0 && a.lastUsageAt <= len(a.history) {
		return a.lastUsage + a.size(a.lastUsageAt, len(a.history))
	}
	return a.estimateAll()
}

// estimateAll counts the whole prompt by hand: the system prompt, the history,
// the situation block, and the tool schemas.
func (a *Agent) estimateAll() int {
	msgs := []llm.Message{{Role: "system", Content: a.system}}
	if block := a.situation.Block(a.persona); block != "" {
		msgs = append(msgs, llm.Message{Role: "system", Content: block})
	}
	return llm.Estimate(msgs) + a.size(0, len(a.history)) + a.toolDefEstimate()
}

// toolDefEstimate sizes the tool schemas, computed once. They ride every
// request and are invisible to llm.Estimate, which only walks messages.
func (a *Agent) toolDefEstimate() int {
	if a.toolDefTokens > 0 || a.registry == nil {
		return a.toolDefTokens
	}
	raw, err := json.Marshal(a.registry.ToolDefs())
	if err != nil {
		return 0
	}
	a.toolDefTokens = len(raw) / 4
	return a.toolDefTokens
}

// Result reports what a compaction did. A zero Reason means it found nothing
// worth doing, which is the ordinary answer to a person asking for one on a
// short chat.
type Result struct {
	Reason  string // "reclaim" | "summary" | "" when nothing was done
	Before  int    // estimated prompt size before
	After   int    // and after
	Cleared int    // outputs reclaimed, or messages summarised
}

// maybeCompact brings the replayed conversation back under budget, if it is
// over. It is called at the top of every round and is a no-op in the ordinary
// case, which is the case that matters: one estimate against one integer.
//
// It reports nothing and never fails the turn. A compaction that cannot happen
// leaves the turn to proceed over budget — degraded, and the provider may
// still accept it — which is strictly better than failing a turn the person
// is waiting on.
func (a *Agent) maybeCompact(ctx context.Context) {
	budget := a.budget()
	if budget == 0 {
		return
	}
	if a.used() < budget {
		return
	}
	_, _ = a.compact(ctx, budget, false, "")
}

// Compact runs a compaction on demand, whatever the current size — the person
// asked, so the budget is not the question. It takes the same lock a turn does,
// so it queues behind one in progress rather than rewriting history underneath
// it.
//
// It still needs a budget to *size* against: how much to keep verbatim and how
// much the summary may spend are both derived from it. With no window
// configured there is no such number, and inventing a second default here
// would mean two sources of truth for the same thing — so it says so instead.
//
// keep is the person's own word on what the summary must hold on to, and may
// be empty. It comes from a signed-in person, never from the conversation.
func (a *Agent) Compact(ctx context.Context, keep string) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	budget := a.budget()
	if budget == 0 {
		return Result{}, fmt.Errorf("compaction is off — set [model] context_window")
	}
	return a.compact(ctx, budget, true, keep)
}

// Clear cuts the context off from everything said so far: the next turn
// replays the system prompt and nothing else. It is compaction's blunt
// sibling — the same boundary row, with no summary — and it exists because
// a long conversation accumulates a context nobody chose: after a week the
// model is answering today's question with a month of unrelated ones in view.
// Compaction keeps a digest of them; this is for when the digest is the
// problem.
//
// Nothing is deleted. The transcript is a record and stays whole, with a seam
// where the cut fell (person.RoleCleared); only the replay changes. Like
// Compact it takes the turn lock, so it queues behind a turn in progress
// rather than pulling the history out from under it. It needs no budget: a
// cut at the end has nothing to size.
func (a *Agent) Clear(ctx context.Context) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	before := a.used()
	n := len(a.history)
	if n == 0 {
		return Result{}, nil
	}
	// Persist before rewriting memory, as the summary path does and for the
	// same reason: a failed write must leave this agent replaying what is on
	// disk. covers is the newest stored message — a clear cuts after
	// everything, so it is not derived from a cut index the way a summary's
	// is, and a chat of nothing but unpersisted messages (a storeless
	// conversation) records no boundary and is cleared in memory alone.
	if a.store != nil {
		covers, err := a.store.LastMessageID(a.conversation)
		if err != nil {
			return Result{}, fmt.Errorf("find the cut: %w", err)
		}
		if covers > 0 {
			if err := a.store.AppendCompaction(a.conversation, "", covers); err != nil {
				return Result{}, fmt.Errorf("record the cut: %w", err)
			}
		}
	}
	a.history = nil
	a.histIDs = nil
	clear(a.pics)
	a.lastUsage, a.lastUsageAt = 0, 0
	// A cleared chat is a new one as far as the retry timer is concerned.
	a.compactRetryAfter = time.Time{}

	res := Result{Reason: "clear", Before: before, After: a.used(), Cleared: n}
	a.publish(bus.KindCleared, map[string]any{"before": res.Before, "cleared": res.Cleared})
	return res, nil
}

// compact is the shared body of both paths. force is the person asking:
// it runs the summary even when reclaiming alone got under budget, and it
// ignores the cooldown, because a person who just typed the command should not
// be silently refused by a timer set for an unattended loop.
func (a *Agent) compact(ctx context.Context, budget int, force bool, keep string) (Result, error) {
	before := a.used()

	// Tier 1: reclaim, no model call. Its boundary is its own and deliberately
	// far more aggressive than the summariser's — see reclaimFrom.
	cleared := a.reclaimToolOutputs(a.reclaimFrom()) + a.reclaimPictures(a.reclaimFrom())
	reclaimed := Result{Reason: "reclaim", Before: before, After: a.used(), Cleared: cleared}
	if cleared > 0 && !force && reclaimed.After < budget {
		a.publishCompacted(reclaimed)
		return reclaimed, nil
	}

	// Tier 2: summarise.
	//
	// A requested compaction sizes its tail against the *conversation* rather
	// than the budget, when that is smaller. Otherwise `/compact` is a no-op
	// on any chat below half the budget — which, on a 256K window, is very
	// nearly all of them, so the command would do nothing in exactly the place
	// someone reaches for it. Keeping half of what is there is the same rule
	// the automatic path uses, applied to the thing actually present.
	tail := TailBudget(budget)
	if force {
		if half := a.size(0, len(a.history)) / 2; half < tail {
			tail = half
		}
	}
	cut := a.pinFrom(tail)
	if cut <= 0 {
		// Nothing behind the pinned tail. Whatever reclaim managed is the
		// whole answer.
		if cleared > 0 {
			a.publishCompacted(reclaimed)
			return reclaimed, nil
		}
		return Result{}, nil
	}
	if !force && !a.compactRetryAfter.IsZero() && time.Now().Before(a.compactRetryAfter) {
		return Result{}, nil
	}

	res, err := a.summarise(ctx, cut, before, budget, keep)
	if err != nil {
		if force && errors.Is(ctx.Err(), context.Canceled) {
			// The person who asked for it stopped it. Nothing was changed
			// and there is nothing wrong to report.
			return Result{}, err
		}
		a.compactRetryAfter = time.Now().Add(compactCooldown)
		a.publish(bus.KindError, map[string]any{"message": "compaction: " + err.Error()})
		return Result{}, err
	}
	if res.Reason == "" && !force {
		// The summary came back no smaller than what it would have replaced,
		// so it was abandoned. Nothing about the next round will change that,
		// and without the cooldown an over-budget turn would buy the same
		// useless summary again at the top of every one of its rounds.
		a.compactRetryAfter = time.Now().Add(compactCooldown)
	}
	return res, nil
}

// publishCompacted announces a finished compaction to whoever is watching this
// chat.
func (a *Agent) publishCompacted(r Result) {
	a.publish(bus.KindCompacted, map[string]any{
		"reason": r.Reason, "before": r.Before, "after": r.After, "cleared": r.Cleared,
	})
}

// reclaimProtectTail is how many messages at the end of history keep their
// tool output verbatim. A round is an assistant message plus its results, so
// this is roughly the last three rounds — the ones the model is still actively
// reasoning from.
const reclaimProtectTail = 8

// reclaimFrom returns the index reclaiming stops at: everything before it may
// have its tool output cleared.
//
// This is **not** pinFrom, and the difference is the whole reason both exist.
// pinFrom anchors to the person's last message, because a summary claims to
// have already handled everything behind it and must never swallow the live
// request. Reclaiming makes no such claim — it clears an output the model
// already read and leaves every message in place — so it is free to work
// forward of that anchor.
//
// Holding it to pinFrom's boundary would defeat the tier in exactly the case
// it exists for: one message from the person opening dozens of rounds of tool
// output puts every one of those outputs *after* the last user message, so a
// user-anchored reclaim would find nothing to clear and hand a hopeless
// context straight to the summariser.
//
// A round still waiting to be read is never reached, however many results it
// has. The model may ask for more at once than the tail holds, and one it was
// never shown reads to it as one it has dealt with.
func (a *Agent) reclaimFrom() int {
	unread := len(a.history)
	for unread > 0 && a.history[unread-1].Role == "tool" {
		unread--
	}
	return max(0, min(len(a.history)-reclaimProtectTail, unread))
}

// pinFrom returns the index history is compacted *up to*: everything before it
// is summarised, everything from it on is kept verbatim. Zero means there is
// nothing worth compacting.
//
// Two invariants make this harder than walking backward through a token
// budget, and both are the kind that fail silently:
//
//   - **A tool result may never be separated from the call that produced it.**
//     An assistant message carrying tool_calls and the tool messages answering
//     them are one unit; OpenAI-compatible servers reject a conversation where
//     a tool message has no matching call, so a cut through the middle of a
//     group does not degrade the chat, it breaks the request outright.
//
//   - **The person's most recent message may never end up on the compacted
//     side.** This is the trap, because it is *caused* by the fix above: the
//     backward alignment off a tool group can step right over a user message.
//     The summary then reports the live request as something already handled,
//     and the preamble tells the model to treat everything in the summary as
//     done — so the task disappears. The chat stalls, or answers the message
//     before it, and nothing anywhere says why. So the anchor is applied last
//     and is allowed to move the cut back past the alignment: a user message
//     is already a clean boundary, and needs no realignment of its own.
func (a *Agent) pinFrom(tail int) int {
	n := len(a.history)
	if n == 0 {
		return 0
	}

	// Walk backward accumulating the tail budget. Whole messages only: cutting
	// inside one is not expressible, so an oversized message simply carries
	// the tail past its budget.
	cut := n
	used := 0
	for i := n - 1; i >= 0; i-- {
		used += a.size(i, i+1)
		cut = i
		if used >= tail {
			break
		}
	}

	// Align backward off any tool group: a tool message at the cut means its
	// assistant is behind it, so step back onto the assistant.
	for cut > 0 && a.history[cut].Role == "tool" {
		cut--
	}

	// Anchor to the last user message. Deliberately after the alignment above
	// and without re-aligning — see the doc comment.
	for i := n - 1; i >= 0; i-- {
		if a.history[i].Role == "user" {
			if i < cut {
				cut = i
			}
			break
		}
	}

	if cut >= n {
		return 0
	}
	return cut
}

// reclaimToolOutputs replaces the body of every substantial tool result before
// cut with one line naming the call and the size of what it returned, and
// shrinks the arguments of the calls that produced them. It returns how many
// it cleared.
//
// This is the cheap tier and usually the only one that runs. A chat's weight
// is overwhelmingly tool output — a single fetched page may return 200 KiB — and an
// output from forty rounds ago has already been read, reasoned about, and
// acted on. What survives is the fact that the call happened and roughly what
// came back, which is what a later turn actually refers to.
//
// It rewrites messages the provider has already seen, so it costs one
// prefix-cache invalidation. That is why it runs here, at a crossing, rather
// than continuously.
func (a *Agent) reclaimToolOutputs(cut int) int {
	// Which call each tool result answers, so the replacement can say what the
	// call was about rather than just naming the tool.
	args := map[string]string{}
	for i := 0; i < cut; i++ {
		for _, tc := range a.history[i].ToolCalls {
			args[tc.ID] = summarizeArgs(tc.Function.Arguments)
		}
	}

	cleared := 0
	for i := 0; i < cut; i++ {
		m := &a.history[i]

		// Shrink oversized call arguments in place. A file write's `content`
		// argument can be as large as any output.
		for j := range m.ToolCalls {
			fn := &m.ToolCalls[j].Function
			if len(fn.Arguments) > argShrinkChars {
				fn.Arguments = shrinkArgsJSON(fn.Arguments, argShrinkChars)
			}
		}

		if m.Role != "tool" || len(m.Content) < reclaimMinBytes {
			continue
		}
		if strings.HasPrefix(m.Content, reclaimedPrefix) {
			continue // already cleared on an earlier crossing
		}
		name := m.Name
		if name == "" {
			name = "tool"
		}
		if arg := args[m.ToolCallID]; arg != "" {
			m.Content = fmt.Sprintf("%s%s(%s) returned %d bytes; output cleared to reclaim context",
				reclaimedPrefix, name, arg, len(m.Content))
		} else {
			m.Content = fmt.Sprintf("%s%s returned %d bytes; output cleared to reclaim context",
				reclaimedPrefix, name, len(m.Content))
		}
		cleared++
	}

	if cleared > 0 {
		// The anchor measured a prompt that no longer exists, and it cannot be
		// adjusted: it is one number covering messages, schemas and framing
		// together, with no way to subtract only the message text that
		// changed. Left in place it would read high by everything reclaimed —
		// reporting the chat as still over budget and provoking a summary the
		// reclaim just made unnecessary. Dropping it costs one turn of
		// hand-counting until the next usage event re-establishes it.
		a.lastUsage, a.lastUsageAt = 0, 0
	}
	return cleared
}

// fitBlock drops the oldest of what is to be summarised until the request
// that summarises it fits the model's window, where used is what the rest of
// that request takes.
//
// The block is everything behind the cut, and nothing else bounds it by the
// window: a conversation moved to a model with a smaller one can hold more
// there than that model reads at once. The request would then be refused,
// and so would every turn after it, since each begins by trying again. What
// is oldest is what a summary serves least, and a first message that is an
// earlier summary goes with it only when nothing else is left to drop.
func (a *Agent) fitBlock(block []llm.Message, used int) []llm.Message {
	if a.contextWindow <= 0 {
		return block
	}
	// Estimates run low for some text, so the window is not filled to it.
	room := a.contextWindow*9/10 - used
	dropped := 0
	for len(block) > 1 && llm.Estimate(block) > room {
		block = block[1:]
		dropped++
	}
	if dropped == 0 {
		return block
	}
	note := llm.Message{Role: "user", Content: fmt.Sprintf("(%d earlier messages are not shown: together they were more than can be read at once)", dropped)}
	return append([]llm.Message{note}, block...)
}

// summarise collapses history[:cut] into a single summary message, keeping the
// rest verbatim, and records the boundary so a restart reproduces the result.
func (a *Agent) summarise(ctx context.Context, cut, before, budget int, keep string) (Result, error) {
	block := a.inWords(0, cut, sentLine)
	want := summaryBudget(llm.Estimate(block), budget)

	system := summariserSystem
	if keep = strings.TrimSpace(keep); keep != "" {
		// The person's guidance is an instruction to the summariser and sits
		// with its rules. The conversation itself stays in the user message,
		// where nothing in it is taken as one.
		system += "\n\nThe person whose conversation this is asked that the summary keep this in particular. Give it the room it needs, ahead of anything else:\n" + keep
	}
	block = a.fitBlock(block, llm.Estimate([]llm.Message{{Role: "system", Content: system}})+want)

	text, _, err := llm.Complete(ctx, a.client, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: system},
			{Role: "user", Content: renderBlock(block)},
		},
		MaxTokens: want,
	})
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(text) == "" {
		return Result{}, fmt.Errorf("summariser returned nothing")
	}
	summary := summaryPreamble + strings.TrimSpace(text)

	// **A compaction that does not shrink the context is abandoned, before it
	// is written anywhere.**
	//
	// It is not a theoretical case. When the tail anchor — which is right, and
	// must not be weakened — lands the cut only a handful of small messages
	// in, summarising them produces a preamble plus a floor-sized summary
	// *larger than the block it replaced*, and the chat comes back from a
	// requested compaction bigger than it went in.
	//
	// The general shape: nothing upstream knows how much prose the summariser
	// will actually return, so the only place the question can be answered is
	// here, with the answer in hand. Requiring a real saving rather than any
	// saving also stops a marginal compaction spending a model call and a whole
	// prefix-cache invalidation to reclaim a rounding error.
	compacted := append([]llm.Message{{Role: "system", Content: summary}}, a.history[cut:]...)
	if (llm.Estimate(compacted[:1])+a.size(cut, len(a.history)))*10 > a.size(0, len(a.history))*9 {
		return Result{}, nil
	}

	// Persist before rewriting memory, so a failed write leaves this agent's
	// context matching what is on disk — the same order internal/agent/file.go
	// takes, and for the same reason.
	if a.store != nil {
		if covers := a.coveredThrough(cut); covers > 0 {
			if err := a.store.AppendCompaction(a.conversation, summary, covers); err != nil {
				return Result{}, fmt.Errorf("record boundary: %w", err)
			}
		}
	}

	for _, id := range a.histIDs[:cut] {
		delete(a.pics, id)
	}
	a.histIDs = append([]int64{0}, a.histIDs[cut:]...)
	a.history = compacted
	a.lastUsage, a.lastUsageAt = 0, 0

	res := Result{Reason: "summary", Before: before, After: a.used(), Cleared: cut}
	a.publishCompacted(res)
	return res, nil
}

// coveredThrough is the stored row id of the last message being summarised —
// the newest non-zero id below cut. Zero when none of the block was persisted,
// which is a storeless conversation: it compacts in memory
// and records nothing, because there is nothing for a later run to reload.
func (a *Agent) coveredThrough(cut int) int64 {
	for i := cut - 1; i >= 0; i-- {
		if id := a.histIDs[i]; id > 0 {
			return id
		}
	}
	return 0
}

// renderBlock flattens messages into the plain transcript the summariser
// reads. Tool calls appear with the one-line argument summary rather than
// their raw JSON — the summariser is being asked what happened, and a wall of
// escaped arguments answers that worse than `web_fetch(https://example.org/page)`.
func renderBlock(block []llm.Message) string {
	var b strings.Builder
	for _, m := range block {
		switch m.Role {
		case "user":
			b.WriteString("PERSON: " + m.Content + "\n\n")
		case "assistant":
			if strings.TrimSpace(m.Content) != "" {
				b.WriteString("ASSISTANT: " + m.Content + "\n\n")
			}
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "ASSISTANT called %s(%s)\n", tc.Function.Name, summarizeArgs(tc.Function.Arguments))
			}
		case "tool":
			name := m.Name
			if name == "" {
				name = "tool"
			}
			fmt.Fprintf(&b, "%s returned: %s\n\n", name, clip(m.Content, 2000))
		case "system":
			// An earlier summary. Hand it over whole so what it holds can be
			// folded forward rather than lost a generation at a time.
			b.WriteString(m.Content + "\n\n")
		}
	}
	return b.String()
}

// shrinkArgsJSON shortens long string values inside a tool call's arguments
// while keeping the whole thing valid JSON.
//
// **Never slice this string.** `function.arguments` is JSON that goes back to
// the provider verbatim, and a cut at a byte offset leaves an unterminated
// string and an unclosed brace. Strict servers reject the malformed call with
// a non-retryable error — and because the broken message is now in the
// conversation, every subsequent turn re-sends it and fails the same way. The
// chat is wedged until someone edits the database.
//
// So: parse, shrink the string leaves, re-serialise. Anything that does not
// parse is returned untouched — some backends do not use JSON arguments at
// all, and a value neither we nor the server can read is worse than a long one.
func shrinkArgsJSON(args string, headChars int) string {
	var parsed any
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		return args
	}
	shrunk := shrinkJSONValue(parsed, headChars)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// Keep <, > and & as themselves: these arguments carry addresses and text and
	// file contents, and HTML-escaping them makes the summary unreadable for
	// no benefit off the wire.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(shrunk); err != nil {
		return args
	}
	return strings.TrimRight(buf.String(), "\n")
}

// shrinkJSONValue walks a decoded JSON value, truncating long strings and
// leaving every other type alone. Paths, flags and numbers stay intact —
// they are small and they are the part that identifies the call.
func shrinkJSONValue(v any, headChars int) any {
	switch t := v.(type) {
	case string:
		if len(t) > headChars {
			return t[:headChars] + "…(truncated)"
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = shrinkJSONValue(vv, headChars)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = shrinkJSONValue(vv, headChars)
		}
		return out
	default:
		return v
	}
}
