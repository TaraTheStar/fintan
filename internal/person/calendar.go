// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The ways an event repeats. An empty Repeat is an event that happens once.
const (
	RepeatDaily   = "daily"
	RepeatWeekly  = "weekly"
	RepeatMonthly = "monthly"
	RepeatYearly  = "yearly"
)

// Event is one entry in a person's calendar.
//
// It is literal, as a Reminder is. There is no prompt, no command and no
// address in it, so nothing it holds can instruct a later conversation, and
// that is why a persona may add, move and remove one without an approval.
type Event struct {
	ID    int64
	Title string
	Place string
	Notes string
	// AllDay marks an event that covers whole days. Start and End are then
	// midnight, in the event's location, of its first and its last day.
	AllDay bool
	// Start and End are the first occurrence. Both are in Location().
	Start time.Time
	End   time.Time
	// TZ names the zone the wall clock is read in. Empty is the box's own.
	TZ string
	// Repeat is how it comes round again, and Until the last day an
	// occurrence may start on. A zero Until is a repeat with no end.
	Repeat string
	Until  time.Time
	// Every is how many days, weeks, months or years lie between one time
	// round and the next; 1 is each of them. Days are the days of the week
	// a weekly repeat falls on, Monday first; none is the day it starts on.
	Every int
	Days  []time.Weekday
	// Exceptions are the times round that are not as the repeat has them,
	// oldest first. The store fills them in; setting them here changes
	// nothing.
	Exceptions []Exception
	// Alerts are how many minutes before each start its person is told.
	Alerts []int
	// Persona and Conversation say where it was added. They are provenance
	// and decide nothing about who sees it.
	Persona      string
	Conversation string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	// RemovedAt is when it was removed, for one that is being kept in case
	// its person wants it back. Zero for an event that is there.
	RemovedAt time.Time
	// From says which outside calendar the event came from. Nil for one of
	// the person's own. An event with it is numbered from OutsideIDBase,
	// is read-only apart from its alerts, and its words are not its
	// person's.
	From *Source
}

// Location resolves TZ, falling back to the box's own location, as a
// reminder's does.
func (e Event) Location() *time.Location {
	if e.TZ == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(e.TZ)
	if err != nil {
		return time.Local
	}
	return loc
}

// Exception is one time round of a repeating event that was left out or
// moved. It is as literal as the event: a time, and nothing else.
type Exception struct {
	// Original is the start the repeat gives this time round. It is what
	// names the occurrence, wherever it was moved to.
	Original time.Time
	// Skipped is an occurrence left out. Otherwise Start and End are where
	// it was moved to, as an event's are.
	Skipped bool
	Start   time.Time
	End     time.Time
}

// Occurrence is one time an event happens. For an event that does not
// repeat it is the event itself.
type Occurrence struct {
	Event Event
	Start time.Time
	// End is the last instant it covers for a timed event, and midnight of
	// its last day for a whole-day one.
	End time.Time
	// Original is the start the repeat gave it, which is Start unless this
	// one time was moved.
	Original time.Time
}

// Moved reports whether this one time was moved from where its repeat has it.
func (o Occurrence) Moved() bool { return !o.Original.IsZero() && !o.Original.Equal(o.Start) }

// Until is the instant the occurrence is over.
func (o Occurrence) Until() time.Time {
	if o.Event.AllDay {
		return o.End.AddDate(0, 0, 1)
	}
	return o.End
}

// The bounds on a calendar. As with reminders they are volume, not
// containment: an event grants nothing, but a persona that can add one can
// add ten thousand.
const (
	// MaxEvents is how many events one person's calendar holds.
	MaxEvents = 5000
	// MaxEventTitle, MaxEventPlace and MaxEventNotes bound an event's words.
	MaxEventTitle = 200
	MaxEventPlace = 200
	MaxEventNotes = 4000
	// MaxEventAlerts is how many alerts one event carries, and
	// MaxAlertMinutes how long before its start one may come.
	MaxEventAlerts  = 4
	MaxAlertMinutes = 4 * 7 * 24 * 60
	// MaxRepeatEvery is the most days, weeks, months or years a repeat
	// steps over at a time.
	MaxRepeatEvery = 99
	// RemovedKeep is how long a removed event is kept before it is deleted,
	// and MaxRemovedEvents how many are kept at once; past that the ones
	// removed longest ago go first.
	RemovedKeep      = 30 * 24 * time.Hour
	MaxRemovedEvents = 5000
	// MaxEventExceptions is how many single times one event may have left
	// out or moved.
	MaxEventExceptions = 500
	// MaxEventDays is how long one occurrence may last.
	MaxEventDays = 366
	// MaxOccurrences is how many a single question about a span answers
	// with. A daily event asked about over a decade stops here.
	MaxOccurrences = 1000
)

const (
	clockLayout = "2006-01-02T15:04"
	dayLayout   = "2006-01-02"
)

// check normalises an event and refuses one the calendar cannot hold.
func (e *Event) check() error {
	e.Title = strings.Join(strings.Fields(e.Title), " ")
	e.Place = strings.Join(strings.Fields(e.Place), " ")
	e.Notes = strings.TrimSpace(e.Notes)
	switch {
	case e.Title == "":
		return refuse("an event needs a title")
	case len(e.Title) > MaxEventTitle:
		return refuse("an event's title is limited to %d bytes", MaxEventTitle)
	case len(e.Place) > MaxEventPlace:
		return refuse("an event's place is limited to %d bytes", MaxEventPlace)
	case len(e.Notes) > MaxEventNotes:
		return refuse("an event's notes are limited to %d bytes", MaxEventNotes)
	case e.Start.IsZero():
		return refuse("an event needs a time to start")
	}
	if e.TZ != "" {
		if _, err := time.LoadLocation(e.TZ); err != nil {
			return refuse("unknown timezone %q (want an IANA name like \"America/Toronto\")", e.TZ)
		}
	}
	loc := e.Location()
	if e.End.IsZero() {
		e.End = e.Start
	}
	if e.AllDay {
		// A whole day is a date, not an instant: it is taken as written and
		// placed in the event's zone, never converted into it.
		e.Start, e.End = dayIn(e.Start, loc), dayIn(e.End, loc)
	} else {
		e.Start, e.End = e.Start.In(loc).Truncate(time.Minute), e.End.In(loc).Truncate(time.Minute)
	}
	if y := e.Start.Year(); y < 1900 || y > 2200 {
		return refuse("the year %d is outside what a calendar holds", y)
	}
	if e.End.Before(e.Start) {
		return refuse("an event cannot end before it starts")
	}
	if e.End.Sub(e.Start) > MaxEventDays*24*time.Hour {
		return refuse("an event lasts at most %d days", MaxEventDays)
	}
	if e.Every == 0 {
		e.Every = 1
	}
	switch e.Repeat {
	case "":
		e.Until, e.Every, e.Days = time.Time{}, 1, nil
	case RepeatDaily, RepeatWeekly, RepeatMonthly, RepeatYearly:
		if e.Every < 1 || e.Every > MaxRepeatEvery {
			return refuse("a repeat steps over between 1 and %d at a time", MaxRepeatEvery)
		}
		if err := e.checkDays(); err != nil {
			return err
		}
		// A repeat that overlapped itself would be the same event several
		// times over on every day it covers.
		if e.End.Sub(e.Start) >= e.period() {
			return refuse("an event that repeats %s has to be shorter than the gap to its next time round", e.Recurrence())
		}
		if !e.Until.IsZero() {
			e.Until = dayIn(e.Until, loc)
			if e.Until.Before(dayIn(e.Start, loc)) {
				return refuse("a repeat cannot stop before the event first happens")
			}
		}
	default:
		return refuse("repeat %q is not one of daily, weekly, monthly, yearly", e.Repeat)
	}
	if len(e.Alerts) > MaxEventAlerts {
		return refuse("an event carries at most %d alerts", MaxEventAlerts)
	}
	seen := map[int]bool{}
	alerts := e.Alerts[:0:0]
	for _, m := range e.Alerts {
		if m < 0 || m > MaxAlertMinutes {
			return refuse("an alert comes at most %d days before its event", MaxAlertMinutes/(24*60))
		}
		if !seen[m] {
			seen[m] = true
			alerts = append(alerts, m)
		}
	}
	sort.Ints(alerts)
	e.Alerts = alerts
	return nil
}

// checkDays normalises the days of the week a repeat falls on: sorted from
// Monday, each once, and none at all when they say only what the start
// already does.
func (e *Event) checkDays() error {
	if len(e.Days) == 0 {
		e.Days = nil
		return nil
	}
	if e.Repeat != RepeatWeekly {
		return refuse("days of the week go with a weekly repeat, not a %s one", e.Repeat)
	}
	var on [7]bool
	for _, d := range e.Days {
		if d < time.Sunday || d > time.Saturday {
			return refuse("%d is not a day of the week", int(d))
		}
		on[fromMonday(d)] = true
	}
	// The first time is one of the times, so the day it falls on has to be
	// one of the days. Adding it silently would put the event on a day
	// nobody asked for.
	if first := e.Start.Weekday(); !on[fromMonday(first)] {
		return refuse("the event first happens on a %s, which is not one of its days; start it on one of them", first)
	}
	e.Days = nil
	for i, is := range on {
		if is {
			e.Days = append(e.Days, time.Weekday((i+1)%7))
		}
	}
	if len(e.Days) == 1 {
		e.Days = nil
	}
	return nil
}

// fromMonday counts a day of the week from Monday, which is where a week
// starts here: "every second week on Monday and Sunday" is then one week on
// and one week off, not a Sunday in one week and a Monday in the next.
func fromMonday(d time.Weekday) int { return (int(d) + 6) % 7 }

// period is the shortest gap between two starts of a repeating event.
func (e Event) period() time.Duration {
	every := time.Duration(max(e.Every, 1))
	const day = 24 * time.Hour
	switch e.Repeat {
	case RepeatDaily:
		return every * day
	case RepeatWeekly:
		week := every * 7 * day
		if len(e.Days) == 0 {
			return week
		}
		// The gap from the last day of one week round to the first of the next.
		gap := week - time.Duration(fromMonday(e.Days[len(e.Days)-1])-fromMonday(e.Days[0]))*day
		for i := 1; i < len(e.Days); i++ {
			gap = min(gap, time.Duration(fromMonday(e.Days[i])-fromMonday(e.Days[i-1]))*day)
		}
		return gap
	case RepeatMonthly:
		return every * 28 * day
	default:
		return every * 365 * day
	}
}

// dayIn is the start in loc of the date t names where t is.
func dayIn(t time.Time, loc *time.Location) time.Time {
	return startOfDay(t.Year(), t.Month(), t.Day(), loc)
}

// startOfDay is the first instant of a date in loc. That is midnight, but
// for the days on which a place puts its clocks forward at midnight: there
// is no midnight then, and asking for it gives an hour that belongs to the
// evening before, which would put a day's event on the day before it.
func startOfDay(y int, m time.Month, d int, loc *time.Location) time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	// The date as the calendar counts it, so the 31st of a short month
	// still means the day it runs over to.
	want := time.Date(y, m, d, 12, 0, 0, 0, time.UTC).Day()
	// No place moves its clocks by more than a couple of hours.
	for i := 0; i < 8 && t.Day() != want; i++ {
		t = t.Add(30 * time.Minute)
	}
	return t
}

// nth returns the event's nth occurrence, counting the first as zero. ok is
// false for a step that lands on a day that does not exist: the 31st in a
// month of thirty days, or the 29th of February in most years. Such a step
// is skipped, not moved to another day.
//
// The step is taken on the wall clock, not by adding hours, so an event at
// 09:00 stays at 09:00 when the clocks change.
func (e Event) nth(n int) (Occurrence, bool) {
	s := e.Start
	y, m, d := s.Date()
	every := max(e.Every, 1)
	switch e.Repeat {
	case RepeatDaily:
		d += every * n
	case RepeatWeekly:
		if k := len(e.Days); k > 0 {
			// Counted through the weeks it happens in, a day at a time, from
			// the Monday of the week it starts in. The days of that first
			// week that come before the start are not occurrences.
			first, day := fromMonday(s.Weekday()), fromMonday(e.Days[n%k])
			if n < k && day < first {
				return Occurrence{}, false
			}
			d += 7*every*(n/k) + day - first
		} else {
			d += 7 * every * n
		}
	case RepeatMonthly:
		m += time.Month(every * n)
	case RepeatYearly:
		y += every * n
	default:
		if n != 0 {
			return Occurrence{}, false
		}
	}
	start := time.Date(y, m, d, s.Hour(), s.Minute(), 0, 0, s.Location())
	if e.AllDay {
		start = startOfDay(y, m, d, s.Location())
	}
	switch e.Repeat {
	case RepeatMonthly, RepeatYearly:
		if start.Day() != s.Day() {
			return Occurrence{}, false
		}
	}
	var end time.Time
	if e.AllDay {
		days := int(e.End.Sub(e.Start).Hours()/24 + 0.5)
		end = start.AddDate(0, 0, days)
	} else {
		end = start.Add(e.End.Sub(e.Start))
	}
	return Occurrence{Event: e, Start: start, End: end, Original: start}, true
}

// stamp writes a start the way the event's own wall clock is stored.
func (e Event) stamp(t time.Time) string {
	if e.AllDay {
		return t.Format(dayLayout)
	}
	return t.Format(clockLayout)
}

// What one search of the calendar reads of what it was asked: this many
// bytes, and this many words of them.
const (
	MaxSearchQuery = 400
	MaxSearchWords = 12
)

// maxSteps bounds one walk over a repeat's occurrences.
const maxSteps = 200000

// walk calls visit for each occurrence that is not over by from, in order,
// until visit returns false or the repeat ends. A time that was left out is
// not visited, and one that was moved is visited where it was moved to.
func (e Event) walk(from time.Time, visit func(Occurrence) bool) {
	current := func(o Occurrence) bool {
		return o.Until().After(from) || (!o.Event.AllDay && o.Start.Equal(o.End) && !o.Start.Before(from))
	}
	// The moved ones are kept aside in the order they now fall in and let
	// out between the others, so that what is visited stays in order.
	var moved []Occurrence
	excepted := make(map[string]bool, len(e.Exceptions))
	for _, x := range e.Exceptions {
		excepted[e.stamp(x.Original)] = true
		if o := (Occurrence{Event: e, Start: x.Start, End: x.End, Original: x.Original}); !x.Skipped && current(o) {
			moved = append(moved, o)
		}
	}
	sort.SliceStable(moved, func(i, j int) bool { return moved[i].Start.Before(moved[j].Start) })
	// before lets out the moved ones that start before t, and reports
	// whether to go on.
	before := func(t time.Time, all bool) bool {
		for len(moved) > 0 && (all || moved[0].Start.Before(t)) {
			o := moved[0]
			moved = moved[1:]
			if !visit(o) {
				return false
			}
		}
		return true
	}

	n := 0
	// A daily or weekly repeat is entered near from, not at its first day:
	// the steps are of a known length, so the ones long past can be skipped.
	if step := map[string]int{RepeatDaily: 1, RepeatWeekly: 7}[e.Repeat] * max(e.Every, 1); step > 0 {
		// Counted in seconds since the epoch and not as a Duration, which
		// holds less than three hundred years.
		if days := int((from.Unix() - e.Start.Unix()) / 86400); days > 2*step {
			n = (days - step) / step
			n -= (MaxEventDays + step) / step
			if n < 0 {
				n = 0
			}
			// That was counted in rounds; a weekly repeat on several days
			// has several occurrences in each.
			n *= max(len(e.Days), 1)
		}
	}
	// A monthly or yearly repeat is entered near from as well. Its steps
	// are not of one length, so it is entered early by more than the longest
	// event lasts, counted in the shortest months and years there are.
	every := max(e.Every, 1)
	switch e.Repeat {
	case RepeatMonthly:
		months := (from.Year()-e.Start.Year())*12 + int(from.Month()) - int(e.Start.Month())
		n = max(0, (months-MaxEventDays/28-2)/every)
	case RepeatYearly:
		n = max(0, (from.Year()-e.Start.Year()-MaxEventDays/365-2)/every)
	}
	for steps := 0; steps < maxSteps; steps, n = steps+1, n+1 {
		o, ok := e.nth(n)
		if e.Repeat == "" && !ok {
			return
		}
		if ok {
			if !e.Until.IsZero() && o.Start.After(e.Until.AddDate(0, 0, 1).Add(-time.Nanosecond)) {
				break
			}
			if current(o) && !excepted[e.stamp(o.Start)] {
				if !before(o.Start, false) || !visit(o) {
					return
				}
			}
		}
		if e.Repeat == "" {
			return
		}
	}
	before(time.Time{}, true)
}

// scheduled reports whether the repeat itself, exceptions aside, has an
// occurrence starting at t.
func (e Event) scheduled(t time.Time) bool {
	bare := e
	bare.Exceptions = nil
	var found bool
	bare.walk(t, func(o Occurrence) bool {
		found = o.Start.Equal(t)
		return o.Start.Before(t)
	})
	return found
}

// On finds the one occurrence somebody means by a moment, or by a date when
// day is true: the one that starts then, where it now is.
func (e Event) On(at time.Time, day bool) (Occurrence, error) {
	if e.Repeat == "" {
		return Occurrence{}, refuse("the event does not repeat, so there is no one time of it to pick out")
	}
	loc := e.Location()
	from, to := at.In(loc), at.In(loc).Add(time.Minute)
	if day || e.AllDay {
		from = dayIn(at, loc)
		to = from.AddDate(0, 0, 1)
	}
	var found []Occurrence
	// The walk is entered early enough to meet one that began before the
	// day and is still going, and those are not what was meant.
	e.walk(from, func(o Occurrence) bool {
		if !o.Start.Before(to) {
			return false
		}
		if !o.Start.Before(from) {
			found = append(found, o)
		}
		return true
	})
	switch len(found) {
	case 0:
		return Occurrence{}, refuse("the event has no time that starts on %s", from.Format("Mon 2 Jan 2006"))
	case 1:
		return found[0], nil
	default:
		return Occurrence{}, refuse("the event has %d times that start on %s; name the one by its moment", len(found), from.Format("Mon 2 Jan 2006"))
	}
}

// Between returns the occurrences that overlap [from, to), soonest first.
func (e Event) Between(from, to time.Time) []Occurrence {
	var out []Occurrence
	e.walk(from, func(o Occurrence) bool {
		if !o.Start.Before(to) {
			return false
		}
		out = append(out, o)
		return len(out) < MaxOccurrences
	})
	return out
}

// Next returns the first occurrence that starts after t.
func (e Event) Next(t time.Time) (Occurrence, bool) {
	var found Occurrence
	var ok bool
	e.walk(t, func(o Occurrence) bool {
		if o.Start.After(t) {
			found, ok = o, true
			return false
		}
		return true
	})
	return found, ok
}

// Recurrence says how an event repeats, the way somebody would say it.
func (e Event) Recurrence() string {
	if e.Repeat == "" {
		return ""
	}
	out := e.Repeat
	if e.Every > 1 {
		unit := map[string]string{RepeatDaily: "days", RepeatWeekly: "weeks", RepeatMonthly: "months", RepeatYearly: "years"}[e.Repeat]
		out = fmt.Sprintf("every %d %s", e.Every, unit)
	}
	if len(e.Days) > 0 {
		names := make([]string, len(e.Days))
		for i, d := range e.Days {
			names[i] = d.String()[:3]
		}
		out += " on " + strings.Join(names, ", ")
	}
	if !e.Until.IsZero() {
		out += " until " + e.Until.Format("2 Jan 2006")
	}
	return out
}

// dayNames are the days of the week as they are stored and as a tool or a
// page names them.
var dayNames = [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// DayName is the three letters a day of the week is written with.
func DayName(d time.Weekday) string { return dayNames[d] }

// ParseDay reads a day of the week from its name or the start of it:
// "mon", "Monday", "TU".
func ParseDay(s string) (time.Weekday, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) < 2 {
		return 0, false
	}
	for i := range dayNames {
		if strings.HasPrefix(strings.ToLower(time.Weekday(i).String()), s) {
			return time.Weekday(i), true
		}
	}
	return 0, false
}

// ---- the store ----

const eventCols = `id, title, place, notes, all_day, starts, ends, tz, repeat, until, every, days, alerts, persona, conversation, created_at, updated_at, removed_at`

func scanEvent(sc interface{ Scan(...any) error }) (Event, error) {
	var e Event
	var starts, ends, until, days, alerts, created, updated, removed string
	if err := sc.Scan(&e.ID, &e.Title, &e.Place, &e.Notes, &e.AllDay, &starts, &ends, &e.TZ,
		&e.Repeat, &until, &e.Every, &days, &alerts, &e.Persona, &e.Conversation, &created, &updated, &removed); err != nil {
		return Event{}, err
	}
	if removed != "" {
		e.RemovedAt = parseTime(removed)
	}
	for _, f := range strings.Split(days, ",") {
		if d, ok := ParseDay(f); ok {
			e.Days = append(e.Days, d)
		}
	}
	loc, layout := e.Location(), clockLayout
	if e.AllDay {
		layout = dayLayout
	}
	e.Start, _ = time.ParseInLocation(layout, starts, loc)
	e.End, _ = time.ParseInLocation(layout, ends, loc)
	if until != "" {
		e.Until, _ = time.ParseInLocation(dayLayout, until, loc)
	}
	for _, f := range strings.Split(alerts, ",") {
		if m, err := strconv.Atoi(f); err == nil {
			e.Alerts = append(e.Alerts, m)
		}
	}
	e.CreatedAt, e.UpdatedAt = parseTime(created), parseTime(updated)
	return e, nil
}

// queryer is what a read needs, in a transaction or outside one.
type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// loadExceptions fills in the exceptions of the events given, which are
// changed in place.
func loadExceptions(q queryer, evs ...*Event) error {
	byID := make(map[int64]*Event, len(evs))
	for _, e := range evs {
		e.Exceptions = nil
		if e.Repeat != "" {
			byID[e.ID] = e
		}
	}
	if len(byID) == 0 {
		return nil
	}
	query, args := `SELECT event, occurrence, starts, ends FROM event_exceptions`, []any(nil)
	if len(byID) == 1 {
		query += ` WHERE event = ?`
		for id := range byID {
			args = append(args, id)
		}
	}
	rows, err := q.Query(query+` ORDER BY event, occurrence`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var occ, starts, ends string
		if err := rows.Scan(&id, &occ, &starts, &ends); err != nil {
			return err
		}
		e := byID[id]
		if e == nil {
			continue
		}
		loc, layout := e.Location(), clockLayout
		if e.AllDay {
			layout = dayLayout
		}
		x := Exception{Skipped: starts == ""}
		if x.Original, err = time.ParseInLocation(layout, occ, loc); err != nil {
			continue
		}
		if !x.Skipped {
			x.Start, _ = time.ParseInLocation(layout, starts, loc)
			x.End, _ = time.ParseInLocation(layout, ends, loc)
		}
		e.Exceptions = append(e.Exceptions, x)
	}
	return rows.Err()
}

// columns renders the parts of an event that are stored as text.
func (e Event) columns() (starts, ends, until, days, alerts string) {
	layout := clockLayout
	if e.AllDay {
		layout = dayLayout
	}
	starts, ends = e.Start.Format(layout), e.End.Format(layout)
	if !e.Until.IsZero() {
		until = e.Until.Format(dayLayout)
	}
	on := make([]string, len(e.Days))
	for i, d := range e.Days {
		on[i] = DayName(d)
	}
	parts := make([]string, len(e.Alerts))
	for i, m := range e.Alerts {
		parts[i] = strconv.Itoa(m)
	}
	return starts, ends, until, strings.Join(on, ","), strings.Join(parts, ",")
}

// AddEvent puts an event in the calendar and queues its alerts, returning
// it with its id. now is passed so that which alerts are still to come is
// measured on the caller's clock.
func (s *Store) AddEvent(e Event, now time.Time) (Event, error) {
	if err := e.check(); err != nil {
		return Event{}, err
	}
	n, err := s.CountEvents()
	if err != nil {
		return Event{}, err
	}
	if n >= MaxEvents {
		return Event{}, refuse("the calendar already holds %d events, which is the limit; one has to be removed first", n)
	}
	e.CreatedAt, e.UpdatedAt = now, now
	starts, ends, until, days, alerts := e.columns()
	stamp := now.UTC().Format(time.RFC3339)
	tx, err := s.db.Begin()
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`INSERT INTO events (title, place, notes, all_day, starts, ends, tz, repeat, until, every, days, alerts, persona, conversation, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Title, e.Place, e.Notes, e.AllDay, starts, ends, e.TZ, e.Repeat, until, e.Every, days, alerts, e.Persona, e.Conversation, stamp, stamp)
	if err != nil {
		return Event{}, err
	}
	if e.ID, err = res.LastInsertId(); err != nil {
		return Event{}, err
	}
	if err := queueAlerts(tx, e, now); err != nil {
		return Event{}, err
	}
	return e, tx.Commit()
}

// ChangeEvent replaces an event's contents, keeping where it was first
// added, and queues its alerts afresh.
func (s *Store) ChangeEvent(e Event, now time.Time) (Event, error) {
	if e.ID >= OutsideIDBase {
		// The alerts are its person's; everything else is its calendar's
		// and is left as it was read.
		return s.setOutsideAlerts(e.ID, e.Alerts, true, now)
	}
	if err := e.check(); err != nil {
		return Event{}, err
	}
	starts, ends, until, days, alerts := e.columns()
	tx, err := s.db.Begin()
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`UPDATE events SET title = ?, place = ?, notes = ?, all_day = ?, starts = ?, ends = ?, tz = ?, repeat = ?, until = ?, every = ?, days = ?, alerts = ?, updated_at = ?
		 WHERE id = ? AND removed_at = ''`,
		e.Title, e.Place, e.Notes, e.AllDay, starts, ends, e.TZ, e.Repeat, until, e.Every, days, alerts, now.UTC().Format(time.RFC3339), e.ID)
	if err != nil {
		return Event{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Event{}, ErrNotFound
	}
	// A time left out or moved stays so while the repeat still has that
	// time. One the change took away, by moving the event or ending its
	// repeat sooner, has nothing left to be an exception to.
	if err := loadExceptions(tx, &e); err != nil {
		return Event{}, err
	}
	kept := e.Exceptions[:0:0]
	for _, x := range e.Exceptions {
		if e.scheduled(x.Original) {
			kept = append(kept, x)
			continue
		}
		if _, err := tx.Exec(`DELETE FROM event_exceptions WHERE event = ? AND occurrence = ?`, e.ID, e.stamp(x.Original)); err != nil {
			return Event{}, err
		}
	}
	if e.Repeat == "" {
		if _, err := tx.Exec(`DELETE FROM event_exceptions WHERE event = ?`, e.ID); err != nil {
			return Event{}, err
		}
	}
	e.Exceptions = kept
	if err := queueAlerts(tx, e, now); err != nil {
		return Event{}, err
	}
	e.UpdatedAt = now
	return e, tx.Commit()
}

// Except leaves out or moves one time round of a repeating event, named by
// the start its repeat gives it, and returns the event as it then is. Doing
// it again to the same time replaces what was done before.
func (s *Store) Except(id int64, x Exception, now time.Time) (Event, error) {
	return s.except(id, x.Original, &x, now)
}

// Restore puts one time round back as the repeat has it.
func (s *Store) Restore(id int64, original time.Time, now time.Time) (Event, error) {
	return s.except(id, original, nil, now)
}

func (s *Store) except(id int64, original time.Time, x *Exception, now time.Time) (Event, error) {
	if id >= OutsideIDBase {
		return Event{}, ErrOutside
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	e, err := scanEvent(tx.QueryRow(`SELECT `+eventCols+` FROM events WHERE id = ? AND removed_at = ''`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	if err != nil {
		return Event{}, err
	}
	if err := loadExceptions(tx, &e); err != nil {
		return Event{}, err
	}
	loc := e.Location()
	if e.Repeat == "" {
		return Event{}, refuse("the event does not repeat, so there is no one time of it to leave out or move")
	}
	if e.AllDay {
		original = dayIn(original, loc)
	} else {
		original = original.In(loc).Truncate(time.Minute)
	}
	key := e.stamp(original)
	if x == nil {
		res, err := tx.Exec(`DELETE FROM event_exceptions WHERE event = ? AND occurrence = ?`, id, key)
		if err != nil {
			return Event{}, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return Event{}, refuse("that time was not left out or moved, so there is nothing to put back")
		}
	} else {
		if !e.scheduled(original) {
			return Event{}, refuse("the event's repeat has no time starting %s", key)
		}
		var starts, ends string
		if !x.Skipped {
			start, end := x.Start, x.End
			if end.IsZero() {
				end = start
			}
			if e.AllDay {
				start, end = dayIn(start, loc), dayIn(end, loc)
			} else {
				start, end = start.In(loc).Truncate(time.Minute), end.In(loc).Truncate(time.Minute)
			}
			switch {
			case start.IsZero():
				return Event{}, refuse("a time that is moved needs somewhere to move to")
			case start.Year() < 1900 || start.Year() > 2200:
				return Event{}, refuse("the year %d is outside what a calendar holds", start.Year())
			case end.Before(start):
				return Event{}, refuse("an event cannot end before it starts")
			case end.Sub(start) > MaxEventDays*24*time.Hour:
				return Event{}, refuse("an event lasts at most %d days", MaxEventDays)
			}
			starts, ends = e.stamp(start), e.stamp(end)
		}
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM event_exceptions WHERE event = ? AND occurrence <> ?`, id, key).Scan(&n); err != nil {
			return Event{}, err
		}
		if n >= MaxEventExceptions {
			return Event{}, refuse("the event already has %d single times left out or moved, which is the limit", n)
		}
		if _, err := tx.Exec(`INSERT INTO event_exceptions (event, occurrence, starts, ends) VALUES (?, ?, ?, ?)
			ON CONFLICT (event, occurrence) DO UPDATE SET starts = excluded.starts, ends = excluded.ends`, id, key, starts, ends); err != nil {
			return Event{}, err
		}
	}
	if _, err := tx.Exec(`UPDATE events SET updated_at = ? WHERE id = ?`, now.UTC().Format(time.RFC3339), id); err != nil {
		return Event{}, err
	}
	if err := loadExceptions(tx, &e); err != nil {
		return Event{}, err
	}
	// The alerts queued are for the next time round, which this may have
	// just left out or moved.
	if err := queueAlerts(tx, e, now); err != nil {
		return Event{}, err
	}
	e.UpdatedAt = now
	return e, tx.Commit()
}

// Event returns one by id. found is false, with no error, when it is absent.
func (s *Store) Event(id int64) (Event, bool, error) {
	if id >= OutsideIDBase {
		return s.outsideEvent(s.db, id)
	}
	e, err := scanEvent(s.db.QueryRow(`SELECT `+eventCols+` FROM events WHERE id = ? AND removed_at = ''`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, false, nil
	}
	if err != nil {
		return Event{}, false, err
	}
	if err := loadExceptions(s.db, &e); err != nil {
		return Event{}, false, err
	}
	return e, true, nil
}

// RemoveEvent takes an event out of the calendar and drops the alerts
// queued for it, reporting whether it was there. The event itself is kept
// for RemovedKeep, out of every list, search and alert, so that its person
// can put it back.
func (s *Store) RemoveEvent(id int64, now time.Time) (bool, error) {
	if id >= OutsideIDBase {
		return false, ErrOutside
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE events SET removed_at = ? WHERE id = ? AND removed_at = ''`, now.UTC().Format(time.RFC3339), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM event_alerts WHERE event = ?`, id); err != nil {
		return false, err
	}
	if err := purgeRemoved(tx, now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// RemovedEvents returns the removed events still being kept, the one
// removed last first.
func (s *Store) RemovedEvents(now time.Time) ([]Event, error) {
	return s.events(`WHERE removed_at > ? ORDER BY removed_at DESC, id DESC`, now.Add(-RemovedKeep).UTC().Format(time.RFC3339))
}

// RestoreEvent puts a removed event back as it was, with the single times
// that had been left out or moved, and queues its alerts again.
func (s *Store) RestoreEvent(id int64, now time.Time) (Event, error) {
	n, err := s.CountEvents()
	if err != nil {
		return Event{}, err
	}
	if n >= MaxEvents {
		return Event{}, refuse("the calendar already holds %d events, which is the limit; one has to be removed first", n)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE events SET removed_at = '' WHERE id = ? AND removed_at > ?`, id, now.Add(-RemovedKeep).UTC().Format(time.RFC3339))
	if err != nil {
		return Event{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Event{}, ErrNotFound
	}
	e, err := scanEvent(tx.QueryRow(`SELECT `+eventCols+` FROM events WHERE id = ?`, id))
	if err != nil {
		return Event{}, err
	}
	if err := loadExceptions(tx, &e); err != nil {
		return Event{}, err
	}
	if err := queueAlerts(tx, e, now); err != nil {
		return Event{}, err
	}
	return e, tx.Commit()
}

// DeleteRemovedEvent deletes a removed event for good, reporting whether
// there was one. An event that is still in the calendar is not touched.
func (s *Store) DeleteRemovedEvent(id int64) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	n, err := deleteEvents(tx, `id = ? AND removed_at <> ''`, id)
	if err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}

// PurgeRemovedEvents deletes the removed events whose time is up.
func (s *Store) PurgeRemovedEvents(now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := purgeRemoved(tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

func purgeRemoved(tx *sql.Tx, now time.Time) error {
	if _, err := deleteEvents(tx, `removed_at <> '' AND removed_at <= ?`, now.Add(-RemovedKeep).UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	_, err := deleteEvents(tx, `id IN (SELECT id FROM events WHERE removed_at <> '' ORDER BY removed_at DESC, id DESC LIMIT -1 OFFSET ?)`, MaxRemovedEvents)
	return err
}

// deleteEvents deletes the events a condition picks, with what hangs on them.
func deleteEvents(tx *sql.Tx, where string, args ...any) (int64, error) {
	for _, table := range []string{"event_alerts", "event_exceptions"} {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE event IN (SELECT id FROM events WHERE `+where+`)`, args...); err != nil {
			return 0, err
		}
	}
	res, err := tx.Exec(`DELETE FROM events WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountEvents reports how many events the calendar holds.
func (s *Store) CountEvents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM events WHERE removed_at = ''`).Scan(&n)
	return n, err
}

func (s *Store) events(where string, args ...any) ([]Event, error) {
	rows, err := s.db.Query(`SELECT `+eventCols+` FROM events `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	each := make([]*Event, len(out))
	for i := range out {
		each[i] = &out[i]
	}
	return out, loadExceptions(s.db, each...)
}

// Occurrences returns everything in the calendar that overlaps [from, to),
// soonest first, and whether there was more than one answer holds.
func (s *Store) Occurrences(from, to time.Time) ([]Occurrence, bool, error) {
	// The wall clocks are stored in each event's own zone, so the rows are
	// narrowed with two days to spare and measured exactly afterwards.
	lo := from.AddDate(0, 0, -MaxEventDays-2).UTC().Format(dayLayout)
	hi := to.AddDate(0, 0, 2).UTC().Format(dayLayout)
	evs, err := s.events(`WHERE removed_at = '' AND (repeat <> '' OR (starts >= ? AND starts <= ?))`, lo, hi)
	if err != nil {
		return nil, false, err
	}
	// Only the soonest are answered with, so the walk over each event stops
	// at the latest start that could still be among them. A calendar full
	// of repeats over a long span would otherwise be laid out whole, every
	// day of every one, to keep a thousandth of it.
	var out []Occurrence
	var last time.Time
	soonest := func() {
		sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
		if len(out) > MaxOccurrences {
			// One past what is answered with, so that "there was more" is
			// still known.
			out = out[:MaxOccurrences+1]
			last = out[MaxOccurrences].Start
		}
	}
	for _, e := range evs {
		n := 0
		e.walk(from, func(o Occurrence) bool {
			if !o.Start.Before(to) || (!last.IsZero() && o.Start.After(last)) {
				return false
			}
			out = append(out, o)
			n++
			return n <= MaxOccurrences
		})
		if len(out) > 4*MaxOccurrences {
			soonest()
		}
	}
	theirs, err := s.outsideBetween(from, to)
	if err != nil {
		return nil, false, err
	}
	out = append(out, theirs...)
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		return out[i].Event.ID < out[j].Event.ID
	})
	if len(out) > MaxOccurrences {
		return out[:MaxOccurrences], true, nil
	}
	return out, false, nil
}

// LeftOut returns the times of repeating events that were left out and
// would have started in [from, to), soonest first: what a page shows so
// that one can be put back.
func (s *Store) LeftOut(from, to time.Time) ([]Occurrence, error) {
	evs, err := s.events(`WHERE removed_at = '' AND repeat <> ''`)
	if err != nil {
		return nil, err
	}
	var out []Occurrence
	for _, e := range evs {
		for _, x := range e.Exceptions {
			if x.Skipped && !x.Original.Before(from) && x.Original.Before(to) {
				out = append(out, Occurrence{Event: e, Start: x.Original, End: x.Original, Original: x.Original})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}

// SearchEvents finds events whose title, place or notes hold every word of
// query, the ones starting latest first.
func (s *Store) SearchEvents(query string, limit int) ([]Event, error) {
	// Each word is looked for in three places in every event, so what one
	// search costs is bounded here, for the page and for a persona alike.
	if len(query) > MaxSearchQuery {
		query = strings.ToValidUTF8(query[:MaxSearchQuery], "")
	}
	words := strings.Fields(query)
	if len(words) == 0 {
		return nil, nil
	}
	if len(words) > MaxSearchWords {
		words = words[:MaxSearchWords]
	}
	if limit <= 0 {
		limit = 50
	}
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	var conds []string
	var args []any
	for _, w := range words {
		conds = append(conds, `(title LIKE ? ESCAPE '\' OR place LIKE ? ESCAPE '\' OR notes LIKE ? ESCAPE '\')`)
		p := "%" + esc.Replace(w) + "%"
		args = append(args, p, p, p)
	}
	own, err := s.events(`WHERE removed_at = '' AND `+strings.Join(conds, ` AND `)+` ORDER BY starts DESC, id DESC LIMIT ?`, append(args[:len(args):len(args)], limit)...)
	if err != nil || len(own) >= limit {
		return own, err
	}
	theirs, err := s.searchOutside(conds, args, limit-len(own))
	return append(own, theirs...), err
}

// ---- alerts ----

// Alert is one alert still to come: its event, the occurrence it is for,
// and when its person is told.
type Alert struct {
	ID         int64
	Event      Event
	Minutes    int
	Occurrence time.Time
	FireAt     time.Time
}

// queueAlerts replaces the alerts queued for an event with one row for each
// of its alerts, for the next occurrence whose alert has not yet passed.
func queueAlerts(tx *sql.Tx, e Event, now time.Time) error {
	if _, err := tx.Exec(`DELETE FROM event_alerts WHERE event = ?`, e.ID); err != nil {
		return err
	}
	for _, m := range e.Alerts {
		if err := queueAlert(tx, e, m, now); err != nil {
			return err
		}
	}
	return nil
}

// queueAlert queues one alert for the first occurrence it has not already
// passed for, and nothing when there is no such occurrence.
func queueAlert(tx *sql.Tx, e Event, minutes int, now time.Time) error {
	lead := time.Duration(minutes) * time.Minute
	o, ok := e.Next(now.Add(lead))
	if !ok {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO event_alerts (event, minutes, occurrence, fire_at) VALUES (?, ?, ?, ?)`,
		e.ID, minutes, o.Start.UTC().Format(time.RFC3339), o.Start.Add(-lead).UTC().Format(time.RFC3339))
	return err
}

// PendingAlerts returns every alert still to come, soonest first.
func (s *Store) PendingAlerts() ([]Alert, error) {
	rows, err := s.db.Query(`SELECT a.id, a.minutes, a.occurrence, a.fire_at, ` + prefixed("e", eventCols) + `
		FROM event_alerts a JOIN events e ON e.id = a.event ORDER BY a.fire_at, a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		var a Alert
		var occ, fire string
		if a.Event, err = scanEvent(headed{rows, []any{&a.ID, &a.Minutes, &occ, &fire}}); err != nil {
			return nil, err
		}
		a.Occurrence, a.FireAt = parseTime(occ).In(a.Event.Location()), parseTime(fire)
		out = append(out, a)
	}
	return out, rows.Err()
}

// headed scans a row whose first columns are not the event's own.
type headed struct {
	rows *sql.Rows
	head []any
}

func (h headed) Scan(dest ...any) error { return h.rows.Scan(append(h.head, dest...)...) }

// AlertDelivered retires an alert that has been delivered and queues the
// same alert for the event's next occurrence, if it has one. It reports
// whether the alert was still there.
func (s *Store) AlertDelivered(id int64, now time.Time) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var event int64
	var minutes int
	var occ string
	err = tx.QueryRow(`SELECT event, minutes, occurrence FROM event_alerts WHERE id = ?`, id).Scan(&event, &minutes, &occ)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM event_alerts WHERE id = ?`, id); err != nil {
		return false, err
	}
	e, err := scanEvent(tx.QueryRow(`SELECT `+eventCols+` FROM events WHERE id = ?`, event))
	if err != nil {
		return false, err
	}
	if err := loadExceptions(tx, &e); err != nil {
		return false, err
	}
	// The next one is looked for after the occurrence just announced as well
	// as after now, so an alert delivered late is not queued a second time
	// for the same start.
	after := now
	if t := parseTime(occ).Add(-time.Duration(minutes) * time.Minute); t.After(after) {
		after = t
	}
	if e.Repeat != "" {
		if err := queueAlert(tx, e, minutes, after); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func prefixed(alias, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, p := range parts {
		parts[i] = alias + "." + p
	}
	return strings.Join(parts, ", ")
}
