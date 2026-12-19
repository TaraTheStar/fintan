// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/TaraTheStar/fintan/internal/agent"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// DisposableIdle is how long a disposable conversation may sit with nothing
// said in it before the box deletes it.
const DisposableIdle = 4 * time.Hour

// disposeEvery is how often the box looks for one that has.
const disposeEvery = 10 * time.Minute

// KindGone says a conversation has been deleted by the box, so a page
// showing it can stop.
const KindGone = "gone"

// DisposableNote is what a persona is told at the end of its prompt in a
// disposable conversation.
const DisposableNote = `## This conversation is disposable

Your person chose a conversation that keeps nothing. You have no tools here:
you cannot remember or recall, set a reminder, fetch a page, search the web
or propose a task, and nothing you were told in other conversations is
available. Answer from what you know and what is said here. If your person
asks for something that needs a tool, say that this conversation cannot do
it and that an ordinary one can. Everything said here is deleted when they
end it or leave it idle, and if the box restarts.`

// disposableRun is what a disposable conversation gets in place of a chat's
// tools: none. The seams are taken away by Live as they are for a run
// of a task, and the persona is told only the time and who it is talking
// to, so that nothing in its prompt says it has memory or a way out.
func (h *Home) disposableRun() *agent.Run {
	return &agent.Run{
		Registry:  tools.NewRegistry(),
		Note:      DisposableNote,
		Situation: &agent.Situation{Clock: h.daemon.opts.Clock.Now, About: h.aboutLines},
	}
}

// disposeLoop deletes disposable conversations that have sat idle, and what
// else the box keeps only for a while. No disposable conversation survives a
// restart to be found on the way up: each is sealed with a key that is never
// written, and the store deletes what it finds of them when it opens.
func (h *Home) disposeLoop(ctx context.Context) {
	defer h.loops.Done()
	for {
		if err := h.DisposeIdle(h.daemon.opts.Clock.Now()); err != nil {
			h.daemon.log.Error("cannot delete idle disposable conversations", "err", err)
		}
		// The same round deletes removed events whose time is up, so that
		// what a person was told is kept for a while is not kept for good.
		if err := h.Store.PurgeRemovedEvents(h.daemon.opts.Clock.Now()); err != nil {
			h.daemon.log.Error("cannot delete removed events past their time", "err", err)
		}
		if err := h.RemoveUnused(ctx, h.daemon.opts.Clock.Now()); err != nil {
			h.daemon.log.Error("cannot remove containers nobody uses", "err", err)
		}
		if h.daemon.opts.Clock.Sleep(ctx, disposeEvery) != nil {
			return
		}
	}
}

// DisposeIdle deletes every disposable conversation with nothing said in it
// since DisposableIdle before now. One with a turn running is left for the
// next look: a turn is something being said.
func (h *Home) DisposeIdle(now time.Time) error {
	// Read without the key: an idle conversation is deleted whether or not
	// its person is there to unlock.
	convs, err := h.Store.ConversationStates()
	if err != nil {
		return err
	}
	for _, c := range convs {
		// One its person ended is deleted whenever it is found: ending is
		// deleting, and it is only still here because an answer was in
		// flight at the time.
		if !c.Disposable || (!c.Ended && now.Sub(c.LastActivity) < DisposableIdle) {
			continue
		}
		switch err := h.Dispose(c.ID); {
		case errors.Is(err, ErrBusy), errors.Is(err, person.ErrNotFound):
		case err != nil:
			return err
		}
	}
	return nil
}

// Dispose deletes a disposable conversation and tells whoever has it open.
// It asks for no passkey, which deleting otherwise does: its person chose a
// conversation that would not be kept when they opened it. It refuses any
// other conversation, so it is no way around that touch.
func (h *Home) Dispose(conversation string) error {
	disposable, err := h.Store.ConversationDisposable(conversation)
	if err != nil {
		return err
	}
	if !disposable {
		return errors.New("only a disposable conversation is deleted without a passkey")
	}
	if err := h.Delete(conversation); err != nil {
		return err
	}
	h.Bus.PublishFor(conversation, KindGone, map[string]any{})
	return nil
}
