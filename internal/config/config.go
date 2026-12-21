// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config reads the operator's configuration file. Everything a
// person on the box can change lives in the stores; this file holds only
// what the operator decides before anybody can sign in: where the box
// listens, which certificate it serves, and which model answers.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// Config is the whole configuration file.
type Config struct {
	// DataDir holds the box database and one directory per person.
	// Empty means $XDG_DATA_HOME/fintan.
	DataDir string `toml:"data_dir"`

	Server Server `toml:"server"`
	Model  Model  `toml:"model"`
	// Models lists the other models the same endpoint serves, which people
	// may choose for a conversation in place of the default above.
	Models []Listed `toml:"models"`
	Search Search   `toml:"search"`
	// Containers is where personas run code. Leaving it out is a supported
	// setup: the box then runs none, and nobody can be given them.
	Containers Containers `toml:"containers"`
}

// Server is how the box is reached.
type Server struct {
	// Listen is the address to bind, such as ":443".
	Listen string `toml:"listen"`
	// Origin is the address people type, such as
	// "https://fintan.example.org". Passkeys are bound to its host, so it
	// must be the name the certificate is for and must not change once
	// people have joined: every passkey would stop working.
	Origin string `toml:"origin"`
	// Cert and Key are the certificate chain and private key, in PEM. The
	// box does not issue certificates; it serves the one it is pointed at
	// and reloads it when the files change.
	Cert string `toml:"cert"`
	Key  string `toml:"key"`
}

// Model is the endpoint and the box's default model: the one a new
// conversation starts on and the one that runs with nobody there.
type Model struct {
	// Endpoint is an OpenAI-compatible base URL ending in /v1.
	Endpoint string `toml:"endpoint"`
	Name     string `toml:"model"`
	// Label is what the page calls the model. Empty means its name.
	Label string `toml:"label"`
	// APIKeyFile names a file holding the key, so the key itself is never in
	// this file. Empty means the endpoint needs none.
	APIKeyFile string `toml:"api_key_file"`
	// ContextWindow is the model's window in tokens. Zero leaves compaction
	// off, and a long conversation then stops when it outgrows the window.
	ContextWindow int `toml:"context_window"`
	// MaxTokens caps one reply. Zero leaves the server's own default.
	MaxTokens int `toml:"max_tokens"`
	// CompactAt is how full the window is, in percent, when the older parts
	// of a conversation are condensed. Zero leaves it as late as the window
	// allows.
	CompactAt int `toml:"compact_at"`
	// Images says the model can see pictures, so that people may send them.
	// The endpoint does not say it. Set for a model that cannot, every turn
	// of a conversation with a picture in it fails.
	Images bool `toml:"images"`
	// FirstReply is how long to wait for the model server to send anything
	// back, such as "10m", before the turn is given up. It covers loading a
	// model and reading a long conversation, so it is generous. It applies to
	// every listed model.
	FirstReply string `toml:"first_reply"`

	firstReply time.Duration
}

// DefaultFirstReply is long enough for a large model to load and read a full
// window, and short enough that a model server that has stopped answering
// does not hold up the household's one model call for long.
const DefaultFirstReply = 10 * time.Minute

// FirstReplyWait is first_reply as read.
func (m Model) FirstReplyWait() time.Duration { return m.firstReply }

// Listed is one more model at the same endpoint. The list is how an operator
// decides what is offered, and it carries each model's window because the
// endpoint does not say it.
type Listed struct {
	// Name is the model's name at the endpoint.
	Name  string `toml:"model"`
	Label string `toml:"label"`
	// ContextWindow is this model's window in tokens.
	ContextWindow int `toml:"context_window"`
	// CompactAt is as under [model], for this model alone. It is not taken
	// from there: a share that suits a very large window condenses a small
	// one almost at once.
	CompactAt int `toml:"compact_at"`
	// Restricted keeps the model from everyone but the operator until the
	// operator offers it to a person. The default cannot be restricted,
	// which is why it has no such setting: every new conversation and
	// every task uses it.
	Restricted bool `toml:"restricted"`
	// Images is as under [model], for this model alone.
	Images bool `toml:"images"`
}

// Search is the web search service. Leaving it out is a supported setup: the
// box then has no web search and personas are told so.
type Search struct {
	// SearXNG is the base URL of an instance with the JSON format enabled.
	SearXNG string `toml:"searxng"`
	// CAFile names a PEM file of authorities to trust for it, for an
	// instance behind a private one.
	CAFile string `toml:"ca_file"`
}

// Containers is what the operator lets code use. The image and the ceilings
// are theirs because the hardware is, and the models share it. Who is given
// containers is not here: the file knows no people.
type Containers struct {
	// Socket is where the process that starts containers is asked, when
	// that is another than the daemon: "fintan containers", under an
	// account of its own. Empty means the daemon starts them itself.
	Socket string `toml:"socket"`
	// AskedBy is the account the daemon runs as, and the only one that
	// process answers. It goes with Socket.
	AskedBy string `toml:"asked_by"`
	// Image is what every container is made from, one for everyone. It is
	// the operator's disk and their pull from a registry.
	Image string `toml:"image"`
	// Memory is the most one container may hold, such as "1g". Swap is not
	// added to it.
	Memory string `toml:"memory"`
	// Processes is how many one container may have at once.
	Processes int `toml:"processes"`
	// CPUs is how many processors' worth of time one container may use.
	CPUs float64 `toml:"cpus"`
	// Disk is how much one container may have written before its next
	// command is refused, such as "2g". It is checked between commands; no
	// limit stops a single command.
	Disk string `toml:"disk"`
	// Kept is how much one person's kept directory may hold before their
	// containers' next command is refused, such as "2g". It is checked the
	// same way.
	Kept string `toml:"kept"`
	// CommandTimeout is how long one command may run, such as "10m".
	CommandTimeout string `toml:"command_timeout"`
	// Idle is how long a container sits unused before its processes are
	// stopped, such as "10m". Its files are kept.
	Idle string `toml:"idle"`
	// AtOnce is how many containers may run at once, everyone's together.
	// The limits above are each container's own.
	AtOnce int `toml:"at_once"`

	memory, disk, kept   int64
	commandTimeout, idle time.Duration
}

// What a container may use when the section names an image and nothing
// more.
const (
	DefaultContainerMemory    = 1 << 30
	DefaultContainerProcesses = 256
	DefaultContainerCPUs      = 2
	DefaultContainerDisk      = 2 << 30
	DefaultContainerKept      = 2 << 30
	DefaultCommandTimeout     = 10 * time.Minute
	DefaultContainerIdle      = 10 * time.Minute
	DefaultContainersAtOnce   = 4
)

// Enabled reports whether the box runs containers at all.
func (c Containers) Enabled() bool { return c.Image != "" }

// MemoryBytes, DiskBytes, KeptBytes, Timeout and IdleFor are the settings
// as read.
func (c Containers) MemoryBytes() int64     { return c.memory }
func (c Containers) DiskBytes() int64       { return c.disk }
func (c Containers) KeptBytes() int64       { return c.kept }
func (c Containers) Timeout() time.Duration { return c.commandTimeout }
func (c Containers) IdleFor() time.Duration { return c.idle }

func (c *Containers) resolve() error {
	if c.Image == "" {
		if *c != (Containers{}) {
			return errors.New("[containers] needs image, the image every container is made from")
		}
		return nil
	}
	if (c.Socket == "") != (c.AskedBy == "") {
		return errors.New("[containers] socket and asked_by go together: where the process that starts containers is asked, and the account it answers")
	}
	if c.Socket != "" && (!filepath.IsAbs(c.Socket) || len(c.Socket) > 100) {
		return errors.New("[containers] socket is a whole path from the root, of at most a hundred letters")
	}
	var err error
	if c.memory, err = size("memory", c.Memory, DefaultContainerMemory); err != nil {
		return err
	}
	if c.disk, err = size("disk", c.Disk, DefaultContainerDisk); err != nil {
		return err
	}
	if c.kept, err = size("kept", c.Kept, DefaultContainerKept); err != nil {
		return err
	}
	// Below this a shell does not start at all, and the refusal would be
	// podman's and not this file's.
	if c.memory < 16<<20 {
		return errors.New("[containers] memory is under 16m, which starts nothing")
	}
	if c.Processes == 0 {
		c.Processes = DefaultContainerProcesses
	}
	if c.Processes < 8 {
		return errors.New("[containers] processes is under 8, which runs nothing")
	}
	if c.CPUs == 0 {
		c.CPUs = DefaultContainerCPUs
	}
	if c.CPUs < 0.1 {
		return errors.New("[containers] cpus is under 0.1")
	}
	if c.commandTimeout, err = span("[containers] command_timeout", c.CommandTimeout, DefaultCommandTimeout); err != nil {
		return err
	}
	if c.idle, err = span("[containers] idle", c.Idle, DefaultContainerIdle); err != nil {
		return err
	}
	if c.AtOnce == 0 {
		c.AtOnce = DefaultContainersAtOnce
	}
	if c.AtOnce < 0 {
		return errors.New("[containers] at_once is how many containers may run at once, one or more")
	}
	return nil
}

// size reads "512m", "2g" or a number of bytes.
func size(name, v string, def int64) (int64, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return def, nil
	}
	mult := int64(1)
	switch v[len(v)-1] {
	case 'k':
		mult, v = 1<<10, v[:len(v)-1]
	case 'm':
		mult, v = 1<<20, v[:len(v)-1]
	case 'g':
		mult, v = 1<<30, v[:len(v)-1]
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 || n > (1<<62)/mult {
		return 0, fmt.Errorf("[containers] %s is not a size such as \"512m\" or \"2g\"", name)
	}
	return n * mult, nil
}

// span reads a length of time such as "10m", of a second or more.
func span(name, v string, def time.Duration) (time.Duration, error) {
	if strings.TrimSpace(v) == "" {
		return def, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil || d < time.Second {
		return 0, fmt.Errorf("%s is not a length of time such as \"10m\"", name)
	}
	return d, nil
}

// Load reads and validates the file at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("there is no configuration file at %s; name another with -config or FINTAN_CONFIG, or start from fintan.example.toml", path)
	}
	if err != nil {
		return nil, err
	}
	var c Config
	dec := toml.NewDecoder(strings.NewReader(string(raw)))
	// A misspelt key is refused. Otherwise a typo in `cert` or `origin` is
	// read as "not set", and the box starts in a state nobody chose.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			return nil, fmt.Errorf("%s: unknown setting:\n%s", path, strict.String())
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.resolve(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) resolve() error {
	// Both accounts read this file and tell the box's containers by its
	// data directory, so it has to read the same to each.
	if c.Containers.Socket != "" && !filepath.IsAbs(c.DataDir) {
		return errors.New("with [containers] socket set, data_dir is to be written out, as a whole path from the root")
	}
	if c.DataDir == "" {
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("data_dir is not set and no home directory was found: %w", err)
			}
			base = filepath.Join(home, ".local", "share")
		}
		c.DataDir = filepath.Join(base, "fintan")
	}
	// With no [server] section at all the box is for the machine it runs
	// on: nothing to buy and nothing to install before it can be tried.
	if c.Server == (Server{}) {
		c.Server.Listen = "127.0.0.1:" + LocalPort
		c.Server.Origin = "http://localhost:" + LocalPort
	}
	if c.Server.Listen == "" {
		c.Server.Listen = ":443"
	}
	if _, _, err := net.SplitHostPort(c.Server.Listen); err != nil {
		return fmt.Errorf("[server] listen %q is not host:port", c.Server.Listen)
	}
	if _, err := c.RPID(); err != nil {
		return err
	}
	if c.Local() {
		// Plain HTTP is safe to serve only where nothing but this machine
		// can connect. Bound anywhere else, sessions and everything said
		// would cross the network in the clear.
		host, _, _ := net.SplitHostPort(c.Server.Listen)
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("[server] listen %q must be 127.0.0.1 or [::1] when the origin is http://localhost: without a certificate fintan serves this machine only", c.Server.Listen)
		}
		if c.Server.Cert != "" || c.Server.Key != "" {
			return errors.New("[server] cert and key are set but the origin is http; use an https origin to serve them")
		}
	} else if c.Server.Cert == "" || c.Server.Key == "" {
		return errors.New("[server] cert and key are both required for an https origin")
	}
	if c.Model.Endpoint == "" || c.Model.Name == "" {
		return errors.New("[model] endpoint and model are both required")
	}
	if c.Model.ContextWindow < 0 || c.Model.MaxTokens < 0 {
		return errors.New("[model] context_window and max_tokens cannot be negative")
	}
	if err := checkCompactAt(c.Model.CompactAt, c.Model.ContextWindow); err != nil {
		return fmt.Errorf("[model] %w", err)
	}
	var err error
	if c.Model.firstReply, err = span("[model] first_reply", c.Model.FirstReply, DefaultFirstReply); err != nil {
		return err
	}
	seen := map[string]bool{c.Model.Name: true}
	for _, m := range c.Models {
		switch {
		case m.Name == "":
			return errors.New("[[models]] each need model, the name at the endpoint")
		case seen[m.Name]:
			return fmt.Errorf("[[models]] %q is listed twice, or is the default under [model]", m.Name)
		case m.ContextWindow < 0:
			return fmt.Errorf("[[models]] %q: context_window cannot be negative", m.Name)
		}
		if err := checkCompactAt(m.CompactAt, m.ContextWindow); err != nil {
			return fmt.Errorf("[[models]] %q: %w", m.Name, err)
		}
		seen[m.Name] = true
	}
	if err := c.Containers.resolve(); err != nil {
		return err
	}
	if c.Search.SearXNG != "" {
		u, err := url.Parse(c.Search.SearXNG)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("[search] searxng %q is not an http(s) address", c.Search.SearXNG)
		}
	}
	return nil
}

// checkCompactAt refuses a level that means nothing for the window it is a
// share of.
func checkCompactAt(percent, window int) error {
	switch {
	case percent == 0:
		return nil
	case percent < 10 || percent > 95:
		return errors.New("compact_at is a percentage of the window, from 10 to 95")
	case window == 0:
		return errors.New("compact_at needs context_window: it is a share of it")
	}
	return nil
}

// RPID is the host passkeys are bound to: the origin's host, without a port.
func (c *Config) RPID() (string, error) {
	u, err := url.Parse(c.Server.Origin)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("[server] origin %q is not an address like https://fintan.example.org", c.Server.Origin)
	}
	// A browser allows passkeys over plain HTTP at exactly one name.
	local := u.Scheme == "http" && u.Hostname() == "localhost"
	if u.Scheme != "https" && !local {
		return "", fmt.Errorf("[server] origin %q must be https, or http://localhost for this machine only: passkeys do not work anywhere else", c.Server.Origin)
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("[server] origin %q must be a scheme and host only", c.Server.Origin)
	}
	// Every request's Origin header and every passkey ceremony is compared
	// with this string exactly, and a browser only ever sends one spelling:
	// lower case, no default port, no trailing dot. Another spelling would
	// load and then refuse everybody.
	host := strings.ToLower(u.Hostname())
	for _, r := range host {
		if r > 0x7f {
			return "", fmt.Errorf("[server] origin %q must give an international name in its punycode form", c.Server.Origin)
		}
	}
	want := u.Scheme + "://" + host
	if strings.Contains(host, ":") {
		want = u.Scheme + "://[" + host + "]"
	}
	if p := u.Port(); p != "" && p != map[string]string{"https": "443", "http": "80"}[u.Scheme] {
		want += ":" + p
	}
	if got := strings.TrimSuffix(c.Server.Origin, "/"); got != want || strings.HasSuffix(host, ".") {
		return "", fmt.Errorf("[server] origin %q is not how a browser writes it; use %q", c.Server.Origin, strings.TrimSuffix(want, "."))
	}
	return u.Hostname(), nil
}

// LocalPort is where a box with no [server] section listens.
const LocalPort = "8377"

// Local reports whether the box serves only the machine it runs on, over
// plain HTTP at localhost, with no certificate.
func (c *Config) Local() bool { return strings.HasPrefix(c.Server.Origin, "http://") }

// CanonicalOrigin is the origin exactly as a browser sends it: no trailing
// slash.
func (c *Config) CanonicalOrigin() string { return strings.TrimSuffix(c.Server.Origin, "/") }

// APIKey reads the model's key from its file. A missing file is an error
// rather than "no key": the operator named one, so starting without it would
// send requests the endpoint refuses, one confused person at a time.
func (c *Config) APIKey() (string, error) {
	if c.Model.APIKeyFile == "" {
		return "", nil
	}
	raw, err := os.ReadFile(c.Model.APIKeyFile)
	if err != nil {
		return "", fmt.Errorf("[model] api_key_file: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}
