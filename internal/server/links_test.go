// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/person"
)

// The address is this box's own, which the guard refuses, so the link is
// kept and never fetched: enough to see what is done with a link that is
// a secret.
const linkSecret = "https://127.0.0.1:9/private-51c0ffee/basic.ics?key=hunter2"

func TestAnOutsideCalendarIsAddedWithATouchAndItsLinkIsNeverSentBack(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Finch")

	// The approval says where the box will fetch from, and shows the link
	// this once, word for word.
	begin := ada.post("/api/touch/begin", map[string]any{"action": "calendar.link", "params": map[string]string{"label": "Work", "url": strings.Replace(linkSecret, "https", "webcal", 1)}})
	if begin.status != 200 || !strings.Contains(begin.str("summary"), `"Work" from 127.0.0.1`) || !strings.Contains(begin.str("summary"), "every hour") || begin.str("detail") != linkSecret {
		t.Fatalf("approval = %d %s", begin.status, begin.raw)
	}
	added := ada.ok(ada.post("/api/touch/finish", ada.assertion(begin)))
	link := added.obj("link")
	if link["label"] != "Work" || link["host"] != "127.0.0.1" || !strings.Contains(link["problem"].(string), "private network") {
		t.Fatalf("added = %s", added.raw)
	}
	id := itoa(int64(link["id"].(float64)))

	// Nothing the page is sent afterwards holds it, and neither does the log.
	answers := string(added.raw)
	for _, path := range []string{"/api/calendar-links", "/api/me", "/api/notices", "/api/calendar?q=work"} {
		answers += string(ada.ok(ada.get(path)).raw)
	}
	answers += string(ada.ok(ada.post("/api/calendar-links/"+id+"/fetch", map[string]any{})).raw)
	answers += string(ada.ok(ada.post("/api/calendar-links/"+id+"/alerts", map[string]any{"alerts": []int{10}})).raw)
	for name, text := range map[string]string{"an answer": answers, "the log": r.logs.String()} {
		if strings.Contains(text, "hunter2") || strings.Contains(text, "private-51c0ffee") {
			t.Errorf("%s holds the link", name)
		}
	}
	if links := ada.ok(ada.get("/api/calendar-links")).list("links"); len(links) != 1 || links[0]["alerts"].([]any)[0] != float64(10) {
		t.Errorf("links = %v", links)
	}

	// What cannot be a link is refused before any passkey, without being
	// quoted back.
	for name, url := range map[string]string{"plain http": "http://calendar.example.org/a.ics", "a file": "file:///etc/passwd", "nothing": ""} {
		rp := ada.post("/api/touch/begin", map[string]any{"action": "calendar.link", "params": map[string]string{"label": "X", "url": url}})
		if rp.status != http.StatusBadRequest || strings.Contains(string(rp.raw), "passwd") {
			t.Errorf("%s: %d %s", name, rp.status, rp.raw)
		}
	}
	if rp := ada.touch("calendar.link", map[string]string{"label": "Work", "url": linkSecret}); rp.status != http.StatusBadRequest {
		t.Errorf("a second calendar with the same name: %d", rp.status)
	}

	// It is its person's: nobody else lists it, fetches it or removes it,
	// and nothing is done without a session.
	if links := grace.ok(grace.get("/api/calendar-links")).list("links"); len(links) != 0 {
		t.Errorf("another person lists it: %v", links)
	}
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/calendar-links/" + id + "/fetch"}, {"POST", "/api/calendar-links/" + id + "/alerts"}, {"DELETE", "/api/calendar-links/" + id},
	} {
		var body any
		if c.method == "POST" {
			body = map[string]any{}
		}
		if rp := grace.do(c.method, c.path, body); rp.status != http.StatusNotFound {
			t.Errorf("another person: %s %s = %d", c.method, c.path, rp.status)
		}
		if rp := r.browser().do(c.method, c.path, body); rp.status != http.StatusUnauthorized {
			t.Errorf("no session: %s %s = %d", c.method, c.path, rp.status)
		}
	}
	if rp := r.browser().get("/api/calendar-links"); rp.status != http.StatusUnauthorized {
		t.Errorf("no session lists links: %d", rp.status)
	}

	// Removing takes the session alone, and then the link is in none of the
	// box's files.
	ada.ok(ada.del("/api/calendar-links/" + id))
	if links := ada.ok(ada.get("/api/calendar-links")).list("links"); len(links) != 0 {
		t.Errorf("after removing: %v", links)
	}
	r.d.Close()
	filepath.Walk(r.dataDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if b, _ := os.ReadFile(path); strings.Contains(string(b), "hunter2") {
				t.Errorf("%s still holds the link after it was removed", filepath.Base(path))
			}
		}
		return nil
	})
}

// A device limited to some personas may be lost, and an outside calendar
// is shown to every persona.
func TestANarrowedDeviceBringsInNoOutsideCalendar(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Home")
	workP := ada.newPersona("Work", "")
	work := r.addDevice(ada, "work laptop")
	ada.ok(ada.post("/api/devices/"+work.deviceID()+"/narrow", map[string]any{"personas": []string{workP}}))
	if rp := work.touch("calendar.link", map[string]string{"label": "Work", "url": linkSecret}); rp.status != http.StatusForbidden {
		t.Errorf("a narrowed device added a link: %d %s", rp.status, rp.raw)
	}
	if links := ada.ok(ada.get("/api/calendar-links")).list("links"); len(links) != 0 {
		t.Errorf("links = %v", links)
	}
}

func TestAnOutsideEventIsShownInThePageAndOnlyItsAlertsAreSetThere(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	link := ada.ok(ada.touch("calendar.link", map[string]string{"label": "Work", "url": linkSecret})).obj("link")
	// The guard keeps the rig from fetching, so what a fetch would have
	// read is put where a fetch puts it.
	home, err := r.d.Home(ada.me().obj("person")["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(26 * time.Hour).Truncate(time.Minute)
	if err := home.Store.LinkRead(int64(link["id"].(float64)), []person.OutsideEvent{
		{UID: "r", Original: start, Title: "Budget review", Place: "Room 2", Start: start, End: start.Add(time.Hour), Busy: true},
	}, person.LinkMeta{}, time.Now()); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	list := ada.ok(ada.get(span(now, now.AddDate(0, 0, 3)))).list("events")
	if len(list) != 1 || list[0]["title"] != "Budget review" {
		t.Fatalf("events = %v", list)
	}
	from, _ := list[0]["from"].(map[string]any)
	if from == nil || from["label"] != "Work" || from["busy"] != true || from["ownAlerts"] != false {
		t.Fatalf("where it came from = %v", list[0])
	}
	id := itoa(int64(list[0]["id"].(float64)))

	// Every door that changes an event is shut to it.
	day := start.Format("2006-01-02")
	for name, rp := range map[string]reply{
		"changing it":    ada.post("/api/calendar/"+id, map[string]any{"title": "Mine", "start": day + "T10:00", "end": day + "T11:00", "alerts": []int{}}),
		"removing it":    ada.del("/api/calendar/" + id),
		"leaving it out": ada.post("/api/calendar/"+id+"/occurrence", map[string]any{"action": "skip", "original": day + "T10:00"}),
	} {
		if rp.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rp.status, rp.raw)
		}
	}
	if removed := ada.ok(ada.get("/api/calendar-removed")).list("events"); len(removed) != 0 {
		t.Errorf("an outside event was removed: %v", removed)
	}

	set := ada.ok(ada.post("/api/calendar/"+id+"/alerts", map[string]any{"alerts": []int{30}})).obj("event")
	if set["alerts"].([]any)[0] != float64(30) || set["from"].(map[string]any)["ownAlerts"] != true || set["title"] != "Budget review" {
		t.Errorf("alerts set = %v", set)
	}
	back := ada.ok(ada.post("/api/calendar/"+id+"/alerts", map[string]any{"link": true})).obj("event")
	if len(back["alerts"].([]any)) != 0 || back["from"].(map[string]any)["ownAlerts"] != false {
		t.Errorf("back on the link's = %v", back)
	}
	// One of a person's own events is not changed through this door.
	own := ada.ok(ada.post("/api/calendar", map[string]any{"title": "Dentist", "start": day, "allDay": true, "alerts": []int{}})).obj("event")
	if rp := ada.post("/api/calendar/"+itoa(int64(own["id"].(float64)))+"/alerts", map[string]any{"alerts": []int{5}}); rp.status != http.StatusBadRequest {
		t.Errorf("an own event's alerts were set as an outside event's: %d", rp.status)
	}
}

// Whatever would refuse a link is said before its person is asked for a
// touch, and not after they gave one.
func TestALinkThatWouldBeRefusedIsRefusedBeforeTheTouch(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	ada.ok(ada.touch("calendar.link", map[string]string{"label": "Work", "url": linkSecret}))
	for name, label := range map[string]string{"taken": "  Work ", "empty": " "} {
		rp := ada.post("/api/touch/begin", map[string]any{"action": "calendar.link", "params": map[string]string{"label": label, "url": linkSecret + "2"}})
		if rp.status != http.StatusBadRequest {
			t.Errorf("%s: an approval was offered: %d %s", name, rp.status, rp.raw)
		}
	}
}
