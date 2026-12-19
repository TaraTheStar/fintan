// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/azoth/llm"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/celltest"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// pictureFiles is every picture a box has on its disk.
func pictureFiles(t *testing.T, d *Daemon) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(d.opts.DataDir, "people", "*", "pictures", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func taskWith(t *testing.T, h *Home, code person.TaskCode) person.Task {
	t.Helper()
	planned, err := h.Store.PlanTask(person.TaskDraft{Persona: firstPersona(t, h), Name: "Pots", Prompt: "Draw the pot and say how it looks.",
		When: timing.Spec{Daily: "07:30"}, Code: code}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.Store.CreateTask(planned)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// looksInARun has a shell task draw a picture and look at it while its
// person is away, and follows the picture until it is gone.
func looksInARun(t *testing.T, runner cell.Runner) {
	draw := "echo " + base64.StdEncoding.EncodeToString(aPicture(t, 120, 80)) + " | base64 -d > pot.png"
	model := &llmtest.Fake{Turns: []llmtest.Turn{{ToolCalls: call("shell", `{"command": "`+draw+`"}`)}, lookAt("pot.png"), {Text: "It is red."}}}
	d := lookingWithCells(t, model, runner)
	id, h := addPerson(t, d, "Ada")
	secret := withKey(t, d, id, h)
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	task := taskWith(t, h, person.TaskCode{Kind: person.CodeShell})
	h.Lock()
	if err := h.RunTaskNow(task.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for len(taskNotices(t, h)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the run did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	run := endedRun(t, h, task.ID)

	if !slices.Contains(model.Offered[0], "look") || !strings.Contains(model.Requests[0][0].Content, "`look` shows you a picture in that container") {
		t.Errorf("the run was offered %v", model.Offered[0])
	}
	if n := images(model.Requests[len(model.Requests)-1]); n != 1 {
		t.Fatalf("the model was shown %d pictures: %+v", n, model.Requests[len(model.Requests)-1])
	}

	// Once the run is over nobody opens it but its person.
	settled(t, func() bool {
		_, _, err := h.Store.Picture(run, 1)
		return errors.Is(err, person.ErrLocked)
	}, "the box can still open a finished run's picture with its person away")
	files := pictureFiles(t, d)
	if len(files) != 1 {
		t.Fatalf("pictures on the disk: %v", files)
	}
	if raw, err := os.ReadFile(files[0]); err != nil || bytes.HasPrefix(raw, []byte{0xff, 0xd8}) {
		t.Errorf("the picture lies in the clear: %v", err)
	}
	if held := onDisk(t, d.opts.DataDir, "pot.png"); len(held) != 0 {
		t.Errorf("where the picture came from is readable in %v", held)
	}
	if lock := offer(t, h, deviceOf(t, d, id), secret); lock != LockNone {
		t.Fatalf("unlocking: %q", lock)
	}
	p, jpeg, err := h.Store.Picture(run, 1)
	if err != nil || p.Origin != "/work/pot.png" || p.Width != 120 || !bytes.HasPrefix(jpeg, []byte{0xff, 0xd8}) {
		t.Errorf("for its person it is %+v, %v", p, err)
	}

	// It goes with its run, as the oldest runs of a task do by themselves.
	if err := h.Delete(run); err != nil {
		t.Fatal(err)
	}
	if files := pictureFiles(t, d); len(files) != 0 {
		t.Errorf("after the run was deleted: %v", files)
	}
}

func TestAShellTasksRunLooksAtWhatItMade(t *testing.T) {
	runner := &celltest.Runner{}
	runner.Reply = func(name, command string) cell.Result {
		if encoded, ok := strings.CutPrefix(command, "echo "); ok {
			b, _ := base64.StdEncoding.DecodeString(strings.Fields(encoded)[0])
			runner.Put(context.Background(), name, "/work/pot.png", bytes.NewReader(b))
		}
		return cell.Result{}
	}
	looksInARun(t, runner)
}

// The same with podman, started only when asked for.
func TestRealShellTasksRunLooksAtWhatItMade(t *testing.T) {
	if os.Getenv("FINTAN_TEST_PODMAN") == "" {
		t.Skip("set FINTAN_TEST_PODMAN=1 to start containers")
	}
	var b [4]byte
	rand.Read(b[:])
	p := &cell.Podman{Box: "test" + hex.EncodeToString(b[:])}
	t.Cleanup(func() {
		left, err := p.List(context.Background())
		if err != nil || len(left) != 0 {
			t.Errorf("left on the machine after the test: %+v, %v", left, err)
		}
		for _, in := range left {
			p.Remove(context.Background(), in.Name)
		}
	})
	looksInARun(t, p)
}

// A script's run, and one of a task that runs no code, are not offered it.
func TestOtherRunsAreNotOfferedLook(t *testing.T) {
	for name, code := range map[string]person.TaskCode{"a script": {Kind: person.CodeScript, Script: "true"}, "no code": {}} {
		t.Run(name, func(t *testing.T) {
			model := &llmtest.Fake{Turns: []llmtest.Turn{lookAt("pot.png"), {Text: "no"}}}
			d := lookingWithCells(t, model, &celltest.Runner{})
			id, h := addPerson(t, d, "Ada")
			if err := d.GiveContainers(id); err != nil {
				t.Fatal(err)
			}
			task := taskWith(t, h, code)
			if err := h.RunTaskNow(task.ID); err != nil {
				t.Fatal(err)
			}
			runs(t, h, task.ID, 1)
			if slices.Contains(model.Offered[0], "look") || strings.Contains(model.Requests[0][0].Content, "`look` shows you a picture in that container") {
				t.Errorf("offered %v", model.Offered[0])
			}
			last := model.Requests[len(model.Requests)-1]
			if m := last[len(last)-1]; images(last) != 0 || !slices.ContainsFunc(last, func(x llm.Message) bool { return strings.Contains(x.Content, `no such tool "look"`) }) {
				t.Errorf("asked for all the same: %+v", m)
			}
		})
	}
}
