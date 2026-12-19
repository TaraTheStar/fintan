// SPDX-License-Identifier: AGPL-3.0-or-later

package egress

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"math/big"
	"net"
	"slices"
	"sync"
	"testing"
	"time"
)

// echConfig is one ECHConfig, as RFC 9849 lays it out: X25519, HKDF-SHA256
// and AES-128-GCM, with the name a client is to show outside.
func echConfig(t *testing.T, public string) (config []byte, private []byte) {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	u16 := func(b []byte, n int) []byte { return binary.BigEndian.AppendUint16(b, uint16(n)) }
	var c []byte
	c = append(c, 7)   // config_id
	c = u16(c, 0x0020) // DHKEM(X25519, HKDF-SHA256)
	c = u16(c, len(key.PublicKey().Bytes()))
	c = append(c, key.PublicKey().Bytes()...)
	c = u16(c, 4)      // one cipher suite
	c = u16(c, 0x0001) // HKDF-SHA256
	c = u16(c, 0x0001) // AES-128-GCM
	c = append(c, 32)  // maximum_name_length
	c = append(c, byte(len(public)))
	c = append(c, public...)
	c = u16(c, 0) // no extensions
	config = u16(u16(nil, 0xfe0d), len(c))
	return append(config, c...), key.Bytes()
}

// frontCert is one certificate for every name a shared front serves.
func frontCert(t *testing.T, names ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// A container given one host on a shared front cannot use an encrypted
// hello to reach another host there: the name the broker reads is then only
// the outside one, and the front answers for the name inside.
func TestAnEncryptedHelloIsRefused(t *testing.T) {
	config, private := echConfig(t, "a.example")
	cert := frontCert(t, "a.example", "b.example")
	var mu sync.Mutex
	var served []string
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		EncryptedClientHelloKeys: []tls.EncryptedClientHelloKey{{
			Config: config, PrivateKey: private, SendAsRetry: true,
		}},
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			mu.Lock()
			served = append(served, h.ServerName)
			mu.Unlock()
			return nil, nil
		},
	})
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
			go func() {
				defer c.Close()
				_ = c.(*tls.Conn).Handshake()
				_, _ = c.Write([]byte("hello"))
			}()
		}
	}()

	b, _ := testBroker(t, nil)
	b.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
	}
	l, err := b.Open(Holder{ID: "t", Name: "test", Hosts: []string{"a.example:443"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })

	roots := x509.NewCertPool()
	leaf, _ := x509.ParseCertificate(cert.Certificate[0])
	roots.AddCert(leaf)
	list := binary.BigEndian.AppendUint16(nil, uint16(len(config)))
	list = append(list, config...)

	status, c, _ := connect(t, l.Socket(), "a.example:443")
	if status != "HTTP/1.1 200 Connection established" {
		t.Fatalf("CONNECT to the host given: %s", status)
	}
	tc := tls.Client(c, &tls.Config{ServerName: "b.example", RootCAs: roots, EncryptedClientHelloConfigList: list, MinVersion: tls.VersionTLS13})
	_ = tc.SetDeadline(time.Now().Add(5 * time.Second))
	herr := tc.Handshake()
	mu.Lock()
	answered := slices.Contains(served, "b.example")
	mu.Unlock()
	if answered {
		t.Fatalf("the front answered for b.example through a lease for a.example only (handshake: %v)", herr)
	}
	if herr == nil {
		t.Fatal("a handshake with an encrypted hello went through")
	}

	// Without one, the host given is reached as before.
	status, c, _ = connect(t, l.Socket(), "a.example:443")
	if status != "HTTP/1.1 200 Connection established" {
		t.Fatalf("CONNECT to the host given: %s", status)
	}
	plain := tls.Client(c, &tls.Config{ServerName: "a.example", RootCAs: roots})
	_ = plain.SetDeadline(time.Now().Add(5 * time.Second))
	if err := plain.Handshake(); err != nil {
		t.Fatalf("a plain hello to the host given: %v", err)
	}
}
