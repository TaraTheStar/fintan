// SPDX-License-Identifier: AGPL-3.0-or-later

package cron

import (
	"testing"
	"time"
)

func mustParse(t *testing.T, expr string) Expr {
	t.Helper()
	e, err := Parse(expr)
	if err != nil {
		t.Fatalf("Parse(%q): %v", expr, err)
	}
	return e
}

func TestParseErrors(t *testing.T) {
	for _, bad := range []string{
		"",               // no fields
		"* * * *",        // 4 fields
		"* * * * * *",    // 6 fields
		"60 * * * *",     // minute out of range
		"* 24 * * *",     // hour out of range
		"* * 0 * *",      // day-of-month below 1
		"* * * 13 *",     // month out of range
		"* * * * 8",      // day-of-week above 7
		"*/0 * * * *",    // zero step
		"5-1 * * * *",    // inverted range
		"nope * * * *",   // bad value
		"* * * bogus *",  // bad month name
		"* * * * funday", // bad weekday name
	} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted, want error", bad)
		}
	}
}

func TestNextBasic(t *testing.T) {
	utc := time.UTC
	at := func(y int, mo time.Month, d, h, mi int) time.Time {
		return time.Date(y, mo, d, h, mi, 0, 0, utc)
	}
	cases := []struct {
		expr string
		from time.Time
		want time.Time
	}{
		// Top of every hour.
		{"0 * * * *", at(2026, 7, 19, 10, 30), at(2026, 7, 19, 11, 0)},
		// Every 15 minutes: strictly after a matching minute → the next one.
		{"*/15 * * * *", at(2026, 7, 19, 10, 7), at(2026, 7, 19, 10, 15)},
		{"*/15 * * * *", at(2026, 7, 19, 10, 15), at(2026, 7, 19, 10, 30)},
		// Business-hours check, weekdays.
		{"*/15 9-17 * * mon-fri", at(2026, 7, 19, 3, 0), at(2026, 7, 20, 9, 0)}, // Sun 03:00 → Mon 09:00
		// Daily-equivalent.
		{"30 7 * * *", at(2026, 7, 19, 8, 0), at(2026, 7, 20, 7, 30)},
		// First of the month.
		{"0 0 1 * *", at(2026, 7, 19, 12, 0), at(2026, 8, 1, 0, 0)},
		// Named month.
		{"0 0 1 jan *", at(2026, 7, 19, 12, 0), at(2027, 1, 1, 0, 0)},
	}
	for _, c := range cases {
		if got := mustParse(t, c.expr).Next(c.from); !got.Equal(c.want) {
			t.Errorf("Next(%q, %s) = %s, want %s", c.expr, c.from.Format(time.RFC3339), got.Format(time.RFC3339), c.want.Format(time.RFC3339))
		}
	}
}

// 0 and 7 both mean Sunday.
func TestSundayEitherNumber(t *testing.T) {
	from := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC) // Wed
	a := mustParse(t, "0 0 * * 0").Next(from)
	b := mustParse(t, "0 0 * * 7").Next(from)
	if !a.Equal(b) {
		t.Errorf("dow 0 (%s) and 7 (%s) disagree for Sunday", a, b)
	}
	if a.Weekday() != time.Sunday {
		t.Errorf("next dow-0 fire is %s, want Sunday", a.Weekday())
	}
}

// When both day-of-month and day-of-week are restricted, a day matches if
// EITHER matches (Vixie semantics): "0 0 13 * fri" fires on Friday the 20th too,
// not only the 13th.
func TestDomDowUnion(t *testing.T) {
	e := mustParse(t, "0 0 13 * fri")
	// From the 14th (a non-Friday, non-13th day): next hit is the coming Friday,
	// well before next month's 13th.
	from := time.Date(2026, 7, 14, 0, 0, 0, 0, time.UTC) // Tue Jul 14
	got := e.Next(from)
	if got.Weekday() != time.Friday {
		t.Errorf("union: next = %s (%s), expected the coming Friday", got.Format(time.RFC3339), got.Weekday())
	}
	if got.After(time.Date(2026, 7, 18, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("union rule ignored day-of-week: next = %s", got.Format(time.RFC3339))
	}
}

// With day-of-week "*", only day-of-month restricts (no spurious union).
func TestDomOnlyWhenDowStar(t *testing.T) {
	e := mustParse(t, "0 0 15 * *")
	got := e.Next(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	if got.Day() != 15 || got.Month() != time.July {
		t.Errorf("dom-only: next = %s, want Jul 15", got.Format(time.RFC3339))
	}
}

// A parseable impossibility (Feb 30) yields the zero time rather than looping.
func TestImpossibleReturnsZero(t *testing.T) {
	e := mustParse(t, "0 0 30 2 *")
	if got := e.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !got.IsZero() {
		t.Errorf("impossible expr returned %s, want zero", got.Format(time.RFC3339))
	}
}

// Lists and ranges combine.
func TestListsAndRanges(t *testing.T) {
	e := mustParse(t, "0,30 9-11 * * *") // :00 and :30, 09-11h
	from := time.Date(2026, 7, 19, 9, 15, 0, 0, time.UTC)
	for _, want := range []time.Time{
		time.Date(2026, 7, 19, 9, 30, 0, 0, time.UTC),
		time.Date(2026, 7, 19, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 19, 10, 30, 0, 0, time.UTC),
		time.Date(2026, 7, 19, 11, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 19, 11, 30, 0, 0, time.UTC),
		time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC), // wraps to next day
	} {
		got := e.Next(from)
		if !got.Equal(want) {
			t.Fatalf("Next = %s, want %s", got.Format(time.RFC3339), want.Format(time.RFC3339))
		}
		from = got
	}
}

// The clock changes are where a search through real instants can stand still.
// Each walk here is bounded, so a search that stops moving fails and does not
// hang the run.
func walk(t *testing.T, expr, zone string, from time.Time, n int) []time.Time {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Skipf("no zone data for %s: %v", zone, err)
	}
	e := mustParse(t, expr)
	done := make(chan []time.Time, 1)
	go func() {
		var out []time.Time
		at := from.In(loc)
		for range n {
			at = e.Next(at)
			out = append(out, at)
		}
		done <- out
	}()
	select {
	case out := <-done:
		for i := 1; i < len(out); i++ {
			if !out[i].After(out[i-1]) {
				t.Fatalf("%q in %s: %v then %v, which is not later", expr, zone, out[i-1], out[i])
			}
		}
		return out
	case <-time.After(10 * time.Second):
		t.Fatalf("%q in %s never came back", expr, zone)
		return nil
	}
}

func wall(at time.Time) string { return at.Format("2006-01-02 15:04 -0700") }

func TestNextAcrossClocksGoingBack(t *testing.T) {
	for _, zone := range []string{"America/New_York", "Europe/Berlin", "America/Santiago", "Australia/Lord_Howe"} {
		// A year of mornings passes both changes wherever they fall.
		got := walk(t, "0 9 * * *", zone, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), 366)
		for _, at := range got {
			if at.Hour() != 9 || at.Minute() != 0 {
				t.Fatalf("%s: a 9 o'clock schedule fired at %s", zone, wall(at))
			}
		}
	}

	// New York repeats 01:00 to 02:00 on 2026-11-01. A time in that hour
	// fires once, on the first pass.
	ny, _ := time.LoadLocation("America/New_York")
	got := walk(t, "30 1 * * *", "America/New_York", time.Date(2026, 10, 31, 12, 0, 0, 0, ny), 2)
	if wall(got[0]) != "2026-11-01 01:30 -0400" || wall(got[1]) != "2026-11-02 01:30 -0500" {
		t.Errorf("a time in the repeated hour: got %s then %s", wall(got[0]), wall(got[1]))
	}
	// Asked from inside the second pass, what is left of the hour has been.
	second := time.Date(2026, 11, 1, 6, 10, 0, 0, time.UTC) // 01:10 standard
	if at := mustParse(t, "*/15 * * * *").Next(second.In(ny)); wall(at) != "2026-11-01 02:00 -0500" {
		t.Errorf("from the second pass: got %s", wall(at))
	}
	// Every sparse shape that crosses the night has to come back too.
	walk(t, "0 9 * 11 sun", "America/New_York", time.Date(2026, 6, 1, 0, 0, 0, 0, ny), 12)
	walk(t, "*/7 * * * *", "America/New_York", time.Date(2026, 10, 31, 22, 0, 0, 0, ny), 400)
}

func TestNextAcrossClocksGoingForward(t *testing.T) {
	// New York has no 02:00 to 03:00 on 2026-03-08. A time in it fires once,
	// when the clock reaches what it reads instead.
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	got := walk(t, "30 2 * * *", "America/New_York", time.Date(2026, 3, 7, 12, 0, 0, 0, ny), 2)
	if wall(got[0]) != "2026-03-08 03:30 -0400" || wall(got[1]) != "2026-03-09 02:30 -0400" {
		t.Errorf("a time in the missing hour: got %s then %s", wall(got[0]), wall(got[1]))
	}
	// Two readings the change brings to one instant are one firing.
	got = walk(t, "30 2,3 * * *", "America/New_York", time.Date(2026, 3, 7, 12, 0, 0, 0, ny), 2)
	if wall(got[0]) != "2026-03-08 03:30 -0400" || wall(got[1]) != "2026-03-09 02:30 -0400" {
		t.Errorf("two readings, one instant: got %s then %s", wall(got[0]), wall(got[1]))
	}
	// Where the clocks change at midnight, the day itself still comes.
	got = walk(t, "0 0 * * *", "America/Santiago", time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), 30)
	for i := 1; i < len(got); i++ {
		if got[i].YearDay() != got[i-1].YearDay()+1 {
			t.Errorf("a day was passed over between %s and %s", wall(got[i-1]), wall(got[i]))
		}
	}
}
