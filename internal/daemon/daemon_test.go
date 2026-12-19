// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func registry() *tools.Registry {
	r := tools.NewRegistry()
	r.Register(tools.RememberTool{})
	r.Register(tools.RecallTool{})
	r.Register(tools.RemindTool{})
	return r
}

func open(t *testing.T, dir string, client llm.ChatClient) *Daemon {
	t.Helper()
	d, err := New(Options{DataDir: dir, Client: client, Registry: registry(), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// addPerson puts a person on the box the way joining does.
func addPerson(t *testing.T, d *Daemon, name string) (string, *Home) {
	t.Helper()
	kind := box.LinkInvite
	if n, _ := d.Box.CountPeople(); n == 0 {
		kind = box.LinkSetup
	}
	tok, err := d.Box.NewLink(kind, "", name, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, p, _, err := d.Box.Redeem(tok, box.Arrival{PersonName: name, DeviceName: "d", Credential: []byte(name), PublicKey: []byte("k")})
	if err != nil {
		t.Fatal(err)
	}
	h, err := d.Home(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p.ID, h
}

func waitIdle(t *testing.T, h *Home, conv string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for h.Busy(conv) {
		if time.Now().After(deadline) {
			t.Fatal("turn never finished")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func call(name, args string) []llm.ToolCall {
	return []llm.ToolCall{llmtest.Call("c-"+name, name, args)}
}

func TestAHomeIsOnlyOpenedForAPersonOnTheBox(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	for _, id := range []string{"", "nobody", "../../etc", "0123456789abcdef", strings.Repeat("a", 65)} {
		if _, err := d.Home(id); err == nil {
			t.Errorf("Home(%q) opened", id)
		}
	}
	for _, id := range []string{"..", "a/b", "ABCDEF", "abc.def", "abc\x00"} {
		if _, err := d.personDir(id); err == nil {
			t.Errorf("personDir(%q) accepted", id)
		}
	}
}

func TestSystemPromptPutsTheCharacterAfterTheConduct(t *testing.T) {
	got := SystemPrompt("Ada", person.Persona{Name: "Wren", Character: "You answer in rhyme."})
	conduct := strings.Index(got, "## Character")
	if conduct < 0 || !strings.Contains(got[conduct:], "Your name is Wren. Your person is Ada.") || !strings.HasSuffix(strings.TrimSpace(got), "You answer in rhyme.") {
		t.Fatalf("prompt = %q", got)
	}
	if strings.Contains(got[:conduct], "rhyme") {
		t.Fatal("the character came before the conduct")
	}
}

// A persona files, lists and cancels its own reminders. A sibling persona
// of the same person sees none of them, through the tool the model holds.
func TestAPersonasRemindersAreNotItsSiblings(t *testing.T) {
	model := &llmtest.Fake{}
	d := open(t, t.TempDir(), model)
	_, h := addPerson(t, d, "Ada")
	home, _ := h.Store.CreatePersona("Home", "")
	work, _ := h.Store.CreatePersona("Work", "")
	hc, _ := h.Store.NewConversation(home.ID)
	wc, _ := h.Store.NewConversation(work.ID)

	model.Turns = []llmtest.Turn{
		{ToolCalls: call("remind", `{"action":"set","body":"clinic at nine","in":"2h"}`)},
		{Text: "set"},
	}
	h.Submit(hc.ID, "remind me about the clinic")
	waitIdle(t, h, hc.ID)
	all, _ := h.Store.ListReminders()
	if len(all) != 1 || all[0].Persona != home.ID || all[0].Conversation != hc.ID {
		t.Fatalf("reminders = %+v", all)
	}

	model.Turns = []llmtest.Turn{
		{ToolCalls: call("remind", `{"action":"list"}`)},
		{ToolCalls: call("remind", `{"action":"cancel","id":`+itoa(all[0].ID)+`}`)},
		{Text: "done"},
	}
	model.Requests = nil
	h.Submit(wc.ID, "what reminders are there? cancel them")
	waitIdle(t, h, wc.ID)
	for _, req := range model.Requests {
		for _, m := range req {
			if strings.Contains(m.Content, "clinic") {
				t.Fatalf("the work persona was shown the home persona's reminder: %q", m.Content)
			}
		}
	}
	if left, _ := h.Store.ListReminders(); len(left) != 1 {
		t.Fatal("a sibling persona cancelled a reminder")
	}

	// The seam stamps the persona itself, whatever the caller put there.
	seam := personaReminders{home: h, persona: work.ID}
	r, err := seam.Set(person.Reminder{Persona: home.ID, Conversation: wc.ID, Body: "x", Title: "t", Kind: "once", NextFire: time.Now().Add(time.Hour)}, time.Now())
	if err != nil || r.Persona != work.ID {
		t.Fatalf("Set = %+v, %v", r, err)
	}
}

// What a persona learns while working is listed to it in every later
// conversation of its own, and never to a sibling persona.
func TestAWorkingNoteIsListedInLaterConversationsOfItsPersonaOnly(t *testing.T) {
	model := &llmtest.Fake{}
	d := open(t, t.TempDir(), model)
	_, h := addPerson(t, d, "Ada")
	home, _ := h.Store.CreatePersona("Home", "")
	work, _ := h.Store.CreatePersona("Work", "")
	first, _ := h.Store.NewConversation(home.ID)

	model.Turns = []llmtest.Turn{
		{ToolCalls: call("remember", `{"kind":"working","title":"The timetable site only answers on its mobile address","body":"m.timetable.example"}`)},
		{Text: "noted"},
	}
	h.Submit(first.ID, "look up the train")
	waitIdle(t, h, first.ID)

	shown := func(persona string) (title, body bool) {
		t.Helper()
		c, _ := h.Store.NewConversation(persona)
		model.Turns = []llmtest.Turn{{Text: "hello"}}
		model.Requests = nil
		h.Submit(c.ID, "hello")
		waitIdle(t, h, c.ID)
		for _, req := range model.Requests {
			for _, m := range req {
				title = title || strings.Contains(m.Content, `"The timetable site only answers on its mobile address"`)
				body = body || strings.Contains(m.Content, "m.timetable.example")
			}
		}
		return title, body
	}
	if title, body := shown(home.ID); !title || body {
		t.Fatalf("a later conversation of the same persona: title shown %v, body shown %v; want the title alone", title, body)
	}
	if title, _ := shown(work.ID); title {
		t.Fatal("a sibling persona was shown the working note")
	}
}

func itoa(n int64) string {
	b := []byte{}
	if n == 0 {
		return "0"
	}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// A reminder is a row, not a timer: one that came due while the box was
// down is delivered when it comes back, once.
func TestAReminderDueWhileTheBoxWasDownIsDeliveredOnStart(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir, &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	c, _ := h.Store.NewConversation(p.ID)
	if _, err := h.Store.SetReminder(person.Reminder{Persona: p.ID, Conversation: c.ID, Title: "t", Body: "feed the cat", Kind: "once", NextFire: time.Now().Add(150 * time.Millisecond)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Not reconciled: the running box never armed it, as if it had been set
	// a moment before the box stopped.
	d.Close()
	time.Sleep(200 * time.Millisecond)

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
	if len(notices) != 1 || notices[0].Body != "feed the cat" || notices[0].Persona != p.ID {
		t.Fatalf("notices = %+v", notices)
	}
	time.Sleep(100 * time.Millisecond)
	if again, _ := h2.Store.Notices(true, 10); len(again) != 1 {
		t.Fatalf("delivered %d times", len(again))
	}
	if left, _ := h2.Store.ListReminders(); len(left) != 0 {
		t.Fatal("a delivered one-off is still pending")
	}
}

// slow is a model that takes a moment, and counts how many calls overlap.
type slow struct {
	mu      sync.Mutex
	now     int32
	peak    int32
	started chan struct{}
	gate    chan struct{}
}

func (s *slow) Chat(ctx context.Context, _ llm.ChatRequest) (<-chan llm.Event, error) {
	n := atomic.AddInt32(&s.now, 1)
	s.mu.Lock()
	if n > s.peak {
		s.peak = n
	}
	s.mu.Unlock()
	ch := make(chan llm.Event, 2)
	go func() {
		defer close(ch)
		s.started <- struct{}{}
		select {
		case <-s.gate:
		case <-ctx.Done():
		}
		atomic.AddInt32(&s.now, -1)
		ch <- llm.Event{Type: llm.EventTextDelta, Text: "ok"}
		ch <- llm.Event{Type: llm.EventDone, FinishReason: "stop"}
	}()
	return ch, nil
}

// One model call runs at a time across the household, and the one who has
// to wait is told so, without being told who they are waiting for.
func TestOneModelCallAtATimeAcrossPeople(t *testing.T) {
	model := &slow{started: make(chan struct{}, 8), gate: make(chan struct{})}
	d := open(t, t.TempDir(), model)
	_, ada := addPerson(t, d, "Ada")
	_, grace := addPerson(t, d, "Grace")
	ap, _ := ada.Store.CreatePersona("Wren", "")
	gp, _ := grace.Store.CreatePersona("Finch", "")
	ac, _ := ada.Store.NewConversation(ap.ID)
	gc, _ := grace.Store.NewConversation(gp.ID)
	events, cancel := grace.Bus.Subscribe(0)
	defer cancel()

	ada.Submit(ac.ID, "a long question")
	<-model.started
	grace.Submit(gc.ID, "a short one")

	deadline := time.After(5 * time.Second)
	for waiting := false; !waiting; {
		select {
		case ev := <-events:
			if ev.Kind == KindWaiting {
				waiting = true
				if ev.Conversation != gc.ID || strings.Contains(string(ev.Data), "Ada") || strings.Contains(string(ev.Data), ac.ID) {
					t.Fatalf("waiting event = %+v %s", ev, ev.Data)
				}
			}
		case <-deadline:
			t.Fatal("the second person was never told they are waiting")
		}
	}
	select {
	case <-model.started:
		t.Fatal("a second model call started while the first was running")
	case <-time.After(100 * time.Millisecond):
	}
	close(model.gate)
	waitIdle(t, ada, ac.ID)
	waitIdle(t, grace, gc.ID)
	if model.peak != 1 {
		t.Fatalf("%d model calls overlapped", model.peak)
	}
	// Each answer landed in its own person's store and nowhere else.
	am, _, _ := ada.Store.Transcript(ac.ID, 0, 10)
	gm, _, _ := grace.Store.Transcript(gc.ID, 0, 10)
	if len(am) != 2 || len(gm) != 2 || am[0].Content != "a long question" || gm[0].Content != "a short one" {
		t.Fatalf("transcripts: %+v / %+v", am, gm)
	}
}

func TestASecondSubmitToABusyConversationIsRefused(t *testing.T) {
	model := &slow{started: make(chan struct{}, 8), gate: make(chan struct{})}
	d := open(t, t.TempDir(), model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	c, _ := h.Store.NewConversation(p.ID)
	if err := h.Submit(c.ID, "one"); err != nil {
		t.Fatal(err)
	}
	<-model.started
	if err := h.Submit(c.ID, "two"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second turn on a busy conversation: %v", err)
	}
	if err := h.Delete(c.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("delete of a busy conversation: %v", err)
	}
	close(model.gate)
	waitIdle(t, h, c.ID)
	if err := h.Submit(c.ID, "three"); err != nil {
		t.Fatalf("the conversation stayed busy: %v", err)
	}
	waitIdle(t, h, c.ID)
}

// One person cannot fill the household's queue: only a few of their
// conversations answer at once, and somebody else's still gets in.
func TestAPersonHasAFewTurnsAtOnce(t *testing.T) {
	model := &slow{started: make(chan struct{}, 16), gate: make(chan struct{})}
	d := open(t, t.TempDir(), model)
	_, ada := addPerson(t, d, "Ada")
	_, grace := addPerson(t, d, "Grace")
	ap, _ := ada.Store.CreatePersona("Wren", "")
	gp, _ := grace.Store.CreatePersona("Finch", "")
	var convs []string
	for i := 0; i < MaxTurnsPerPerson+1; i++ {
		c, _ := ada.Store.NewConversation(ap.ID)
		convs = append(convs, c.ID)
	}
	for _, c := range convs[:MaxTurnsPerPerson] {
		if err := ada.Submit(c, "hello"); err != nil {
			t.Fatal(err)
		}
	}
	if err := ada.Submit(convs[MaxTurnsPerPerson], "hello"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("one turn too many: %v", err)
	}
	gc, _ := grace.Store.NewConversation(gp.ID)
	if err := grace.Submit(gc.ID, "hello"); err != nil {
		t.Fatalf("another person was shut out: %v", err)
	}
	close(model.gate)
	for _, c := range convs[:MaxTurnsPerPerson] {
		waitIdle(t, ada, c)
	}
	waitIdle(t, grace, gc.ID)
	if err := ada.Submit(convs[MaxTurnsPerPerson], "hello"); err != nil {
		t.Fatalf("still refused after the others finished: %v", err)
	}
	waitIdle(t, ada, convs[MaxTurnsPerPerson])
}

// Stopping a conversation abandons the model call in flight instead of
// waiting for it.
func TestStopAbandonsTheModelCall(t *testing.T) {
	model := &slow{started: make(chan struct{}, 8), gate: make(chan struct{})}
	d := open(t, t.TempDir(), model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	c, _ := h.Store.NewConversation(p.ID)
	h.Submit(c.ID, "one")
	<-model.started
	if err := h.Store.EndConversation(c.ID); err != nil {
		t.Fatal(err)
	}
	h.Stop(c.ID)
	waitIdle(t, h, c.ID) // the gate is never opened
	msgs, _, _ := h.Store.Transcript(c.ID, 0, 10)
	if len(msgs) != 1 || msgs[0].Role != "user" {
		t.Fatalf("an abandoned turn wrote to an ended conversation: %+v", msgs)
	}
}

// Closing the box stops a turn in flight rather than waiting for the model.
func TestCloseStopsATurnInFlight(t *testing.T) {
	model := &slow{started: make(chan struct{}, 8), gate: make(chan struct{})}
	d := open(t, t.TempDir(), model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	c, _ := h.Store.NewConversation(p.ID)
	h.Submit(c.ID, "one")
	<-model.started
	done := make(chan struct{})
	go func() { d.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited on the model")
	}
	if err := h.Submit(c.ID, "two"); !errors.Is(err, ErrShutdown) {
		t.Fatalf("a turn started on a closed box: %v", err)
	}
}
