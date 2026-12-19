// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/TaraTheStar/azoth/llm"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/celltest"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/picture"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// Only a conversation that keeps things, on a model that can see, is offered
// a way to look at a picture again.
func TestWhoIsOfferedLook(t *testing.T) {
	for name, tc := range map[string]struct {
		vision, disposable, want bool
	}{
		"one that can see":    {vision: true, want: true},
		"one that cannot":     {},
		"a disposable one":    {vision: true, disposable: true},
		"a disposable, blind": {disposable: true},
	} {
		t.Run(name, func(t *testing.T) {
			model := &llmtest.Fake{}
			reg := registry()
			reg.Register(tools.LookTool{})
			d, err := New(Options{DataDir: t.TempDir(), Client: model, Registry: reg, Log: quiet(), Vision: tc.vision})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { d.Close() })
			_, h := addPerson(t, d, "Ada")
			p, _ := h.Store.CreatePersona("Wren", "")
			conv, err := h.Store.NewConversation(p.ID)
			if tc.disposable {
				conv, err = h.Store.NewDisposableConversation(p.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Submit(conv.ID, "hello"); err != nil {
				t.Fatal(err)
			}
			waitIdle(t, h, conv.ID)
			if got := slices.Contains(model.Offered[0], "look"); got != tc.want {
				t.Errorf("look offered: %v, want %v (%s)", got, tc.want, model.Offered[0])
			}
		})
	}
}

func aPicture(t *testing.T, w, h int) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(m, m.Bounds(), image.NewUniform(color.RGBA{200, 40, 40, 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, m); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func lookAt(file string) llmtest.Turn {
	return llmtest.Turn{ToolCalls: call("look", `{"file": `+strconv.Quote(file)+`}`)}
}

// lookingWithCells is a box whose people may have containers and whose model
// can see.
func lookingWithCells(t *testing.T, model *llmtest.Fake, runner cell.Runner) *Daemon {
	t.Helper()
	with, run, runWith := registry(), tools.NewRegistry(), tools.NewRegistry()
	with.Register(tools.ShellTool{})
	with.Register(tools.LookTool{Files: true})
	run.Register(tools.RecallTool{})
	for _, l := range run.List() {
		runWith.Register(l)
	}
	runWith.Register(tools.ShellTool{})
	runWith.Register(tools.LookTool{Files: true})
	reg := registry()
	reg.Register(tools.LookTool{})
	d, err := New(Options{DataDir: t.TempDir(), Client: model, Registry: reg, ShellRegistry: with, RunRegistry: run, RunShellRegistry: runWith,
		Log: quiet(), Vision: true, Cells: &cell.Manager{Runner: runner, Box: "test", Image: "docker.io/library/alpine:3", Log: quiet()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// images is how many pictures a request holds.
func images(msgs []llm.Message) int {
	n := 0
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Type == "image" {
				n++
			}
		}
	}
	return n
}

func TestAPersonaLooksAtAFileInItsContainer(t *testing.T) {
	model := &llmtest.Fake{}
	runner := &celltest.Runner{}
	d := lookingWithCells(t, model, runner)
	id, h := addPerson(t, d, "Ada")
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	conv := newConversation(t, h)
	put := func(name string, b []byte) {
		t.Helper()
		if _, err := h.Attach(context.Background(), conv, name, bytes.NewReader(b)); err != nil {
			t.Fatal(err)
		}
	}
	put("chart.png", aPicture(t, 300, 200))
	put("notes.txt", []byte("not a picture"))
	put("huge.png", append(aPicture(t, 10, 10), make([]byte, picture.MaxUpload)...))

	model.Turns = []llmtest.Turn{
		lookAt("chart.png"), lookAt("/work/notes.txt"), lookAt("/work/huge.png"), lookAt("/etc/passwd"), lookAt("../etc/passwd"), lookAt("/work/none.png"),
		{Text: "a red chart"},
	}
	if err := h.Submit(conv, "what did you draw?"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, h, conv)
	if len(model.Requests) != 7 {
		t.Fatalf("the model was asked %d times", len(model.Requests))
	}
	for i, want := range []string{"Opened.", "not a picture this box can read", "too large", "a file is under /work or /keep", "a file is under /work or /keep", "No such file"} {
		req := model.Requests[i+1]
		var m llm.Message
		for _, x := range req {
			if x.Role == "tool" {
				m = x
			}
		}
		if !strings.Contains(m.Content, want) {
			t.Errorf("look %d came back as %q, want %q", i+1, m.Content, want)
		}
		if n := images(req); n != 1 {
			t.Errorf("after look %d the model is shown %d pictures, want the first alone", i+1, n)
		}
	}
	// What is kept is the box's copy, with where it was, and the page is
	// told of it.
	p, jpeg, err := h.Store.Picture(conv, 1)
	if err != nil || p.Origin != "/work/chart.png" || p.Width != 300 || !bytes.HasPrefix(jpeg, []byte{0xff, 0xd8}) {
		t.Errorf("kept %+v, %d bytes, %v", p, len(jpeg), err)
	}
	tr, _, err := h.Store.Transcript(conv, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	shown := 0
	for _, m := range tr {
		shown += len(m.Pictures)
	}
	if shown != 1 {
		t.Errorf("the page is shown %d pictures", shown)
	}

	// Taken back, containers are closed to this too, in a conversation that
	// was opened while they were there.
	sh := h.shell(conv).(tools.FileReader)
	if err := d.TakeContainers(id); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.ReadFile(context.Background(), "/work/chart.png", 1<<20); !errors.Is(err, ErrContainersOff) {
		t.Errorf("after containers were taken back: %v", err)
	}
	if err := d.GiveContainers(id); err != nil {
		t.Fatal(err)
	}
	if err := h.Store.EndConversation(conv); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.ReadFile(context.Background(), "/work/chart.png", 1<<20); !errors.Is(err, person.ErrEnded) {
		t.Errorf("after the conversation ended: %v", err)
	}
}
