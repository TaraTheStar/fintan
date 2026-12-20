// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/push/pushtest"
)

// pushBox is a box whose pushes go to a stand-in push service.
func pushBox(t *testing.T) (*Daemon, *pushtest.Service) {
	t.Helper()
	svc := pushtest.NewService(http.StatusCreated)
	t.Cleanup(svc.Close)
	d, err := New(Options{DataDir: t.TempDir(), Client: &llmtest.Fake{}, Registry: registry(), Log: quiet(), PushClient: svc.Client()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, svc
}

// subscribe gives a device a subscription at the service, for kinds.
func subscribe(t *testing.T, d *Daemon, svc *pushtest.Service, personID, device string, kinds ...string) *pushtest.Browser {
	t.Helper()
	b, err := pushtest.NewBrowser()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Box.SetPushSubscription(personID, box.PushSubscription{
		Device: device, Endpoint: svc.URL + "/" + device, P256DH: b.P256DH(), Auth: b.Auth, Kinds: kinds,
	}); err != nil {
		t.Fatal(err)
	}
	return b
}

func firstDevice(t *testing.T, d *Daemon, personID string) box.Device {
	t.Helper()
	all, err := d.Box.Devices(personID)
	if err != nil || len(all) == 0 {
		t.Fatalf("devices: %v, %v", all, err)
	}
	return all[0]
}

// A due reminder reaches a subscribed device as a pointer: its kind, and
// none of its words.
func TestADueReminderIsPushedAsAPointer(t *testing.T) {
	d, svc := pushBox(t)
	ada, h := addPerson(t, d, "Ada")
	dev := firstDevice(t, d, ada)
	browser := subscribe(t, d, svc, ada, dev.ID, PushKinds...)
	h.deliver(t.Context(), person.Reminder{ID: 1, Persona: "p1", Title: "Kiln", Body: "take the bread out of the oven"})
	d.pushes.Wait()

	got := svc.Received()
	if len(got) != 1 {
		t.Fatalf("the push service got %d messages, want 1", len(got))
	}
	if got[0].Path != "/"+dev.ID {
		t.Fatalf("sent to %q", got[0].Path)
	}
	plain, err := browser.Open(got[0].Body)
	if err != nil {
		t.Fatalf("the browser cannot open it: %v", err)
	}
	var msg map[string]any
	if err := json.Unmarshal(plain, &msg); err != nil {
		t.Fatalf("not JSON: %q", plain)
	}
	if len(msg) != 2 || msg["kind"] != "reminder" || msg["v"] != float64(1) {
		t.Fatalf("the message is %s, want the kind and a version and nothing else", plain)
	}
	for _, words := range []string{"bread", "Kiln", "p1"} {
		if strings.Contains(string(plain), words) {
			t.Fatalf("the message carries %q: %s", words, plain)
		}
	}
	if got[0].Header.Get("TTL") != "86400" || got[0].Header.Get("Urgency") != "high" {
		t.Fatalf("TTL %q, Urgency %q", got[0].Header.Get("TTL"), got[0].Header.Get("Urgency"))
	}
	// The notice is filed and shown in the page as before.
	if n, _ := h.Store.Notices(true, 10); len(n) != 1 || n[0].Body != "take the bread out of the oven" {
		t.Fatalf("notices: %+v", n)
	}
}

// Only the kinds a device chose are sent to it, and nothing to a device that
// did not subscribe.
func TestOnlyTheKindsChosenArePushed(t *testing.T) {
	d, svc := pushBox(t)
	ada, h := addPerson(t, d, "Ada")
	dev := firstDevice(t, d, ada)
	browser := subscribe(t, d, svc, ada, dev.ID, NoticeTask)
	_, grace := addPerson(t, d, "Grace")
	h.notify(person.Notice{Kind: person.NoticeReminder, Title: "r", Body: "r"})
	h.notify(person.Notice{Kind: NoticeCalendar, Title: "e", Body: "e"})
	h.notify(person.Notice{Kind: NoticeTask, Persona: "p1", Title: "t", Body: "t"})
	grace.notify(person.Notice{Kind: NoticeTask, Title: "t", Body: "t"})
	d.pushes.Wait()
	got := svc.Received()
	if len(got) != 1 {
		t.Fatalf("the push service got %d messages, want 1", len(got))
	}
	plain, _ := browser.Open(got[0].Body)
	if !strings.Contains(string(plain), `"kind":"task"`) || got[0].Header.Get("Urgency") != "normal" {
		t.Fatalf("sent %s with urgency %q", plain, got[0].Header.Get("Urgency"))
	}
}

// A device limited to some personas is sent what it would be shown: its
// personas' notices and the calendar's.
func TestANarrowedDeviceIsSentWhatItIsShown(t *testing.T) {
	d, svc := pushBox(t)
	ada, h := addPerson(t, d, "Ada")
	home, _ := h.Store.CreatePersona("Home", "")
	work, _ := h.Store.CreatePersona("Work", "")
	tok, err := d.Box.NewLink(box.LinkDevice, ada, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	phone, _, _, err := d.Box.Redeem(tok, box.Arrival{DeviceName: "phone", Credential: []byte("phone"), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Box.NarrowDevice(ada, phone.ID, []string{home.ID}); err != nil {
		t.Fatal(err)
	}
	browser := subscribe(t, d, svc, ada, phone.ID, PushKinds...)
	h.notify(person.Notice{Kind: NoticeTask, Persona: work.ID, Title: "t", Body: "t"})
	h.notify(person.Notice{Kind: NoticeTask, Persona: home.ID, Title: "t", Body: "t"})
	h.notify(person.Notice{Kind: NoticeCalendar, Title: "e", Body: "e"})
	d.pushes.Wait()
	got := svc.Received()
	if len(got) != 2 {
		t.Fatalf("the push service got %d messages, want 2", len(got))
	}
	kinds := ""
	for _, r := range got {
		plain, _ := browser.Open(r.Body)
		kinds += string(plain)
	}
	if !strings.Contains(kinds, `"task"`) || !strings.Contains(kinds, `"event"`) {
		t.Fatalf("sent %s", kinds)
	}
}

// A subscription its service says is gone is marked, and nothing more is
// sent to it. Any other refusal leaves it as it was.
func TestAGoneSubscriptionIsSentNothingMore(t *testing.T) {
	d, svc := pushBox(t)
	ada, h := addPerson(t, d, "Ada")
	dev := firstDevice(t, d, ada)
	subscribe(t, d, svc, ada, dev.ID, PushKinds...)

	svc.SetStatus(http.StatusInternalServerError)
	h.notify(person.Notice{Kind: person.NoticeReminder, Title: "r", Body: "r"})
	d.pushes.Wait()
	if sub, _, _ := d.Box.PushSubscriptionOf(dev.ID); sub.Gone {
		t.Fatal("a service that failed once cost the device its subscription")
	}

	svc.SetStatus(http.StatusGone)
	h.notify(person.Notice{Kind: person.NoticeReminder, Title: "r", Body: "r"})
	d.pushes.Wait()
	if sub, _, _ := d.Box.PushSubscriptionOf(dev.ID); !sub.Gone {
		t.Fatal("a subscription the service called gone was not marked")
	}
	svc.SetStatus(http.StatusCreated)
	h.notify(person.Notice{Kind: person.NoticeReminder, Title: "r", Body: "r"})
	d.pushes.Wait()
	if n := len(svc.Received()); n != 2 {
		t.Fatalf("the service got %d messages, want 2: none after it said gone", n)
	}
}

// The box's key is made once and kept across starts.
func TestThePushKeyOutlivesARestart(t *testing.T) {
	dir := t.TempDir()
	d, err := New(Options{DataDir: dir, Client: &llmtest.Fake{}, Registry: registry(), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	first, err := d.PushKey()
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err = New(Options{DataDir: dir, Client: &llmtest.Fake{}, Registry: registry(), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	second, _ := d.PushKey()
	if first == "" || first != second {
		t.Fatalf("the key changed across a restart: %q then %q", first, second)
	}
}
