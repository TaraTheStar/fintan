// SPDX-License-Identifier: AGPL-3.0-or-later

package push

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/fintan/internal/push/pushtest"
)

func newPushService(t *testing.T, status int) *pushtest.Service {
	t.Helper()
	p := pushtest.NewService(status)
	t.Cleanup(p.Close)
	return p
}

func TestSendSealsWhatTheBrowserCanOpen(t *testing.T) {
	ua, auth := subscriber(t)
	p := newPushService(t, http.StatusCreated)
	s := &Sender{Signer: testSigner(t), HTTP: p.Client()}
	sub := Subscription{Endpoint: p.URL + "/sub/one", P256DH: ua.PublicKey().Bytes(), Auth: auth}
	if err := s.Send(context.Background(), sub, []byte(`{"kind":"reminder"}`), 24*time.Hour, "high"); err != nil {
		t.Fatalf("send: %v", err)
	}
	rec := p.Received()
	if len(rec) != 1 {
		t.Fatalf("the service got %d messages, want 1", len(rec))
	}
	got, err := open(t, rec[0].Body, ua.Bytes(), auth)
	if err != nil {
		t.Fatalf("the browser could not open it: %v", err)
	}
	if string(got) != `{"kind":"reminder"}` {
		t.Fatalf("opened %q", got)
	}
	r := rec[0]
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
	if r.Path != "/sub/one" {
		t.Errorf("posted to %q", r.Path)
	}
}

func TestSendSaysWhenTheSubscriptionIsGone(t *testing.T) {
	ua, auth := subscriber(t)
	for _, status := range []int{http.StatusNotFound, http.StatusGone} {
		p := newPushService(t, status)
		s := &Sender{Signer: testSigner(t), HTTP: p.Client()}
		err := s.Send(context.Background(), Subscription{Endpoint: p.URL + "/x", P256DH: ua.PublicKey().Bytes(), Auth: auth}, []byte("x"), time.Hour, "")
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
		s := &Sender{Signer: testSigner(t), HTTP: p.Client()}
		err := s.Send(context.Background(), Subscription{Endpoint: p.URL + "/x", P256DH: ua.PublicKey().Bytes(), Auth: auth}, []byte("x"), time.Hour, "")
		if err == nil || errors.Is(err, ErrGone) {
			t.Errorf("status %d gave %v, want a failure that is not ErrGone", status, err)
		}
	}
}

func TestSendRefusesBadSubscriptions(t *testing.T) {
	ua, auth := subscriber(t)
	p := newPushService(t, http.StatusCreated)
	s := &Sender{Signer: testSigner(t), HTTP: p.Client()}
	for _, sub := range []Subscription{
		{Endpoint: p.URL, P256DH: ua.PublicKey().Bytes()[:10], Auth: auth},
		{Endpoint: p.URL, P256DH: ua.PublicKey().Bytes(), Auth: auth[:3]},
		{Endpoint: strings.Replace(p.URL, "https", "http", 1), P256DH: ua.PublicKey().Bytes(), Auth: auth},
	} {
		if err := s.Send(context.Background(), sub, []byte("x"), time.Hour, ""); err == nil {
			t.Errorf("sent to %+v", sub)
		}
	}
	if n := len(p.Received()); n != 0 {
		t.Fatalf("the service got %d messages, want none", n)
	}
}
