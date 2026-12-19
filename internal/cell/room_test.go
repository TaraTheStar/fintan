// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// crowd counts what is running and can hold a command until told.
type crowd struct {
	Runner
	mu   sync.Mutex
	up   map[string]bool
	most int
	hold map[string]chan struct{}
	ran  []string
}

func newCrowd() *crowd {
	return &crowd{Runner: newFake(), up: map[string]bool{}, hold: map[string]chan struct{}{}}
}

func (c *crowd) Ensure(_ context.Context, spec Spec) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.up[spec.Name] = true
	c.most = max(c.most, len(c.up))
	return "", nil
}

func (c *crowd) Stop(_ context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.up, name)
	return nil
}

func (c *crowd) Remove(ctx context.Context, name string) error { return c.Stop(ctx, name) }

func (c *crowd) Exec(ctx context.Context, name string, _ []string, _ []Var, command string) (Result, error) {
	c.mu.Lock()
	if !c.up[name] {
		c.mu.Unlock()
		return Result{}, errors.New("a command in a container that is not running")
	}
	c.ran = append(c.ran, command)
	hold := c.hold[command]
	c.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			c.Stop(context.Background(), name)
		}
	}
	return Result{}, nil
}

func (c *crowd) commands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.ran)
}

func (c *crowd) running(m *Manager, conversation string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.up[m.Name(talk(conversation))]
}

func talk(conversation string) Key { return Key{Person: "p1", Conversation: conversation} }

func until(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 500 {
		if f() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("never: %s", what)
}

func (m *Manager) waiting() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.queue)
}

// One more than may run stops the one idle longest, whichever was made
// first, and never one with a command in it.
func TestTheLongestIdleContainerMakesRoom(t *testing.T) {
	c := newCrowd()
	busy := make(chan struct{})
	c.hold["busy"] = busy
	m := &Manager{Runner: c, Box: "b", Image: "i", AtOnce: 3}
	defer m.Close()
	ctx := context.Background()
	do := func(conversation, command string) {
		t.Helper()
		if _, err := m.Run(ctx, talk(conversation), nil, command); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { m.Run(ctx, talk("a"), nil, "busy") })
	until(t, "a runs", func() bool { return len(c.commands()) == 1 })
	do("b", "1")
	do("c", "2")
	do("b", "3")
	do("d", "4")
	if !c.running(m, "a") || !c.running(m, "b") || c.running(m, "c") || !c.running(m, "d") {
		t.Errorf("a %v, b %v, c %v, d %v; want c stopped", c.running(m, "a"), c.running(m, "b"), c.running(m, "c"), c.running(m, "d"))
	}
	close(busy)
	wg.Wait()
	// What was stopped comes back with its next command.
	do("c", "5")
	if !c.running(m, "c") || c.most != 3 {
		t.Errorf("c running %v, %d ran at once", c.running(m, "c"), c.most)
	}
}

// With every container in use a command waits, and places go in the order
// they were asked for.
func TestCommandsWaitTheirTurn(t *testing.T) {
	c := newCrowd()
	busy := make(chan struct{})
	c.hold["busy"] = busy
	m := &Manager{Runner: c, Box: "b", Image: "i", AtOnce: 1}
	defer m.Close()
	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Go(func() { m.Run(ctx, talk("a"), nil, "busy") })
	until(t, "a runs", func() bool { return len(c.commands()) == 1 })

	if _, err := m.Wait(ctx, talk("z"), 10*time.Millisecond); !errors.Is(err, ErrCrowded) {
		t.Errorf("after its wait: %v", err)
	}
	for i := range 4 {
		wg.Go(func() {
			if _, err := m.Run(ctx, talk(fmt.Sprint("w", i)), nil, fmt.Sprint(i)); err != nil {
				t.Error(err)
			}
		})
		until(t, "it waits", func() bool { return m.waiting() == i+1 })
	}
	// One whose turn is stopped leaves the line, and holds nobody up.
	stopped, stop := context.WithCancel(ctx)
	gone := make(chan error, 1)
	go func() { _, err := m.Run(stopped, talk("s"), nil, "never"); gone <- err }()
	until(t, "it waits", func() bool { return m.waiting() == 5 })
	stop()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped wait: %v", err)
	}
	// A second command for the container that is busy needs no place.
	wg.Go(func() { m.Run(ctx, talk("a"), nil, "again") })
	close(busy)
	wg.Wait()
	ran := c.commands()
	ran = slices.DeleteFunc(ran, func(s string) bool { return s == "again" })
	if !slices.Equal(ran, []string{"busy", "0", "1", "2", "3"}) || c.most != 1 {
		t.Errorf("ran %q with %d at once", ran, c.most)
	}
}

// A place that is waited for beforehand is kept until it is let go, though
// nothing runs in it yet.
func TestAPlaceIsHeldForWhoeverWaitedForIt(t *testing.T) {
	c := newCrowd()
	m := &Manager{Runner: c, Box: "b", Image: "i", AtOnce: 1}
	defer m.Close()
	ctx := context.Background()
	release, err := m.Wait(ctx, talk("a"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Wait(ctx, talk("b"), 10*time.Millisecond); !errors.Is(err, ErrCrowded) {
		t.Errorf("a held place was given away: %v", err)
	}
	if _, err := m.Run(ctx, talk("a"), nil, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Wait(ctx, talk("b"), 10*time.Millisecond); !errors.Is(err, ErrCrowded) {
		t.Errorf("a held place was given away after its command: %v", err)
	}
	release()
	release()
	if _, err := m.Run(ctx, talk("b"), nil, "y"); err != nil {
		t.Fatal(err)
	}
	// And one nothing was ever started in is free again.
	release, err = m.Wait(ctx, talk("c"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if len(m.places) != 0 {
		t.Errorf("%d places held by nobody", len(m.places))
	}
}

// Whatever way a container stops, its place is free after.
func TestAStoppedContainerGivesUpItsPlace(t *testing.T) {
	c := newCrowd()
	c.hold["long"] = make(chan struct{})
	m := &Manager{Runner: c, Box: "b", Image: "i", AtOnce: 2}
	defer m.Close()
	ctx := context.Background()
	for what, end := range map[string]func(){
		"removed":      func() { m.Remove(ctx, talk("a")) },
		"taken back":   func() { m.StopPerson(ctx, "p1") },
		"idle":         func() { m.stopIdle(m.Name(talk("a")), m.cells[m.Name(talk("a"))]) },
		"left 30 days": func() { m.RemoveUnused(ctx, talk("a"), func() bool { return true }, func() error { return nil }) },
		"its command was stopped": func() {
			short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
			defer cancel()
			m.Run(short, talk("a"), nil, "long")
		},
	} {
		if _, err := m.Run(ctx, talk("a"), nil, "x"); err != nil {
			t.Fatal(err)
		}
		if len(m.places) != 1 {
			t.Fatalf("%s: %d places before", what, len(m.places))
		}
		end()
		if len(m.places) != 0 {
			t.Errorf("%s: its place is still held", what)
		}
	}
}

// Many at once, with containers ending under them: never more running than
// may, every command run, and nothing stuck.
func TestACrowd(t *testing.T) {
	c := newCrowd()
	m := &Manager{Runner: c, Box: "b", Image: "i", AtOnce: 3, Idle: time.Millisecond}
	ctx := context.Background()
	var wg sync.WaitGroup
	var ran atomic.Int64
	for i := range 12 {
		wg.Go(func() {
			k := talk(fmt.Sprint(i))
			for j := range 40 {
				if _, err := m.Run(ctx, k, nil, "x"); err != nil {
					t.Error(err)
				}
				ran.Add(1)
				if i%4 == 0 && j%10 == 9 {
					m.Remove(ctx, k)
				}
				if j%7 == 0 {
					time.Sleep(time.Millisecond)
				}
			}
		})
	}
	wg.Wait()
	if c.most > 3 || ran.Load() != 480 || m.waiting() != 0 {
		t.Errorf("%d at once, %d ran, %d still waiting", c.most, ran.Load(), m.waiting())
	}
	m.Close()
	if len(c.up) != 0 {
		t.Errorf("left running: %v", c.up)
	}
}

// A box that closes sends home whoever waits.
func TestClosingEndsTheWait(t *testing.T) {
	m := &Manager{Runner: newCrowd(), Box: "b", Image: "i", AtOnce: 1}
	release, err := m.Wait(context.Background(), talk("a"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	got := make(chan error, 1)
	go func() { _, err := m.Wait(context.Background(), talk("b"), time.Minute); got <- err }()
	until(t, "it waits", func() bool { return m.waiting() == 1 })
	m.Close()
	if err := <-got; !errors.Is(err, errClosed) {
		t.Errorf("%v", err)
	}
}
