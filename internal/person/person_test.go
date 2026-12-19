// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/timing"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func persona(t *testing.T, s *Store, name string) Persona {
	t.Helper()
	p, err := s.CreatePersona(name, "A character.")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPersonaLifecycle(t *testing.T) {
	s := open(t)
	p := persona(t, s, "Home")
	got, err := s.UpdatePersona(p.ID, "Hearth", "Warm and brief.")
	if err != nil || got.Name != "Hearth" || got.Character != "Warm and brief." {
		t.Fatalf("UpdatePersona = %+v, %v", got, err)
	}
	if _, err := s.UpdatePersona("nope", "x", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update of a missing persona: %v", err)
	}
	if _, err := s.CreatePersona(" ", ""); err == nil {
		t.Fatal("blank persona name accepted")
	}
	if _, err := s.CreatePersona("x", strings.Repeat("a", MaxCharacterLen+1)); err == nil {
		t.Fatal("oversized character accepted")
	}
	all, _ := s.Personas()
	if len(all) != 1 {
		t.Fatalf("personas = %d", len(all))
	}
}

// The invariant: a persona reads its own memory and "about me", writes only
// its own, and reaches no sibling's.
func TestMemoryBinding(t *testing.T) {
	s := open(t)
	work, home := persona(t, s, "Work"), persona(t, s, "Home")

	about, err := s.About()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := about.Add(bank.Record{Title: "Name", Body: "Ada prefers tea"}); err != nil {
		t.Fatal(err)
	}

	wm, err := s.Memory(work.ID)
	if err != nil {
		t.Fatal(err)
	}
	hm, err := s.Memory(home.ID)
	if err != nil {
		t.Fatal(err)
	}
	if wm.Writable() != PersonaBank(work.ID) {
		t.Fatalf("work writes %q", wm.Writable())
	}
	if _, err := wm.Add(bank.Record{Title: "Deadline", Body: "the quarterly report is due Friday"}); err != nil {
		t.Fatal(err)
	}

	if recs, _ := wm.Recall("quarterly", 5); len(recs) != 1 {
		t.Fatalf("work cannot recall its own record: %d", len(recs))
	}
	if recs, _ := hm.Recall("quarterly", 5); len(recs) != 0 {
		t.Fatalf("home recalled work's record: %+v", recs)
	}
	for name, set := range map[string]*bank.Set{"work": wm, "home": hm} {
		if recs, _ := set.Recall("tea", 5); len(recs) != 1 {
			t.Errorf("%s cannot read about-me: %d", name, len(recs))
		}
	}
	// Nothing a persona added landed in about-me.
	if n, _ := about.Count(); n != 1 {
		t.Fatalf("about-me holds %d records, want the 1 its person wrote", n)
	}
	if _, err := s.Memory("missing"); err == nil {
		t.Fatal("memory bound for a persona that does not exist")
	}
}

func TestConversationKeepsItsPersonaAndEnds(t *testing.T) {
	s := open(t)
	p := persona(t, s, "Home")
	c, err := s.NewConversation(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.NewConversation("missing"); err == nil {
		t.Fatal("conversation opened under a persona that does not exist")
	}
	if _, err := s.AppendMessage(c.ID, Message{Role: "user", Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	got, ended, err := s.ConversationPersona(c.ID)
	if err != nil || got != p.ID || ended {
		t.Fatalf("ConversationPersona = %q %v %v", got, ended, err)
	}
	if err := s.EndConversation(c.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.EndConversation(c.ID); err != nil {
		t.Fatalf("ending twice: %v", err)
	}
	if _, err := s.AppendMessage(c.ID, Message{Role: "user", Content: "more"}); !errors.Is(err, ErrEnded) {
		t.Fatalf("append to a finished conversation: %v", err)
	}
	if err := s.AppendCompaction(c.ID, "summary", 1); !errors.Is(err, ErrEnded) {
		t.Fatalf("compaction of a finished conversation: %v", err)
	}
	if _, err := s.AppendMessage("missing", Message{Role: "user", Content: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("append to a missing conversation: %v", err)
	}
	if err := s.EndConversation("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ending a missing conversation: %v", err)
	}
	full, _ := s.Conversation(c.ID)
	if !full.Ended() || full.Turns != 1 || full.Preview != "hello" {
		t.Fatalf("conversation = %+v", full)
	}
	// The transcript of a finished conversation still reads.
	lines, _, err := s.Transcript(c.ID, 0, 10)
	if err != nil || len(lines) != 1 {
		t.Fatalf("transcript = %v, %v", lines, err)
	}
}

func TestMessagesReplayFromTheNewestBoundary(t *testing.T) {
	s := open(t)
	c, _ := s.NewConversation(persona(t, s, "p").ID)
	var ids []int64
	for _, m := range []Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "two"},
		{Role: "user", Content: "three"},
		{Role: "assistant", Content: "four"},
	} {
		id, err := s.AppendMessage(c.ID, m)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := s.AppendCompaction(c.ID, "they counted to two", ids[1]); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 || msgs[0].Role != "system" || msgs[0].Content != "they counted to two" ||
		msgs[1].Content != "three" || msgs[2].Content != "four" {
		t.Fatalf("replay = %+v", msgs)
	}
	// The person still reads everything, and no summary.
	lines, _, _ := s.Transcript(c.ID, 0, 10)
	if len(lines) != 4 {
		t.Fatalf("transcript has %d lines, want 4", len(lines))
	}
	// A clear leaves a seam in the transcript and nothing in the replay.
	last, _ := s.LastMessageID(c.ID)
	if err := s.AppendCompaction(c.ID, "", last); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := s.Messages(c.ID); len(msgs) != 0 {
		t.Fatalf("replay after a clear = %+v", msgs)
	}
	lines, _, _ = s.Transcript(c.ID, 0, 10)
	if len(lines) != 5 || lines[4].Role != RoleCleared {
		t.Fatalf("transcript after a clear = %+v", lines)
	}
	if err := s.AppendCompaction(c.ID, "x", 0); err == nil {
		t.Fatal("a boundary covering nothing was accepted")
	}
}

func TestTranscriptPages(t *testing.T) {
	s := open(t)
	c, _ := s.NewConversation(persona(t, s, "p").ID)
	for i := range 7 {
		s.AppendMessage(c.ID, Message{Role: "user", Content: string(rune('a' + i))})
	}
	// A tool call and its result: the call row is hidden, the result shown.
	s.AppendMessage(c.ID, Message{Role: "assistant", ToolCalls: []byte(`[{"id":"1"}]`)})
	s.AppendMessage(c.ID, Message{Role: "tool", Content: "result", Name: "recall", ToolCallID: "1"})

	page, more, err := s.Transcript(c.ID, 0, 3)
	if err != nil || !more || len(page) != 3 {
		t.Fatalf("page = %+v more=%v err=%v", page, more, err)
	}
	if page[2].Role != "tool" || page[2].Tool != "recall" || page[1].Content != "g" {
		t.Fatalf("latest page = %+v", page)
	}
	older, more, _ := s.Transcript(c.ID, page[0].ID, 10)
	if more || len(older) != 5 || older[0].Content != "a" {
		t.Fatalf("older page = %+v more=%v", older, more)
	}
}

func TestSearchFindsWhatWasSaidWithinReach(t *testing.T) {
	s := open(t)
	work, home := persona(t, s, "Work"), persona(t, s, "Home")
	wc, _ := s.NewConversation(work.ID)
	hc, _ := s.NewConversation(home.ID)
	s.AppendMessage(wc.ID, Message{Role: "user", Content: "the migration plan needs a rollback"})
	s.AppendMessage(hc.ID, Message{Role: "user", Content: "bird migration starts in autumn"})
	// Tool output is not something anybody said.
	s.AppendMessage(hc.ID, Message{Role: "tool", Content: "migration migration migration", Name: "web_fetch"})

	all, err := s.SearchMessages("migration", nil, 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("unrestricted search = %+v, %v", all, err)
	}
	if !strings.Contains(all[0].Snippet, SnippetOpen+"migration"+SnippetClose) {
		t.Errorf("snippet does not mark the match: %q", all[0].Snippet)
	}
	onlyWork, _ := s.SearchMessages("migration", []string{work.ID}, 10)
	if len(onlyWork) != 1 || onlyWork[0].Conversation != wc.ID {
		t.Fatalf("search limited to work = %+v", onlyWork)
	}
	if none, _ := s.SearchMessages("migration", []string{}, 10); len(none) != 0 {
		t.Fatalf("a device reaching no persona found %d lines", len(none))
	}
	// Prefix on the last word, and operators in the input are just text.
	if hits, _ := s.SearchMessages("rollb", nil, 10); len(hits) != 1 {
		t.Errorf("prefix search found %d", len(hits))
	}
	for _, q := range []string{`"`, `migration AND (`, `NEAR(`, `*`, `a:b`, ``} {
		if _, err := s.SearchMessages(q, nil, 10); err != nil {
			t.Errorf("query %q errored: %v", q, err)
		}
	}
}

func TestDeleteConversationTakesItsMemoryWithIt(t *testing.T) {
	s := open(t)
	p := persona(t, s, "Home")
	keep, _ := s.NewConversation(p.ID)
	gone, _ := s.NewConversation(p.ID)
	mem, _ := s.Memory(p.ID)
	mem.Add(bank.Record{Title: "kept", Body: "from the kept chat", OriginSession: Origin(keep.ID)})
	mem.Add(bank.Record{Title: "dropped", Body: "from the deleted chat", OriginSession: Origin(gone.ID)})
	s.AppendMessage(gone.ID, Message{Role: "user", Content: "a secret"})
	now := time.Now()
	s.SetReminder(Reminder{Persona: p.ID, Conversation: gone.ID, Body: "x", Kind: timing.KindOnce, NextFire: now.Add(time.Hour)}, now)

	if err := s.DeleteConversation(gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Conversation(gone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted conversation still reads: %v", err)
	}
	if hits, _ := s.SearchMessages("secret", nil, 10); len(hits) != 0 {
		t.Fatalf("deleted conversation is still searchable: %+v", hits)
	}
	if recs, _ := mem.Recall("deleted", 5); len(recs) != 0 {
		t.Fatalf("memory from the deleted chat survives: %+v", recs)
	}
	if recs, _ := mem.Recall("kept", 5); len(recs) != 1 {
		t.Fatalf("memory from another chat was taken too")
	}
	if n, _ := s.CountReminders(); n != 0 {
		t.Fatalf("reminders set in the deleted chat survive: %d", n)
	}
	if err := s.DeleteConversation(gone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting twice: %v", err)
	}
}

func TestReminderBounds(t *testing.T) {
	s := open(t)
	p := persona(t, s, "p")
	now := time.Now()
	base := Reminder{Persona: p.ID, Body: "x", Kind: timing.KindOnce, NextFire: now.Add(time.Hour)}

	for name, bad := range map[string]Reminder{
		"no body":    {Persona: p.ID, Kind: timing.KindOnce, NextFire: now.Add(time.Hour)},
		"no time":    {Persona: p.ID, Body: "x", Kind: timing.KindOnce},
		"no persona": {Body: "x", Kind: timing.KindOnce, NextFire: now.Add(time.Hour)},
		"too far":    {Persona: p.ID, Body: "x", Kind: timing.KindOnce, NextFire: now.Add(MaxReminderHorizon + time.Hour)},
		"too long":   {Persona: p.ID, Body: strings.Repeat("a", MaxReminderBody+1), Kind: timing.KindOnce, NextFire: now.Add(time.Hour)},
	} {
		if _, err := s.SetReminder(bad, now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for range MaxLiveReminders {
		if _, err := s.SetReminder(base, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SetReminder(base, now); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("reminder past the limit: %v", err)
	}
	rs, _ := s.ListReminders()
	if ok, _ := s.CancelReminder(rs[0].ID); !ok {
		t.Fatal("cancel reported nothing")
	}
	if _, found, _ := s.Reminder(rs[0].ID); found {
		t.Fatal("cancelled reminder still reads")
	}
	if _, err := s.SetReminder(base, now); err != nil {
		t.Fatalf("after freeing a slot: %v", err)
	}
}

func TestNotices(t *testing.T) {
	s := open(t)
	n, err := s.AddNotice(Notice{Persona: "p", Title: "Reminder", Body: "buy the tickets"})
	if err != nil {
		t.Fatal(err)
	}
	s.AddNotice(Notice{Persona: "p", Body: "second"})
	if err := s.MarkNoticeRead(n.ID); err != nil {
		t.Fatal(err)
	}
	unread, _ := s.Notices(true, 0)
	all, _ := s.Notices(false, 0)
	if len(unread) != 1 || len(all) != 2 || unread[0].Body != "second" {
		t.Fatalf("unread=%+v all=%d", unread, len(all))
	}
	got, err := s.Notice(n.ID)
	if err != nil || got.ReadAt.IsZero() {
		t.Fatalf("Notice = %+v, %v", got, err)
	}
}

func TestSetTitle(t *testing.T) {
	s := open(t)
	c, _ := s.NewConversation(persona(t, s, "p").ID)
	if err := s.SetTitle(c.ID, "  a\n  title  "); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Conversation(c.ID); got.Title != "a title" {
		t.Fatalf("title = %q", got.Title)
	}
	if err := s.SetTitle("missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("title of a missing conversation: %v", err)
	}
}

// The notices table keeps the newest and lets the oldest go.
func TestNoticesAreCapped(t *testing.T) {
	s := open(t)
	p := persona(t, s, "Wren")
	var last Notice
	for i := 0; i < MaxNotices+25; i++ {
		n, err := s.AddNotice(Notice{Persona: p.ID, Title: "t", Body: "b"})
		if err != nil {
			t.Fatal(err)
		}
		last = n
	}
	var count int
	var oldest int64
	if err := s.db.QueryRow(`SELECT count(*), min(id) FROM notices`).Scan(&count, &oldest); err != nil {
		t.Fatal(err)
	}
	if count != MaxNotices || oldest != last.ID-MaxNotices+1 {
		t.Fatalf("%d notices kept, oldest %d, newest %d", count, oldest, last.ID)
	}
}

func TestATaskIsCheckedBeforeItIsPlanned(t *testing.T) {
	s := open(t)
	p, _ := s.CreatePersona("Wren", "")
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	for name, d := range map[string]TaskDraft{
		"no prompt":              {Persona: p.ID, Name: "x", When: timing.Spec{Daily: "07:30"}},
		"no schedule":            {Persona: p.ID, Name: "x", Prompt: "do"},
		"an unknown persona":     {Persona: "nobody", Name: "x", Prompt: "do", When: timing.Spec{Daily: "07:30"}},
		"too often":              {Persona: p.ID, Name: "x", Prompt: "do", When: timing.Spec{Every: "5m"}},
		"a cron with a burst":    {Persona: p.ID, Name: "x", Prompt: "do", When: timing.Spec{Cron: "0,5 9 * * *"}},
		"a name with a new line": {Persona: p.ID, Name: "x\ny", Prompt: "do", When: timing.Spec{Daily: "07:30"}},
		"a prompt too long":      {Persona: p.ID, Name: "x", Prompt: strings.Repeat("a", MaxTaskPrompt+1), When: timing.Spec{Daily: "07:30"}},
	} {
		if _, err := s.PlanTask(d, now); err == nil {
			t.Errorf("%s: planned", name)
		}
	}
	for name, when := range map[string]timing.Spec{
		"every quarter hour": {Every: "15m"},
		"weekday mornings":   {Cron: "0 9 * * mon-fri"},
		"once":               {In: "2h"},
	} {
		if _, err := s.PlanTask(TaskDraft{Persona: p.ID, Name: "x", Prompt: "do", When: when}, now); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTaskLimitsAndOldRuns(t *testing.T) {
	s := open(t)
	p, _ := s.CreatePersona("Wren", "")
	now := time.Now()
	plan := func() Task {
		task, err := s.PlanTask(TaskDraft{Persona: p.ID, Name: "x", Prompt: "do", When: timing.Spec{Daily: "07:30"}}, now)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	var first Task
	for i := 0; i < MaxTasks; i++ {
		task, err := s.CreateTask(plan())
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = task
		}
	}
	if _, err := s.CreateTask(plan()); err == nil {
		t.Error("a task past the limit was made")
	}
	// Runs past the newest MaxTaskRuns are the stale ones, oldest among them.
	var ids []string
	for i := 0; i < MaxTaskRuns+3; i++ {
		c, err := s.NewRun(first)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	stale, err := s.StaleRuns(first.ID)
	if err != nil || len(stale) != 3 {
		t.Fatalf("stale = %v, %v", stale, err)
	}
	for _, id := range stale {
		if id != ids[0] && id != ids[1] && id != ids[2] {
			t.Errorf("%s is not one of the three oldest runs", id)
		}
	}
	if task, _ := s.ConversationTask(ids[0]); task != first.ID {
		t.Errorf("a run does not name its task: %d", task)
	}
	// Proposals are bounded too.
	for i := 0; i < MaxProposals; i++ {
		if _, err := s.ProposeTask(TaskDraft{Persona: p.ID, Name: "x", Prompt: "do", When: timing.Spec{In: "2h"}}, "", now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ProposeTask(TaskDraft{Persona: p.ID, Name: "x", Prompt: "do", When: timing.Spec{Daily: "07:30"}}, "", now); err == nil {
		t.Error("a proposal past the limit was filed")
	}
	// A relative delay was pinned when it was proposed.
	props, _ := s.Proposals()
	if props[0].When.In != "" || props[0].When.At == "" {
		t.Errorf("a proposed delay stayed relative: %+v", props[0].When)
	}
}

// A proposal nobody approved stops being offered, cannot be fetched to
// approve, and no longer counts against the limit.
func TestAProposalExpires(t *testing.T) {
	s := open(t)
	p, _ := s.CreatePersona("Wren", "")
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	draft := TaskDraft{Persona: p.ID, Name: "x", Prompt: "do", When: timing.Spec{Daily: "07:30"}}
	var first TaskProposal
	for i := 0; i < MaxProposals; i++ {
		prop, err := s.ProposeTask(draft, "", now)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = prop
		}
	}
	now = now.Add(ProposalTTL - time.Minute)
	if _, err := s.Proposal(first.ID); err != nil {
		t.Fatalf("a proposal went before its time: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if props, _ := s.Proposals(); len(props) != 0 {
		t.Errorf("%d expired proposals are still offered", len(props))
	}
	if _, err := s.Proposal(first.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("an expired proposal can still be fetched to approve: %v", err)
	}
	if _, err := s.ProposeTask(draft, "", now); err != nil {
		t.Errorf("expired proposals still count against the limit: %v", err)
	}
	if props, _ := s.Proposals(); len(props) != 1 {
		t.Errorf("%d proposals after the old ones expired, want the new one", len(props))
	}
}

// A deleted conversation is gone from the files, not only from the tables:
// its words are not left in freed pages, in the search index or in the log
// beside the database.
func TestADeletedConversationLeavesNoWordsOnDisk(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.CreatePersona("Wren", "")
	if err != nil {
		t.Fatal(err)
	}
	onDisk := func(word string) bool {
		for _, name := range []string{"person.db", "person.db-wal"} {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if bytes.Contains(b, []byte(word)) {
				return true
			}
		}
		return false
	}
	// Both are ordinary conversations of a person with no key, so their
	// words are on disk to begin with: a disposable one's never are.
	kept, _ := s.NewConversation(p.ID)
	gone, _ := s.NewConversation(p.ID)
	// Enough of both, interleaved and of uneven length, that rows are
	// moved between pages on the way in and share pages on the way out.
	for i := 0; i < 600; i++ {
		if _, err := s.AppendMessage(kept.ID, Message{Role: "user", Content: "the heron ledger, line " + strings.Repeat("k", i%97)}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendMessage(gone.ID, Message{Role: "user", Content: "the pangolin protocol, line " + strings.Repeat("g", (i*7)%211)}); err != nil {
			t.Fatal(err)
		}
	}
	if !onDisk("pangolin") {
		t.Fatal("the words were never on disk, so the test shows nothing")
	}
	if err := s.DeleteConversation(gone.ID); err != nil {
		t.Fatal(err)
	}
	if onDisk("pangolin") {
		t.Error("the words of a deleted conversation are still in the files")
	}
	if !onDisk("heron") {
		t.Error("the conversation that was kept lost its words")
	}
}
