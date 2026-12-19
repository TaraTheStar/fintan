// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TaraTheStar/azoth/llm"
	"github.com/TaraTheStar/fintan/internal/daemon"
	"github.com/TaraTheStar/fintan/internal/llmtest"
	"github.com/TaraTheStar/fintan/internal/picture"
)

// shot is a PNG of one colour, as somebody's file.
func shot(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var red = color.RGBA{255, 0, 0, 255}

// pick sends a file as the page does when one is picked.
func (b *browser) pick(conversation string, file []byte) reply {
	b.r.t.Helper()
	req := b.request(http.MethodPost, "/api/conversations/"+conversation+"/pictures", nil)
	req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(file)), int64(len(file))
	req.Header.Set("Content-Type", "application/octet-stream")
	return b.send(req)
}

func (b *browser) waiting(conversation, id string) reply {
	b.r.t.Helper()
	return b.get("/api/conversations/" + conversation + "/pictures/waiting/" + id)
}

func (b *browser) picture(conversation string, number int) reply {
	b.r.t.Helper()
	return b.get("/api/conversations/" + conversation + "/pictures/" + strconv.Itoa(number))
}

func (b *browser) sendPictures(conversation, text string, ids ...string) reply {
	b.r.t.Helper()
	return b.post("/api/conversations/"+conversation+"/messages", map[string]any{"text": text, "pictures": ids})
}

// show picks one picture, sends it and waits for the answer.
func (b *browser) show(conversation, text string) {
	b.r.t.Helper()
	id := b.ok(b.pick(conversation, shot(b.r.t, 64, 48, red))).str("id")
	b.ok(b.sendPictures(conversation, text, id))
	b.settle(conversation)
}

func (b *browser) settle(conversation string) {
	b.r.t.Helper()
	for end := time.Now().Add(5 * time.Second); b.home().Busy(conversation); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			b.r.t.Fatal("the turn did not finish")
		}
	}
}

// pictures counts what a request shows its model.
func pictures(msgs []llm.Message) (n int) {
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Type == "image" {
				n++
			}
		}
	}
	return n
}

func isRedJPEG(rp reply) bool {
	if rp.status != http.StatusOK || rp.header.Get("Content-Type") != "image/jpeg" {
		return false
	}
	m, err := jpeg.Decode(bytes.NewReader(rp.raw))
	if err != nil {
		return false
	}
	r, g, b, _ := m.At(5, 5).RGBA()
	return r > 0xe000 && g < 0x2000 && b < 0x2000
}

func pictureFiles(r *rig) (n int) {
	r.t.Helper()
	files, err := filepath.Glob(filepath.Join(r.dataDir, "people", "*", "pictures", "*"))
	if err != nil {
		r.t.Fatal(err)
	}
	return len(files)
}

func TestAPictureIsPickedSentAndShown(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	phone := r.addDevice(ada, "phone")
	c := ada.newConversation(ada.personaID("Wren"))

	// Larger than any other request may be.
	noisy := image.NewRGBA(image.Rect(0, 0, 600, 600))
	for i := range noisy.Pix {
		noisy.Pix[i] = byte(i * i >> 7)
	}
	var big bytes.Buffer
	if err := png.Encode(&big, noisy); err != nil || big.Len() < maxBody {
		t.Fatal(big.Len(), err)
	}
	ada.ok(ada.pick(c, big.Bytes()))

	rp := ada.ok(ada.pick(c, shot(t, 64, 48, red)))
	id := rp.str("id")
	if rp.m["width"] != 64.0 || rp.m["height"] != 48.0 {
		t.Errorf("picked as %s", rp.raw)
	}
	if rp := ada.waiting(c, id); !isRedJPEG(rp) || rp.header.Get("Cache-Control") != "no-store" || rp.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("the copy shown before sending: %d %v", rp.status, rp.header)
	}
	if n := pictureFiles(r); n != 0 {
		t.Fatalf("%d files were written before anything was sent", n)
	}

	// With no words at all.
	r.model.Turns = []llmtest.Turn{{Text: "It is red."}, {Text: "Still."}}
	ada.ok(ada.sendPictures(c, "", id))
	ada.settle(c)
	if n := pictures(r.model.Requests[0]); n != 1 {
		t.Fatalf("the model was sent %d pictures", n)
	}
	ada.say(c, "sure?")
	if n := pictures(r.model.Requests[1]); n != 1 {
		t.Fatalf("on the next turn it was sent %d", n)
	}
	got := phone.ok(phone.get("/api/conversations/" + c))
	conv, msgs := got.obj("conversation"), got.list("messages")
	if conv["title"] != "Picture" || len(msgs) != 4 {
		t.Fatalf("the conversation reads %s", got.raw)
	}
	pics, _ := msgs[0]["pictures"].([]any)
	if len(pics) != 1 || pics[0].(map[string]any)["number"] != 1.0 || msgs[0]["content"] != "" {
		t.Fatalf("the message reads %v", msgs[0])
	}
	for _, b := range []*browser{ada, phone} {
		if rp := b.picture(c, 1); !isRedJPEG(rp) || rp.header.Get("Cache-Control") != "no-store" {
			t.Errorf("the picture: %d %v", rp.status, rp.header)
		}
	}
	// It is sent once. What was picked is no longer waiting.
	if rp := ada.waiting(c, id); rp.status != http.StatusNotFound {
		t.Errorf("after sending it still waits: %d", rp.status)
	}
	if rp := ada.sendPictures(c, "again", id); rp.status != http.StatusConflict {
		t.Errorf("sent twice: %d %s", rp.status, rp.raw)
	}
	for _, path := range []string{"2", "0", "-1", "x", "1x"} {
		if rp := ada.get("/api/conversations/" + c + "/pictures/" + path); rp.status != http.StatusNotFound {
			t.Errorf("picture %s: %d", path, rp.status)
		}
	}
}

func TestWhatIsPickedCanBeTakenOffAndIsNotKeptForever(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	phone := r.addDevice(ada, "phone")
	wren := ada.personaID("Wren")
	c := ada.newConversation(wren)
	pick := func(b *browser) string { return b.ok(b.pick(c, shot(t, 8, 8, red))).str("id") }
	gone := func(when, id string) {
		t.Helper()
		if rp := ada.waiting(c, id); rp.status != http.StatusNotFound {
			t.Errorf("%s it still waits: %d", when, rp.status)
		}
	}

	off, stays := pick(ada), pick(ada)
	ada.ok(ada.post("/api/conversations/"+c+"/pictures/waiting/"+off+"/drop", map[string]any{}))
	gone("taken off,", off)
	if rp := ada.waiting(c, stays); rp.status != http.StatusOK {
		t.Errorf("another went with it: %d", rp.status)
	}

	r.clock.pass(daemon.PictureWait + time.Second)
	gone("after an hour", stays)
	if rp := ada.sendPictures(c, "look", stays); rp.status != http.StatusConflict {
		t.Errorf("sent after an hour: %d %s", rp.status, rp.raw)
	}

	// Signing out takes that device's, and locking everybody's.
	onPhone, here := pick(phone), pick(ada)
	phone.ok(phone.post("/api/signout", map[string]string{}))
	gone("after its device signed out", onPhone)
	if rp := ada.waiting(c, here); rp.status != http.StatusOK {
		t.Errorf("another device's went with it: %d", rp.status)
	}
	ada.home().Lock()
	if rp := ada.waiting(c, here); rp.status != http.StatusLocked {
		t.Errorf("shown while locked: %d", rp.status)
	}
	if rp := ada.pick(c, shot(t, 8, 8, red)); rp.status != http.StatusLocked {
		t.Errorf("picked while locked: %d", rp.status)
	}
	ada.ok(ada.unlock())
	gone("after locking", here)

	// And so does finishing the conversation.
	last := pick(ada)
	ada.ok(ada.post("/api/conversations/"+c+"/end", map[string]any{}))
	gone("after the conversation ended", last)
	if rp := ada.pick(c, shot(t, 8, 8, red)); rp.status != http.StatusConflict {
		t.Errorf("picked for a finished conversation: %d %s", rp.status, rp.raw)
	}

	// Past what may wait, the oldest goes.
	c = ada.newConversation(wren)
	first := pick(ada)
	for range 12 {
		pick(ada)
	}
	gone("after twelve more", first)
}

func TestWhatIsNotTakenAsAPicture(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	c := ada.newConversation(ada.personaID("Wren"))
	for name, w := range map[string]struct {
		file   []byte
		status int
		says   string
	}{
		"a page":  {[]byte("<script>alert(1)</script>"), http.StatusUnsupportedMediaType, "JPEG, PNG, WebP and GIF"},
		"a HEIC":  {[]byte("\x00\x00\x00\x24ftypheic\x00\x00\x00\x00mif1heic"), http.StatusUnsupportedMediaType, "send it as a JPEG"},
		"nothing": {nil, http.StatusUnsupportedMediaType, ""},
		"past 20 MB": {append(shot(t, 8, 8, red), make([]byte, picture.MaxUpload)...),
			http.StatusRequestEntityTooLarge, "larger than 20 MB"},
	} {
		if rp := ada.pick(c, w.file); rp.status != w.status || !strings.Contains(rp.str("error"), w.says) {
			t.Errorf("%s: %d %s", name, rp.status, rp.raw)
		}
	}
	if rp := ada.sendPictures(c, " "); rp.status != http.StatusBadRequest {
		t.Errorf("sent nothing: %d", rp.status)
	}
	var ids []string
	for range 5 {
		ids = append(ids, ada.ok(ada.pick(c, shot(t, 8, 8, red))).str("id"))
	}
	if rp := ada.sendPictures(c, "", ids...); rp.status != http.StatusBadRequest || !strings.Contains(rp.str("error"), "at most 4") {
		t.Errorf("sent five: %d %s", rp.status, rp.raw)
	}
	ada.ok(ada.sendPictures(c, "", ids[:4]...))
	ada.settle(c)
}

// Pictures that would fill the model's window are refused, and go on waiting
// so that fewer can be sent.
func TestPicturesTooLargeForTheModelAreRefusedBeforeSending(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	c := ada.newConversation(ada.personaID("Wren"))
	r.d.Models()[0].ContextWindow = 12000 // condensed at about 9,000
	var ids []string
	for range 3 {
		ids = append(ids, ada.ok(ada.pick(c, shot(t, 1600, 1200, red))).str("id"))
	}
	if rp := ada.sendPictures(c, "all", ids...); rp.status != http.StatusBadRequest || !strings.Contains(rp.str("error"), "fewer") {
		t.Fatalf("three were sent: %d %s", rp.status, rp.raw)
	}
	if len(r.model.Requests) != 0 || pictureFiles(r) != 0 {
		t.Fatal("something was sent or kept")
	}
	ada.ok(ada.sendPictures(c, "two", ids[:2]...))
	ada.settle(c)
}

func TestAModelThatCannotSeeIsNotSentPictures(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	c := ada.newConversation(ada.personaID("Wren"))
	for _, m := range ada.me().list("models") {
		if sees, _ := m["images"].(bool); sees != (m["name"] == "scripted") {
			t.Errorf("the page is told %v", m)
		}
	}
	ada.show(c, "what is this?")
	waits := ada.ok(ada.pick(c, shot(t, 8, 8, red))).str("id")

	ada.ok(ada.setModel(c, "second"))
	if rp := ada.pick(c, shot(t, 8, 8, red)); rp.status != http.StatusBadRequest || !strings.Contains(rp.str("error"), "cannot see") {
		t.Errorf("picked: %d %s", rp.status, rp.raw)
	}
	if rp := ada.sendPictures(c, "this", waits); rp.status != http.StatusBadRequest {
		t.Errorf("sent: %d %s", rp.status, rp.raw)
	}
	ada.say(c, "and now?")
	if n := pictures(r.second.Requests[0]); n != 0 {
		t.Errorf("a model that cannot see was sent %d", n)
	}
	if !isRedJPEG(ada.picture(c, 1)) {
		t.Error("the page no longer shows the picture")
	}
	ada.ok(ada.setModel(c, ""))
	ada.say(c, "back")
	if n := pictures(r.model.Requests[len(r.model.Requests)-1]); n != 1 {
		t.Errorf("moved back, the model was sent %d", n)
	}
}

func TestWhoReachesAPicture(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	grace := r.invite(ada, "Grace", "Hopper")
	wren, work := ada.personaID("Wren"), ada.newPersona("Finch", "")
	phone := r.addDevice(ada, "phone")
	ada.ok(ada.post("/api/devices/"+phone.deviceID()+"/narrow", map[string]any{"personas": []string{work}}))

	c := ada.newConversation(wren)
	ada.show(c, "what is this?")
	waits := ada.ok(ada.pick(c, shot(t, 8, 8, red))).str("id")
	theirs := grace.newConversation(grace.personaID("Hopper"))
	other := ada.newConversation(work)

	for name, b := range map[string]*browser{"another person": grace, "a device without the persona": phone, "somebody not signed in": r.browser()} {
		want := http.StatusNotFound
		if b.cookie == "" {
			want = http.StatusUnauthorized
		}
		for what, rp := range map[string]reply{
			"the picture": b.picture(c, 1),
			"one waiting": b.waiting(c, waits),
			"picking":     b.pick(c, shot(t, 8, 8, red)),
			"taking off":  b.post("/api/conversations/"+c+"/pictures/waiting/"+waits+"/drop", map[string]any{}),
			"sending":     b.sendPictures(c, "", waits),
		} {
			if rp.status != want {
				t.Errorf("%s, %s: %d %s", name, what, rp.status, rp.raw)
			}
		}
	}
	// Nor by naming it in a conversation they do reach.
	if rp := grace.sendPictures(theirs, "", waits); rp.status != http.StatusConflict {
		t.Errorf("another person sent it in a conversation of theirs: %d", rp.status)
	}
	if rp := phone.sendPictures(other, "", waits); rp.status != http.StatusConflict {
		t.Errorf("a device without the persona sent it in another conversation: %d", rp.status)
	}
	if rp := phone.waiting(other, waits); rp.status != http.StatusNotFound {
		t.Errorf("or read it through another conversation: %d", rp.status)
	}
	if rp := ada.waiting(c, waits); rp.status != http.StatusOK {
		t.Fatalf("after all that its own person cannot reach it: %d", rp.status)
	}
	// The narrowed device does reach the pictures of what it reaches.
	phone.show(other, "and this?")
	if !isRedJPEG(phone.picture(other, 1)) {
		t.Error("a narrowed device cannot see a picture it sent")
	}

	// Another site cannot have one shown or picked.
	req := ada.request(http.MethodGet, "/api/conversations/"+c+"/pictures/1", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rp := ada.send(req); rp.status != http.StatusForbidden {
		t.Errorf("another site was given it: %d", rp.status)
	}

	ada.home().Lock()
	if rp := ada.picture(c, 1); rp.status != http.StatusLocked {
		t.Errorf("shown while locked: %d", rp.status)
	}
	ada.ok(ada.unlock())
	if !isRedJPEG(ada.picture(c, 1)) {
		t.Error("not shown after unlocking")
	}
}

// Nothing a person sends is on the disk to be read, and it goes by every way
// its conversation does.
func TestPicturesAreSealedAndGoWithTheirConversation(t *testing.T) {
	r := newRig(t)
	ada := r.first("Ada", "Wren")
	wren := ada.personaID("Wren")
	sealed := func(when string) {
		t.Helper()
		// Every JPEG the box makes begins so.
		for _, mark := range []string{"\xff\xd8\xff", "JFIF"} {
			err := filepath.WalkDir(r.dataDir, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				raw, err := os.ReadFile(path)
				if strings.Contains(path, "pictures") && bytes.HasPrefix(raw, []byte(mark)) {
					t.Errorf("%s: %s is a picture anybody can open", when, path)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}

	kept := ada.newConversation(wren)
	ada.show(kept, "keep this")
	gone := ada.newConversation(wren)
	ada.show(gone, "and this")
	passing := ada.newDisposable(wren)
	ada.show(passing, "not this")
	idle := ada.newDisposable(wren)
	ada.show(idle, "nor this")
	sealed("while they are kept")
	if n := pictureFiles(r); n != 4 {
		t.Fatalf("%d files for four pictures", n)
	}

	ada.ok(ada.post("/api/conversations/"+kept+"/end", map[string]any{}))
	if !isRedJPEG(ada.picture(kept, 1)) {
		t.Error("ending an ordinary conversation took its picture")
	}
	ada.ok(ada.touch("conversation.delete", map[string]string{"id": gone}))
	if n := pictureFiles(r); n != 3 {
		t.Errorf("%d files after deleting one conversation", n)
	}
	ada.ok(ada.post("/api/conversations/"+passing+"/end", map[string]any{}))
	if n := pictureFiles(r); n != 2 {
		t.Errorf("%d files after ending a disposable one", n)
	}
	if err := ada.home().DisposeIdle(time.Now().Add(daemon.DisposableIdle + time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := pictureFiles(r); n != 1 {
		t.Errorf("%d files after a disposable one sat idle", n)
	}
	if err := ada.home().Store.DeleteSealed(); err != nil {
		t.Fatal(err)
	}
	if n := pictureFiles(r); n != 0 {
		t.Errorf("%d files after starting again", n)
	}
}
