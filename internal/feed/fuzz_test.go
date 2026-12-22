// SPDX-License-Identifier: AGPL-3.0-or-later

package feed

import "testing"

// A calendar feed comes from outside the box. Whatever it holds, reading it
// ends, and every event it gives overlaps the range asked for.
func FuzzParse(f *testing.F) {
	f.Add(cal(vevent("UID:1", "DTSTART;TZID=America/Toronto:20261205T090000", "DTEND;TZID=America/Toronto:20261205T100000", "SUMMARY:Dentist")))
	f.Add(cal(vevent("UID:2", "DTSTART;VALUE=DATE:20261201", "RRULE:FREQ=DAILY;INTERVAL=1", "EXDATE;VALUE=DATE:20261203", "SUMMARY:Every day")))
	f.Add(cal(vevent("UID:3", "DTSTART:20261201T120000Z", "RRULE:FREQ=WEEKLY;BYDAY=MO,WE;UNTIL=20261231T000000Z", "SUMMARY:Twice a week")))
	f.Add(cal(vevent("UID:4", "DTSTART:20261201T120000Z", "RRULE:FREQ=SECONDLY", "SUMMARY:Too often")))
	f.Add([]byte("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\n SUMMARY:folded\r\n"))
	f.Add([]byte("not a calendar"))
	f.Fuzz(func(t *testing.T, body []byte) {
		got, err := Parse(body, dec1, jan1, toronto)
		if err != nil {
			return
		}
		for _, e := range got.Events {
			// A whole day is a date, read in the local zone, so it may fall a
			// day either side of the range as UTC writes it. Its End is its
			// last day.
			from, to := dec1, jan1
			if e.AllDay {
				from, to = from.AddDate(0, 0, -1), to.AddDate(0, 0, 1)
			}
			if e.Start.After(to) || e.End.Before(from) {
				t.Fatalf("an event outside the range: %v to %v", e.Start, e.End)
			}
		}
	})
}
