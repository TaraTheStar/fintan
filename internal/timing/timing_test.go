// SPDX-License-Identifier: AGPL-3.0-or-later

package timing

import (
	"strings"
	"testing"
	"time"
)

// A zone is chosen for having transitions that are easy to state: in 2026
// America/New_York springs forward on 8 March (02:00 → 03:00) and falls back on
// 1 November (02:00 → 01:00). Every test here names its own location, so none
// of them depends on the machine the suite runs on.
func newYork(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("no tzdata for America/New_York: %v", err)
	}
	return loc
}

// The point of the whole feature: a wall-clock time is read in the zone the
// spec named, not the daemon's. Anything else silently fires somebody's
// "9am" at whatever 9am means where the daemon happens to be.
func TestDailyFiresOnTheTasksWallClock(t *testing.T) {
	ny := newYork(t)
	// A daemon in UTC, at 06:00 UTC — which is 01:00 in New York.
	now := time.Date(2026, 7, 18, 6, 0, 0, 0, time.UTC)

	sch, err := Spec{Daily: "09:00", TZ: "America/New_York"}.Plan("t", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := sch.NextFire.In(ny); got.Hour() != 9 || got.Minute() != 0 {
		t.Errorf("fires at %s in New York, want 09:00", got.Format(time.RFC3339))
	}
	if sch.TZ != "America/New_York" {
		t.Errorf("the zone was not persisted on the row: %q", sch.TZ)
	}
	// And the daemon's own reading of the same instant is 13:00 UTC — stated so
	// the test fails loudly if the zone is being applied twice or not at all.
	if got := sch.NextFire.UTC(); got.Hour() != 13 {
		t.Errorf("fires at %s UTC, want 13:00", got.Format(time.RFC3339))
	}
}

// Advancing a daily schedule by a fixed 24 hours walks it an hour off its own
// time at every transition, and never walks back.
func TestDailyDoesNotDriftAcrossADaylightSavingChange(t *testing.T) {
	ny := newYork(t)
	// The evening before New York springs forward.
	evening := time.Date(2026, 3, 7, 20, 0, 0, 0, ny)

	next, err := nextDaily(evening, "07:30", ny)
	if err != nil {
		t.Fatal(err)
	}
	if got := next.In(ny); got.Day() != 8 || got.Hour() != 7 || got.Minute() != 30 {
		t.Fatalf("first fire %s, want 07:30 on the 8th", got.Format(time.RFC3339))
	}
	// And the elapsed time is an hour *shorter* than the wall clock says, which
	// is the whole point: 20:00 to 07:30 reads as 11h30m on a clock, but the
	// zone skips an hour in between, so only 10h30m passes. Re-anchoring the
	// wall clock is what keeps the fire at 07:30 while the duration absorbs the
	// transition; adding a fixed duration would have kept 11h30m and moved the
	// fire to 08:30.
	if d := next.Sub(evening); d != 10*time.Hour+30*time.Minute {
		t.Errorf("waited %v to reach 07:30, want 10h30m — the transition was not absorbed", d)
	}
}

// The rule for a daily time inside a skipped hour: it fires
// once, at the boundary. Go's own normalisation puts it an hour *earlier* than
// asked, which would ring an alarm before the time the operator set.
func TestDailyInASkippedHourFiresAtTheBoundary(t *testing.T) {
	ny := newYork(t)
	// 02:30 on 8 March 2026 does not exist in New York.
	evening := time.Date(2026, 3, 7, 20, 0, 0, 0, ny)

	next, err := nextDaily(evening, "02:30", ny)
	if err != nil {
		t.Fatal(err)
	}
	got := next.In(ny)
	if got.Day() != 8 || got.Hour() != 3 || got.Minute() != 0 {
		t.Errorf("fires at %s, want 03:00 on the 8th — the first instant that exists", got.Format(time.RFC3339))
	}
	if !next.After(evening) {
		t.Error("fired before the schedule was even armed")
	}
}

// The other side of the same rule: a repeated hour fires once, not twice.
// time.Date resolves it to the first of the two, and advancing lands on the
// next day rather than on the hour's second occurrence.
func TestDailyInARepeatedHourFiresOnce(t *testing.T) {
	ny := newYork(t)
	// 01:30 on 1 November 2026 happens twice in New York.
	evening := time.Date(2026, 10, 31, 20, 0, 0, 0, ny)

	first, err := nextDaily(evening, "01:30", ny)
	if err != nil {
		t.Fatal(err)
	}
	if got := first.In(ny); got.Day() != 1 || got.Hour() != 1 || got.Minute() != 30 {
		t.Fatalf("first fire %s, want 01:30 on the 1st", got.Format(time.RFC3339))
	}
	// Advancing from just after that fire must reach the *next day*, not the
	// second 01:30 an hour later.
	second, err := nextDaily(first.Add(time.Minute), "01:30", ny)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.In(ny); got.Day() != 2 {
		t.Errorf("next fire %s, want the 2nd — the repeated hour fired twice", got.Format(time.RFC3339))
	}
}

// A recurring schedule recomputes its next fire on every advance, which is the
// reason the zone is stored as a name rather than resolved once into an offset.
func TestRecurringAdvanceKeepsTheZone(t *testing.T) {
	ny := newYork(t)
	daily := Timing{Kind: KindDaily, Spec: "09:00", TZ: "America/New_York"}
	// Advance from a moment in December, when New York is on standard time.
	winter := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	next, err := Advance(daily, ny, winter, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := next.In(ny); got.Hour() != 9 {
		t.Errorf("winter fire at %s, want 09:00 New York", got.Format(time.RFC3339))
	}
	// And from a moment in July, when it is on daylight time. The UTC hour
	// differs; the New York hour must not.
	summer := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	next, err = Advance(daily, ny, summer, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := next.In(ny); got.Hour() != 9 {
		t.Errorf("summer fire at %s, want 09:00 New York", got.Format(time.RFC3339))
	}
}

// cron walks the wall clock of whatever location it is handed, so a zone on a
// cron schedule is honoured by the same one line that honours it on a daily.
func TestCronFiresOnTheTasksWallClock(t *testing.T) {
	ny := newYork(t)
	now := time.Date(2026, 7, 18, 6, 0, 0, 0, time.UTC)

	sch, err := Spec{Cron: "0 9 * * *", TZ: "America/New_York"}.Plan("t", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := sch.NextFire.In(ny); got.Hour() != 9 || got.Minute() != 0 {
		t.Errorf("fires at %s in New York, want 09:00", got.Format(time.RFC3339))
	}
}

// A bare `at` is read in the schedule's zone. One carrying its own offset keeps
// it — the offset is more specific than the zone, and somebody who wrote one
// meant it.
func TestOneShotAtReadsTheZone(t *testing.T) {
	now := time.Date(2026, 7, 18, 6, 0, 0, 0, time.UTC)

	bare, err := Spec{At: "2026-09-30T17:00", TZ: "America/New_York"}.Plan("t", now)
	if err != nil {
		t.Fatal(err)
	}
	// 17:00 in New York on 30 September is 21:00 UTC (still daylight time).
	if got := bare.NextFire.UTC(); got.Hour() != 21 {
		t.Errorf("bare timestamp resolved to %s UTC, want 21:00", got.Format(time.RFC3339))
	}

	offset, err := Spec{At: "2026-09-30T17:00:00+02:00", TZ: "America/New_York"}.Plan("t", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := offset.NextFire.UTC(); got.Hour() != 15 {
		t.Errorf("explicit offset resolved to %s UTC, want 15:00 — the zone overrode it", got.Format(time.RFC3339))
	}
}

// A zone on a pure duration would do nothing at all, and nothing may appear to
// arrange something that will not happen.
func TestZoneIsRefusedOnADuration(t *testing.T) {
	for _, c := range []struct {
		name string
		spec Spec
	}{
		{"every", Spec{Every: "15m", TZ: "America/New_York"}},
		{"in", Spec{In: "2w", TZ: "America/New_York"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.spec.Validate("t"); err == nil {
				t.Fatal("a zone on a duration was accepted, and would have done nothing")
			}
		})
	}
}

// An unknown zone is refused where somebody can still do something about
// it, rather than at a fire that never comes.
func TestUnknownZoneIsRefusedAtValidation(t *testing.T) {
	spec := Spec{Daily: "09:00", TZ: "Mars/Olympus_Mons"}
	err := spec.Validate("t")
	if err == nil {
		t.Fatal("an unknown zone was accepted")
	}
	if got := err.Error(); !strings.Contains(got, "unknown timezone") {
		t.Errorf("refused, but not for the documented reason: %v", got)
	}
}

func TestNextDaily(t *testing.T) {
	base := time.Date(2026, 7, 18, 6, 0, 0, 0, time.Local)
	next, err := nextDaily(base, "07:30", time.Local)
	if err != nil {
		t.Fatal(err)
	}
	if next.Hour() != 7 || next.Minute() != 30 || next.Day() != 18 {
		t.Errorf("next = %v", next)
	}
	// Already past today's time → tomorrow.
	late := time.Date(2026, 7, 18, 8, 0, 0, 0, time.Local)
	next, err = nextDaily(late, "07:30", time.Local)
	if err != nil {
		t.Fatal(err)
	}
	if next.Day() != 19 {
		t.Errorf("next = %v, want tomorrow", next)
	}
	if _, err := nextDaily(base, "25:99", time.Local); err == nil {
		t.Error("bad time accepted")
	}
}

func TestPlan(t *testing.T) {
	base := time.Date(2026, 7, 19, 9, 0, 0, 0, time.Local)

	// Relative one-shot resolves to an absolute instant at authoring time.
	got, err := Spec{In: "2h"}.Plan("chase", base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindOnce || !got.NextFire.Equal(base.Add(2*time.Hour)) {
		t.Errorf("in 2h → %+v", got)
	}

	// Absolute one-shot.
	got, err = Spec{At: "2026-09-30T17:00"}.Plan("close", base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindOnce || got.NextFire.Hour() != 17 || got.NextFire.Day() != 30 {
		t.Errorf("at → %+v", got)
	}

	// Recurring interval: first fire one interval out.
	got, err = Spec{Every: "15m"}.Plan("feeds", base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindEvery || !got.NextFire.Equal(base.Add(15*time.Minute)) {
		t.Errorf("every 15m → %+v", got)
	}

	got, err = Spec{Daily: "07:30"}.Plan("digest", base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindDaily || got.NextFire.Hour() != 7 {
		t.Errorf("daily → %+v", got)
	}

	// base is 2026-07-19, a Sunday; "*/15 9-17 * * mon-fri" first fires Mon 09:00.
	got, err = Spec{Cron: "*/15 9-17 * * mon-fri"}.Plan("market", base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindCron || got.Spec != "*/15 9-17 * * mon-fri" {
		t.Errorf("cron → %+v", got)
	}
	if got.NextFire.Weekday() != time.Monday || got.NextFire.Hour() != 9 || got.NextFire.Minute() != 0 {
		t.Errorf("cron next fire = %v, want Mon 09:00", got.NextFire)
	}

	if _, err := (Spec{Cron: "* * * *"}).Plan("x", base); err == nil {
		t.Error("malformed cron accepted")
	}
	if _, err := (Spec{}).Plan("x", base); err == nil {
		t.Error("empty spec accepted")
	}
	if _, err := (Spec{Every: "15m", In: "2h"}).Plan("x", base); err == nil {
		t.Error("two timing forms accepted")
	}
}

// A recurring timing keeps its zone across an advance.
func TestAdvanceKeepsTheWallClockAcrossSpringForward(t *testing.T) {
	toronto, err := time.LoadLocation("America/Toronto")
	if err != nil {
		t.Skip("no tzdata")
	}
	// 20:00 Toronto the evening before the spring-forward.
	now := time.Date(2026, 3, 7, 20, 0, 0, 0, toronto)
	next, err := Advance(Timing{Kind: KindDaily, Spec: "07:30"}, toronto, now, "reminder 1")
	if err != nil {
		t.Fatal(err)
	}
	if h, m, _ := next.In(toronto).Clock(); h != 7 || m != 30 {
		t.Errorf("advanced to %v, want 07:30 Toronto — the wall clock, not 24 hours later", next.In(toronto))
	}
}

// An interval advances in whole steps from its last fire, skipping slots that
// passed, so a long outage neither replays them nor shifts the cadence.
func TestAdvanceEverySkipsMissedSlots(t *testing.T) {
	last := time.Date(2026, 7, 19, 9, 0, 0, 0, time.UTC)
	now := last.Add(47 * time.Minute)
	next, err := Advance(Timing{Kind: KindEvery, Spec: "10m", NextFire: last}, time.UTC, now, "t")
	if err != nil {
		t.Fatal(err)
	}
	if want := last.Add(50 * time.Minute); !next.Equal(want) {
		t.Errorf("next = %v, want %v", next, want)
	}
	if _, err := Advance(Timing{Kind: KindOnce}, time.UTC, now, "t"); err == nil {
		t.Error("a one-shot advanced")
	}
}

// The docs' human durations (in 2w, in 14d) must parse — Go's ParseDuration
// stops at hours, so parseDelay extends it with day and week units.
func TestParseDelayDaysAndWeeks(t *testing.T) {
	cases := map[string]time.Duration{
		"15m":   15 * time.Minute,
		"1h30m": 90 * time.Minute,
		"2d":    48 * time.Hour,
		"14d":   14 * 24 * time.Hour,
		"2w":    14 * 24 * time.Hour,
		"1w12h": 7*24*time.Hour + 12*time.Hour,
	}
	for in, want := range cases {
		got, err := parseDelay(in)
		if err != nil {
			t.Errorf("parseDelay(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("parseDelay(%q) = %v, want %v", in, got, want)
		}
	}
	for _, bad := range []string{"", "abc", "2x", "d"} {
		if _, err := parseDelay(bad); err == nil {
			t.Errorf("parseDelay(%q) accepted a bad value", bad)
		}
	}

	// The "in 2w" one-shot resolves two weeks out from authoring time.
	base := time.Date(2026, 7, 19, 9, 0, 0, 0, time.Local)
	sch, err := Spec{In: "2w"}.Plan("chase", base)
	if err != nil {
		t.Fatal(err)
	}
	if !sch.NextFire.Equal(base.Add(14 * 24 * time.Hour)) {
		t.Errorf("in 2w → %v", sch.NextFire)
	}
}

// An interval has a floor. What is timed is written down each time it
// fires, and the request may come from a model that has just read a hostile
// page.
func TestAnIntervalHasAFloor(t *testing.T) {
	for _, every := range []string{"1ns", "1ms", "1s", "59s"} {
		if err := (Spec{Every: every}).Validate("r"); err == nil {
			t.Errorf("every %s accepted", every)
		}
		if _, err := (Spec{Every: every}).Plan("r", time.Now()); err == nil {
			t.Errorf("every %s planned", every)
		}
	}
	if err := (Spec{Every: "1m"}).Validate("r"); err != nil {
		t.Errorf("every 1m refused: %v", err)
	}
}

// Advancing after a long time down lands on the next slot in one step, on
// the original grid, and holds a row that is under the floor to the floor.
func TestAdvanceSkipsMissedSlotsAtOnce(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(10*365*24*time.Hour + 30*time.Second)
	begun := time.Now()
	next, err := Advance(Timing{Kind: KindEvery, Spec: "1m", NextFire: start}, time.UTC, now, "r")
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(begun) > time.Second {
		t.Fatal("Advance walked the missed slots one at a time")
	}
	if !next.After(now) || next.Sub(now) > time.Minute || next.Sub(start)%time.Minute != 0 {
		t.Fatalf("next = %v for now = %v", next, now)
	}
	next, err = Advance(Timing{Kind: KindEvery, Spec: "1ms", NextFire: start}, time.UTC, start.Add(time.Hour), "r")
	if err != nil || next.Sub(start.Add(time.Hour)) <= 0 || next.Sub(start)%MinInterval != 0 {
		t.Fatalf("an interval under the floor advanced to %v, %v", next, err)
	}
}

// A day or week count large enough to overflow a Duration used to wrap to a
// time nobody asked for, minutes away or years away depending on the digits.
func TestParseDelayRefusesCountsThatWouldWrap(t *testing.T) {
	for _, in := range []string{"213504d", "430000d", "36501d", "99999999w", "30000d30000d"} {
		if d, err := parseDelay(in); err == nil {
			t.Errorf("parseDelay(%q) = %v, want a refusal", in, d)
		}
	}
	if d, err := parseDelay("2w3d"); err != nil || d != 17*24*time.Hour {
		t.Errorf("parseDelay(2w3d) = %v, %v", d, err)
	}
}
