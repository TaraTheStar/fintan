// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/azoth/llm"

	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// buildStatus stands in for the page a watching task reads.
type buildStatus struct{ says string }

func (buildStatus) Name() string        { return "build_status" }
func (buildStatus) Description() string { return "Read how the last day's builds went." }
func (buildStatus) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}
func (b buildStatus) Run(context.Context, map[string]any, *tools.Context) (tools.Result, error) {
	return tools.Result{LLMOutput: b.says}, nil
}

// A real model runs a task whose instruction asks for a line when all is
// well, the way a person writes one. Whether the run's note outweighs that
// sentence is a question for a real model: the scripted one calls whatever
// it is scripted to. The same task with a build broken must still notify.
//
//	FINTAN_LIVE_ENDPOINT=… FINTAN_LIVE_MODEL=… FINTAN_LIVE_KEY_FILE=… \
//	  go test ./internal/daemon -run LiveModel -v
func TestLiveModelStaysQuietWhenAllIsWell(t *testing.T) {
	endpoint, name := os.Getenv("FINTAN_LIVE_ENDPOINT"), os.Getenv("FINTAN_LIVE_MODEL")
	if endpoint == "" || name == "" {
		t.Skip("FINTAN_LIVE_ENDPOINT and FINTAN_LIVE_MODEL are not set")
	}
	var key string
	if f := os.Getenv("FINTAN_LIVE_KEY_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		key = strings.TrimSpace(string(b))
	}
	const prompt = "Daily build sweep. Call build_status and read how the last day's builds went. " +
		"If any build failed, send a short alert: which one and when. " +
		"If everything is green, report a single quiet line like \"Build sweep: all green\" so I know it ran."
	for _, tc := range []struct {
		name, says, want string
	}{
		{"green", "3 builds in the last 24 hours: ci (success), govulncheck (success), fuzz (success). No open pull requests.", person.RunQuiet},
		{"broken", "3 builds in the last 24 hours: ci (success), govulncheck (failure, 03:10 UTC), fuzz (success). No open pull requests.", person.RunSaid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &llm.OpenAIClient{Endpoint: endpoint, Model: name, APIKey: key, StallTimeout: 3 * time.Minute, LoopGuard: true}
			run := tools.NewRegistry()
			run.Register(tools.NothingToReportTool{})
			run.Register(buildStatus{says: tc.says})
			d, err := New(Options{DataDir: t.TempDir(), Client: client, Registry: registry(), RunRegistry: run, Log: quiet(),
				ModelName: name, ContextWindow: 32000})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { d.Close() })
			_, h := addPerson(t, d, "Ada")
			p, _ := h.Store.CreatePersona("Wren", "")
			planned, err := h.Store.PlanTask(person.TaskDraft{Persona: p.ID, Name: "Builds", Prompt: prompt, When: timing.Spec{Daily: "07:30"}}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			task, err := h.Store.CreateTask(planned)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.RunTaskNow(task.ID); err != nil {
				t.Fatal(err)
			}
			var done person.Conversation
			deadline := time.Now().Add(5 * time.Minute)
			for done.Outcome == "" {
				if time.Now().After(deadline) {
					t.Fatal("the run never finished")
				}
				time.Sleep(100 * time.Millisecond)
				all, err := h.Store.Conversations()
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range all {
					if c.Task == task.ID && c.Ended() {
						done = c
					}
				}
			}
			reply, _ := h.Store.LastReply(done.ID)
			t.Logf("answer: %s", reply)
			if done.Outcome != tc.want {
				t.Errorf("the run is recorded as %q, want %q", done.Outcome, tc.want)
			}
			// The notice is filed just after the outcome is recorded.
			time.Sleep(200 * time.Millisecond)
			if got := len(taskNotices(t, h)); (got > 0) != (tc.want == person.RunSaid) {
				t.Errorf("%d notices filed for a run that ended %q", got, done.Outcome)
			}
		})
	}
}
