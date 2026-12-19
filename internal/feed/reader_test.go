// SPDX-License-Identifier: AGPL-3.0-or-later

package feed

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var readFrom, readTo = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 12, 1, 0, 0, 0, 0, time.UTC)

// Reading apart gives what reading here does, whatever zone the box is in.
func TestReadReadsAsParseDoes(t *testing.T) {
	body := cal(
		vevent("UID:a", "SUMMARY:Kiln", "DTSTART;TZID=Europe/Berlin:20261201T090000", "DTEND;TZID=Europe/Berlin:20261201T100000", "RRULE:FREQ=WEEKLY;COUNT=4"),
		vevent("UID:b", "SUMMARY:No zone", "DTSTART:20261202T090000"),
		vevent("UID:c", "SUMMARY:Whole day", "DTSTART;VALUE=DATE:20261203"))
	for _, name := range []string{"UTC", "America/New_York", "Local"} {
		local, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		want, err := Parse(body, readFrom, readTo, local)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Read(context.Background(), body, readFrom, readTo, local)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Events) != 6 || len(want.Events) != 6 {
			t.Fatalf("%s: %d and %d events", name, len(got.Events), len(want.Events))
		}
		for i := range want.Events {
			g, w := got.Events[i], want.Events[i]
			if !g.Start.Equal(w.Start) || !g.End.Equal(w.End) || !g.Original.Equal(w.Original) {
				t.Errorf("%s: %v read apart as %v", name, w, g)
			}
			g.Start, g.End, g.Original = w.Start, w.End, w.Original
			if !reflect.DeepEqual(g, w) {
				t.Errorf("%s: %v read apart as %v", name, w, g)
			}
		}
	}
	if _, err := Read(context.Background(), []byte("<html>"), readFrom, readTo, nil); !errors.Is(err, ErrNotCalendar) {
		t.Errorf("a page: %v", err)
	}
}

// A file of many repeats is cut to its soonest events as it is read, and
// does not first hold every time of all of them.
func TestAFileOfManyRepeatsIsCutAsItIsRead(t *testing.T) {
	var events []string
	for i := range 60 {
		events = append(events, vevent(fmt.Sprintf("UID:%d", i), "SUMMARY:x", "DTSTART:20261101T000000Z", "RRULE:FREQ=DAILY;BYHOUR=0,1,2,3,4,5,6,7,8,9"))
	}
	f, err := Parse(cal(events...), readFrom, readTo, time.UTC)
	if err != nil || len(f.Events) != MaxEvents || !f.Truncated {
		t.Fatalf("%d events, truncated %v, %v", len(f.Events), f.Truncated, err)
	}
	// Sixty events ten times a day are the first four days.
	if last := f.Events[len(f.Events)-1].Start; last.After(readFrom.AddDate(0, 0, 4)) {
		t.Errorf("the last one kept is on %v, and sooner ones were not", last)
	}
}

// What the bounds do not catch the process does.
func TestACalendarThatTakesTooLongIsGivenUp(t *testing.T) {
	old := readerTime
	readerTime = 700 * time.Millisecond
	defer func() { readerTime = old }()
	var events []string
	for i := range 19000 {
		events = append(events, vevent(fmt.Sprintf("UID:%d", i), "SUMMARY:"+strings.Repeat("x", 100), "DTSTART:19900101T000000Z", "RRULE:FREQ=YEARLY;BYMONTH=2;BYMONTHDAY=31"))
	}
	start := time.Now()
	if _, err := Read(context.Background(), cal(events...), readFrom, readTo, time.UTC); !errors.Is(err, ErrTangled) {
		t.Fatalf("got %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("given up after %v", took)
	}
}
