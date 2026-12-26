// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// TestContextHasNoStore pins the containment the tool surface rests on: the
// state threaded into every tool run carries no store. Holding a person's
// store, a tool could read every conversation and every persona's memory;
// holding the box's, who is on it and their sessions. As it is, the only
// memory a tool can reach is a *bank.Set holding exactly the banks its
// conversation's persona binds, so default-deny is structural.
//
// If someone later puts a store on the Context to make a tool convenient,
// this fails and names the field, forcing the decision into the open.
func TestContextHasNoStore(t *testing.T) {
	forbidden := map[reflect.Type]string{
		reflect.TypeOf(&person.Store{}):  "person.Store: the tool surface could read past its persona's binding",
		reflect.TypeOf(person.Store{}):   "person.Store: the tool surface could read past its persona's binding",
		reflect.TypeOf(&box.Store{}):     "box.Store: the tool surface could read who is on the box and their sessions",
		reflect.TypeOf(box.Store{}):      "box.Store: the tool surface could read who is on the box and their sessions",
		reflect.TypeOf(&bank.Registry{}): "bank.Registry: the tool surface could open any bank by name",
		reflect.TypeOf(&bank.Bank{}):     "bank.Bank: memory is reached as a bound set, never one bare bank",
	}
	ctxType := reflect.TypeOf(Context{})
	for i := range ctxType.NumField() {
		f := ctxType.Field(i)
		if why, bad := forbidden[f.Type]; bad {
			t.Errorf("tools.Context field %q is a %s", f.Name, why)
		}
	}
	// A positive control, so the test cannot pass by the seam having moved
	// somewhere this loop does not look.
	banks, ok := ctxType.FieldByName("Banks")
	if !ok {
		t.Fatal("tools.Context has no Banks field; update this invariant if the memory seam moved")
	}
	if banks.Type != reflect.TypeOf(&bank.Set{}) {
		t.Errorf("tools.Context.Banks is %v, want *bank.Set", banks.Type)
	}
}

// TestReminderSeamIsNarrow pins the same containment for reminders. The
// implementation holds a person's store and the driver; what crosses into the
// tool surface is three methods, none of which reads anything but reminders.
//
// The count is asserted because this seam is one a persona reaches by itself.
// Widening it is how "a persona may set a reminder" would quietly become "a
// persona may read the store".
func TestReminderSeamIsNarrow(t *testing.T) {
	f, ok := reflect.TypeOf(Context{}).FieldByName("Reminders")
	if !ok {
		t.Fatal("tools.Context has no Reminders field; update this invariant if the reminder seam moved")
	}
	if f.Type.Kind() != reflect.Interface {
		t.Fatalf("Context.Reminders is %v, want an interface; a concrete type brings the store with it", f.Type)
	}
	if n := f.Type.NumMethod(); n != 3 {
		t.Errorf("the reminder seam has %d methods, want 3 (Set, List, Cancel)", n)
	}
}

// TestPictureSeamIsNarrow pins the same for pictures: what crosses is a
// number or a path in the conversation's container, and what comes back is whether it was shown. A method that took a
// conversation, or returned a picture, would let a tool carry one across.
func TestPictureSeamIsNarrow(t *testing.T) {
	f, ok := reflect.TypeOf(Context{}).FieldByName("Pictures")
	if !ok || f.Type.Kind() != reflect.Interface {
		t.Fatal("tools.Context has no Pictures interface; update this invariant if the picture seam moved")
	}
	want := map[string]reflect.Type{
		"Again": reflect.TypeOf((func(int) error)(nil)),
		"File":  reflect.TypeOf((func(context.Context, string) error)(nil)),
	}
	if n := f.Type.NumMethod(); n != len(want) {
		t.Errorf("the picture seam has %d methods, want %d", n, len(want))
	}
	for name, signature := range want {
		if m, ok := f.Type.MethodByName(name); !ok || m.Type != signature {
			t.Errorf("%s is %v, want %v", name, m.Type, signature)
		}
	}
}

// No tool takes a destination for memory. Write-one is the safety invariant:
// where a record lands is the binding's, never the request's, so a model
// cannot route a fact into a bank it was not bound to write even by trying.
func TestRememberTakesNoDestination(t *testing.T) {
	props := RememberTool{}.Parameters()["properties"].(map[string]any)
	for name := range props {
		switch name {
		case "title", "body", "kind":
		default:
			t.Errorf("remember offers a %q argument; anything that names where a record goes is a way across the wall", name)
		}
	}
}

func TestRegistryDefsSortedAndFiltered(t *testing.T) {
	r := NewRegistry()
	r.Register(WebFetchTool{})
	r.Register(RememberTool{})
	r.Register(RecallTool{})
	defs := r.ToolDefs()
	if len(defs) != 3 || defs[0].Function.Name != "recall" || defs[1].Function.Name != "remember" || defs[2].Function.Name != "web_fetch" {
		t.Fatalf("defs order = %v", defs)
	}
	f := r.Filter("recall")
	if len(f.ToolDefs()) != 1 || f.ToolDefs()[0].Function.Name != "recall" {
		t.Errorf("filter = %v", f.ToolDefs())
	}
}

func TestWebFetchRejectsNonHTTP(t *testing.T) {
	for _, u := range []string{"file:///etc/passwd", "gopher://example.com", "//example.com", "example.com", ""} {
		if _, err := (WebFetchTool{}).Run(context.Background(), map[string]any{"url": u}, nil); err == nil {
			t.Errorf("%q must be rejected", u)
		}
	}
}

func TestWebFetchStripsHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head><style>.x{color:red}</style><script>alert(1)</script></head>
			<body><h1>Seven Gates</h1><p>stand open</p></body></html>`))
	}))
	defer srv.Close()
	tool := WebFetchTool{client: srv.Client()}
	res, err := tool.Run(context.Background(), map[string]any{"url": srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.LLMOutput, "Seven Gates") || !strings.Contains(res.LLMOutput, "stand open") || strings.Contains(res.LLMOutput, "scripts") {
		t.Errorf("output = %q", res.LLMOutput)
	}
	if strings.Contains(res.LLMOutput, "alert") || strings.Contains(res.LLMOutput, "color:red") {
		t.Errorf("script/style leaked: %q", res.LLMOutput)
	}
}

// With no client of its own a conversation fetches through the guard, so a
// persona asked to read the box's own network is refused.
func TestWebFetchGoesThroughTheGuard(t *testing.T) {
	var reached bool
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer srv.Close()
	_, err := WebFetchTool{}.Run(context.Background(), map[string]any{"url": srv.URL}, &Context{})
	if err == nil || !strings.Contains(err.Error(), "private or reserved") {
		t.Fatalf("a loopback fetch was not refused by the guard: %v", err)
	}
	if reached {
		t.Fatal("the loopback server was reached")
	}
}

func TestFetchClient(t *testing.T) {
	own := &http.Client{}
	if got := (&Context{HTTP: own}).FetchClient(time.Second); got != own {
		t.Error("a context carrying a client did not get it")
	}
	for name, tc := range map[string]*Context{"empty": {}, "nil": nil} {
		got := tc.FetchClient(time.Second)
		if got == nil || got == own {
			t.Errorf("%s context got %v", name, got)
		}
	}
}

// order "newest" reads the latest record of a series; an order the tool does
// not know must be refused rather than quietly ranked, or a misspelt "newest"
// would bring back the very record the caller meant to skip.
func TestRecallOrder(t *testing.T) {
	reg := bank.NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })
	set, err := reg.Set([]string{"watch"}, "watch")
	if err != nil {
		t.Fatal(err)
	}
	for range 60 {
		if _, err := set.Add(bank.Record{Title: "ci: earlier", Body: "ci: all green"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := set.Add(bank.Record{Title: "ci: today", Body: "ci: one repository red since this morning"}); err != nil {
		t.Fatal(err)
	}
	tc := &Context{Banks: set}

	res, err := RecallTool{}.Run(context.Background(), map[string]any{"query": "ci:", "limit": 1.0, "order": "newest"}, tc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.LLMOutput, "ci: today") {
		t.Errorf("newest recall = %q, want the latest record", res.LLMOutput)
	}
	if _, err := (RecallTool{}).Run(context.Background(), map[string]any{"query": "ci:", "order": "latest"}, tc); err == nil {
		t.Error("an unknown order must be refused")
	}
}

// A body has no other way back to its persona, so recall gives the best match
// whole whatever its length, and says so when it shortens the ones after it.
func TestRecallReadsAWholeNote(t *testing.T) {
	reg := bank.NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })
	set, err := reg.Set([]string{"own"}, "own")
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("a step\n", 500) + "the last step"
	if len(long) > MaxMemoryBody {
		t.Fatalf("the body is %d bytes, more than remember keeps", len(long))
	}
	recall := func(args map[string]any, budget int) string {
		t.Helper()
		res, err := RecallTool{}.Run(context.Background(), args, &Context{Banks: set, ResultBudget: budget})
		if err != nil {
			t.Fatal(err)
		}
		return res.LLMOutput
	}

	if _, err := set.Add(bank.Record{Title: "Printer zero", Body: long}); err != nil {
		t.Fatal(err)
	}
	if got := recall(map[string]any{"query": "printer"}, 0); !strings.Contains(got, "the last step") || strings.Contains(got, "shortened") {
		t.Errorf("one long note did not come back whole: %q", got)
	}

	for _, n := range []string{"one", "two", "three", "four", "five"} {
		if _, err := set.Add(bank.Record{Title: "Printer " + n, Body: long}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct{ budget, whole int }{{0, 2}, {32 * 1024, 2}, {6000, 1}} {
		got := recall(map[string]any{"query": "printer"}, tt.budget)
		if n := strings.Count(got, "the last step"); n != tt.whole {
			t.Errorf("budget %d: %d notes whole, want %d", tt.budget, n, tt.whole)
		}
		if want := fmt.Sprintf("%d of these are shortened", 6-tt.whole); !strings.Contains(got, want) {
			t.Errorf("budget %d: the result does not say %q", tt.budget, want)
		}
		if tt.budget > 0 && len(got) > tt.budget {
			t.Errorf("budget %d: the result is %d bytes", tt.budget, len(got))
		}
	}
	// What the result says to do reads the note that was shortened.
	if got := recall(map[string]any{"query": "printer five", "limit": 1.0}, 0); !strings.Contains(got, "Printer five") || !strings.Contains(got, "the last step") {
		t.Errorf("a note recalled by its title = %q", got)
	}
}

// A search asked as a question still finds the memory it is about, and says
// that not every word matched.
func TestRecallFallsBackToSomeOfTheWords(t *testing.T) {
	reg := bank.NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })
	set, err := reg.Set([]string{"own"}, "own")
	if err != nil {
		t.Fatal(err)
	}
	for title, body := range map[string]string{
		"Takes tea with sugar": "Ada takes her tea with sugar.",
		"The kiln":             "It holds heat overnight.",
	} {
		if _, err := set.Add(bank.Record{Title: title, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		query, order      string
		partial, tea, any bool
	}{
		{"tea sugar", "relevance", false, true, true},
		{"how Ada takes her tea", "relevance", true, true, true},
		{"how Ada takes her tea", "newest", true, true, true},
		// The short words begin words of the kiln's, and are not searched for.
		{"is it h coffee", "relevance", false, false, false},
	} {
		res, err := RecallTool{}.Run(context.Background(), map[string]any{"query": tt.query, "order": tt.order}, &Context{Banks: set})
		if err != nil {
			t.Fatal(err)
		}
		got := res.LLMOutput
		if strings.Contains(got, "has all of those words") != tt.partial || strings.Contains(got, "tea with sugar") != tt.tea || strings.Contains(got, "Nothing in memory matches") == tt.any || strings.Contains(got, "kiln") {
			t.Errorf("recall %q, %s = %q", tt.query, tt.order, got)
		}
	}
}

// A memory is dated as the clock its persona is shown is, or one saved in
// the evening reads as tomorrow's.
func TestRecallDatesInLocalTime(t *testing.T) {
	was := time.Local
	t.Cleanup(func() { time.Local = was })
	reg := bank.NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })
	set, err := reg.Set([]string{"own"}, "own")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Add(bank.Record{Title: "Tea"}); err != nil {
		t.Fatal(err)
	}
	for _, hours := range []int{-12, 14} {
		time.Local = time.FixedZone("there", hours*3600)
		recs, err := set.Recent(1)
		if err != nil {
			t.Fatal(err)
		}
		res, err := RecallTool{}.Run(context.Background(), map[string]any{"query": "tea"}, &Context{Banks: set})
		if want := recs[0].CreatedAt.In(time.Local).Format("2006-01-02"); err != nil || !strings.Contains(res.LLMOutput, want) {
			t.Errorf("at %d hours, recall = %q, %v, want %s", hours, res.LLMOutput, err, want)
		}
	}
}

// Having no memory must read differently from having looked and found
// nothing: a model that cannot tell the two will invent continuity.
func TestMemoryToolsSayWhenThereIsNoMemory(t *testing.T) {
	for name, tc := range map[string]*Context{"nil": nil, "unbound": {}} {
		res, err := RememberTool{}.Run(context.Background(), map[string]any{"title": "x"}, tc)
		if err != nil || !strings.Contains(res.LLMOutput, "no memory") {
			t.Errorf("%s remember = %q, %v", name, res.LLMOutput, err)
		}
		res, err = RecallTool{}.Run(context.Background(), map[string]any{"query": "x"}, tc)
		if err != nil || !strings.Contains(res.LLMOutput, "no memory") {
			t.Errorf("%s recall = %q, %v", name, res.LLMOutput, err)
		}
	}
}

func TestRememberStampsItsOriginAndLandsInTheWriteBank(t *testing.T) {
	reg := bank.NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })
	set, _ := reg.Set([]string{"own", "about"}, "own")
	tc := &Context{Banks: set, Origin: "conv:abc"}
	res, err := RememberTool{}.Run(context.Background(), map[string]any{"title": "Tea", "body": "prefers oolong"}, tc)
	// It says it saved, and does not tell the model what the store is called.
	if err != nil || !strings.Contains(res.LLMOutput, "Saved") || strings.Contains(res.LLMOutput, "own") {
		t.Fatalf("remember = %q, %v", res.LLMOutput, err)
	}
	own, _ := reg.Get("own")
	recs, _ := own.Recent(5)
	if len(recs) != 1 || recs[0].OriginSession != "conv:abc" {
		t.Fatalf("own bank = %+v", recs)
	}
	about, _ := reg.Get("about")
	if n, _ := about.Count(); n != 0 {
		t.Fatalf("remember wrote %d records into a bank it only reads", n)
	}
}

// A working note is a kind, not a place: it lands in the same bank with a
// title short enough to be listed every turn, and nothing else is a kind the
// model may ask for.
func TestRememberKeepsAWorkingNoteApart(t *testing.T) {
	reg := bank.NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })
	set, _ := reg.Set([]string{"own"}, "own")
	tc := &Context{Banks: set, Origin: "conv:abc"}
	run := func(args map[string]any) (Result, error) {
		return RememberTool{}.Run(context.Background(), args, tc)
	}
	if res, err := run(map[string]any{"title": "Tea", "body": "prefers oolong"}); err != nil || !strings.Contains(res.LLMOutput, "Saved") {
		t.Fatalf("a plain remember = %q, %v", res.LLMOutput, err)
	}
	if res, err := run(map[string]any{"title": "The container has no jq", "body": "use python3 -m json.tool", "kind": "working"}); err != nil || !strings.Contains(res.LLMOutput, "Saved") {
		t.Fatalf("a working remember = %q, %v", res.LLMOutput, err)
	}
	res, err := run(map[string]any{"title": strings.Repeat("a", MaxWorkingTitle+1), "kind": "working"})
	if err != nil || !strings.Contains(res.LLMOutput, "Not saved") {
		t.Fatalf("a working title past its bound = %q, %v", res.LLMOutput, err)
	}
	// The same title is fine as a note, which is never listed.
	if res, err := run(map[string]any{"title": strings.Repeat("a", MaxWorkingTitle+1)}); err != nil || !strings.Contains(res.LLMOutput, "Saved") {
		t.Fatalf("a long plain title = %q, %v", res.LLMOutput, err)
	}
	if _, err := run(map[string]any{"title": "x", "kind": "digest"}); err == nil {
		t.Error("a kind the tool does not offer must be refused")
	}

	own, _ := reg.Get("own")
	working, total, err := own.OfKind(bank.KindWorking, 10)
	if err != nil || total != 1 || len(working) != 1 || working[0].Title != "The container has no jq" || working[0].OriginSession != "conv:abc" {
		t.Fatalf("working notes = %+v, %d, %v", working, total, err)
	}
	if n, _ := own.Count(); n != 3 {
		t.Fatalf("the bank holds %d records, want 3", n)
	}
	// Recall finds it and says which kind it is.
	out, err := RecallTool{}.Run(context.Background(), map[string]any{"query": "jq"}, tc)
	if err != nil || !strings.Contains(out.LLMOutput, "[working] The container has no jq") {
		t.Fatalf("recall = %q, %v", out.LLMOutput, err)
	}
}

// ---- remind ----

// fakeReminders stands in for the daemon's implementation, keeping what it
// was handed so a test can assert on the row rather than on the sentence the
// model reads.
type fakeReminders struct {
	set       []person.Reminder
	live      []person.Reminder
	err       error
	cancelled []int64
	gone      bool
}

func (f *fakeReminders) Set(r person.Reminder, now time.Time) (person.Reminder, error) {
	if f.err != nil {
		return person.Reminder{}, f.err
	}
	r.ID = int64(len(f.set) + 1)
	r.CreatedAt = now
	f.set = append(f.set, r)
	return r, nil
}

func (f *fakeReminders) List() ([]person.Reminder, error) { return f.live, f.err }

func (f *fakeReminders) Cancel(id int64) (bool, error) {
	f.cancelled = append(f.cancelled, id)
	return f.gone, f.err
}

func remindRun(t *testing.T, book *fakeReminders, tc *Context, args map[string]any) (Result, error) {
	t.Helper()
	tc.Reminders = book
	return RemindTool{}.Run(context.Background(), args, tc)
}

// The motivating case, end to end through the tool: the words are carried
// literally, the timing is resolved, and the fire time is the one asked for.
func TestSettingAReminderCarriesTheWordsAndTheTime(t *testing.T) {
	book := &fakeReminders{}
	now := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)
	tc := &Context{Clock: func() time.Time { return now }, Persona: "home", Conversation: "c1"}

	res, err := remindRun(t, book, tc, map[string]any{"body": "buy the tickets", "in": "2h"})
	if err != nil {
		t.Fatal(err)
	}
	if len(book.set) != 1 {
		t.Fatalf("filed %d reminders", len(book.set))
	}
	r := book.set[0]
	if r.Body != "buy the tickets" {
		t.Errorf("body %q: a reminder's words must reach the row unchanged", r.Body)
	}
	if !r.NextFire.Equal(now.Add(2 * time.Hour)) {
		t.Errorf("next fire %v, want %v", r.NextFire, now.Add(2*time.Hour))
	}
	if r.Kind != timing.KindOnce {
		t.Errorf("kind %q, want a one-shot", r.Kind)
	}
	// Provenance: where it was set decides who sees the notice.
	if r.Persona != "home" || r.Conversation != "c1" {
		t.Errorf("provenance persona=%q conversation=%q", r.Persona, r.Conversation)
	}
	if !strings.Contains(res.LLMOutput, "#1") {
		t.Errorf("reply %q does not name the reminder", res.LLMOutput)
	}
}

func TestAReminderKeepsTheZoneItWasGiven(t *testing.T) {
	book := &fakeReminders{}
	tc := &Context{Clock: func() time.Time { return time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC) }}
	if _, err := remindRun(t, book, tc, map[string]any{
		"body": "stand-up", "daily": "09:00", "tz": "America/Toronto",
	}); err != nil {
		t.Fatal(err)
	}
	r := book.set[0]
	if r.TZ != "America/Toronto" {
		t.Errorf("tz %q was dropped", r.TZ)
	}
	if h, _, _ := r.NextFire.In(r.Location()).Clock(); h != 9 {
		t.Errorf("fires at %v, want 09:00 on Toronto's clock", r.NextFire.In(r.Location()))
	}
}

func TestAReminderNamingNoTimingOrTwoIsRefused(t *testing.T) {
	book := &fakeReminders{}
	tc := &Context{Clock: time.Now}
	if _, err := remindRun(t, book, tc, map[string]any{"body": "x"}); err == nil {
		t.Error("a reminder with no timing was accepted")
	}
	if _, err := remindRun(t, book, tc, map[string]any{"body": "x", "in": "2h", "daily": "09:00"}); err == nil {
		t.Error("a reminder naming two timing forms was accepted")
	}
	if _, err := remindRun(t, book, tc, map[string]any{"body": "x", "in": "2h", "tz": "Mars/Olympus"}); err == nil {
		t.Error("an unknown zone was accepted")
	}
	if _, err := remindRun(t, book, tc, map[string]any{"in": "2h"}); err == nil {
		t.Error("a reminder with nothing to say was accepted")
	}
	if len(book.set) != 0 {
		t.Errorf("%d refused reminders were filed anyway", len(book.set))
	}
}

// A reminder is safe for a persona to set because nothing in it can instruct
// a later run. The schema is where a field that changed that would appear.
func TestAReminderCarriesNothingThatInstructs(t *testing.T) {
	props := RemindTool{}.Parameters()["properties"].(map[string]any)
	allowed := map[string]bool{"action": true, "body": true, "title": true, "in": true, "at": true,
		"daily": true, "every": true, "cron": true, "tz": true, "id": true}
	for name := range props {
		if !allowed[name] {
			t.Errorf("remind offers %q; a prompt, a command, a URL or an address would make this something that needs a passkey touch", name)
		}
	}
}

func TestListingAndCancelling(t *testing.T) {
	now := time.Now()
	book := &fakeReminders{live: []person.Reminder{{
		ID: 7, Body: "take the pills", Kind: timing.KindDaily, Spec: "07:30", NextFire: now.Add(time.Hour),
	}}, gone: true}

	res, err := remindRun(t, book, &Context{Clock: time.Now}, map[string]any{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#7", "take the pills", "daily at 07:30"} {
		if !strings.Contains(res.LLMOutput, want) {
			t.Errorf("listing %q lacks %q", res.LLMOutput, want)
		}
	}
	if _, err := remindRun(t, book, &Context{Clock: time.Now}, map[string]any{"action": "cancel", "id": float64(7)}); err != nil {
		t.Fatal(err)
	}
	if len(book.cancelled) != 1 || book.cancelled[0] != 7 {
		t.Errorf("cancelled %v, want [7]", book.cancelled)
	}
	// A model that sends the id as "#7" should not lose the cancel over it.
	if _, err := remindRun(t, book, &Context{Clock: time.Now}, map[string]any{"action": "cancel", "id": "#7"}); err != nil {
		t.Fatal(err)
	}
	if len(book.cancelled) != 2 {
		t.Errorf("a string id was not accepted: %v", book.cancelled)
	}
}

// Cancelling something that already arrived is an answer, not a failure: a
// model handed an error retries, and there is nothing to retry into.
func TestCancellingSomethingAlreadyGoneIsNotAnError(t *testing.T) {
	book := &fakeReminders{gone: false}
	res, err := remindRun(t, book, &Context{Clock: time.Now}, map[string]any{"action": "cancel", "id": float64(9)})
	if err != nil {
		t.Fatalf("a missing reminder was an error: %v", err)
	}
	if !strings.Contains(res.LLMOutput, "already arrived") {
		t.Errorf("reply %q does not explain why there is nothing to cancel", res.LLMOutput)
	}
}

func TestARemindToolWithNoSeamSaysSo(t *testing.T) {
	for name, tc := range map[string]*Context{"nil": nil, "unbound": {}} {
		res, err := RemindTool{}.Run(context.Background(), map[string]any{"body": "x", "in": "1h"}, tc)
		if err != nil || !strings.Contains(res.LLMOutput, "no reminders") {
			t.Errorf("%s: reply %q, %v", name, res.LLMOutput, err)
		}
	}
}

func TestTheDescriptionNamesTheEverydayAsks(t *testing.T) {
	d := strings.ToLower(RemindTool{}.Description())
	for _, want := range []string{"remind", "wake", "alarm", "cancel", "list"} {
		if !strings.Contains(d, want) {
			t.Errorf("the description never says %q:\n%s", want, d)
		}
	}
}

// Every timing form the parameters advertise must be one the timing code
// accepts, derived from the schema the model is shown rather than from a list
// retyped here.
func TestEveryAdvertisedTimingFormWorks(t *testing.T) {
	props, ok := RemindTool{}.Parameters()["properties"].(map[string]any)
	if !ok {
		t.Fatal("the schema has no properties")
	}
	samples := map[string]string{
		"in": "2h", "at": "2026-12-24T18:00", "daily": "07:30", "every": "90m", "cron": "0 9 * * mon-fri",
	}
	found := 0
	for form, sample := range samples {
		if _, advertised := props[form]; !advertised {
			continue
		}
		found++
		book := &fakeReminders{}
		if _, err := remindRun(t, book, &Context{Clock: time.Now}, map[string]any{"body": "x", form: sample}); err != nil {
			t.Errorf("the schema offers %q but %q is refused: %v", form, sample, err)
		}
	}
	if found != len(samples) {
		t.Errorf("the schema advertises %d of the %d timing forms; add a sample for the new one", found, len(samples))
	}
}

// ---- web search ----

func TestWebSearchFormatsResultsAndSendsOnlyTheQuery(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"results":[
			{"title":"Salmon\nof knowledge","url":"https://example.org/salmon","content":"A fish that ate nine hazelnuts."},
			{"title":"Second","url":"https://example.org/2","content":""}]}`))
	}))
	defer srv.Close()
	tool := WebSearchTool{Endpoint: srv.URL + "/", Client: srv.Client()}
	res, err := tool.Run(context.Background(), map[string]any{"query": "salmon of knowledge"}, &Context{})
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/search" || got.URL.Query().Get("q") != "salmon of knowledge" || got.URL.Query().Get("format") != "json" {
		t.Errorf("request = %s", got.URL)
	}
	for _, want := range []string{"1. Salmon of knowledge", "https://example.org/salmon", "nine hazelnuts", "2. Second"} {
		if !strings.Contains(res.LLMOutput, want) {
			t.Errorf("output lacks %q:\n%s", want, res.LLMOutput)
		}
	}
}

func TestWebSearchFailuresDoNotQuoteTheQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusForbidden)
	}))
	tool := WebSearchTool{Endpoint: srv.URL, Client: srv.Client()}
	_, err := tool.Run(context.Background(), map[string]any{"query": "private-question"}, nil)
	if err == nil || strings.Contains(err.Error(), "private-question") {
		t.Fatalf("status failure: %v", err)
	}
	srv.Close()
	_, err = tool.Run(context.Background(), map[string]any{"query": "private-question"}, nil)
	if err == nil || strings.Contains(err.Error(), "private-question") {
		t.Fatalf("transport failure: %v", err)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"query": "  "}, nil); err == nil {
		t.Fatal("an empty query was sent")
	}
}

func TestSearchClientNeedsAReadableAuthority(t *testing.T) {
	if _, err := NewSearchClient(t.TempDir() + "/missing.pem"); err == nil {
		t.Fatal("a missing ca_file was accepted")
	}
	if c, err := NewSearchClient(""); err != nil || c == nil {
		t.Fatalf("no ca_file: %v", err)
	}
}

// A record too large to remember is refused whole, and said so, rather
// than cut.
func TestRememberRefusesWhatIsTooLong(t *testing.T) {
	reg := bank.NewRegistry(t.TempDir())
	t.Cleanup(func() { reg.Close() })
	set, err := reg.Set([]string{"own"}, "own")
	if err != nil {
		t.Fatal(err)
	}
	tc := &Context{Banks: set}
	for _, args := range []map[string]any{
		{"title": strings.Repeat("t", MaxMemoryTitle+1), "body": "b"},
		{"title": "t", "body": strings.Repeat("b", MaxMemoryBody+1)},
	} {
		res, err := RememberTool{}.Run(context.Background(), args, tc)
		if err != nil || !strings.Contains(res.LLMOutput, "Not saved") {
			t.Fatalf("remember = %q, %v", res.LLMOutput, err)
		}
	}
	if n, _ := set.Count(); n != 0 {
		t.Fatalf("%d records kept", n)
	}
}

func TestSliceEndsAtAParagraphAndNeverSplitsACharacter(t *testing.T) {
	text := strings.Repeat("A paragraph of some length.\n\n", 40)
	var parts []string
	for start := 0; ; {
		part, next := slice(text, start, 300)
		if len(part) > 300 {
			t.Fatalf("a part of %d bytes for a size of 300", len(part))
		}
		parts = append(parts, part)
		if next == 0 {
			break
		}
		if !strings.HasSuffix(part, "length.") {
			t.Errorf("a part ended mid-paragraph: %q", part[len(part)-20:])
		}
		start = next
	}
	if strings.Join(parts, "") != text {
		t.Error("the parts do not add up to the page")
	}
	// With no break anywhere, a multi-byte character still stays whole.
	wide := strings.Repeat("é", 500)
	part, next := slice(wide, 0, 301)
	if !utf8.ValidString(part) || !utf8.ValidString(wide[next:]) {
		t.Error("a character was split")
	}
	if part, next := slice("short", 99, 300); part != "" || next != 0 {
		t.Error("a start past the end returned something")
	}
}

// A long page comes in parts sized to the model's window, each saying where
// the next begins, and a later part is read from the same fetch.
func TestWebFetchReturnsALongPageInParts(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><main><h1>Minutes</h1>`)
		for i := 1; i <= 200; i++ {
			fmt.Fprintf(w, `<p>Item %d was discussed at some length and carried.</p>`, i)
		}
		fmt.Fprint(w, `</main></body></html>`)
	}))
	defer srv.Close()
	tool := WebFetchTool{client: srv.Client()}
	tc := &Context{ResultBudget: 3000, Conversation: "c1", Origin: "conv:c1"}

	var all strings.Builder
	start, calls := 0, 0
	for {
		args := map[string]any{"url": srv.URL}
		if start > 0 {
			args["start"] = float64(start)
		}
		res, err := tool.Run(context.Background(), args, tc)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.LLMOutput) > tc.ResultBudget {
			t.Fatalf("a part of %d bytes for a budget of %d", len(res.LLMOutput), tc.ResultBudget)
		}
		if strings.Contains(res.LLMOutput, "fetched again") {
			t.Errorf("a part read from the cache says it was fetched again: %q", clipFor(res.LLMOutput))
		}
		all.WriteString(res.LLMOutput)
		calls++
		m := regexp.MustCompile(`and start=(\d+)`).FindStringSubmatch(res.LLMOutput)
		if m == nil {
			if !strings.Contains(res.LLMOutput, "End of the page") {
				t.Errorf("the last part does not say it is the last: %q", clipFor(res.LLMOutput))
			}
			break
		}
		// A part that has more after it warns that it will not stay.
		if !strings.Contains(res.LLMOutput, "write down") {
			t.Errorf("a part does not say to note what is needed from it: %q", clipFor(res.LLMOutput))
		}
		start, _ = strconv.Atoi(m[1])
	}
	if calls < 3 {
		t.Fatalf("%d parts for a page several times the budget", calls)
	}
	for _, want := range []string{"# Minutes", "Item 1 was", "Item 100 was", "Item 200 was"} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("%q is in no part", want)
		}
	}
	if hits != 1 {
		t.Errorf("the page was fetched %d times for its parts, want once", hits)
	}
	// Asking from the beginning reads the page afresh.
	if _, err := tool.Run(context.Background(), map[string]any{"url": srv.URL}, tc); err != nil || hits != 2 {
		t.Errorf("from the beginning: hits %d, %v", hits, err)
	}
	// Another conversation is not served what this one fetched, and a later
	// part cut from a fresh fetch says so.
	other := &Context{ResultBudget: 3000, Conversation: "c2", Origin: "conv:c2"}
	res, err := tool.Run(context.Background(), map[string]any{"url": srv.URL, "start": float64(start)}, other)
	if err != nil || hits != 3 {
		t.Errorf("another conversation: hits %d, %v", hits, err)
	}
	if !strings.HasPrefix(res.LLMOutput, refetchNote) {
		t.Errorf("a later part fetched again does not say so: %q", clipFor(res.LLMOutput))
	}
	if _, err := tool.Run(context.Background(), map[string]any{"url": srv.URL, "start": float64(9999999)}, tc); err == nil {
		t.Error("a start past the end of the page was answered")
	}
}

func clipFor(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
