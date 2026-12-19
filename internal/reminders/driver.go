// SPDX-License-Identifier: AGPL-3.0-or-later

// Package reminders drives one person's reminders: a goroutine per reminder
// that sleeps until it is due, hands it over, and then retires it or advances
// it.
//
// Nothing here runs a conversation. A reminder is delivered, and the whole of
// delivering one is handing its literal body to Deliver.
package reminders

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// Store is what the driver needs of a person's store: read the reminders,
// retire one, persist a recurring one's next fire. It is an interface so the
// driver cannot reach the rest of what a person's store holds.
type Store interface {
	ListReminders() ([]person.Reminder, error)
	CancelReminder(id int64) (bool, error)
	ArmReminder(id int64, next time.Time) error
}

// Deliver hands over a reminder that has come due.
type Deliver func(ctx context.Context, r person.Reminder)

// Driver arms and fires one person's reminders.
type Driver struct {
	Store   Store
	Deliver Deliver
	Clock   timing.Clock // nil → the real clock
	Log     *slog.Logger

	mu      sync.Mutex
	ctx     context.Context // nil until Start
	cancels map[int64]context.CancelFunc
	wg      sync.WaitGroup
	closed  bool
}

func (d *Driver) logger() *slog.Logger {
	if d.Log == nil {
		return slog.Default()
	}
	return d.Log
}

// Start readies the driver on ctx and arms every stored reminder. Cancelling
// ctx stands every goroutine down; Stop then waits for them.
func (d *Driver) Start(ctx context.Context) {
	d.mu.Lock()
	if d.Clock == nil {
		d.Clock = timing.RealClock{}
	}
	d.ctx = ctx
	d.cancels = map[int64]context.CancelFunc{}
	d.mu.Unlock()
	d.Reconcile()
}

// Stop blocks further arming and waits for every goroutine to drain. Their
// contexts are children of the one Start was given, which the caller cancels
// first.
func (d *Driver) Stop() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.wg.Wait()
}

// Reconcile brings the live goroutines into line with the store: it arms
// reminders the store now holds and stands down the ones whose rows are gone,
// whether cancelled by their person or retired after delivery. Called after
// anything sets or cancels one.
func (d *Driver) Reconcile() {
	if d.Store == nil || d.Deliver == nil {
		return
	}
	rs, err := d.Store.ListReminders()
	if err != nil {
		d.logger().Error("cannot load reminders", "err", err)
		return
	}
	live := map[int64]bool{}
	for _, r := range rs {
		live[r.ID] = true
		d.arm(r)
	}
	d.mu.Lock()
	for id, cancel := range d.cancels {
		if !live[id] {
			cancel()
			delete(d.cancels, id)
		}
	}
	d.mu.Unlock()
}

// armed reports whether a reminder has a goroutine. For tests.
func (d *Driver) armed(id int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.cancels[id]
	return ok
}

// arm starts the goroutine driving one reminder, unless it already has one.
//
// An armed reminder is left alone rather than restarted. Its goroutine is the
// only writer of its row, so there is nothing newer in the store to pick up,
// and restarting one that has delivered and not yet retired would read the
// row while it still exists and deliver the same words a second time.
func (d *Driver) arm(r person.Reminder) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.ctx == nil {
		return
	}
	if _, ok := d.cancels[r.ID]; ok {
		return
	}
	ctx, cancel := context.WithCancel(d.ctx)
	d.cancels[r.ID] = cancel
	d.wg.Go(func() { d.run(ctx, r) })
}

// run drives one reminder: sleep until it is due, deliver it, then either
// retire (one-shot) or advance and persist the next fire (recurring).
//
// A one-shot whose instant has already passed is delivered immediately rather
// than dropped. That is the opposite of the rule for a missed recurring fire,
// and both are right: "buy the tickets", arriving late, is still the thing
// that was asked for, where the ninth copy of a missed morning nudge is not.
func (d *Driver) run(ctx context.Context, r person.Reminder) {
	for {
		now := d.Clock.Now()
		wait := r.NextFire.Sub(now)
		if wait < 0 {
			if r.Kind != timing.KindOnce {
				// Missed recurring: advance to the next future slot without
				// delivering.
				next, err := d.advance(r, now)
				if err != nil {
					return
				}
				r.NextFire = next
				continue
			}
			wait = 0
		}
		if err := d.Clock.Sleep(ctx, wait); err != nil {
			return // stood down
		}
		// The context is checked again because a cancel can land between the
		// sleep returning and here, and a cancelled reminder must not arrive.
		if ctx.Err() != nil {
			return
		}
		d.Deliver(ctx, r)

		if r.Kind == timing.KindOnce {
			if _, err := d.Store.CancelReminder(r.ID); err != nil {
				d.logger().Error("cannot retire a delivered reminder", "id", r.ID, "err", err)
			}
			return
		}
		next, err := d.advance(r, d.Clock.Now())
		if err != nil {
			return
		}
		r.NextFire = next
	}
}

// advance computes and persists a recurring reminder's next fire. A reminder
// that cannot be re-armed is logged and its goroutine ends; the row left
// behind, pointing at a past instant, is what somebody will find when they go
// looking for why it stopped.
func (d *Driver) advance(r person.Reminder, now time.Time) (time.Time, error) {
	next, err := timing.Advance(
		timing.Timing{Kind: r.Kind, Spec: r.Spec, NextFire: r.NextFire},
		r.Location(), now, fmt.Sprintf("reminder %d", r.ID))
	if err != nil {
		d.logger().Error("cannot re-arm reminder", "id", r.ID, "err", err)
		return time.Time{}, err
	}
	if err := d.Store.ArmReminder(r.ID, next); err != nil {
		d.logger().Error("cannot persist a reminder's next fire", "id", r.ID, "err", err)
	}
	return next, nil
}
