// SPDX-License-Identifier: AGPL-3.0-or-later

// Package guard is the client a persona fetches the web with. Every
// connection it makes is resolved, checked and pinned before it is dialled,
// so a public name cannot be used to reach a private address, on the first
// hop or on any redirect after it; and every call is journalled by host.
package guard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/TaraTheStar/azoth/netsec"
)

// fetchTimeout bounds one outbound call end to end, and dialTimeout its
// connect.
const (
	fetchTimeout = 30 * time.Second
	dialTimeout  = 15 * time.Second
)

// maxRedirects bounds how many hops one fetch follows.
const maxRedirects = 5

// Client returns the guarded client.
//
// allowPrivate names host:port targets permitted to resolve to a reserved
// address. Nothing in fintan passes one yet; it is how a test reaches its
// own loopback server, and where an operator's exemption will arrive when
// there is somebody to approve it. log nil means slog.Default().
func Client(allowPrivate []string, log *slog.Logger) *http.Client {
	return &http.Client{
		Timeout: fetchTimeout,
		Transport: &audit{base: &http.Transport{
			DialContext: guardedDial(allowPrivate),
			// The address comes from a model, so a connection is not kept
			// for a second request that will rarely come, and a server
			// cannot hold a socket open here by declining to close it.
			DisableKeepAlives: true,
		}, log: log},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			// A redirect to anything but http(s) is refused here; the dialer
			// has already vetted where each http(s) hop actually lands.
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to scheme %q refused", req.URL.Scheme)
			}
			return nil
		},
	}
}

// Dial returns the guarded dialer by itself, for something that carries a
// connection without making an HTTP call of its own: the broker a container
// reaches the network through. It refuses the home's own public address as
// well (home.go).
func Dial(allowPrivate []string) func(context.Context, string, string) (net.Conn, error) {
	return guardedDialWith(allowPrivate, containerDenied)
}

// guardedDial is azoth/netsec's resolve-check-pin Dialer with a per-target
// exemption. The shared Dialer does the careful part: it checks the whole
// resolved set before dialling any of it, pins each vetted address rather
// than re-resolving (so there is no gap between the check and the connect for
// a name to change in), and tries every survivor in order.
func guardedDial(allowPrivate []string) func(context.Context, string, string) (net.Conn, error) {
	return guardedDialWith(allowPrivate, denied)
}

func guardedDialWith(allowPrivate []string, deny func(net.IP) bool) func(context.Context, string, string) (net.Conn, error) {
	exempt := make(map[string]bool, len(allowPrivate))
	for _, t := range allowPrivate {
		if norm, err := Normalize(t); err == nil {
			exempt[norm] = true
		}
	}
	d := &netsec.Dialer{
		Timeout: dialTimeout,
		Deny:    deny,
		Exempt: func(hostport string) bool {
			norm, err := Normalize(hostport)
			return err == nil && exempt[norm]
		},
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := d.DialContext(ctx, network, addr)
		var denied *netsec.DeniedError
		if errors.As(err, &denied) {
			return nil, privateRefusal{denied}
		}
		return conn, err
	}
}

// privateRefusal is the guard's refusal in words a persona can pass on,
// still unwrapping to the netsec.DeniedError so the journal can tell a
// refusal from an ordinary failed dial.
type privateRefusal struct{ denied *netsec.DeniedError }

func (e privateRefusal) Error() string {
	return fmt.Sprintf("refusing to dial %s (%s): it is a private or reserved address, and only public addresses are reachable",
		e.denied.Host, e.denied.IP)
}

func (e privateRefusal) Unwrap() error { return e.denied }

// targetOf renders a request's destination as host:port, the form the journal
// names it in. The port is implied by the scheme when the URL omits it.
func targetOf(req *http.Request) (string, error) {
	if req.URL == nil {
		return "", fmt.Errorf("request has no URL")
	}
	host := req.URL.Hostname()
	if host == "" {
		return "", fmt.Errorf("request URL %q names no host", req.URL.Redacted())
	}
	port := req.URL.Port()
	if port == "" {
		switch strings.ToLower(req.URL.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		default:
			return "", fmt.Errorf("request URL %q has scheme %q; only http and https have a default port",
				req.URL.Redacted(), req.URL.Scheme)
		}
	}
	return Normalize(net.JoinHostPort(host, port))
}

// Normalize renders a host:port target in one canonical form, so the same
// place always reads the same in the journal and in the exemption list:
//
//   - The host is lower-cased, since DNS is case-insensitive.
//   - One trailing dot is stripped; it is the same name fully qualified.
//   - The port must be numeric and is kept as written.
//   - Nothing else is canonicalised. In particular there is no punycode
//     folding and no resolution: a homograph is a different name here.
//
// An address literal round-trips through SplitHostPort/JoinHostPort, so an
// IPv6 target keeps its brackets.
func Normalize(target string) (string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil {
		return "", fmt.Errorf("target %q is not host:port: %w", target, err)
	}
	if host == "" {
		return "", fmt.Errorf("target %q names no host", target)
	}
	// SplitHostPort takes anything between brackets as the host, so what it
	// gives is checked: a name, or an address with colons in it.
	if !hostChars(host) {
		return "", fmt.Errorf("target %q is not a host name or address", target)
	}
	if !numericPort(port) {
		return "", fmt.Errorf("target %q has no numeric port", target)
	}
	host = strings.ToLower(host)
	// One trailing dot is the fully-qualified spelling of the same name, so it
	// is trimmed rather than treated as a distinction.
	host = strings.TrimSuffix(host, ".")
	// What remains must have no empty label. `a..b`, `.a.b` and the `a..` that
	// a second trailing dot leaves behind are malformed names, not politer
	// spellings of a real one.
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("target %q has an empty label in its host", target)
	}
	return net.JoinHostPort(host, port), nil
}

// numericPort reports whether port is a bare decimal port number in range.
// A named port ("https") is refused: it would mean two spellings of one port.
func numericPort(port string) bool {
	if port == "" || len(port) > 5 {
		return false
	}
	n := 0
	for _, r := range port {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	return n > 0 && n <= 65535
}

// audit journals every hop the client makes, by host, and every refusal by
// the guard at WARN.
//
// It exists because enforcement without a record is half a control. The guard
// decides where a call may not go; nothing else says where calls went, so
// without this a persona that carried data out to a host nobody objected to
// would leave no trace.
//
// **Host, never URL.** A payload a model tries to carry out rides in the path
// or the query, so logging the URL would copy the exfiltration into the
// journal in cleartext.
//
// It wraps the transport rather than the client, so it sees every redirect
// hop and not only the first.
type audit struct {
	base http.RoundTripper
	log  *slog.Logger
}

func (a *audit) RoundTrip(req *http.Request) (*http.Response, error) {
	target, terr := targetOf(req)
	if terr != nil {
		target = "?"
	}
	attrs := []any{"target", target, "method", req.Method}
	if o := OriginOf(req.Context()); o != "" {
		attrs = append(attrs, "origin", o)
	}
	resp, err := a.base.RoundTrip(req)
	if err != nil {
		var denied *netsec.DeniedError
		if errors.As(err, &denied) {
			a.logger().Warn("outbound refused by the guard", append(attrs, "ip", denied.IP)...)
			return nil, err
		}
		// Not the error text: a transport error quotes the URL it failed on.
		a.logger().Info("outbound call", append(attrs, "failed", true)...)
		return nil, err
	}
	a.logger().Info("outbound call", append(attrs, "status", resp.StatusCode)...)
	return resp, nil
}

func (a *audit) logger() *slog.Logger {
	if a.log != nil {
		return a.log
	}
	return slog.Default()
}

type originKey struct{}

// WithOrigin labels the outbound calls made under ctx with what made them,
// `conv:<id>` for a conversation, so the journal line names who called as
// well as where. Optional: an unlabelled call is still journalled by host.
func WithOrigin(ctx context.Context, origin string) context.Context {
	if origin == "" {
		return ctx
	}
	return context.WithValue(ctx, originKey{}, origin)
}

// OriginOf returns the label WithOrigin attached, or "".
func OriginOf(ctx context.Context) string {
	o, _ := ctx.Value(originKey{}).(string)
	return o
}

// hostChars reports whether host is written in what a name or an address is
// written in, and is an address if it has a colon in it.
func hostChars(host string) bool {
	if strings.TrimLeft(strings.ToLower(host), "abcdefghijklmnopqrstuvwxyz0123456789-._:") != "" {
		return false
	}
	return !strings.Contains(host, ":") || net.ParseIP(host) != nil
}
