// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// DefaultAtOnce is how many containers run at once when nothing else is
// said. The limits are each container's own, and the machine is usually
// also holding a model in memory, so it is the number of them that decides
// what is left for it.
const DefaultAtOnce = 4

// WaitForRoom is how long a command waits for one of the running containers
// to be free before it is refused.
const WaitForRoom = 10 * time.Minute

// ErrCrowded refuses a command when as many containers as may run at once
// are all in use.
var ErrCrowded = errors.New("every container this box may run at once is in use, and nothing was run; try again in a while")

// place is one of the places for a running container, held by the container
// of one name from before it is started until it is stopped.
type place struct {
	s *state
	// uses counts what is being done in the container or is about to be.
	// One with any is never stopped to make room.
	uses int
	// up says the container is running, so that its place is kept when
	// nothing is using it.
	up bool
	// idle is when its last use ended.
	idle time.Time
	// stopping is set while it is being stopped to make room.
	stopping bool
}

func (m *Manager) atOnce() int {
	if m.AtOnce > 0 {
		return m.AtOnce
	}
	return DefaultAtOnce
}

// Wait holds a place for a conversation's container, waiting up to the time
// given for one. It is for a caller that bounds what it does next: the wait
// is then no part of that bound. The place is held until release is called,
// and what is done in the container meanwhile does not wait again.
func (m *Manager) Wait(ctx context.Context, k Key, wait time.Duration) (release func(), err error) {
	name := m.Name(k)
	s, err := m.state(name, k.Person)
	if err != nil {
		return nil, err
	}
	return m.enter(ctx, name, s, wait)
}

// enter takes a place for a container, or shares the one it has. With none
// free the container that has been idle longest is stopped, its files kept.
// With none idle it waits its turn: places go to whoever asked first.
func (m *Manager) enter(ctx context.Context, name string, s *state, wait time.Duration) (func(), error) {
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	turn := new(byte)

	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() {
		if i := slices.Index(m.queue, turn); i >= 0 {
			m.queue = slices.Delete(m.queue, i, i+1)
			m.moved()
		}
	}()
	for {
		if m.closed {
			return nil, errClosed
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := m.places[name]
		if p != nil && !p.stopping {
			p.uses++
			return m.leaver(name, p), nil
		}
		if p == nil {
			if !slices.Contains(m.queue, turn) {
				m.queue = append(m.queue, turn)
			}
			if m.queue[0] == turn {
				if len(m.places) < m.atOnce() {
					if m.places == nil {
						m.places = map[string]*place{}
					}
					p = &place{s: s, uses: 1}
					m.places[name] = p
					return m.leaver(name, p), nil
				}
				if other := m.idlest(); other != "" {
					if err := m.makeRoom(other); err != nil {
						return nil, err
					}
					continue
				}
			}
		}
		if m.change == nil {
			m.change = make(chan struct{})
		}
		change := m.change
		m.mu.Unlock()
		late := false
		select {
		case <-change:
		case <-ctx.Done():
		case <-timeout.C:
			late = true
		}
		m.mu.Lock()
		if late {
			return nil, ErrCrowded
		}
	}
}

// idlest names the container that has gone unused longest of those nothing
// is using.
func (m *Manager) idlest() string {
	var found string
	for name, p := range m.places {
		if p.uses == 0 && !p.stopping && (found == "" || p.idle.Before(m.places[found].idle)) {
			found = name
		}
	}
	return found
}

// makeRoom stops an idle container and gives up its place. It is called
// with mu held and lets go of it while podman works.
func (m *Manager) makeRoom(name string) error {
	p := m.places[name]
	p.stopping = true
	m.mu.Unlock()
	p.s.run.Lock()
	var err error
	if p.s.isUp() {
		p.s.rest()
		// Not its caller's to cut short: a container stopped halfway holds
		// no place and goes on running.
		ctx, cancel := context.WithTimeout(context.Background(), stepTimeout)
		if err = m.Runner.Stop(ctx, name); err == nil {
			p.s.set(false)
		}
		cancel()
	}
	p.s.run.Unlock()
	m.mu.Lock()
	p.stopping = false
	if err != nil {
		p.idle = time.Now()
	} else if m.places[name] == p {
		delete(m.places, name)
	}
	m.moved()
	if err != nil {
		return fmt.Errorf("stop an idle container to make room: %w", err)
	}
	return nil
}

// leaver ends one use of a place, once.
func (m *Manager) leaver(name string, p *place) func() {
	done := false
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if done {
			return
		}
		done = true
		p.uses--
		p.idle = time.Now()
		if p.uses == 0 && !p.up && m.places[name] == p {
			delete(m.places, name)
		}
		m.moved()
	}
}

// moved wakes whoever is waiting for a place. It is called with mu held.
func (m *Manager) moved() {
	if m.change != nil {
		close(m.change)
		m.change = nil
	}
}

// mark records that a container was started or stopped. One that stopped
// gives up its place, unless something is about to start it again or it is
// being stopped for the sake of the place.
func (m *Manager) mark(name string, s *state, up bool) {
	s.set(up)
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.places[name]
	if p == nil {
		return
	}
	p.up = up
	if !up && p.uses == 0 && !p.stopping {
		delete(m.places, name)
		m.moved()
	}
}
