// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/agent"
	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/picture"
	"github.com/TaraTheStar/fintan/internal/webauthn"
)

// ---- shapes ----

type personaJSON struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Character string    `json:"character"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func personaOut(p person.Persona) personaJSON {
	return personaJSON{p.ID, p.Name, p.Character, p.CreatedAt, p.UpdatedAt}
}

type conversationJSON struct {
	ID           string     `json:"id"`
	Persona      string     `json:"persona"`
	Title        string     `json:"title"`
	CreatedAt    time.Time  `json:"createdAt"`
	EndedAt      *time.Time `json:"endedAt,omitempty"`
	LastActivity time.Time  `json:"lastActivity"`
	Turns        int        `json:"turns"`
	Preview      string     `json:"preview"`
	Busy         bool       `json:"busy"`
	// Task is the task this conversation is a run of, absent for a chat.
	Task int64 `json:"task,omitempty"`
	// Model is the model that answers, by name; absent for the default.
	Model string `json:"model,omitempty"`
	// Disposable marks a conversation that keeps nothing.
	Disposable bool `json:"disposable,omitempty"`
}

// previewLen clips the newest line in a conversation list.
const previewLen = 160

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func conversationOut(c person.Conversation, busy bool) conversationJSON {
	out := conversationJSON{
		ID: c.ID, Persona: c.Persona, Title: c.Title, CreatedAt: c.CreatedAt,
		LastActivity: c.LastActivity, Turns: c.Turns, Preview: clip(c.Preview, previewLen), Busy: busy, Task: c.Task, Model: c.Model, Disposable: c.Disposable,
	}
	if c.Ended() {
		t := c.EndedAt
		out.EndedAt = &t
	}
	return out
}

type recordJSON struct {
	ID int64 `json:"id"`
	// Kind is "working" for what a persona learned by doing the work, and
	// "note" for the rest.
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	// Conversation is the conversation a persona remembered this in, empty
	// for something the person wrote on the page.
	Conversation string `json:"conversation,omitempty"`
	Persona      string `json:"persona,omitempty"`
}

func recordOut(r bank.Record, persona string) recordJSON {
	return recordJSON{
		ID: r.ID, Kind: r.Kind, Title: r.Title, Body: r.Body, CreatedAt: r.CreatedAt,
		Conversation: strings.TrimPrefix(r.OriginSession, "conv:"), Persona: persona,
	}
}

func pathID(r *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		return 0, errNotFound
	}
	return id, nil
}

// conversation returns one of the person's conversations if this device
// reaches its persona. Every handler that touches a conversation starts
// here.
func (a *authn) conversation(id string) (person.Conversation, error) {
	c, err := a.home.Store.Conversation(id)
	if err != nil {
		return person.Conversation{}, err
	}
	if !a.reaches(c.Persona) {
		return person.Conversation{}, errNotFound
	}
	return c, nil
}

// personas lists the personas this device reaches.
func (a *authn) personas() ([]person.Persona, error) {
	all, err := a.home.Store.Personas()
	if err != nil {
		return nil, err
	}
	out := all[:0:0]
	for _, p := range all {
		if a.reaches(p.ID) {
			out = append(out, p)
		}
	}
	return out, nil
}

// ---- me ----

type deviceJSON struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Narrowed   bool      `json:"narrowed"`
	Personas   []string  `json:"personas"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	Current    bool      `json:"current"`
	// PRF is what the passkey answered when asked for a secret, and
	// PRFAsked whether it was made while asking.
	PRF      string `json:"prf"`
	PRFAsked bool   `json:"prfAsked"`
	// Unlocks says what this device opens its person's conversations with
	// by itself: its passkey's secret, a key a browser keeps, or nothing
	// yet. The passkey's secret is named if it opens them anywhere.
	// Browsers is how many browsers keep a key of their own for it: one
	// passkey may be used in several, and not all pass its secret on.
	Unlocks  string `json:"unlocks"`
	Browsers int    `json:"browsers"`
	// Recovering marks a device that came by a link the operator made and
	// has not yet opened its person's key itself.
	Recovering bool `json:"recovering"`
	// Push is whether the device is sent notifications: "on", "gone" when
	// its push service said the subscription no longer exists, or empty.
	Push string `json:"push"`
	// PostQuantum is whether its passkey signs with ML-DSA, whose
	// signatures hold against an attack on elliptic curves. One that signs
	// with P-256 does not.
	PostQuantum bool `json:"postQuantum"`
	// PQTried is whether it has been taken through making a post-quantum
	// passkey in place of its own, once each device is.
	PQTried bool `json:"pqTried"`
}

func deviceOut(d box.Device, current string) deviceJSON {
	personas := d.Personas
	if personas == nil {
		personas = []string{}
	}
	return deviceJSON{ID: d.ID, Name: d.Name, Narrowed: d.Narrowed, Personas: personas, CreatedAt: d.CreatedAt, LastSeenAt: d.LastSeenAt,
		Current: d.ID == current, PRF: d.PRF, PRFAsked: d.PRFAsked, Recovering: d.Recovering,
		PostQuantum: webauthn.PostQuantum(d.PublicKey), PQTried: d.PQTried}
}

func (d *deviceJSON) unlocks(u box.Unlocks) {
	d.Browsers = u.Browsers
	switch {
	case u.Passkey:
		d.Unlocks = box.WrapPasskey
	case u.Browsers > 0:
		d.Unlocks = box.WrapDevice
	}
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, a *authn) {
	personas, err := a.personas()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ps := make([]personaJSON, 0, len(personas))
	for _, p := range personas {
		ps = append(ps, personaOut(p))
	}
	models, err := s.modelsFor(a.person.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	choice, pending, err := a.home.Recovery()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	device := deviceOut(a.device, a.device.ID)
	if wraps, err := s.d.Box.KeyWraps(a.person.ID); err == nil {
		device.unlocks(wraps[a.device.ID])
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"person":    map[string]any{"id": a.person.ID, "name": a.person.Name, "operator": a.person.Operator},
		"device":    device,
		"personas":  ps,
		"model":     s.model,
		"models":    models,
		"webSearch": s.d.WebSearch(),
		// What the page may say of a picture before it is sent.
		"pictures": map[string]any{"most": picture.PerMessage, "maxSize": picture.MaxUpload},
		"version":  s.version,
		"source":   s.source,
		"seq":      a.home.Bus.SeqHead(),
		// What this person chose to get back in with, and whether a
		// recovery key is waiting to be typed back.
		"recovery": map[string]any{"choice": choice, "pending": pending},
	})
}

// ---- about me, and a persona's memory ----

func (s *Server) handleAboutList(w http.ResponseWriter, r *http.Request, a *authn) {
	b, err := a.home.Store.About()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeRecords(w, r, b, "")
}

func (s *Server) writeRecords(w http.ResponseWriter, r *http.Request, b *bank.Bank, persona string) {
	recs, err := b.Recent(500)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]recordJSON, 0, len(recs))
	for _, rec := range recs {
		out = append(out, recordOut(rec, persona))
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": out})
}

// personaBank returns a persona's own memory if the device reaches it.
func (a *authn) personaBank(persona string) (*bank.Bank, error) {
	if !a.reaches(persona) {
		return nil, errNotFound
	}
	if _, err := a.home.Store.Persona(persona); err != nil {
		return nil, err
	}
	return a.home.Store.PersonaMemory(persona)
}

func (s *Server) handleMemoryList(w http.ResponseWriter, r *http.Request, a *authn) {
	b, err := a.personaBank(r.PathValue("persona"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeRecords(w, r, b, r.PathValue("persona"))
}

// ---- conversations ----

func (s *Server) handleConversations(w http.ResponseWriter, r *http.Request, a *authn) {
	all, err := a.home.Store.Conversations()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]conversationJSON, 0, len(all))
	for _, c := range all {
		if a.reaches(c.Persona) {
			out = append(out, conversationOut(c, a.home.Busy(c.ID)))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": out})
}

func (s *Server) handleConversationNew(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Persona string `json:"persona"`
		// Disposable opens a conversation that keeps nothing. It is said
		// here, once, and cannot be said later.
		Disposable bool `json:"disposable"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if !a.reaches(in.Persona) {
		s.fail(w, r, errNotFound)
		return
	}
	if _, err := a.home.Store.Persona(in.Persona); err != nil {
		s.fail(w, r, err)
		return
	}
	open := a.home.Store.NewConversation
	if in.Disposable {
		open = a.home.Store.NewDisposableConversation
	}
	c, err := open(in.Persona)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation": conversationOut(c, false)})
}

type messageJSON struct {
	ID      int64  `json:"id"`
	Role    string `json:"role"`
	Content string `json:"content"`
	Tool    string `json:"tool,omitempty"`
	// Model is what the page called the model that wrote an answer.
	Model string `json:"model,omitempty"`
	// Pictures are those sent with the message or looked at by the tool. The
	// page asks for each by its number.
	Pictures []agent.PictureOut `json:"pictures,omitempty"`
	At       time.Time          `json:"at"`
}

func (s *Server) handleConversation(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	// The stream position is read before the transcript, so a page that
	// subscribes from it sees everything the transcript did not include.
	seq := a.home.Bus.SeqHead()
	msgs, more, err := a.home.Store.Transcript(c.ID, before, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]messageJSON, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, messageJSON{m.ID, m.Role, m.Content, m.Tool, m.Model, agent.PicturesOut(m.Pictures), m.At})
	}
	body := map[string]any{
		"conversation": conversationOut(c, a.home.Busy(c.ID)),
		"messages":     out, "more": more, "seq": seq,
	}
	// How full the model's window is. A finished conversation has no next
	// prompt to measure, and a failure here is not worth the transcript.
	if !c.Ended() && before == 0 {
		if m, err := a.home.Live.Meter(c.ID); err == nil {
			body["context"] = map[string]int{"used": m.Used, "limit": m.Limit, "window": m.Window}
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// maxMessage bounds one message a person sends.
const maxMessage = 64 << 10

func (s *Server) handleMessage(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Text string `json:"text"`
		// Pictures names those picked for this message.
		Pictures []string `json:"pictures"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if c.Ended() {
		s.fail(w, r, person.ErrEnded)
		return
	}
	if strings.TrimSpace(in.Text) == "" && len(in.Pictures) == 0 {
		s.fail(w, r, bad("there is nothing to send"))
		return
	}
	if len(in.Text) > maxMessage {
		s.fail(w, r, bad("that message is too long"))
		return
	}
	switch err := a.home.Submit(c.ID, in.Text, in.Pictures...); {
	case errors.Is(err, daemon.ErrBusy), errors.Is(err, daemon.ErrTooMany):
		s.fail(w, r, conflict(err.Error()))
		return
	case errors.Is(err, daemon.ErrShutdown):
		s.fail(w, r, userError{http.StatusServiceUnavailable, err.Error()})
		return
	case err != nil:
		s.fail(w, r, pictureError(err))
		return
	}
	// A conversation is named after its first message, so the list is
	// readable without asking the model for a title. The person can rename
	// it.
	if c.Title == "" && c.Turns == 0 {
		title := clip(in.Text, 60)
		if title == "" {
			title = person.PictureLine
		}
		if err := a.home.Store.SetTitle(c.ID, title); err != nil {
			s.log.Debug("could not title a conversation", "err", err)
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

// errAnswering refuses a change to a conversation mid-turn. The turn holds
// the conversation's history in memory and would write it back over the
// change.
var errAnswering = conflict("wait for the answer to finish first")

func (s *Server) handleConversationEnd(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Ending is allowed mid-turn: it is how a person stops a persona. The
	// conversation is marked ended first, so nothing more is written to it,
	// and then the model call in flight is abandoned.
	if err := a.home.Store.EndConversation(c.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	a.home.Stop(c.ID)
	a.home.DropPictures(c.ID)
	a.home.Live.Forget(c.ID)
	// The container goes the moment the conversation becomes read-only.
	a.home.RemoveContainer(c.ID)
	if c.Disposable {
		// Ending a disposable conversation is deleting it. The answer in
		// flight was told to stop a moment ago and takes a moment to; if it
		// has not by then, the conversation is ended and the box deletes it
		// the next time it looks.
		for i := 0; i < 40; i++ {
			err = a.home.Dispose(c.ID)
			if !errors.Is(err, daemon.ErrBusy) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil && !errors.Is(err, daemon.ErrBusy) {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": err == nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleConversationStop abandons the answer in flight and leaves the
// conversation open. It takes a session only: it stops the box doing
// something, and stopping a model that is going nowhere should be one click.
func (s *Server) handleConversationStop(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	a.home.Stop(c.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleConversationTitle(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Title string `json:"title"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := a.home.Store.SetTitle(c.ID, in.Title); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleConversationClear(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if c.Ended() {
		s.fail(w, r, person.ErrEnded)
		return
	}
	if a.home.Busy(c.ID) {
		s.fail(w, r, errAnswering)
		return
	}
	if _, err := a.home.Live.Clear(r.Context(), c.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// maxKeep bounds what a person may ask a compaction to hold on to.
const maxKeep = 2000

// handleConversationCompact condenses the older part of a conversation into
// a summary, with the person's word on what to keep. It answers at once; the
// summary is written by the model and the page follows it on the stream.
func (s *Server) handleConversationCompact(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Keep string `json:"keep"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if c.Ended() {
		s.fail(w, r, person.ErrEnded)
		return
	}
	if c.Task != 0 {
		s.fail(w, r, bad("a run of a task is not condensed"))
		return
	}
	if len(in.Keep) > maxKeep {
		s.fail(w, r, bad(fmt.Sprintf("what to keep is limited to %d characters", maxKeep)))
		return
	}
	if m, err := a.home.Live.Meter(c.ID); err == nil && m.Limit == 0 {
		s.fail(w, r, bad("condensing is off: this box was not told the model's context window"))
		return
	}
	switch err := a.home.Compact(c.ID, in.Keep); {
	case errors.Is(err, daemon.ErrBusy), errors.Is(err, daemon.ErrTooMany):
		s.fail(w, r, conflict(err.Error()))
		return
	case errors.Is(err, daemon.ErrShutdown):
		s.fail(w, r, userError{http.StatusServiceUnavailable, err.Error()})
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true})
}

// ---- reminders and notices ----

type reminderJSON struct {
	ID           int64     `json:"id"`
	Persona      string    `json:"persona"`
	Conversation string    `json:"conversation,omitempty"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	NextFire     time.Time `json:"nextFire"`
	Recurrence   string    `json:"recurrence"`
	CreatedAt    time.Time `json:"createdAt"`
}

func (s *Server) handleReminders(w http.ResponseWriter, r *http.Request, a *authn) {
	all, err := a.home.Store.ListReminders()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]reminderJSON, 0, len(all))
	for _, rem := range all {
		if a.reaches(rem.Persona) {
			out = append(out, reminderJSON{rem.ID, rem.Persona, rem.Conversation, rem.Title, rem.Body, rem.NextFire, rem.Recurrence(), rem.CreatedAt})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"reminders": out})
}

func (s *Server) handleReminderCancel(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rem, found, err := a.home.Store.Reminder(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found || !a.reaches(rem.Persona) {
		s.fail(w, r, errNotFound)
		return
	}
	if _, err := a.home.CancelReminder(id); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type noticeJSON struct {
	ID           int64      `json:"id"`
	Persona      string     `json:"persona"`
	Conversation string     `json:"conversation,omitempty"`
	Kind         string     `json:"kind"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	CreatedAt    time.Time  `json:"createdAt"`
	ReadAt       *time.Time `json:"readAt,omitempty"`
}

func (s *Server) handleNotices(w http.ResponseWriter, r *http.Request, a *authn) {
	all, err := a.home.Store.Notices(r.URL.Query().Get("unread") == "1", 200)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]noticeJSON, 0, len(all))
	for _, n := range all {
		if !a.seesNotice(n.Kind, n.Persona) {
			continue
		}
		j := noticeJSON{ID: n.ID, Persona: n.Persona, Conversation: n.Conversation, Kind: n.Kind, Title: n.Title, Body: n.Body, CreatedAt: n.CreatedAt}
		if !n.ReadAt.IsZero() {
			t := n.ReadAt
			j.ReadAt = &t
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": out})
}

func (s *Server) handleNoticeRead(w http.ResponseWriter, r *http.Request, a *authn) {
	id, err := pathID(r, "id")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	n, err := a.home.Store.Notice(id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !a.seesNotice(n.Kind, n.Persona) {
		s.fail(w, r, errNotFound)
		return
	}
	if err := a.home.Store.MarkNoticeRead(id); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- search ----

type hitJSON struct {
	Conversation string    `json:"conversation"`
	Persona      string    `json:"persona"`
	Title        string    `json:"title"`
	Message      int64     `json:"message"`
	Role         string    `json:"role"`
	Snippet      string    `json:"snippet"`
	At           time.Time `json:"at"`
}

// handleSearch looks through what was said and what was remembered, within
// the personas this device reaches. It runs on the box against the person's
// own store; nothing about the query leaves it.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request, a *authn) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || len(q) > 400 {
		writeJSON(w, http.StatusOK, map[string]any{"messages": []hitJSON{}, "memory": []recordJSON{}})
		return
	}
	hits, err := a.home.Store.SearchMessages(q, a.reach(), 50)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	msgs := make([]hitJSON, 0, len(hits))
	for _, h := range hits {
		msgs = append(msgs, hitJSON{h.Conversation, h.Persona, h.Title, h.Message, h.Role, h.Snippet, h.At})
	}
	mem := []recordJSON{}
	if about, err := a.home.Store.About(); err == nil {
		if recs, err := about.SearchNewest(q, 20); err == nil {
			for _, rec := range recs {
				mem = append(mem, recordOut(rec, ""))
			}
		}
	}
	personas, err := a.personas()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, p := range personas {
		b, err := a.home.Store.PersonaMemory(p.ID)
		if err != nil {
			continue
		}
		recs, err := b.SearchNewest(q, 20)
		if err != nil {
			continue
		}
		for _, rec := range recs {
			mem = append(mem, recordOut(rec, p.ID))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "memory": mem})
}

// ---- devices and people ----

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request, a *authn) {
	all, err := s.d.Box.Devices(a.person.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	wraps, err := s.d.Box.KeyWraps(a.person.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	subs, err := s.d.Box.PushSubscriptions(a.person.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]deviceJSON, 0, len(all))
	for _, d := range all {
		// A device limited to some personas sees only itself: the list of a
		// person's other devices says what else they own.
		if a.device.Narrowed && d.ID != a.device.ID {
			continue
		}
		j := deviceOut(d, a.device.ID)
		j.unlocks(wraps[d.ID])
		if sub, ok := subs[d.ID]; ok {
			j.Push = "on"
			if sub.Gone {
				j.Push = "gone"
			}
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

// handlePeople lists who is on the box, for the operator. It is names only:
// the operator runs the box and can see who has an account, and nothing in
// this server shows them anything a person has said.
func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request, a *authn) {
	if !a.person.Operator || a.device.Narrowed {
		s.fail(w, r, errNotFound)
		return
	}
	people, err := s.d.Box.People()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The restricted models, and who has been offered which. The operator
	// is offered all of them and is not listed against any.
	offers, err := s.d.Box.ModelOffers()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	restricted := []modelJSON{}
	for _, m := range s.d.Models() {
		if m.Restricted {
			restricted = append(restricted, modelJSON{Name: m.Name, Label: m.Label})
		}
	}
	out := make([]map[string]any, 0, len(people))
	for _, p := range people {
		offered := offers[p.ID]
		if offered == nil {
			offered = []string{}
		}
		// Whether anything this person said is still on the box's disk in
		// the clear: they said it before conversations were sealed and
		// have not unlocked since. The operator is told that much, since
		// it is their disk, and nothing of what was said.
		home, err := s.d.Home(p.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		unsealed, err := home.Store.ClearRemains()
		if err != nil {
			s.fail(w, r, err)
			return
		}
		_, containers, _, err := s.d.Box.Cells(p.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out = append(out, map[string]any{"id": p.ID, "name": p.Name, "operator": p.Operator, "createdAt": p.CreatedAt, "models": offered, "unsealed": unsealed, "containers": containers})
	}
	writeJSON(w, http.StatusOK, map[string]any{"people": out, "restricted": restricted, "containers": s.d.Containers()})
}

// ---- the event stream ----

// heartbeat is how often an idle stream is written to. It keeps a proxy from
// closing the connection and is when the stream checks its session is still
// good.
const heartbeat = 20 * time.Second

// sessionRecheck is the longest the event stream goes on trusting a session
// it has not looked at again.
const sessionRecheck = time.Second

// handleEvents streams the person's events to one device as server-sent
// events. What the device may not see is left out here, on the box, rather
// than hidden by the page.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, a *authn) {
	rc := http.NewResponseController(w)
	from, _ := strconv.ParseUint(r.Header.Get("Last-Event-ID"), 10, 64)
	if from == 0 {
		from, _ = strconv.ParseUint(r.URL.Query().Get("from"), 10, 64)
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	write := func(format string, args ...any) bool {
		// Each write gets its own deadline: the stream lives for hours, and
		// a reader that has stopped reading is dropped rather than held.
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write(": fintan\n\n") {
		return
	}

	events, cancel := a.home.Bus.Subscribe(from)
	defer cancel()
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()

	// Which persona a conversation belongs to never changes, so it is looked
	// up once per conversation per stream.
	personaOf := map[string]string{}
	visible := func(conversation string) bool {
		p, ok := personaOf[conversation]
		if !ok {
			var err error
			if p, _, err = a.home.Store.ConversationPersona(conversation); err != nil {
				return false
			}
			personaOf[conversation] = p
		}
		return a.reaches(p)
	}

	// A device that was signed out, removed or narrowed since the stream
	// opened must stop receiving. The session is read again before an event
	// is sent if it has not been read in the last moment, which bounds how
	// stale the stream's idea of the device can be without a query for
	// every word of a streaming answer.
	checked := s.now()
	current := func() bool {
		// A stream opened while the key was held ends when it is dropped:
		// what it carries is what the key is for.
		if !a.home.Unlocked() {
			return false
		}
		if s.now().Sub(checked) < sessionRecheck {
			return true
		}
		fresh, err := s.session(r)
		if err != nil || fresh.device.ID != a.device.ID {
			return false
		}
		a, checked = fresh, s.now()
		return true
	}

	var last uint64
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.d.Done():
			return
		case <-tick.C:
			checked = time.Time{}
			if !current() || !write(": \n\n") {
				return
			}
		case ev, ok := <-events:
			if !ok || !current() {
				return
			}
			// The bus closes the channel of a subscriber that has fallen
			// behind, and what it replays may have had a conversation's
			// events taken out. Either way the stream ends at the first gap
			// in the numbers: the browser reconnects from the last event it
			// was sent and the bus replays the rest.
			if last != 0 && ev.Seq != last+1 {
				return
			}
			last = ev.Seq
			if ev.Conversation != "" {
				if !visible(ev.Conversation) {
					continue
				}
			} else if ev.Kind == daemon.KindNotice {
				var n daemon.NoticeEvent
				if json.Unmarshal(ev.Data, &n) != nil || !a.seesNotice(n.Kind, n.Persona) {
					continue
				}
			} else {
				// An event with neither a conversation nor a persona has no
				// way to be checked against this device's reach.
				continue
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if !write("id: %d\nevent: message\ndata: %s\n\n", ev.Seq, raw) {
				return
			}
		}
	}
}
