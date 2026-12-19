// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/egress"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/tools"
)

// BrokerLeases is how a box's containers get their way to the network: one
// lease of the broker's each, which starts with no hosts.
func BrokerLeases(b *egress.Broker) func(name string, refused func(host string, home bool)) (cell.Lease, error) {
	return func(name string, refused func(string, bool)) (cell.Lease, error) {
		l, err := b.Open(egress.Holder{Name: name, Grows: true, Agent: agentName(name),
			Refused: func(target string, why egress.Refusal) { refused(target, why == egress.Home) }})
		if err != nil {
			return nil, err
		}
		return brokerLease{l}, nil
	}
}

// agentName is a short name for a container's agent, made from its own. A
// socket's path may be only so long.
func agentName(container string) string { return strings.TrimPrefix(container, "fintan-") }

// brokerLease is a lease of the broker's as a container holds it.
type brokerLease struct{ *egress.Lease }

func (l brokerLease) SetLogins(logins []cell.Login) error {
	out := make(map[string]egress.Login, len(logins))
	for _, g := range logins {
		out[g.Host] = egress.Login{Name: g.Name, Header: g.Header, Value: g.Value, Certificate: g.Certificate}
	}
	return l.Lease.SetLogins(out)
}

func (l brokerLease) SetKeys(keys []cell.SSHKey) error {
	out := make(map[string]egress.SSHKey, len(keys))
	for _, k := range keys {
		out[k.Host] = egress.SSHKey{Name: k.Name, User: k.User, Public: k.Public, Host: k.HostKey, Signer: k.Signer}
	}
	return l.Lease.SetKeys(out)
}

// ErrNoContainers is returned when the box runs no containers at all: its
// operator has not configured them.
var ErrNoContainers = errors.New("this box is not set up to run code")

// ErrContainersOff refuses a command once the operator has taken containers
// back from its person, in a conversation opened while they still had them.
var ErrContainersOff = errors.New("the operator of this box has turned containers off for your person; nothing was run")

// removeTimeout bounds removing a container when its conversation ends.
const removeTimeout = time.Minute

// Containers reports whether this box can run code in containers at all.
func (d *Daemon) Containers() bool { return d.opts.Cells != nil }

// GiveContainers lets a person run code in containers. Only an approval of
// the operator's reaches it. Their conversations pick the shell up at their
// next message.
func (d *Daemon) GiveContainers(personID string) error {
	if d.opts.Cells == nil {
		return ErrNoContainers
	}
	ctx, cancel := context.WithTimeout(d.ctx, removeTimeout)
	defer cancel()
	ranges, err := d.opts.Cells.Runner.Ranges(ctx)
	if err != nil {
		return err
	}
	if _, err := d.Box.GiveCells(personID, ranges); err != nil {
		return err
	}
	if h, err := d.Home(personID); err == nil {
		h.forgetIdle()
	}
	return nil
}

// TakeContainers stops a person running code. What is running in their
// containers is stopped at once. Their files stay until each conversation
// ends, as they would have: taking back needs no passkey, so it destroys
// nothing.
func (d *Daemon) TakeContainers(personID string) error {
	if err := d.Box.TakeCells(personID); err != nil {
		return err
	}
	if d.opts.Cells == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	d.opts.Cells.StopPerson(ctx, personID)
	if h, err := d.Home(personID); err == nil {
		h.forgetIdle()
	}
	return nil
}

// forgetIdle drops the live Agent of every conversation that is not
// answering, so each is built again, with or without the shell, at its next
// message. One that is answering keeps what it started with, and a command
// it tries after containers were taken back is refused where it is run.
func (h *Home) forgetIdle() {
	h.mu.Lock()
	working := make([]string, 0, len(h.busy)+len(h.runs))
	for id := range h.busy {
		working = append(working, id)
	}
	for id := range h.runs {
		working = append(working, id)
	}
	h.mu.Unlock()
	h.Live.ForgetAllBut(working)
}

// Containers reports whether this person may run code now.
func (h *Home) Containers() bool { return h.hasContainers() }

// hasContainers reports whether this person may run code now.
func (h *Home) hasContainers() bool {
	if h.daemon.opts.Cells == nil {
		return false
	}
	_, on, _, err := h.daemon.Box.Cells(h.person)
	return err == nil && on
}

// conversationShell is the shell a conversation's tools hold. It is bound to
// one person's one conversation and can name no other container.
type conversationShell struct {
	home         *Home
	conversation string
}

func (h *Home) shell(conversation string) tools.ShellRunner {
	return conversationShell{home: h, conversation: conversation}
}

// WaitShell implements tools.ShellWaiter. Whether its person may run code
// is asked by RunShell, once there is room.
func (s conversationShell) WaitShell(ctx context.Context) (func(), error) {
	cells := s.home.daemon.opts.Cells
	if cells == nil {
		return nil, ErrNoContainers
	}
	return cells.Wait(ctx, cell.Key{Person: s.home.person, Conversation: s.conversation}, cell.WaitForRoom)
}

// RunShell runs a command in the conversation's container. Whether its
// person may, and whether the conversation is still open, are asked each
// time and not only when the conversation was opened: the operator may have
// taken containers back since, and a turn that was stopped by its
// conversation ending must not make a new container for it.
func (s conversationShell) RunShell(ctx context.Context, command string) (tools.ShellResult, error) {
	d := s.home.daemon
	if d.opts.Cells == nil {
		return tools.ShellResult{}, ErrNoContainers
	}
	usersRange, on, _, err := d.Box.Cells(s.home.person)
	if err != nil {
		return tools.ShellResult{}, err
	}
	if !on {
		return tools.ShellResult{}, ErrContainersOff
	}
	if _, ended, err := s.home.Store.ConversationPersona(s.conversation); err != nil {
		return tools.ShellResult{}, err
	} else if ended {
		return tools.ShellResult{}, person.ErrEnded
	}
	// Asked for again once the container is ready. This first time is so
	// that one that could not be handed its secrets is not started for it.
	if _, err := s.home.given(s.conversation); err != nil {
		return tools.ShellResult{}, err
	}
	if err := s.home.Store.UseContainer(s.conversation); err != nil {
		return tools.ShellResult{}, err
	}
	res, err := d.opts.Cells.RunGiving(ctx, cell.Key{Person: s.home.person, Conversation: s.conversation, Range: usersRange},
		func() (cell.Given, error) { return s.home.given(s.conversation) }, command)
	if err != nil {
		return tools.ShellResult{}, err
	}
	note := s.home.refused(s.conversation, res.Refused)
	if gone, err := s.home.Store.TakeContainerGone(s.conversation); err != nil {
		d.log.Warn("could not tell whether a conversation's container is a new one", "err", err)
	} else if gone {
		note = strings.TrimSuffix(containerGoneNote+"\n"+note, "\n")
	}
	return tools.ShellResult{Output: res.Output, Truncated: res.Truncated, ExitCode: res.ExitCode, Note: note}, nil
}

// lookTimeout bounds reading one file for a persona to look at.
const lookTimeout = time.Minute

// ReadFile implements tools.FileReader.
func (s conversationShell) ReadFile(ctx context.Context, path string, most int64) ([]byte, error) {
	k, err := s.home.key(s.conversation)
	if err != nil {
		return nil, err
	}
	return s.home.readFile(ctx, k, path, most)
}

func (h *Home) readFile(ctx context.Context, k cell.Key, path string, most int64) ([]byte, error) {
	cells := h.daemon.opts.Cells
	release, err := cells.Wait(ctx, k, cell.WaitForRoom)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	return cells.GetInside(ctx, k, path, most)
}

// errSecretsLocked is what a command is told when its container was handed
// a secret and its person is no longer there to open it.
var errSecretsLocked = errors.New("this conversation's container is handed a secret, and your person is not here to open it; nothing was run. It will work again when they are back")

// given is what a conversation's person has given its container: the hosts,
// each variable opened now, and each login to be opened when it is used.
//
// With its person away a variable cannot be opened, and nothing runs
// short of one. A login is another matter: the command runs, and a request
// that needs the login is answered that it cannot be used now.
func (h *Home) given(conversation string) (cell.Given, error) {
	g, secrets, err := h.reach(conversation)
	if err != nil {
		return g, err
	}
	for _, x := range secrets {
		if x.Kind != person.KindVariable {
			continue
		}
		v, err := h.Store.OpenConversationSecret(conversation, x.Name)
		if errors.Is(err, person.ErrLocked) {
			return g, errSecretsLocked
		}
		if err != nil {
			return g, err
		}
		g.Vars = append(g.Vars, cell.Var{Name: v.Name, Value: v.Value})
	}
	return g, nil
}

// reach is what of that the container's lease holds, the hosts and the
// logins, with everything the conversation was given beside it.
func (h *Home) reach(conversation string) (cell.Given, []person.Secret, error) {
	var g cell.Given
	var err error
	if g.Hosts, err = h.Store.ConversationHosts(conversation); err != nil {
		return g, nil, err
	}
	all, err := h.Store.ConversationSecrets(conversation)
	if err != nil {
		return g, nil, err
	}
	for _, x := range all {
		if err := hold(&g, x, func() (person.SecretValue, error) {
			return h.Store.OpenConversationSecret(conversation, x.Name)
		}); err != nil {
			return g, nil, err
		}
	}
	return g, all, nil
}

// hold adds to what a container is given a secret it uses and never holds.
// A variable is neither, and is left for whoever can open it.
func hold(g *cell.Given, x person.Secret, open func() (person.SecretValue, error)) error {
	switch x.Kind {
	case person.KindLogin:
		g.Logins = append(g.Logins, login(x, open))
	case person.KindSSH:
		public, host, err := x.SSHKeys()
		if err != nil {
			return err
		}
		g.Keys = append(g.Keys, cell.SSHKey{Host: x.Host, User: x.Who, Name: x.Name, Public: public, HostKey: host,
			Signer: func() (ssh.Signer, error) {
				v, err := open()
				if err != nil {
					return nil, err
				}
				return v.Signer()
			}})
	}
	return nil
}

// login is a login as the broker uses it. open is asked at every request,
// so one that is taken back, removed or locked stops at the next.
func login(x person.Secret, open func() (person.SecretValue, error)) cell.Login {
	if x.Scheme == person.SchemeCertificate {
		return cell.Login{Host: x.Host, Name: x.Name, Certificate: func() (*tls.Certificate, error) {
			v, err := open()
			if err != nil {
				return nil, err
			}
			return v.Certificate()
		}}
	}
	header, _ := person.SecretValue{Secret: x}.Header()
	return cell.Login{Host: x.Host, Name: x.Name, Header: header, Value: func() (string, error) {
		v, err := open()
		if err != nil {
			return "", err
		}
		_, value := v.Header()
		return value, nil
	}}
}

// allowed says whether a container may still be used, for something that
// waited for it: containers can have been taken back since, and its
// conversation or its run have ended.
func (d *Daemon) allowed(k cell.Key) error {
	h, err := d.Home(k.Person)
	if err != nil {
		return err
	}
	if !h.hasContainers() {
		return ErrContainersOff
	}
	if k.Task != 0 {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.code[k.Conversation] == nil {
			return person.ErrEnded
		}
		return nil
	}
	if _, ended, err := h.Store.ConversationPersona(k.Conversation); err != nil {
		return err
	} else if ended {
		return person.ErrEnded
	}
	return nil
}

// key is the container of one of this person's conversations, or an error
// when they have none: containers were never given, or were taken back.
func (h *Home) key(conversation string) (cell.Key, error) {
	d := h.daemon
	if d.opts.Cells == nil {
		return cell.Key{}, ErrNoContainers
	}
	usersRange, on, _, err := d.Box.Cells(h.person)
	if err != nil {
		return cell.Key{}, err
	}
	if !on {
		return cell.Key{}, ErrContainersOff
	}
	if _, ended, err := h.Store.ConversationPersona(conversation); err != nil {
		return cell.Key{}, err
	} else if ended {
		return cell.Key{}, person.ErrEnded
	}
	if err := h.Store.UseContainer(conversation); err != nil {
		return cell.Key{}, err
	}
	return cell.Key{Person: h.person, Conversation: conversation, Range: usersRange}, nil
}

// FileTimeout bounds listing, attaching or downloading.
const FileTimeout = 10 * time.Minute

// pageWait is how long a page waits for room to start a container. Its
// person is looking at it, and can ask again.
const pageWait = 20 * time.Second

// Files lists one folder of a conversation's container, which its person's
// kept directory is in.
func (h *Home) Files(ctx context.Context, conversation, folder string) (cell.Listing, error) {
	k, err := h.key(conversation)
	if err != nil {
		return cell.Listing{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, FileTimeout)
	defer cancel()
	release, err := h.daemon.opts.Cells.Wait(ctx, k, pageWait)
	if err != nil {
		return cell.Listing{}, err
	}
	defer release()
	return h.daemon.opts.Cells.Files(ctx, k, folder)
}

// Attach puts a file its person chose into a conversation's container,
// under the directory commands start in. name is a file's name and no
// path.
func (h *Home) Attach(ctx context.Context, conversation, name string, r io.Reader) (string, error) {
	k, err := h.key(conversation)
	if err != nil {
		return "", err
	}
	path := cell.WorkPath + "/" + name
	ctx, cancel := context.WithTimeout(ctx, FileTimeout)
	defer cancel()
	release, err := h.daemon.opts.Cells.Wait(ctx, k, pageWait)
	if err != nil {
		return "", err
	}
	defer release()
	return path, h.daemon.opts.Cells.Put(ctx, k, path, r)
}

// Download writes a file of a conversation's container out to its person.
func (h *Home) Download(ctx context.Context, conversation, path string, w io.Writer) error {
	return h.download(ctx, conversation, path, w, h.daemon.opts.Cells.Get)
}

// DownloadFolder writes a folder of a conversation's container out to its
// person, as one compressed archive.
func (h *Home) DownloadFolder(ctx context.Context, conversation, path string, w io.Writer) error {
	return h.download(ctx, conversation, path, w, h.daemon.opts.Cells.GetFolder)
}

func (h *Home) download(ctx context.Context, conversation, path string, w io.Writer, get func(context.Context, cell.Key, string, io.Writer) error) error {
	k, err := h.key(conversation)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, FileTimeout)
	defer cancel()
	release, err := h.daemon.opts.Cells.Wait(ctx, k, pageWait)
	if err != nil {
		return err
	}
	defer release()
	return get(ctx, k, path, w)
}

// DeleteKept removes one file from this person's kept directory. Only an
// approval of theirs reaches it.
func (h *Home) DeleteKept(ctx context.Context, conversation, path string) error {
	return h.deleteKept(ctx, conversation, path, h.daemon.opts.Cells.Delete)
}

// DeleteKeptFolder removes a folder of this person's kept directory, and
// everything in it. Only an approval of theirs reaches it.
func (h *Home) DeleteKeptFolder(ctx context.Context, conversation, path string) error {
	return h.deleteKept(ctx, conversation, path, h.daemon.opts.Cells.DeleteFolder)
}

func (h *Home) deleteKept(ctx context.Context, conversation, path string, from func(context.Context, cell.Key, string) error) error {
	k, err := h.key(conversation)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, FileTimeout)
	defer cancel()
	release, err := h.daemon.opts.Cells.Wait(ctx, k, pageWait)
	if err != nil {
		return err
	}
	defer release()
	return from(ctx, k, path)
}

// EmptyKept deletes everything in this person's kept directory. Only an
// approval of theirs reaches it. It works whether or not they may run code
// now: what they kept is theirs to remove after containers are taken back.
func (h *Home) EmptyKept(ctx context.Context) error {
	d := h.daemon
	if d.opts.Cells == nil {
		return ErrNoContainers
	}
	usersRange, _, held, err := d.Box.Cells(h.person)
	if err != nil {
		return err
	}
	if !held {
		return nil // never given containers, so nothing was ever kept
	}
	ctx, cancel := context.WithTimeout(ctx, FileTimeout)
	defer cancel()
	return d.opts.Cells.EmptyKeep(ctx, h.person, usersRange)
}

// KindNetwork says what a conversation's container may reach, or what is
// waiting for its person, has changed. It carries no host; the page asks.
const KindNetwork = "network"

// refused files the hosts a container tried and was not let, for its person
// to answer in the page, and writes what the persona is told about them.
// A host on the home network is not filed: no approval of a person's opens
// it, so there is nothing to ask them.
func (h *Home) refused(conversation string, refused []cell.Refused) string {
	var ask, home []string
	for _, r := range refused {
		if r.Home {
			home = append(home, person.ShowHost(r.Host))
		} else {
			ask = append(ask, r.Host)
		}
	}
	var notes []string
	if len(ask) > 0 {
		filed, err := h.Store.AskHosts(conversation, ask, true)
		if err != nil {
			h.daemon.log.Warn("could not file the hosts a container was refused", "err", err)
		}
		if len(filed) > 0 {
			h.Bus.PublishFor(conversation, KindNetwork, map[string]any{})
		}
		shown := make([]string, len(ask))
		for i, a := range ask {
			shown[i] = person.ShowHost(a)
		}
		notes = append(notes, fmt.Sprintf("(the container tried %s, which it has not been given, and was refused. Your person is shown it in the page and nothing reaches it until they approve)",
			strings.Join(shown, ", ")))
	}
	if len(home) > 0 {
		notes = append(notes, fmt.Sprintf("(the container tried %s, which is on the home network or this machine. That is refused whatever your person approves)",
			strings.Join(home, ", ")))
	}
	return strings.Join(notes, "\n")
}

// AskNetwork implements tools.NetworkAsker: the persona asking, before it
// tries, for what a job needs.
func (s conversationShell) AskNetwork(hosts []string) (tools.NetworkState, error) {
	var st tools.NetworkState
	var ask []string
	for _, raw := range hosts {
		h, err := person.NormalizeHost(raw)
		if err != nil {
			st.Refused = append(st.Refused, err.Error())
			continue
		}
		ask = append(ask, h)
	}
	if len(ask) > 0 {
		filed, err := s.home.Store.AskHosts(s.conversation, ask, false)
		if err != nil {
			return st, err
		}
		if len(filed) > 0 {
			s.home.Bus.PublishFor(s.conversation, KindNetwork, map[string]any{})
		}
	}
	n, err := s.home.Network(s.conversation)
	if err != nil {
		return st, err
	}
	for _, g := range n.Granted {
		st.Granted = append(st.Granted, person.ShowHost(g))
	}
	secrets, err := s.home.Store.ConversationSecrets(s.conversation)
	if err != nil {
		return st, err
	}
	st.Variables, st.Logins, st.SSH = told(secrets)
	waiting := map[string]bool{}
	for _, a := range n.Asked {
		waiting[a.Host] = true
		st.Waiting = append(st.Waiting, person.ShowHost(a.Host))
	}
	for _, a := range ask {
		if !waiting[a] && !slices.Contains(n.Granted, a) {
			st.Refused = append(st.Refused, person.ShowHost(a)+" (too many hosts are already waiting for your person)")
		}
	}
	return st, nil
}

// Network is what a conversation's container may reach and what is waiting
// for its person.
type Network struct {
	Granted []string
	Asked   []person.HostAsk
}

// Network reads a conversation's hosts.
func (h *Home) Network(conversation string) (Network, error) {
	granted, err := h.Store.ConversationHosts(conversation)
	if err != nil {
		return Network{}, err
	}
	asked, err := h.Store.HostAsks(conversation)
	return Network{Granted: granted, Asked: asked}, err
}

// GrantHosts lets a conversation's container reach hosts, from now, for a
// command already running as for the next. Only an approval of its person's
// reaches it.
func (h *Home) GrantHosts(conversation string, hosts []string) error {
	if _, err := h.Store.GrantHosts(conversation, hosts); err != nil {
		return err
	}
	h.regive(conversation)
	return nil
}

// WithdrawHost takes a host back from a conversation's container, at once:
// what is flowing to it is cut.
func (h *Home) WithdrawHost(conversation, host string) error {
	if _, err := h.Store.WithdrawHost(conversation, host); err != nil {
		return err
	}
	h.regive(conversation)
	return nil
}

// DeclineHosts drops hosts that were waiting for an answer.
func (h *Home) DeclineHosts(conversation string, hosts []string) error {
	if err := h.Store.DropHostAsks(conversation, hosts); err != nil {
		return err
	}
	h.Bus.PublishFor(conversation, KindNetwork, map[string]any{})
	return nil
}

// regive tells a conversation's container and its page at once of a change
// to what it reaches, for a command already running as for the next.
func (h *Home) regive(conversation string) {
	d := h.daemon
	if d.opts.Cells != nil {
		if usersRange, _, held, err := d.Box.Cells(h.person); err == nil && held {
			d.opts.Cells.Regive(cell.Key{Person: h.person, Conversation: conversation, Range: usersRange}, func() cell.Given {
				g, _, err := h.reach(conversation)
				if err != nil {
					// What cannot be read is not left open.
					d.log.Error("cannot read what a container was given; taking it back", "err", err)
					return cell.Given{}
				}
				return g
			})
		}
	}
	h.Bus.PublishFor(conversation, KindNetwork, map[string]any{})
}

// RemoveContainer deletes a conversation's container and everything in it.
// It is called when the conversation is ended or deleted, after its turn has
// been told to stop. A failure is logged and not returned: the conversation
// is ended either way, and the sweep when the box next starts removes what
// this left.
func (h *Home) RemoveContainer(conversation string) {
	d := h.daemon
	if d.opts.Cells == nil {
		return
	}
	usersRange, _, held, err := d.Box.Cells(h.person)
	if err != nil || !held {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	if err := d.opts.Cells.Remove(ctx, cell.Key{Person: h.person, Conversation: conversation, Range: usersRange}); err != nil {
		d.log.Warn("could not remove a conversation's container", "err", err)
	}
}

// sweepContainers removes what an earlier daemon left on the machine: every
// container whose conversation is not open any more. One whose conversation
// is open is stopped and kept.
//
// The process that starts containers may be another, which begins in its own
// time when the machine does. The box does not wait for it.
func (d *Daemon) sweepContainers() {
	if d.sweepOnce() {
		return
	}
	go func() {
		for {
			select {
			case <-d.ctx.Done():
				return
			case <-time.After(sweepAgain):
			}
			if d.sweepOnce() {
				return
			}
		}
	}()
}

// sweepAgain is how long is waited before looking again for containers left
// behind.
const sweepAgain = 20 * time.Second

func (d *Daemon) sweepOnce() bool {
	ctx, cancel := context.WithTimeout(d.ctx, 5*time.Minute)
	defer cancel()
	open := func(personID, conversation string) bool {
		d.mu.Lock()
		h := d.homes[personID]
		d.mu.Unlock()
		if h == nil {
			return false
		}
		_, ended, err := h.Store.ConversationPersona(conversation)
		if err != nil || ended {
			return false
		}
		// A run of a task that the daemon died under is over, whatever its
		// row says: nothing comes back to its container.
		task, err := h.Store.ConversationTask(conversation)
		if err != nil || task != 0 {
			return false
		}
		if err := h.Store.FoundContainer(conversation); err != nil {
			d.log.Warn("could not note a container that was found", "err", err)
		}
		return true
	}
	if err := d.opts.Cells.Sweep(ctx, open); err != nil {
		d.log.Warn("could not look for containers left behind", "err", err)
		return false
	}
	return true
}

// ---- secrets ----

// told is what a persona is told of the secrets its container was given:
// the variables it can read, and where it is signed in over HTTPS and over
// SSH.
func told(secrets []person.Secret) (variables, logins, ssh []string) {
	for _, x := range secrets {
		switch x.Kind {
		case person.KindLogin:
			logins = append(logins, x.Address())
		case person.KindSSH:
			ssh = append(ssh, x.Address())
		default:
			variables = append(variables, x.Name)
		}
	}
	return variables, logins, ssh
}

// HostKey asks the host an SSH key is to be for which key it proves itself
// with, and answers with the host as it was asked and the key as a line.
// Nothing is kept: its person sees the key's fingerprint in the approval.
func (h *Home) HostKey(ctx context.Context, raw string) (host, line string, err error) {
	if h.daemon.opts.HostKey == nil {
		return "", "", ErrNoContainers
	}
	if host, err = person.NormalizeSSHHost(raw); err != nil {
		return "", "", err
	}
	key, err := h.daemon.opts.HostKey(ctx, host)
	if err != nil {
		return host, "", err
	}
	return host, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), nil
}

// ConversationSecrets is what a conversation's container was given, and
// what else its person has.
type ConversationSecrets struct {
	Given  []person.Secret
	Others []person.Secret
}

// Secrets lists what a conversation's container was given and what else
// its person could give it.
func (h *Home) Secrets(conversation string) (ConversationSecrets, error) {
	var out ConversationSecrets
	var err error
	if out.Given, err = h.Store.ConversationSecrets(conversation); err != nil {
		return out, err
	}
	all, err := h.Store.Secrets()
	if err != nil {
		return out, err
	}
	for _, x := range all {
		if !slices.ContainsFunc(out.Given, func(y person.Secret) bool { return y.ID == x.ID }) {
			out.Others = append(out.Others, x)
		}
	}
	return out, nil
}

// GrantSecrets hands a conversation's container the named secrets from its
// next command on.
func (h *Home) GrantSecrets(conversation string, names []string) error {
	if _, err := h.key(conversation); err != nil {
		return err
	}
	if err := h.Store.GrantSecrets(conversation, names); err != nil {
		return err
	}
	h.regive(conversation)
	return nil
}

// WithdrawSecret takes a secret back from a conversation. A login stops at
// once. A command already running keeps a variable it was handed until it
// ends.
func (h *Home) WithdrawSecret(conversation, name string) error {
	if err := h.Store.WithdrawSecret(conversation, name); err != nil {
		return err
	}
	h.regive(conversation)
	return nil
}
