// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	azstore "github.com/TaraTheStar/azoth/store"

	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/person"
)

func span(from, to time.Time) string {
	return "/api/calendar?from=" + url.QueryEscape(from.Format(time.RFC3339)) + "&to=" + url.QueryEscape(to.Format(time.RFC3339))
}

func TestAPersonKeepsTheirCalendarInThePage(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	day := time.Now().AddDate(0, 0, 3).Format("2006-01-02")

	made := ada.post("/api/calendar", map[string]any{
		"title": "Dentist", "place": "Bloor St", "notes": "Bring the form.", "allDay": false,
		"start": day + "T15:00", "end": day + "T16:00", "tz": "America/Toronto", "repeat": "weekly", "until": "", "alerts": []int{30},
	})
	if made.status != http.StatusCreated {
		t.Fatalf("add = %d %s", made.status, made.raw)
	}
	ev := made.obj("event")
	id := int64(ev["id"].(float64))
	if ev["start"] != day+"T15:00" || ev["tz"] != "America/Toronto" || ev["repeat"] != "weekly" || ev["persona"] != nil {
		t.Fatalf("event = %s", made.raw)
	}

	// A fortnight holds two of a weekly event, each placed as an instant.
	now := time.Now()
	list := ada.ok(ada.get(span(now, now.AddDate(0, 0, 14)))).list("events")
	if len(list) != 2 || list[0]["at"] == nil || list[0]["first"] != day+"T15:00" || list[1]["start"] == day+"T15:00" {
		t.Fatalf("fortnight = %v", list)
	}

	changed := ada.post("/api/calendar/"+itoa(id), map[string]any{
		"title": "Dentist, moved", "place": "", "notes": "", "allDay": true,
		"start": day, "end": day, "tz": "America/Toronto", "repeat": "", "until": "", "alerts": []int{},
	})
	if changed.status != http.StatusOK || changed.obj("event")["allDay"] != true || changed.obj("event")["start"] != day {
		t.Fatalf("change = %d %s", changed.status, changed.raw)
	}
	if found := ada.ok(ada.get("/api/calendar?q=moved")).list("events"); len(found) != 1 || found[0]["title"] != "Dentist, moved" {
		t.Fatalf("search = %v", found)
	}

	// What the calendar cannot hold is refused in words, and kept out.
	for name, body := range map[string]map[string]any{
		"no title":     {"title": " ", "start": day, "allDay": true, "alerts": []int{}},
		"no start":     {"title": "x", "start": "", "allDay": true, "alerts": []int{}},
		"ends first":   {"title": "x", "start": day + "T15:00", "end": day + "T14:00", "alerts": []int{}},
		"unknown zone": {"title": "x", "start": day, "allDay": true, "tz": "Mars/Olympus", "alerts": []int{}},
		"a prompt":     {"title": "x", "start": day, "allDay": true, "prompt": "do this"},
	} {
		if rp := ada.post("/api/calendar", body); rp.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rp.status, rp.raw)
		}
	}
	if rp := ada.get(span(now, now.AddDate(3, 0, 0))); rp.status != http.StatusBadRequest {
		t.Errorf("a span of years: %d", rp.status)
	}
	if rp := ada.get("/api/calendar"); rp.status != http.StatusBadRequest {
		t.Errorf("no span: %d", rp.status)
	}

	ada.ok(ada.del("/api/calendar/" + itoa(id)))
	if rp := ada.del("/api/calendar/" + itoa(id)); rp.status != http.StatusNotFound {
		t.Errorf("removing it twice: %d", rp.status)
	}
	if rp := ada.post("/api/calendar/"+itoa(id), map[string]any{"title": "x", "start": day, "allDay": true}); rp.status != http.StatusNotFound {
		t.Errorf("changing a removed event: %d", rp.status)
	}
	if left := ada.ok(ada.get(span(now, now.AddDate(0, 0, 14)))).list("events"); len(left) != 0 {
		t.Fatalf("after removal = %v", left)
	}
}

func TestACalendarNeedsASessionAndIsNobodyElses(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Finch")
	day := time.Now().AddDate(0, 0, 2).Format("2006-01-02")
	made := ada.ok(ada.post("/api/calendar", map[string]any{"title": "Surgery", "start": day, "allDay": true, "alerts": []int{}}))
	id := itoa(int64(made.obj("event")["id"].(float64)))

	anon := r.browser()
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/calendar?q=x"}, {"POST", "/api/calendar"}, {"POST", "/api/calendar/" + id}, {"POST", "/api/calendar/" + id + "/occurrence"}, {"GET", "/api/calendar-removed"}, {"POST", "/api/calendar-removed/" + id}, {"DELETE", "/api/calendar-removed/" + id}, {"DELETE", "/api/calendar/" + id},
	} {
		var body any
		if c.method == "POST" {
			body = map[string]string{}
		}
		if rp := anon.do(c.method, c.path, body); rp.status != http.StatusUnauthorized {
			t.Errorf("%s %s without a session: %d", c.method, c.path, rp.status)
		}
	}

	now := time.Now()
	if rp := grace.ok(grace.get(span(now, now.AddDate(0, 0, 14)))); strings.Contains(string(rp.raw), "Surgery") {
		t.Errorf("another person read the calendar: %s", rp.raw)
	}
	if rp := grace.ok(grace.get("/api/calendar?q=surgery")); strings.Contains(string(rp.raw), "Surgery") {
		t.Errorf("another person searched the calendar: %s", rp.raw)
	}
	// The same number is her own calendar's, where there is no such event.
	if rp := grace.del("/api/calendar/" + id); rp.status != http.StatusNotFound {
		t.Errorf("another person removed the event: %d", rp.status)
	}
	if rp := grace.post("/api/calendar/"+id, map[string]any{"title": "x", "start": day, "allDay": true}); rp.status != http.StatusNotFound {
		t.Errorf("another person changed the event: %d", rp.status)
	}
	if rp := grace.post("/api/calendar/"+id+"/occurrence", map[string]any{"action": "skip", "original": day}); rp.status != http.StatusNotFound {
		t.Errorf("another person left out a time of the event: %d", rp.status)
	}
	if found := ada.ok(ada.get("/api/calendar?q=surgery")).list("events"); len(found) != 1 {
		t.Fatalf("Ada's event after all that = %v", found)
	}
}

// The calendar is its person's and not a persona's, so a device narrowed to
// some personas still has it, and is shown what its alerts say.
func TestANarrowedDeviceStillHasTheCalendar(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Home")
	workP := ada.newPersona("Work", "")
	work := r.addDevice(ada, "work laptop")
	ada.ok(ada.post("/api/devices/"+work.deviceID()+"/narrow", map[string]any{"personas": []string{workP}}))

	day := time.Now().AddDate(0, 0, 2).Format("2006-01-02")
	ada.ok(ada.post("/api/calendar", map[string]any{"title": "Clinic", "start": day, "allDay": true, "alerts": []int{}}))
	now := time.Now()
	if list := work.ok(work.get(span(now, now.AddDate(0, 0, 7)))).list("events"); len(list) != 1 {
		t.Fatalf("a narrowed device's calendar = %v", list)
	}

	home, _ := r.d.Home(ada.me().obj("person")["id"].(string))
	n, err := home.Store.AddNotice(person.Notice{Kind: daemon.NoticeCalendar, Title: "Clinic", Body: "Tue 4 Aug, all day"})
	if err != nil {
		t.Fatal(err)
	}
	if list := work.ok(work.get("/api/notices?unread=1")).list("notices"); len(list) != 1 || list[0]["kind"] != daemon.NoticeCalendar {
		t.Fatalf("a narrowed device's notices = %v", list)
	}
	work.ok(work.post("/api/notices/"+itoa(n.ID)+"/read", map[string]any{}))
	if list := ada.ok(ada.get("/api/notices?unread=1")).list("notices"); len(list) != 0 {
		t.Fatalf("still unread: %v", list)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestOneTimeOfARepeatIsChangedInThePage(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	day := func(n int) string { return time.Now().AddDate(0, 0, n).Format("2006-01-02") }
	made := ada.ok(ada.post("/api/calendar", map[string]any{
		"title": "Standup", "allDay": false, "start": day(1) + "T09:00", "end": day(1) + "T09:15", "repeat": "daily", "alerts": []int{},
	}))
	path := "/api/calendar/" + itoa(int64(made.obj("event")["id"].(float64))) + "/occurrence"
	listed := func() string {
		now := time.Now()
		var out []string
		for _, e := range ada.ok(ada.get(span(now, now.AddDate(0, 0, 4)))).list("events") {
			line := e["start"].(string)
			if line[:10] > day(3) {
				// The span is measured from now and may reach a fourth day.
				continue
			}
			if e["moved"] == true {
				line += " from " + e["original"].(string)
			}
			out = append(out, line)
		}
		return strings.Join(out, " | ")
	}

	ada.ok(ada.post(path, map[string]any{"action": "skip", "original": day(2) + "T09:00"}))
	ev := ada.ok(ada.post(path, map[string]any{"action": "move", "original": day(3) + "T09:00", "start": day(3) + "T16:00", "end": day(3) + "T16:15"})).obj("event")
	if x, _ := ev["excepted"].([]any); len(x) != 2 {
		t.Fatalf("event = %v", ev)
	}
	if got, want := listed(), day(1)+"T09:00 | "+day(3)+"T16:00 from "+day(3)+"T09:00"; got != want {
		t.Fatalf("listed %s, want %s", got, want)
	}
	now := time.Now()
	if gone := ada.ok(ada.get(span(now, now.AddDate(0, 0, 4)))).list("leftOut"); len(gone) != 1 || gone[0]["original"] != day(2)+"T09:00" || gone[0]["title"] != "Standup" {
		t.Fatalf("left out = %v", gone)
	}
	for name, body := range map[string]map[string]any{
		"a time the repeat does not have": {"action": "skip", "original": day(2) + "T10:00"},
		"an unreadable time":              {"action": "skip", "original": "soon"},
		"a move to nowhere":               {"action": "move", "original": day(1) + "T09:00"},
		"an action that is not one":       {"action": "rename", "original": day(1) + "T09:00"},
	} {
		if rp := ada.post(path, body); rp.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rp.status, rp.raw)
		}
	}
	ada.ok(ada.post(path, map[string]any{"action": "restore", "original": day(2) + "T09:00"}))
	ada.ok(ada.post(path, map[string]any{"action": "restore", "original": day(3) + "T09:00"}))
	if got, want := listed(), day(1)+"T09:00 | "+day(2)+"T09:00 | "+day(3)+"T09:00"; got != want {
		t.Fatalf("listed %s after putting both back, want %s", got, want)
	}
}

func TestARemovedEventIsPutBackOrForgottenInThePageAndByNobodyElse(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Finch")
	day := time.Now().AddDate(0, 0, 2).Format("2006-01-02")
	add := func(title string) string {
		made := ada.ok(ada.post("/api/calendar", map[string]any{"title": title, "start": day, "allDay": true, "alerts": []int{}}))
		return itoa(int64(made.obj("event")["id"].(float64)))
	}
	surgery, flight := add("Surgery"), add("Flight")
	ada.ok(ada.del("/api/calendar/" + surgery))
	ada.ok(ada.del("/api/calendar/" + flight))

	kept := ada.ok(ada.get("/api/calendar-removed"))
	if list := kept.list("events"); len(list) != 2 || list[0]["removedAt"] == nil || list[0]["keptUntil"] == nil {
		t.Fatalf("kept = %s", kept.raw)
	}
	if found := ada.ok(ada.get("/api/calendar?q=surgery")).list("events"); len(found) != 0 {
		t.Errorf("a removed event is still found: %v", found)
	}

	// Another person sees none of it and can neither restore nor delete it.
	if rp := grace.ok(grace.get("/api/calendar-removed")); strings.Contains(string(rp.raw), "Surgery") {
		t.Errorf("another person read what was removed: %s", rp.raw)
	}
	if rp := grace.post("/api/calendar-removed/"+surgery, map[string]any{}); rp.status != http.StatusNotFound {
		t.Errorf("another person put the event back: %d", rp.status)
	}
	if rp := grace.del("/api/calendar-removed/" + surgery); rp.status != http.StatusNotFound {
		t.Errorf("another person deleted the event for good: %d", rp.status)
	}

	back := ada.ok(ada.post("/api/calendar-removed/"+surgery, map[string]any{}))
	if back.obj("event")["title"] != "Surgery" {
		t.Fatalf("put back = %s", back.raw)
	}
	if found := ada.ok(ada.get("/api/calendar?q=surgery")).list("events"); len(found) != 1 {
		t.Errorf("after putting it back: %v", found)
	}
	ada.ok(ada.del("/api/calendar-removed/" + flight))
	if rp := ada.post("/api/calendar-removed/"+flight, map[string]any{}); rp.status != http.StatusNotFound {
		t.Errorf("put back after being deleted for good: %d", rp.status)
	}
	// An event that is in the calendar is not deleted through this door.
	if rp := ada.del("/api/calendar-removed/" + surgery); rp.status != http.StatusNotFound {
		t.Errorf("an event in the calendar was deleted as a removed one: %d", rp.status)
	}
	if list := ada.ok(ada.get("/api/calendar-removed")).list("events"); len(list) != 0 {
		t.Errorf("kept at the end = %v", list)
	}
}

// What the store refuses reaches the page in its own words. Anything else
// that goes wrong in it is logged and not shown, and a row that is not there
// is not found.
func TestTheStoreRefusesInWordsAndFailsInTheLog(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	day := time.Now().AddDate(0, 0, 3).Format("2006-01-02")

	for name, c := range map[string]struct {
		got  reply
		want string
	}{
		"an event": {ada.post("/api/calendar", map[string]any{"title": " ", "start": day, "allDay": true, "alerts": []int{}}),
			"an event needs a title"},
		"a link": {ada.post("/api/touch/begin", map[string]any{"action": "calendar.link", "params": map[string]string{"label": "Work", "url": "ftp://example.org/cal"}}),
			"only an https link is fetched"},
		"a task": {ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": daily(wren, " ")}),
			"a task needs a prompt"},
		"a task's schedule": {ada.post("/api/touch/begin", map[string]any{"action": "task.create", "params": map[string]any{"persona": wren, "name": "x", "prompt": "y", "daily": "25:00"}}),
			"25:00"},
	} {
		if c.got.status != http.StatusBadRequest || !strings.Contains(c.got.str("error"), c.want) {
			t.Errorf("%s: %d %s, want 400 saying %q", name, c.got.status, c.got.raw, c.want)
		}
	}
	if rp := ada.post("/api/calendar-links/12345/alerts", map[string]any{"alerts": []int{10}}); rp.status != http.StatusNotFound {
		t.Errorf("alerts for a calendar that is not there: %d %s", rp.status, rp.raw)
	}
	if rp := ada.post("/api/calendar-removed/12345", map[string]any{}); rp.status != http.StatusNotFound {
		t.Errorf("putting back an event that is not there: %d %s", rp.status, rp.raw)
	}

	// The store breaks under the page: its events table is gone.
	home, err := r.d.Home(ada.me().obj("person")["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	db, err := azstore.Open(filepath.Join(home.Store.Dir(), "person.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE events RENAME TO events_gone`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	rp := ada.post("/api/calendar", map[string]any{"title": "Dentist", "start": day, "allDay": true, "alerts": []int{}})
	if rp.status != http.StatusInternalServerError || strings.Contains(string(rp.raw), "events") {
		t.Errorf("a broken store: %d %s, want 500 saying nothing of it", rp.status, rp.raw)
	}
	if !strings.Contains(r.logs.String(), "no such table: events") {
		t.Error("the store's failure was not logged")
	}
}
