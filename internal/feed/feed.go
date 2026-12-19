// SPDX-License-Identifier: AGPL-3.0-or-later

// Package feed reads an outside calendar, fetched as an iCalendar file, into
// the events it holds over a span of days.
//
// **Everything it reads is somebody else's.** The file comes from wherever a
// link points and may have been written to break whatever reads it, so the
// work done on it is bounded before any of it is trusted: how deep it nests,
// how many events it holds, how many times one repeats, and how long each
// of its words is. Those bounds are what an honest file is cut to; a hostile
// one that finds work between them is stopped by Read, which parses in a
// process apart. What comes out is literal: times and words, with nothing in
// it that is followed.
package feed

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

// The bounds on one file.
const (
	// MaxDepth is how deep its components may nest. A calendar holds events
	// and an event holds alarms; nothing real goes further, and the parser
	// descends once for each level.
	MaxDepth = 6
	// MaxEvents is how many events are read out of it, the soonest first.
	MaxEvents = 2000
	// maxComponents is how many events it may describe before any is
	// expanded.
	maxComponents = 20000
	// maxSteps is how many times one repeat is stepped to reach the span.
	maxSteps = 50000
	// MaxTitle, MaxPlace and MaxNotes bound an event's words, as a person's
	// own events are bounded.
	MaxTitle = 200
	MaxPlace = 200
	MaxNotes = 4000
	// MaxDays is how long one event may last.
	MaxDays = 366
)

// Event is one time something in the file happens.
type Event struct {
	// UID is the file's own name for the event, the same every time it is
	// fetched and for every time the event comes round.
	UID string
	// Original is the start the file's repeat gives this time round, which
	// with UID names it apart from the others.
	Original time.Time
	Title    string
	Place    string
	Notes    string
	// AllDay marks whole days. Start and End are then midnight UTC of the
	// first and the last day: a date, belonging to no zone.
	AllDay bool
	Start  time.Time
	End    time.Time
	// TZ is the IANA zone the file gave the time in, when it gave one.
	TZ string
	// Busy is false for an event its file marks as leaving the time free.
	Busy bool
}

// Feed is what one file holds over the span asked for.
type Feed struct {
	Events []Event
	// Every is how often the file asks to be fetched, or zero.
	Every time.Duration
	// Truncated reports that what is read is not all the file holds: the
	// span held more than MaxEvents, or a repeat came round more often, or
	// for longer, than is stepped through.
	Truncated bool
	// UnknownZones names the zones the file gave times in that neither this
	// box nor the file itself describes. Those times are read in the zone
	// of whoever reads it, which may be hours out.
	UnknownZones []string
}

// maxUnknownZones is how many of those are named.
const maxUnknownZones = 8

// zones is how the times of one file are placed: by a zone this box knows,
// then by one the file describes, and failing both in the reader's own.
type zones struct {
	local   *time.Location
	file    map[string]*time.Location
	unknown map[string]bool
}

// find resolves the name a file gives a zone. iana is its name where this
// box knows it, which is the only kind of name an Event carries.
func (z *zones) find(id string) (loc *time.Location, iana string) {
	if named, ok := zone(id); ok {
		return named, named.String()
	}
	id = strings.TrimSpace(id)
	if loc := z.file[id]; loc != nil {
		return loc, ""
	}
	if loc := z.file[strings.Trim(id, `"`)]; loc != nil {
		return loc, ""
	}
	if name := line(strings.Trim(id, `"`), 64); name != "" && !strings.EqualFold(name, "local") &&
		len(z.unknown) < maxUnknownZones {
		z.unknown[name] = true
	}
	return z.local, ""
}

// ErrNotCalendar is a file that is not an iCalendar file, or one that goes
// past a bound before it is read.
var ErrNotCalendar = errors.New("not a calendar")

// Parse reads the events of body that overlap [from, to). local is the zone
// a time with none of its own is read in.
func Parse(body []byte, from, to time.Time, local *time.Location) (f Feed, err error) {
	if local == nil {
		local = time.UTC
	}
	z := &zones{local: local, unknown: map[string]bool{}}
	body = unfold(body)
	if err := nesting(body); err != nil {
		return Feed{}, err
	}
	// The parser is somebody else's and the file is somebody else's; a
	// fault in one met by the other is a file that could not be read.
	defer func() {
		if r := recover(); r != nil {
			f, err = Feed{}, fmt.Errorf("%w: it could not be read", ErrNotCalendar)
		}
	}()
	cal, derr := ical.NewDecoder(bytes.NewReader(body)).Decode()
	if derr != nil || cal == nil || cal.Name != ical.CompCalendar {
		return Feed{}, fmt.Errorf("%w: it could not be read", ErrNotCalendar)
	}
	z.file = fileZones(cal)
	for _, name := range []string{"REFRESH-INTERVAL", "X-PUBLISHED-TTL"} {
		if p := cal.Props.Get(name); p != nil {
			if d, err := p.Duration(); err == nil && d > 0 {
				f.Every = d
				break
			}
		}
	}

	// The times one event comes round are spread over several components:
	// the one that carries the repeat, and one more for each time that was
	// changed by itself.
	type series struct {
		master *ical.Event
		moved  map[int64]*ical.Event
		// future are the times changed with RANGE=THISANDFUTURE: each change
		// holds from that time on, until a later one.
		future []anchored
	}
	byUID := map[string]*series{}
	var order []string
	n := 0
	for _, child := range cal.Children {
		if child.Name != ical.CompEvent {
			continue
		}
		if n++; n > maxComponents {
			return Feed{}, fmt.Errorf("%w: it holds more than %d events", ErrNotCalendar, maxComponents)
		}
		ev := &ical.Event{Component: child}
		uid := text(ev, ical.PropUID, 500)
		if uid == "" {
			continue
		}
		s := byUID[uid]
		if s == nil {
			s = &series{moved: map[int64]*ical.Event{}}
			byUID[uid] = s
			order = append(order, uid)
		}
		if rid := ev.Props.Get(ical.PropRecurrenceID); rid != nil {
			if t, _, _, err := when(rid, z); err == nil {
				s.moved[t.Unix()] = ev
				if strings.EqualFold(rid.Params.Get("RANGE"), "THISANDFUTURE") && len(s.future) < maxObservances {
					s.future = append(s.future, anchored{ev: ev, at: t})
				}
			}
			continue
		}
		if s.master == nil {
			s.master = ev
		}
	}

	soonest := func() {
		sort.SliceStable(f.Events, func(i, j int) bool {
			a, b := f.Events[i], f.Events[j]
			if !a.Start.Equal(b.Start) {
				return a.Start.Before(b.Start)
			}
			return a.UID < b.UID
		})
		if len(f.Events) > MaxEvents {
			f.Events, f.Truncated = f.Events[:MaxEvents], true
		}
	}
	for _, uid := range order {
		// Cut as it goes, so that a file of many repeats does not hold
		// every time of all of them first.
		if len(f.Events) > 4*MaxEvents {
			soonest()
		}
		s := byUID[uid]
		sort.Slice(s.future, func(i, j int) bool { return s.future[i].at.Before(s.future[j].at) })
		seen := map[int64]bool{}
		if s.master != nil {
			times, cut := starts(s.master, from, to, z)
			f.Truncated = f.Truncated || cut
			for _, t := range times {
				seen[t.Unix()] = true
				src, rid := s.master, time.Time{}
				if m := s.moved[t.Unix()]; m != nil {
					src, rid = m, t
				} else if a, ok := latest(s.future, t); ok {
					src, rid = a.ev, a.at
				}
				if e, ok := build(src, uid, t, rid, z); ok && overlaps(e, from, to) {
					f.Events = append(f.Events, e)
				}
			}
		}
		// A time changed by itself whose repeat no longer reaches it, or
		// whose event was not sent, still happens.
		for at, m := range s.moved {
			if seen[at] {
				continue
			}
			t := time.Unix(at, 0).UTC()
			if e, ok := build(m, uid, t, t, z); ok && overlaps(e, from, to) {
				f.Events = append(f.Events, e)
			}
		}
	}
	soonest()
	for name := range z.unknown {
		f.UnknownZones = append(f.UnknownZones, name)
	}
	sort.Strings(f.UnknownZones)
	return f, nil
}

// anchored is a change to an event that holds from one of its times on.
type anchored struct {
	ev *ical.Event
	at time.Time
}

// latest returns the change in force at t, sorted by when each begins.
func latest(future []anchored, t time.Time) (anchored, bool) {
	i := sort.Search(len(future), func(i int) bool { return future[i].at.After(t) })
	if i == 0 {
		return anchored{}, false
	}
	return future[i-1], true
}

// unfold joins the lines a file has folded, so that what is counted below
// is what the parser will see.
func unfold(b []byte) []byte {
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	b = bytes.ReplaceAll(b, []byte("\n "), nil)
	return bytes.ReplaceAll(b, []byte("\n\t"), nil)
}

// nesting refuses a file whose components nest deeper than MaxDepth. The
// parser calls itself once for each level, and a file of nothing but
// openings would otherwise take it as deep as the file is long.
func nesting(b []byte) error {
	depth := 0
	for len(b) > 0 {
		line := b
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			b = nil
		}
		line = bytes.TrimSpace(line)
		// A name may carry parameters before its colon, and what reads the
		// file takes "BEGIN;X=1:" for a beginning as well.
		switch {
		case len(line) >= 6 && bytes.EqualFold(line[:5], []byte("BEGIN")) && (line[5] == ':' || line[5] == ';'):
			if depth++; depth > MaxDepth {
				return fmt.Errorf("%w: it nests too deep", ErrNotCalendar)
			}
		case len(line) >= 4 && bytes.EqualFold(line[:4], []byte("END:")):
			depth--
		}
	}
	return nil
}

// when reads a date or a moment. day is true for a date; tz is the IANA
// zone the file named, if it named one this box knows.
func when(p *ical.Prop, z *zones) (t time.Time, day bool, tz string, err error) {
	v := strings.TrimSpace(p.Value)
	// One value is read where a list was given.
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	switch len(v) {
	case len("20060102"):
		t, err = time.ParseInLocation("20060102", v, time.UTC)
		return t, true, "", err
	case len("20060102T150405Z"):
		t, err = time.ParseInLocation("20060102T150405Z", v, time.UTC)
		return t, false, "", err
	case len("20060102T150405"):
		loc := z.local
		if id := p.Params.Get(ical.PropTimezoneID); id != "" {
			loc, tz = z.find(id)
		}
		t, err = time.ParseInLocation("20060102T150405", v, loc)
		return t, false, tz, err
	}
	return time.Time{}, false, "", fmt.Errorf("unreadable time")
}

// zone resolves the name a file gives a zone. Most give an IANA name; some
// wrap one in a path, and files from Outlook use the names Windows has.
func zone(id string) (*time.Location, bool) {
	id = strings.Trim(strings.TrimSpace(id), `"`)
	if id == "" || strings.EqualFold(id, "local") {
		return nil, false
	}
	if loc, err := time.LoadLocation(id); err == nil {
		return loc, true
	}
	if name, ok := windowsZones[id]; ok {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc, true
		}
	}
	// "/vendor.example/Tzfile/Europe/Berlin": the name is at the end.
	parts := strings.Split(id, "/")
	for n := 3; n >= 2; n-- {
		if len(parts) > n {
			if loc, err := time.LoadLocation(strings.Join(parts[len(parts)-n:], "/")); err == nil {
				return loc, true
			}
		}
	}
	return nil, false
}

// starts returns the starts of an event's occurrences that could overlap
// [from, to): the one start of an event that happens once, or each time its
// repeat comes round. cut reports that some were not reached: the repeat
// came round more often, or went on longer, than is stepped through.
func starts(ev *ical.Event, from, to time.Time, z *zones) (out []time.Time, cut bool) {
	p := ev.Props.Get(ical.PropDateTimeStart)
	if p == nil {
		return nil, false
	}
	first, _, _, err := when(p, z)
	if err != nil {
		return nil, false
	}
	exdates, cutEx := dates(ev, ical.PropExceptionDates, z)
	rdates, cutR := dates(ev, ical.PropRecurrenceDates, z)
	cut = cutEx || cutR
	// A date left out of a repeat at set times leaves out every time that
	// falls on it, in the zone the repeat is kept in.
	exact, days := map[int64]bool{}, map[string]bool{}
	for _, x := range exdates {
		exact[x.t.Unix()] = true
		if x.day {
			days[x.t.Format("20060102")] = true
		}
	}
	left := func(t time.Time) bool {
		return exact[t.Unix()] || days[t.In(first.Location()).Format("20060102")]
	}
	// An event that started before the span may still be going in it.
	early, late := from.AddDate(0, 0, -MaxDays-1), to.AddDate(0, 0, 1)

	opt, err := ev.Props.RecurrenceRule()
	if err != nil || opt == nil {
		// Only the times that could be in the span, and each once: a file
		// may list one time as often as it has room to.
		seen := map[int64]bool{first.Unix(): true}
		if !left(first) {
			out = append(out, first)
		}
		for _, x := range rdates {
			t := x.t
			if seen[t.Unix()] || t.Before(early) || !t.Before(late) || left(t) {
				continue
			}
			seen[t.Unix()] = true
			if out = append(out, t); len(out) > MaxEvents {
				return out, true
			}
		}
		return out, cut
	}
	// A repeat by the hour or finer is not a thing a calendar holds, and
	// stepping one from years back would be the whole of the work. Its
	// first time is kept, and the rest is said to be missing.
	if opt.Freq > rrule.DAILY {
		return []time.Time{first}, true
	}
	opt.Dtstart = first
	rule, err := rrule.NewRRule(*opt)
	if err != nil {
		return []time.Time{first}, true
	}
	set := rrule.Set{}
	set.RRule(rule)
	set.DTStart(first)
	for _, x := range rdates {
		set.RDate(x.t)
	}
	next := set.Iterator()
	for steps := 0; ; steps++ {
		if steps == maxSteps {
			return out, true
		}
		t, ok := next()
		if !ok || !t.Before(late) {
			break
		}
		if t.Before(early) || left(t) {
			continue
		}
		if out = append(out, t); len(out) > MaxEvents {
			return out, true
		}
	}
	return out, cut
}

// dated is one value of a list of dates, and whether it was a date alone.
type dated struct {
	t   time.Time
	day bool
}

// dates reads every date of a property that may be given several times and
// may hold several values each time. One that cannot be read is left out.
// cut reports that there were more than are read.
func dates(ev *ical.Event, name string, z *zones) (out []dated, cut bool) {
	for _, p := range ev.Props.Values(name) {
		for _, v := range strings.Split(p.Value, ",") {
			one := p
			one.Value = v
			if t, day, _, err := when(&one, z); err == nil {
				out = append(out, dated{t, day})
			}
			if len(out) > maxSteps {
				return out, true
			}
		}
	}
	return out, false
}

// build makes the event for one time round. at is the start its repeat
// gives it. rid is zero when src is the event as a whole; otherwise src is
// a change made from rid on, or at rid alone, and moves the start by as
// much as it moved rid's.
func build(src *ical.Event, uid string, at, rid time.Time, z *zones) (Event, bool) {
	p := src.Props.Get(ical.PropDateTimeStart)
	if p == nil {
		return Event{}, false
	}
	first, day, tz, err := when(p, z)
	if err != nil {
		return Event{}, false
	}
	if strings.EqualFold(text(src, ical.PropStatus, 20), "CANCELLED") {
		return Event{}, false
	}
	// How long it lasts is the same every time round.
	length := time.Duration(0)
	if day {
		length = 24 * time.Hour
	}
	if ep := src.Props.Get(ical.PropDateTimeEnd); ep != nil {
		if end, eday, _, err := when(ep, z); err == nil && eday == day && end.After(first) {
			length = end.Sub(first)
		}
	} else if dp := src.Props.Get(ical.PropDuration); dp != nil {
		if d, err := dp.Duration(); err == nil && d > 0 {
			length = d
		}
	}
	if length > MaxDays*24*time.Hour {
		length = MaxDays * 24 * time.Hour
	}
	start := at
	switch {
	case rid.IsZero():
	case rid.Equal(at):
		start = first
	default:
		start = moveLike(at, rid, first)
	}
	e := Event{
		UID: uid, Original: at, AllDay: day, Start: start, End: start.Add(length), TZ: tz,
		Title: line(text(src, ical.PropSummary, MaxTitle), MaxTitle),
		Place: line(text(src, ical.PropLocation, MaxPlace), MaxPlace),
		Notes: clip(strings.TrimSpace(plain(text(src, ical.PropDescription, MaxNotes), true)), MaxNotes),
		Busy:  !day,
	}
	if day {
		// The file's end is the day after the last; here it is the last.
		days := int(length.Hours()/24 + 0.5)
		if days < 1 {
			days = 1
		}
		e.Start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
		e.End = e.Start.AddDate(0, 0, days-1)
	}
	if strings.EqualFold(text(src, ical.PropTransparency, 20), "TRANSPARENT") ||
		strings.EqualFold(text(src, "X-MICROSOFT-CDO-BUSYSTATUS", 20), "FREE") {
		e.Busy = false
	}
	if e.Title == "" {
		e.Title = "(no title)"
	}
	return e, true
}

// moveLike moves at by as much as a change moved rid to first, on the clock
// of first's zone, so that a meeting moved an hour later stays an hour later
// on both sides of a change of the clocks.
func moveLike(at, rid, first time.Time) time.Time {
	loc := first.Location()
	wall := func(t time.Time) time.Time {
		t = t.In(loc)
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	}
	w := wall(at).Add(wall(first).Sub(wall(rid)))
	return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), loc)
}

// overlaps reports whether an event is in [from, to).
func overlaps(e Event, from, to time.Time) bool {
	end := e.End
	if e.AllDay {
		// A date is compared as the widest day it could be anywhere.
		return e.Start.Add(-14*time.Hour).Before(to) && end.AddDate(0, 0, 1).Add(12*time.Hour).After(from)
	}
	if end.Equal(e.Start) {
		return !e.Start.Before(from) && e.Start.Before(to)
	}
	return e.Start.Before(to) && end.After(from)
}

// text reads a property's words, at most a little more than max bytes of
// them. One that cannot be read is empty.
func text(ev *ical.Event, name string, max int) string {
	p := ev.Props.Get(name)
	if p == nil {
		return ""
	}
	raw := *p
	if len(raw.Value) > 4*max+64 {
		raw.Value = raw.Value[:4*max+64]
	}
	// A comma that was not escaped reads as a list; it was meant as a comma.
	parts, err := raw.TextList()
	if err != nil {
		return raw.Value
	}
	return strings.Join(parts, ",")
}

// plain drops what is not text: bytes that are not UTF-8 and control
// characters, keeping line breaks when lines is true.
func plain(s string, lines bool) string {
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && lines:
			return r
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			return -1
		case r == 0x2028 || r == 0x2029:
			// Line and paragraph separators, which break a line as surely
			// as a line break does.
			if lines {
				return '\n'
			}
			return ' '
		case r == 0x200c || r == 0x200d:
			// The joiners, which some scripts and many emoji are not
			// written without.
			return r
		// Marks that reorder or hide text in a line somebody will read, or
		// that carry text a model reads and a person is not shown.
		case unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// line makes one line of at most max bytes.
func line(s string, max int) string {
	return clip(strings.Join(strings.Fields(plain(s, false)), " "), max)
}

// clip cuts s to at most max bytes without splitting a character.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// windowsZones maps the names Windows gives zones, which Outlook writes
// into the files it publishes, to the IANA zone each mostly means.
var windowsZones = map[string]string{
	"UTC":                             "UTC",
	"GMT Standard Time":               "Europe/London",
	"Greenwich Standard Time":         "Atlantic/Reykjavik",
	"W. Europe Standard Time":         "Europe/Berlin",
	"Central Europe Standard Time":    "Europe/Budapest",
	"Central European Standard Time":  "Europe/Warsaw",
	"Romance Standard Time":           "Europe/Paris",
	"GTB Standard Time":               "Europe/Bucharest",
	"FLE Standard Time":               "Europe/Kyiv",
	"E. Europe Standard Time":         "Europe/Chisinau",
	"Turkey Standard Time":            "Europe/Istanbul",
	"Israel Standard Time":            "Asia/Jerusalem",
	"South Africa Standard Time":      "Africa/Johannesburg",
	"Russian Standard Time":           "Europe/Moscow",
	"Arabian Standard Time":           "Asia/Dubai",
	"Arab Standard Time":              "Asia/Riyadh",
	"Pakistan Standard Time":          "Asia/Karachi",
	"India Standard Time":             "Asia/Kolkata",
	"Bangladesh Standard Time":        "Asia/Dhaka",
	"SE Asia Standard Time":           "Asia/Bangkok",
	"China Standard Time":             "Asia/Shanghai",
	"Singapore Standard Time":         "Asia/Singapore",
	"Taipei Standard Time":            "Asia/Taipei",
	"W. Australia Standard Time":      "Australia/Perth",
	"Tokyo Standard Time":             "Asia/Tokyo",
	"Korea Standard Time":             "Asia/Seoul",
	"Cen. Australia Standard Time":    "Australia/Adelaide",
	"AUS Eastern Standard Time":       "Australia/Sydney",
	"E. Australia Standard Time":      "Australia/Brisbane",
	"New Zealand Standard Time":       "Pacific/Auckland",
	"Hawaiian Standard Time":          "Pacific/Honolulu",
	"Alaskan Standard Time":           "America/Anchorage",
	"Pacific Standard Time":           "America/Los_Angeles",
	"US Mountain Standard Time":       "America/Phoenix",
	"Mountain Standard Time":          "America/Denver",
	"Central Standard Time":           "America/Chicago",
	"Canada Central Standard Time":    "America/Regina",
	"Central Standard Time (Mexico)":  "America/Mexico_City",
	"Eastern Standard Time":           "America/New_York",
	"US Eastern Standard Time":        "America/Indiana/Indianapolis",
	"Atlantic Standard Time":          "America/Halifax",
	"Newfoundland Standard Time":      "America/St_Johns",
	"SA Pacific Standard Time":        "America/Bogota",
	"Venezuela Standard Time":         "America/Caracas",
	"E. South America Standard Time":  "America/Sao_Paulo",
	"Argentina Standard Time":         "America/Argentina/Buenos_Aires",
	"Pacific SA Standard Time":        "America/Santiago",
	"Egypt Standard Time":             "Africa/Cairo",
	"W. Central Africa Standard Time": "Africa/Lagos",
	"E. Africa Standard Time":         "Africa/Nairobi",
}
