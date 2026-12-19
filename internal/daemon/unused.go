// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/person"
)

// ContainerUnused is how long a conversation and its container may both sit
// untouched before the container is removed. The conversation stays, and so
// does its person's kept directory.
const ContainerUnused = 30 * 24 * time.Hour

// containerGoneNote is what a persona is told with the first command in the
// container that replaces one.
const containerGoneNote = "(This is a new container. The one this conversation had was removed after 30 days unused, with everything in it but /keep: what was under /work is gone and anything installed has to be installed again.)"

// RemoveUnused removes the container of every conversation of this person's
// with nothing said in it, and nothing done in its container, since
// ContainerUnused before now.
func (h *Home) RemoveUnused(ctx context.Context, now time.Time) error {
	cells := h.daemon.opts.Cells
	if cells == nil {
		return nil
	}
	// Read without the key, as idle conversations are.
	convs, err := h.Store.ConversationStates()
	if err != nil {
		return err
	}
	var failed error
	for _, c := range convs {
		if c.Task != 0 || !unused(c, now) {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, removeTimeout)
		err := cells.RemoveUnused(ctx, cell.Key{Person: h.person, Conversation: c.ID},
			func() bool {
				// Asked again with the container held, since a command may
				// have come in between.
				c, err := h.Store.ConversationState(c.ID)
				return err == nil && unused(c, now)
			},
			func() error { return h.Store.ContainerRemoved(c.ID) })
		cancel()
		failed = errors.Join(failed, err)
	}
	return failed
}

// unused reports whether a conversation has a container that neither it nor
// anything else has touched for long enough. One that is still written in
// keeps its container however long that has sat: its person is there, and
// would find their files gone.
func unused(c person.ConversationState, now time.Time) bool {
	return !c.ContainerUsed.IsZero() && now.Sub(c.ContainerUsed) >= ContainerUnused && now.Sub(c.LastActivity) >= ContainerUnused
}
