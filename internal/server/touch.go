// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/webauthn"
)

// A touch is an approval: a fresh passkey assertion bound to one action.
//
// A session alone reads and chats. Anything that instructs a future
// conversation, changes who can reach the box, or deletes what was said or
// remembered asks for the passkey again, so a stolen session cookie can read
// what its person can read, and can approve and destroy nothing.
//
// The browser's passkey prompt does not show what is being approved, so the
// binding is made here. Beginning a touch stores the action and its
// parameters beside the challenge and answers with a sentence saying what
// will happen, built from those stored parameters. Finishing verifies the
// assertion against that challenge and runs what was stored. Nothing in the
// finishing request names an action, so there is nothing in it to swap.

// touchAction is one thing a touch can approve.
type touchAction struct {
	// summary validates the parameters and says, in words the page shows
	// before asking for the passkey, exactly what will be done.
	summary func(s *Server, a *authn, params json.RawMessage) (shown, error)
	// run does it. It re-validates, because the box may have changed between
	// the sentence and the touch.
	run func(s *Server, a *authn, params json.RawMessage) (any, error)
	// recheck is for an action that names by id something whose words can
	// change under the id while the passkey prompt is open: a conversation
	// can be renamed, and a secret's name removed and given to another
	// login. The sentence is made again before it runs, and anything that
	// reads differently from what was approved is refused. Other actions
	// carry everything they show in their parameters, or name records that
	// never change once written.
	recheck bool
}

// digest is what an approval is compared by.
func (w shown) digest() [sha256.Size]byte {
	return sha256.Sum256([]byte(strconv.Itoa(len(w.Summary)) + ":" + w.Summary + w.Detail))
}

var errChanged = conflict("what you were approving has changed since it was shown; look at it again before approving")

// shown is what the person reads before they approve. Summary is a sentence.
// Detail is any text the action carries, word for word as it was stored: a
// persona's character, a line of "about me". A sentence that said only "the
// character you wrote" would read the same whatever a script in the page
// had put in its place, so the words themselves are shown.
type shown struct {
	Summary string
	Detail  string
}

func say(format string, args ...any) (shown, error) {
	return shown{Summary: fmt.Sprintf(format, args...)}, nil
}

// touchActions is the whole list of what needs a touch. Adding to it is the
// only way a new approval exists.
var touchActions = map[string]touchAction{
	"persona.create": {summary: personaCreateSummary, run: personaCreateRun},
	"persona.edit":   {summary: personaEditSummary, run: personaEditRun},
	"person.invite":  {summary: inviteSummary, run: inviteRun},
	"device.add":     {summary: deviceAddSummary, run: deviceAddRun},
	"device.remove":  {summary: deviceRemoveSummary, run: deviceRemoveRun},
	// A passkey in place of the one that approves.
	"passkey.renew": {summary: passkeyRenewSummary, run: passkeyRenewRun},
	"device.widen":  {summary: deviceWidenSummary, run: deviceWidenRun},
	"about.add":     {summary: aboutAddSummary, run: aboutAddRun},
	// Deleting instructs nothing, and takes the passkey for another reason:
	// it cannot be undone, and a stolen session should be able to read what
	// its person can read and destroy none of it.
	"about.remove":        {summary: aboutRemoveSummary, run: aboutRemoveRun},
	"memory.remove":       {summary: memoryRemoveSummary, run: memoryRemoveRun},
	"conversation.delete": {summary: conversationDeleteSummary, run: conversationDeleteRun, recheck: true},
	// What a conversation's container may reach on the network.
	"network.grant": {summary: networkGrantSummary, run: networkGrantRun},
	// Keeping a secret, and handing one to a conversation's container.
	"secret.add":   {summary: secretAddSummary, run: secretAddRun},
	"secret.grant": {summary: secretGrantSummary, run: secretGrantRun, recheck: true},
	// Files a person's containers keep from one conversation to the next.
	"kept.delete":        {summary: keptDeleteSummary, run: keptDeleteRun},
	"kept.delete-folder": {summary: keptDeleteFolderSummary, run: keptDeleteFolderRun},
	"kept.empty":         {summary: keptEmptySummary, run: keptEmptyRun},
	// A task is a prompt that runs later with nobody there.
	"task.create": {summary: taskCreateSummary, run: taskCreateRun},
	"task.edit":   {summary: taskEditSummary, run: taskEditRun},
	"task.resume": {summary: taskResumeSummary, run: taskResumeRun},
	// What gets a person back in is who can open what they have said.
	"recovery.choose": {summary: recoveryChooseSummary, run: recoveryChooseRun},
	// A link by which somebody who has lost every device gets a new one.
	"person.reinvite": {summary: reinviteSummary, run: reinviteRun},
	// An outside calendar is fetched from then on with nobody there.
	"calendar.link": {summary: linkAddSummary, run: linkAddRun},
	// Offering a restricted model widens what a person can do.
	"model.offer": {summary: modelOfferSummary, run: modelOfferRun},
	// Running code is the operator's hardware to give, person by person.
	"containers.give": {summary: containersGiveSummary, run: containersGiveRun},
}

func (s *Server) handleTouchBegin(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Action string          `json:"action"`
		Params json.RawMessage `json:"params"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	act, ok := touchActions[in.Action]
	if !ok {
		s.fail(w, r, bad("there is no such action"))
		return
	}
	if a.device.Class != box.ClassFull {
		s.fail(w, r, forbidden("this device cannot approve"))
		return
	}
	if len(in.Params) == 0 {
		in.Params = json.RawMessage(`{}`)
	}
	what, err := act.summary(s, a, in.Params)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := &pending{kind: pendTouch, device: a.device.ID, action: in.Action, params: in.Params, shown: what.digest()}
	id, err := s.pending.put(p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      id,
		"summary": what.Summary,
		"detail":  what.Detail,
		"publicKey": map[string]any{
			"challenge": b64(p.challenge),
			"rpId":      s.rpID,
			// Only this device's own passkey can answer. An approval is made
			// by the device that asked for it.
			"allowCredentials": []credentialDescriptor{{Type: "public-key", ID: b64(a.device.CredentialID)}},
			"userVerification": "required",
			"extensions":       prfExtension(),
			"timeout":          int(challengeTTL / time.Millisecond),
		},
	})
}

var errTouch = userError{http.StatusForbidden, "the passkey did not approve that"}

func (s *Server) handleTouchFinish(w http.ResponseWriter, r *http.Request, a *authn) {
	var in assertionJSON
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	p, ok := s.pending.take(in.ID, pendTouch)
	if !ok {
		s.fail(w, r, errExpired)
		return
	}
	// The challenge belongs to the device that began it. Another session,
	// even the same person's, cannot finish it.
	if p.device != a.device.ID {
		s.fail(w, r, errTouch)
		return
	}
	cred, as, err := in.decode()
	if err != nil || string(cred) != string(a.device.CredentialID) {
		s.fail(w, r, errTouch)
		return
	}
	count, err := webauthn.VerifyAssertion(as, a.device.PublicKey, a.device.SignCount, s.expected(p.challenge))
	if err != nil {
		s.log.Info("approval refused", "device", a.device.ID, "action", p.action, "err", err)
		s.fail(w, r, errTouch)
		return
	}
	if err := s.d.Box.TouchDevice(a.device.ID, count); err != nil {
		s.fail(w, r, err)
		return
	}
	s.notePRF(a.device, in.PRF)
	// A touch carries the passkey's secret as unlocking does. The key is
	// already open or this request would not have got here; this gives a
	// device with no copy of its own one, and counts as its person asking.
	if _, err := s.offer(a.home, a.device, in.secretJSON); err != nil {
		s.fail(w, r, err)
		return
	}
	// Run what was stored when the sentence was shown. p.action came from
	// touchActions at begin, so the lookup cannot miss.
	act := touchActions[p.action]
	if act.recheck {
		now, err := act.summary(s, a, p.params)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if now.digest() != p.shown {
			s.fail(w, r, errChanged)
			return
		}
	}
	out, err := act.run(s, a, p.params)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.log.Info("approved", "person", a.person.ID, "device", a.device.ID, "action", p.action)
	if out == nil {
		out = map[string]any{"ok": true}
	}
	writeJSON(w, http.StatusOK, out)
}

func decodeParams(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return bad("the request could not be read")
	}
	return nil
}

// errNarrowed is what a narrowed device is told when it asks for something
// that reaches past its own personas.
//
// A device limited to some personas is limited because it may be lost. If it
// could add a device that reaches more than it does, widen one, remove
// another or make a persona, losing it would hand over everything the limit
// was meant to keep back. So a narrowed
// device approves only what stays inside its own reach.
var errNarrowed = forbidden("this device is limited to some of your personas, so it cannot do that; use a device that reaches all of them")

// ---- personas ----

type personaParams struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Character string `json:"character"`
}

func personaCreateSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p personaParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	if a.device.Narrowed {
		return shown{}, errNarrowed
	}
	name, err := box.CleanName("the persona's name", p.Name)
	if err != nil {
		return shown{}, bad(err.Error())
	}
	character := strings.TrimSpace(p.Character)
	if len(character) > person.MaxCharacterLen {
		return shown{}, bad("that character is too long")
	}
	return shown{
		Summary: fmt.Sprintf("Create a persona named %q with this character. It will speak in it in every conversation you open with it.", name),
		Detail:  character,
	}, nil
}

func personaCreateRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p personaParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if a.device.Narrowed {
		return nil, errNarrowed
	}
	created, err := a.home.Store.CreatePersona(p.Name, p.Character)
	if err != nil {
		return nil, err
	}
	return map[string]any{"persona": personaOut(created)}, nil
}

func personaEditSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p personaParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	if !a.reaches(p.ID) {
		return shown{}, errNotFound
	}
	old, err := a.home.Store.Persona(p.ID)
	if err != nil {
		return shown{}, err
	}
	name, err := box.CleanName("the persona's name", p.Name)
	if err != nil {
		return shown{}, bad(err.Error())
	}
	character := strings.TrimSpace(p.Character)
	if len(character) > person.MaxCharacterLen {
		return shown{}, bad("that character is too long")
	}
	out := shown{Detail: character}
	if name != old.Name {
		out.Summary = fmt.Sprintf("Rename the persona %q to %q and give it this character. Its conversations will speak in it from their next message.", old.Name, name)
	} else {
		out.Summary = fmt.Sprintf("Give %q this character. Its conversations will speak in it from their next message.", old.Name)
	}
	return out, nil
}

func personaEditRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p personaParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if !a.reaches(p.ID) {
		return nil, errNotFound
	}
	updated, err := a.home.Store.UpdatePersona(p.ID, p.Name, p.Character)
	if err != nil {
		return nil, err
	}
	// Live conversations hold the prompt they were opened with.
	a.home.Live.ForgetPersona(p.ID)
	return map[string]any{"persona": personaOut(updated)}, nil
}

// ---- about me ----

// "About me" is read by every persona on every turn, so a line added to it
// speaks to all of them from then on. That is an instruction to future
// conversations, and it takes the passkey like a persona's character does.
// Removing a line takes the passkey too, because it cannot be undone.

type aboutParams struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// maxRecord bounds one thing a person writes about themselves.
const maxRecord = 4000

func (p *aboutParams) clean(a *authn) error {
	if a.device.Narrowed {
		return errNarrowed
	}
	p.Title = strings.Join(strings.Fields(p.Title), " ")
	p.Body = strings.TrimSpace(p.Body)
	if p.Title == "" {
		return bad("say what it is about")
	}
	if len(p.Title) > 200 || len(p.Body) > maxRecord {
		return bad("that is too long")
	}
	return nil
}

func aboutAddSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p aboutParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	if err := p.clean(a); err != nil {
		return shown{}, err
	}
	detail := p.Title
	if p.Body != "" {
		detail += "\n\n" + p.Body
	}
	return shown{Summary: "Add this to what all of your personas know about you. Each of them will read it in every conversation.", Detail: detail}, nil
}

func aboutAddRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p aboutParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if err := p.clean(a); err != nil {
		return nil, err
	}
	b, err := a.home.Store.About()
	if err != nil {
		return nil, err
	}
	id, err := b.Add(bank.Record{Title: p.Title, Body: p.Body, OriginSession: "person"})
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, nil
}

// ---- deleting ----

type recordParams struct {
	Persona string `json:"persona,omitempty"`
	ID      int64  `json:"id"`
}

// listed is how far back a memory is searched for the record being removed.
// It is what the page lists, so anything a person can point at is in reach.
const listed = 500

// findRecord returns one record of a memory, so the approval can show the
// words that will go.
func findRecord(b *bank.Bank, id int64) (bank.Record, error) {
	recs, err := b.Recent(listed)
	if err != nil {
		return bank.Record{}, err
	}
	for _, r := range recs {
		if r.ID == id {
			return r, nil
		}
	}
	return bank.Record{}, errNotFound
}

func recordText(r bank.Record) string {
	if r.Body == "" {
		return r.Title
	}
	return r.Title + "\n\n" + r.Body
}

// aboutBank is "about me" for a device that may change it. A device limited
// to some personas may not: a line there belongs to all of them.
func aboutBank(a *authn) (*bank.Bank, error) {
	if a.device.Narrowed {
		return nil, errNarrowed
	}
	return a.home.Store.About()
}

func removeRecord(b *bank.Bank, id int64) (any, error) {
	found, err := b.Remove(id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errNotFound
	}
	return map[string]any{"ok": true}, nil
}

func aboutRemoveSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p recordParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	b, err := aboutBank(a)
	if err != nil {
		return shown{}, err
	}
	rec, err := findRecord(b, p.ID)
	if err != nil {
		return shown{}, err
	}
	return shown{Summary: "Remove this from what all of your personas know about you. It cannot be brought back.", Detail: recordText(rec)}, nil
}

func aboutRemoveRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p recordParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	b, err := aboutBank(a)
	if err != nil {
		return nil, err
	}
	return removeRecord(b, p.ID)
}

func memoryRemoveSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p recordParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	b, err := a.personaBank(p.Persona)
	if err != nil {
		return shown{}, err
	}
	rec, err := findRecord(b, p.ID)
	if err != nil {
		return shown{}, err
	}
	persona, err := a.home.Store.Persona(p.Persona)
	if err != nil {
		return shown{}, err
	}
	return shown{Summary: fmt.Sprintf("Make %q forget this. It cannot be brought back.", persona.Name), Detail: recordText(rec)}, nil
}

func memoryRemoveRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p recordParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	b, err := a.personaBank(p.Persona)
	if err != nil {
		return nil, err
	}
	return removeRecord(b, p.ID)
}

type conversationParams struct {
	ID string `json:"id"`
}

func conversationDeleteSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p conversationParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	c, err := a.conversation(p.ID)
	if err != nil {
		return shown{}, err
	}
	if a.home.Busy(c.ID) {
		return shown{}, errAnswering
	}
	persona, err := a.home.Store.Persona(c.Persona)
	if err != nil {
		return shown{}, err
	}
	title := c.Title
	if title == "" {
		title = "untitled"
	}
	return say("Delete the conversation %q with %q: what was said in it, the reminders set in it, and what %q remembered from it. It cannot be brought back.",
		title, persona.Name, persona.Name)
}

func conversationDeleteRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p conversationParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	c, err := a.conversation(p.ID)
	if err != nil {
		return nil, err
	}
	if err := a.home.Delete(c.ID); err != nil {
		if errors.Is(err, daemon.ErrBusy) {
			// End it first so the turn stops, then ask again.
			return nil, errAnswering
		}
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// ---- people ----

type inviteParams struct {
	Name string `json:"name"`
}

func inviteSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p inviteParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	if !a.person.Operator {
		return shown{}, forbidden("only the operator invites people")
	}
	if a.device.Narrowed {
		return shown{}, errNarrowed
	}
	name, err := box.CleanName("their name", p.Name)
	if err != nil {
		return shown{}, bad(err.Error())
	}
	return say("Invite %q to this box. You will get a link to give them, good for %d days and for one use. Whoever opens it becomes a person here with their own personas and memory.",
		name, int(box.InviteLinkTTL.Hours()/24))
}

func inviteRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p inviteParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if !a.person.Operator {
		return nil, forbidden("only the operator invites people")
	}
	if a.device.Narrowed {
		return nil, errNarrowed
	}
	name, err := box.CleanName("their name", p.Name)
	if err != nil {
		return nil, bad(err.Error())
	}
	token, err := s.d.Box.NewLink(box.LinkInvite, a.person.ID, name, box.InviteLinkTTL)
	if err != nil {
		return nil, err
	}
	return map[string]any{"link": s.JoinLink(token), "expiresAt": s.now().Add(box.InviteLinkTTL)}, nil
}

type reinviteParams struct {
	ID string `json:"id"`
}

// reinvitee checks that the operator may make a way back in for somebody,
// and returns who.
func reinvitee(s *Server, a *authn, raw json.RawMessage) (box.Person, error) {
	var p reinviteParams
	if err := decodeParams(raw, &p); err != nil {
		return box.Person{}, err
	}
	if !a.person.Operator {
		return box.Person{}, forbidden("only the operator invites people")
	}
	if a.device.Narrowed {
		return box.Person{}, errNarrowed
	}
	who, err := s.d.Box.Person(p.ID)
	if err != nil {
		return box.Person{}, errNotFound
	}
	return who, nil
}

func reinviteSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	who, err := reinvitee(s, a, raw)
	if err != nil {
		return shown{}, err
	}
	return say("Make a link that gives %q a new device, for getting back in after losing the others. It is good for %d hours and for one use. "+
		"Opening it signs out every device they have. What they have said stays sealed: the new device reads nothing until their recovery key is typed on it, "+
		"or, with no recovery key, until what they said is deleted from it and they start again.",
		who.Name, int(box.RecoverLinkTTL.Hours()))
}

func reinviteRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	who, err := reinvitee(s, a, raw)
	if err != nil {
		return nil, err
	}
	token, err := s.d.Box.NewLink(box.LinkRecover, who.ID, a.person.ID, box.RecoverLinkTTL)
	if err != nil {
		return nil, err
	}
	return map[string]any{"link": s.JoinLink(token), "expiresAt": s.now().Add(box.RecoverLinkTTL)}, nil
}

// ---- getting back in ----

type recoveryParams struct {
	Choice string `json:"choice"`
}

// recoveryChoice checks a choice of what gets a person back in, and
// reports whether a recovery key they already have would stop working.
func recoveryChoice(a *authn, raw json.RawMessage) (choice string, replaces bool, err error) {
	var p recoveryParams
	if err := decodeParams(raw, &p); err != nil {
		return "", false, err
	}
	// Who can open what a person has said is not for a device that may be
	// lost to decide.
	if a.device.Narrowed {
		return "", false, errNarrowed
	}
	switch p.Choice {
	case box.RecoveryPasskey, box.RecoveryKey, box.RecoveryNone:
	default:
		return "", false, bad("that is not a way back in")
	}
	had, _, err := a.home.Recovery()
	if err != nil {
		return "", false, err
	}
	return p.Choice, had == box.RecoveryKey, nil
}

func recoveryChooseSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	choice, replaces, err := recoveryChoice(a, raw)
	if err != nil {
		return shown{}, err
	}
	var out string
	switch choice {
	case box.RecoveryPasskey:
		out = fmt.Sprintf("Rely on a second passkey to get back in if this device is lost. You will get a link that adds another device, good for %d minutes and for one use.",
			int(box.DeviceLinkTTL.Minutes()))
		if replaces {
			out += " Your recovery key stops working."
		}
	case box.RecoveryKey:
		out = "Make a recovery key. It is shown once, and you type it back to show you have it. " +
			"Whoever holds it and this box's disk can read everything you say here, so where you keep it is the whole of its safety."
		if replaces {
			out += " The recovery key you have now stops working once the new one is typed back."
		}
	case box.RecoveryNone:
		out = "Have no way back in. If you lose every device that can unlock, everything you have said here is lost: nobody can open it, the operator included."
		if replaces {
			out += " Your recovery key stops working."
		}
	}
	return shown{Summary: out}, nil
}

func recoveryChooseRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	choice, _, err := recoveryChoice(a, raw)
	if err != nil {
		return nil, err
	}
	switch choice {
	case box.RecoveryKey:
		words, err := a.home.NewRecoveryKey()
		if err != nil {
			return nil, err
		}
		return map[string]any{"key": words}, nil
	case box.RecoveryPasskey:
		if err := a.home.ChooseRecovery(choice); err != nil {
			return nil, err
		}
		return deviceAddRun(s, a, json.RawMessage(`{}`))
	default:
		if err := a.home.ChooseRecovery(choice); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}
}

// handleRecoveryConfirm puts a recovery key into use once its person has
// typed it back. It takes no touch of its own: the touch was making the
// key, and this only shows that what was written down is what was made.
func (s *Server) handleRecoveryConfirm(w http.ResponseWriter, r *http.Request, a *authn) {
	var in struct {
		Key string `json:"key"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if a.device.Narrowed {
		s.fail(w, r, errNarrowed)
		return
	}
	switch err := a.home.ConfirmRecoveryKey(in.Key); {
	case errors.Is(err, daemon.ErrNotTheKey):
		s.fail(w, r, bad("that is not the key that was shown; check it against what you wrote down"))
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// JoinLink is the address a one-time link is opened at. The token rides in
// the fragment, which a browser does not send to the server or put in a
// Referer header, so it does not land in a proxy's log on the way.
func (s *Server) JoinLink(token string) string { return s.origin + "/#/join/" + token }

// ---- devices ----

func deviceAddSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p struct{}
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	if a.device.Narrowed {
		return say("Make a link that adds another device for you. It is good for %d minutes and for one use. The new device will be limited to the same personas as this one.",
			int(box.DeviceLinkTTL.Minutes()))
	}
	return say("Make a link that adds another device for you. It is good for %d minutes and for one use. The new device will reach all of your personas until you narrow it.",
		int(box.DeviceLinkTTL.Minutes()))
}

func deviceAddRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	// The link remembers the device that made it, so the new device can take
	// that device's reach when the link is used.
	token, err := s.d.Box.NewLink(box.LinkDevice, a.person.ID, a.device.ID, box.DeviceLinkTTL)
	if err != nil {
		return nil, err
	}
	return map[string]any{"link": s.JoinLink(token), "expiresAt": s.now().Add(box.DeviceLinkTTL)}, nil
}

type deviceParams struct {
	ID       string   `json:"id"`
	All      bool     `json:"all,omitempty"`
	Personas []string `json:"personas,omitempty"`
}

// ownDevice returns one of the person's devices. A narrowed device sees only
// itself.
func ownDevice(s *Server, a *authn, id string) (box.Device, error) {
	d, err := s.d.Box.Device(id)
	if err != nil || d.Person != a.person.ID {
		return box.Device{}, errNotFound
	}
	if a.device.Narrowed && d.ID != a.device.ID {
		return box.Device{}, errNotFound
	}
	return d, nil
}

func deviceRemoveSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p deviceParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	d, err := ownDevice(s, a, p.ID)
	if err != nil {
		return shown{}, err
	}
	if d.ID == a.device.ID {
		return say("Remove this device, %q. It will be signed out now and its passkey will stop working here.", d.Name)
	}
	return say("Remove the device %q. It will be signed out and its passkey will stop working here.", d.Name)
}

func deviceRemoveRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p deviceParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	d, err := ownDevice(s, a, p.ID)
	if err != nil {
		return nil, err
	}
	if err := s.d.Box.RemoveDevice(a.person.ID, d.ID); err != nil {
		if errors.Is(err, box.ErrNotFound) {
			return nil, errNotFound
		}
		if errors.Is(err, box.ErrLastFull) || errors.Is(err, box.ErrLastKey) {
			return nil, conflict(err.Error())
		}
		return nil, err
	}
	// Its sessions went with it. If they were its person's last, nobody is
	// signed in to read.
	a.home.SessionEnded(d.ID)
	return map[string]any{"ok": true, "self": d.ID == a.device.ID}, nil
}

// reachTarget validates a requested reach against the personas that exist,
// returning it in a stable order.
func reachTarget(a *authn, p deviceParams) ([]string, error) {
	if p.All {
		return nil, nil
	}
	known, err := a.home.Store.Personas()
	if err != nil {
		return nil, err
	}
	exists := map[string]bool{}
	for _, k := range known {
		exists[k.ID] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, id := range p.Personas {
		if !exists[id] {
			return nil, bad("one of those personas does not exist")
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

func deviceWidenSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p deviceParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	if a.device.Narrowed {
		return shown{}, errNarrowed
	}
	d, err := ownDevice(s, a, p.ID)
	if err != nil {
		return shown{}, err
	}
	personas, err := reachTarget(a, p)
	if err != nil {
		return shown{}, err
	}
	if p.All {
		return say("Let the device %q reach all of your personas, including ones you make later.", d.Name)
	}
	names, err := personaNames(a, personas)
	if err != nil {
		return shown{}, err
	}
	return say("Let the device %q reach these personas and no others: %s.", d.Name, names)
}

func deviceWidenRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p deviceParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if a.device.Narrowed {
		return nil, errNarrowed
	}
	d, err := ownDevice(s, a, p.ID)
	if err != nil {
		return nil, err
	}
	personas, err := reachTarget(a, p)
	if err != nil {
		return nil, err
	}
	if err := s.d.Box.SetDevicePersonas(a.person.ID, d.ID, p.All, personas); err != nil {
		if errors.Is(err, box.ErrLastFull) {
			return nil, conflict(err.Error())
		}
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func personaNames(a *authn, ids []string) (string, error) {
	if len(ids) == 0 {
		return "none", nil
	}
	out := ""
	for i, id := range ids {
		p, err := a.home.Store.Persona(id)
		if err != nil {
			return "", err
		}
		if i > 0 {
			out += ", "
		}
		out += p.Name
	}
	return out, nil
}

// handleDeviceNarrow changes a device's reach without a touch, which is
// allowed only when the change takes reach away. Giving reach goes through
// device.widen.
func (s *Server) handleDeviceNarrow(w http.ResponseWriter, r *http.Request, a *authn) {
	var p deviceParams
	if err := readJSON(r, &p); err != nil {
		s.fail(w, r, err)
		return
	}
	p.ID = r.PathValue("id")
	d, err := ownDevice(s, a, p.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	personas, err := reachTarget(a, p)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if p.All {
		s.fail(w, r, forbidden(box.ErrWidens.Error()+", which needs your passkey"))
		return
	}
	switch err := s.d.Box.NarrowDevice(a.person.ID, d.ID, personas); {
	case errors.Is(err, box.ErrWidens):
		s.fail(w, r, forbidden(err.Error()+", which needs your passkey"))
		return
	case errors.Is(err, box.ErrLastFull):
		s.fail(w, r, conflict(err.Error()))
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
