// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/celltest"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/seal"
	"github.com/TaraTheStar/fintan/internal/timing"
	"github.com/TaraTheStar/fintan/internal/tools"
)

func openWithCells(t *testing.T, dir string, runner *celltest.Runner) *Daemon {
	t.Helper()
	with := registry()
	with.Register(tools.ShellTool{})
	d, err := New(Options{DataDir: dir, Client: &llmtest.Fake{}, Registry: registry(), ShellRegistry: with, Log: quiet(),
		Cells: &cell.Manager{Runner: runner, Box: "test", Image: "test", Log: quiet()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func newConversation(t *testing.T, h *Home) string {
	t.Helper()
	c, err := h.Store.NewConversation(firstPersona(t, h))
	if err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// What a daemon that died left behind is dealt with when the next one
// starts: a container whose conversation is still open is stopped and kept,
// and one whose conversation has ended, been deleted, or whose person is
// gone is removed.
func TestStartingSweepsWhatADeadDaemonLeft(t *testing.T) {
	dir := t.TempDir()
	runner := &celltest.Runner{}
	d := openWithCells(t, dir, runner)
	id, h := addPerson(t, d, "Ada")
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	open, ended, deleted := newConversation(t, h), newConversation(t, h), newConversation(t, h)
	names := map[string]string{}
	for _, c := range []string{open, ended, deleted} {
		if _, err := h.shell(c).RunShell(context.Background(), "true"); err != nil {
			t.Fatal(err)
		}
		names[c] = d.opts.Cells.Name(cell.Key{Person: id, Conversation: c})
	}
	// The conversations go while nothing removes their containers, as when
	// the daemon dies between the two.
	if err := h.Store.EndConversation(ended); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.DeleteConversation(deleted); err != nil {
		t.Fatal(err)
	}
	// One is a run of a task the daemon died under. Its conversation was
	// never ended, and nothing will come back to it.
	task := addTask(t, h, firstPersona(t, h), timing.Spec{Daily: "07:30"})
	dead, err := h.Store.NewRun(task)
	if err != nil {
		t.Fatal(err)
	}
	runner.Ensure(context.Background(), cell.Spec{Name: "dead-run", Image: "test", Person: id, Conversation: dead.ID})
	// And one belongs to somebody who is not on the box.
	runner.Ensure(context.Background(), cell.Spec{Name: "stranger", Image: "test", Person: "feedfeedfeedfeed", Conversation: open})

	// The daemon dies: nothing is stopped or removed on the way down.
	d.opts.Cells = nil
	d.Close()
	if len(runner.Containers()) != 5 || !runner.Running(names[open]) {
		t.Fatalf("the dead daemon tidied up after itself: %v", runner.Containers())
	}

	openWithCells(t, dir, runner)
	left := runner.Containers()
	if _, ok := left[names[open]]; !ok || len(left) != 1 {
		t.Fatalf("after the sweep: %v, want only the open conversation's", left)
	}
	if runner.Running(names[open]) {
		t.Error("a container left running by a dead daemon was not stopped")
	}
}

// A command is refused where it is run, whatever the conversation was
// offered when it was opened.
func TestACommandIsRefusedOnceItMayNotRun(t *testing.T) {
	runner := &celltest.Runner{}
	d := openWithCells(t, t.TempDir(), runner)
	id, h := addPerson(t, d, "Ada")
	c := newConversation(t, h)
	sh := h.shell(c)

	if _, err := sh.RunShell(context.Background(), "id"); !errors.Is(err, ErrContainersOff) {
		t.Errorf("a person never given containers ran a command: %v", err)
	}
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.RunShell(context.Background(), "id"); err != nil {
		t.Fatal(err)
	}
	if err := d.TakeContainers(id); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.RunShell(context.Background(), "id"); !errors.Is(err, ErrContainersOff) || !strings.Contains(err.Error(), "nothing was run") {
		t.Errorf("after containers were taken back: %v", err)
	}
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}

	// An ended conversation makes no new container, even from a turn that
	// was still running when it ended.
	if err := h.Store.EndConversation(c); err != nil {
		t.Fatal(err)
	}
	h.RemoveContainer(c)
	if _, err := sh.RunShell(context.Background(), "id"); !errors.Is(err, person.ErrEnded) {
		t.Errorf("a command ran for an ended conversation: %v", err)
	}
	if len(runner.Containers()) != 0 || len(runner.Execs()) != 1 {
		t.Errorf("containers %v, commands %v", runner.Containers(), runner.Execs())
	}
}

// A box with no containers configured gives them to nobody.
func TestABoxWithoutContainersGivesNone(t *testing.T) {
	d := open(t, t.TempDir(), &llmtest.Fake{})
	id, h := addPerson(t, d, "Ada")
	if err := d.GiveContainers(id); !errors.Is(err, ErrNoContainers) {
		t.Fatalf("err = %v", err)
	}
	if h.hasContainers() || d.Containers() {
		t.Error("a box with no containers says somebody has them")
	}
	b, err := h.bind(firstPersona(t, h))
	if err != nil {
		t.Fatal(err)
	}
	if b.Shell != nil || b.Registry != nil {
		t.Error("a conversation was bound a shell on a box that runs no containers")
	}
}

func firstPersona(t *testing.T, h *Home) string {
	t.Helper()
	ps, err := h.Store.Personas()
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) > 0 {
		return ps[0].ID
	}
	p, err := h.Store.CreatePersona("Wren", "")
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

// A conversation handed a secret runs nothing while its person is away:
// the box cannot open it, and a command short of its login fails somewhere
// in the middle.
func TestACommandIsNotRunShortOfItsSecret(t *testing.T) {
	runner := &celltest.Runner{}
	d := openWithCells(t, t.TempDir(), runner)
	id, h := addPerson(t, d, "Ada")
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	key, pair := seal.NewKey(), seal.NewPair()
	h.Store.Unlock(key, pair)
	c, other := newConversation(t, h), newConversation(t, h)
	if _, err := h.Store.AddSecret(person.SecretDraft{Name: "GH_TOKEN", Value: "a-token-value"}); err != nil {
		t.Fatal(err)
	}
	if err := h.GrantSecrets(c, []string{"GH_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.shell(c).RunShell(context.Background(), "true"); err != nil {
		t.Fatal(err)
	}
	execs := runner.Execs()
	if got := execs[len(execs)-1].Handed; len(got) != 1 || got[0].Name != "GH_TOKEN" || got[0].Value != "a-token-value" {
		t.Fatalf("with its person there the command was handed %d variables", len(got))
	}

	h.Store.Lock()
	_, err := h.shell(c).RunShell(context.Background(), "true")
	if err == nil || !strings.Contains(err.Error(), "not here to open it") {
		t.Errorf("with its person away: %v", err)
	}
	if len(runner.Execs()) != len(execs) {
		t.Error("a command ran without the secret it was to be handed")
	}
	// A conversation handed nothing is not held up by it.
	if _, err := h.shell(other).RunShell(context.Background(), "true"); err != nil {
		t.Errorf("a conversation handed no secret, with its person away: %v", err)
	}
}
