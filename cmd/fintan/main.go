// SPDX-License-Identifier: AGPL-3.0-or-later

// Command fintan runs the box.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/config"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/egress"
	"github.com/TaraTheStar/fintan/internal/forward"
	"github.com/TaraTheStar/fintan/internal/guard"
	"github.com/TaraTheStar/fintan/internal/server"
	"github.com/TaraTheStar/fintan/internal/starter"
	"github.com/TaraTheStar/fintan/internal/tools"
	"github.com/TaraTheStar/fintan/web"

	"golang.org/x/crypto/ssh"
)

// version and source are set at build time. source is where the code this
// was built from can be had; the page shows both.
var (
	version = "dev"
	source  = "https://github.com/TaraTheStar/fintan"
)

const usage = `fintan runs a private assistant for the people of one household.

  fintan serve [-config FILE]        run the box
  fintan setup-link [-config FILE]   print a new link for the first person
  fintan recover-link [-config FILE] -person NAME
                                     print a link that gives somebody who has
                                     lost every device a new one
  fintan containers [-config FILE] [-state DIR]
                                     start containers for a box that runs as
                                     another account
  fintan check-config [-config FILE] read the configuration and say whether
                                     this fintan takes it; the files it names,
                                     such as the certificate, are read only
                                     when the box starts
  fintan version

The config file defaults to $FINTAN_CONFIG, then /etc/fintan/fintan.toml.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "setup-link":
		err = setupLink(os.Args[2:])
	case "recover-link":
		err = recoverLink(os.Args[2:])
	case "containers":
		err = containers(os.Args[2:])
	case "forward":
		err = forwardCmd(os.Args[2:])
	case "check-config":
		err = checkConfig(os.Args[2:], os.Stdout)
	case "version", "-version", "--version":
		fmt.Println("fintan", version)
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fintan:", err)
		os.Exit(1)
	}
}

// forwardCmd is the container's side of the egress broker: it accepts TCP on
// a container's isolated network and carries each connection to the broker's
// socket, mounted beside it. Nobody types it. It is this binary and not an
// image because a static binary runs under podman from a bare directory, so
// what sits on a container's network is code written and tested here, with
// nothing pulled from a registry.
func forwardCmd(args []string) error {
	fs := flag.NewFlagSet("forward", flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "TCP address to accept on, inside the container's network")
	socket := fs.String("socket", "", "path of the broker's socket")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return forward.Run(forward.Options{Listen: *listen, Socket: *socket}, ctx.Done())
}

// checkConfig reads a configuration the way serve does and changes nothing,
// so whatever writes one can try it before putting it in place of a file
// that works. It checks the file and not what the file names: a certificate
// or key file is read when the box starts.
func checkConfig(args []string, out io.Writer) error {
	if _, err := loadConfig("check-config", args); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, "fintan", version, "takes this configuration; the files it names are read when the box starts")
	return err
}

func loadConfig(name string, args []string) (*config.Config, error) {
	return loadConfigWith(name, args, nil)
}

// loadConfigWith is loadConfig for a command with flags of its own.
func loadConfigWith(name string, args []string, more func(*flag.FlagSet)) (*config.Config, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	if more != nil {
		more(fs)
	}
	def := os.Getenv("FINTAN_CONFIG")
	if def == "" {
		def = "/etc/fintan/fintan.toml"
	}
	path := fs.String("config", def, "configuration file")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return config.Load(*path)
}

// joinLink mirrors server.JoinLink for the command that has no server.
func joinLink(cfg *config.Config, token string) string {
	return cfg.CanonicalOrigin() + "/#/join/" + token
}

func printSetupLink(out io.Writer, link string) error {
	_, err := fmt.Fprintf(out, `
  Nobody has joined this box yet. Open this link in a browser to become its
  first person and its operator. It works once and for %d hours.

    %s

  Lost it? Run "fintan setup-link" for a new one.

`, int(box.SetupLinkTTL.Hours()), link)
	return err
}

// offerSetupLink gives a box nobody has joined the link for its first
// person, when somebody is there to read it. Whoever holds the link becomes
// the operator, so it is not written where output is kept: under a service
// manager, standard output is the journal, which others on the machine may
// read and which keeps it long after. There it says how to get one.
func offerSetupLink(st *box.Store, out io.Writer, terminal bool, link func(string) string, log *slog.Logger) error {
	n, err := st.CountPeople()
	if err != nil || n > 0 {
		return err
	}
	if !terminal {
		log.Info(`nobody has joined this box yet; "fintan setup-link" prints the link for the first person`)
		return nil
	}
	token, err := st.NewLink(box.LinkSetup, "", "", box.SetupLinkTTL)
	if err != nil {
		return err
	}
	return printSetupLink(out, link(token))
}

// onTerminal reports whether f is a terminal, where a person is reading.
func onTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// setupLink mints a fresh setup link against the box store directly. It is
// refused once anybody has joined: after that, people arrive by invitation.
func setupLink(args []string) error {
	cfg, err := loadConfig("setup-link", args)
	if err != nil {
		return err
	}
	st, err := box.Open(filepath.Join(cfg.DataDir, "box.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	n, err := st.CountPeople()
	if err != nil {
		return err
	}
	if n > 0 {
		return errors.New("this box already has people; the operator invites more from the page")
	}
	token, err := st.NewLink(box.LinkSetup, "", "", box.SetupLinkTTL)
	if err != nil {
		return err
	}
	return printSetupLink(os.Stdout, joinLink(cfg, token))
}

// recoverLink mints a link that gives a person already on the box a new
// device, for one who has lost every other. The page can do the same for
// anybody but the operator, who has nobody to ask; this is the operator's
// own way back, from the machine itself.
//
// The link signs out the person's devices when it is opened, and the new
// device opens what they have said only with their recovery key.
func recoverLink(args []string) error {
	var name string
	cfg, err := loadConfigWith("recover-link", args, func(fs *flag.FlagSet) {
		fs.StringVar(&name, "person", "", "the name of the person to make the link for")
	})
	if err != nil {
		return err
	}
	if name == "" {
		return errors.New("say who it is for with -person NAME")
	}
	st, err := box.Open(filepath.Join(cfg.DataDir, "box.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	people, err := st.People()
	if err != nil {
		return err
	}
	var found []box.Person
	for _, p := range people {
		if p.Name == name {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return fmt.Errorf("nobody on this box is called %q", name)
	case 1:
	default:
		return fmt.Errorf("%d people on this box are called %q; the operator can make the link from the People page", len(found), name)
	}
	token, err := st.NewLink(box.LinkRecover, found[0].ID, "", box.RecoverLinkTTL)
	if err != nil {
		return err
	}
	fmt.Printf(`
  A link that gives %s a new device. It works once and for %d hours.
  Opening it signs out every device they have.

    %s

`, found[0].Name, int(box.RecoverLinkTTL.Hours()), joinLink(cfg, token))
	return nil
}

func serve(args []string) error {
	cfg, err := loadConfig("serve", args)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	// Everything a person has said is under this directory. Nobody else on
	// the machine gets to read it, whatever it was created with.
	if err := os.Chmod(cfg.DataDir, 0o700); err != nil {
		return err
	}

	rpID, _ := cfg.RPID()
	// The address the box's name resolves to is the home's own, which a
	// container is refused with the rest of the home.
	if !cfg.Local() {
		guard.Home(rpID)
	}
	// A box for this machine only has no certificate to serve or watch.
	var certs *server.CertSource
	var certExpiry func() (time.Time, bool)
	warnCert := func() {}
	if !cfg.Local() {
		certs, err = server.NewCertSource(cfg.Server.Cert, cfg.Server.Key, log)
		if err != nil {
			return err
		}
		if err := certs.Covers(rpID); err != nil {
			log.Warn("the certificate is not for the configured origin; browsers will refuse it", "origin", cfg.CanonicalOrigin(), "err", err)
		}
		certExpiry, warnCert = certs.NotAfter, certs.Warn
		warnCert()
	}

	apiKey, err := cfg.APIKey()
	if err != nil {
		return err
	}
	// Every listed model is at the same endpoint with the same key, so the
	// clients differ only in the name they ask for.
	newClient := func(model string) *llm.OpenAIClient {
		return &llm.OpenAIClient{
			Endpoint: cfg.Model.Endpoint, Model: model, APIKey: apiKey,
			MaxTokens:   cfg.Model.MaxTokens,
			ConnectHint: "check [model] endpoint in the config file",
			// One call runs at a time for the whole household, so a model
			// server that has stopped answering would stop everybody. A stream
			// that goes quiet for this long is given up on.
			StallTimeout: 3 * time.Minute,
			// The wait for the first word is otherwise open, and a model
			// server that has stopped answering would hold that one call,
			// and everybody behind it, for ever.
			FirstTokenTimeout: cfg.Model.FirstReplyWait(),
			// A model server that is restarting or busy says so for a moment
			// and then answers. Nobody is there to send a task's message
			// again.
			StatusRetries: 2,
			// A local model can fall into repeating itself, in its thinking or
			// its answer, until it runs out of tokens. With one call at a time
			// that holds up the household, so the stream is cut when it starts.
			LoopGuard: true,
		}
	}
	client := newClient(cfg.Model.Name)

	registry := tools.NewRegistry()
	registry.Register(tools.RememberTool{})
	registry.Register(tools.RecallTool{})
	registry.Register(tools.ForgetTool{})
	registry.Register(tools.RemindTool{})
	registry.Register(tools.CalendarTool{})
	registry.Register(tools.WebFetchTool{})
	registry.Register(tools.ProposeTaskTool{})
	registry.Register(tools.ReadTasksTool{})
	// Left out again for a conversation whose model cannot see.
	registry.Register(tools.LookTool{})
	// Left out again where nothing is ever condensed.
	registry.Register(tools.RereadTool{})
	// A run of a task gets less: it can read and remember, and cannot
	// arrange anything that would run or arrive later.
	runRegistry := tools.NewRegistry()
	runRegistry.Register(tools.RememberTool{})
	runRegistry.Register(tools.RecallTool{})
	runRegistry.Register(tools.CalendarTool{})
	runRegistry.Register(tools.WebFetchTool{})
	runRegistry.Register(tools.RereadTool{})
	runRegistry.Register(tools.NothingToReportTool{})
	webSearch := cfg.Search.SearXNG != ""
	if webSearch {
		sc, err := tools.NewSearchClient(cfg.Search.CAFile)
		if err != nil {
			return err
		}
		search := tools.WebSearchTool{Endpoint: cfg.Search.SearXNG, Client: sc}
		registry.Register(search)
		runRegistry.Register(search)
	}

	// Containers, where the operator has configured them. A box asked to
	// run them that cannot refuses to start: a command is run in a
	// container or not at all, never some other way.
	var cells *cell.Manager
	var hostKey func(context.Context, string) (ssh.PublicKey, error)
	var shellRegistry, runShellRegistry *tools.Registry
	if cfg.Containers.Enabled() {
		name, err := boxName(cfg)
		if err != nil {
			return err
		}
		broker := &egress.Broker{Log: log}
		var runner cell.Runner
		if cfg.Containers.Socket != "" {
			// Another process holds podman, and opens the sockets too, since
			// its containers are what is given them. It may not be up yet.
			ask := starter.Dial(cfg.Containers.Socket)
			runner, broker.Listen = ask, ask.Listen
		} else {
			abs, err := filepath.Abs(cfg.DataDir)
			if err != nil {
				return err
			}
			podman, sockets, err := ownPodman(abs, name)
			if err != nil {
				return err
			}
			// Each socket goes with its lease; the directory goes with the box.
			defer os.RemoveAll(sockets)
			runner, broker.Dir = podman, sockets
		}
		hostKey = broker.HostKey
		cells = &cell.Manager{
			Runner: runner, Box: name, Image: cfg.Containers.Image, Idle: cfg.Containers.IdleFor(), Log: log,
			Open:   daemon.BrokerLeases(broker),
			Limits: limits(cfg), AtOnce: cfg.Containers.AtOnce,
		}
		shellRegistry = tools.NewRegistry()
		for _, t := range registry.List() {
			shellRegistry.Register(t)
		}
		shellRegistry.Register(tools.ShellTool{})
		shellRegistry.Register(tools.AskNetworkTool{})
		shellRegistry.Register(tools.LookTool{Files: true})
		// Somebody who may run code is offered the tasks that run it.
		shellRegistry.Register(tools.ProposeTaskTool{Code: true})
		runShellRegistry = tools.NewRegistry()
		for _, t := range runRegistry.List() {
			runShellRegistry.Register(t)
		}
		runShellRegistry.Register(tools.ShellTool{})
		runShellRegistry.Register(tools.LookTool{Files: true})
	}

	others := make([]daemon.Model, 0, len(cfg.Models))
	for _, m := range cfg.Models {
		others = append(others, daemon.Model{Name: m.Name, Label: m.Label, ContextWindow: m.ContextWindow, CompactAt: m.CompactAt, Restricted: m.Restricted, Vision: m.Images, Client: newClient(m.Name)})
	}
	d, err := daemon.New(daemon.Options{
		DataDir: cfg.DataDir, Client: client, Registry: registry, RunRegistry: runRegistry, WebSearch: webSearch,
		ContextWindow: cfg.Model.ContextWindow, MaxTokens: cfg.Model.MaxTokens, CompactAt: cfg.Model.CompactAt, Vision: cfg.Model.Images,
		ModelName: cfg.Model.Name, ModelLabel: cfg.Model.Label, Others: others, Log: log,
		Cells: cells, HostKey: hostKey, ShellRegistry: shellRegistry, RunShellRegistry: runShellRegistry, ShellTimeout: cfg.Containers.Timeout(),
	})
	if err != nil {
		return err
	}
	defer d.Close()

	ui, ok := web.Dist()
	if !ok {
		ui = nil
		log.Warn("this binary was built without the web UI; build it with make")
	}
	srv, err := server.New(server.Options{
		Daemon: d, Origin: cfg.CanonicalOrigin(), RPID: rpID, UI: ui,
		Cert: certExpiry, ModelName: cfg.Model.Name, Version: version, Source: source, Log: log,
	})
	if err != nil {
		return err
	}

	// Before the link is printed: one that leads to a box that did not
	// start, or to whatever else holds the port, is worse than none.
	ln, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	ln = server.LimitConns(ln)

	if err := offerSetupLink(d.Box, os.Stdout, onTerminal(os.Stdout), srv.JoinLink, log); err != nil {
		return err
	}

	hs := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// The event stream and a file on its way in or out set deadlines
		// of their own; these cover everything else.
		WriteTimeout:   60 * time.Second,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	log.Info("fintan is listening", "listen", ln.Addr().String(), "origin", cfg.CanonicalOrigin(), "model", cfg.Model.Name, "web_search", webSearch, "containers", cfg.Containers.Enabled())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Housekeeping: spent sessions and links are dropped, and an expiring
	// certificate is mentioned once a day rather than once at startup.
	go func() {
		t := time.NewTicker(24 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				warnCert()
				if err := d.Box.PruneSessions(); err != nil {
					log.Warn("pruning sessions", "err", err)
				}
				if err := d.Box.PruneLinks(); err != nil {
					log.Warn("pruning links", "err", err)
				}
			}
		}
	}()

	errc := make(chan error, 1)
	go func() {
		if certs == nil {
			errc <- hs.Serve(ln)
			return
		}
		hs.TLSConfig = &tls.Config{GetCertificate: certs.GetCertificate, MinVersion: tls.VersionTLS12}
		errc <- hs.ServeTLS(ln, "", "")
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Event streams never finish on their own; the daemon's Done, closed by
	// d.Close below, is what ends them. Shutdown stops new requests first.
	go d.Close()
	if err := hs.Shutdown(shut); err != nil {
		hs.Close()
	}
	return nil
}

// boxName says which box this is, so that another box on the same account,
// or a test beside a real one, does not take its containers for its own.
// Where another process starts them, both read it from one file.
func boxName(cfg *config.Config) (string, error) {
	abs, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(sum[:6]), nil
}

// ownPodman is podman under this process's own account, with what it keeps
// in dir, and the directory its containers' sockets go in.
func ownPodman(dir, box string) (*cell.Podman, string, error) {
	// The forwarder each container reaches the network through is this
	// binary, copied to a directory it runs from.
	rootfs := filepath.Join(dir, "forwarder")
	if err := cell.StageForwarder(rootfs); err != nil {
		return nil, "", err
	}
	runner := &cell.Podman{Box: box, Rootfs: rootfs}
	if err := runner.Available(); err != nil {
		return nil, "", err
	}
	sockets, err := socketDir(dir, box)
	return runner, sockets, err
}

// containers is the process that starts containers for a daemon under
// another account. It reads the same file the daemon does, and takes from
// it the image and the limits, which the daemon cannot then change by
// asking.
func containers(args []string) error {
	var state string
	cfg, err := loadConfigWith("containers", args, func(fs *flag.FlagSet) {
		fs.StringVar(&state, "state", "", "directory to keep the forwarder in; ~/.local/share/fintan by default")
	})
	if err != nil {
		return err
	}
	if cfg.Containers.Socket == "" {
		return errors.New("the configuration has no [containers] socket, so the daemon starts containers itself and this process has nothing to do")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)
	asker, err := user.Lookup(cfg.Containers.AskedBy)
	if err != nil {
		return fmt.Errorf("[containers] asked_by: %w", err)
	}
	uid, err := strconv.ParseUint(asker.Uid, 10, 32)
	if err != nil {
		return fmt.Errorf("[containers] asked_by: %w", err)
	}
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		state = filepath.Join(home, ".local", "share", "fintan")
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	name, err := boxName(cfg)
	if err != nil {
		return err
	}
	runner, sockets, err := ownPodman(state, name)
	if err != nil {
		return err
	}
	defer os.RemoveAll(sockets)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln, err := starter.ListenAt(cfg.Containers.Socket)
	if err != nil {
		return err
	}
	log.Info("starting containers for "+cfg.Containers.AskedBy, "socket", cfg.Containers.Socket, "version", version)
	return (&starter.Server{
		Runner: runner, Image: cfg.Containers.Image, Sockets: sockets, Log: log,
		Limits: limits(cfg), AtOnce: cfg.Containers.AtOnce,
		Allow: func(got uint32) bool { return uint64(got) == uid },
	}).Serve(ctx, ln)
}

func limits(cfg *config.Config) cell.Limits {
	return cell.Limits{
		Memory: cfg.Containers.MemoryBytes(), Processes: cfg.Containers.Processes,
		CPUs: cfg.Containers.CPUs, Disk: cfg.Containers.DiskBytes(), Kept: cfg.Containers.KeptBytes(),
	}
}

// socketDir is where the broker's sockets are made, emptied of what an
// earlier daemon left. A socket's path may be about a hundred bytes long
// and no more, so the session's own directory is used where there is one,
// and the data directory otherwise.
func socketDir(dataDir, box string) (string, error) {
	dir := filepath.Join(dataDir, "sockets")
	if run := os.Getenv("XDG_RUNTIME_DIR"); run != "" {
		dir = filepath.Join(run, "fintan-"+box)
	}
	if len(dir) > 80 {
		return "", fmt.Errorf("the directory for the containers' sockets, %s, is too long a path for a socket: "+
			"keep the data directory somewhere with a shorter one", dir)
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("clear the containers' sockets: %w", err)
	}
	return dir, nil
}
