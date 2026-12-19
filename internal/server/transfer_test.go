// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

// drip is a body that arrives in pieces, over longer than the server lets a
// request take, and then stops for good if it is told to.
type drip struct {
	pieces int
	every  time.Duration
	stall  chan struct{}
	once   sync.Once
}

func (d *drip) Read(b []byte) (int, error) {
	if d.pieces == 0 {
		if d.stall != nil {
			<-d.stall
		}
		return 0, io.EOF
	}
	d.pieces--
	time.Sleep(d.every)
	return copy(b, bytes.Repeat([]byte("x"), 1000)), nil
}

// Close is called once the client has given up on the body, which here it
// does only because of something the server did.
func (d *drip) Close() error {
	if d.stall != nil {
		d.once.Do(func() { close(d.stall) })
	}
	return nil
}

// A file over a slow connection is given time while it keeps moving, and
// one that stops moving is let go of.
func TestASlowFileIsWaitedForAndAStalledOneIsNot(t *testing.T) {
	old := transferStall
	transferStall = 600 * time.Millisecond
	defer func() { transferStall = old }()
	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(proto, func(t *testing.T) {
			r := newRig(t)
			ada := r.first("Ada", "Wren")
			r.give(ada, ada)
			c := ada.newConversation(ada.personaID("Wren"))
			ts := httptest.NewUnstartedServer(r.srv)
			ts.EnableHTTP2 = proto == "HTTP/2.0"
			ts.Config.ReadTimeout, ts.Config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
			ts.StartTLS()
			defer ts.Close()
			do := func(method, at string, body io.Reader) (*http.Response, error) {
				req, _ := http.NewRequest(method, ts.URL+at, body)
				req.Host = testHost
				req.Header.Set("Origin", testOrigin)
				req.AddCookie(&http.Cookie{Name: cookieName, Value: ada.cookie})
				return ts.Client().Do(req)
			}
			files := "/api/conversations/" + c + "/files"
			resp, err := do("POST", files+"?name=slow", &drip{pieces: 10, every: 100 * time.Millisecond})
			if err != nil || resp.StatusCode != 200 || resp.Proto != proto {
				t.Fatalf("a slow upload: %v %v", resp, err)
			}
			resp.Body.Close()
			resp, err = do("GET", files+"/download?path="+url.QueryEscape("/work/slow"), nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || len(got) != 10000 {
				t.Fatalf("%d bytes arrived: %v", len(got), err)
			}

			start := time.Now()
			if resp, err := do("POST", files+"?name=stalled", &drip{pieces: 1, stall: make(chan struct{})}); err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 {
					t.Error("a file that never finished was taken")
				}
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("a stalled upload was held for %v", took)
			}
		})
	}
}
