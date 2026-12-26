// SPDX-License-Identifier: AGPL-3.0-or-later

// Package daemon is the box at run time: the box store, the model every
// conversation shares, and one Home per person.
//
// A Home is the unit of separation. It holds one person's store, one event
// bus, one set of live conversations and one reminder driver, each built
// from that person's directory and nothing else. Nothing in this package
// holds state that accumulates across people: the daemon has no memory of
// its own.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"golang.org/x/crypto/ssh"

	"github.com/TaraTheStar/fintan/internal/agent"
	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/bus"
	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/push"
	"github.com/TaraTheStar/fintan/internal/reminders"
	"github.com/TaraTheStar/fintan/internal/seal"
	"github.com/TaraTheStar/fintan/internal/timing"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// Event kinds this package publishes beyond the conversation loop's own.
const (
	// KindNotice is a notice that has just been filed: a reminder came due.
	// Its data is a NoticeEvent.
	KindNotice = "notice"
	// KindWaiting says a turn is queued behind somebody else's. It says the
	// persona is busy and never who with.
	KindWaiting = "waiting"
)

// NoticeEvent is the data of a KindNotice event. It carries its persona so
// the stream to a narrowed device can leave it out.
type NoticeEvent struct {
	ID           int64  `json:"id"`
	Persona      string `json:"persona"`
	Conversation string `json:"conversation,omitempty"`
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	Body         string `json:"body"`
}

// Options configures New.
type Options struct {
	// DataDir holds box.db and people/<id>/.
	DataDir string
	// Client is the model. It is wrapped here so that one call runs at a time
	// across the whole box.
	Client llm.ChatClient
	// Registry is the tool set every conversation is offered.
	Registry *tools.Registry
	// WebSearch reports whether Registry includes web search, for the line
	// that tells a persona so.
	WebSearch bool
	// RunRegistry is the smaller tool set a run of a task is offered. nil
	// means a run has no tools.
	RunRegistry   *tools.Registry
	ContextWindow int
	MaxTokens     int
	CompactAt     int
	// Vision says the default model can see pictures.
	Vision bool
	// ModelName and ModelLabel are the default model's name at the endpoint
	// and what the page calls it; Client reaches it and ContextWindow is
	// its window.
	ModelName  string
	ModelLabel string
	// Others are further models at the same endpoint, which a person may
	// choose for a conversation. Each brings its own Client.
	Others []Model
	Log    *slog.Logger
	Clock  timing.Clock // nil → the real clock
	// HostKey asks an SSH server which key it proves itself with. nil
	// means this box runs no containers, and so has no use for one.
	HostKey func(ctx context.Context, target string) (ssh.PublicKey, error)
	// Cells runs code in containers. nil means this box runs none, and
	// nobody can be given them.
	Cells *cell.Manager
	// ShellRegistry is Registry with the shell added: what a conversation is
	// offered when its person has containers.
	ShellRegistry *tools.Registry
	// RunShellRegistry is RunRegistry with the shell added: what a run of
	// a task approved with a shell is offered. It has no way to ask for a
	// host.
	RunShellRegistry *tools.Registry
	// ShellTimeout bounds one command. Zero leaves the tool's own.
	ShellTimeout time.Duration
	// LinkClient fetches outside calendars. nil → the guarded client, which
	// is what every box gets; the field is how a test reaches its own server.
	LinkClient *http.Client
	// PushClient posts to browsers' push services. nil → the guarded
	// client, as for LinkClient.
	PushClient *http.Client
}

// Daemon is the running box.
type Daemon struct {
	Box *box.Store

	opts   Options
	client llm.ChatClient
	// models is every model offered, the default first, each behind the
	// same one-at-a-time queue.
	models []Model
	log    *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	closed bool
	homes  map[string]*Home
	// turns tracks conversation turns in flight, so Close can wait for them
	// before the stores under them are closed.
	turns sync.WaitGroup

	// pusher sends a pointer to each notice to the browsers that asked;
	// pushes are those on their way, and pushSlots bounds them.
	pusher    *push.Sender
	pushes    sync.WaitGroup
	pushSlots chan struct{}

	closeOnce sync.Once
	closeErr  error
}

// New opens the box store and every person's Home, arming their reminders. A
// reminder is a row, not a timer, so one for a single time that came due
// while the box was down is delivered here on the way back up. One that
// repeats is not: it waits for its next time (reminders.Driver).
func New(o Options) (*Daemon, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Clock == nil {
		o.Clock = timing.RealClock{}
	}
	st, err := box.Open(filepath.Join(o.DataDir, "box.db"))
	if err != nil {
		return nil, err
	}
	pusher, err := newPusher(st, o)
	if err != nil {
		st.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := &Daemon{
		Box:       st,
		opts:      o,
		pusher:    pusher,
		pushSlots: make(chan struct{}, pushAtOnce),
		// One model call at a time across the household. People take turns:
		// the pool is first come, first served, and each person may have
		// only a few turns in it (MaxTurnsPerPerson), so nobody waits behind
		// more than that many of anybody else's replies.
		client: &queued{client: o.Client, pool: llm.NewPoolNamed("model", 1, 0)},
		log:    o.Log,
		ctx:    ctx,
		cancel: cancel,
		homes:  map[string]*Home{},
	}
	if o.Cells != nil {
		o.Cells.Allowed = d.allowed
	}
	label := o.ModelLabel
	if label == "" {
		label = o.ModelName
	}
	d.models = []Model{{Name: o.ModelName, Label: label, ContextWindow: o.ContextWindow, CompactAt: o.CompactAt, Vision: o.Vision, Default: true, Client: d.client}}
	pool := d.client.(*queued).pool
	for _, m := range o.Others {
		if m.Label == "" {
			m.Label = m.Name
		}
		m.Default = false
		m.Client = &queued{client: m.Client, pool: pool}
		d.models = append(d.models, m)
	}
	people, err := st.People()
	if err != nil {
		d.Close()
		return nil, err
	}
	for _, p := range people {
		if _, err := d.Home(p.ID); err != nil {
			d.Close()
			return nil, fmt.Errorf("open %s's store: %w", p.Name, err)
		}
	}
	if o.Cells != nil {
		d.sweepContainers()
	}
	return d, nil
}

// Close stops every reminder, waits for turns in flight, and closes the
// stores.
func (d *Daemon) Close() error {
	d.closeOnce.Do(func() { d.closeErr = d.close() })
	return d.closeErr
}

func (d *Daemon) close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.cancel()
	d.turns.Wait()
	d.pushes.Wait()
	if d.opts.Cells != nil {
		d.opts.Cells.Close()
	}
	d.mu.Lock()
	homes := d.homes
	d.homes = map[string]*Home{}
	d.mu.Unlock()
	var first error
	for _, h := range homes {
		h.reminders.Stop()
		h.alerts.Stop()
		h.loops.Wait()
		if err := h.Store.Close(); err != nil && first == nil {
			first = err
		}
	}
	if err := d.Box.Close(); err != nil && first == nil {
		first = err
	}
	return first
}

// Done is closed when the box starts shutting down, so a long-lived stream
// can end rather than hold shutdown open.
func (d *Daemon) Done() <-chan struct{} { return d.ctx.Done() }

// WebSearch reports whether personas have web search.
func (d *Daemon) WebSearch() bool { return d.opts.WebSearch }

// personDir is where a person's directory is. The id is hex by construction
// (box.NewID), and it is checked again here because it becomes a path: an id
// that reached this function from anywhere else must not be able to name a
// directory outside people/.
func (d *Daemon) personDir(id string) (string, error) {
	if id == "" || len(id) > 64 {
		return "", fmt.Errorf("bad person id")
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return "", fmt.Errorf("bad person id")
		}
	}
	return filepath.Join(d.opts.DataDir, "people", id), nil
}

// Home returns one person's live state, opening their directory on first
// use. The person must exist in the box store: a Home is never opened for an
// id nobody holds.
func (d *Daemon) Home(personID string) (*Home, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if h, ok := d.homes[personID]; ok {
		return h, nil
	}
	if d.closed {
		return nil, ErrShutdown
	}
	p, err := d.Box.Person(personID)
	if err != nil {
		return nil, err
	}
	dir, err := d.personDir(personID)
	if err != nil {
		return nil, err
	}
	st, err := person.Open(dir)
	if err != nil {
		return nil, err
	}
	// A person with a key has what they say sealed with it, whether or not
	// the box holds the key at the moment. It never does on the way up.
	switch keys, err := d.Box.PersonKeys(personID); {
	case err == nil:
		public, err := seal.ParsePublic(keys.PublicKey)
		if err != nil {
			st.Close()
			return nil, fmt.Errorf("the public half of a person's key pair: %w", err)
		}
		st.Seals(public)
	case !errors.Is(err, box.ErrNotFound):
		st.Close()
		return nil, err
	}
	// Event numbers start from the wall clock, so they keep growing across a
	// restart and an open page goes on accepting them.
	h := &Home{Store: st, Bus: bus.NewFrom(uint64(time.Now().UnixMilli())), daemon: d, person: p.ID, personName: p.Name,
		busy: map[string]context.CancelFunc{}, runs: map[string]context.CancelFunc{}, quiet: map[string]bool{}, code: map[string]*taskRun{},
		taskWake: make(chan struct{}, 1), runNow: make(chan int64, 16)}
	h.reminders = &reminders.Driver{Store: st, Deliver: h.deliver, Clock: d.opts.Clock, Log: d.log}
	h.alerts = &reminders.Driver{Store: alertQueue{h}, Deliver: h.deliverAlert, Clock: d.opts.Clock, Log: d.log}
	h.Live = agent.NewLive(agent.LiveOptions{
		Options: agent.Options{
			Client:        d.client,
			Registry:      d.opts.Registry,
			Store:         st,
			Bus:           h.Bus,
			ToolCtx:       &tools.Context{Clock: d.opts.Clock.Now, ShellTimeout: d.opts.ShellTimeout},
			ContextWindow: d.opts.ContextWindow,
			MaxTokens:     d.opts.MaxTokens,
			CompactAt:     d.opts.CompactAt,
			Vision:        d.opts.Vision,
			Situation:     h.situation(),
		},
		Bind:  h.bind,
		Run:   h.runFor,
		Model: h.choose,
	})
	h.reminders.Start(d.ctx)
	h.alerts.Start(d.ctx)
	h.loops.Add(4)
	go h.linksLoop(d.ctx)
	go h.tasksLoop(d.ctx)
	go h.disposeLoop(d.ctx)
	go h.keyLoop(d.ctx)
	d.homes[personID] = h
	return h, nil
}

// Home is one person's live state.
type Home struct {
	Store *person.Store
	Bus   *bus.Bus
	Live  *agent.Live

	daemon     *Daemon
	person     string
	personName string
	reminders  *reminders.Driver
	// alerts drives the alerts of calendar events. It is a second reminder
	// driver over the queue of alerts still to come.
	alerts *reminders.Driver
	// linkMu lets one outside calendar be fetched at a time for a person,
	// and keeps one from being removed while it is being read.
	linkMu sync.Mutex

	mu sync.Mutex
	// busy holds, for each conversation with a turn running, the function
	// that stops it.
	busy map[string]context.CancelFunc
	// runs is the same for runs of a task, kept apart so that a run does not
	// use up one of its person's turns. quiet marks the runs that said they
	// had nothing to report.
	runs  map[string]context.CancelFunc
	quiet map[string]bool
	// code is the runs under way whose task runs code, by conversation.
	code map[string]*taskRun

	// taskWake has the task loop look again; runNow queues a run somebody
	// asked for; loops waits for the loop on the way down.
	taskWake chan struct{}
	runNow   chan int64
	// byHand is when each task was last run because somebody asked. See
	// RunTaskByHand.
	byHand map[int64]time.Time
	loops  sync.WaitGroup

	// The person's data key and the private half of their key pair, held
	// while they are signed in and using the box, and nil otherwise. They
	// exist here and nowhere on disk. asked is when their person last asked
	// the box for anything.
	keyMu sync.Mutex
	data  []byte
	priv  *seal.PrivateKey
	asked time.Time
	// touched is when one of their passkeys last proved they were there.
	touched time.Time

	// held is the pictures picked and not sent yet.
	held heldPictures
}

// SystemPrompt is the prompt a conversation under a persona starts from: the
// conduct every persona shares, then who it is speaking with, then the
// character its person wrote.
//
// The character comes last and is introduced as the person's own writing.
// It was approved with a passkey touch, so it is trusted to set a name and a
// manner; the conduct above it says what holds regardless.
func SystemPrompt(personName string, p person.Persona) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(agent.Conduct))
	b.WriteString("\n\n## Character\n\n")
	fmt.Fprintf(&b, "Your name is %s. Your person is %s.\n", p.Name, personName)
	if p.Character != "" {
		b.WriteString("\n" + p.Character + "\n")
	}
	return b.String()
}

// bind is Live's Binder: what a persona gives a conversation.
func (h *Home) bind(persona string) (agent.Binding, error) {
	p, err := h.Store.Persona(persona)
	if err != nil {
		return agent.Binding{}, err
	}
	banks, err := h.Store.Memory(persona)
	if err != nil {
		return agent.Binding{}, err
	}
	b := agent.Binding{
		System:     SystemPrompt(h.personName, p),
		Banks:      banks,
		Reminders:  personaReminders{home: h, persona: persona},
		Tasks:      personaTasks{home: h, persona: persona},
		Forgetting: forgetting{home: h},
		Calendar:   h.Calendar(),
	}
	// The shell is offered only to somebody the operator has given
	// containers. Everybody else is offered what they always were.
	if h.hasContainers() && h.daemon.opts.ShellRegistry != nil {
		b.Shell, b.Registry = h.shell, h.daemon.opts.ShellRegistry
	}
	return b, nil
}

func (h *Home) situation() *agent.Situation {
	return &agent.Situation{
		Clock: h.daemon.opts.Clock.Now,
		Memory: func(persona string) (bool, bool) {
			if _, err := h.Store.Persona(persona); err != nil {
				return false, false
			}
			return true, true
		},
		About: h.aboutLines,
		Working: func(persona string) ([]string, int) {
			b, err := h.Store.PersonaMemory(persona)
			if err != nil {
				return nil, 0
			}
			recs, total, err := b.OfKind(bank.KindWorking, agent.MaxWorking)
			if err != nil {
				return nil, 0
			}
			titles := make([]string, 0, len(recs))
			for _, r := range recs {
				titles = append(titles, r.Title)
			}
			return titles, total
		},
		Tasks: func(persona string) []string {
			ts, err := h.Store.Tasks()
			if err != nil {
				return nil
			}
			var out []string
			for _, t := range ts {
				if t.Persona == persona && !t.Paused {
					out = append(out, fmt.Sprintf("%q, %s", t.Name, t.Recurrence()))
				}
			}
			return out
		},
		WebSearch: func() bool { return h.daemon.opts.WebSearch },
		Container: func() bool { return h.hasContainers() && h.daemon.opts.ShellRegistry != nil },
		Calendar:  h.upcoming,
		Reminders: func(persona string) []agent.Pending {
			rs, err := h.Store.ListReminders()
			if err != nil {
				return nil
			}
			var out []agent.Pending
			for _, r := range rs {
				if r.Persona == persona {
					out = append(out, agent.Pending{Body: r.Body, Next: r.NextFire, When: r.Recurrence()})
				}
			}
			return out
		},
	}
}

// aboutLines renders "about me" for the situation block, oldest first so the
// first things a person wrote about themselves are the ones that survive a
// cap.
func (h *Home) aboutLines() []string {
	about, err := h.Store.About()
	if err != nil {
		return nil
	}
	recs, err := about.Recent(200)
	if err != nil {
		return nil
	}
	lines := make([]string, 0, len(recs))
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		line := strings.Join(strings.Fields(r.Title), " ")
		if body := strings.Join(strings.Fields(r.Body), " "); body != "" {
			line += ": " + body
		}
		lines = append(lines, line)
	}
	return lines
}

// MaxTurnsPerPerson is how many of one person's conversations may be
// answering, or waiting to answer, at once. The model takes one call at a
// time for the whole household, first come first served; without this, one
// person with many conversations open could fill the queue ahead of
// everybody else.
const MaxTurnsPerPerson = 2

// TurnTimeout bounds one turn of a conversation somebody is in, however many
// tool calls it makes. A run of a task has no such limit (runTask).
const TurnTimeout = 20 * time.Minute

// Why a turn was not started.
var (
	ErrBusy     = errors.New("this conversation is still answering your last message")
	ErrTooMany  = errors.New("two of your conversations are still answering; wait for one to finish")
	ErrShutdown = errors.New("the box is shutting down")
)

// Submit starts a turn on a conversation and returns at once. The reply
// arrives on the person's bus. The turn runs on the daemon's context, not the
// request's: closing the page does not stop the persona mid-answer.
//
// A conversation runs one turn at a time: a second message would otherwise
// queue silently behind the first and be answered out of the order the page
// shows.
//
// pictures names those picked for this message, which are kept with it.
func (h *Home) Submit(conversation, text string, pictures ...string) error {
	d := h.daemon
	pics, err := h.takePictures(conversation, pictures)
	if err != nil {
		return err
	}
	sent := false
	defer func() {
		if !sent {
			// Nothing was sent, so they go on waiting beside the words.
			h.hold(pics...)
		}
	}()
	// The daemon's lock is held across the closed check and the count, so a
	// turn cannot start after Close has begun waiting for turns to end.
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return ErrShutdown
	}
	h.mu.Lock()
	switch {
	case h.busy[conversation] != nil, h.runs[conversation] != nil:
		h.mu.Unlock()
		d.mu.Unlock()
		return ErrBusy
	case len(h.busy) >= MaxTurnsPerPerson:
		h.mu.Unlock()
		d.mu.Unlock()
		return ErrTooMany
	}
	ctx, cancel := context.WithTimeout(d.ctx, TurnTimeout)
	h.busy[conversation] = cancel
	d.turns.Add(1)
	h.mu.Unlock()
	d.mu.Unlock()
	sent = true

	go func() {
		defer d.turns.Done()
		defer func() {
			h.mu.Lock()
			delete(h.busy, conversation)
			h.mu.Unlock()
			cancel()
		}()
		ctx := withWait(ctx, func() {
			h.Bus.PublishFor(conversation, KindWaiting, map[string]any{})
		})
		if err := h.Live.Submit(ctx, conversation, text, newPictures(pics)...); err != nil {
			d.log.Info("turn did not finish", "err", err)
		}
	}()
	return nil
}

// Compact condenses a conversation because its person asked, keeping what
// they said to keep. It holds the conversation the way a turn does: no
// message is taken meanwhile, it counts against the person's turns, and it
// can be stopped. The page hears it begin and end on the bus.
func (h *Home) Compact(conversation, keep string) error {
	d := h.daemon
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return ErrShutdown
	}
	h.mu.Lock()
	switch {
	case h.busy[conversation] != nil, h.runs[conversation] != nil:
		h.mu.Unlock()
		d.mu.Unlock()
		return ErrBusy
	case len(h.busy) >= MaxTurnsPerPerson:
		h.mu.Unlock()
		d.mu.Unlock()
		return ErrTooMany
	}
	ctx, cancel := context.WithTimeout(d.ctx, TurnTimeout)
	h.busy[conversation] = cancel
	d.turns.Add(1)
	h.mu.Unlock()
	d.mu.Unlock()

	go func() {
		defer d.turns.Done()
		defer func() {
			h.mu.Lock()
			delete(h.busy, conversation)
			h.mu.Unlock()
			cancel()
		}()
		ctx := withWait(ctx, func() {
			h.Bus.PublishFor(conversation, KindWaiting, map[string]any{})
		})
		h.Bus.PublishFor(conversation, bus.KindCompacting, map[string]any{})
		res, err := h.Live.Compact(ctx, conversation, keep)
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			h.Bus.PublishFor(conversation, bus.KindStopped, map[string]any{"reason": "person"})
		case err != nil:
			// The agent has already said what went wrong.
			d.log.Info("compaction did not finish", "err", err)
		case res.Reason == "":
			h.Bus.PublishFor(conversation, bus.KindCompacted, map[string]any{"reason": "nothing"})
		}
		h.Bus.PublishFor(conversation, bus.KindTurnDone, map[string]any{})
	}()
	return nil
}

// Busy reports whether a conversation has a turn running.
func (h *Home) Busy(conversation string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.busy[conversation] != nil || h.runs[conversation] != nil
}

// Stop cancels a conversation's turn, if one is running. It is how ending a
// conversation stops a persona mid-answer: the model call is abandoned
// rather than left to finish into a conversation that no longer takes it.
func (h *Home) Stop(conversation string) {
	h.mu.Lock()
	cancel := h.busy[conversation]
	if cancel == nil {
		cancel = h.runs[conversation]
	}
	h.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Delete removes a conversation with everything that came from it. It is
// refused while a turn is running, and holds the conversation for the
// length of the delete, so a message cannot arrive halfway through and
// leave a memory behind that points at nothing.
func (h *Home) Delete(conversation string) error {
	h.mu.Lock()
	if h.busy[conversation] != nil || h.runs[conversation] != nil {
		h.mu.Unlock()
		return ErrBusy
	}
	h.busy[conversation] = func() {}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.busy, conversation)
		h.mu.Unlock()
	}()
	if err := h.Store.DeleteConversation(conversation); err != nil {
		return err
	}
	h.RemoveContainer(conversation)
	h.DropPictures(conversation)
	h.Live.Forget(conversation)
	h.Bus.Forget(conversation)
	h.reminders.Reconcile()
	return nil
}

// deliver is the reminder driver's seam: a due reminder becomes a notice in
// this person's store, and whoever has a page open is told. The words are
// the ones that were set. No model is involved.
func (h *Home) deliver(_ context.Context, r person.Reminder) {
	h.notify(person.Notice{
		Persona: r.Persona, Conversation: r.Conversation,
		Kind: person.NoticeReminder, Title: r.Title, Body: r.Body,
	})
}

// CancelReminder drops one of this person's reminders and stands its
// goroutine down. It is the page's cancel; a persona's goes through
// personaReminders, which also checks whose it is.
func (h *Home) CancelReminder(id int64) (bool, error) {
	found, err := h.Store.CancelReminder(id)
	h.reminders.Reconcile()
	return found, err
}

// ReconcileReminders re-reads the store after something outside the driver
// changed its reminders.
func (h *Home) ReconcileReminders() { h.reminders.Reconcile() }

// personaReminders is the reminder seam a conversation's tools hold, bound to
// one persona. Everything it files is stamped with that persona whatever the
// caller put in the row, and it lists and cancels only that persona's: a
// sibling persona's reminders are its person's words under another persona,
// and reading them would cross the wall memory keeps.
type personaReminders struct {
	home    *Home
	persona string
}

func (p personaReminders) Set(r person.Reminder, now time.Time) (person.Reminder, error) {
	r.Persona = p.persona
	out, err := p.home.Store.SetReminder(r, now)
	if err != nil {
		return person.Reminder{}, err
	}
	p.home.reminders.Reconcile()
	return out, nil
}

func (p personaReminders) List() ([]person.Reminder, error) {
	all, err := p.home.Store.ListReminders()
	if err != nil {
		return nil, err
	}
	out := all[:0:0]
	for _, r := range all {
		if r.Persona == p.persona {
			out = append(out, r)
		}
	}
	return out, nil
}

func (p personaReminders) Cancel(id int64) (bool, error) {
	r, found, err := p.home.Store.Reminder(id)
	if err != nil {
		return false, err
	}
	if !found || r.Persona != p.persona {
		// Another persona's reminder reads as absent, the same as one that
		// does not exist.
		return false, nil
	}
	return p.home.CancelReminder(id)
}

// ---- one model call at a time ----

// queued admits one model call at a time and tells a caller that has to wait.
type queued struct {
	client llm.ChatClient
	pool   *llm.Pool
}

type waitKey struct{}

// withWait attaches a callback the queue runs if the call has to wait for
// another to finish.
func withWait(ctx context.Context, f func()) context.Context {
	return context.WithValue(ctx, waitKey{}, f)
}

// Chat implements llm.ChatClient. The slot is held from admission until the
// event stream closes, so the next caller starts only when this reply has
// finished streaming.
func (q *queued) Chat(ctx context.Context, req llm.ChatRequest) (<-chan llm.Event, error) {
	if q.pool.Inflight() > 0 {
		if f, ok := ctx.Value(waitKey{}).(func()); ok && f != nil {
			f()
		}
	}
	release, err := q.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	ch, err := q.client.Chat(ctx, req)
	if err != nil {
		release()
		return nil, err
	}
	out := make(chan llm.Event, 32)
	go func() {
		defer close(out)
		defer release()
		for ev := range ch {
			out <- ev
		}
	}()
	return out, nil
}

var _ llm.ChatClient = (*queued)(nil)
