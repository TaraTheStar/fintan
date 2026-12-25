// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFindReturnsThePassageAndWhereItIs(t *testing.T) {
	filler := strings.Repeat("Nothing of note is said here.\n\n", 200)
	text := "# Guide\n\n" + filler + "## Limits\n\nA field has a **default\nlimit** of 40.\n\n" + filler + "### Default limit\n\nIt can be raised.\n\n" + filler
	out := find(text, []string{"Default Limit"}, 0, 20000)
	for _, want := range []string{"2 places have", "under “Limits”", "limit** of 40.", "It can be raised."} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Nothing of note") {
		t.Errorf("a paragraph beside the match came with it:\n%s", out)
	}
	// Reading on from the place given begins at the passage.
	for _, m := range regexp.MustCompile(`--- start=(\d+)`).FindAllStringSubmatch(out, -1) {
		at, _ := strconv.Atoi(m[1])
		if !strings.HasPrefix(text[at:], "A field") && !strings.HasPrefix(text[at:], "### Default") {
			t.Errorf("start=%d is at %q", at, clipFor(text[at:]))
		}
	}
}

func TestFindFallsBackToWordsThatAreApart(t *testing.T) {
	text := "One line.\n\nThe timeout for a request is ten seconds.\n\nA request."
	out := find(text, []string{"request timeout"}, 0, 20000)
	if !strings.Contains(out, "not together") || !strings.Contains(out, "ten seconds") || strings.Contains(out, "One line") {
		t.Errorf("got:\n%s", out)
	}
	out = find("# A\n\ntext\n\n## B\n\nmore", []string{"absent"}, 0, 20000)
	if !strings.Contains(out, "Nothing on this page") || !strings.Contains(out, "B (start=11)") {
		t.Errorf("a miss does not say so and list the headings:\n%s", out)
	}
}

// Every place is reached by following start, and none twice.
func TestFindGoesThroughManyPlacesInTurn(t *testing.T) {
	var b strings.Builder
	for i := range 300 {
		fmt.Fprintf(&b, "Entry %d mentions the widget. %s\n\n", i, strings.Repeat("More. ", 20))
	}
	seen := map[string]int{}
	start, calls := 0, 0
	for ; calls < 100; calls++ {
		out := find(b.String(), []string{"widget"}, start, 20000)
		if len(out) > findCap+1000 {
			t.Fatalf("%d bytes", len(out))
		}
		for _, m := range regexp.MustCompile(`Entry (\d+) `).FindAllStringSubmatch(out, -1) {
			seen[m[1]]++
		}
		m := regexp.MustCompile(`and start=(\d+)`).FindStringSubmatch(out)
		if m == nil {
			break
		}
		start, _ = strconv.Atoi(m[1])
	}
	if len(seen) != 300 {
		t.Errorf("%d of 300 places were shown in %d calls", len(seen), calls+1)
	}
	for e, n := range seen {
		if n != 1 {
			t.Errorf("entry %s was shown %d times", e, n)
		}
	}
	if out := find(b.String(), []string{"widget"}, b.Len()-1, 20000); !strings.Contains(out, "found 300 times before") {
		t.Errorf("past the last place: %s", out)
	}
}

func TestHeadingsAreNotTakenFromCode(t *testing.T) {
	h := headingsOf("# One\n\n```sh\n# a comment\n```\n\n#tag\n\n## Two\ntext")
	if len(h) != 2 || h[0].text != "One" || h[1].text != "Two" || h[1].level != 2 {
		t.Errorf("headings = %+v", h)
	}
	var many headings
	for i := range 500 {
		many = append(many, heading{i, 1 + min(i%50, 1), "Section"})
	}
	if out := listHeadings(many, headingsCap); out == "" || len(out) > headingsCap || strings.Contains(out, "\n  Section") {
		t.Errorf("a long list is not brought down to its upper level: %d bytes", len(out))
	}
}

func TestWebFetchFindsInALongPage(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/json" {
			fmt.Fprintf(w, `{"items":[%s{"name":"needle","size":3}]}`, strings.Repeat(`{"name":"hay","size":1},`, 5000))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><main><h1>Manual</h1>`)
		for i := range 300 {
			fmt.Fprintf(w, `<h2>Chapter %d</h2><p>%s</p>`, i, strings.Repeat("Words go here. ", 30))
		}
		fmt.Fprint(w, `<h2>Last</h2><p>The needle is here.</p></main></body></html>`)
	}))
	defer srv.Close()
	tool := WebFetchTool{client: srv.Client()}
	run := func(budget int, path string, more map[string]any) string {
		t.Helper()
		args := map[string]any{"url": srv.URL + path}
		for k, v := range more {
			args[k] = v
		}
		res, err := tool.Run(context.Background(), args, &Context{ResultBudget: budget, Conversation: "c1", Origin: fmt.Sprintf("conv:find%d", budget)})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.LLMOutput) > budget {
			t.Fatalf("%d bytes for a budget of %d", len(res.LLMOutput), budget)
		}
		return res.LLMOutput
	}
	for _, budget := range []int{3000, 32 * 1024} {
		hits = 0
		if out := run(budget, "/", nil); !strings.Contains(out, "headings") || !strings.Contains(out, "Manual (start=0)") {
			t.Errorf("the first part does not list the headings: %s", clipFor(out))
		}
		out := run(budget, "/", map[string]any{"find": []any{"needle"}})
		if !strings.Contains(out, "The needle is here.") || !strings.Contains(out, "under “Last”") || len(out) > 1000 {
			t.Errorf("found: %d bytes, %s", len(out), out)
		}
		if hits != 1 {
			t.Errorf("fetched %d times, want once", hits)
		}
		// JSON is searched as it is, or as what was picked from it.
		if out = run(budget, "/json", map[string]any{"find": "needle"}); !strings.Contains(out, `"needle","size":3`) {
			t.Errorf("in JSON: %s", clipFor(out))
		}
		if out = run(budget, "/json", map[string]any{"find": "needle", "pick": []any{"items[].name"}}); !strings.Contains(out, `{"name":"needle"}`) || strings.Contains(out, "size\"") {
			t.Errorf("in what was picked: %s", clipFor(out))
		}
	}
	if _, err := tool.Run(context.Background(), map[string]any{"url": srv.URL, "find": 7.0}, nil); err == nil {
		t.Error("a number was taken for a phrase")
	}
}

func FuzzFind(f *testing.F) {
	f.Add("# A\n\nsome *bold* words\n\n```\n# x\n```", "bold words", 0)
	f.Add(strings.Repeat("é", 2000)+"x"+strings.Repeat("é", 2000), "x", 3)
	f.Fuzz(func(t *testing.T, text, phrase string, start int) {
		phrases, err := findArg(map[string]any{"find": []any{phrase}})
		if err != nil || len(phrases) == 0 || !utf8.ValidString(text) || !utf8.ValidString(phrase) || start < 0 {
			return
		}
		out := find(text, phrases, start, 5000)
		if len(out) > 5000+1500 {
			t.Errorf("%d bytes", len(out))
		}
		if !utf8.ValidString(out) {
			t.Error("a character was split")
		}
	})
}
