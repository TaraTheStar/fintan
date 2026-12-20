// SPDX-License-Identifier: AGPL-3.0-or-later

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/TaraTheStar/fintan/internal/box"
	"github.com/TaraTheStar/fintan/internal/guard"
	"github.com/TaraTheStar/fintan/internal/person"
	"github.com/TaraTheStar/fintan/internal/push"
)

// PushKinds are the kinds of notice a device may choose to be sent, in the
// order the page offers them.
var PushKinds = []string{person.NoticeReminder, NoticeCalendar, NoticeTask, NoticeProposal}

// pushLife is how long a push service holds a message for a browser it
// cannot reach. The notice itself waits in the page for as long as it is
// kept, so a pointer older than a day says nothing worth waking for.
const pushLife = 24 * time.Hour

// pushTimeout bounds one message to a push service, and pushAtOnce how many
// are on their way together, so a slow service holds neither the box's
// shutdown nor more than a few connections.
const (
	pushTimeout = 15 * time.Second
	pushAtOnce  = 4
)

// pushMessage is what a browser is sent, once opened. It is a pointer: the
// kind of notice waiting, and nothing of its words, its persona or its time
// (design §8.8). V is there from the first so the page can tell a later
// shape from this one.
type pushMessage struct {
	V    int    `json:"v"`
	Kind string `json:"kind"`
}

// SeesNotice reports whether a device is shown a notice. One from the
// calendar names no persona, because the calendar is its person's, and
// every device of theirs is shown it. It is the one place the rule is read,
// by the page's list and by what is pushed.
func SeesNotice(d box.Device, kind, persona string) bool {
	return kind == NoticeCalendar || d.Reaches(persona)
}

// PushKey is the public half of the box's push key, which a browser
// subscribes under.
func (d *Daemon) PushKey() (string, error) {
	return d.pusher.Signer.PublicKeyString()
}

// newPusher reads the box's push key, making it the first time.
func newPusher(st *box.Store, o Options) (*push.Sender, error) {
	der, err := st.PushKey(push.NewKey)
	if err != nil {
		return nil, err
	}
	signer, err := push.ParseKey(der)
	if err != nil {
		return nil, err
	}
	c := o.PushClient
	if c == nil {
		c = guard.Client(nil, o.Log)
	}
	out := *c
	out.Timeout = pushTimeout
	// A push service answers where it is; one that sends the message on
	// elsewhere is not followed there.
	out.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &push.Sender{Signer: signer, HTTP: &out, Now: o.Clock.Now}, nil
}

// pushNotice sends a pointer to a notice to each of its person's devices
// that subscribed, chose its kind and is shown it. It does not wait: the
// notice is already filed, and a push service that is slow or down costs
// that device its notification and nothing else. Nothing is sent again.
func (d *Daemon) pushNotice(personID string, n person.Notice) {
	subs, err := d.Box.PushSubscriptions(personID)
	if err != nil {
		d.log.Error("cannot read who to push a notice to", "kind", n.Kind, "err", err)
		return
	}
	if len(subs) == 0 {
		return
	}
	devices, err := d.Box.Devices(personID)
	if err != nil {
		d.log.Error("cannot read who to push a notice to", "kind", n.Kind, "err", err)
		return
	}
	msg, err := json.Marshal(pushMessage{V: 1, Kind: n.Kind})
	if err != nil {
		return
	}
	urgency := "normal"
	if n.Kind == person.NoticeReminder || n.Kind == NoticeCalendar {
		urgency = "high"
	}
	for _, dev := range devices {
		sub, ok := subs[dev.ID]
		if !ok || sub.Gone || !sub.Wants(n.Kind) || !SeesNotice(dev, n.Kind, n.Persona) {
			continue
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		d.pushes.Add(1)
		d.mu.Unlock()
		go func(sub box.PushSubscription) {
			defer d.pushes.Done()
			select {
			case d.pushSlots <- struct{}{}:
				defer func() { <-d.pushSlots }()
			case <-d.ctx.Done():
				return
			}
			d.sendPush(sub, msg, urgency)
		}(sub)
	}
}

func (d *Daemon) sendPush(sub box.PushSubscription, msg []byte, urgency string) {
	ctx, cancel := context.WithTimeout(d.ctx, pushTimeout)
	defer cancel()
	err := d.pusher.Send(ctx, push.Subscription{Endpoint: sub.Endpoint, P256DH: sub.P256DH, Auth: sub.Auth}, msg, pushLife, urgency)
	switch {
	case err == nil:
	case errors.Is(err, push.ErrGone):
		// The endpoint is not logged: it is the browser's address.
		d.log.Info("a device's push subscription is gone; nothing more is sent to it until it subscribes again", "device", sub.Device)
		if err := d.Box.MarkPushGone(sub.Device, sub.Endpoint); err != nil {
			d.log.Error("cannot mark a push subscription gone", "device", sub.Device, "err", err)
		}
	case d.ctx.Err() != nil:
	default:
		d.log.Warn("a push did not reach its push service", "device", sub.Device, "err", err)
	}
}
