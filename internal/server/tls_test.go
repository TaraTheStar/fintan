// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeCert writes a self-signed certificate for localhost that expires at
// notAfter.
func writeCert(t *testing.T, dir string, notAfter time.Time) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func TestCertSourceReloadsARenewedCertificate(t *testing.T) {
	dir := t.TempDir()
	first := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	certFile, keyFile := writeCert(t, dir, first)
	c, err := NewCertSource(certFile, keyFile, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }
	if got, ok := c.NotAfter(); !ok || !got.Equal(first) {
		t.Fatalf("NotAfter = %v", got)
	}
	if err := c.Covers("localhost"); err != nil {
		t.Fatal(err)
	}
	if err := c.Covers("fintan.example.org"); err == nil {
		t.Fatal("a certificate for localhost covers another name")
	}
	served, _ := c.GetCertificate(nil)

	// Renewed on disk: not picked up inside the recheck window, picked up
	// after it.
	second := time.Now().Add(90 * 24 * time.Hour).Truncate(time.Second)
	writeCert(t, dir, second)
	future := time.Now().Add(time.Minute)
	os.Chtimes(certFile, future, future)
	os.Chtimes(keyFile, future, future)
	if again, _ := c.GetCertificate(nil); again != served {
		t.Fatal("the files were re-read inside the recheck window")
	}
	now = now.Add(recheck + time.Second)
	renewed, err := c.GetCertificate(nil)
	if err != nil || renewed == served {
		t.Fatalf("the renewed certificate was not picked up: %v", err)
	}
	if got, _ := c.NotAfter(); !got.Equal(second) {
		t.Fatalf("NotAfter after renewal = %v", got)
	}

	// A renewal caught half-written does not take the box down: the pair
	// that was being served goes on being served.
	if err := os.WriteFile(certFile, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := future.Add(time.Minute)
	os.Chtimes(certFile, later, later)
	now = now.Add(recheck + time.Second)
	kept, err := c.GetCertificate(nil)
	if err != nil || kept != renewed {
		t.Fatalf("a bad file replaced the served certificate: %v", err)
	}
	// And a box does not start on a pair it cannot serve.
	if _, err := NewCertSource(certFile, keyFile, nil); err == nil {
		t.Fatal("started with an unreadable certificate")
	}
}

// The sign-in page is told when the certificate is close to expiry, and
// when it has passed.
func TestStateReportsTheCertificate(t *testing.T) {
	r := newRig(t)
	notAfter := time.Now().Add(5*24*time.Hour + time.Hour)
	r.srv.cert = func() (time.Time, bool) { return notAfter, true }
	b := r.browser()
	c := b.ok(b.get("/api/state")).obj("certificate")
	if c["expired"] != false || c["daysLeft"] != float64(5) {
		t.Fatalf("certificate = %v", c)
	}
	notAfter = time.Now().Add(-time.Hour)
	if c := b.ok(b.get("/api/state")).obj("certificate"); c["expired"] != true {
		t.Fatalf("certificate = %v", c)
	}
}
