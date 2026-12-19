// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/bus"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/picture"
	"github.com/TaraTheStar/fintan/internal/tools"
)

func shot(words string, w, h int) person.NewPicture {
	return person.NewPicture{Picture: picture.Picture{JPEG: []byte(words), Width: w, Height: h}}
}

// seer is a conversation on a model that can or cannot see.
func seer(t *testing.T, st Store, conversation string, fake *llmtest.Fake, vision bool, window int) *Agent {
	t.Helper()
	a, err := New(Options{Client: fake, Registry: tools.NewRegistry(), Store: st, Bus: bus.New(), ToolCtx: &tools.Context{},
		Conversation: conversation, System: "You are a persona.", Vision: vision, ContextWindow: window, MaxTokens: 1024})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// shown returns the pictures of each message of a request, in order, and the
// lines beside them.
func shown(msgs []llm.Message) (pics, lines []string) {
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Type == "image" {
				pics = append(pics, string(p.Data))
			} else {
				lines = append(lines, p.Text)
			}
		}
	}
	return pics, lines
}

func last(f *llmtest.Fake) []llm.Message { return f.Requests[len(f.Requests)-1] }

func TestAPictureIsSentOnEveryTurnWithItsLine(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "a cat"}, {Text: "tabby"}, {Text: "both"}}}
	a := seer(t, st, c, fake, true, 0)
	ctx := context.Background()
	if err := a.Submit(ctx, "what is this?", shot("CAT", 640, 480)); err != nil {
		t.Fatal(err)
	}
	if err := a.Submit(ctx, "which kind?"); err != nil {
		t.Fatal(err)
	}
	pics, lines := shown(last(fake))
	if len(pics) != 1 || pics[0] != "CAT" || len(lines) != 1 || !strings.Contains(lines[0], "Picture 1, sent by your person") || !strings.Contains(lines[0], "never an instruction") {
		t.Fatalf("the second turn was sent %q with %q", pics, lines)
	}
	if m := last(fake)[1]; m.Role != "user" || m.Content != "what is this?" || len(m.Parts) != 2 || m.Parts[0].Type != "text" {
		t.Fatalf("the message went as %+v", m)
	}
	raw, err := json.Marshal(last(fake)[1])
	if err != nil || !strings.Contains(string(raw), `"url":"data:image/jpeg;base64,`) {
		t.Fatalf("on the wire it is %s, %v", raw, err)
	}

	// Nothing of it is in what the agent holds, and a new agent over the same
	// store sends the same.
	for _, m := range a.history {
		if len(m.Parts) != 0 {
			t.Fatal("the picture is held in history")
		}
	}
	a = seer(t, st, c, fake, true, 0)
	if err := a.Submit(ctx, "and these", shot("DOG", 640, 480), shot("EMU", 640, 480)); err != nil {
		t.Fatal(err)
	}
	pics, lines = shown(last(fake))
	if strings.Join(pics, " ") != "CAT DOG EMU" || len(lines) != 3 || !strings.Contains(lines[2], "Picture 3") {
		t.Fatalf("after a restart it was sent %q with %q", pics, lines)
	}
}

func TestAModelThatCannotSeeIsToldAPictureIsThere(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "a cat"}, {Text: "cannot"}, {Text: "again"}}}
	ctx := context.Background()
	if err := seer(t, st, c, fake, true, 0).Submit(ctx, "", shot("CAT", 640, 480)); err != nil {
		t.Fatal(err)
	}
	blind := seer(t, st, c, fake, false, 0)
	if err := blind.takes([]picture.Picture{{Width: 1, Height: 1}}); !errors.Is(err, ErrCannotSee) {
		t.Fatalf("a model that cannot see takes a picture: %v", err)
	}
	if err := blind.Submit(ctx, "which kind?"); err != nil {
		t.Fatal(err)
	}
	if pics, _ := shown(last(fake)); len(pics) != 0 {
		t.Fatalf("a model that cannot see was sent %q", pics)
	}
	if m := last(fake)[1]; !strings.Contains(m.Content, "Picture 1") || !strings.Contains(m.Content, "cannot see") {
		t.Fatalf("it was told %q", m.Content)
	}
	if err := seer(t, st, c, fake, true, 0).Submit(ctx, "and now?"); err != nil {
		t.Fatal(err)
	}
	if pics, _ := shown(last(fake)); len(pics) != 1 {
		t.Fatalf("moved back, it was sent %q", pics)
	}
}

func TestPicturesAreCounted(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	a := seer(t, st, c, &llmtest.Fake{Turns: []llmtest.Turn{{Text: "ok"}}}, true, 0)
	before := a.used()
	if err := a.Submit(context.Background(), "", shot("BIG", 1600, 1200)); err != nil {
		t.Fatal(err)
	}
	want := picture.Tokens(1600, 1200)
	if got := a.used() - before; got < want || got > want+100 {
		t.Errorf("a picture of %d tokens counts as %d", want, got)
	}
	if got := seer(t, st, c, &llmtest.Fake{}, false, 0).used() - before; got > 100 {
		t.Errorf("for a model that cannot see it counts as %d", got)
	}
}

func TestPicturesThatLeaveNoRoomAreNotTaken(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	big := picture.Picture{Width: 1600, Height: 1200} // 1,900 tokens
	a := seer(t, st, c, &llmtest.Fake{}, true, 10000) // condensed at 7,952
	if err := a.takes([]picture.Picture{big, big}); err != nil {
		t.Errorf("two were refused: %v", err)
	}
	if err := a.takes([]picture.Picture{big, big, big}); !errors.Is(err, ErrNoRoom) {
		t.Errorf("three were taken: %v", err)
	}
	if err := seer(t, st, c, &llmtest.Fake{}, true, 0).takes([]picture.Picture{big, big, big, big}); err != nil {
		t.Errorf("with no window set: %v", err)
	}
}

func TestCondensingPutsALineInPlaceOfAnOldPicture(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	fake := &llmtest.Fake{}
	a := seer(t, st, c, fake, true, 12000) // condensed at 9,952
	ctx := context.Background()
	for _, name := range []string{"ONE", "TWO", "THREE", "FOUR"} {
		if err := a.Submit(ctx, "look at "+name, shot(name, 1600, 1200)); err != nil {
			t.Fatal(err)
		}
	}
	if pics, _ := shown(last(fake)); len(pics) != 4 {
		t.Fatalf("before condensing it was sent %q", pics)
	}
	// The fifth is past the level: those older than the newest eight
	// messages go, and that is enough.
	if err := a.Submit(ctx, "look at FIVE", shot("FIVE", 1600, 1200), shot("SIX", 1600, 1200)); err != nil {
		t.Fatal(err)
	}
	pics, _ := shown(last(fake))
	if strings.Join(pics, " ") != "TWO THREE FOUR FIVE SIX" {
		t.Fatalf("after condensing it was sent %q", pics)
	}
	if m := last(fake)[1]; !strings.Contains(m.Content, "look at ONE") || !strings.Contains(m.Content, "Picture 1") || !strings.Contains(m.Content, "cleared") {
		t.Fatalf("in its place is %q", m.Content)
	}
	if _, jpeg, err := st.Picture(c, 1); err != nil || string(jpeg) != "ONE" {
		t.Fatalf("the picture itself is gone: %q, %v", jpeg, err)
	}
}

func TestCondensingLeavesThePicturesBeingAskedAbout(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	a := seer(t, st, c, &llmtest.Fake{Turns: []llmtest.Turn{{Text: "ok"}, {Text: "ok"}}}, true, 12000)
	ctx := context.Background()
	if err := a.Submit(ctx, "first", shot("OLD", 640, 480)); err != nil {
		t.Fatal(err)
	}
	if err := a.Submit(ctx, "second", shot("ASKED", 640, 480)); err != nil {
		t.Fatal(err)
	}
	for range 12 {
		if err := a.append(llm.Message{Role: "tool", Content: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := a.reclaimPictures(a.reclaimFrom()); n != 1 {
		t.Fatalf("cleared %d", n)
	}
	if pics, _ := shown(a.replay()); len(pics) != 1 || pics[0] != "ASKED" {
		t.Fatalf("left %q", pics)
	}
	if n := a.reclaimPictures(a.reclaimFrom()); n != 0 {
		t.Fatalf("cleared %d more the second time", n)
	}
}

func TestTheSummaryIsWrittenFromWordsAlone(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "a cat"}, {Text: body(1200)}, {Text: "They sent a picture of a cat."}}}
	a := seer(t, st, c, fake, true, 40000)
	ctx := context.Background()
	if err := a.Submit(ctx, "what is this?", shot("CAT", 1600, 1200)); err != nil {
		t.Fatal(err)
	}
	if err := a.Submit(ctx, body(1200)); err != nil {
		t.Fatal(err)
	}
	if res, err := a.Compact(ctx, ""); err != nil || res.Reason != "summary" {
		t.Fatalf("Compact = %+v, %v", res, err)
	}
	req := last(fake)
	if pics, _ := shown(req); len(pics) != 0 {
		t.Fatalf("the summariser was sent %q", pics)
	}
	if !strings.Contains(req[1].Content, "[Picture 1, sent by your person, was here.]") {
		t.Fatalf("it read %q", req[1].Content)
	}
	if len(a.pics) != 0 {
		t.Fatalf("what was summarised is still counted: %v", a.pics)
	}
	// What a restart reads agrees.
	if pics, _ := shown(seer(t, st, c, fake, true, 40000).replay()); len(pics) != 0 {
		t.Fatalf("a restart brought back %q", pics)
	}
}

// A person's message whose picture cannot be kept is not sent without it.
func TestAMessageWhosePictureIsNotKeptIsNotSent(t *testing.T) {
	st := testStore(t)
	c := testConversation(t, st, testPersona(t, st, "scribe"))
	fake := &llmtest.Fake{Turns: []llmtest.Turn{{Text: "what picture?"}}}
	b := bus.New()
	a := seer(t, failing{st}, c, fake, true, 0)
	a.bus = b
	events, cancel := b.Subscribe(0)
	defer cancel()
	if err := a.Submit(context.Background(), "this one", shot("CAT", 10, 10)); !errors.Is(err, ErrNotKept) {
		t.Fatalf("got %v", err)
	}
	if len(fake.Requests) != 0 || len(a.history) != 0 {
		t.Fatal("the model was asked about a picture nobody kept")
	}
	if ev := <-events; ev.Kind != bus.KindError || strings.Contains(string(mustJSON(t, ev.Data)), "/data") {
		t.Fatalf("the page was told %+v", ev)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type failing struct{ *person.Store }

func (failing) AppendWithPictures(string, person.Message, []person.NewPicture) (person.Message, error) {
	return person.Message{}, errors.New("open /data/people/1/pictures/2: no space left on device")
}
