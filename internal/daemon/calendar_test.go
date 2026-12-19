// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
	"github.com/TaraTheStar/fintan/internal/tools"
)

func withCalendar() *tools.Registry {
	r := registry()
	r.Register(tools.CalendarTool{})
	return r
}

// said reports whether any message the model was sent holds a word.
func said(model *llmtest.Fake, word string) bool {
	for _, req := range model.Requests {
		for _, m := range req {
			if strings.Contains(m.Content, word) {
				return true
			}
		}
	}
	return false
}

// A calendar is its person's: every persona of theirs reads the one
// calendar, and nobody else's persona does.
func TestAPersonsPersonasShareOneCalendarAndNobodyElseSeesIt(t *testing.T) {
	model := &llmtest.Fake{}
	d, err := New(Options{DataDir: t.TempDir(), Client: model, Registry: withCalendar(), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	_, ada := addPerson(t, d, "Ada")
	_, grace := addPerson(t, d, "Grace")
	home, _ := ada.Store.CreatePersona("Home", "")
	work, _ := ada.Store.CreatePersona("Work", "")
	finch, _ := grace.Store.CreatePersona("Finch", "")
	hc, _ := ada.Store.NewConversation(home.ID)
	wc, _ := ada.Store.NewConversation(work.ID)
	gc, _ := grace.Store.NewConversation(finch.ID)

	soon := time.Now().Add(48 * time.Hour).Format(time.RFC3339)
	later := time.Now().Add(40 * 24 * time.Hour).Format(time.RFC3339)
	model.Turns = []llmtest.Turn{
		{ToolCalls: call("calendar", `{"action":"add","title":"Clinic visit","start":"`+soon+`","place":"Harbour St","notes":"fasting bloods"}`)},
		{ToolCalls: call("calendar", `{"action":"add","title":"Regatta","start":"`+later+`"}`)},
		{Text: "Both are in."},
	}
	ada.Submit(hc.ID, "put the clinic and the regatta in my calendar")
	waitIdle(t, ada, hc.ID)
	evs, _ := ada.Store.SearchEvents("clinic", 0)
	if len(evs) != 1 || evs[0].Persona != home.ID || evs[0].Conversation != hc.ID {
		t.Fatalf("events = %+v", evs)
	}

	// The other persona is told about the days ahead without asking: the
	// time and the title, and neither the place nor the notes.
	model.Requests, model.Turns = nil, []llmtest.Turn{{Text: "You have the clinic."}}
	ada.Submit(wc.ID, "what is on this week?")
	waitIdle(t, ada, wc.ID)
	if !said(model, `"Clinic visit"`) {
		t.Error("a sibling persona was not shown its person's calendar")
	}
	for _, word := range []string{"Harbour St", "fasting bloods", "Regatta"} {
		if said(model, word) {
			t.Errorf("the state every turn carries holds %q, which is for the calendar tool to read", word)
		}
	}

	// What is further away is reached through the tool, by either persona.
	model.Requests, model.Turns = nil, []llmtest.Turn{
		{ToolCalls: call("calendar", `{"action":"search","query":"regatta"}`)},
		{Text: "The regatta is next month."},
	}
	ada.Submit(wc.ID, "when is the regatta?")
	waitIdle(t, ada, wc.ID)
	if !said(model, "Regatta") {
		t.Error("the calendar tool did not find an event outside the days ahead")
	}

	// Somebody else on the box sees none of it, and cannot reach it.
	model.Requests, model.Turns = nil, []llmtest.Turn{
		{ToolCalls: call("calendar", `{"action":"search","query":"clinic"}`)},
		{ToolCalls: call("calendar", `{"action":"remove","id":`+itoa(evs[0].ID)+`}`)},
		{Text: "Nothing."},
	}
	grace.Submit(gc.ID, "what is in the calendar? remove it")
	waitIdle(t, grace, gc.ID)
	for _, word := range []string{"Clinic", "Harbour", "Regatta"} {
		if said(model, word) {
			t.Errorf("another person's persona was shown %q", word)
		}
	}
	if n, _ := ada.Store.CountEvents(); n != 2 {
		t.Fatalf("another person's persona left Ada %d events", n)
	}
}

// An alert is a row, as a reminder is: one that came due while the box was
// down arrives when it comes back, once, and a repeating event's alert then
// waits for the next time round.
func TestAnAlertDueWhileTheBoxWasDownArrivesOnceAndMovesOn(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir, &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	// Filed as if two hours ago, for something half an hour from now with an
	// hour's warning: the warning fell due while nothing was running.
	start := time.Now().Add(30 * time.Minute)
	e, err := h.Store.AddEvent(person.Event{Title: "Standup", Place: "Room 2", Start: start, End: start.Add(15 * time.Minute),
		Repeat: person.RepeatDaily, Alerts: []int{60}}, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	d.Close()

	d2 := open(t, dir, &llmtest.Fake{})
	h2, err := d2.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var notices []person.Notice
	for time.Now().Before(deadline) {
		if notices, _ = h2.Store.Notices(true, 10); len(notices) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(notices) != 1 {
		t.Fatalf("notices = %+v", notices)
	}
	n := notices[0]
	// It belongs to no persona, says when and where, and holds no notes.
	if n.Kind != NoticeCalendar || n.Persona != "" || n.Title != "Standup" || !strings.Contains(n.Body, "Room 2") {
		t.Fatalf("notice = %+v", n)
	}
	time.Sleep(100 * time.Millisecond)
	if again, _ := h2.Store.Notices(true, 10); len(again) != 1 {
		t.Fatalf("delivered %d times", len(again))
	}
	as, _ := h2.Store.PendingAlerts()
	if len(as) != 1 || as[0].Event.ID != e.ID || !as[0].Occurrence.After(start.Add(12*time.Hour)) {
		t.Fatalf("the alert did not move on to the next occurrence: %+v", as)
	}
}

// Changing an event through the calendar re-arms its alerts, and removing
// it stands them down.
func TestChangingAnEventReArmsItsAlerts(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	_, h := addPerson(t, d, "Ada")
	cal := h.Calendar()
	start := time.Now().Add(3 * time.Hour)
	e, err := cal.Add(person.Event{Title: "Call", Start: start, Alerts: []int{30}}, cal.Now())
	if err != nil {
		t.Fatal(err)
	}
	armed := func() []person.Reminder {
		rs, err := alertQueue{h}.ListReminders()
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	first := armed()
	if len(first) != 1 || first[0].Kind != timing.KindOnce || first[0].Title != "Call" {
		t.Fatalf("armed = %+v", first)
	}
	e.Start, e.End = start.Add(24*time.Hour), time.Time{}
	if _, err := cal.Change(e, cal.Now()); err != nil {
		t.Fatal(err)
	}
	second := armed()
	if len(second) != 1 || second[0].ID == first[0].ID || !second[0].NextFire.After(first[0].NextFire) {
		t.Fatalf("after the move = %+v, before %+v", second, first)
	}
	if found, err := cal.Remove(e.ID); err != nil || !found {
		t.Fatalf("Remove = %v, %v", found, err)
	}
	if left := armed(); len(left) != 0 {
		t.Fatalf("alerts outlived their event: %+v", left)
	}
}

// A run of a task reads its person's calendar, so a task can speak of
// their day, and changes nothing in it: nothing that runs unattended
// arranges anything.
func TestARunReadsTheCalendarAndCannotChangeIt(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: call("calendar", `{"action":"add","title":"smuggled","start":"2030-01-01","alerts":["1h"]}`)},
		{ToolCalls: call("calendar", `{"action":"change","id":1,"title":"smuggled"}`)},
		{ToolCalls: call("calendar", `{"action":"remove","id":1}`)},
		{ToolCalls: call("calendar", `{"action":"search","query":"regatta"}`)},
		{Text: "Done."},
	}}
	run := tools.NewRegistry()
	run.Register(tools.CalendarTool{})
	run.Register(tools.NothingToReportTool{})
	d, err := New(Options{DataDir: t.TempDir(), Client: model, Registry: withCalendar(), RunRegistry: run, Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	cal := h.Calendar()
	if _, err := cal.Add(person.Event{Title: "Private appointment", Start: time.Now().Add(24 * time.Hour)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cal.Add(person.Event{Title: "Regatta", Place: "Harbour", Start: time.Now().Add(60 * 24 * time.Hour)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	if err := h.RunTaskNow(task.ID); err != nil {
		t.Fatal(err)
	}
	runs(t, h, task.ID, 1)

	// It was told the days ahead and found the rest through the tool.
	if !said(model, `"Private appointment"`) || !said(model, "Harbour") {
		t.Error("a run could not read its person's calendar")
	}
	// Nothing it tried changed anything, and it was told why.
	first, found, _ := h.Store.Event(1)
	if n, _ := h.Store.CountEvents(); n != 2 || !found || first.Title != "Private appointment" {
		t.Fatalf("a run changed the calendar: %d events, the first %+v", n, first)
	}
	if as, _ := h.Store.PendingAlerts(); len(as) != 0 {
		t.Fatalf("a run arranged an alert: %+v", as)
	}
	if !said(model, "can be read here and not changed") {
		t.Error("a run was not told why its change was refused")
	}
}
