// SPDX-License-Identifier: AGPL-3.0-or-later

package guard

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		in   string
		want string
		why  string
	}{
		{"api.github.com:443", "api.github.com:443", "the ordinary form passes through"},
		{"API.GitHub.COM:443", "api.github.com:443", "DNS is case-insensitive, so the case cannot be a bypass"},
		{"api.github.com.:443", "api.github.com:443", "one trailing dot is the fully-qualified spelling of the same name"},
		{"  api.github.com:443  ", "api.github.com:443", "surrounding whitespace in a hand-typed target"},
		{"192.0.2.1:443", "192.0.2.1:443", "an address literal is a legal target and round-trips"},
		{"[2001:db8::1]:443", "[2001:db8::1]:443", "an IPv6 literal keeps its brackets and stays comparable"},
	}
	for _, c := range cases {
		got, err := Normalize(c.in)
		if err != nil {
			t.Errorf("Normalize(%q) errored: %v — %s", c.in, err, c.why)
			continue
		}
		if got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q — %s", c.in, got, c.want, c.why)
		}
	}
}

func TestNormalizeRejects(t *testing.T) {
	cases := []struct {
		in  string
		why string
	}{
		{"api.github.com", "no port"},
		{"", "empty is not a target"},
		{":443", "no host"},
		{"api.github.com:", "no port"},
		{"api.github.com:https", "a named port would be a second spelling of one port"},
		{"api.github.com:0", "port 0 is not a service"},
		{"api.github.com:65536", "out of range"},
		{"api.github.com:44a3", "a non-numeric port"},
		{"api.github.com..:443", "a doubled trailing dot is malformed, not a politer FQDN"},
	}
	for _, c := range cases {
		if got, err := Normalize(c.in); err == nil {
			t.Errorf("Normalize(%q) = %q with no error, want a refusal — %s", c.in, got, c.why)
		}
	}
}

// payload stands in for data a model tries to carry out in a URL.
const payload = "s3cr3t-payload"

func capture() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

// A call is journalled at INFO by host and origin, and the path and query,
// where a payload rides, never reach the journal.
func TestCallIsJournalledByHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	log, buf := capture()
	target := strings.TrimPrefix(srv.URL, "http://")
	c := Client([]string{target}, log)

	ctx := WithOrigin(context.Background(), "conv:abc")
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/leak/"+payload+"?q="+payload, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	out := buf.String()
	for _, want := range []string{"level=INFO", `msg="outbound call"`, "target=" + target, "origin=conv:abc", "status=200"} {
		if !strings.Contains(out, want) {
			t.Errorf("journal lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, payload) {
		t.Errorf("the URL's payload reached the journal:\n%s", out)
	}
}

// A guard refusal is a WARN, and it does not copy the URL either.
func TestGuardRefusalIsJournalledAtWarn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	log, buf := capture()
	c := Client(nil, log) // loopback not exempted

	_, err := c.Get(srv.URL + "/?q=" + payload)
	if err == nil {
		t.Fatal("loopback fetch was not refused")
	}
	if !strings.Contains(err.Error(), "private or reserved") {
		t.Errorf("refusal does not say why: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "refused by the guard") {
		t.Errorf("refusal not journalled at WARN:\n%s", out)
	}
	if strings.Contains(out, payload) {
		t.Errorf("the URL's payload reached the journal:\n%s", out)
	}
}

// An exemption names one target. Both servers here are on 127.0.0.1, which
// the guard denies, so each reaching or not reaching its handler is a direct
// read of the exemption.
func TestExemptionOpensTheNamedTargetAndNotItsSiblings(t *testing.T) {
	var reachedPrivate, reachedSibling bool
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reachedPrivate = true
	}))
	defer private.Close()
	sibling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reachedSibling = true
	}))
	defer sibling.Close()

	c := Client([]string{strings.TrimPrefix(private.URL, "http://")}, nil)
	if resp, err := c.Get(private.URL); err != nil {
		t.Errorf("the exempted target was refused: %v", err)
	} else {
		resp.Body.Close()
	}
	if _, err := c.Get(sibling.URL); err == nil {
		t.Error("a sibling target on the same client lost the guard")
	}
	if !reachedPrivate {
		t.Error("the exemption did not open its target")
	}
	if reachedSibling {
		t.Error("the guarded sibling was reached")
	}
}

// The case the guard is for: a page a persona may fetch answers with a
// redirect to somewhere it may not. The check is in the dialer, so the second
// hop is refused like a first one would be.
func TestRedirectToAPrivateAddressIsRefused(t *testing.T) {
	var reached bool
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
	}))
	defer inner.Close()
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inner.URL+"/admin", http.StatusFound)
	}))
	defer outer.Close()

	// Only the outer server is exempt, standing in for a public page.
	c := Client([]string{strings.TrimPrefix(outer.URL, "http://")}, nil)
	if _, err := c.Get(outer.URL); err == nil {
		t.Fatal("a redirect to a private address was followed")
	}
	if reached {
		t.Fatal("the private server was reached through a redirect")
	}
}

func TestRedirectLoopStops(t *testing.T) {
	var hops int
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops++
		http.Redirect(w, r, srv.URL+"/again", http.StatusFound)
	}))
	defer srv.Close()
	c := Client([]string{strings.TrimPrefix(srv.URL, "http://")}, nil)
	if _, err := c.Get(srv.URL); err == nil {
		t.Fatal("an endless redirect was followed to the end")
	}
	if hops > maxRedirects+1 {
		t.Fatalf("followed %d hops, limit is %d", hops, maxRedirects)
	}
}
