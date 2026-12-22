// SPDX-License-Identifier: AGPL-3.0-or-later

// Package bus is the in-process event backbone: the agent and the
// daemon publish, and every open page subscribes. A 256-event ring
// plus monotonic sequence numbers lets a reconnecting client replay
// what it missed instead of losing it.
package bus

import (
	"encoding/json"
	"sync"
	"time"
)

// RingCapacity is how many events the replay ring keeps.
const RingCapacity = 256

// Event is one bus event. Data is pre-marshaled so subscribers on the
// far side of a connection see exactly what local subscribers see.
//
// Conversation names which chat the event belongs to, empty for events that
// belong to no single chat — a notice. A per-conversation
// subscriber (a chat view) renders an event when Conversation is empty or its
// own; this is what keeps one live conversation's stream out of another's
// once more than one runs at a time.
type Event struct {
	Seq          uint64          `json:"seq"`
	Kind         string          `json:"kind"`
	Conversation string          `json:"conversation,omitempty"`
	At           time.Time       `json:"at"`
	Data         json.RawMessage `json:"data,omitempty"`
}

// Event kinds.
const (
	KindUserMessage    = "user_message"    // {text}
	KindAssistantDelta = "assistant_delta" // {text}
	KindAssistantDone  = "assistant_done"  // {text}
	// KindReasoningDelta carries the model's thinking as it arrives. It is
	// shown to whoever is watching and kept nowhere: it is not part of the
	// conversation and is never sent back to the model.
	KindReasoningDelta = "reasoning_delta" // {text}
	// KindStopped says a turn ended before the model finished: its person
	// stopped it, or the model fell into repeating itself.
	KindStopped   = "stopped"    // {reason: "person" | "repeating" | "rounds"}
	KindToolStart = "tool_start" // {name, arg}
	KindToolEnd   = "tool_end"   // {name, ok, output}
	KindTurnDone  = "turn_done"  // {tools, ms} when it ran to its end, {} otherwise
	KindError     = "error"      // {message}

	// KindCompacted says this chat's replayed context was brought back under
	// the model's window. reason is "reclaim" — old tool
	// outputs cleared, no model call — or "summary", where the older turns
	// were collapsed into one. before and after are token estimates; cleared
	// counts outputs reclaimed or messages summarised.
	//
	// It is published because compaction is the one thing that changes what
	// the model remembers without its person asking for it. A chat that
	// quietly forgets is indistinguishable from one that is malfunctioning,
	// and the difference between the two reasons is the difference between a
	// free trim and a paid-for summary — worth seeing, since only the second
	// can lose anything.
	KindCompacted = "compacted" // {reason, before, after, cleared}

	// KindCleared says its person cut this chat's context off from
	// everything said so far: the next turn starts from
	// nothing but the system prompt. before is the estimate of what was let
	// go and cleared how many messages. Published so every attached client
	// draws the seam where it fell, and so a chat that suddenly remembers
	// nothing is visibly one that was asked to.
	KindCleared = "cleared" // {before, cleared}

	// KindContext says how much of the model's window this chat now fills:
	// used is the estimated size of the next prompt, limit the size at which
	// the older parts are condensed without being asked, window the model's
	// own. It follows every turn and every change to what is replayed, so a
	// person can see a condensing coming rather than discover it happened.
	KindContext = "context" // {used, limit, window}

	// KindCompacting says a person asked for this chat to be condensed and
	// the model is writing the summary. A turn_done follows when it ends.
	KindCompacting = "compacting" // {}

	// KindTimings says where the time of one call to the model went, so a
	// person can tell a model server that was slow to start from a model
	// that was slow to write. first_ms and total_ms are measured by the box;
	// the counts and the times beside them are the model server's own, sent
	// only when reported is true. It carries no words.
	KindTimings = "timings" // {first_ms, total_ms, reported, read, reused, read_ms, wrote, wrote_ms}
)

// Bus fans events out to subscribers. A subscriber that has fallen a full
// buffer behind is cut off rather than made to block the publisher: its
// channel is closed once it has read what it was sent, and it subscribes
// again from the last number it saw, where the ring covers recovery.
type Bus struct {
	mu     sync.Mutex
	seq    uint64
	ring   []Event
	subs   map[int]chan Event
	nextID int
}

// New returns an empty bus.
func New() *Bus {
	return &Bus{subs: map[int]chan Event{}}
}

// NewFrom returns an empty bus whose first event is numbered after seq.
//
// A bus lives only as long as its process, and a page left open outlives
// that: it holds the last number it saw and takes anything lower for
// something it already has. A bus restarted from zero would be ignored by
// every such page, so the caller passes a number that only grows across
// restarts.
func NewFrom(seq uint64) *Bus {
	return &Bus{seq: seq, subs: map[int]chan Event{}}
}

// Publish marshals data and delivers the event to all subscribers. It is the
// global form — the event belongs to no single conversation (a
// notice). A conversation's own turn events go through PublishFor.
func (b *Bus) Publish(kind string, data any) { b.PublishFor("", kind, data) }

// PublishFor is Publish with a conversation tag: the event carries which
// chat produced it, so a per-conversation subscriber can keep it out of
// another conversation's stream. Empty conversation is exactly Publish.
func (b *Bus) PublishFor(conversation, kind string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		raw = json.RawMessage(`{}`)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	ev := Event{Seq: b.seq, Kind: kind, Conversation: conversation, At: time.Now(), Data: raw}
	b.ring = append(b.ring, ev)
	if len(b.ring) > RingCapacity {
		b.ring = b.ring[len(b.ring)-RingCapacity:]
	}
	for id, ch := range b.subs {
		select {
		case ch <- ev:
		default:
			// Closed, not skipped: a subscriber that merely missed this
			// event would learn of it only from the next one, and after the
			// last event of an answer there is none.
			delete(b.subs, id)
			close(ch)
		}
	}
}

// Forget drops what the ring holds for a conversation: the words of its
// last answers, kept for a page that reconnects. A deleted conversation has
// no page to reconnect to, and its words should not outlive it in memory.
// The numbers it used are not reused, so a page that asks from one of them
// is simply given what came after.
func (b *Bus) Forget(conversation string) {
	if conversation == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := make([]Event, 0, len(b.ring))
	for _, e := range b.ring {
		if e.Conversation != conversation {
			kept = append(kept, e)
		}
	}
	b.ring = kept
}

// ForgetAll drops everything the ring holds. It is what happens when a
// person's key leaves the box: the ring is their last answers in the
// clear, and a page that reconnects after unlocking reads the conversation
// from the store instead.
func (b *Bus) ForgetAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ring = nil
}

// SeqHead returns the sequence number of the most recent event (0 before
// any publish). A client holding this seq has seen everything; a lower one
// tells the daemon how far behind the client may be.
func (b *Bus) SeqHead() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

// Subscribers reports how many live subscribers are attached. The
// permission relay reads it as its "is any client listening?" signal:
// zero subscribers means a request would reach no one, so it denies at
// once rather than block.
func (b *Bus) Subscribers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// Subscribe returns a channel that first replays ring events with
// seq > fromSeq, then delivers live events. The channel is closed by cancel,
// or by the bus when the subscriber has fallen too far behind to be sent
// the next event.
func (b *Bus) Subscribe(fromSeq uint64) (<-chan Event, func()) {
	ch := make(chan Event, RingCapacity)
	b.mu.Lock()
	for _, ev := range b.ring {
		if ev.Seq > fromSeq {
			ch <- ev
		}
	}
	id := b.nextID
	b.nextID++
	b.subs[id] = ch
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(ch)
		}
	}
}
