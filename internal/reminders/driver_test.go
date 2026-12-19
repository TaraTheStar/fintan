// SPDX-License-Identifier: AGPL-3.0-or-later

package reminders

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// delivered collects what Deliver was handed, so a test can assert on the
// words rather than on a count. A reminder's whole claim is that its person's
// own text arrives unchanged, and a counter cannot check that.
type delivered struct {
	mu sync.Mutex
	rs []person.Reminder
}

func (d *delivered) take(_ context.Context, r person.Reminder) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rs = append(d.rs, r)
}

func (d *delivered) all() []person.Reminder {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]person.Reminder(nil), d.rs...)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			time.Sleep(10 * time.Millisecond) // let the post-delivery work land
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for a reminder")
}

// fakeClock fires sleeps instantly and counts them, cancelling the context
// after a budget so the loops terminate.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps atomic.Int32
	budget int32
	cancel context.CancelFunc
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if f.sleeps.Add(1) > f.budget {
		f.cancel()
		return context.Canceled
	}
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
	return nil
}

// blockingClock never returns from a sleep until its context ends, so a test
// can inspect what is armed without racing a delivery.
type blockingClock struct{ now time.Time }

func (c *blockingClock) Now() time.Time { return c.now }
func (c *blockingClock) Sleep(ctx context.Context, _ time.Duration) error {
	<-ctx.Done()
	return ctx.Err()
}

func store(t *testing.T) (*person.Store, string) {
	t.Helper()
	s, err := person.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p, err := s.CreatePersona("p", "")
	if err != nil {
		t.Fatal(err)
	}
	return s, p.ID
}

func driver(t *testing.T, st *person.Store, now time.Time, budget int32) (*Driver, *delivered, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	got := &delivered{}
	d := &Driver{Store: st, Deliver: got.take, Clock: &fakeClock{now: now, budget: budget, cancel: cancel}}
	d.Start(ctx)
	t.Cleanup(func() { cancel(); d.Stop() })
	return d, got, cancel
}

// The plain case, and the one the whole feature is for: a reminder set for
// later arrives with its person's own words, then retires.
func TestOneShotReminderDeliversItsWordsAndRetires(t *testing.T) {
	st, p := store(t)
	now := time.Now()
	r, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "buy the tickets", Title: "Reminder",
		Kind: timing.KindOnce, NextFire: now.Add(2 * time.Hour),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, got, _ := driver(t, st, now, 5)
	waitFor(t, func() bool { return len(got.all()) == 1 })

	if body := got.all()[0].Body; body != "buy the tickets" {
		t.Errorf("delivered %q, want the words as written", body)
	}
	if _, found, _ := st.Reminder(r.ID); found {
		t.Error("a delivered one-shot did not retire: its row survives")
	}
}

// The restart case. A reminder is a row, not a timer, so a box that was down
// when one came due delivers it on the way back up.
func TestAPastOneShotReminderIsDeliveredOnStartup(t *testing.T) {
	st, p := store(t)
	now := time.Now()
	if _, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "take the pills", Kind: timing.KindOnce, NextFire: now.Add(-3 * time.Hour),
	}, now.Add(-4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, got, _ := driver(t, st, now, 5)
	waitFor(t, func() bool { return len(got.all()) == 1 })
}

// A recurring reminder advances rather than retiring, and its next fire is
// persisted, so the row a restart re-arms from is the next slot.
func TestARecurringReminderAdvancesAndPersists(t *testing.T) {
	st, p := store(t)
	now := time.Now()
	r, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "stand up", Kind: timing.KindEvery, Spec: "30m", NextFire: now.Add(30 * time.Minute),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, got, _ := driver(t, st, now, 3)
	waitFor(t, func() bool { return len(got.all()) >= 2 })

	stored, found, err := st.Reminder(r.ID)
	if err != nil || !found {
		t.Fatalf("recurring reminder gone: found=%v err=%v", found, err)
	}
	if !stored.NextFire.After(now.Add(30 * time.Minute)) {
		t.Errorf("next fire %v was not advanced past the first slot", stored.NextFire)
	}
}

// A recurring reminder whose slots passed while the box was down does not
// replay them: nobody wants nine copies of this morning's nudge at lunchtime.
func TestMissedRecurringRemindersAreNotReplayed(t *testing.T) {
	st, p := store(t)
	now := time.Now()
	if _, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "stretch", Kind: timing.KindEvery, Spec: "10m",
		NextFire: now.Add(-2 * time.Hour), // twelve slots ago
	}, now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, got, _ := driver(t, st, now, 1)
	waitFor(t, func() bool { return len(got.all()) >= 1 })
	if n := len(got.all()); n > 1 {
		t.Errorf("delivered %d times on startup; missed slots must be skipped, not replayed", n)
	}
}

// Cancelling stands the goroutine down. Without the reconcile the row would
// be gone from every listing and the reminder would still arrive.
func TestCancellingAReminderStandsItsGoroutineDown(t *testing.T) {
	st, p := store(t)
	now := time.Now()
	r, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "cancel me", Kind: timing.KindOnce, NextFire: now.Add(time.Hour),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	keep, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "keep me", Kind: timing.KindOnce, NextFire: now.Add(time.Hour),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	got := &delivered{}
	d := &Driver{Store: st, Deliver: got.take, Clock: &blockingClock{now: now}}
	d.Start(ctx)
	defer func() { cancel(); d.Stop() }()

	if !d.armed(r.ID) {
		t.Fatal("a stored reminder was not armed at start")
	}
	if _, err := st.CancelReminder(r.ID); err != nil {
		t.Fatal(err)
	}
	d.Reconcile()
	if d.armed(r.ID) {
		t.Error("a cancelled reminder is still armed")
	}
	if !d.armed(keep.ID) {
		t.Error("reconciling stood down a reminder nobody cancelled")
	}
	if n := len(got.all()); n != 0 {
		t.Errorf("a cancelled reminder delivered %d times", n)
	}
}

// A reminder set after the driver started is armed by the reconcile that
// follows the write.
func TestAReminderSetLaterIsArmedByReconcile(t *testing.T) {
	st, p := store(t)
	now := time.Now()
	d, got, _ := driver(t, st, now, 5)
	if _, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "new", Kind: timing.KindOnce, NextFire: now.Add(time.Minute),
	}, now); err != nil {
		t.Fatal(err)
	}
	d.Reconcile()
	waitFor(t, func() bool { return len(got.all()) == 1 })
}

// Reconciling while a one-shot sits between delivery and retirement must not
// deliver it again. The store here still lists the reminder after it was
// handed over, which is that window held open.
func TestReconcileDoesNotRedeliverAnArmedReminder(t *testing.T) {
	st, p := store(t)
	now := time.Now()
	if _, err := st.SetReminder(person.Reminder{
		Persona: p, Body: "once only", Kind: timing.KindOnce, NextFire: now.Add(-time.Minute),
	}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	got := &delivered{}
	d := &Driver{Store: keepRows{st}, Deliver: got.take, Clock: timing.RealClock{}}
	d.Start(ctx)
	defer func() { cancel(); d.Stop() }()
	waitFor(t, func() bool { return len(got.all()) == 1 })
	for range 5 {
		d.Reconcile()
	}
	time.Sleep(30 * time.Millisecond)
	if n := len(got.all()); n != 1 {
		t.Fatalf("delivered %d times, want 1", n)
	}
}

// keepRows is a store whose retirement does nothing, so a delivered one-shot
// stays listed.
type keepRows struct{ *person.Store }

func (keepRows) CancelReminder(int64) (bool, error) { return true, nil }
