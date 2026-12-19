// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// Reminders is the reminder seam: through it a tool may file a reminder, read
// the pending ones, and cancel one, and can do nothing else. It is narrow
// because the implementation holds a person's store and the driver, and
// handing either to the tool surface would walk the whole store back in
// behind a field named after something smaller.
//
// It takes and returns person.Reminder, which is a row value with no reach.
type Reminders interface {
	// Set files a reminder and arms it. now is the caller's clock, so a test
	// and a daemon agree about when "in two hours" is.
	Set(r person.Reminder, now time.Time) (person.Reminder, error)
	// List returns the pending reminders, soonest first.
	List() ([]person.Reminder, error)
	// Cancel drops one by id, reporting whether it existed.
	Cancel(id int64) (bool, error)
}

// RemindToolName is the tool's name, shared with the prompt that describes it.
const RemindToolName = "remind"

// RemindTool is how a reminder gets set.
//
// **It carries a literal body and no prompt, and that is the whole of why a
// persona may reach it without an approval.** Anything that instructs a
// future run needs a person's passkey touch, because an injected instruction
// that can schedule itself re-establishes itself tomorrow morning with nobody
// in the path to refuse it. A reminder has no prompt and no run: nothing it
// holds can instruct anything later. Any field that changed that would put
// it behind the touch.
//
// Where it goes is not the model's to choose. A due reminder becomes a notice
// in its person's own store, shown to the devices that may see the persona it
// was set under.
type RemindTool struct{}

func (RemindTool) Name() string { return RemindToolName }

func (RemindTool) Description() string {
	return "Arrange for your person to be told something later: a reminder, an alarm, a nudge. " +
		"This is the tool for \"remind me in two hours\", \"wake me at 6\", \"every morning tell me to take the pills\": " +
		"the words you pass are delivered verbatim at the time you name, with nothing run and nothing summarised in between. " +
		"Use `list` to see what is already arranged and `cancel` to drop one."
}

func (RemindTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"set", "list", "cancel"},
				"description": "set a new reminder (the default), list the pending ones, or cancel one by id",
			},
			"body": map[string]any{
				"type":        "string",
				"description": "What to say, in the words the person used. Delivered exactly as written; nothing rewrites it",
			},
			"title": map[string]any{
				"type":        "string",
				"description": "Optional one-line heading; defaults to \"Reminder\"",
			},
			"in": map[string]any{
				"type":        "string",
				"description": "Fire once after a delay: \"20m\", \"2h\", \"3d\", \"2w\"",
			},
			"at": map[string]any{
				"type":        "string",
				"description": "Fire once at a moment: \"2026-08-04T09:00\" (read in `tz`), or a full RFC 3339 timestamp",
			},
			"daily": map[string]any{
				"type":        "string",
				"description": "Fire every day at a wall-clock time: \"07:30\"",
			},
			"every": map[string]any{
				"type":        "string",
				"description": "Fire on an interval: \"90m\", \"1d\"",
			},
			"cron": map[string]any{
				"type":        "string",
				"description": "Fire on a cron expression, for anything the simpler forms cannot say: \"0 9 * * mon-fri\"",
			},
			"tz": map[string]any{
				"type": "string",
				"description": "IANA zone the wall clock of `at`, `daily` or `cron` is read in, such as \"America/Toronto\". " +
					"Pass it whenever they name a zone; without it the box's own is used, which may not be theirs",
			},
			"id": map[string]any{
				"type":        "integer",
				"description": "Which reminder to cancel (from `list`)",
			},
		},
	}
}

func (t RemindTool) Run(ctx context.Context, args map[string]any, tc *Context) (Result, error) {
	if tc == nil || tc.Reminders == nil {
		// Not an error, for the same reason a remember with nowhere to write
		// is not: the model should learn it plainly and stop.
		return Result{LLMOutput: "This box keeps no reminders; nothing was arranged."}, nil
	}
	action, _ := args["action"].(string)
	switch action {
	case "", "set":
		return t.set(args, tc)
	case "list":
		return t.list(tc)
	case "cancel":
		return t.cancel(args, tc)
	default:
		return Result{}, fmt.Errorf("action %q is not one of set, list, cancel", action)
	}
}

func (t RemindTool) set(args map[string]any, tc *Context) (Result, error) {
	body := strings.TrimSpace(str(args, "body"))
	if body == "" {
		return Result{}, fmt.Errorf("a reminder needs a body: the words to deliver")
	}
	spec := timing.Spec{
		In:    strings.TrimSpace(str(args, "in")),
		At:    strings.TrimSpace(str(args, "at")),
		Daily: strings.TrimSpace(str(args, "daily")),
		Every: strings.TrimSpace(str(args, "every")),
		Cron:  strings.TrimSpace(str(args, "cron")),
		TZ:    strings.TrimSpace(str(args, "tz")),
	}
	now := tc.Now()
	// Resolved by the timing package's own code, including the halves nobody
	// rewrites correctly twice: a one-shot pinned at authoring rather than
	// re-derived, and a daily time that keeps its wall clock across a
	// daylight-saving transition.
	when, err := spec.Plan("this reminder", now)
	if err != nil {
		return Result{}, err
	}
	title := oneLine(str(args, "title"))
	if len(title) > maxReminderTitle {
		title = strings.ToValidUTF8(title[:maxReminderTitle], "")
	}
	if title == "" {
		title = "Reminder"
	}
	r, err := tc.Reminders.Set(person.Reminder{
		Persona:      tc.Persona,
		Conversation: tc.Conversation,
		Body:         body,
		Title:        title,
		Kind:         when.Kind,
		Spec:         when.Spec,
		TZ:           when.TZ,
		NextFire:     when.NextFire,
	}, now)
	if err != nil {
		return Result{}, err
	}
	return Result{LLMOutput: fmt.Sprintf("Arranged (#%d): %s, at %s.", r.ID, r.Recurrence(),
		r.NextFire.In(r.Location()).Format("Mon 2 Jan 15:04 MST"))}, nil
}

// maxReminderTitle bounds the heading a notice is shown under.
const maxReminderTitle = 120

func (t RemindTool) list(tc *Context) (Result, error) {
	rs, err := tc.Reminders.List()
	if err != nil {
		return Result{}, err
	}
	if len(rs) == 0 {
		return Result{LLMOutput: "Nothing is arranged."}, nil
	}
	lines := make([]string, 0, len(rs))
	for _, r := range rs {
		lines = append(lines, fmt.Sprintf("#%d %s — %s (%s)", r.ID,
			r.NextFire.In(r.Location()).Format("Mon 2 Jan 15:04 MST"), r.Body, r.Recurrence()))
	}
	return Result{LLMOutput: strings.Join(lines, "\n")}, nil
}

func (t RemindTool) cancel(args map[string]any, tc *Context) (Result, error) {
	id, ok := intArg(args, "id")
	if !ok {
		return Result{}, fmt.Errorf("cancelling needs the reminder's id; call with action \"list\" to see them")
	}
	found, err := tc.Reminders.Cancel(id)
	if err != nil {
		return Result{}, err
	}
	if !found {
		// Not an error: a reminder that already fired is gone, and the honest
		// answer is that there is nothing to cancel.
		return Result{LLMOutput: fmt.Sprintf("There is no reminder #%d; it may have already arrived.", id)}, nil
	}
	return Result{LLMOutput: fmt.Sprintf("Cancelled #%d.", id)}, nil
}

// oneLine folds a heading onto one line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// str reads an optional string argument, treating a wrong type as absent. The
// arguments arrive from a model, and a number where a string belongs should
// read as "name a timing" rather than as a type error.
func str(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

// intArg reads an integer argument out of decoded JSON, where every number is
// a float64, and tolerates the model that sent it as a string.
func intArg(args map[string]any, key string) (int64, bool) {
	switch v := args[key].(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case string:
		var n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(v, "#")), "%d", &n); err == nil {
			return n, true
		}
	}
	return 0, false
}
