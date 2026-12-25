// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
	"github.com/TaraTheStar/fintan/internal/tools"
)

func openWithTasks(t *testing.T, client llm.ChatClient) *Daemon {
	t.Helper()
	return openWithTasksIn(t, t.TempDir(), client)
}

func openWithTasksIn(t *testing.T, dir string, client llm.ChatClient) *Daemon {
	t.Helper()
	chat := registry()
	chat.Register(tools.ProposeTaskTool{})
	chat.Register(tools.ReadTasksTool{})
	run := tools.NewRegistry()
	run.Register(tools.RememberTool{})
	run.Register(tools.RecallTool{})
	run.Register(tools.NothingToReportTool{})
	d, err := New(Options{DataDir: dir, Client: client, Registry: chat, RunRegistry: run, Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func addTask(t *testing.T, h *Home, persona string, when timing.Spec) person.Task {
	t.Helper()
	planned, err := h.Store.PlanTask(person.TaskDraft{Persona: persona, Name: "Releases", Prompt: "Check the release page.", When: when}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.Store.CreateTask(planned)
	if err != nil {
		t.Fatal(err)
	}
	h.TasksChanged()
	return task
}

// runs waits until a task has n finished runs and returns them, newest first.
func runs(t *testing.T, h *Home, task int64, n int) []person.Conversation {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		all, err := h.Store.Conversations()
		if err != nil {
			t.Fatal(err)
		}
		var out []person.Conversation
		for _, c := range all {
			if c.Task == task && c.Ended() {
				out = append(out, c)
			}
		}
		if len(out) >= n {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d finished runs, want %d", len(out), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func taskNotices(t *testing.T, h *Home) []person.Notice {
	t.Helper()
	all, err := h.Store.Notices(false, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []person.Notice
	for _, n := range all {
		if n.Kind == NoticeTask {
			out = append(out, n)
		}
	}
	return out
}

// settled waits for the bookkeeping that follows a run's conversation being
// ended: the notice and the task's record.
func settled(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestARunIsAConversationOfItsOwnThatEndsWithANotice(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{
		// It tries to arrange something for later, which a run cannot do, and
		// then remembers, which it can.
		{ToolCalls: call("remind", `{"body":"smuggled","in":"1h"}`)},
		{ToolCalls: call("remember", `{"title":"Version 2 was the newest on Tuesday"}`)},
		{Text: "Version 2 is out."},
	}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	if err := h.RunTaskNow(task.ID); err != nil {
		t.Fatal(err)
	}
	run := runs(t, h, task.ID, 1)[0]
	if run.Persona != p.ID || run.Title != "Releases" {
		t.Errorf("run = %+v", run)
	}
	settled(t, func() bool { return len(taskNotices(t, h)) == 1 }, "no notice for a run that had something to say")
	n := taskNotices(t, h)[0]
	if n.Conversation != run.ID || n.Title != "Releases" || strings.Contains(n.Body, "Version 2") {
		t.Errorf("the notice should point at the run and carry none of what it found: %+v", n)
	}
	// The prompt arrived as the run's message, under the note that nobody is
	// there.
	first := model.Requests[0]
	if !strings.Contains(first[0].Content, "This is a run of a task") {
		t.Error("the persona was not told this is a run")
	}
	if last := first[len(first)-2]; last.Role != "user" || last.Content != "Check the release page." {
		t.Errorf("the run's message = %+v", last)
	}
	// Nothing was arranged from inside the run, and what it remembered is
	// stamped with the run.
	if rs, _ := h.Store.ListReminders(); len(rs) != 0 {
		t.Errorf("a run set a reminder: %+v", rs)
	}
	mem, _ := h.Store.PersonaMemory(p.ID)
	if recs, _ := mem.Recent(10); len(recs) != 1 || recs[0].OriginSession != person.Origin(run.ID) {
		t.Errorf("memory after the run = %+v", recs)
	}
	// A run is finished: nothing more can be said in it.
	if err := h.Submit(run.ID, "and?"); err == nil {
		waitIdle(t, h, run.ID)
		if msgs, _ := h.Store.Messages(run.ID); msgs[len(msgs)-1].Content == "and?" {
			t.Error("a finished run took another message")
		}
	}
}

func TestARunWithNothingToReportFilesNoNotice(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: call("nothing_to_report", `{}`)},
		{Text: "No new version."},
	}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	_ = h.RunTaskNow(task.ID)
	runs(t, h, task.ID, 1)
	settled(t, func() bool { return !h.Busy(runs(t, h, task.ID, 1)[0].ID) }, "the run never went idle")
	time.Sleep(50 * time.Millisecond)
	if ns := taskNotices(t, h); len(ns) != 0 {
		t.Errorf("a quiet run filed a notice: %+v", ns)
	}
	if got := runs(t, h, task.ID, 1)[0].Outcome; got != person.RunQuiet {
		t.Errorf("the run is recorded as %q, want quiet", got)
	}
}

func TestThreeFailedRunsPauseATask(t *testing.T) {
	boom := errors.New("the model is away")
	model := &llmtest.Fake{Turns: []llmtest.Turn{{Err: boom}, {Err: boom}, {Err: boom}}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	for i := 1; i <= person.MaxTaskFailures; i++ {
		_ = h.RunTaskNow(task.ID)
		runs(t, h, task.ID, i)
		settled(t, func() bool { got, _ := h.Store.Task(task.ID); return got.Failures == i }, "the failure was not counted")
	}
	got, _ := h.Store.Task(task.ID)
	if !got.Paused {
		t.Fatal("three failures in a row did not pause the task")
	}
	// Each failure is told, and the last one says that the task is paused.
	settled(t, func() bool { return len(taskNotices(t, h)) == person.MaxTaskFailures }, "its person was not told of each failure")
	paused := 0
	for _, n := range taskNotices(t, h) {
		if strings.Contains(n.Body, "Paused") {
			paused++
		} else if !strings.Contains(n.Body, "Did not finish") || n.Conversation == "" {
			t.Errorf("notice = %+v", n)
		}
	}
	if paused != 1 {
		t.Errorf("%d notices say the task is paused, want one", paused)
	}
}

// A run goes on until its work is done. A clock over the whole of it would
// also count the time it waits behind other people's calls.
func TestARunHasNoLimitOnItsWholeLength(t *testing.T) {
	model := &clocked{Fake: llmtest.Fake{Turns: []llmtest.Turn{{Text: "Done."}}}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	_ = h.RunTaskNow(task.ID)
	runs(t, h, task.ID, 1)
	if model.limited.Load() {
		t.Error("the run was given a deadline")
	}
}

// clocked notes whether a call came with a deadline.
type clocked struct {
	llmtest.Fake
	limited atomic.Bool
}

func (c *clocked) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Event, error) {
	if _, ok := ctx.Deadline(); ok {
		c.limited.Store(true)
	}
	return c.Fake.Chat(ctx, req)
}

func TestAOneShotTaskRunsOnceWhenDue(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "Done."}}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{In: "1s"})
	runs(t, h, task.ID, 1)
	time.Sleep(100 * time.Millisecond)
	got, _ := h.Store.Task(task.ID)
	if !got.Paused || len(runs(t, h, task.ID, 1)) != 1 {
		t.Errorf("a one-shot should run once and stop: %+v", got)
	}
}

// A task found due on the way back up runs once and is moved past now, not
// once for each time it missed.
func TestATaskOverdueByManyRunsRunsOnce(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "One."}, {Text: "Two."}, {Text: "Three."}}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Every: "1h"})
	if err := h.Store.ArmTask(task.ID, time.Now().Add(-10*time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.TasksChanged()
	runs(t, h, task.ID, 1)
	time.Sleep(150 * time.Millisecond)
	got, _ := h.Store.Task(task.ID)
	if n := len(runs(t, h, task.ID, 1)); n != 1 || !got.NextFire.After(time.Now()) {
		t.Errorf("%d runs, next at %s", n, got.NextFire)
	}
}

// A persona can put a task in front of its person and cannot make one.
func TestAPersonaProposesAndNothingRuns(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: call("propose_task", `{"name":"Releases","prompt":"Check the release page and say what changed.","daily":"07:30"}`)},
		{Text: "It is waiting on your Tasks page."},
	}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	c, _ := h.Store.NewConversation(p.ID)
	if err := h.Submit(c.ID, "check the releases every morning"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, h, c.ID)
	props, _ := h.Store.Proposals()
	if len(props) != 1 || props[0].Persona != p.ID || props[0].Conversation != c.ID {
		t.Fatalf("proposals = %+v", props)
	}
	if n, _ := h.Store.CountTasks(); n != 0 {
		t.Fatalf("a persona made %d tasks by itself", n)
	}
	// A proposal for a sibling persona is filed under the one that spoke.
	if props[0].Draft().Persona != p.ID {
		t.Error("the proposal names another persona")
	}
}

// A repeating task runs when its own time arrives, once, and is then set for
// the time after.
func TestARepeatingTaskRunsWhenItComesDue(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "One."}, {Text: "Two."}}}
	d := openWithTasks(t, model)
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Every: "15m"})
	due := time.Now().Add(2 * time.Second).Truncate(time.Second) // whole seconds are what the store keeps; at least one away
	if err := h.Store.ArmTask(task.ID, due); err != nil {
		t.Fatal(err)
	}
	h.TasksChanged()
	time.Sleep(300 * time.Millisecond)
	if n := len(allRuns(t, h, task.ID)); n != 0 {
		t.Fatalf("%d runs before the task was due", n)
	}
	run := runs(t, h, task.ID, 1)[0]
	if run.CreatedAt.Before(due.Add(-time.Second)) {
		t.Errorf("ran at %s, before it was due at %s", run.CreatedAt, due)
	}
	time.Sleep(150 * time.Millisecond)
	got, _ := h.Store.Task(task.ID)
	if want := due.Add(15 * time.Minute); !got.NextFire.Equal(want) {
		t.Errorf("next run at %s, want %s", got.NextFire, want)
	}
	if n := len(runs(t, h, task.ID, 1)); n != 1 || got.Paused {
		t.Errorf("%d runs, paused %v", n, got.Paused)
	}
}

// Two people's tasks run side by side: neither waits for the other's task
// loop, and each run lands in its own person's store.
func TestTwoPeoplesTasksDoNotMix(t *testing.T) {
	model := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "Done."}, {Text: "Done."}}}
	d := openWithTasks(t, model)
	_, ada := addPerson(t, d, "Ada")
	_, grace := addPerson(t, d, "Grace")
	pa, _ := ada.Store.CreatePersona("Wren", "")
	pg, _ := grace.Store.CreatePersona("Finch", "")
	ta := addTask(t, ada, pa.ID, timing.Spec{In: "1s"})
	tg := addTask(t, grace, pg.ID, timing.Spec{In: "1s"})
	runs(t, ada, ta.ID, 1)
	runs(t, grace, tg.ID, 1)
	for name, h := range map[string]*Home{"Ada": ada, "Grace": grace} {
		all, _ := h.Store.Conversations()
		if len(all) != 1 {
			t.Errorf("%s has %d conversations, want her own run only", name, len(all))
		}
		settled(t, func() bool { return len(taskNotices(t, h)) == 1 }, name+" was not told of her own run and only that")
	}
}

// The thirty-first run pushes the first out, with what it remembered.
func TestTheOldestRunGoesWhenThereAreTooMany(t *testing.T) {
	turns := []llmtest.Turn{
		{ToolCalls: call("remember", `{"title":"Seen on the first run"}`)},
		{Text: "First."},
	}
	for i := 0; i < person.MaxTaskRuns; i++ {
		turns = append(turns, llmtest.Turn{Text: "Again."})
	}
	d := openWithTasks(t, &llmtest.Fake{Turns: turns})
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	mem, _ := h.Store.PersonaMemory(p.ID)

	_ = h.RunTaskNow(task.ID)
	first := runs(t, h, task.ID, 1)[0]
	for i := 2; i <= person.MaxTaskRuns; i++ {
		_ = h.RunTaskNow(task.ID)
		runs(t, h, task.ID, i)
	}
	settled(t, func() bool { return len(taskNotices(t, h)) == person.MaxTaskRuns }, "the runs did not all settle")
	if recs, _ := mem.Recent(10); len(recs) != 1 {
		t.Fatalf("with %d runs the first run's memory should stand: %+v", person.MaxTaskRuns, recs)
	}
	if _, err := h.Store.Conversation(first.ID); err != nil {
		t.Fatalf("the first run went early: %v", err)
	}

	_ = h.RunTaskNow(task.ID)
	settled(t, func() bool {
		_, err := h.Store.Conversation(first.ID)
		return errors.Is(err, person.ErrNotFound)
	}, "the oldest run outlived the thirty-first")
	if n := len(allRuns(t, h, task.ID)); n != person.MaxTaskRuns {
		t.Errorf("%d runs kept, want %d", n, person.MaxTaskRuns)
	}
	if recs, _ := mem.Recent(10); len(recs) != 0 {
		t.Errorf("what the deleted run remembered is still there: %+v", recs)
	}
}

// The box going down in the middle of a run is not the task failing: it
// comes back unpaused, with no failure against it and nobody told.
func TestStoppingTheBoxMidRunIsNotAFailure(t *testing.T) {
	dir := t.TempDir()
	model := &slow{started: make(chan struct{}, 4), gate: make(chan struct{})}
	d := openWithTasksIn(t, dir, model)
	person1, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Every: "1h"})
	_ = h.RunTaskNow(task.ID)
	select {
	case <-model.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the run never reached the model")
	}
	closed := make(chan struct{})
	go func() { d.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the box did not stop with a run going")
	}

	d2 := openWithTasksIn(t, dir, &llmtest.Fake{})
	h2, err := d2.Home(person1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := h2.Store.Task(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Paused || got.Failures != 0 {
		t.Errorf("after the box stopped mid-run: paused %v, failures %d", got.Paused, got.Failures)
	}
	if ns := taskNotices(t, h2); len(ns) != 0 {
		t.Errorf("a run the box cut short filed a notice: %+v", ns)
	}
	// The cut-short run is not left open for anyone to speak into.
	for _, c := range allRuns(t, h2, task.ID) {
		if !c.Ended() {
			t.Errorf("run %s was left open", c.ID)
		}
	}
}

// allRuns lists a task's runs, finished or not, without waiting.
func allRuns(t *testing.T, h *Home, task int64) []person.Conversation {
	t.Helper()
	all, err := h.Store.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	var out []person.Conversation
	for _, c := range all {
		if c.Task == task {
			out = append(out, c)
		}
	}
	return out
}

// Stopping a run is its person's choice. It is recorded as that, and does
// not count toward the failures that pause a task.
func TestAStoppedRunIsNotAFailure(t *testing.T) {
	d := openWithTasks(t, held{})
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	_ = h.RunTaskNow(task.ID)
	var running string
	settled(t, func() bool {
		all, _ := h.Store.Conversations()
		for _, c := range all {
			if c.Task == task.ID && h.Busy(c.ID) {
				running = c.ID
			}
		}
		return running != ""
	}, "the run never started")
	h.Stop(running)
	settled(t, func() bool { return runs(t, h, task.ID, 1)[0].Outcome != "" }, "the run never ended")
	if got := runs(t, h, task.ID, 1)[0].Outcome; got != person.RunStopped {
		t.Errorf("the run is recorded as %q, want stopped", got)
	}
	if after, _ := h.Store.Task(task.ID); after.Failures != 0 || after.Paused {
		t.Errorf("stopping a run counted against the task: %+v", after)
	}
	settled(t, func() bool { return !h.Busy(running) }, "the run never went idle")
	time.Sleep(50 * time.Millisecond)
	if ns := taskNotices(t, h); len(ns) != 0 {
		t.Errorf("a run its person stopped filed a notice: %+v", ns)
	}
}

// held is a model that never answers until it is hung up on.
type held struct{}

func (held) Chat(ctx context.Context, _ llm.ChatRequest) (<-chan llm.Event, error) {
	ch := make(chan llm.Event, 1)
	go func() {
		defer close(ch)
		<-ctx.Done()
		ch <- llm.Event{Type: llm.EventError, Error: ctx.Err()}
	}()
	return ch, nil
}

// A run asked for by hand takes a session and no more, so how often one
// can be asked for is limited, and a task for one time is left to its time.
func TestRunsByHandAreSpacedAndATaskForOnceIsNotRunByHand(t *testing.T) {
	d := openWithTasks(t, &llmtest.Fake{Turns: []llmtest.Turn{{Text: "Nothing new."}}})
	_, h := addPerson(t, d, "Ada")
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	if err := h.RunTaskByHand(task); err != nil {
		t.Fatal(err)
	}
	runs(t, h, task.ID, 1)
	if err := h.RunTaskByHand(task); !errors.Is(err, ErrRunByHand) {
		t.Errorf("a second run straight after the first: %v", err)
	}

	once := addTask(t, h, p.ID, timing.Spec{In: "2h"})
	if err := h.RunTaskByHand(once); !errors.Is(err, ErrRunByHand) {
		t.Errorf("a task for one time was run by hand: %v", err)
	}
}
