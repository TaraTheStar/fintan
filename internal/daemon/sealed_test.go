// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/seal"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// withKey gives a person a key from a secret, as their first touch does,
// and returns the secret.
func withKey(t *testing.T, d *Daemon, id string, h *Home) []byte {
	t.Helper()
	secret := seal.NewKey()
	if lock := offer(t, h, deviceOf(t, d, id), secret); lock != LockNone {
		t.Fatalf("making a key: %q", lock)
	}
	return secret
}

// A box that comes back up knows which people have keys, and reads and
// writes nothing of theirs until one of their devices unlocks. The store
// refuses by itself: no handler stands between it and the loops that run
// with nobody signed in.
func TestARestartedBoxHoldsNoKeyAndReadsNothing(t *testing.T) {
	dir := t.TempDir()
	d := open(t, dir, &llmtest.Fake{Turns: []llmtest.Turn{{Text: "The kestrel hovers."}}})
	id, h := addPerson(t, d, "Ada")
	secret := withKey(t, d, id, h)
	wren, err := h.Store.CreatePersona("Wren", "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := h.Store.NewConversation(wren.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Submit(c.ID, "what does the kestrel do"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, h, c.ID)
	d.Close()

	d = open(t, dir, &llmtest.Fake{})
	h, err = d.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	if h.Store.Unlocked() {
		t.Fatal("the store of a person with a key came up unlocked")
	}
	if _, err := h.Store.Messages(c.ID); !errors.Is(err, person.ErrLocked) {
		t.Fatalf("reading after a restart: %v", err)
	}
	if _, err := h.Store.AppendMessage(c.ID, person.Message{Role: "user", Content: "in the clear"}); !errors.Is(err, person.ErrLocked) {
		t.Fatalf("writing after a restart: %v", err)
	}
	// A turn cannot be answered into a locked store.
	if err := h.Submit(c.ID, "and now?"); err == nil {
		waitIdle(t, h, c.ID)
	}
	// Looking after the conversation needs no key.
	if err := h.DisposeIdle(time.Now()); err != nil {
		t.Fatalf("looking for idle conversations while locked: %v", err)
	}

	if lock := offer(t, h, deviceOf(t, d, id), secret); lock != LockNone {
		t.Fatalf("unlocking: %q", lock)
	}
	lines, _, err := h.Store.Transcript(c.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0].Content != "what does the kestrel do" || lines[1].Content != "The kestrel hovers." {
		t.Fatalf("after unlocking: %+v", lines)
	}
}

// onDisk reports the files under a directory that hold a text.
func onDisk(t *testing.T, dir, text string) []string {
	t.Helper()
	var held []string
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, []byte(text)) {
			held = append(held, filepath.Base(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// endedRun waits for a task's run to be finished, reading nothing that
// needs the key, and returns its conversation.
func endedRun(t *testing.T, h *Home, task int64) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		states, err := h.Store.ConversationStates()
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range states {
			if c.Task == task && c.Ended {
				return c.ID
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the run did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A task runs while its person is away and the box holds no key of theirs.
// What the run said is written so that only they can open it: the box
// cannot read it back once the run is over, it is not on disk in the clear,
// and the notice says only that there is something.
func TestARunWhileLockedWaitsSealedForItsPerson(t *testing.T) {
	dir := t.TempDir()
	model := &llmtest.Fake{Turns: []llmtest.Turn{
		{ToolCalls: call("recall", `{"query":"bittern"}`)},
		{Text: "The curlew release is out."},
	}}
	d := openWithTasksIn(t, dir, model)
	id, h := addPerson(t, d, "Ada")
	secret := withKey(t, d, id, h)
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	h.Lock()

	if err := h.RunTaskNow(task.ID); err != nil {
		t.Fatal(err)
	}
	run := endedRun(t, h, task.ID)
	settled(t, func() bool { return len(taskNotices(t, h)) == 1 }, "no notice for a run that had something to say")
	n := taskNotices(t, h)[0]
	if n.Conversation != run || strings.Contains(n.Title+n.Body, "curlew") || strings.Contains(n.Title+n.Body, "bittern") {
		t.Fatalf("the notice should say only that there is a result: %+v", n)
	}
	settled(t, func() bool {
		_, err := h.Store.Messages(run)
		return errors.Is(err, person.ErrLocked)
	}, "the box can still read a finished run with its person away")
	if _, err := h.Store.Conversation(run); !errors.Is(err, person.ErrLocked) {
		t.Fatalf("the run's title with its person away: %v", err)
	}
	for _, word := range []string{"curlew", "bittern"} {
		if held := onDisk(t, dir, word); len(held) != 0 {
			t.Errorf("%q from the run is readable in %v", word, held)
		}
	}
	// Nothing of it is kept for a page that reconnects.
	events, cancel := h.Bus.Subscribe(0)
	for drained := false; !drained; {
		select {
		case e := <-events:
			if e.Conversation == run {
				t.Errorf("the run's words are still held in memory: %+v", e)
			}
		default:
			drained = true
		}
	}
	cancel()
	// The model was sent the run as it went: the box could read it while
	// it worked.
	replayed := false
	for _, m := range model.Requests[len(model.Requests)-1] {
		replayed = replayed || m.Role == "tool"
	}
	if !replayed {
		t.Fatal("the run's second call was not sent the run so far")
	}

	// The same holds after a restart, when not even the run's own key was
	// ever in this process.
	d.Close()
	d = openWithTasksIn(t, dir, &llmtest.Fake{})
	h, err := d.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Store.Messages(run); !errors.Is(err, person.ErrLocked) {
		t.Fatalf("a finished run after a restart: %v", err)
	}
	if lock := offer(t, h, deviceOf(t, d, id), secret); lock != LockNone {
		t.Fatalf("unlocking: %q", lock)
	}
	lines, _, err := h.Store.Transcript(run, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if last := lines[len(lines)-1]; last.Content != "The curlew release is out." {
		t.Fatalf("the run as its person reads it: %+v", lines)
	}
	c, err := h.Store.Conversation(run)
	if err != nil || c.Title != "Releases" || c.Outcome != person.RunSaid || !c.Ended() {
		t.Fatalf("the run = %+v, %v", c, err)
	}
	if hits, err := h.Store.SearchMessages("curlew", nil, 10); err != nil || len(hits) != 1 || hits[0].Conversation != run {
		t.Fatalf("search over a run = %+v, %v", hits, err)
	}
	// An ordinary conversation is still sealed with the data key, beside it.
	conv, _ := h.Store.NewConversation(p.ID)
	if _, err := h.Store.AppendMessage(conv.ID, person.Message{Role: "user", Content: "about the dunlin"}); err != nil {
		t.Fatal(err)
	}
	if hits, _ := h.Store.SearchMessages("dunlin", nil, 10); len(hits) != 1 {
		t.Fatalf("search over an ordinary conversation = %+v", hits)
	}
}

// How a run ended is recorded with the key away, since it is not sealed.
func TestRunsKeepTheirBookkeepingWithTheKeyAway(t *testing.T) {
	d := openWithTasks(t, &llmtest.Fake{Turns: []llmtest.Turn{{ToolCalls: call("nothing_to_report", `{}`)}, {Text: "Nothing new."}}})
	id, h := addPerson(t, d, "Ada")
	withKey(t, d, id, h)
	p, _ := h.Store.CreatePersona("Wren", "")
	task := addTask(t, h, p.ID, timing.Spec{Daily: "07:30"})
	h.Lock()
	if err := h.RunTaskNow(task.ID); err != nil {
		t.Fatal(err)
	}
	run := endedRun(t, h, task.ID)
	settled(t, func() bool {
		states, err := h.Store.ConversationStates()
		return err == nil && len(states) == 1 && states[0].ID == run && states[0].Outcome == person.RunQuiet
	}, "how the run ended was not recorded")
	if n := taskNotices(t, h); len(n) != 0 {
		t.Fatalf("a run with nothing to report filed a notice: %+v", n)
	}
}
