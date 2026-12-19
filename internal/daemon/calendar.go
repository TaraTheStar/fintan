// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"time"

	"github.com/TaraTheStar/fintan/internal/agent"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// NoticeCalendar is the kind of notice an event's alert becomes.
const NoticeCalendar = "event"

// What rides every turn of a person's conversations from their calendar:
// the days ahead, and no more than this many events. The rest is reached
// through the calendar tool.
const (
	upcomingDays = 7
	upcomingMax  = 20
)

// Calendar is one person's calendar, as the page and every persona of
// theirs reach it. It is not narrowed to a persona: the calendar is the
// person's. Whatever changes an event goes through here, so that the alerts
// armed are always the ones the store holds.
type Calendar struct{ home *Home }

// Calendar returns this person's calendar.
func (h *Home) Calendar() Calendar { return Calendar{home: h} }

var _ tools.Calendar = Calendar{}

func (c Calendar) Add(e person.Event, now time.Time) (person.Event, error) {
	out, err := c.home.Store.AddEvent(e, now)
	if err != nil {
		return person.Event{}, err
	}
	c.home.alerts.Reconcile()
	return out, nil
}

func (c Calendar) Change(e person.Event, now time.Time) (person.Event, error) {
	out, err := c.home.Store.ChangeEvent(e, now)
	if err != nil {
		return person.Event{}, err
	}
	c.home.alerts.Reconcile()
	return out, nil
}

func (c Calendar) Event(id int64) (person.Event, bool, error) { return c.home.Store.Event(id) }

func (c Calendar) Remove(id int64) (bool, error) {
	found, err := c.home.Store.RemoveEvent(id, c.Now())
	c.home.alerts.Reconcile()
	return found, err
}

// Removed, PutBack and Forget are the page's and no tool's: what was
// removed is kept so that a person can undo what a persona did, and a
// persona that could reach it could undo the undoing.

// Removed returns the removed events still being kept.
func (c Calendar) Removed() ([]person.Event, error) {
	return c.home.Store.RemovedEvents(c.Now())
}

// PutBack returns a removed event to the calendar.
func (c Calendar) PutBack(id int64) (person.Event, error) {
	out, err := c.home.Store.RestoreEvent(id, c.Now())
	if err != nil {
		return person.Event{}, err
	}
	c.home.alerts.Reconcile()
	return out, nil
}

// Forget deletes a removed event for good.
func (c Calendar) Forget(id int64) (bool, error) {
	return c.home.Store.DeleteRemovedEvent(id)
}

func (c Calendar) Except(id int64, x person.Exception, now time.Time) (person.Event, error) {
	out, err := c.home.Store.Except(id, x, now)
	if err != nil {
		return person.Event{}, err
	}
	c.home.alerts.Reconcile()
	return out, nil
}

func (c Calendar) Restore(id int64, original time.Time, now time.Time) (person.Event, error) {
	out, err := c.home.Store.Restore(id, original, now)
	if err != nil {
		return person.Event{}, err
	}
	c.home.alerts.Reconcile()
	return out, nil
}

func (c Calendar) Between(from, to time.Time) ([]person.Occurrence, bool, error) {
	return c.home.Store.Occurrences(from, to)
}

// LeftOut is for the page, which offers to put a time back. A persona
// learns the same from a search.
func (c Calendar) LeftOut(from, to time.Time) ([]person.Occurrence, error) {
	return c.home.Store.LeftOut(from, to)
}

func (c Calendar) Search(query string) ([]person.Event, error) {
	return c.home.Store.SearchEvents(query, 0)
}

// upcoming is the calendar's part of the situation block.
func (h *Home) upcoming() []agent.Upcoming {
	now := h.daemon.opts.Clock.Now()
	os, _, err := h.Store.Occurrences(now, now.AddDate(0, 0, upcomingDays))
	if err != nil {
		return nil
	}
	out := make([]agent.Upcoming, 0, upcomingMax)
	for _, o := range os {
		if len(out) == upcomingMax {
			break
		}
		u := agent.Upcoming{Start: o.Start, End: o.End, AllDay: o.Event.AllDay, Title: o.Event.Title}
		if src := o.Event.From; src != nil {
			// An outside event is time that is taken, by name of its
			// calendar and with none of its words. One that leaves the time
			// free is not here at all; the tool has it.
			if !src.Busy {
				continue
			}
			u.Title, u.Outside = "", src.Label
		}
		out = append(out, u)
	}
	return out
}

// alertQueue presents the alerts still to come as one-shot reminders, which
// is what lets the reminder driver deliver them: each sleeps until it is
// due, and one that came due while the box was down arrives on the way up.
//
// A delivered alert is retired by replacing it with the alert for the
// event's next occurrence, under a new id, so the driver sees one reminder
// go and another arrive.
type alertQueue struct{ home *Home }

func (q alertQueue) ListReminders() ([]person.Reminder, error) {
	as, err := q.home.Store.PendingAlerts()
	if err != nil {
		return nil, err
	}
	// The alerts of outside events are in a queue of their own, numbered
	// apart from these, and are delivered the same way.
	theirs, err := q.home.Store.PendingOutsideAlerts()
	if err != nil {
		return nil, err
	}
	as = append(as, theirs...)
	out := make([]person.Reminder, 0, len(as))
	for _, a := range as {
		out = append(out, person.Reminder{
			ID: a.ID, Kind: timing.KindOnce, NextFire: a.FireAt,
			Title: a.Event.Title, Body: alertWords(a),
		})
	}
	return out, nil
}

func (q alertQueue) CancelReminder(id int64) (bool, error) {
	if id >= person.OutsideIDBase {
		return q.home.Store.OutsideAlertDelivered(id)
	}
	found, err := q.home.Store.AlertDelivered(id, q.home.daemon.opts.Clock.Now())
	// The driver is told from here because nothing else knows the queue
	// changed: the alert for the next occurrence has to be armed.
	q.home.alerts.Reconcile()
	return found, err
}

// ArmReminder is never reached: every alert is a one-shot.
func (alertQueue) ArmReminder(int64, time.Time) error { return nil }

// alertWords says when the event an alert is for starts, and where.
func alertWords(a person.Alert) string {
	var when string
	if a.Event.AllDay {
		when = a.Occurrence.Format("Mon 2 Jan") + ", all day"
	} else {
		when = a.Occurrence.Format("Mon 2 Jan 15:04 MST")
	}
	if a.Event.Place != "" {
		when += " · " + a.Event.Place
	}
	// An outside event's notice says which calendar it is from, since its
	// title is that calendar's and not its person's.
	if a.Event.From != nil {
		when += " · from " + a.Event.From.Label
	}
	return when
}

// deliverAlert is the alert driver's seam: an alert that has come due
// becomes a notice in this person's store. The notice names no persona,
// because the calendar is the person's, and every device of theirs that
// signs in is shown it.
func (h *Home) deliverAlert(_ context.Context, r person.Reminder) {
	h.notify(person.Notice{Kind: NoticeCalendar, Title: r.Title, Body: r.Body})
}

// Now is the clock the calendar's alerts are measured on.
func (c Calendar) Now() time.Time { return c.home.daemon.opts.Clock.Now() }
