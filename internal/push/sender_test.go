// SPDX-License-Identifier: AGPL-3.0-or-later

package push

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// pushService stands in for a browser's push service: it keeps what it was
// sent and answers with status.
type pushService struct {
	srv    *httptest.Server
	status int
	got    []*http.Request
	bodies [][]byte
}

func newPushService(t *testing.T, status int) *pushService {
	t.Helper()
	p := &pushService{status: status}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.got = append(p.got, r)
		p.bodies = append(p.bodies, body)
		w.WriteHeader(p.status)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func TestSendSealsWhatTheBrowserCanOpen(t *testing.T) {
	ua, auth := subscriber(t)
	p := newPushService(t, http.StatusCreated)
	s := &Sender{Signer: testSigner(t), HTTP: p.srv.Client()}
	sub := Subscription{Endpoint: p.srv.URL + "/sub/one", P256DH: ua.PublicKey().Bytes(), Auth: auth}
	if err := s.Send(context.Background(), sub, []byte(`{"kind":"reminder"}`), 24*time.Hour, "high"); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(p.got) != 1 {
		t.Fatalf("the service got %d messages, want 1", len(p.got))
	}
	got, err := open(t, p.bodies[0], ua.Bytes(), auth)
	if err != nil {
		t.Fatalf("the browser could not open it: %v", err)
	}
	if string(got) != `{"kind":"reminder"}` {
		t.Fatalf("opened %q", got)
	}
	r := p.got[0]
	for h, want := range map[string]string{
		"Content-Encoding": "aes128gcm",
		"Content-Type":     "application/octet-stream",
		"TTL":              "86400",
		"Urgency":          "high",
	} {
		if r.Header.Get(h) != want {
			t.Errorf("%s = %q, want %q", h, r.Header.Get(h), want)
		}
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
		t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
	}
	if r.URL.Path != "/sub/one" {
		t.Errorf("posted to %q", r.URL.Path)
	}
}

func TestSendSaysWhenTheSubscriptionIsGone(t *testing.T) {
	ua, auth := subscriber(t)
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		p := newPushService(t, status)
		s := &Sender{Signer: testSigner(t), HTTP: p.srv.Client()}
		err := s.Send(context.Background(), Subscription{Endpoint: p.srv.URL + "/x", P256DH: ua.PublicKey().Bytes(), Auth: auth}, []byte("x"), time.Hour, "")
		if !errors.Is(err, ErrGone) {
			t.Errorf("status %d gave %v, want ErrGone", status, err)
		}
	}
}

// A refusal for any other reason is a failure, not a subscription gone: a
// push service that is down for an hour must not cost every browser its
// subscription.
func TestSendFailsWithoutCallingItGone(t *testing.T) {
	ua, auth := subscriber(t)
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadRequest, http.StatusFound} {
		p := newPushService(t, status)
		s := &Sender{Signer: testSigner(t), HTTP: p.srv.Client()}
		err := s.Send(context.Background(), Subscription{Endpoint: p.srv.URL + "/x", P256DH: ua.PublicKey().Bytes(), Auth: auth}, []byte("x"), time.Hour, "")
		if err == nil || errors.Is(err, ErrGone) {
			t.Errorf("status %d gave %v, want a failure that is not ErrGone", status, err)
		}
	}
}

func TestSendRefusesBadSubscriptions(t *testing.T) {
	ua, auth := subscriber(t)
	p := newPushService(t, http.StatusCreated)
	s := &Sender{Signer: testSigner(t), HTTP: p.srv.Client()}
	for _, sub := range []Subscription{
		{Endpoint: p.srv.URL, P256DH: ua.PublicKey().Bytes()[:10], Auth: auth},
		{Endpoint: p.srv.URL, P256DH: ua.PublicKey().Bytes(), Auth: auth[:3]},
		{Endpoint: strings.Replace(p.srv.URL, "https", "http", 1), P256DH: ua.PublicKey().Bytes(), Auth: auth},
	} {
		if err := s.Send(context.Background(), sub, []byte("x"), time.Hour, ""); err == nil {
			t.Errorf("sent to %+v", sub)
		}
	}
	if len(p.got) != 0 {
		t.Fatalf("the service got %d messages, want none", len(p.got))
	}
}
