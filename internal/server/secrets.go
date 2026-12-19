// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/TaraTheStar/azoth/netsec"

	"github.com/TaraTheStar/fintan/internal/person"
)

// A person's secrets are theirs alone: the operator neither sees one nor
// approves its use. Keeping one, and handing one to a container, each take
// a touch. Removing one and taking one back only narrow, and need a
// session. No answer to a page carries a value, the one just typed
// included.

// usedSecretJSON is a secret as a page shows it wherever it is used.
type usedSecretJSON struct {
	Name string `json:"name"`
	// Kind is variable, login or ssh.
	Kind string `json:"kind"`
	// Host is where a login or a key signs in, as a person reads it.
	Host string `json:"host,omitempty"`
	// Reaches is the host that comes with it, written as the hosts a
	// container was given are.
	Reaches string `json:"reaches,omitempty"`
	// How says in words how a login is sent.
	How string `json:"how,omitempty"`
}

func secretOut(x person.Secret) usedSecretJSON {
	out := usedSecretJSON{Name: x.Name, Kind: x.Kind}
	out.Host = x.Address()
	if x.Host != "" {
		out.Reaches = person.ShowHost(x.Host)
	}
	if x.Kind == person.KindLogin {
		out.How = howSent(x)
	}
	return out
}

func secretsOut(list []person.Secret) []usedSecretJSON {
	out := make([]usedSecretJSON, 0, len(list))
	for _, x := range list {
		out = append(out, secretOut(x))
	}
	return out
}

// howSent says how a login reaches its host, in the words an approval
// uses.
func howSent(x person.Secret) string {
	switch x.Scheme {
	case person.SchemeBasic:
		return fmt.Sprintf("as the password of %q", x.Who)
	case person.SchemeHeader:
		return "in the header " + x.Who
	case person.SchemeCertificate:
		return "as a client certificate"
	}
	return "as a token"
}

type keptSecretJSON struct {
	usedSecretJSON
	// Tasks names each task that holds a copy the box can read.
	Tasks []string `json:"tasks"`
	// Public is an SSH key's public half, to be given to its host, and
	// HostKey the fingerprint its host has to show.
	Public  string `json:"public,omitempty"`
	HostKey string `json:"hostKey,omitempty"`
}

// handleSecrets lists a person's secrets by name.
func (s *Server) handleSecrets(w http.ResponseWriter, r *http.Request, a *authn) {
	// A device limited to some personas is limited because it may be lost.
	// Secrets are every persona's, so it is shown none and changes none.
	if a.device.Narrowed {
		s.fail(w, r, errNarrowed)
		return
	}
	all, err := a.home.Store.Secrets()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tasks, err := a.home.Store.Tasks()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]keptSecretJSON, 0, len(all))
	for _, x := range all {
		j := keptSecretJSON{usedSecretJSON: secretOut(x), Tasks: []string{}, Public: x.Public}
		if x.Kind == person.KindSSH {
			j.HostKey = person.Fingerprint(x.HostKey)
		}
		for _, t := range tasks {
			for _, n := range t.Code.Secrets {
				if n == x.Name && !containsString(t.Code.Missing, n) {
					j.Tasks = append(j.Tasks, t.Name)
				}
			}
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": out, "limit": person.MaxSecrets, "containers": a.home.Containers()})
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

type secretParams struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	// Kind is login, ssh or variable. The rest are a login's: the host it
	// is for, how it is sent, and the user or header it is sent under. An
	// SSH key has a host and a user, and no value.
	Kind   string `json:"kind,omitempty"`
	Host   string `json:"host,omitempty"`
	Scheme string `json:"scheme,omitempty"`
	Who    string `json:"who,omitempty"`
	// HostKey is the key the host of an SSH key showed the box. It comes
	// back through the page, so it is the approval, which names it, that
	// makes it the one to trust.
	HostKey string `json:"hostKey,omitempty"`
}

func (p secretParams) check(a *authn) (person.SecretDraft, error) {
	if a.device.Narrowed {
		return person.SecretDraft{}, errNarrowed
	}
	if !utf8.ValidString(p.Value) {
		return person.SecretDraft{}, bad("a secret is text")
	}
	d, err := person.SecretDraft{Name: p.Name, Kind: p.Kind, Host: p.Host, Scheme: p.Scheme, Who: p.Who, Value: p.Value, HostKey: p.HostKey}.Check()
	if err != nil {
		return d, bad(err.Error())
	}
	return d, nil
}

func secretAddSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	var p secretParams
	if err := decodeParams(raw, &p); err != nil {
		return shown{}, err
	}
	d, err := p.check(a)
	if err != nil {
		return shown{}, err
	}
	// The value is not shown, here or anywhere: an approval is read with
	// the screen in view of whoever is near. Its length is, which is what
	// tells a paste that went wrong from one that did not.
	const after = "It is sealed to your devices, so the box can open it only while you are here. " +
		"Nothing is given it until you approve that, for each conversation and each task. After this its value is shown to nobody, you included."
	if d.Kind == person.KindSSH {
		return say("Have the box make an SSH key named %s, to sign in as %s. The host must prove itself with the key %s each time: "+
			"if the host publishes its fingerprints, check that this is one of them. "+
			"The box shows you the public half to add at the host, and the private half never leaves the box and no container ever holds it. "+
			"It is sealed to your devices, so the box can use it only while you are here. Nothing is given it until you approve that, for each conversation and each task.",
			d.Name, person.Secret{Kind: d.Kind, Host: d.Host, Who: d.Who}.Address(), person.Fingerprint(d.HostKey))
	}
	long := utf8.RuneCountInString(d.Value)
	if d.Kind == person.KindLogin {
		if d.Scheme == person.SchemeCertificate {
			c, err := person.SecretValue{Value: d.Value}.Certificate()
			if err != nil {
				return shown{}, bad(err.Error())
			}
			return say("Keep the login %s for %s, a client certificate for %q, good until %s. The box presents it to that host and no other, and no container ever holds it or its key. "+after,
				d.Name, person.ShowHost(d.Host), c.Leaf.Subject.String(), c.Leaf.NotAfter.Format("2 January 2006"))
		}
		x := person.Secret{Kind: d.Kind, Host: d.Host, Scheme: d.Scheme, Who: d.Who}
		return say("Keep the login %s for %s, sent %s, %d characters long. The box sends it to that host and no other, and no container ever holds it. "+after,
			d.Name, person.ShowHost(d.Host), howSent(x), long)
	}
	return say("Keep the secret %s, %d characters long. "+after, d.Name, long)
}

func secretAddRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	var p secretParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	d, err := p.check(a)
	if err != nil {
		return nil, err
	}
	x, err := a.home.Store.AddSecret(d)
	switch {
	case errors.Is(err, person.ErrLocked):
		return nil, errLocked
	case err != nil:
		return nil, err
	}
	return map[string]any{"name": x.Name, "public": x.Public}, nil
}

// handleHostKey asks a host which key it proves itself with, so that the
// approval of an SSH key for it can say. It keeps nothing.
func (s *Server) handleHostKey(w http.ResponseWriter, r *http.Request, a *authn) {
	if a.device.Narrowed {
		s.fail(w, r, errNarrowed)
		return
	}
	if !a.home.Containers() {
		s.fail(w, r, bad("you have no containers to use an SSH key in"))
		return
	}
	var in struct {
		Host string `json:"host"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	host, line, err := a.home.HostKey(r.Context(), in.Host)
	var denied *netsec.DeniedError
	switch {
	case errors.As(err, &denied):
		s.fail(w, r, bad("this host is on the home network or this machine, which no approval opens"))
		return
	case err != nil && host == "":
		s.fail(w, r, bad(err.Error()))
		return
	case err != nil:
		// What went wrong on the way is the box's network's, not shown.
		s.fail(w, r, bad("the box could not reach an SSH server at "+host))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"host": host, "hostKey": line, "fingerprint": person.Fingerprint(line)})
}

// handleSecretRemove deletes a secret and every copy of it. It takes a
// session: it only takes away, and a secret that has leaked should not
// wait on a passkey.
func (s *Server) handleSecretRemove(w http.ResponseWriter, r *http.Request, a *authn) {
	if a.device.Narrowed {
		s.fail(w, r, errNarrowed)
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	found, err := a.home.Store.RemoveSecret(in.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !found {
		s.fail(w, r, errNotFound)
		return
	}
	// A task that was handed it will say so and run nothing.
	a.home.TasksChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- a conversation's ----

type secretGrantParams struct {
	Conversation string   `json:"conversation"`
	Names        []string `json:"names"`
}

func (s *Server) secretGrant(a *authn, raw json.RawMessage) (person.Conversation, []person.Secret, error) {
	var p secretGrantParams
	if err := decodeParams(raw, &p); err != nil {
		return person.Conversation{}, nil, err
	}
	c, err := a.conversation(p.Conversation)
	if err != nil {
		return c, nil, err
	}
	if a.device.Narrowed {
		return c, nil, errNarrowed
	}
	switch {
	case c.Ended():
		return c, nil, conflict("this conversation is finished, and its container is gone")
	case c.Disposable || !a.home.Containers():
		return c, nil, bad("this conversation has no container")
	case len(p.Names) == 0:
		return c, nil, bad("no secret was named")
	}
	list, err := a.home.Store.NamedSecrets(p.Names)
	if err != nil {
		return c, nil, err
	}
	return c, list, nil
}

// parted is the secrets a container is given, by what that means for them:
// logins and SSH keys, which it uses and never holds, and variables, which
// it can read.
type parted struct{ logins, keys, variables []person.Secret }

func split(list []person.Secret) (p parted) {
	for _, x := range list {
		switch x.Kind {
		case person.KindLogin:
			p.logins = append(p.logins, x)
		case person.KindSSH:
			p.keys = append(p.keys, x)
		default:
			p.variables = append(p.variables, x)
		}
	}
	return p
}

// signsIn names each login and where it signs in.
func signsIn(logins []person.Secret) string {
	var out []string
	for _, x := range logins {
		out = append(out, x.Address()+" with "+x.Name)
	}
	return strings.Join(out, ", ")
}

func namesOf(list []person.Secret) string {
	var out []string
	for _, x := range list {
		out = append(out, x.Name)
	}
	return strings.Join(out, ", ")
}

// loginMeans is what giving a container a login comes to, said wherever
// one is given. The last sentence is the cost: everywhere else the box
// cannot read what a container sends.
const loginMeans = "The login is added outside the container: code there can act as you at that host and is never given the login, " +
	"though a host that repeats what it is sent would show it. " +
	"To add it, the box reads what the container and that host send each other."

// keyMeans is the same for an SSH key. The box signs, and reads nothing of
// what follows.
const keyMeans = "The signing is done outside the container: code there can act as you at that host, can neither read the key nor take it away, and can use it nowhere else."

func secretGrantSummary(s *Server, a *authn, raw json.RawMessage) (shown, error) {
	c, list, err := s.secretGrant(a, raw)
	if err != nil {
		return shown{}, err
	}
	persona, err := a.home.Store.Persona(c.Persona)
	if err != nil {
		return shown{}, err
	}
	hosts, err := a.home.Store.ConversationHosts(c.ID)
	if err != nil {
		return shown{}, err
	}
	already, err := a.home.Store.ConversationSecrets(c.ID)
	if err != nil {
		return shown{}, err
	}
	title := c.Title
	if title == "" {
		title = "untitled"
	}
	p := split(list)
	logins, keys, variables := p.logins, p.keys, p.variables
	var parts []string
	if len(logins) > 0 {
		parts = append(parts, fmt.Sprintf("Let the container in the conversation %q with %q sign in as you at %s. %s",
			title, persona.Name, signsIn(logins), loginMeans))
	}
	if len(keys) > 0 {
		parts = append(parts, fmt.Sprintf("Let the container in the conversation %q with %q sign in over SSH as %s. %s",
			title, persona.Name, signsIn(keys), keyMeans))
	}
	if len(variables) > 0 {
		reach := "It reaches no host now; any you approve later can be sent them too."
		// The hosts of what it is signed in with are reached like any other.
		if shownHosts := (person.TaskCode{Hosts: hosts, Given: append(already, list...)}).Shown(); len(shownHosts) > 0 {
			reach = "It reaches " + strings.Join(shownHosts, ", ") + " now, and any host you approve later can be sent them too."
		}
		what, them := "this secret as a variable", "it"
		if len(variables) > 1 {
			what, them = "these secrets as variables", "them"
		}
		parts = append(parts, fmt.Sprintf("Hand the container in the conversation %q with %q %s: %s. %q can read %s, and so can any code running there, which can send %s to any host the container reaches. %s",
			title, persona.Name, what, namesOf(variables), persona.Name, them, them, reach))
	}
	back := "it"
	if len(list) > 1 {
		back = "them"
	}
	return shown{Summary: strings.Join(parts, " ") + " This lasts until the conversation ends or you take " + back + " back."}, nil
}

func secretGrantRun(s *Server, a *authn, raw json.RawMessage) (any, error) {
	c, list, err := s.secretGrant(a, raw)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(list))
	for i, x := range list {
		names[i] = x.Name
	}
	if err := a.home.GrantSecrets(c.ID, names); err != nil {
		if errors.Is(err, person.ErrEnded) {
			return nil, conflict("this conversation is finished, and its container is gone")
		}
		return nil, err
	}
	return s.networkOut(a, c)
}

// handleSecretWithdraw takes a secret back from a conversation's
// container, from its next command on.
func (s *Server) handleSecretWithdraw(w http.ResponseWriter, r *http.Request, a *authn) {
	c, err := a.conversation(r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := a.home.WithdrawSecret(c.ID, in.Name); err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeNetwork(w, r, a, c)
}
