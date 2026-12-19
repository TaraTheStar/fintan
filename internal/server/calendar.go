// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/person"
)

// The calendar is its person's, not a persona's, so none of these handlers
// asks which personas a device reaches: a device that signs in to the page
// has the calendar. None takes a passkey touch either. An event is literal,
// a persona may add, move and remove one without an approval, and the page
// asks no more of its person than of their persona.

const (
	clockLayout = "2006-01-02T15:04"
	dayLayout   = "2006-01-02"
)

// maxCalendarSpan is the longest span one request answers for.
const maxCalendarSpan = 400 * 24 * time.Hour

// eventJSON is one occurrence of an event.
type eventJSON struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Place  string `json:"place,omitempty"`
	Notes  string `json:"notes,omitempty"`
	AllDay bool   `json:"allDay"`
	// Start and End are this occurrence on the event's own wall clock:
	// dates for a whole-day event, where End is its last day, and
	// 2006-01-02T15:04 otherwise.
	Start string `json:"start"`
	End   string `json:"end"`
	// At and Ends are the same as instants, for a timed event, so a page in
	// another zone can place it on its own clock.
	At   *time.Time `json:"at,omitempty"`
	Ends *time.Time `json:"ends,omitempty"`
	// First and Last are the event's first occurrence, which is what an
	// edit changes.
	First  string `json:"first"`
	Last   string `json:"last"`
	TZ     string `json:"tz"`
	Repeat string `json:"repeat,omitempty"`
	Until  string `json:"until,omitempty"`
	// Every is left out of an event that does not repeat. Days are three
	// letters each, Monday first. Recurs says the repeat in words.
	Every  int      `json:"every,omitempty"`
	Days   []string `json:"days,omitempty"`
	Recurs string   `json:"recurs,omitempty"`
	// Original is the start the repeat gives this time round, which is how
	// one time is named when it is left out, moved or put back. Moved says
	// it is not where the repeat has it. Excepted are the event's single
	// times that were left out or moved.
	Original string          `json:"original,omitempty"`
	Moved    bool            `json:"moved,omitempty"`
	Excepted []exceptionJSON `json:"excepted,omitempty"`
	Alerts   []int           `json:"alerts"`
	// Persona and Conversation say where it was added, and are empty for
	// one its person added here.
	Persona      string `json:"persona,omitempty"`
	Conversation string `json:"conversation,omitempty"`
	// From is sent for an event of an outside calendar, which the page
	// shows and does not offer to change.
	From *sourceJSON `json:"from,omitempty"`
	// RemovedAt and KeptUntil are sent for a removed event that is being kept.
	RemovedAt *time.Time `json:"removedAt,omitempty"`
	KeptUntil *time.Time `json:"keptUntil,omitempty"`
}

func occurrenceOut(o person.Occurrence) eventJSON {
	e := o.Event
	layout := clockLayout
	if e.AllDay {
		layout = dayLayout
	}
	out := eventJSON{
		ID: e.ID, Title: e.Title, Place: e.Place, Notes: e.Notes, AllDay: e.AllDay,
		Start: o.Start.Format(layout), End: o.End.Format(layout),
		First: e.Start.Format(layout), Last: e.End.Format(layout),
		TZ: e.Location().String(), Repeat: e.Repeat, Alerts: e.Alerts,
		Persona: e.Persona, Conversation: e.Conversation,
	}
	if out.Alerts == nil {
		out.Alerts = []int{}
	}
	if e.From != nil {
		out.From = &sourceJSON{Link: e.From.Link, Label: e.From.Label, Busy: e.From.Busy, OwnAlerts: e.From.OwnAlerts}
	}
	if !e.RemovedAt.IsZero() {
		at, until := e.RemovedAt, e.RemovedAt.Add(person.RemovedKeep)
		out.RemovedAt, out.KeptUntil = &at, &until
	}
	if e.Repeat != "" {
		out.Every, out.Recurs = e.Every, e.Recurrence()
		for _, d := range e.Days {
			out.Days = append(out.Days, person.DayName(d))
		}
		if !o.Original.IsZero() {
			out.Original, out.Moved = o.Original.Format(layout), o.Moved()
		}
		for _, x := range e.Exceptions {
			xj := exceptionJSON{Original: x.Original.Format(layout), Skipped: x.Skipped}
			if !x.Skipped {
				xj.Start, xj.End = x.Start.Format(layout), x.End.Format(layout)
			}
			out.Excepted = append(out.Excepted, xj)
		}
	}
	if !e.Until.IsZero() {
		out.Until = e.Until.Format(dayLayout)
	}
	if !e.AllDay {
		at, ends := o.Start, o.End
		out.At, out.Ends = &at, &ends
	}
	return out
}

// sourceJSON says which outside calendar an event came from.
type sourceJSON struct {
	Link      int64  `json:"link"`
	Label     string `json:"label"`
	Busy      bool   `json:"busy"`
	OwnAlerts bool   `json:"ownAlerts"`
}

// exceptionJSON is one time round that was left out or moved.
type exceptionJSON struct {
	Original string `json:"original"`
	Skipped  bool   `json:"skipped"`
	Start    string `json:"start,omitempty"`
	End      string `json:"end,omitempty"`
}

func eventOut(e person.Event) eventJSON {
	return occurrenceOut(person.Occurrence{Event: e, Start: e.Start, End: e.End})
}

// handleCalendar answers with what is in a span, or with the events that
// hold some words.
func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request, a *authn) {
	q := r.URL.Query()
	if words := strings.TrimSpace(q.Get("q")); words != "" {
		evs, err := a.home.Calendar().Search(words)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out := make([]eventJSON, 0, len(evs))
		for _, e := range evs {
			out = append(out, eventOut(e))
		}
		writeJSON(w, http.StatusOK, map[string]any{"events": out, "more": false})
		return
	}
	from, err1 := time.Parse(time.RFC3339, q.Get("from"))
	to, err2 := time.Parse(time.RFC3339, q.Get("to"))
	if err1 != nil || err2 != nil || !to.After(from) {
		s.fail(w, r, bad("a span needs a from and a later to"))
		return
	}
	if to.Sub(from) > maxCalendarSpan {
		s.fail(w, r, bad("that span is too long"))
		return
	}
	os, more, err := a.home.Calendar().Between(from, to)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]eventJSON, 0, len(os))
	for _, o := range os {
		out = append(out, occurrenceOut(o))
	}
	// The times left out are sent beside what is there, so that the page
	// can offer to put one back on the day it would have been.
	gone, err := a.home.Calendar().LeftOut(from, to)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	leftOut := make([]eventJSON, 0, len(gone))
	for _, o := range gone {
		leftOut = append(leftOut, occurrenceOut(o))
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out, "more": more, "leftOut": leftOut})
}

// eventIn is an event as the page sends one. Every field is sent every
// time: a change replaces the whole of what its person can edit.
type eventIn struct {
	Title  string   `json:"title"`
	Place  string   `json:"place"`
	Notes  string   `json:"notes"`
	AllDay bool     `json:"allDay"`
	Start  string   `json:"start"`
	End    string   `json:"end"`
	TZ     string   `json:"tz"`
	Repeat string   `json:"repeat"`
	Until  string   `json:"until"`
	Every  int      `json:"every"`
	Days   []string `json:"days"`
	Alerts []int    `json:"alerts"`
}

// onto writes what the page sent over an event, leaving its id and where it
// was first added.
func (in eventIn) onto(e *person.Event) error {
	e.Title, e.Place, e.Notes = in.Title, in.Place, in.Notes
	e.AllDay, e.TZ, e.Repeat, e.Alerts = in.AllDay, in.TZ, in.Repeat, in.Alerts
	e.Every, e.Days = in.Every, nil
	for _, name := range in.Days {
		d, ok := person.ParseDay(name)
		if !ok {
			return bad("that is not a day of the week")
		}
		e.Days = append(e.Days, d)
	}
	if in.TZ != "" {
		if _, err := time.LoadLocation(in.TZ); err != nil {
			return bad("that timezone is not one the box knows")
		}
	}
	loc, layout := e.Location(), clockLayout
	if in.AllDay {
		layout = dayLayout
	}
	var err error
	if e.Start, err = time.ParseInLocation(layout, in.Start, loc); err != nil {
		return bad("an event needs a time to start")
	}
	e.End = time.Time{}
	if in.End != "" {
		if e.End, err = time.ParseInLocation(layout, in.End, loc); err != nil {
			return bad("the end could not be read")
		}
	}
	e.Until = time.Time{}
	if in.Until != "" {
		if e.Until, err = time.ParseInLocation(dayLayout, in.Until, loc); err != nil {
			return bad("the last day of the repeat could not be read")
		}
	}
	return nil
}

func (s *Server) handleEventAdd(w http.ResponseWriter, r *http.Request, a *authn) {
	var in eventIn
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	var e person.Event
	if err := in.onto(&e); err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := a.home.Calendar().Add(e, a.home.Calendar().Now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"event": eventOut(out)})
}

func (s *Server) handleEventChange(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in eventIn
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	e, found, err := a.home.Calendar().Event(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found {
		s.fail(w, r, errNotFound)
		return
	}
	if e.From != nil {
		s.fail(w, r, person.ErrOutside)
		return
	}
	if err := in.onto(&e); err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := a.home.Calendar().Change(e, a.home.Calendar().Now())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"event": eventOut(out)})
}

func (s *Server) handleEventRemove(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	found, err := a.home.Calendar().Remove(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found {
		s.fail(w, r, errNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// occurrenceIn is what the page sends to leave out, move or put back one
// time round of a repeating event.
type occurrenceIn struct {
	// Action is skip, move or restore.
	Action   string `json:"action"`
	Original string `json:"original"`
	Start    string `json:"start"`
	End      string `json:"end"`
}

// handleOccurrence changes one time round of a repeating event and leaves
// the rest. It needs only the session, as changing the whole event does.
func (s *Server) handleOccurrence(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in occurrenceIn
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	cal := a.home.Calendar()
	e, found, err := cal.Event(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found {
		s.fail(w, r, errNotFound)
		return
	}
	loc, layout := e.Location(), clockLayout
	if e.AllDay {
		layout = dayLayout
	}
	original, err := time.ParseInLocation(layout, in.Original, loc)
	if err != nil {
		s.fail(w, r, bad("which time of the event could not be read"))
		return
	}
	var out person.Event
	switch in.Action {
	case "skip":
		out, err = cal.Except(id, person.Exception{Original: original, Skipped: true}, cal.Now())
	case "move":
		x := person.Exception{Original: original}
		if x.Start, err = time.ParseInLocation(layout, in.Start, loc); err != nil {
			s.fail(w, r, bad("a time that is moved needs a time to start"))
			return
		}
		if in.End != "" {
			if x.End, err = time.ParseInLocation(layout, in.End, loc); err != nil {
				s.fail(w, r, bad("the end could not be read"))
				return
			}
		}
		out, err = cal.Except(id, x, cal.Now())
	case "restore":
		out, err = cal.Restore(id, original, cal.Now())
	default:
		s.fail(w, r, bad("one time of an event can be skipped, moved or restored"))
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"event": eventOut(out)})
}

// handleRemoved lists the removed events still being kept.
func (s *Server) handleRemoved(w http.ResponseWriter, r *http.Request, a *authn) {
	evs, err := a.home.Calendar().Removed()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]eventJSON, 0, len(evs))
	for _, e := range evs {
		out = append(out, eventOut(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out, "keptDays": int(person.RemovedKeep.Hours() / 24)})
}

// handleRemovedPutBack returns a removed event to the calendar. It needs
// only the session: it restores what its person had, and adds nothing.
func (s *Server) handleRemovedPutBack(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := a.home.Calendar().PutBack(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"event": eventOut(out)})
}

// handleRemovedForget deletes a removed event for good.
func (s *Server) handleRemovedForget(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	found, err := a.home.Calendar().Forget(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found {
		s.fail(w, r, errNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
