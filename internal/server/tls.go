// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"
)

// CertSource serves the operator's certificate and picks up a renewed one
// without a restart.
//
// The box does not issue or renew certificates. Whatever does — an ACME
// client, usually — replaces the files, and the next handshake after that
// serves the new pair. A pair that fails to load is not adopted: the box
// keeps serving the one it has and says so in the log, because a renewal
// caught half-written should not take the box down.
type CertSource struct {
	certFile, keyFile string
	log               *slog.Logger
	now               func() time.Time

	mu      sync.Mutex
	cert    *tls.Certificate
	leaf    *x509.Certificate
	stamp   [2]time.Time // the files' modification times when loaded
	checked time.Time
}

// recheck is how often the files are looked at. A handshake inside the
// window is served from memory.
const recheck = 30 * time.Second

// NewCertSource loads the pair, failing if it cannot be served.
func NewCertSource(certFile, keyFile string, log *slog.Logger) (*CertSource, error) {
	if log == nil {
		log = slog.Default()
	}
	c := &CertSource{certFile: certFile, keyFile: keyFile, log: log, now: time.Now}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *CertSource) stat() ([2]time.Time, error) {
	var out [2]time.Time
	for i, f := range []string{c.certFile, c.keyFile} {
		fi, err := os.Stat(f)
		if err != nil {
			return out, err
		}
		out[i] = fi.ModTime()
	}
	return out, nil
}

func (c *CertSource) load() error {
	stamp, err := c.stat()
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	pair, err := tls.LoadX509KeyPair(c.certFile, c.keyFile)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	if len(pair.Certificate) == 0 {
		return errors.New("certificate: the file holds none")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	pair.Leaf = leaf
	c.cert, c.leaf, c.stamp = &pair, leaf, stamp
	return nil
}

// GetCertificate is the tls.Config hook.
func (c *CertSource) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.now(); now.Sub(c.checked) >= recheck {
		c.checked = now
		if stamp, err := c.stat(); err != nil {
			c.log.Warn("cannot look at the certificate files; still serving the loaded one", "err", err)
		} else if stamp != c.stamp {
			if err := c.load(); err != nil {
				c.log.Warn("the certificate files changed but could not be loaded; still serving the old one", "err", err)
			} else {
				c.log.Info("certificate reloaded", "not_after", c.leaf.NotAfter)
			}
		}
	}
	return c.cert, nil
}

// NotAfter reports when the served certificate expires.
func (c *CertSource) NotAfter() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.leaf == nil {
		return time.Time{}, false
	}
	return c.leaf.NotAfter, true
}

// Covers reports whether the served certificate is valid for host. A
// certificate for another name still serves, and every browser refuses it;
// saying so at startup is cheaper than finding out from a phone.
func (c *CertSource) Covers(host string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.leaf.VerifyHostname(host)
}

// expiryWarning is how far ahead of expiry the log starts saying so.
const expiryWarning = 14 * 24 * time.Hour

// Warn logs if the certificate has expired or is about to. Renewal is the
// operator's, so the box's part is to be loud about a renewal that has
// stopped happening.
func (c *CertSource) Warn() {
	notAfter, ok := c.NotAfter()
	if !ok {
		return
	}
	left := notAfter.Sub(c.now())
	switch {
	case left <= 0:
		c.log.Error("the certificate has EXPIRED; browsers will refuse this box until it is renewed", "not_after", notAfter)
	case left < expiryWarning:
		c.log.Warn("the certificate expires soon; check that renewal is running", "not_after", notAfter, "days_left", int(left.Hours()/24))
	}
}
