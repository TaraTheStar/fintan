// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type heldEarlier []EarlierMessage

func (h heldEarlier) Gone() ([]EarlierMessage, error) { return h, nil }
func (h heldEarlier) Message(n int64) (EarlierMessage, error) {
	for _, m := range h {
		if m.Number == n {
			return m, nil
		}
	}
	return EarlierMessage{}, errors.New("none")
}

func rereadRun(t *testing.T, tc *Context, args map[string]any) string {
	t.Helper()
	res, err := RereadTool{}.Run(context.Background(), args, tc)
	if err != nil {
		t.Fatal(err)
	}
	return res.LLMOutput
}

func TestRereadComesInPartsThatJoinUp(t *testing.T) {
	var b strings.Builder
	for i := range 900 {
		fmt.Fprintf(&b, "línea %d\n", i)
	}
	whole := b.String()
	tc := &Context{ResultBudget: 4000, Earlier: heldEarlier{{Number: 7, Who: "you", At: time.Now(), Text: whole}}}
	got, start := "", 0
	for range 20 {
		out := rereadRun(t, tc, map[string]any{"message": float64(7), "start": float64(start)})
		if len(out) > tc.ResultBudget {
			t.Fatalf("a part is %d bytes, over the budget of %d", len(out), tc.ResultBudget)
		}
		_, part, _ := strings.Cut(out, "]\n\n")
		part, note, more := strings.Cut(part, "\n\n[Bytes ")
		got += part
		if !more {
			break
		}
		if _, err := fmt.Sscanf(note[strings.Index(note, "start="):], "start=%d", &start); err != nil {
			t.Fatal(err)
		}
	}
	if got != whole {
		t.Errorf("the parts come to %d bytes, want the %d there were", len(got), len(whole))
	}
}

func TestRereadShowsTheNewestFirstAndSaysWhatItLeftOut(t *testing.T) {
	var held heldEarlier
	for i := range 40 {
		held = append(held, EarlierMessage{Number: int64(i + 1), Who: "you", At: time.Now(), Text: fmt.Sprintf("heron %d", i+1)})
	}
	tc := &Context{Earlier: held}
	out := rereadRun(t, tc, map[string]any{"find": "heron"})
	if !strings.Contains(out, "40 places") || !strings.Contains(out, "heron 40") || strings.Contains(out, "heron 1\n") || !strings.Contains(out, "[32 more are not shown") {
		t.Errorf("said %q", out)
	}
	if out := rereadRun(t, tc, map[string]any{"find": "ostrich"}); !strings.HasPrefix(out, "[Nothing that has left") {
		t.Errorf("a miss said %q", out)
	}
	for _, args := range []map[string]any{{}, {"find": "heron", "message": float64(1)}, {"message": float64(99)}, {"message": float64(1), "start": float64(500)}} {
		if _, err := (RereadTool{}).Run(context.Background(), args, tc); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if out := rereadRun(t, &Context{}, map[string]any{"find": "heron"}); !strings.HasPrefix(out, "Nothing has left") {
		t.Errorf("without the seam it said %q", out)
	}
}

// A command can print what is not text, and what it printed is kept as it
// was.
func TestRereadOfWhatIsNotText(t *testing.T) {
	junk := strings.Repeat("\x80", 5000)
	tc := &Context{ResultBudget: 4000, Earlier: heldEarlier{{Number: 1, Who: "you", At: time.Now(), Text: junk}}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if out, err := (RereadTool{}).Run(context.Background(), map[string]any{"message": float64(1)}, tc); err != nil || !strings.Contains(out.LLMOutput, "start=3000.]") {
			t.Errorf("read whole: %q, %v", out.LLMOutput, err)
		}
		if out, err := (RereadTool{}).Run(context.Background(), map[string]any{"find": "two words"}, tc); err != nil || !strings.HasPrefix(out.LLMOutput, "[Nothing that has left") {
			t.Errorf("searched: %q, %v", out.LLMOutput, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("it never finished")
	}
}
