// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const secretLink = "https://calendar.example.org/private-6f1c2e9a/basic.ics?key=hunter2"

func timed(uid, title string, start time.Time, length time.Duration) OutsideEvent {
	return OutsideEvent{UID: uid, Original: start, Title: title, Start: start, End: start.Add(length), Busy: true}
}

func TestALinkIsCheckedAndKeptWithoutBeingHandedBack(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	for name, c := range map[string][2]string{
		"plain http":        {"Work", "http://calendar.example.org/a.ics"},
		"a file":            {"Work", "file:///etc/passwd"},
		"no link at all":    {"Work", "tomorrow"},
		"no name":           {"  ", secretLink},
		"a name too long":   {strings.Repeat("w", MaxLinkLabel+1), secretLink},
		"a link too long":   {"Work", "https://calendar.example.org/" + strings.Repeat("a", 2100)},
		"an unreadable one": {"Work", "https://calendar.example.org/%zz"},
	} {
		_, err := s.AddLink(c[0], c[1], now)
		if err == nil {
			t.Errorf("%s was accepted", name)
		} else if strings.Contains(err.Error(), "calendar.example.org") || strings.Contains(err.Error(), "passwd") {
			t.Errorf("%s: the refusal quotes the link: %v", name, err)
		}
	}

	// A webcal link is https under another name, and a name is one line.
	l, err := s.AddLink(" Work\ncalendar ", strings.Replace(secretLink, "https", "webcal", 1)+"#frag", now)
	if err != nil {
		t.Fatal(err)
	}
	if l.Label != "Work calendar" || l.Host != "calendar.example.org" || !l.FetchedAt.IsZero() {
		t.Errorf("link = %+v", l)
	}
	if f, err := s.LinkSecret(l.ID); err != nil || f.URL != secretLink {
		t.Errorf("the fetch is given %q, %v", f.URL, err)
	}
	if _, err := s.AddLink("Work calendar", secretLink, now); err == nil {
		t.Error("a second calendar took the first one's name")
	}
	for i := 1; i < MaxLinks; i++ {
		if _, err := s.AddLink("n"+string(rune('a'+i)), secretLink, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddLink("one too many", secretLink, now); err == nil {
		t.Errorf("more than %d links were accepted", MaxLinks)
	}
}

func TestOutsideEventsAreReadBesideAPersonsOwnAndReplacedWhole(t *testing.T) {
	s := open(t)
	at := func(d, h int) time.Time { return time.Date(2026, 6, d, h, 0, 0, 0, time.UTC) }
	now := at(1, 8)
	l, _ := s.AddLink("Work", secretLink, now)
	own, _ := s.AddEvent(Event{Title: "Dentist", TZ: "UTC", Start: at(2, 10), End: at(2, 11)}, now)
	holiday := OutsideEvent{UID: "h", Original: at(3, 0), Title: "Holiday", AllDay: true, Start: at(3, 0), End: at(3, 0)}
	review := timed("r", "Review kiln budget", at(2, 9), time.Hour)
	review.Place, review.Notes, review.TZ = "Room 2", "Bring numbers.", "Europe/Berlin"
	if err := s.LinkRead(l.ID, []OutsideEvent{review, timed("s", "Standup", at(2, 14), 15*time.Minute), timed("s", "Standup", at(4, 14), 15*time.Minute), holiday},
		LinkMeta{ETag: `"v1"`, Every: 12 * time.Hour, Truncated: true}, now); err != nil {
		t.Fatal(err)
	}

	os, _, err := s.Occurrences(at(1, 0), at(5, 0))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range os {
		line := o.Start.UTC().Format("2 15:04 ") + o.Event.Title
		if o.Event.AllDay {
			// A whole day is a date, wherever the box is.
			line = o.Start.Format("2 00:00 ") + o.Event.Title
		}
		if o.Event.From != nil {
			line += " [" + o.Event.From.Label + "]"
		}
		got = append(got, line)
	}
	want := "2 09:00 Review kiln budget [Work] | 2 10:00 Dentist | 2 14:00 Standup [Work] | 3 00:00 Holiday [Work] | 4 14:00 Standup [Work]"
	if s := strings.Join(got, " | "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
	first := os[0].Event
	if first.ID < OutsideIDBase || first.Place != "Room 2" || first.Location().String() != "Europe/Berlin" || !first.From.Busy {
		t.Errorf("outside event = %+v", first)
	}
	if hol := os[3]; !hol.Event.AllDay || hol.Event.From.Busy {
		t.Errorf("a whole day from outside = %+v", hol.Event)
	}
	// The two times of one event share a number, and it is not the other's.
	if os[2].Event.ID != os[4].Event.ID || os[2].Event.ID == first.ID {
		t.Errorf("numbers: %d %d %d", first.ID, os[2].Event.ID, os[4].Event.ID)
	}
	if n, _ := s.CountEvents(); n != 1 {
		t.Errorf("outside events count toward a person's limit: %d", n)
	}
	if links, _ := s.Links(); len(links) != 1 || links[0].Events != 4 || !links[0].Truncated || links[0].Every != 12*time.Hour || !links[0].FetchedAt.Equal(now) {
		t.Errorf("links = %+v", links)
	}
	if f, _ := s.LinkSecret(l.ID); f.ETag != `"v1"` {
		t.Errorf("etag = %q", f.ETag)
	}

	// Found by their words beside a person's own, and read by number.
	if evs, _ := s.SearchEvents("kiln", 0); len(evs) != 1 || evs[0].From == nil {
		t.Errorf("search = %+v", evs)
	}
	if evs, _ := s.SearchEvents("standup", 0); len(evs) != 1 {
		t.Errorf("an event that comes round twice was found %d times", len(evs))
	}
	if e, found, _ := s.Event(first.ID); !found || e.Title != "Review kiln budget" {
		t.Errorf("by number: %+v, %v", e, found)
	}

	// It is read here and changed nowhere.
	if _, err := s.RemoveEvent(first.ID, now); !errors.Is(err, ErrOutside) {
		t.Errorf("removing an outside event: %v", err)
	}
	if _, err := s.Except(first.ID, Exception{Original: at(2, 9), Skipped: true}, now); !errors.Is(err, ErrOutside) {
		t.Errorf("leaving out a time of an outside event: %v", err)
	}
	changed := first
	changed.Title, changed.Alerts = "Mine now", []int{15}
	if back, err := s.ChangeEvent(changed, now); err != nil || back.Title != "Review kiln budget" || len(back.Alerts) != 1 || !back.From.OwnAlerts {
		t.Errorf("changing an outside event = %+v, %v", back, err)
	}

	// A second fetch replaces the first: what is gone from the file is gone
	// here, and an event keeps its number.
	if err := s.LinkRead(l.ID, []OutsideEvent{timed("s", "Standup", at(4, 15), 15*time.Minute)}, LinkMeta{}, now); err != nil {
		t.Fatal(err)
	}
	os2, _, _ := s.Occurrences(at(1, 0), at(5, 0))
	if len(os2) != 2 || os2[1].Event.ID != os[2].Event.ID || os2[1].Start.UTC().Hour() != 15 {
		t.Errorf("after a second fetch: %+v", os2)
	}

	// Removed, nothing of it is left, and a person's own event is untouched.
	if found, err := s.RemoveLink(l.ID); err != nil || !found {
		t.Fatal(found, err)
	}
	for _, table := range []string{"calendar_links", "outside_keys", "outside_events", "outside_alerts"} {
		var n int
		if s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); n != 0 {
			t.Errorf("%d rows left in %s", n, table)
		}
	}
	if e, found, _ := s.Event(own.ID); !found || e.Title != "Dentist" {
		t.Error("a person's own event went with the link")
	}
}

func TestAlertsOfOutsideEventsFollowTheLinkUnlessAnEventHasItsOwn(t *testing.T) {
	s := open(t)
	at := func(d, h, m int) time.Time { return time.Date(2026, 6, d, h, m, 0, 0, time.UTC) }
	now := at(1, 8, 0)
	l, _ := s.AddLink("Work", secretLink, now)
	events := []OutsideEvent{
		timed("a", "Review", at(1, 9, 0), time.Hour),
		timed("b", "Standup", at(1, 14, 0), time.Hour),
		timed("far", "Offsite", at(20, 9, 0), time.Hour),
	}
	if err := s.LinkRead(l.ID, events, LinkMeta{}, now); err != nil {
		t.Fatal(err)
	}
	queued := func() string {
		as, err := s.PendingOutsideAlerts()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range as {
			if a.ID < OutsideIDBase || a.Event.From == nil {
				t.Fatalf("alert = %+v", a)
			}
			out = append(out, a.FireAt.Format("2 15:04 ")+a.Event.Title)
		}
		return strings.Join(out, " | ")
	}
	if got := queued(); got != "" {
		t.Errorf("alerts with none set: %s", got)
	}

	// The link's alerts reach every event that is near; the one weeks away
	// waits until it is.
	if err := s.SetLinkAlerts(l.ID, []int{10, 10}, now); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "1 08:50 Review | 1 13:50 Standup" {
		t.Errorf("link alerts: %s", got)
	}
	// One event's own alerts replace the link's for it, and none is a choice.
	os, _, _ := s.Occurrences(at(1, 0, 0), at(2, 0, 0))
	review, standup := os[0].Event, os[1].Event
	review.Alerts = []int{30, 5}
	if _, err := s.ChangeEvent(review, now); err != nil {
		t.Fatal(err)
	}
	standup.Alerts = nil
	if _, err := s.ChangeEvent(standup, now); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "1 08:30 Review | 1 08:55 Review" {
		t.Errorf("own alerts: %s", got)
	}

	// A fetch keeps what was set and does not queue again what was delivered.
	as, _ := s.PendingOutsideAlerts()
	if found, err := s.OutsideAlertDelivered(as[0].ID); err != nil || !found {
		t.Fatal(found, err)
	}
	later := at(1, 8, 40)
	if err := s.LinkRead(l.ID, events, LinkMeta{}, later); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "1 08:55 Review" {
		t.Errorf("after a fetch: %s", got)
	}
	// One that came due while the box was down is still there to deliver,
	// until its event is gone from the file.
	down := at(1, 9, 30)
	if err := s.QueueOutsideAlerts(down); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "1 08:55 Review" {
		t.Errorf("a due alert was dropped: %s", got)
	}
	if err := s.LinkRead(l.ID, events[1:], LinkMeta{}, down); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "" {
		t.Errorf("an alert outlived its event: %s", got)
	}
	// Put back on the link's, it has the link's again; and as the days pass
	// the far one comes within reach.
	if _, err := s.ResetOutsideAlerts(standup.ID, down); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "1 13:50 Standup" {
		t.Errorf("back on the link's: %s", got)
	}
	if err := s.QueueOutsideAlerts(at(15, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if got := queued(); got != "1 13:50 Standup | 20 08:50 Offsite" {
		t.Errorf("days later: %s", got)
	}
	for name, alerts := range map[string][]int{"five alerts": {1, 2, 3, 4, 5}, "one too early": {MaxAlertMinutes + 1}, "a negative one": {-5}} {
		if err := s.SetLinkAlerts(l.ID, alerts, now); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// An alert queued again keeps its number, so a delivery under way when the
// queue is made again can still say it was delivered. One whose event moved
// keeps it too, at its new time.
func TestAnAlertQueuedAgainKeepsItsNumber(t *testing.T) {
	s := open(t)
	at := func(h, m int) time.Time { return time.Date(2026, 6, 1, h, m, 0, 0, time.UTC) }
	now := at(8, 0)
	l, _ := s.AddLink("Work", secretLink, now)
	events := []OutsideEvent{timed("a", "Review", at(9, 0), time.Hour)}
	if err := s.LinkRead(l.ID, events, LinkMeta{}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLinkAlerts(l.ID, []int{10}, now); err != nil {
		t.Fatal(err)
	}
	before, _ := s.PendingOutsideAlerts()
	if len(before) != 1 {
		t.Fatalf("queued: %+v", before)
	}

	if err := s.QueueOutsideAlerts(at(8, 30)); err != nil {
		t.Fatal(err)
	}
	events[0].Start, events[0].End = at(9, 15), at(10, 15)
	if err := s.LinkRead(l.ID, events, LinkMeta{}, at(8, 31)); err != nil {
		t.Fatal(err)
	}
	after, _ := s.PendingOutsideAlerts()
	if len(after) != 1 || after[0].ID != before[0].ID || !after[0].FireAt.Equal(at(9, 5)) {
		t.Fatalf("before %d at %s, after %+v", before[0].ID, before[0].FireAt, after)
	}
	if found, err := s.OutsideAlertDelivered(before[0].ID); err != nil || !found {
		t.Fatal(found, err)
	}
}

func TestAFailingLinkIsToldOfOnceAndKeepsWhatItHad(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	l, _ := s.AddLink("Work", secretLink, now)
	if err := s.LinkRead(l.ID, []OutsideEvent{timed("a", "Review", now.Add(time.Hour), time.Hour)}, LinkMeta{}, now); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		after time.Duration
		tell  bool
	}{{time.Hour, false}, {23 * time.Hour, false}, {25 * time.Hour, true}, {26 * time.Hour, false}} {
		tell, err := s.LinkFailed(l.ID, "it answered 503", now.Add(c.after))
		if err != nil || tell != c.tell {
			t.Errorf("failure %d: tell %v, %v", i, tell, err)
		}
	}
	got, _ := s.Link(l.ID)
	if got.Problem != "it answered 503" || !got.FailingSince.Equal(now.Add(time.Hour)) || !got.FetchedAt.Equal(now) || got.Events != 1 {
		t.Errorf("failing link = %+v", got)
	}
	// Read again, it is no longer failing, and would be told of afresh.
	if err := s.LinkUnchanged(l.ID, now.Add(27*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Link(l.ID); got.Problem != "" || !got.FailingSince.IsZero() {
		t.Errorf("after being read: %+v", got)
	}
	if tell, _ := s.LinkFailed(l.ID, "it answered 503", now.Add(28*time.Hour)); tell {
		t.Error("told at the first failure after a good fetch")
	}
}

// The link is in the person's own database, as it has to be to be fetched
// with nobody signed in, and in nothing this package hands back.
func TestTheLinkIsInNothingTheStoreHandsBackButTheFetch(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	l, _ := s.AddLink("Work", secretLink, now)
	s.LinkRead(l.ID, []OutsideEvent{timed("a", "Review", now.Add(time.Hour), time.Hour)}, LinkMeta{}, now)
	s.LinkFailed(l.ID, "it could not be reached", now)
	links, _ := s.Links()
	one, _ := s.Link(l.ID)
	occs, _, _ := s.Occurrences(now, now.Add(48*time.Hour))
	evs, _ := s.SearchEvents("review", 0)
	as, _ := s.PendingOutsideAlerts()
	for name, v := range map[string]any{"Links": links, "Link": one, "Occurrences": occs, "SearchEvents": evs, "PendingOutsideAlerts": as, "source": occs[0].Event.From} {
		if text := strings.ToLower(sprint(v)); strings.Contains(text, "hunter2") || strings.Contains(text, "private-6f1c2e9a") {
			t.Errorf("%s holds the link: %s", name, text)
		}
	}
	s.Close()
	var onDisk bool
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(path)
			onDisk = onDisk || strings.Contains(string(b), "hunter2")
		}
		return nil
	})
	if !onDisk {
		t.Error("the link is not in the person's files, so nothing could fetch it after a restart")
	}
}

func sprint(v any) string { return fmt.Sprintf("%+v", v) }

// A space in a link's query is sent escaped: a server refuses a request
// that holds one.
func TestALinksQueryIsEscaped(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.org/c.ics?name=my work":     "https://example.org/c.ics?name=my%20work",
		"https://example.org/c.ics?name=my%20work&a": "https://example.org/c.ics?name=my%20work&a",
		"webcal://example.org/c.ics?q=é #part":       "https://example.org/c.ics?q=%C3%A9%20",
	} {
		link, _, err := NormalizeLink(raw)
		if err != nil || link != want {
			t.Errorf("%q → %q, %v; want %q", raw, link, err, want)
		}
	}
}
