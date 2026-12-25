// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func picked(t *testing.T, doc string, paths ...string) (string, []string) {
	t.Helper()
	v, ok := parseJSON(doc)
	if !ok {
		t.Fatalf("not read as JSON: %s", doc)
	}
	out, missing := pick(v, paths)
	var b bytes.Buffer
	writeJSON(&b, out)
	return strings.ReplaceAll(b.String(), "\n", ""), missing
}

func TestPickKeepsOnlyTheNamedFields(t *testing.T) {
	const doc = `{"total":2,"runs":[
		{"id":12345678901234567890,"name":"a<b","actor":{"login":"x","url":"u"},"end":null},
		{"id":2,"name":"c","actor":{"login":"y","url":"u"},"tags":["p","q"]}],
		"deps":{"example.com/mod":"v1"}}`
	for _, c := range []struct {
		paths   []string
		want    string
		missing int
	}{
		{[]string{"runs[].name", "total"}, `{"runs":[{"name":"a<b"},{"name":"c"}],"total":2}`, 0},
		{[]string{"runs.id"}, `{"runs":[{"id":12345678901234567890},{"id":2}]}`, 0},
		{[]string{"$.runs[*].actor.login"}, `{"runs":[{"actor":{"login":"x"}},{"actor":{"login":"y"}}]}`, 0},
		{[]string{"runs[].actor", "runs[].actor.login"}, `{"runs":[{"actor":{"login":"x","url":"u"}},{"actor":{"login":"y","url":"u"}}]}`, 0},
		// An item without the field stays, so that the items still count.
		{[]string{"runs[].tags[]"}, `{"runs":[{},{"tags":["p","q"]}]}`, 0},
		{[]string{"runs[].end"}, `{"runs":[{"end":null},{}]}`, 0},
		{[]string{"deps.example.com/mod"}, `{"deps":{"example.com/mod":"v1"}}`, 0},
		{[]string{"total", "runs[].nope", "total.deeper"}, `{"runs":[{},{}],"total":2}`, 2},
	} {
		got, missing := picked(t, doc, c.paths...)
		if got != c.want || len(missing) != c.missing {
			t.Errorf("pick %q\n got %s, missing %q\nwant %s", c.paths, got, missing, c.want)
		}
	}
	if got, _ := picked(t, `[{"a":1,"b":2},{"a":3}]`, "[].a"); got != `[{"a":1},{"a":3}]` {
		t.Errorf("from a list at the top: %s", got)
	}
}

// Every path an outline gives can be picked as it is written.
func TestAnOutlinesPathsCanBePicked(t *testing.T) {
	v, _ := parseJSON(`{"n":1,"runs":[{"name":null,"by":{"login":"x"}},{"name":"ci","tags":["p"],"grid":[[{"z":1}]]}]}`)
	out := outline(v)
	for _, want := range []string{"n: 1\n", "runs: a list of 2\n", `runs[].name: "ci"`, `runs[].by.login: "x"`, "runs[].grid[][].z: 1", `such as "p"`} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not in the outline:\n%s", want, out)
		}
	}
	for l := range strings.Lines(out) {
		path, _, _ := strings.Cut(l, ": ")
		if _, missing := pick(v, []string{path}); len(missing) > 0 {
			t.Errorf("%q is outlined and cannot be picked", path)
		}
	}
}

func TestAnOutlineIsShortWhateverItIsOf(t *testing.T) {
	wide := map[string]any{}
	for i := range 5000 {
		wide[fmt.Sprintf("key-%d", i)] = map[string]any{"v": strings.Repeat("é", 500)}
	}
	deep := any("x")
	for range 5000 {
		deep = []any{map[string]any{"a": deep}}
	}
	for _, v := range []any{wide, deep, []any{wide, wide}, map[string]any{strings.Repeat("k", 10000): 1}} {
		if out := outline(v); len(out) > outlineCap+100 {
			t.Errorf("an outline of %d bytes", len(out))
		}
	}
}

// Many long answers fetched at once come back as outlines that fit in one
// round, and the fields picked from each are read from the same fetch.
func TestWebFetchOutlinesLongJSONAndPicksFromIt(t *testing.T) {
	var runs []map[string]any
	for i := range 20 {
		runs = append(runs, map[string]any{"id": i, "name": "ci", "conclusion": "success",
			"repository": map[string]any{"url": strings.Repeat("u", 10000)}})
	}
	body, _ := json.Marshal(map[string]any{"total_count": 20, "runs": runs})
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/short":
			fmt.Fprint(w, `{"message":"Not Found"}`)
		case "/text":
			fmt.Fprint(w, "plain words")
		default:
			w.Write(body)
		}
	}))
	defer srv.Close()
	tool := WebFetchTool{client: srv.Client()}
	tc := &Context{ResultBudget: 32 * 1024, Conversation: "c1", Origin: "conv:pick"}
	run := func(path string, more map[string]any) string {
		t.Helper()
		args := map[string]any{"url": srv.URL + path}
		for k, v := range more {
			args[k] = v
		}
		res, err := tool.Run(context.Background(), args, tc)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.LLMOutput) > tc.ResultBudget {
			t.Fatalf("%d bytes for a budget of %d", len(res.LLMOutput), tc.ResultBudget)
		}
		return res.LLMOutput
	}

	out := run("/", nil)
	if !strings.Contains(out, `runs[].conclusion: "success"`) || len(out) > outlineCap+500 {
		t.Errorf("not an outline: %d bytes, %s", len(out), clipFor(out))
	}
	out = run("/", map[string]any{"pick": []any{"runs[].name", "runs[].conclusion", "runs[].nope"}})
	if strings.Count(out, `{"conclusion":"success","name":"ci"}`) != 20 || strings.Contains(out, "uuu") {
		t.Errorf("picked: %s", clipFor(out))
	}
	if !strings.Contains(out, "No such field: runs[].nope") {
		t.Errorf("a field that is not there is not named: %s", clipFor(out))
	}
	if hits != 1 {
		t.Errorf("fetched %d times, want once", hits)
	}
	// Fields sent as one string, none of which are there: the outline again.
	if out = run("/", map[string]any{"pick": "a, b"}); !strings.Contains(out, "No such field: a, b") || !strings.Contains(out, "runs[].name") {
		t.Errorf("nothing found: %s", clipFor(out))
	}
	// What is picked can itself be long, and then comes in parts.
	if out = run("/", map[string]any{"pick": []any{"runs"}}); !strings.Contains(out, "same url and pick and start=") {
		t.Errorf("a long pick does not say how to go on: %s", out[len(out)-400:])
	}
	// A short answer is shown whole, also when it lacks what was asked for.
	if out = run("/short", map[string]any{"pick": []any{"runs[].name"}}); !strings.Contains(out, `{"message":"Not Found"}`) {
		t.Errorf("a short answer: %s", out)
	}
	if out = run("/text", map[string]any{"pick": []any{"x"}}); !strings.Contains(out, "not JSON") || !strings.Contains(out, "plain words") {
		t.Errorf("text: %s", out)
	}
	if _, err := tool.Run(context.Background(), map[string]any{"url": srv.URL, "pick": 7.0}, tc); err == nil {
		t.Error("a number was taken for a list of fields")
	}
}

func FuzzPick(f *testing.F) {
	f.Add(`{"a":[{"b.c":1,"b":{"c":null}}]}`, "a[].b.c")
	f.Add(`[[1],{"":{"":2}}]`, "[]..")
	f.Fuzz(func(t *testing.T, doc, path string) {
		v, ok := parseJSON(doc)
		if !ok {
			return
		}
		if out := outline(v); len(out) > outlineCap+100 {
			t.Errorf("an outline of %d bytes", len(out))
		}
		out, _ := pick(v, []string{path})
		var b bytes.Buffer
		writeJSON(&b, out)
		if !json.Valid(b.Bytes()) {
			t.Errorf("picked %q, which is not JSON", b.String())
		}
	})
}
