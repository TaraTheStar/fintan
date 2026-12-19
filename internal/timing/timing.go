// SPDX-License-Identifier: AGPL-3.0-or-later

// Package timing is the vocabulary for "when": the five forms a time can be
// asked for in (in, at, daily, every, cron), their zone rules, and how a
// recurring one advances. It knows nothing about what happens at that time.
package timing

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/TaraTheStar/fintan/internal/cron"
)

// The kinds a resolved timing can be. A one-shot is only an instant; the
// other three recur.
const (
	KindOnce  = "once"
	KindEvery = "every"
	KindDaily = "daily"
	KindCron  = "cron"
)

// Clock abstracts time for tests.
type Clock interface {
	Now() time.Time
	// Sleep blocks until d elapses or ctx ends; returns ctx.Err() on
	// cancellation.
	Sleep(ctx context.Context, d time.Duration) error
}

// RealClock is the production clock.
type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }
func (RealClock) Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// parseDelay parses a human delay or interval, extending Go's ParseDuration
// with the day (d) and week (w) units the scheduling docs use — "in 2w",
// "in 14d", "every 1d" — which time.ParseDuration rejects (it stops at hours).
// A leading run of <n>w / <n>d segments is summed, and any standard-unit
// remainder ("1w12h", "2d6h") is parsed by the stdlib. Plain standard forms
// ("15m", "1h30m") take the fast path unchanged.
func parseDelay(s string) (time.Duration, error) {
	const maxDelayDays = 36500
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	var total time.Duration
	rest := s
	for {
		i := 0
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		if i == 0 || i >= len(rest) || (rest[i] != 'w' && rest[i] != 'd') {
			break
		}
		n, err := strconv.Atoi(rest[:i])
		// Past this the product no longer fits a Duration and wraps, to a
		// time nobody asked for. Nothing real is a century away.
		if err != nil || n > maxDelayDays {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		unit := 24 * time.Hour
		if rest[i] == 'w' {
			unit = 7 * 24 * time.Hour
		}
		total += time.Duration(n) * unit
		if total > maxDelayDays*24*time.Hour {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		rest = rest[i+1:]
	}
	if rest == "" {
		if total == 0 {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		return total, nil
	}
	d, err := time.ParseDuration(rest)
	if err != nil {
		return 0, fmt.Errorf("bad duration %q", s)
	}
	return total + d, nil
}

// Spec is a "when" as it was asked for. Exactly one timing form is set.
type Spec struct {
	Every string // recurring interval, e.g. "15m"
	Daily string // recurring daily time, "HH:MM"
	At    string // one-shot absolute timestamp
	In    string // one-shot relative duration, resolved at authoring time
	Cron  string // recurring cron expression, e.g. "*/15 9-17 * * mon-fri"
	// TZ is an IANA location name — "America/Toronto" — naming the zone whose
	// wall clock Daily, Cron and a bare At are read in. Empty means the
	// daemon's own location.
	//
	// It has no meaning on Every or In: both are durations from an instant, and
	// there is no wall clock in them for a zone to interpret. Validate refuses
	// the combination rather than accepting a field that would do nothing:
	// nothing may appear to arrange something that will not happen.
	TZ string
}

// Location resolves TZ, or the daemon's own location when it names none.
// The error names the field, so an unknown zone is refused when it is
// given rather than discovered when nothing happens.
func (spec Spec) Location() (*time.Location, error) {
	if spec.TZ == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(spec.TZ)
	if err != nil {
		return nil, fmt.Errorf("unknown timezone %q (want an IANA name like \"America/Toronto\")", spec.TZ)
	}
	return loc, nil
}

// MinInterval is the shortest repeat an interval may ask for. Whatever is
// timed is written down and shown to somebody each time it fires, and the
// request can come from a model that has just read a hostile page: without
// a floor, one sentence on that page is a full disk.
const MinInterval = time.Minute

// Validate checks everything about a spec that does not depend on the current
// time: that it names exactly one timing form, that each form parses, and
// that a zone is only given where there is a wall clock for it to read. what
// names the thing being arranged and appears in the errors.
func (spec Spec) Validate(what string) error {
	set := 0
	for _, s := range []string{spec.Every, spec.Daily, spec.At, spec.In, spec.Cron} {
		if s != "" {
			set++
		}
	}
	if set == 0 {
		return fmt.Errorf("schedule for %q names no timing (want every|daily|at|in|cron)", what)
	}
	if set > 1 {
		return fmt.Errorf("schedule for %q names more than one timing form", what)
	}
	loc, err := spec.Location()
	if err != nil {
		return fmt.Errorf("schedule for %q: %w", what, err)
	}
	switch {
	case spec.Every != "":
		d, err := parseDelay(spec.Every)
		if err != nil || d <= 0 {
			return fmt.Errorf("schedule for %q: bad interval %q", what, spec.Every)
		}
		if d < MinInterval {
			return fmt.Errorf("schedule for %q: %q repeats too often; the shortest interval is %s", what, spec.Every, MinInterval)
		}
	case spec.In != "":
		if d, err := parseDelay(spec.In); err != nil || d <= 0 {
			return fmt.Errorf("schedule for %q: bad delay %q", what, spec.In)
		}
	case spec.Cron != "":
		if _, err := cron.Parse(spec.Cron); err != nil {
			return fmt.Errorf("schedule for %q: %w", what, err)
		}
	case spec.Daily != "":
		if _, err := time.ParseInLocation("15:04", spec.Daily, loc); err != nil {
			return fmt.Errorf("schedule for %q: bad daily time %q (want HH:MM)", what, spec.Daily)
		}
	case spec.At != "":
		if _, err := parseAbsolute(spec.At, loc); err != nil {
			return fmt.Errorf("schedule for %q: %w", what, err)
		}
	}
	// A zone on a pure duration would silently do nothing.
	if spec.TZ != "" && (spec.Every != "" || spec.In != "") {
		return fmt.Errorf(
			"schedule for %q: tz applies to a wall-clock schedule (daily, cron, at), not to %s",
			what, map[bool]string{true: "`every`", false: "`in`"}[spec.Every != ""])
	}
	return nil
}

// Timing is a spec resolved to an instant, with nothing said about what fires
// then: the five timing forms, the zone rules and the one-shot pinning, kept
// apart from reminders so that whatever is scheduled next reads "daily at
// 07:30 in America/Toronto" the same way.
type Timing struct {
	Kind     string // KindEvery | KindDaily | KindCron | KindOnce
	Spec     string // the human form; empty for a one-shot, which is only an instant
	TZ       string // the zone Kind's wall clock is read in; empty ⇒ the daemon's
	NextFire time.Time
}

// Plan validates a spec and resolves it to a Timing. what names the thing being
// scheduled and appears in the errors, so a refusal reads as a sentence about
// a person's reminder rather than about a struct.
//
// A one-shot form is pinned to an absolute instant here, at authoring time, and
// never re-derived: a relative "in 2w" that stayed relative would walk two weeks
// further out on every restart.
func (spec Spec) Plan(what string, now time.Time) (Timing, error) {
	if err := spec.Validate(what); err != nil {
		return Timing{}, err
	}
	loc, err := spec.Location() // already validated
	if err != nil {
		return Timing{}, fmt.Errorf("schedule for %q: %w", what, err)
	}
	t := Timing{TZ: spec.TZ}
	switch {
	case spec.Every != "":
		d, err := parseDelay(spec.Every)
		if err != nil || d <= 0 {
			return Timing{}, fmt.Errorf("schedule for %q: bad interval %q", what, spec.Every)
		}
		t.Kind, t.Spec, t.NextFire = KindEvery, spec.Every, now.Add(d)
	case spec.Cron != "":
		expr, err := cron.Parse(spec.Cron)
		if err != nil {
			return Timing{}, fmt.Errorf("schedule for %q: %w", what, err)
		}
		// cron.Expr.Next walks the wall clock of whatever location it is handed,
		// so putting `now` in the schedule's zone is the whole of honouring one.
		next := expr.Next(now.In(loc))
		if next.IsZero() {
			return Timing{}, fmt.Errorf("schedule for %q: cron %q never fires", what, spec.Cron)
		}
		t.Kind, t.Spec, t.NextFire = KindCron, spec.Cron, next
	case spec.Daily != "":
		next, err := nextDaily(now, spec.Daily, loc)
		if err != nil {
			return Timing{}, err
		}
		t.Kind, t.Spec, t.NextFire = KindDaily, spec.Daily, next
	case spec.In != "":
		d, err := parseDelay(spec.In)
		if err != nil || d <= 0 {
			return Timing{}, fmt.Errorf("schedule for %q: bad delay %q", what, spec.In)
		}
		t.Kind, t.NextFire = KindOnce, now.Add(d)
	case spec.At != "":
		// A timestamp carrying its own offset keeps it; a bare one is read in
		// the schedule's zone, which is what `tz` is for on a one-shot.
		at, err := parseAbsolute(spec.At, loc)
		if err != nil {
			return Timing{}, fmt.Errorf("schedule for %q: %w", what, err)
		}
		t.Kind, t.NextFire = KindOnce, at
	}
	return t, nil
}

// parseAbsolute reads a one-shot timestamp. It accepts RFC 3339 (which carries
// its own offset) and the shorter "2006-01-02T15:04" form, the latter
// interpreted in loc — which is what `tz` sets, so a bare timestamp means the
// wall clock its author was reading.
func parseAbsolute(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", s, loc); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("unreadable timestamp %q (want 2006-01-02T15:04 or RFC 3339)", s)
}

// Advance computes a recurring timing's next fire after now. For an interval it
// advances from the previous fire in whole steps (wall-clock aligned, skipping
// any slots missed while a run ran long or the daemon was down); for a daily
// time or a cron expression it is the next occurrence on the timing's own
// clock.
//
// what names the caller for the errors, which are the only warning that
// something armed will not re-arm.
func Advance(t Timing, loc *time.Location, now time.Time, what string) (time.Time, error) {
	switch t.Kind {
	case KindEvery:
		d, err := parseDelay(t.Spec)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s: bad interval %q: %w", what, t.Spec, err)
		}
		if d <= 0 {
			return time.Time{}, fmt.Errorf("%s: non-positive interval %q", what, t.Spec)
		}
		// A row written before the floor existed, or by anything that
		// skipped Validate, is held to it here too.
		if d < MinInterval {
			d = MinInterval
		}
		next := t.NextFire.Add(d)
		if !next.After(now) {
			// Skip the missed slots in one step: after a long time down, a
			// short interval would otherwise be walked one slot at a time.
			missed := now.Sub(next)/d + 1
			next = next.Add(missed * d)
		}
		return next, nil
	case KindDaily:
		return nextDaily(now, t.Spec, loc)
	case KindCron:
		expr, err := cron.Parse(t.Spec)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s: bad cron %q: %w", what, t.Spec, err)
		}
		next := expr.Next(now.In(loc))
		if next.IsZero() {
			return time.Time{}, fmt.Errorf("%s: cron %q never fires", what, t.Spec)
		}
		return next, nil
	default:
		return time.Time{}, fmt.Errorf("%s: kind %q does not recur", what, t.Kind)
	}
}

// nextDaily returns the next occurrence of "HH:MM" in loc, strictly after now.
//
// The day is advanced by a calendar day and the clock re-anchored, never by
// adding 24 hours. Across a daylight-saving transition those differ: 24 hours
// after 07:30 the day before a spring-forward is 08:30, so an `Add` walks the
// schedule an hour off its time twice a year and never walks back.
func nextDaily(now time.Time, at string, loc *time.Location) (time.Time, error) {
	t, err := time.ParseInLocation("15:04", at, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("bad daily time %q (want HH:MM): %w", at, err)
	}
	here := now.In(loc)
	next := atClock(here.Year(), here.Month(), here.Day(), t.Hour(), t.Minute(), loc)
	if !next.After(now) {
		next = atClock(here.Year(), here.Month(), here.Day()+1, t.Hour(), t.Minute(), loc)
	}
	return next, nil
}

// atClock is time.Date with the spring-forward gap handled.
//
// A wall time inside a skipped hour never happens, and Go resolves it to the
// instant an hour *before* the one asked for — so a daily 02:30 in a zone that
// jumps 02:00→03:00 would fire at 01:30, earlier than anybody asked
// for. The rule is that it fires once at the boundary instead,
// which is the first instant that exists at or after the requested one.
//
// The gap is detected by the clock coming back different from the one asked
// for, and the boundary found by bisecting the offset change — no zone table is
// consulted, so it holds for any transition of any size, including the
// half-hour ones some zones use.
//
// A repeated fall-back hour needs no handling: time.Date resolves it to the
// first of the two, which is one fire rather than two, and the rule for
// that case is exactly "once".
func atClock(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	t := time.Date(year, month, day, hour, minute, 0, 0, loc)
	if t.Hour() == hour && t.Minute() == minute {
		return t
	}
	// The requested clock does not exist here. Bisect [t, t+24h) for the instant
	// the offset changes; that is the first moment on the far side of the gap.
	_, before := t.Zone()
	lo, hi := t, t.Add(24*time.Hour)
	for hi.Sub(lo) > time.Minute {
		mid := lo.Add(hi.Sub(lo) / 2)
		if _, off := mid.Zone(); off == before {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi.Truncate(time.Minute)
}

// ParseDelay reads a length of time as people write one: "20m", "2h", "3d",
// "2w", or a mix such as "1d12h".
func ParseDelay(s string) (time.Duration, error) { return parseDelay(s) }

// ParseAbsolute reads a moment: RFC 3339, or "2006-01-02T15:04" on the wall
// clock of loc.
func ParseAbsolute(s string, loc *time.Location) (time.Time, error) { return parseAbsolute(s, loc) }
