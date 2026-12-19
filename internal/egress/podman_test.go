// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The real-podman half of box egress: a box with no route to anything reaches an
// allowed host through the forwarder and the broker, and is refused a host one
// character different. Everything here is the real thing — a real `--internal`
// network, the real `fintan forward` binary under `--rootfs`, a real container.
//
// It is skipped on a machine without podman, matching internal/cell's
// convention: the argv and the policy are unit-tested without a container, and
// a real box is driven only where one exists.

// boxImage is the image the test box runs from. It needs a client that speaks
// HTTP proxy CONNECT, which rules out plain alpine (busybox wget resolves the
// target itself rather than delegating). This one is chosen for carrying curl
// already: the box has no route, so nothing can be installed at test time.
const boxImage = "docker.io/library/golang:1.26-bookworm"

func podmanAvailable(t *testing.T) {
	t.Helper()
	// Containers are started only when asked for, as every test that needs
	// something outside the repository is: FINTAN_TEST_PODMAN=1.
	if os.Getenv("FINTAN_TEST_PODMAN") == "" {
		t.Skip("set FINTAN_TEST_PODMAN=1 to start containers")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skipf("podman not available: %v", err)
	}
}

// stageForwarder builds the static fintan binary into a directory podman can
// use as a --rootfs. This is the claim under test: the
// forwarder needs no image because every binary this project builds is
// statically linked (CGO_ENABLED=0, sqlite being pure Go).
func stageForwarder(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ftrootfs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// The bind-mount target's parent must exist inside the rootfs.
	if err := os.MkdirAll(filepath.Join(dir, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "fintan"), "./cmd/fintan")
	build.Dir = "../.."
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fintan for --rootfs: %v\n%s", err, out)
	}
	return dir
}

func podmanRun(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("podman", args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func TestBoxReachesAllowedHostThroughBroker(t *testing.T) {
	podmanAvailable(t)

	// The upstream the grant will open. TLS, because the broker tunnels CONNECT
	// and refuses to forward cleartext — so this is the real traffic shape.
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("reached-the-allowed-host"))
	}))
	defer upstream.Close()
	upstreamAddr := strings.TrimPrefix(upstream.URL, "https://")

	// The broker maps the granted *name* onto that server. Overriding the
	// dialer is what lets the test use a loopback upstream: the default dialer
	// refuses reserved addresses on purpose (TestDefaultDialerRefusesReservedAddresses).
	d := &dialRecorder{}
	b, logbuf := testBroker(t, nil)
	b.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		d.mu.Lock()
		d.asked = append(d.asked, addr)
		d.mu.Unlock()
		if addr != "allowed.test:443" {
			return nil, &net.AddrError{Err: "not the allowed host", Addr: addr}
		}
		return net.Dial("tcp", upstreamAddr)
	}

	lease, err := b.Open(Holder{Name: "e2e-egress", Hosts: []string{"allowed.test:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()

	rootfs := stageForwarder(t)

	// A --internal network has no default route at all,
	// so deny-by-default here is structural rather than configured.
	net_ := "ftegress" + filepath.Base(rootfs)
	if out, err := podmanRun(t, "network", "create", "--internal", net_); err != nil {
		t.Fatalf("create network: %v\n%s", err, out)
	}
	t.Cleanup(func() { podmanRun(t, "network", "rm", "-f", net_) })

	fwd := "ftfwd" + filepath.Base(rootfs)
	out, err := podmanRun(t, "run", "-d", "--name", fwd, "--network="+net_,
		"--volume", lease.Socket()+":/run/egress.sock",
		"--rootfs", rootfs, "/fintan", "forward", "--listen", ":8080", "--socket", "/run/egress.sock")
	if err != nil {
		t.Fatalf("run forwarder: %v\n%s", err, out)
	}
	t.Cleanup(func() { podmanRun(t, "rm", "-f", fwd) })
	time.Sleep(1 * time.Second)

	// The box: no route, no external DNS, and a proxy URL carrying no
	// credential.
	//
	// curl rather than busybox wget, deliberately. This asserts the forwarder's
	// actual claim — that the box gets *ordinary* HTTP_PROXY semantics, so unmodified
	// tooling works — and busybox wget cannot test it: its https handling
	// resolves the target itself instead of delegating to the proxy, so it
	// fails with "bad address" on a network that (correctly) has no external
	// resolver. That is a limitation of that client, not of the broker, but it
	// does mean the box's tooling has to speak CONNECT for egress to work.
	proxy := "http://" + fwd + ":8080"
	box := func(target string) (string, error) {
		return podmanRun(t, "run", "--rm", "--network="+net_,
			"--env", "https_proxy="+proxy, "--env", "HTTPS_PROXY="+proxy,
			boxImage, "curl", "-sS", "--max-time", "15", "-k", "https://"+target+"/")
	}

	// The allowed host is reached.
	got, err := box("allowed.test")
	if err != nil || !strings.Contains(got, "reached-the-allowed-host") {
		t.Fatalf("box did not reach the allowed host: %v\n%s\njournal:\n%s", err, got, logbuf.String())
	}

	// And a host one character different is refused — the first negative
	// control.
	got, err = box("allowed.tes")
	if err == nil && strings.Contains(got, "reached-the-allowed-host") {
		t.Errorf("box reached a host one character off the grant: %s", got)
	}
	if !strings.Contains(logbuf.String(), "egress refused") {
		t.Errorf("the refusal is not in the journal:\n%s", logbuf.String())
	}

	// The broker was never asked to dial the refused host — the refusal
	// happened before any connection was opened.
	for _, addr := range d.dialed() {
		if addr != "allowed.test:443" {
			t.Errorf("the broker dialed %q for a refused target", addr)
		}
	}
}

func TestBoxCannotBypassTheBroker(t *testing.T) {
	podmanAvailable(t)

	net_ := "ftbypass"
	podmanRun(t, "network", "rm", "-f", net_)
	if out, err := podmanRun(t, "network", "create", "--internal", net_); err != nil {
		t.Fatalf("create network: %v\n%s", err, out)
	}
	t.Cleanup(func() { podmanRun(t, "network", "rm", "-f", net_) })

	// No default route: the isolation is an absent route, not a filter rule
	// that could be misconfigured into permissiveness.
	out, _ := podmanRun(t, "run", "--rm", "--network="+net_, "docker.io/library/alpine:latest", "ip", "route")
	if strings.Contains(out, "default") {
		t.Errorf("the internal network has a default route; the box is not isolated:\n%s", out)
	}

	// And no external resolution, so the box cannot even reach a real name by
	// accident. The only way out is the proxy, which resolves on its behalf.
	out, _ = podmanRun(t, "run", "--rm", "--network="+net_, "docker.io/library/alpine:latest",
		"nslookup", "api.github.com")
	if !strings.Contains(out, "NXDOMAIN") && !strings.Contains(out, "can't find") {
		t.Errorf("the box resolved an external name on an internal network:\n%s", out)
	}

	// Direct egress fails with no proxy set.
	out, err := podmanRun(t, "run", "--rm", "--network="+net_, "docker.io/library/alpine:latest",
		"wget", "-q", "-T", "5", "-O-", "https://api.github.com/")
	if err == nil {
		t.Errorf("a box on an internal network reached the network directly:\n%s", out)
	}
}

// Alpine behind the broker, on an internal network with no resolver, against
// the real network: a package installed and a page fetched over HTTPS, a host
// not on the list refused, and busybox wget failing as it is recorded to.
// It reaches Alpine's package mirror and example.com, so it runs only when
// asked: FINTAN_TEST_PODMAN_NET=1 beside FINTAN_TEST_PODMAN=1.
func TestAlpineInstallsAndFetchesThroughBroker(t *testing.T) {
	podmanAvailable(t)
	if os.Getenv("FINTAN_TEST_PODMAN_NET") == "" {
		t.Skip("set FINTAN_TEST_PODMAN_NET=1 to reach the real network")
	}
	const image = "docker.io/library/alpine:3"

	b, logbuf := testBroker(t, nil) // the real, guarded dialer
	lease, err := b.Open(Holder{Name: "alpine", Hosts: []string{"cdn.alpinelinux.org:443", "example.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()

	rootfs := stageForwarder(t)
	id := filepath.Base(rootfs)
	netName, fwd, box := "ftnet"+id, "ftfwd"+id, "ftbox"+id
	if out, err := podmanRun(t, "network", "create", "--internal", "--disable-dns", netName); err != nil {
		t.Fatalf("create network: %v\n%s", err, out)
	}
	t.Cleanup(func() { podmanRun(t, "network", "rm", "-f", netName) })
	if out, err := podmanRun(t, "run", "-d", "--name", fwd, "--network="+netName,
		"--volume", lease.Socket()+":/run/egress.sock",
		"--rootfs", rootfs, "/fintan", "forward", "--listen", ":8080", "--socket", "/run/egress.sock"); err != nil {
		t.Fatalf("run forwarder: %v\n%s", err, out)
	}
	t.Cleanup(func() { podmanRun(t, "rm", "-f", "-t", "0", fwd) })
	ip, err := podmanRun(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", fwd)
	if err != nil || ip == "" {
		t.Fatalf("forwarder address: %v %q", err, ip)
	}
	proxy := "http://" + ip + ":8080"

	// The container is made with no proxy in its configuration; each command
	// is given it, which is how a kept container will learn of a network it
	// was granted after it was made.
	if out, err := podmanRun(t, "run", "-d", "--name", box, "--network="+netName, image, "sleep", "infinity"); err != nil {
		t.Fatalf("run box: %v\n%s", err, out)
	}
	t.Cleanup(func() { podmanRun(t, "rm", "-f", "-t", "0", box) })
	in := func(cmd string) (string, error) {
		return podmanRun(t, "exec", "--env", "https_proxy="+proxy, "--env", "HTTPS_PROXY="+proxy,
			"--env", "http_proxy="+proxy, "--env", "HTTP_PROXY="+proxy, box, "sh", "-c", cmd)
	}

	out, err := in("apk add --no-cache curl 2>&1")
	t.Logf("apk add curl: err=%v\n%s", err, out)
	if err != nil {
		t.Fatalf("apk could not install through the broker\njournal:\n%s", logbuf.String())
	}
	out, err = in("curl -sS --max-time 20 -o /dev/null -w '%{http_code}' https://example.com/")
	t.Logf("curl example.com: err=%v %s", err, out)
	if err != nil || out != "200" {
		t.Errorf("curl did not fetch over HTTPS through the broker: %v %q", err, out)
	}
	out, err = in("curl -sS --max-time 20 https://example.org/ 2>&1")
	t.Logf("curl example.org (not listed): err=%v %s", err, out)
	if err == nil {
		t.Errorf("a host not on the list was reached: %s", out)
	}
	out, err = in("curl -sS --max-time 20 http://example.com/ 2>&1")
	t.Logf("curl plain http: err=%v %s", err, out)
	out, err = in("wget -q -T 10 -O /dev/null https://example.com/ 2>&1")
	t.Logf("busybox wget: err=%v %s", err, out)
	out, err = podmanRun(t, "exec", box, "sh", "-c", "curl -sS --max-time 5 https://example.com/ 2>&1; ip route; cat /etc/resolv.conf")
	t.Logf("no proxy given: err=%v\n%s", err, out)
	if !strings.Contains(logbuf.String(), "egress refused") {
		t.Errorf("the refusal is not in the journal:\n%s", logbuf.String())
	}
	t.Logf("journal:\n%s", logbuf.String())
}
