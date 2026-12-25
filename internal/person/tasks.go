// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/timing"
)

// Task is a prompt a persona runs at a time.
//
// It is the one thing in a person's store that instructs a later run, so
// nothing writes one except the page, behind a passkey touch that showed the
// prompt. A persona can only propose (TaskProposal).
type Task struct {
	ID       int64
	Persona  string
	Name     string
	Prompt   string
	Kind     string
	Spec     string
	TZ       string
	NextFire time.Time
	Paused   bool
	// Failures counts runs that failed in a row. It is cleared by a run that
	// finishes.
	Failures  int
	CreatedAt time.Time
	// Code is what the task runs in a container, if anything.
	Code TaskCode
}

// The kinds of code a task runs.
const (
	// CodeScript runs one script, whose text its person approved. The model
	// has no part in what runs: it reads what the script printed.
	CodeScript = "script"
	// CodeShell gives the persona a shell in the run's container.
	CodeShell = "shell"
)

// TaskCode is what a task runs in a container and what that container is
// given. All of it is fixed by the approval that made the task.
type TaskCode struct {
	// Kind is CodeScript, CodeShell, or empty for a task that runs none.
	Kind string
	// Script is the text a script task runs.
	Script string
	// Hosts is every host and port a run's container may reach.
	Hosts []string
	// Keeps says the task has a directory of its own that one run leaves
	// for the next. Without it a run starts with nothing of the last.
	Keeps bool
	// Secrets names the secrets each run is handed as variables. The task
	// holds a copy of each, made by the approval that named it.
	Secrets []string
	// Given is the same secrets with what each is, values left out: which
	// are handed over, and which are logins and for where.
	Given []Secret
	// Missing names those whose secret has been removed since. A task
	// with any runs nothing. It is read from the store and never planned.
	Missing []string
}

const (
	// MaxTaskScript bounds a script's text: an approval has to show all of
	// it, and somebody has to read it.
	MaxTaskScript = 16 << 10
	// MaxTaskHosts is how many hosts one task may be given.
	MaxTaskHosts = 16
)

// plan checks what a task is to run and reads its hosts as the broker
// compares them.
func (c TaskCode) plan() (TaskCode, error) {
	out := TaskCode{Kind: c.Kind, Keeps: c.Keeps, Secrets: c.Secrets}
	switch c.Kind {
	case "":
		if strings.TrimSpace(c.Script) != "" || len(c.Hosts) > 0 || c.Keeps || len(c.Secrets) > 0 {
			return TaskCode{}, refuse("a task that runs no code has no script, no hosts, no directory and no secrets")
		}
		return TaskCode{}, nil
	case CodeScript:
		// The text is kept as written, to the byte: what runs is what was
		// shown.
		out.Script = c.Script
		if strings.TrimSpace(c.Script) == "" {
			return TaskCode{}, refuse("a script task needs its script")
		}
		if len(c.Script) > MaxTaskScript {
			return TaskCode{}, refuse("a script is limited to %d bytes", MaxTaskScript)
		}
		if strings.ContainsRune(c.Script, 0) {
			return TaskCode{}, refuse("a script is text")
		}
	case CodeShell:
		if strings.TrimSpace(c.Script) != "" {
			return TaskCode{}, refuse("a shell task has no script: the persona writes what it runs")
		}
	default:
		return TaskCode{}, refuse("%q is not a kind of task", c.Kind)
	}
	if len(c.Hosts) > MaxTaskHosts {
		return TaskCode{}, refuse("a task may be given %d hosts at most", MaxTaskHosts)
	}
	for _, raw := range c.Hosts {
		h, err := NormalizeHost(raw)
		if err != nil {
			return TaskCode{}, refused(err)
		}
		if !slices.Contains(out.Hosts, h) {
			out.Hosts = append(out.Hosts, h)
		}
	}
	slices.Sort(out.Hosts)
	return out, nil
}

// Shown is every host a run's container reaches, as a person reads them:
// those the task names, and the host of each login it was given.
func (c TaskCode) Shown() []string {
	var out []string
	add := func(h string) {
		if h = ShowHost(h); !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, h := range c.Hosts {
		add(h)
	}
	for _, x := range c.Given {
		if x.Kind != KindVariable {
			add(x.Host)
		}
	}
	return out
}

func (c TaskCode) hostLines() string { return strings.Join(c.Hosts, "\n") }

func hostsFromLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// The bounds on tasks. Every run spends model time the whole household
// shares, and runs with nobody watching.
const (
	// MaxTasks is how many a person may have.
	MaxTasks = 16
	// MaxTaskPrompt bounds a task's prompt.
	MaxTaskPrompt = 4000
	// MinTaskGap is the shortest time between two runs of one task.
	MinTaskGap = 15 * time.Minute
	// MaxTaskFailures is how many runs may fail in a row before the task is
	// paused and its person told.
	MaxTaskFailures = 3
	// MaxTaskRuns is how many runs of a task are kept. Older ones are
	// deleted, which the approval that made the task says.
	MaxTaskRuns = 30
	// MaxProposals is how many proposals may be waiting, and ProposalTTL how
	// long one waits.
	MaxProposals = 8
	ProposalTTL  = 7 * 24 * time.Hour
)

// Location resolves TZ, falling back to the box's own location.
func (t Task) Location() *time.Location {
	if t.TZ == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(t.TZ)
	if err != nil {
		return time.Local
	}
	return loc
}

// Recurrence says when a task runs, the way somebody would say it.
func (t Task) Recurrence() string { return recurrence(t.Kind, t.Spec, t.TZ, t.NextFire) }

func recurrence(kind, spec, tz string, next time.Time) string {
	zone := ""
	if tz != "" {
		zone = " (" + tz + ")"
	}
	switch kind {
	case timing.KindEvery:
		return "every " + spec
	case timing.KindDaily:
		return "every day at " + spec + zone
	case timing.KindCron:
		return "on the schedule " + spec + zone
	default:
		loc := time.Local
		if l, err := time.LoadLocation(tz); tz != "" && err == nil {
			loc = l
		}
		return "once, on " + next.In(loc).Format("Mon 2 Jan 2006 at 15:04 MST")
	}
}

// TaskDraft is a task as it is asked for: by a person on the page, or by a
// persona proposing one.
type TaskDraft struct {
	Persona string
	Name    string
	Prompt  string
	When    timing.Spec
	Code    TaskCode
}

// PlanTask checks a draft and resolves when it first runs. It is the one
// place a task's words and schedule are validated, so the sentence an
// approval shows and the row the approval writes cannot disagree.
func (s *Store) PlanTask(d TaskDraft, now time.Time) (Task, error) {
	if _, err := s.Persona(d.Persona); err != nil {
		return Task{}, err
	}
	name, err := box.CleanName("the task's name", d.Name)
	if err != nil {
		return Task{}, refused(err)
	}
	prompt := strings.TrimSpace(d.Prompt)
	if prompt == "" {
		return Task{}, refuse("a task needs a prompt: what the persona is to do")
	}
	if len(prompt) > MaxTaskPrompt {
		return Task{}, refuse("a task's prompt is limited to %d bytes", MaxTaskPrompt)
	}
	when, err := d.When.Plan(name, now)
	if err != nil {
		return Task{}, refused(err)
	}
	if err := checkGap(when, now, name); err != nil {
		return Task{}, err
	}
	code, err := d.Code.plan()
	if err != nil {
		return Task{}, err
	}
	// Each secret named has to be one this person has. Nothing is opened
	// here: planning is also how an approval is shown.
	named, err := s.NamedSecrets(code.Secrets)
	if err != nil {
		return Task{}, err
	}
	code.Secrets, code.Given = secretNames(named), named
	return Task{
		Persona: d.Persona, Name: name, Prompt: prompt,
		Kind: when.Kind, Spec: when.Spec, TZ: when.TZ, NextFire: when.NextFire, Code: code,
	}, nil
}

// checkGap refuses a schedule that would run more often than MinTaskGap. A
// cron expression can hide a tight burst anywhere in its week, so the fires
// are walked forward rather than read off the first two.
func checkGap(t timing.Timing, now time.Time, what string) error {
	if t.Kind == timing.KindOnce {
		return nil
	}
	loc := time.Local
	if t.TZ != "" {
		if l, err := time.LoadLocation(t.TZ); err == nil {
			loc = l
		}
	}
	prev := t.NextFire
	for i := 0; i < 400; i++ {
		next, err := timing.Advance(timing.Timing{Kind: t.Kind, Spec: t.Spec, NextFire: prev}, loc, prev, what)
		if err != nil {
			return refused(err)
		}
		if next.Sub(prev) < MinTaskGap {
			return refuse("that would run more often than every %d minutes, which is the limit for a task", int(MinTaskGap.Minutes()))
		}
		// A week of fires is enough to see any schedule's pattern.
		if next.Sub(t.NextFire) > 8*24*time.Hour {
			break
		}
		prev = next
	}
	return nil
}

// CreateTask files a planned task.
func (s *Store) CreateTask(t Task) (Task, error) {
	n, err := s.CountTasks()
	if err != nil {
		return Task{}, err
	}
	if n >= MaxTasks {
		return Task{}, refuse("there are already %d tasks, which is the limit; one has to be removed first", n)
	}
	now := s.stamp()
	t.CreatedAt = parseTime(now)
	tx, err := s.db.Begin()
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`INSERT INTO tasks (persona, name, prompt, kind, spec, tz, next_fire, created_at, code, script, hosts, keeps)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.Persona, t.Name, t.Prompt, t.Kind, t.Spec, t.TZ, t.NextFire.UTC().Format(time.RFC3339), now,
		t.Code.Kind, t.Code.Script, t.Code.hostLines(), t.Code.Keeps)
	if err != nil {
		return Task{}, err
	}
	if t.ID, err = res.LastInsertId(); err != nil {
		return Task{}, err
	}
	// The task is left a copy of each secret it names, which is why making
	// one needs its person there.
	if _, err := s.copyTaskSecrets(tx, t.ID, t.Code.Secrets); err != nil {
		return Task{}, err
	}
	return t, tx.Commit()
}

// UpdateTask rewrites a task's name, prompt, schedule and what it runs from
// a planned one, and sets it going again with a clean record.
func (s *Store) UpdateTask(id int64, t Task) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`UPDATE tasks SET name = ?, prompt = ?, kind = ?, spec = ?, tz = ?, next_fire = ?, paused = 0, failures = 0,
		 code = ?, script = ?, hosts = ?, keeps = ? WHERE id = ?`,
		t.Name, t.Prompt, t.Kind, t.Spec, t.TZ, t.NextFire.UTC().Format(time.RFC3339),
		t.Code.Kind, t.Code.Script, t.Code.hostLines(), t.Code.Keeps, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	// The copies are made afresh from the secrets as they now are: this is
	// an approval, and it named them.
	replaced, err := s.copyTaskSecrets(tx, id, t.Code.Secrets)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if replaced {
		s.scrub()
	}
	return nil
}

const taskCols = `id, persona, name, prompt, kind, spec, tz, next_fire, paused, failures, created_at, code, script, hosts, keeps`

func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var next, created, hosts string
	if err := sc.Scan(&t.ID, &t.Persona, &t.Name, &t.Prompt, &t.Kind, &t.Spec, &t.TZ, &next, &t.Paused, &t.Failures, &created,
		&t.Code.Kind, &t.Code.Script, &hosts, &t.Code.Keeps); err != nil {
		return Task{}, err
	}
	t.Code.Hosts = hostsFromLines(hosts)
	t.NextFire, t.CreatedAt = parseTime(next), parseTime(created)
	return t, nil
}

// Tasks lists every task, oldest first.
func (s *Store) Tasks() ([]Task, error) {
	rows, err := s.db.Query(`SELECT ` + taskCols + ` FROM tasks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range out {
		if err := s.fillTaskSecrets(&out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// fillTaskSecrets names what a task is handed, and which of those it has
// lost.
func (s *Store) fillTaskSecrets(t *Task) error {
	if t.Code.Kind == "" {
		return nil
	}
	var err error
	if t.Code.Given, err = s.TaskSecretList(t.ID); err != nil {
		return err
	}
	t.Code.Secrets = secretNames(t.Code.Given)
	t.Code.Missing, err = s.hostList(`SELECT name FROM task_secrets WHERE task = ? AND value IS NULL ORDER BY name`, t.ID)
	return err
}

// Task returns one task by id.
func (s *Store) Task(id int64) (Task, error) {
	t, err := scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	return t, s.fillTaskSecrets(&t)
}

// CountTasks reports how many tasks the person has.
func (s *Store) CountTasks() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM tasks`).Scan(&n)
	return n, err
}

// ArmTask persists a task's next fire.
func (s *Store) ArmTask(id int64, next time.Time) error {
	_, err := s.db.Exec(`UPDATE tasks SET next_fire = ? WHERE id = ?`, next.UTC().Format(time.RFC3339), id)
	return err
}

// PauseTask stops or restarts a task. Restarting clears its failures and
// takes the time it should next run, so a task paused for a month does not
// come back owing a run.
func (s *Store) PauseTask(id int64, paused bool, next time.Time) error {
	var res sql.Result
	var err error
	if paused {
		res, err = s.db.Exec(`UPDATE tasks SET paused = 1 WHERE id = ?`, id)
	} else {
		res, err = s.db.Exec(`UPDATE tasks SET paused = 0, failures = 0, next_fire = ? WHERE id = ?`,
			next.UTC().Format(time.RFC3339), id)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TaskRan records how a run ended and returns the task as it now stands. A
// run that failed counts toward the limit, and the run that reaches it pauses
// the task.
func (s *Store) TaskRan(id int64, ok bool) (Task, error) {
	var err error
	if ok {
		_, err = s.db.Exec(`UPDATE tasks SET failures = 0 WHERE id = ?`, id)
	} else {
		_, err = s.db.Exec(`UPDATE tasks SET failures = failures + 1, paused = (failures + 1 >= ?) OR paused WHERE id = ?`,
			MaxTaskFailures, id)
	}
	if err != nil {
		return Task{}, err
	}
	return s.Task(id)
}

// RemoveTask deletes a task, reporting whether one existed. Its runs stay as
// the finished conversations they are.
func (s *Store) RemoveTask(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM tasks WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	if err := s.dropChanges(s.db, id); err != nil {
		return false, err
	}
	// Its copies of its secrets go with it, and the pages that held them
	// are written over.
	if gone, err := s.db.Exec(`DELETE FROM task_secrets WHERE task = ?`, id); err == nil {
		if n, _ := gone.RowsAffected(); n > 0 {
			s.scrub()
		}
	} else {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---- runs ----

// NewRun opens the conversation one run of a task happens in.
func (s *Store) NewRun(t Task) (Conversation, error) {
	now := s.stamp()
	c := Conversation{ID: box.NewID(), Persona: t.Persona, Title: t.Name, Task: t.ID,
		CreatedAt: parseTime(now), LastActivity: parseTime(now)}
	// A run works with nobody signed in, so it is sealed with a key of its
	// own, which its row keeps sealed to its person. The box holds that key
	// until the caller says the run is over (ForgetWorkingKey).
	s.keys.renewing.Lock()
	defer s.keys.renewing.Unlock()
	keySealed, err := s.newWorkingKey(c.ID)
	if err != nil {
		return Conversation{}, err
	}
	k, err := s.resolve(c.ID, keySealed)
	if err != nil {
		return Conversation{}, err
	}
	title, err := k.seal(c.Title, titleBound(c.ID))
	if err != nil {
		return Conversation{}, err
	}
	if _, err = s.db.Exec(`INSERT INTO conversations (id, persona, title, task, key_sealed, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		c.ID, c.Persona, title, c.Task, keySealed, now); err != nil {
		s.ForgetWorkingKey(c.ID)
		return Conversation{}, err
	}
	return c, nil
}

// How a run of a task ended.
const (
	RunSaid    = "said"    // it had something to tell its person
	RunQuiet   = "quiet"   // it reported nothing, on purpose
	RunFailed  = "failed"  // it did not finish
	RunStopped = "stopped" // its person stopped it
)

// SetRunOutcome records how a run ended.
func (s *Store) SetRunOutcome(conversation, outcome string) error {
	_, err := s.db.Exec(`UPDATE conversations SET outcome = ? WHERE id = ? AND task > 0`, outcome, conversation)
	return err
}

// ConversationTask reports which task a conversation is a run of, or zero for
// an ordinary conversation.
func (s *Store) ConversationTask(id string) (int64, error) {
	var task int64
	err := s.db.QueryRow(`SELECT task FROM conversations WHERE id = ?`, id).Scan(&task)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return task, err
}

// StaleRuns returns the runs of a task past the newest MaxTaskRuns, for the
// caller to delete.
func (s *Store) StaleRuns(task int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT id FROM conversations WHERE task = ? ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?`,
		task, MaxTaskRuns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// LastReply returns the newest thing the persona said in a conversation, or
// "" if it said nothing.
func (s *Store) LastReply(conversation string) (string, error) {
	var id int64
	var text stored
	var keySealed []byte
	err := s.db.QueryRow(`SELECT m.id, m.content, c.key_sealed FROM messages m JOIN conversations c ON c.id = m.conversation
		WHERE m.conversation = ? AND m.role = 'assistant' AND m.content <> '' AND m.compaction = 0
		ORDER BY m.id DESC LIMIT 1`, conversation).Scan(&id, &text, &keySealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	k, err := s.resolve(conversation, keySealed)
	if err != nil {
		return "", err
	}
	return k.open(text, messageBound(conversation, id, "content"))
}

// ---- proposals ----

// TaskProposal is a task a persona suggested. It does nothing until its
// person approves it.
type TaskProposal struct {
	ID           int64
	Persona      string
	Conversation string
	Name         string
	Prompt       string
	When         timing.Spec
	Code         TaskCode
	CreatedAt    time.Time
	ExpiresAt    time.Time
	// Task is the task this would change, or 0 for a new one, and basis what
	// that task was when the change was proposed (Fits).
	Task  int64
	basis string
}

// Draft is the proposal as the task it would become.
func (p TaskProposal) Draft() TaskDraft {
	return TaskDraft{Persona: p.Persona, Name: p.Name, Prompt: p.Prompt, When: p.When, Code: p.Code}
}

// ProposeTask files a proposal after checking that it could become a task.
// A relative delay is pinned to its instant here: "in two hours" is from when
// the persona said it, not from when its person gets round to approving.
func (s *Store) ProposeTask(d TaskDraft, conversation string, now time.Time) (TaskProposal, error) {
	t, err := s.PlanTask(d, now)
	if err != nil {
		return TaskProposal{}, err
	}
	return s.fileProposal(t, d.When, 0, "", conversation, now)
}

// fileProposal files a planned task as a proposal: a new one, or what the
// task it names would become.
func (s *Store) fileProposal(t Task, when timing.Spec, task int64, basis, conversation string, now time.Time) (TaskProposal, error) {
	if _, err := s.db.Exec(`DELETE FROM task_proposals WHERE expires_at <= ?`, now.UTC().Format(time.RFC3339)); err != nil {
		return TaskProposal{}, err
	}
	var n int
	// A change already waiting for the same task is about to be replaced.
	if err := s.db.QueryRow(`SELECT count(*) FROM task_proposals WHERE task = 0 OR task <> ?`, task).Scan(&n); err != nil {
		return TaskProposal{}, err
	}
	if n >= MaxProposals {
		return TaskProposal{}, refuse("%d proposed tasks are already waiting for your person, which is the limit", n)
	}
	if when.In != "" {
		when.In, when.At = "", t.NextFire.UTC().Format(time.RFC3339)
	}
	p := TaskProposal{Persona: t.Persona, Conversation: conversation, Name: t.Name, Prompt: t.Prompt, When: when, Code: t.Code,
		CreatedAt: now, ExpiresAt: now.Add(ProposalTTL), Task: task, basis: basis}
	// What a persona proposed is what was said in a conversation, so it is
	// sealed as that is. The row is made first: its words are bound to its
	// id.
	k := s.sealer()
	tx, err := s.db.Begin()
	if err != nil {
		return TaskProposal{}, err
	}
	defer tx.Rollback()
	if err := s.dropChanges(tx, task); err != nil {
		return TaskProposal{}, err
	}
	res, err := tx.Exec(
		`INSERT INTO task_proposals (persona, conversation, name, prompt, every, daily, cron, at, tz, created_at, expires_at, code, hosts, keeps, secrets, task, basis)
		 VALUES (?, ?, '', '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.Persona, p.Conversation, when.Every, when.Daily, when.Cron, when.At, when.TZ,
		now.UTC().Format(time.RFC3339), p.ExpiresAt.UTC().Format(time.RFC3339), p.Code.Kind, p.Code.hostLines(), p.Code.Keeps,
		strings.Join(p.Code.Secrets, "\n"), p.Task, p.basis)
	if err != nil {
		return TaskProposal{}, err
	}
	if p.ID, err = res.LastInsertId(); err != nil {
		return TaskProposal{}, err
	}
	name, err := k.seal(p.Name, proposalBound(p.ID, "name"))
	if err != nil {
		return TaskProposal{}, err
	}
	prompt, err := k.seal(p.Prompt, proposalBound(p.ID, "prompt"))
	if err != nil {
		return TaskProposal{}, err
	}
	script, err := k.seal(p.Code.Script, proposalBound(p.ID, "script"))
	if err != nil {
		return TaskProposal{}, err
	}
	if _, err := tx.Exec(`UPDATE task_proposals SET name = ?, prompt = ?, script = ? WHERE id = ?`, name, prompt, script, p.ID); err != nil {
		return TaskProposal{}, err
	}
	return p, tx.Commit()
}

const proposalCols = `id, persona, conversation, name, prompt, every, daily, cron, at, tz, created_at, expires_at, code, script, hosts, keeps, secrets, task, basis`

func (k sealer) scanProposal(sc interface{ Scan(...any) error }) (TaskProposal, error) {
	var p TaskProposal
	var created, expires, hosts, secrets string
	var name, prompt, script stored
	if err := sc.Scan(&p.ID, &p.Persona, &p.Conversation, &name, &prompt,
		&p.When.Every, &p.When.Daily, &p.When.Cron, &p.When.At, &p.When.TZ, &created, &expires,
		&p.Code.Kind, &script, &hosts, &p.Code.Keeps, &secrets, &p.Task, &p.basis); err != nil {
		return TaskProposal{}, err
	}
	p.Code.Hosts, p.Code.Secrets = hostsFromLines(hosts), hostsFromLines(secrets)
	var err error
	if p.Name, err = k.open(name, proposalBound(p.ID, "name")); err != nil {
		return TaskProposal{}, err
	}
	if p.Prompt, err = k.open(prompt, proposalBound(p.ID, "prompt")); err != nil {
		return TaskProposal{}, err
	}
	if p.Code.Script, err = k.open(script, proposalBound(p.ID, "script")); err != nil {
		return TaskProposal{}, err
	}
	p.CreatedAt, p.ExpiresAt = parseTime(created), parseTime(expires)
	return p, nil
}

// Proposals lists the proposals still waiting, oldest first.
func (s *Store) Proposals() ([]TaskProposal, error) {
	rows, err := s.db.Query(`SELECT `+proposalCols+` FROM task_proposals WHERE expires_at > ? ORDER BY id`, s.stamp())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	k := s.sealer()
	var out []TaskProposal
	for rows.Next() {
		p, err := k.scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Proposal returns one waiting proposal by id.
func (s *Store) Proposal(id int64) (TaskProposal, error) {
	p, err := s.sealer().scanProposal(s.db.QueryRow(`SELECT `+proposalCols+` FROM task_proposals WHERE id = ? AND expires_at > ?`, id, s.stamp()))
	if errors.Is(err, sql.ErrNoRows) {
		return TaskProposal{}, ErrNotFound
	}
	return p, err
}

// ProposalNotice records which notice told a proposal's person about it.
func (s *Store) ProposalNotice(id, notice int64) error {
	_, err := s.db.Exec(`UPDATE task_proposals SET notice = ? WHERE id = ?`, notice, id)
	return err
}

// dropChanges deletes any change waiting for a task, and marks the notice
// about it read: the task is gone, or a newer change takes its place.
func (s *Store) dropChanges(db interface {
	Exec(string, ...any) (sql.Result, error)
}, task int64) error {
	if task == 0 {
		return nil
	}
	if _, err := db.Exec(`UPDATE notices SET read_at = ? WHERE read_at IS NULL AND id IN (SELECT notice FROM task_proposals WHERE task = ?)`,
		s.stamp(), task); err != nil {
		return err
	}
	_, err := db.Exec(`DELETE FROM task_proposals WHERE task = ?`, task)
	return err
}

// DropProposal deletes a proposal: it was approved, or its person declined.
// Either way they have dealt with it, so the notice about it is marked read.
func (s *Store) DropProposal(id int64) (bool, error) {
	if _, err := s.db.Exec(`UPDATE notices SET read_at = ? WHERE read_at IS NULL AND id = (SELECT notice FROM task_proposals WHERE id = ?)`,
		s.stamp(), id); err != nil {
		return false, err
	}
	res, err := s.db.Exec(`DELETE FROM task_proposals WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
