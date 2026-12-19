// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/celltest"
	"github.com/TaraTheStar/fintan/internal/person"
)

const day = 24 * time.Hour

// A container goes once neither it nor its conversation has been touched
// for 30 days. The conversation stays and its persona is told, once.
func TestAContainerNobodyUsesIsRemoved(t *testing.T) {
	runner := &celltest.Runner{}
	d := openWithCells(t, t.TempDir(), runner)
	id, h := addPerson(t, d, "Ada")
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	now := start
	h.Store.SetClock(func() time.Time { return now })
	ctx := context.Background()
	run := func(c string) string {
		t.Helper()
		res, err := h.shell(c).RunShell(ctx, "true")
		if err != nil {
			t.Fatal(err)
		}
		return res.Note
	}
	there := func(c string) bool {
		_, ok := runner.Containers()[d.opts.Cells.Name(cell.Key{Person: id, Conversation: c})]
		return ok
	}
	look := func(at time.Time) {
		t.Helper()
		if err := h.RemoveUnused(ctx, at); err != nil {
			t.Fatal(err)
		}
	}

	left, talked, files, bare := newConversation(t, h), newConversation(t, h), newConversation(t, h), newConversation(t, h)
	for _, c := range []string{left, talked, files} {
		run(c)
	}
	look(start.Add(30*day - time.Minute))
	if !there(left) {
		t.Fatal("a container was removed before its time")
	}
	// One is still written in, with nothing run; in another its person only
	// looks at the files.
	now = start.Add(20 * day)
	if _, err := h.Store.AppendMessage(talked, person.Message{Role: "user", Content: "still here"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Files(ctx, files, cell.WorkPath); err != nil {
		t.Fatal(err)
	}
	now = start.Add(30*day + time.Minute)
	look(now)
	if there(left) || !there(talked) || !there(files) {
		t.Fatalf("after 30 days: left alone %v, talked in %v, looked at %v", there(left), there(talked), there(files))
	}
	if n := len(runner.Removed()); n != 1 {
		t.Errorf("%d removed, want the one: a conversation with no container has none to remove", n)
	}
	if _, ended, err := h.Store.ConversationPersona(left); err != nil || ended {
		t.Errorf("its conversation: ended %v, %v", ended, err)
	}

	if note := run(left); !strings.Contains(note, "new container") || !strings.Contains(note, "/work is gone") {
		t.Errorf("the first command after: %q", note)
	}
	if note := run(left); note != "" {
		t.Errorf("the second command after: %q", note)
	}
	if note := run(bare); note != "" {
		t.Errorf("a first container is called a new one: %q", note)
	}
	look(now.Add(time.Hour))
	if !there(left) {
		t.Error("the new container went with the old one's date")
	}
}

// Taking containers back from somebody keeps their files until they are
// due to go, and they do go then.
func TestAnUnusedContainerGoesThoughItsPersonHasNoneNow(t *testing.T) {
	runner := &celltest.Runner{}
	d := openWithCells(t, t.TempDir(), runner)
	id, h := addPerson(t, d, "Ada")
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	c := newConversation(t, h)
	if _, err := h.shell(c).RunShell(context.Background(), "true"); err != nil {
		t.Fatal(err)
	}
	if err := d.TakeContainers(id); err != nil {
		t.Fatal(err)
	}
	if err := h.RemoveUnused(context.Background(), time.Now().Add(31*day)); err != nil {
		t.Fatal(err)
	}
	if left := runner.Containers(); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// A container with no use of it written down, as one from before uses were,
// is counted from when it is found.
func TestAContainerFoundAtTheStartIsKeptAsLongAsAnother(t *testing.T) {
	dir, runner := t.TempDir(), &celltest.Runner{}
	d := openWithCells(t, dir, runner)
	id, h := addPerson(t, d, "Ada")
	c := newConversation(t, h)
	runner.Ensure(context.Background(), cell.Spec{Name: d.opts.Cells.Name(cell.Key{Person: id, Conversation: c}), Image: "test", Person: id, Conversation: c})
	d.Close()

	d = openWithCells(t, dir, runner)
	h, err := d.Home(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RemoveUnused(context.Background(), time.Now().Add(29*day)); err != nil || len(runner.Containers()) != 1 {
		t.Errorf("after 29 days: %v, %v", runner.Containers(), err)
	}
	if err := h.RemoveUnused(context.Background(), time.Now().Add(31*day)); err != nil || len(runner.Containers()) != 0 {
		t.Errorf("after 31 days: %v, %v", runner.Containers(), err)
	}
}
