// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"context"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/egress"
	"github.com/TaraTheStar/fintan/internal/guard"
)

// withBroker gives a real Manager a real broker, whose upstream is a
// listener on this machine that answers "hello" to whatever reaches it, so
// nothing here touches a network. It needs bin/fintan built, since the
// forwarder is fintan's own binary.
func withBroker(t *testing.T, m *Manager, p *Podman) {
	t.Helper()
	bin, err := filepath.Abs("../../bin/fintan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("bin/fintan is not built (run `make`): %v", err)
	}
	// Under the home directory and not the system's temporary one, which
	// rootless podman may not be able to mount from.
	base, err := os.MkdirTemp(filepath.Dir(bin), "cell-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	p.Rootfs = filepath.Join(base, "forwarder")
	if err := stageBinary(p.Rootfs, bin); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("hello\n"))
			c.Close()
		}
	}()
	broker := &egress.Broker{Dir: filepath.Join(base, "sockets"),
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, ln.Addr().String())
		}}
	m.Open = brokerLeases(broker)
}

// brokerLeases opens a lease of a real broker for each container, as the
// daemon does.
func brokerLeases(b *egress.Broker) func(name string, refused func(string, bool)) (Lease, error) {
	return func(name string, refused func(string, bool)) (Lease, error) {
		l, err := b.Open(egress.Holder{Name: name, Grows: true, Agent: strings.TrimPrefix(name, "fintan-"),
			Refused: func(target string, why egress.Refusal) { refused(target, why == egress.Home) }})
		if err != nil {
			return nil, err
		}
		return testLease{l}, nil
	}
}

type testLease struct{ *egress.Lease }

func (l testLease) SetLogins(logins []Login) error {
	out := make(map[string]egress.Login, len(logins))
	for _, g := range logins {
		out[g.Host] = egress.Login{Name: g.Name, Header: g.Header, Value: g.Value, Certificate: g.Certificate}
	}
	return l.Lease.SetLogins(out)
}

func (l testLease) SetKeys(keys []SSHKey) error {
	out := make(map[string]egress.SSHKey, len(keys))
	for _, k := range keys {
		out[k.Host] = egress.SSHKey{Name: k.Name, User: k.User, Public: k.Public, Host: k.HostKey, Signer: k.Signer}
	}
	return l.Lease.SetKeys(out)
}

// connect asks the proxy a command was told of for a host, with nothing but
// the shell and busybox, and prints the proxy's status line and the first
// line that came through. Its sending side is held open a moment: a client
// that has finished sending before the proxy has dialled looks to the proxy
// like one that has gone.
const connect = `p=${https_proxy#http://}; (printf 'CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n' "$H" "$H"; sleep 1) | nc -w 5 "${p%:*}" "${p#*:}" | tr -d '\r' | grep -v '^$' | head -2`

// A container reaches a host its lease names, through its forwarder and the
// broker, and no other; it is told which it was refused; and a host given
// while it runs is reachable with nothing restarted.
func TestRealContainerReachesOnlyWhatItsLeaseNames(t *testing.T) {
	m, p := realManager(t, Limits{})
	withBroker(t, m, p)
	ctx := context.Background()
	try := func(hosts []string, target string) Result {
		t.Helper()
		res, err := m.Run(ctx, key, hosts, "H="+target+"; "+connect)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Nothing granted: the proxy is there and refuses, and says what.
	res := try(nil, "pypi.org:443")
	if !strings.Contains(res.Output, "403") || strings.Contains(res.Output, "hello") {
		t.Fatalf("with nothing granted: %q", res.Output)
	}
	if len(res.Refused) != 1 || res.Refused[0].Host != "pypi.org:443" || res.Refused[0].Home {
		t.Errorf("Refused = %+v", res.Refused)
	}

	res = try([]string{"pypi.org:443"}, "pypi.org:443")
	if !strings.Contains(res.Output, "200") || !strings.Contains(res.Output, "hello") {
		t.Fatalf("with the host granted: %q", res.Output)
	}
	if len(res.Refused) != 0 {
		t.Errorf("Refused = %+v after a connection that was let", res.Refused)
	}
	if res := try([]string{"pypi.org:443"}, "pypi.org:80"); !strings.Contains(res.Output, "403") {
		t.Errorf("the same host on another port: %q", res.Output)
	}

	// Still nothing but the proxy: no route out, and no way to the socket.
	// The proxy's address is given with each command and is no part of
	// the container, whose configuration anything on the account can
	// print.
	res = run(t, m, key, "ip route; ls /run/egress.sock 2>&1")
	if strings.Contains(res.Output, "default") || !strings.Contains(res.Output, "No such file") {
		t.Errorf("a container with a forwarder beside it: %q", res.Output)
	}
	// And what is mounted is its person's kept directory, and the directory
	// its SSH agent is in, which it cannot write.
	conf, err := exec.Command("podman", "inspect", "-f", "{{.Config.Env}} {{range .Mounts}}{{.Type}}:{{.Destination}}:{{.RW}};{{end}}", m.Name(key)).CombinedOutput()
	if err != nil || strings.Contains(strings.ToLower(string(conf)), "proxy") || !strings.HasSuffix(strings.TrimSpace(string(conf)), "] volume:/keep:true;bind:/run/fintan:false;") {
		t.Errorf("the container's configuration: %q, %v", conf, err)
	}

	// A host given while a command runs is reachable by that command.
	var late Result
	var wg sync.WaitGroup
	wg.Go(func() { late = try([]string{"pypi.org:443"}, "late.example:443; sleep 4; "+connect) })
	time.Sleep(2 * time.Second)
	m.SetHosts(key, []string{"pypi.org:443", "late.example:443"})
	wg.Wait()
	if !strings.Contains(late.Output, "hello") {
		t.Errorf("a host given while the command ran: %q", late.Output)
	}

	// The forwarder is stopped with the container and comes back with it.
	if err := p.Stop(ctx, m.Name(key)); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("podman", "ps", "--filter", "label=fintan.box="+p.Box, "--format", "{{.Names}}").Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Errorf("still running after a stop: %q", out)
	}
	if res := try([]string{"pypi.org:443"}, "pypi.org:443"); !strings.Contains(res.Output, "hello") {
		t.Errorf("after a stop and a start: %q", res.Output)
	}

	// A daemon that starts again has a new lease on a new socket, and the
	// forwarder left from before is made again on it.
	again := &Manager{Runner: p, Box: p.Box, Image: m.Image, Idle: m.Idle, Open: m.Open}
	defer again.Close()
	res, err = again.Run(ctx, key, []string{"pypi.org:443"}, "H=pypi.org:443; "+connect)
	if err != nil || !strings.Contains(res.Output, "hello") {
		t.Errorf("with a new daemon's lease: %q, %v", res.Output, err)
	}

	// Removal takes the forwarder and the network too.
	if err := again.Remove(ctx, key); err != nil {
		t.Fatal(err)
	}
	if left, _ := p.List(ctx); len(left) != 0 {
		t.Errorf("after removal: %+v", left)
	}
}

// The forwarder is given nothing to do anything with.
func TestRealForwarderHoldsNothing(t *testing.T) {
	m, p := realManager(t, Limits{})
	withBroker(t, m, p)
	run(t, m, key, "true")
	fwd := forwarderOf(m.Name(key))
	out, err := exec.Command("podman", "inspect", "-f",
		"{{.HostConfig.ReadonlyRootfs}} {{.EffectiveCaps}} {{.HostConfig.Memory}} {{.HostConfig.PidsLimit}} {{len .Mounts}}", fwd).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "true [] 67108864 64 1" {
		t.Errorf("the forwarder is read-only, capabilities, memory, processes, mounts = %q", got)
	}
}

// The use the network is for, over the real internet: a container of a
// person's own range of users installs a package and fetches a page, with
// exactly the hosts that takes, and is refused one more.
// FINTAN_TEST_PODMAN_NET=1 as well, since it leaves the machine.
func TestRealContainerInstallsAndFetches(t *testing.T) {
	if os.Getenv("FINTAN_TEST_PODMAN_NET") == "" {
		t.Skip("set FINTAN_TEST_PODMAN_NET=1 to reach the internet from a container")
	}
	m, p := realManager(t, Limits{Memory: 512 << 20, Processes: 128})
	withBroker(t, m, p)
	// The broker's real dialer, which resolves and refuses the home network.
	base := filepath.Dir(p.Rootfs)
	broker := &egress.Broker{Dir: filepath.Join(base, "real")}
	m.Open = brokerLeases(broker)
	ctx := context.Background()
	k := Key{Person: "p1", Conversation: "c1", Range: 3}

	res, err := m.Run(ctx, k, nil, "apk add --no-cache curl 2>&1 | tail -3")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Refused) == 0 {
		t.Fatalf("installing with no host given was not refused: %q", res.Output)
	}
	mirror := res.Refused[0].Host
	t.Logf("the image's package mirror is %s", mirror)

	hosts := []string{mirror, "example.org:443"}
	res, err = m.Run(ctx, k, hosts, "apk add --no-cache curl >/dev/null 2>&1; curl -sS -o /dev/null -w '%{http_code}\n' https://example.org; curl -sS -o /dev/null -m 10 https://example.com 2>&1 | tail -1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Output, "200\n") {
		t.Errorf("installing curl and fetching a page: %q", res.Output)
	}
	if len(res.Refused) != 1 || res.Refused[0].Host != "example.com:443" {
		t.Errorf("Refused = %+v, want the one host not given", res.Refused)
	}
	// What was installed is there at the next command, as its person's user.
	res = run(t, m, k, "command -v curl; id -u")
	if res.Output != "/usr/bin/curl\n0\n" {
		t.Errorf("at the next command: %q", res.Output)
	}
}

// A login is used for a container that never holds it. The broker answers
// the host's TLS with the lease's own authority, which the container is
// made to trust, and adds the login on the way out. curl, git and Python
// each have to accept that. FINTAN_TEST_PODMAN_NET=1 as well, since they
// are installed from the image's mirror.
//
// The host is a server on this machine that says what it was sent. The
// broker is pointed at it under the name example.com; everything else goes
// through the broker's real dialer.
func TestRealContainerUsesALoginItNeverHolds(t *testing.T) {
	if os.Getenv("FINTAN_TEST_PODMAN_NET") == "" {
		t.Skip("set FINTAN_TEST_PODMAN_NET=1 to reach the internet from a container")
	}
	m, p := realManager(t, Limits{Memory: 512 << 20, Processes: 128})
	withBroker(t, m, p)
	const value = "Bearer ghp_quagga-held-outside-0123456789"
	var mu sync.Mutex
	var seen []string
	host := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/repo.git/") {
			// Enough of a git server to see that git asked, with the login.
			http.Error(w, "no such repository", http.StatusNotFound)
			return
		}
		io.WriteString(w, "signed in\n")
	}))
	defer host.Close()
	roots := x509.NewCertPool()
	roots.AddCert(host.Certificate())
	var real net.Dialer
	broker := &egress.Broker{Dir: filepath.Join(filepath.Dir(p.Rootfs), "login"), Roots: roots,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == "example.com:443" {
				return real.DialContext(ctx, network, host.Listener.Addr().String())
			}
			return guard.Dial(nil)(ctx, network, addr)
		}}
	m.Open = brokerLeases(broker)
	ctx := context.Background()
	k := Key{Person: "p1", Conversation: "c1", Range: 4}
	login := Login{Host: "example.com:443", Name: "GH_LOGIN", Header: "Authorization", Value: func() (string, error) { return value, nil }}
	sent := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}

	// The image's own wget speaks to an HTTPS proxy in a way no tunnel
	// answers, for any host, so curl is installed to try with.
	res, err := m.Run(ctx, k, nil, "apk add --no-cache curl 2>&1 | tail -3")
	if err != nil || len(res.Refused) == 0 {
		t.Fatalf("finding the image's mirror: %q %v", res.Output, err)
	}
	mirror := res.Refused[0].Host
	if res, _ := m.Run(ctx, k, []string{mirror}, "apk add --no-cache curl git python3 >/dev/null 2>&1; echo $?"); res.Output != "0\n" {
		t.Fatalf("installing curl, git and python3: %q", res.Output)
	}

	// Without the login the host is a tunnel the container's own TLS goes
	// through, to a certificate nothing in the container trusts.
	res, err = m.RunGiven(ctx, k, Given{Hosts: []string{"example.com:443"}}, "curl -sS https://example.com/plain 2>&1 | tail -1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, "signed in") || len(sent()) != 0 {
		t.Fatalf("with no login the container reached the host as if it trusted it: %q", res.Output)
	}

	given := Given{Logins: []Login{login}}
	res, err = m.RunGiven(ctx, k, given, "curl -sS https://example.com/first")
	if err != nil {
		t.Fatal(err)
	}
	if got := sent(); res.Output != "signed in\n" || len(got) != 1 || got[0] != "GET /first "+value {
		t.Fatalf("with the login: printed %q, the host was sent %q", res.Output, got)
	}
	// The container holds nothing of it: not in a variable, not in a file,
	// not in its configuration. The search is shown to find what is there.
	res, err = m.RunGiven(ctx, k, given, "echo ghp_quagga-planted > /work/planted; env | grep -c ghp_quagga; grep -rl ghp_quagga /etc /usr/local /work /tmp /root 2>/dev/null; rm /work/planted")
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "0\n/work/planted\n" {
		t.Errorf("the container holds the login: %q", res.Output)
	}
	inspect, _ := exec.Command("podman", "inspect", m.Name(k)).Output()
	if len(inspect) == 0 || strings.Contains(string(inspect), "ghp_quagga") {
		t.Error("the login is in the container's configuration")
	}
	// What the container sends under the same header is replaced.
	res, _ = m.RunGiven(ctx, k, given, "curl -sS -H 'Authorization: Bearer made-up' https://example.com/own")
	if got := sent(); len(got) != 1 || got[0] != "GET /own "+value {
		t.Errorf("a header of the container's own reached the host as %q (%q)", got, res.Output)
	}
	// Another host beside it is still end to end.
	if res, _ := m.RunGiven(ctx, k, Given{Hosts: []string{"example.org:443"}, Logins: []Login{login}}, "curl -sS -o /dev/null -w '%{http_code}\n' https://example.org/"); res.Output != "200\n" {
		t.Errorf("a host with no login, beside one with: %q", res.Output)
	}
	// Taken back, the host is a plain tunnel again and the container's TLS
	// refuses it.
	res, _ = m.RunGiven(ctx, k, Given{Hosts: []string{"example.com:443"}}, "curl -sS https://example.com/after 2>&1 | tail -1")
	if strings.Contains(res.Output, "signed in") || len(sent()) != 0 {
		t.Errorf("after the login was taken back: %q", res.Output)
	}

	given.Hosts = []string{mirror}
	for _, c := range []struct{ name, command, want string }{
		{"python", `python3 -c "import urllib.request; print(urllib.request.urlopen('https://example.com/python').read().decode(), end='')"`, "GET /python " + value},
		{"git", "git ls-remote https://example.com/repo.git 2>&1 | tail -1", "GET /repo.git/info/refs " + value},
		// Installing ca-certificates rebuilds the system's roots. The
		// authority is still among them after.
		{"curl after the roots were rebuilt", "apk add --no-cache ca-certificates >/dev/null 2>&1; update-ca-certificates >/dev/null 2>&1; curl -sS https://example.com/rebuilt", "GET /rebuilt " + value},
	} {
		res, err := m.RunGiven(ctx, k, given, c.command)
		if err != nil {
			t.Fatal(err)
		}
		got := sent()
		if len(got) == 0 || got[0] != c.want {
			t.Errorf("%s: the host was sent %q; the command printed %q", c.name, got, res.Output)
		} else {
			t.Logf("%s accepted the lease's authority", c.name)
		}
	}
}
