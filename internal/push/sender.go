// SPDX-License-Identifier: AGPL-3.0-or-later

package push

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Subscription is what a browser hands over when it asks to be sent
// messages: where to send them, and the two keys to encrypt them to.
type Subscription struct {
	Endpoint string
	P256DH   []byte
	Auth     []byte
}

// ErrGone is a push service saying the subscription no longer exists
// (RFC 8030 §7.3). It is not worth sending to again.
var ErrGone = errors.New("push: the subscription is gone")

// Sender posts messages to push services.
type Sender struct {
	Signer *Signer
	// HTTP is the outbound client. The endpoint is an address a browser
	// chose, so it must be the guarded client, which will not dial the
	// box's own networks, and it must not follow redirects.
	HTTP *http.Client
	// Now is the clock for the assertion's expiry; nil is the real one.
	Now func() time.Time
}

// Send encrypts plaintext for one browser and posts it. ttl is how long the
// push service holds it for a browser that cannot be reached, and urgency
// RFC 8030 §5.3's word for whether to wake a device saving power.
//
// It returns ErrGone when the service says the subscription has gone, and
// another error for anything else that kept it from being accepted.
func (s *Sender) Send(ctx context.Context, sub Subscription, plaintext []byte, ttl time.Duration, urgency string) error {
	body, err := Seal(sub.P256DH, sub.Auth, plaintext)
	if err != nil {
		return err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	auth, err := s.Signer.Authorization(sub.Endpoint, now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", auth)
	req.Header.Set("TTL", strconv.Itoa(int(ttl/time.Second)))
	if urgency != "" {
		req.Header.Set("Urgency", urgency)
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// A little is read so the answer is complete; nothing in it is kept.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return ErrGone
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return fmt.Errorf("push: the push service answered %s", resp.Status)
	}
	return nil
}
