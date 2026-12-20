// SPDX-License-Identifier: AGPL-3.0-or-later

// Package pushtest stands in for the other end of a Web Push message, for
// tests: a browser that can open what it is sent, and a push service that
// keeps what it is given.
//
// Browser.Open derives its keys afresh from RFC 8291 rather than calling
// the package that seals, so one mistake cannot cancel itself out on the
// way back.
package pushtest

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
)

// Browser is a subscriber: a P-256 key pair and an auth secret.
type Browser struct {
	Priv *ecdh.PrivateKey
	Auth []byte
}

// NewBrowser makes a subscriber with fresh keys.
func NewBrowser() (*Browser, error) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		return nil, err
	}
	return &Browser{Priv: priv, Auth: auth}, nil
}

// P256DH is the public key a browser hands over when it subscribes.
func (b *Browser) P256DH() []byte { return b.Priv.PublicKey().Bytes() }

// Open decrypts an aes128gcm body sealed for this browser.
func (b *Browser) Open(body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("pushtest: body shorter than its header")
	}
	salt := body[:16]
	idlen := int(body[20])
	if len(body) < 21+idlen {
		return nil, errors.New("pushtest: body shorter than its key id")
	}
	asPublic := body[21 : 21+idlen]
	record := body[21+idlen:]
	asPub, err := ecdh.P256().NewPublicKey(asPublic)
	if err != nil {
		return nil, err
	}
	shared, err := b.Priv.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	prkKey, err := hkdf.Extract(sha256.New, shared, b.Auth)
	if err != nil {
		return nil, err
	}
	keyInfo := append(append([]byte("WebPush: info\x00"), b.P256DH()...), asPublic...)
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	padded, err := gcm.Open(nil, nonce, record, nil)
	if err != nil {
		return nil, err
	}
	i := len(padded) - 1
	for i >= 0 && padded[i] == 0 {
		i--
	}
	if i < 0 || (padded[i] != 0x01 && padded[i] != 0x02) {
		return nil, errors.New("pushtest: no RFC 8188 padding delimiter")
	}
	return padded[:i], nil
}

// Received is one message a Service was given.
type Received struct {
	Path   string
	Header http.Header
	Body   []byte
}

// Service is a push service over TLS that keeps what it is sent and
// answers with the status it is set to.
type Service struct {
	*httptest.Server

	mu     sync.Mutex
	status int
	got    []Received
}

// NewService starts a push service answering status. Close it when done.
func NewService(status int) *Service {
	s := &Service{status: status}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.got = append(s.got, Received{Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
		status := s.status
		s.mu.Unlock()
		w.WriteHeader(status)
	}))
	return s
}

// SetStatus changes what the service answers from now on.
func (s *Service) SetStatus(status int) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
}

// Received returns what the service has been sent so far.
func (s *Service) Received() []Received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Received(nil), s.got...)
}
