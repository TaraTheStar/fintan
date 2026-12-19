// SPDX-License-Identifier: AGPL-3.0-or-later

// Package cron is a small, dependency-free parser and next-time evaluator for
// standard five-field cron expressions — the optional escape hatch for complex
// recurring schedules that the human forms (every/daily) cannot express.
// It is deliberately not a scheduler: it only
// answers "given this expression, when does it next fire after t?", which the
// caller uses to arm and re-arm a cron schedule.
//
// Grammar — five space-separated fields, minute first:
//
//	┌ minute        0-59
//	│ ┌ hour        0-23
//	│ │ ┌ day-of-month 1-31
//	│ │ │ ┌ month     1-12 or jan-dec
//	│ │ │ │ ┌ day-of-week 0-6 or sun-sat (0 and 7 are both Sunday)
//	* * * * *
//
// Each field is a comma list of terms; a term is "*", a single value, a range
// "a-b", or either with a step suffix "/n" ("*/15", "9-17/2", "0/5"). Month and
// weekday names are case-insensitive three-letter abbreviations. As in classic
// (Vixie) cron, when BOTH day-of-month and day-of-week are restricted a day
// matches if EITHER matches; when only one is restricted, only it applies.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Expr is a parsed cron expression. The zero value is not valid — use Parse.
type Expr struct {
	minute uint64 // bits 0..59
	hour   uint64 // bits 0..23
	dom    uint64 // bits 1..31
	month  uint64 // bits 1..12
	dow    uint64 // bits 0..6 (Sunday..Saturday)

	domStar bool // day-of-month field was "*"
	dowStar bool // day-of-week field was "*"
}

var months = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var weekdays = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// Parse reads a five-field cron expression.
func Parse(expr string) (Expr, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return Expr{}, fmt.Errorf("cron %q: want 5 fields (min hour dom month dow), got %d", expr, len(fields))
	}
	var e Expr
	var err error
	if e.minute, err = parseField(fields[0], 0, 59, nil); err != nil {
		return Expr{}, fmt.Errorf("minute field %q: %w", fields[0], err)
	}
	if e.hour, err = parseField(fields[1], 0, 23, nil); err != nil {
		return Expr{}, fmt.Errorf("hour field %q: %w", fields[1], err)
	}
	if e.dom, err = parseField(fields[2], 1, 31, nil); err != nil {
		return Expr{}, fmt.Errorf("day-of-month field %q: %w", fields[2], err)
	}
	if e.month, err = parseField(fields[3], 1, 12, months); err != nil {
		return Expr{}, fmt.Errorf("month field %q: %w", fields[3], err)
	}
	// Day-of-week accepts 0-7 (7 is Sunday); fold 7 onto 0 after parsing.
	if e.dow, err = parseField(fields[4], 0, 7, weekdays); err != nil {
		return Expr{}, fmt.Errorf("day-of-week field %q: %w", fields[4], err)
	}
	if e.dow&(1<<7) != 0 {
		e.dow = (e.dow &^ (1 << 7)) | 1 // 7 → Sunday(0)
	}
	e.domStar = fields[2] == "*"
	e.dowStar = fields[4] == "*"
	return e, nil
}

// parseField turns one field into a bitmask over [lo,hi]. names, when non-nil,
// resolves case-insensitive three-letter abbreviations to their numeric value.
func parseField(field string, lo, hi int, names map[string]int) (uint64, error) {
	var mask uint64
	for _, term := range strings.Split(field, ",") {
		if term == "" {
			return 0, fmt.Errorf("empty term")
		}
		// Split off an optional /step.
		step := 1
		body := term
		if slash := strings.IndexByte(term, '/'); slash >= 0 {
			body = term[:slash]
			s, err := strconv.Atoi(term[slash+1:])
			if err != nil || s <= 0 {
				return 0, fmt.Errorf("bad step in %q", term)
			}
			step = s
		}

		start, end := lo, hi
		switch {
		case body == "*":
			// full range with the step
		case strings.IndexByte(body, '-') > 0:
			dash := strings.IndexByte(body, '-')
			a, err := parseValue(body[:dash], names)
			if err != nil {
				return 0, err
			}
			b, err := parseValue(body[dash+1:], names)
			if err != nil {
				return 0, err
			}
			start, end = a, b
		default:
			v, err := parseValue(body, names)
			if err != nil {
				return 0, err
			}
			// A bare value with no step is that single value; "v/step" runs from
			// v to the field maximum (Vixie-compatible).
			if strings.ContainsRune(term, '/') {
				start, end = v, hi
			} else {
				start, end = v, v
			}
		}
		if start < lo || end > hi || start > end {
			return 0, fmt.Errorf("range %d-%d out of bounds [%d,%d]", start, end, lo, hi)
		}
		for v := start; v <= end; v += step {
			mask |= 1 << uint(v)
		}
	}
	return mask, nil
}

func parseValue(s string, names map[string]int) (int, error) {
	s = strings.TrimSpace(s)
	if names != nil {
		if v, ok := names[strings.ToLower(s)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("bad value %q", s)
	}
	return v, nil
}

// Next returns the first instant strictly after t that matches the expression,
// at minute resolution in t's location. It advances field-by-field — skipping
// whole months, days, and hours that cannot match — so a sparse expression
// (say, Feb 29) is found without scanning every minute. If nothing matches
// within five years (a malformed-but-parseable impossibility such as Feb 30),
// it returns the zero Time.
//
// The search is made over what a clock on the wall would read, and each match
// is then placed in t's location. Stepping through real instants cannot be
// trusted to move: where an hour is repeated, the start of that hour names its
// first pass, and a step from there can land where it began. A reading with no
// change of clocks in it always advances.
//
// So an expression follows the wall clock. A time the clock repeats fires on
// its first pass only, and a time the clock skips fires when the clock reaches
// what it reads instead, an hour on.
func (e Expr) Next(t time.Time) time.Time {
	loc := t.Location()
	// Start at the next whole minute after t, as the wall reads it.
	w := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC).Add(time.Minute)
	limit := w.AddDate(5, 0, 0)
	for w.Before(limit) {
		if e.month&(1<<uint(w.Month())) == 0 {
			// Jump to the first day of the next month, 00:00.
			w = time.Date(w.Year(), w.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
			continue
		}
		if !e.dayMatches(w) {
			w = time.Date(w.Year(), w.Month(), w.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
			continue
		}
		if e.hour&(1<<uint(w.Hour())) == 0 {
			w = w.Truncate(time.Hour).Add(time.Hour)
			continue
		}
		if e.minute&(1<<uint(w.Minute())) == 0 {
			w = w.Add(time.Minute)
			continue
		}
		// A reading in a repeated hour that t has already passed once, or
		// two readings a skipped hour brings to one instant, is not after t.
		if at := place(w, loc); at.After(t) {
			return at
		}
		w = w.Add(time.Minute)
	}
	return time.Time{}
}

// place gives the instant at which a clock in loc reads w, which is held as
// if no clocks ever changed. A reading the clock skips is placed by the offset
// in force before the skip, which is the instant the clock would have read it
// had it gone on: as long after the change as the reading is into the gap.
func place(w time.Time, loc *time.Location) time.Time {
	at := time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), 0, 0, loc)
	if at.Hour() == w.Hour() && at.Minute() == w.Minute() && at.Day() == w.Day() {
		return at
	}
	// No change of clocks is within a few hours of another, so this is
	// before the one that skipped the reading.
	_, before := at.Add(-3 * time.Hour).Zone()
	return w.Add(-time.Duration(before) * time.Second).In(loc)
}

// dayMatches applies the day-of-month / day-of-week rule: if both fields are
// restricted, a day matches when EITHER does; otherwise only the restricted one
// applies (classic Vixie-cron semantics).
func (e Expr) dayMatches(t time.Time) bool {
	domHit := e.dom&(1<<uint(t.Day())) != 0
	dowHit := e.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case e.domStar && e.dowStar:
		return true
	case e.domStar:
		return dowHit
	case e.dowStar:
		return domHit
	default:
		return domHit || dowHit
	}
}
