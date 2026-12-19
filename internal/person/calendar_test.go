// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"strings"
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func starts(os []Occurrence, layout string) string {
	var out []string
	for _, o := range os {
		out = append(out, o.Start.Format(layout))
	}
	return strings.Join(out, " ")
}

func TestAnEventComesBackAsItWasAdded(t *testing.T) {
	s := open(t)
	loc := zone(t, "America/Toronto")
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	e, err := s.AddEvent(Event{
		Title: "  Dentist \n", Place: "Bloor St", Notes: "Bring the form.",
		Start: time.Date(2026, 3, 10, 15, 0, 0, 0, loc), End: time.Date(2026, 3, 10, 16, 0, 0, 0, loc),
		TZ: "America/Toronto", Alerts: []int{60, 10, 60}, Persona: "p1", Conversation: "c1",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := s.Event(e.ID)
	if err != nil || !found {
		t.Fatalf("Event = %v, %v", found, err)
	}
	if got.Title != "Dentist" || got.Place != "Bloor St" || got.Notes != "Bring the form." || got.Persona != "p1" || got.Conversation != "c1" {
		t.Fatalf("words = %+v", got)
	}
	if !got.Start.Equal(e.Start) || !got.End.Equal(e.End) || got.Start.Location().String() != "America/Toronto" {
		t.Fatalf("times = %s to %s", got.Start, got.End)
	}
	if len(got.Alerts) != 2 || got.Alerts[0] != 10 || got.Alerts[1] != 60 {
		t.Fatalf("alerts = %v", got.Alerts)
	}
}

func TestAWholeDayKeepsItsDateInAnyZone(t *testing.T) {
	s := open(t)
	// The date arrives as midnight UTC and the event is read in a zone west
	// of it. Converting the instant would land on the day before.
	e, err := s.AddEvent(Event{
		Title: "Holiday", AllDay: true, TZ: "America/Vancouver",
		Start: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC),
	}, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Event(e.ID)
	if got.Start.Format(dayLayout) != "2026-07-01" || got.End.Format(dayLayout) != "2026-07-03" {
		t.Fatalf("days = %s to %s", got.Start, got.End)
	}
	loc := zone(t, "America/Vancouver")
	// It covers the whole of its last day and none of the next.
	if os := got.Between(time.Date(2026, 7, 3, 23, 0, 0, 0, loc), time.Date(2026, 7, 4, 0, 0, 0, 0, loc)); len(os) != 1 {
		t.Fatalf("last evening: %d occurrences", len(os))
	}
	if os := got.Between(time.Date(2026, 7, 4, 0, 0, 0, 0, loc), time.Date(2026, 7, 5, 0, 0, 0, 0, loc)); len(os) != 0 {
		t.Fatalf("the day after: %d occurrences", len(os))
	}
}

func TestAnEventTheCalendarCannotHoldIsRefused(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	for name, e := range map[string]Event{
		"no title":         {Start: at},
		"no start":         {Title: "x"},
		"ends first":       {Title: "x", Start: at, End: at.Add(-time.Hour)},
		"unknown zone":     {Title: "x", Start: at, TZ: "Mars/Olympus"},
		"unknown repeat":   {Title: "x", Start: at, Repeat: "fortnightly"},
		"overlapping":      {Title: "x", Start: at, End: at.Add(25 * time.Hour), Repeat: RepeatDaily},
		"until too early":  {Title: "x", Start: at, Repeat: RepeatDaily, Until: at.AddDate(0, 0, -1)},
		"too many alerts":  {Title: "x", Start: at, Alerts: []int{1, 2, 3, 4, 5}},
		"alert too early":  {Title: "x", Start: at, Alerts: []int{MaxAlertMinutes + 1}},
		"long title":       {Title: strings.Repeat("a", MaxEventTitle+1), Start: at},
		"long notes":       {Title: "x", Notes: strings.Repeat("a", MaxEventNotes+1), Start: at},
		"too long":         {Title: "x", Start: at, End: at.AddDate(2, 0, 0)},
		"year out of span": {Title: "x", Start: time.Date(1066, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if _, err := s.AddEvent(e, now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n, _ := s.CountEvents(); n != 0 {
		t.Fatalf("%d events were kept", n)
	}
}

func TestAWeeklyEventKeepsItsClockAcrossAChangeOfClocks(t *testing.T) {
	loc := zone(t, "America/Toronto")
	e := Event{Title: "Standup", Start: time.Date(2026, 3, 2, 9, 0, 0, 0, loc), End: time.Date(2026, 3, 2, 9, 30, 0, 0, loc), TZ: "America/Toronto", Repeat: RepeatWeekly}
	if err := e.check(); err != nil {
		t.Fatal(err)
	}
	// The clocks go forward on 8 March.
	got := starts(e.Between(time.Date(2026, 3, 1, 0, 0, 0, 0, loc), time.Date(2026, 3, 20, 0, 0, 0, 0, loc)), "2 Jan 15:04 MST")
	if got != "2 Mar 09:00 EST 9 Mar 09:00 EDT 16 Mar 09:00 EDT" {
		t.Fatalf("starts = %s", got)
	}
}

func TestAMonthlyEventSkipsMonthsWithoutItsDay(t *testing.T) {
	e := Event{Title: "Rent", AllDay: true, Start: time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), Repeat: RepeatMonthly, TZ: "UTC"}
	if err := e.check(); err != nil {
		t.Fatal(err)
	}
	got := starts(e.Between(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)), "2 Jan")
	if got != "31 Jan 31 Mar 31 May" {
		t.Fatalf("starts = %s", got)
	}
	leap := Event{Title: "Leap", AllDay: true, Start: time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), Repeat: RepeatYearly, TZ: "UTC"}
	if err := leap.check(); err != nil {
		t.Fatal(err)
	}
	if o, ok := leap.Next(time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)); !ok || o.Start.Format(dayLayout) != "2028-02-29" {
		t.Fatalf("next = %v, %v", o.Start, ok)
	}
}

func TestARepeatStopsOnItsLastDay(t *testing.T) {
	e := Event{Title: "Course", Start: time.Date(2026, 5, 4, 18, 0, 0, 0, time.UTC), End: time.Date(2026, 5, 4, 19, 0, 0, 0, time.UTC),
		TZ: "UTC", Repeat: RepeatDaily, Until: time.Date(2026, 5, 6, 0, 0, 0, 0, time.UTC)}
	if err := e.check(); err != nil {
		t.Fatal(err)
	}
	got := starts(e.Between(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)), "2 Jan")
	if got != "4 May 5 May 6 May" {
		t.Fatalf("starts = %s", got)
	}
	if _, ok := e.Next(time.Date(2026, 5, 6, 18, 0, 0, 0, time.UTC)); ok {
		t.Fatal("an occurrence after the last day")
	}
}

func TestADailyEventYearsOldIsFoundToday(t *testing.T) {
	e := Event{Title: "Pills", Start: time.Date(2010, 1, 1, 8, 0, 0, 0, time.UTC), End: time.Date(2010, 1, 1, 8, 5, 0, 0, time.UTC), TZ: "UTC", Repeat: RepeatDaily}
	if err := e.check(); err != nil {
		t.Fatal(err)
	}
	got := starts(e.Between(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)), "2006-01-02")
	if got != "2026-12-14 2026-12-15" {
		t.Fatalf("starts = %s", got)
	}
}

func TestOccurrencesAreInOrderAcrossEvents(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(e Event) {
		t.Helper()
		e.TZ = "UTC"
		if _, err := s.AddEvent(e, now); err != nil {
			t.Fatal(err)
		}
	}
	day := func(d, h int) time.Time { return time.Date(2026, 6, d, h, 0, 0, 0, time.UTC) }
	add(Event{Title: "late", Start: day(3, 20), End: day(3, 21)})
	add(Event{Title: "daily", Start: day(1, 9), End: day(1, 10), Repeat: RepeatDaily})
	add(Event{Title: "before", Start: day(1, 7), End: day(1, 8)})
	add(Event{Title: "spans", Start: day(2, 23), End: day(3, 1)})
	add(Event{Title: "after", Start: day(9, 7), End: day(9, 8)})
	os, more, err := s.Occurrences(day(3, 0), day(4, 0))
	if err != nil || more {
		t.Fatalf("Occurrences: %v, more %v", err, more)
	}
	var got []string
	for _, o := range os {
		got = append(got, o.Event.Title)
	}
	if strings.Join(got, " ") != "spans daily late" {
		t.Fatalf("got %v", got)
	}
}

func TestSearchFindsEveryWordAndTakesThemLiterally(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	for _, e := range []Event{
		{Title: "Dentist", Place: "Bloor St", Start: at},
		{Title: "Lunch with Sam", Notes: "the place on Bloor", Start: at.AddDate(0, 0, 1)},
		{Title: "100% effort", Start: at.AddDate(0, 0, 2)},
	} {
		if _, err := s.AddEvent(e, now); err != nil {
			t.Fatal(err)
		}
	}
	titles := func(q string) string {
		evs, err := s.SearchEvents(q, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range evs {
			out = append(out, e.Title)
		}
		return strings.Join(out, "|")
	}
	if got := titles("bloor"); got != "Lunch with Sam|Dentist" {
		t.Fatalf("bloor = %s", got)
	}
	if got := titles("bloor sam"); got != "Lunch with Sam" {
		t.Fatalf("bloor sam = %s", got)
	}
	// A percent sign is a character to find, not a pattern.
	if got := titles("%"); got != "100% effort" {
		t.Fatalf("%% = %s", got)
	}
	if got := titles("  "); got != "" {
		t.Fatalf("blank = %s", got)
	}
}

func TestAlertsAreQueuedForTheNextOccurrenceOnly(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 6, 1, 8, 55, 0, 0, time.UTC)
	e, err := s.AddEvent(Event{Title: "Standup", TZ: "UTC", Repeat: RepeatDaily, Alerts: []int{10, 60},
		Start: time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC), End: time.Date(2026, 6, 1, 9, 15, 0, 0, time.UTC)}, now)
	if err != nil {
		t.Fatal(err)
	}
	as, err := s.PendingAlerts()
	if err != nil {
		t.Fatal(err)
	}
	// Ten minutes before today's has passed, and so has an hour before: each
	// waits for tomorrow's.
	if len(as) != 2 || as[0].Minutes != 60 || as[1].Minutes != 10 {
		t.Fatalf("alerts = %+v", as)
	}
	if got := as[0].FireAt.Format("2 Jan 15:04"); got != "2 Jun 08:00" {
		t.Fatalf("an hour before fires %s", got)
	}
	if as[0].Event.ID != e.ID || as[0].Occurrence.Format("2 Jan 15:04") != "2 Jun 09:00" {
		t.Fatalf("alert is for %+v", as[0])
	}

	// Delivered late, it moves to the occurrence after the one it announced
	// and not to the same one again.
	found, err := s.AlertDelivered(as[0].ID, time.Date(2026, 6, 2, 8, 0, 30, 0, time.UTC))
	if err != nil || !found {
		t.Fatalf("AlertDelivered = %v, %v", found, err)
	}
	as, _ = s.PendingAlerts()
	if len(as) != 2 || as[0].Minutes != 10 || as[1].Minutes != 60 || as[1].FireAt.Format("2 Jan 15:04") != "3 Jun 08:00" {
		t.Fatalf("after delivery = %+v", as)
	}
	if found, _ := s.AlertDelivered(999, now); found {
		t.Fatal("an alert that never existed was delivered")
	}
}

func TestAnAlertOfAnEventThatHappensOnceIsSpent(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	if _, err := s.AddEvent(Event{Title: "Flight", TZ: "UTC", Alerts: []int{30}, Start: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}, now); err != nil {
		t.Fatal(err)
	}
	as, _ := s.PendingAlerts()
	if len(as) != 1 {
		t.Fatalf("alerts = %d", len(as))
	}
	if _, err := s.AlertDelivered(as[0].ID, time.Date(2026, 6, 1, 11, 30, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if as, _ := s.PendingAlerts(); len(as) != 0 {
		t.Fatalf("still queued: %+v", as)
	}
}

func TestChangingAndRemovingAnEventTakeItsAlertsAlong(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	e, err := s.AddEvent(Event{Title: "Call", TZ: "UTC", Alerts: []int{15}, Persona: "p1", Start: time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)}, now)
	if err != nil {
		t.Fatal(err)
	}
	e.Start, e.End, e.Title = time.Date(2026, 6, 5, 14, 0, 0, 0, time.UTC), time.Time{}, "Call, moved"
	if _, err := s.ChangeEvent(e, now); err != nil {
		t.Fatal(err)
	}
	as, _ := s.PendingAlerts()
	if len(as) != 1 || as[0].FireAt.Format("2 Jan 15:04") != "5 Jun 13:45" || as[0].Event.Title != "Call, moved" {
		t.Fatalf("after the change = %+v", as)
	}
	got, _, _ := s.Event(e.ID)
	if got.Persona != "p1" {
		t.Fatalf("where it was added changed to %q", got.Persona)
	}
	if _, err := s.ChangeEvent(Event{ID: 999, Title: "x", Start: e.Start}, now); err != ErrNotFound {
		t.Fatalf("changing a missing event: %v", err)
	}
	if found, err := s.RemoveEvent(e.ID, now); err != nil || !found {
		t.Fatalf("RemoveEvent = %v, %v", found, err)
	}
	if as, _ := s.PendingAlerts(); len(as) != 0 {
		t.Fatalf("alerts outlived their event: %+v", as)
	}
	if found, _ := s.RemoveEvent(e.ID, now); found {
		t.Fatal("removed twice")
	}
}

func TestARepeatStepsOverAndFallsOnSeveralDays(t *testing.T) {
	utc := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.UTC) }
	// 2 December 2026 is a Wednesday.
	shift := Event{Title: "Shift", Start: utc(2026, 12, 2, 9), End: utc(2026, 12, 2, 17), TZ: "UTC",
		Repeat: RepeatWeekly, Every: 2, Days: []time.Weekday{time.Sunday, time.Wednesday, time.Monday, time.Wednesday}}
	if err := shift.check(); err != nil {
		t.Fatal(err)
	}
	// The Monday before the start is not an occurrence, and the Sunday
	// belongs to the week that began on the Monday before it.
	got := starts(shift.Between(utc(2026, 11, 1, 0), utc(2027, 1, 1, 0)), "Mon 2 Jan")
	if got != "Wed 2 Dec Sun 6 Dec Mon 14 Dec Wed 16 Dec Sun 20 Dec Mon 28 Dec Wed 30 Dec" {
		t.Errorf("starts = %s", got)
	}
	if got := shift.Recurrence(); got != "every 2 weeks on Mon, Wed, Sun" {
		t.Errorf("recurrence = %q", got)
	}
	// Entered years later it is still on its own weeks: 5 March 2040 is a
	// Monday a whole number of fortnights after the week it began in, and
	// the week after is one it skips.
	got = starts(shift.Between(utc(2040, 3, 5, 0), utc(2040, 3, 19, 0)), "Mon 2 Jan 2006")
	if got != "Mon 5 Mar 2040 Wed 7 Mar 2040 Sun 11 Mar 2040" {
		t.Errorf("years on, starts = %s", got)
	}

	pills := Event{Title: "Pills", AllDay: true, Start: utc(2026, 12, 1, 0), TZ: "UTC", Repeat: RepeatDaily, Every: 3}
	if err := pills.check(); err != nil {
		t.Fatal(err)
	}
	if got := starts(pills.Between(utc(2026, 12, 1, 0), utc(2026, 12, 11, 0)), "2 Jan"); got != "1 Dec 4 Dec 7 Dec 10 Dec" {
		t.Errorf("every third day = %s", got)
	}
	quarter := Event{Title: "Filing", AllDay: true, Start: utc(2026, 1, 31, 0), TZ: "UTC", Repeat: RepeatMonthly, Every: 3}
	if err := quarter.check(); err != nil {
		t.Fatal(err)
	}
	// April has no 31st, and the count goes on past it.
	if got := starts(quarter.Between(utc(2026, 1, 1, 0), utc(2027, 2, 1, 0)), "2 Jan 2006"); got != "31 Jan 2026 31 Jul 2026 31 Oct 2026 31 Jan 2027" {
		t.Errorf("every third month = %s", got)
	}
}

func TestDaysOfTheWeekThatCannotBeKeptAreRefused(t *testing.T) {
	wed := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	base := Event{Title: "Shift", Start: wed, End: wed.Add(time.Hour), TZ: "UTC", Repeat: RepeatWeekly}
	for name, change := range map[string]func(*Event){
		"a start on none of its days": func(e *Event) { e.Days = []time.Weekday{time.Monday, time.Friday} },
		"days on a monthly repeat":    func(e *Event) { e.Repeat, e.Days = RepeatMonthly, []time.Weekday{time.Wednesday} },
		"a step of nothing":           func(e *Event) { e.Every = -1 },
		"a step past the limit":       func(e *Event) { e.Every = MaxRepeatEvery + 1 },
		"longer than the gap to the next day": func(e *Event) {
			e.Days, e.End = []time.Weekday{time.Wednesday, time.Thursday}, wed.Add(25*time.Hour)
		},
	} {
		e := base
		change(&e)
		if err := e.check(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// The same length is fine where the next day is two away, and days that
	// say only what the start says are dropped.
	ok := base
	ok.Days, ok.End = []time.Weekday{time.Wednesday, time.Friday}, wed.Add(25*time.Hour)
	if err := ok.check(); err != nil {
		t.Error(err)
	}
	one := base
	one.Days = []time.Weekday{time.Wednesday}
	if err := one.check(); err != nil || one.Days != nil {
		t.Errorf("days = %v, err = %v", one.Days, err)
	}
}

func TestARepeatsStepAndDaysAreStored(t *testing.T) {
	s := open(t)
	wed := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	in := Event{Title: "Shift", Start: wed, End: wed.Add(time.Hour), TZ: "UTC", Repeat: RepeatWeekly, Every: 2,
		Days: []time.Weekday{time.Friday, time.Wednesday}, Alerts: []int{10}}
	added, err := s.AddEvent(in, wed)
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := s.Event(added.ID)
	if err != nil || e.Every != 2 || len(e.Days) != 2 || e.Days[0] != time.Wednesday || e.Days[1] != time.Friday {
		t.Fatalf("every %d on %v, err %v", e.Every, e.Days, err)
	}
	// The alert after Wednesday's is for Friday, not for a week on.
	as, _ := s.PendingAlerts()
	if len(as) != 1 || as[0].Occurrence.Format("Mon 2 Jan") != "Fri 4 Dec" {
		t.Fatalf("alerts = %+v", as)
	}
}

func TestOneTimeOfARepeatIsLeftOutMovedAndPutBack(t *testing.T) {
	s := open(t)
	at := func(d, h, m int) time.Time { return time.Date(2026, 6, d, h, m, 0, 0, time.UTC) }
	now := at(1, 7, 0)
	e, err := s.AddEvent(Event{Title: "Standup", TZ: "UTC", Repeat: RepeatDaily, Alerts: []int{10}, Start: at(1, 9, 0), End: at(1, 9, 15)}, now)
	if err != nil {
		t.Fatal(err)
	}
	week := func() string {
		os, _, err := s.Occurrences(at(1, 0, 0), at(6, 0, 0))
		if err != nil {
			t.Fatal(err)
		}
		return starts(os, "2 15:04")
	}
	alert := func() string {
		as, _ := s.PendingAlerts()
		if len(as) != 1 {
			t.Fatalf("alerts = %+v", as)
		}
		return as[0].FireAt.Format("2 15:04")
	}

	// Today's is left out, and its alert goes to tomorrow's.
	if _, err := s.Except(e.ID, Exception{Original: at(1, 9, 0), Skipped: true}, now); err != nil {
		t.Fatal(err)
	}
	if got := week(); got != "2 09:00 3 09:00 4 09:00 5 09:00" {
		t.Errorf("after leaving one out: %s", got)
	}
	if got := alert(); got != "2 08:50" {
		t.Errorf("alert fires %s", got)
	}
	// Thursday's is moved to Wednesday afternoon, where it falls in order
	// among the others and keeps the start its repeat gave it.
	if _, err := s.Except(e.ID, Exception{Original: at(4, 9, 0), Start: at(3, 14, 0), End: at(3, 14, 30)}, now); err != nil {
		t.Fatal(err)
	}
	if got := week(); got != "2 09:00 3 09:00 3 14:00 5 09:00" {
		t.Errorf("after moving one: %s", got)
	}
	got, _, _ := s.Event(e.ID)
	o, err := got.On(at(3, 0, 0), true)
	if err == nil {
		t.Errorf("a day with two times picked one out: %v", o.Start)
	}
	if o, err = got.On(at(3, 14, 0), false); err != nil || !o.Moved() || !o.Original.Equal(at(4, 9, 0)) {
		t.Errorf("the moved one = %+v, %v", o, err)
	}
	// Tuesday's is moved to an hour from now; the alert follows it.
	if _, err := s.Except(e.ID, Exception{Original: at(2, 9, 0), Start: at(1, 8, 0), End: at(1, 8, 15)}, now); err != nil {
		t.Fatal(err)
	}
	if got := alert(); got != "1 07:50" {
		t.Errorf("alert of the moved one fires %s", got)
	}

	for name, x := range map[string]Exception{
		"a time the repeat does not have":   {Original: at(3, 10, 0), Skipped: true},
		"a move that ends before it starts": {Original: at(5, 9, 0), Start: at(5, 12, 0), End: at(5, 11, 0)},
	} {
		if _, err := s.Except(e.ID, x, now); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := s.Restore(e.ID, at(5, 9, 0), now); err == nil {
		t.Error("a time that was never touched was put back")
	}
	once, _ := s.AddEvent(Event{Title: "Flight", TZ: "UTC", Start: at(9, 12, 0)}, now)
	if _, err := s.Except(once.ID, Exception{Original: at(9, 12, 0), Skipped: true}, now); err == nil {
		t.Error("an event that happens once had one time left out")
	}

	if _, err := s.Restore(e.ID, at(1, 9, 0), now); err != nil {
		t.Fatal(err)
	}
	if got := week(); got != "1 08:00 1 09:00 3 09:00 3 14:00 5 09:00" {
		t.Errorf("after putting one back: %s", got)
	}

	// Ending the repeat on Wednesday takes Thursday's away, and the move
	// that was made of it with it. A change that moves the whole event
	// leaves none of its times where they were, so nothing done to one
	// survives.
	got, _, _ = s.Event(e.ID)
	got.Until = at(3, 0, 0)
	changed, err := s.ChangeEvent(got, now)
	if err != nil || len(changed.Exceptions) != 1 {
		t.Fatalf("exceptions after ending sooner = %+v, %v", changed.Exceptions, err)
	}
	if got := week(); got != "1 08:00 1 09:00 3 09:00" {
		t.Errorf("after ending sooner: %s", got)
	}
	changed.Start, changed.End = at(1, 10, 0), at(1, 10, 15)
	if changed, err = s.ChangeEvent(changed, now); err != nil || len(changed.Exceptions) != 0 {
		t.Fatalf("exceptions after moving the event = %+v, %v", changed.Exceptions, err)
	}
	if got := week(); got != "1 10:00 2 10:00 3 10:00" {
		t.Errorf("after moving the event: %s", got)
	}
}

func TestARemovedEventIsKeptForAWhileAndCanBePutBack(t *testing.T) {
	s := open(t)
	at := func(d, h int) time.Time { return time.Date(2026, 6, d, h, 0, 0, 0, time.UTC) }
	now := at(1, 7)
	e, err := s.AddEvent(Event{Title: "Standup kiln", TZ: "UTC", Repeat: RepeatDaily, Alerts: []int{10}, Start: at(1, 9), End: at(1, 10)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Except(e.ID, Exception{Original: at(3, 9), Skipped: true}, now); err != nil {
		t.Fatal(err)
	}
	if found, err := s.RemoveEvent(e.ID, now); err != nil || !found {
		t.Fatalf("RemoveEvent = %v, %v", found, err)
	}

	// Removed, it is nowhere a persona or a page looks for events.
	if _, found, _ := s.Event(e.ID); found {
		t.Error("a removed event is still read by its id")
	}
	if os, _, _ := s.Occurrences(at(1, 0), at(9, 0)); len(os) != 0 {
		t.Errorf("a removed event still happens: %d times", len(os))
	}
	if evs, _ := s.SearchEvents("kiln", 0); len(evs) != 0 {
		t.Error("a removed event is still found by its words")
	}
	if gone, _ := s.LeftOut(at(1, 0), at(9, 0)); len(gone) != 0 {
		t.Error("a removed event still lists the time left out of it")
	}
	if n, _ := s.CountEvents(); n != 0 {
		t.Errorf("a removed event counts toward the limit: %d", n)
	}
	if _, err := s.ChangeEvent(e, now); err != ErrNotFound {
		t.Errorf("changing a removed event: %v", err)
	}
	if _, err := s.Except(e.ID, Exception{Original: at(4, 9), Skipped: true}, now); err != ErrNotFound {
		t.Errorf("leaving a time out of a removed event: %v", err)
	}
	kept, err := s.RemovedEvents(now)
	if err != nil || len(kept) != 1 || kept[0].Title != "Standup kiln" || !kept[0].RemovedAt.Equal(now) {
		t.Fatalf("kept = %+v, %v", kept, err)
	}

	// Put back two days on, it is as it was: the time left out is still
	// left out, and its alert is for the next time round from then.
	later := at(3, 7)
	back, err := s.RestoreEvent(e.ID, later)
	if err != nil || len(back.Exceptions) != 1 || !back.RemovedAt.IsZero() {
		t.Fatalf("put back = %+v, %v", back, err)
	}
	os, _, _ := s.Occurrences(at(3, 0), at(6, 0))
	if got := starts(os, "2 15:04"); got != "4 09:00 5 09:00" {
		t.Errorf("after putting it back: %s", got)
	}
	if as, _ := s.PendingAlerts(); len(as) != 1 || as[0].FireAt.Format("2 15:04") != "4 08:50" {
		t.Errorf("alerts after putting it back = %+v", as)
	}
	if _, err := s.RestoreEvent(e.ID, later); err != ErrNotFound {
		t.Errorf("putting back an event that is there: %v", err)
	}
	if found, _ := s.DeleteRemovedEvent(e.ID); found {
		t.Error("an event that is in the calendar was deleted as a removed one")
	}

	// Its time up, it is not offered, cannot be put back, and is deleted.
	if _, err := s.RemoveEvent(e.ID, later); err != nil {
		t.Fatal(err)
	}
	past := later.Add(RemovedKeep)
	if kept, _ := s.RemovedEvents(past); len(kept) != 0 {
		t.Errorf("still offered when its time is up: %+v", kept)
	}
	if _, err := s.RestoreEvent(e.ID, past); err != ErrNotFound {
		t.Errorf("put back after its time was up: %v", err)
	}
	if err := s.PurgeRemovedEvents(past.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	var n int
	if s.db.QueryRow(`SELECT count(*) FROM events`).Scan(&n); n != 1 {
		t.Fatalf("deleted a minute early: %d rows", n)
	}
	if err := s.PurgeRemovedEvents(past); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"events", "event_exceptions", "event_alerts"} {
		if s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); n != 0 {
			t.Errorf("%d rows left in %s after its time was up", n, table)
		}
	}

	// Deleted for good by its person, it is gone at once.
	f, _ := s.AddEvent(Event{Title: "Flight", TZ: "UTC", Start: at(9, 12)}, now)
	s.RemoveEvent(f.ID, now)
	if found, err := s.DeleteRemovedEvent(f.ID); err != nil || !found {
		t.Fatalf("DeleteRemovedEvent = %v, %v", found, err)
	}
	if kept, _ := s.RemovedEvents(now); len(kept) != 0 {
		t.Errorf("kept after being deleted for good: %+v", kept)
	}
}

// Santiago puts its clocks forward at midnight, so that day has no midnight.
// A whole-day event on it, and a repeat that passes through it, stay on
// their dates.
func TestAWholeDayStaysOnADayWithNoMidnight(t *testing.T) {
	s := open(t)
	loc := zone(t, "America/Santiago")
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	if probe := time.Date(2026, 9, 6, 0, 0, 0, 0, loc); probe.Day() == 6 && probe.Hour() == 0 {
		t.Skip("this zone data has a midnight on that day")
	}
	e, err := s.AddEvent(Event{
		Title: "Feria", AllDay: true, TZ: "America/Santiago", Repeat: RepeatDaily,
		Start: time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	got := e.Between(time.Date(2026, 9, 4, 12, 0, 0, 0, loc), time.Date(2026, 9, 9, 0, 0, 0, 0, loc))
	if days := starts(got, "2006-01-02"); days != "2026-09-04 2026-09-05 2026-09-06 2026-09-07 2026-09-08" {
		t.Errorf("the days of a daily event across that night are %s", days)
	}
	one, err := s.AddEvent(Event{
		Title: "Cumpleaños", AllDay: true, TZ: "America/Santiago",
		Start: time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if day := one.Start.Format("2006-01-02"); day != "2026-09-06" {
		t.Errorf("an event on the day itself was put on %s", day)
	}
}

// A list answers with the soonest and does the work of the soonest: a full
// calendar of repeats over a long span, or a span far from when they began,
// is not laid out whole first.
func TestALongSpanOfManyRepeatsIsAnsweredQuickly(t *testing.T) {
	s := open(t)
	loc := zone(t, "America/Toronto")
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for i := range 300 {
		repeat := []string{RepeatDaily, RepeatWeekly, RepeatMonthly, RepeatYearly}[i%4]
		if _, err := s.AddEvent(Event{
			Title: "Standing", TZ: "America/Toronto", Repeat: repeat,
			Start: time.Date(2020, 1, 1+i%28, 9, i%60, 0, 0, loc), End: time.Date(2020, 1, 1+i%28, 10, 0, 0, 0, loc),
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, from := range []time.Time{
		time.Date(2026, 3, 1, 0, 0, 0, 0, loc),
		time.Date(9000, 1, 1, 0, 0, 0, 0, loc),
	} {
		began := time.Now()
		got, more, err := s.Occurrences(from, from.AddDate(0, 0, 400))
		if err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("listing from %d took %s", from.Year(), took)
		}
		if len(got) != MaxOccurrences || !more {
			t.Fatalf("from %d: %d occurrences, more %v", from.Year(), len(got), more)
		}
		// 75 daily events and the first of the others fill the first days,
		// in order and with none passed over.
		for i := 1; i < len(got); i++ {
			if got[i].Start.Before(got[i-1].Start) {
				t.Fatalf("from %d: out of order at %d", from.Year(), i)
			}
		}
		if first, last := got[0].Start, got[len(got)-1].Start; first.Before(from) || last.Sub(first) > 15*24*time.Hour {
			t.Errorf("from %d: the soonest run from %s to %s", from.Year(), first, last)
		}
	}
	// A monthly and a yearly repeat entered far from their first day land
	// on the days they would have, walked from the start.
	monthly, _ := s.AddEvent(Event{Title: "Rent", TZ: "America/Toronto", Repeat: RepeatMonthly, Every: 2,
		Start: time.Date(2020, 1, 31, 9, 0, 0, 0, loc), End: time.Date(2020, 1, 31, 10, 0, 0, 0, loc)}, now)
	if got := starts(monthly.Between(time.Date(2031, 1, 1, 0, 0, 0, 0, loc), time.Date(2032, 1, 1, 0, 0, 0, 0, loc)), "2006-01-02"); got != "2031-01-31 2031-03-31 2031-05-31 2031-07-31" {
		t.Errorf("every other month on the 31st, in 2031: %s", got)
	}
	yearly, _ := s.AddEvent(Event{Title: "Leap", TZ: "America/Toronto", Repeat: RepeatYearly,
		Start: time.Date(2020, 2, 29, 9, 0, 0, 0, loc), End: time.Date(2020, 2, 29, 10, 0, 0, 0, loc)}, now)
	if got := starts(yearly.Between(time.Date(2039, 1, 1, 0, 0, 0, 0, loc), time.Date(2049, 1, 1, 0, 0, 0, 0, loc)), "2006-01-02"); got != "2040-02-29 2044-02-29 2048-02-29" {
		t.Errorf("the 29th of February, in the 2040s: %s", got)
	}
}

// What one search costs does not grow with what it is asked.
func TestASearchReadsOnlySoManyWords(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.AddEvent(Event{Title: "Dentist", Start: time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)}, now); err != nil {
		t.Fatal(err)
	}
	// Far more words than a query may bind, each of which the event holds.
	got, err := s.SearchEvents(strings.Repeat("dent ", 20000), 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %d events, %v", len(got), err)
	}
	// Words past the limit are not looked for.
	got, err = s.SearchEvents(strings.Repeat("dent ", MaxSearchWords)+"nowhere", 10)
	if err != nil || len(got) != 1 {
		t.Errorf("a word past the limit was looked for: %d events, %v", len(got), err)
	}
}
