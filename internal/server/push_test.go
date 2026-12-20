// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/TaraTheStar/fintan/internal/push/pushtest"
)

func pushKeys(t *testing.T) (string, string) {
	t.Helper()
	b, err := pushtest.NewBrowser()
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b.P256DH()), base64.RawURLEncoding.EncodeToString(b.Auth)
}

// A device turns notifications on for itself, chooses kinds, and turns them
// off, with the session alone.
func TestADeviceTurnsNotificationsOnForItself(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Home")
	phone := r.addDevice(ada, "phone")

	rp := phone.ok(phone.get("/api/push"))
	if rp.str("key") == "" || rp.m["on"] != false {
		t.Fatalf("before turning it on: %s", rp.raw)
	}
	if kinds, _ := rp.m["kinds"].([]any); len(kinds) != 4 {
		t.Fatalf("kinds offered: %v", rp.m["kinds"])
	}

	p256dh, auth := pushKeys(t)
	good := map[string]any{"endpoint": "https://push.example/sub/1", "p256dh": p256dh, "auth": auth, "kinds": []string{"task", "reminder", "task"}}
	for name, body := range map[string]map[string]any{
		"not https":    {"endpoint": "http://push.example/sub/1", "p256dh": p256dh, "auth": auth, "kinds": []string{}},
		"bad key":      {"endpoint": "https://push.example/sub/1", "p256dh": "AAAA", "auth": auth, "kinds": []string{}},
		"bad auth":     {"endpoint": "https://push.example/sub/1", "p256dh": p256dh, "auth": "!!", "kinds": []string{}},
		"unknown kind": {"endpoint": "https://push.example/sub/1", "p256dh": p256dh, "auth": auth, "kinds": []string{"everything"}},
	} {
		if got := phone.post("/api/push", body); got.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, got.status, got.raw)
		}
	}
	if rp := phone.touchless("/api/push", good); rp.m["on"] != true {
		t.Fatalf("after subscribing: %s", rp.raw)
	} else if chosen, _ := rp.m["chosen"].([]any); len(chosen) != 2 || chosen[0] != "reminder" || chosen[1] != "task" {
		t.Fatalf("chosen = %v, want reminder then task, once each", rp.m["chosen"])
	}

	// It is this device's: the laptop beside it has none, and sees the
	// phone's in the list of devices.
	if rp := ada.ok(ada.get("/api/push")); rp.m["on"] != false {
		t.Fatalf("another device of hers is subscribed: %s", rp.raw)
	}
	pushOf := map[string]string{}
	for _, d := range ada.ok(ada.get("/api/devices")).list("devices") {
		pushOf[d["id"].(string)], _ = d["push"].(string)
	}
	if pushOf[phone.deviceID()] != "on" || pushOf[ada.deviceID()] != "" {
		t.Fatalf("devices say %v", pushOf)
	}

	if rp := phone.ok(phone.post("/api/push/kinds", map[string]any{"kinds": []string{"event"}})); len(rp.m["chosen"].([]any)) != 1 {
		t.Fatalf("after choosing again: %s", rp.raw)
	}
	if rp := ada.post("/api/push/kinds", map[string]any{"kinds": []string{"event"}}); rp.status != http.StatusNotFound {
		t.Fatalf("choosing kinds with no subscription: %d", rp.status)
	}
	if rp := phone.ok(phone.del("/api/push")); rp.m["on"] != false {
		t.Fatalf("after turning it off: %s", rp.raw)
	}
}

func TestNotificationsNeedASession(t *testing.T) {
	r := newRig(t)
	r.first("Ada", "Home")
	anon := r.browser()
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/push"}, {"POST", "/api/push"}, {"POST", "/api/push/kinds"}, {"DELETE", "/api/push"},
	} {
		var body any
		if c.method == "POST" {
			body = map[string]any{}
		}
		if rp := anon.do(c.method, c.path, body); rp.status != http.StatusUnauthorized {
			t.Errorf("%s %s without a session: %d", c.method, c.path, rp.status)
		}
	}
}

// touchless posts and requires success, and that no approval was asked.
func (b *browser) touchless(path string, body any) reply {
	b.r.t.Helper()
	rp := b.ok(b.post(path, body))
	if rp.m["touch"] != nil {
		b.r.t.Fatalf("%s asked for a touch: %s", path, rp.raw)
	}
	return rp
}
