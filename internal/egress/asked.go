// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// askedIdle is how long a request the broker makes for a container may go
// with nothing moving in either direction.
var askedIdle = 5 * time.Minute

// serveAsked fetches an https address for a container that asked for it
// whole, `GET https://host/path`, and not for a tunnel. BusyBox's wget does
// that, and it is the only client in a plain Alpine image: refusing it means
// an approved host cannot be reached until a second one, the package mirror,
// is approved as well.
//
// The cost is that the daemon reads the request and the answer. The
// connection to the host is still encrypted and its certificate checked,
// here, since the container cannot. Everything else is as for a tunnel: the
// same list, the same guard, and a host taken back is cut.
func (l *Lease) serveAsked(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Host
	if r.URL.Port() == "" {
		target = net.JoinHostPort(r.URL.Hostname(), "443")
	}
	norm, err := Normalize(target)
	if err != nil {
		l.refuse(w, target, http.StatusBadRequest, "malformed address")
		return
	}
	if !l.permits(norm) {
		l.refused(norm, Ungiven)
		l.refuse(w, norm, http.StatusForbidden, "this host is not one the container was given")
		return
	}
	g, ok := l.login(norm)
	var t *http.Transport
	if ok {
		t = l.reach(norm, g)
		l.log.Info("egress allowed", "for", l.holder.Name, "lease", l.holder.ID, "login", g.Name)
	} else {
		// Not kept: a login given later needs a transport of its own.
		t = l.transport(norm, g)
		defer t.CloseIdleConnections()
		l.log.Info("egress allowed", "for", l.holder.Name, "lease", l.holder.ID)
	}

	// The server cancels a request when it reads the end of what the client
	// sends. BusyBox's wget ends its side once it has asked and then waits
	// for the answer, which looks the same as having gone. So the request is
	// not tied to that, and one whose client really has gone ends when
	// nothing has moved for a while.
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(r.Context()))
	defer cancel(nil)
	idle := time.AfterFunc(askedIdle, func() { cancel(errIdle) })
	defer idle.Stop()
	r = r.WithContext(ctx)
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = &movingBody{ReadCloser: r.Body, idle: idle}
	}
	l.carry(norm, g, t).ServeHTTP(&movingWriter{ResponseWriter: w, idle: idle}, r)
}

var errIdle = errors.New("nothing moved for too long")

// movingBody and movingWriter put the idle limit off each time something
// moves, so that it ends a transfer that has stalled and never a long one.
type movingBody struct {
	io.ReadCloser
	idle *time.Timer
}

func (b *movingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.idle.Reset(askedIdle)
	}
	return n, err
}

type movingWriter struct {
	http.ResponseWriter
	idle *time.Timer
}

func (w *movingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		w.idle.Reset(askedIdle)
	}
	return n, err
}

// Unwrap is how http.ResponseController finds what the server's own writer
// can do.
func (w *movingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
