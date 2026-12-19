// SPDX-License-Identifier: AGPL-3.0-or-later

package starter

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TaraTheStar/fintan/internal/cell"
	"github.com/TaraTheStar/fintan/internal/egress"
)

// Client is the cell.Runner that asks a Server. Image, limits and the
// sockets' places in a Spec are not sent: they are the Server's own.
type Client struct {
	path string
	http *http.Client
}

// Dial makes a Client for the Server at path. It connects when it is first
// asked for something.
func Dial(path string) *Client {
	return &Client{path: path, http: &http.Client{Transport: &http.Transport{
		// A connection kept from before the process was restarted fails the
		// next request sent on it, and another costs next to nothing here.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}}
}

// ErrAway is returned when nothing answers at the Server's socket.
var ErrAway = errors.New("the process that starts containers is not answering")

// cancelGrace is how long a stopped command's own answer is waited for. It
// covers stopping the container.
const cancelGrace = 90 * time.Second

// do sends a request and hands back the answer's body when it is one.
func (c *Client) do(ctx context.Context, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://starter"+path, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// Not there, or gone while it was being asked. What a caller gave up
		// on itself is told apart, and so is a file it could not read.
		var op *net.OpError
		if ctx.Err() == nil && (errors.As(err, &op) || errors.Is(err, io.EOF)) {
			return nil, fmt.Errorf("%w (%v)", ErrAway, err)
		}
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	var f failure
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRequest)).Decode(&f); err != nil || f.Error == "" {
		return nil, fmt.Errorf("the process that starts containers answered %s", resp.Status)
	}
	if f.Kind == kindNoRange {
		return nil, cell.ErrNoRange
	}
	return nil, errors.New(f.Error)
}

func (c *Client) ask(ctx context.Context, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Ensure implements cell.Runner.
func (c *Client) Ensure(ctx context.Context, spec cell.Spec) (string, error) {
	var out ensureAnswer
	err := c.ask(ctx, "/ensure", ensureRequest{Name: spec.Name, Person: spec.Person, Conversation: spec.Conversation,
		Range: spec.Range, Keep: spec.Keep, Reach: spec.Socket != ""}, &out)
	return out.Proxy, err
}

// Exec implements cell.Runner.
func (c *Client) Exec(ctx context.Context, name string, env []string, handed []cell.Var, command string) (cell.Result, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return cell.Result{}, err
	}
	id := hex.EncodeToString(b[:])
	// The command's own request outlives ctx by long enough to say what it
	// had printed when it was stopped.
	own, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	stop := context.AfterFunc(ctx, func() {
		asked, done := context.WithTimeout(context.WithoutCancel(ctx), cancelGrace)
		defer done()
		// When even this cannot be asked, closing the request says it.
		if err := c.ask(asked, "/cancel", map[string]string{"id": id}, nil); err != nil {
			end()
			return
		}
		select {
		case <-own.Done():
		case <-asked.Done():
			end()
		}
	})
	defer stop()
	var res cell.Result
	err := c.ask(own, "/exec", execRequest{ID: id, Name: name, Env: env, Handed: handed, Command: command}, &res)
	return res, err
}

// Stop implements cell.Runner.
func (c *Client) Stop(ctx context.Context, name string) error {
	return c.ask(ctx, "/stop", nameRequest{Name: name}, nil)
}

// Remove implements cell.Runner.
func (c *Client) Remove(ctx context.Context, name string) error {
	return c.ask(ctx, "/remove", nameRequest{Name: name}, nil)
}

// Put implements cell.Runner.
func (c *Client) Put(ctx context.Context, name, path string, r io.Reader) error {
	// Wrapped, so that the request does not close what its caller holds.
	resp, err := c.do(ctx, "/put?"+url.Values{"name": {name}, "path": {path}}.Encode(), io.NopCloser(r))
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Get implements cell.Runner.
func (c *Client) Get(ctx context.Context, name, path string, w io.Writer) error {
	return c.read(ctx, "/get", nameRequest{Name: name, Path: path}, w)
}

// GetInside implements cell.Runner.
func (c *Client) GetInside(ctx context.Context, name, path string, most int64, w io.Writer) error {
	return c.read(ctx, "/get-inside", nameRequest{Name: name, Path: path, Most: most}, w)
}

// GetFolder implements cell.Runner.
func (c *Client) GetFolder(ctx context.Context, name, path string, w io.Writer) error {
	return c.read(ctx, "/get-folder", nameRequest{Name: name, Path: path}, w)
}

func (c *Client) read(ctx context.Context, what string, in nameRequest, w io.Writer) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, what, bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(w, resp.Body); err != nil {
		return err
	}
	if msg := resp.Trailer.Get(errorTrailer); msg != "" {
		return errors.New(msg)
	}
	return nil
}

// Delete implements cell.Runner.
func (c *Client) Delete(ctx context.Context, name, path string) error {
	return c.ask(ctx, "/delete", nameRequest{Name: name, Path: path}, nil)
}

// DeleteFolder implements cell.Runner.
func (c *Client) DeleteFolder(ctx context.Context, name, path string) error {
	return c.ask(ctx, "/delete-folder", nameRequest{Name: name, Path: path}, nil)
}

// RemoveKeep implements cell.Runner.
func (c *Client) RemoveKeep(ctx context.Context, keep string) error {
	return c.ask(ctx, "/remove-keep", keepRequest{Keep: keep}, nil)
}

// EmptyKeep implements cell.Runner.
func (c *Client) EmptyKeep(ctx context.Context, spec cell.Spec) error {
	if spec.Keep == "" {
		return nil
	}
	return c.ask(ctx, "/empty-keep", keepRequest{Keep: spec.Keep, Range: spec.Range}, nil)
}

// List implements cell.Runner.
func (c *Client) List(ctx context.Context) ([]cell.Info, error) {
	var out []cell.Info
	err := c.ask(ctx, "/list", struct{}{}, &out)
	return out, err
}

// Written implements cell.Runner.
func (c *Client) Written(ctx context.Context, name string) (int64, error) {
	var n int64
	err := c.ask(ctx, "/written", nameRequest{Name: name}, &n)
	return n, err
}

// Kept implements cell.Runner.
func (c *Client) Kept(ctx context.Context, keep string) (int64, error) {
	var n int64
	err := c.ask(ctx, "/kept", keepRequest{Keep: keep}, &n)
	return n, err
}

// Ranges implements cell.Runner.
func (c *Client) Ranges(ctx context.Context) (int, error) {
	var n int
	err := c.ask(ctx, "/ranges", struct{}{}, &n)
	return n, err
}

// listenTimeout bounds how long the sockets for a container are waited for.
const listenTimeout = 30 * time.Second

// Listen asks for the sockets of one container's lease, and is what a
// broker's Listen is set to. agent is the container's name without what
// every name begins with, as the daemon's leases have it.
//
// The answer carries the sockets themselves, so it is read by hand: an HTTP
// client would drop them.
func (c *Client) Listen(agent string) (*egress.Endpoint, error) {
	ctx, cancel := context.WithTimeout(context.Background(), listenTimeout)
	defer cancel()
	nc, err := (&net.Dialer{}).DialContext(ctx, "unix", c.path)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrAway, err)
	}
	uc := nc.(*net.UnixConn)
	body, err := json.Marshal(nameRequest{Name: "fintan-" + agent})
	if err != nil {
		uc.Close()
		return nil, err
	}
	uc.SetDeadline(time.Now().Add(listenTimeout))
	if _, err := fmt.Fprintf(uc, "POST /listen HTTP/1.1\r\nHost: starter\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		uc.Close()
		return nil, err
	}
	line, listeners, err := receive(uc)
	if err != nil {
		uc.Close()
		return nil, fmt.Errorf("take the container's sockets: %w", err)
	}
	var a listenAnswer
	if err := json.Unmarshal(line, &a); err != nil || a.Error != "" || len(listeners) != 2 {
		for _, ln := range listeners {
			ln.Close()
		}
		uc.Close()
		if a.Error == "" {
			a.Error = fmt.Sprintf("it answered %q", strings.TrimSpace(string(line)))
		}
		return nil, fmt.Errorf("open the container's sockets: %s", a.Error)
	}
	uc.SetDeadline(time.Time{})
	gone := make(chan struct{})
	go func() {
		// It says nothing more, so a read ends when the connection does,
		// from either side.
		_, _ = io.Copy(io.Discard, uc)
		close(gone)
	}()
	var once sync.Once
	return &egress.Endpoint{Proxy: listeners[0], Socket: a.Socket, Agent: listeners[1], AgentDir: a.Agent,
		Gone: gone, Release: func() { once.Do(func() { uc.Close() }) }}, nil
}

// receive reads one line and the listeners beside it.
func receive(uc *net.UnixConn) (line []byte, listeners []net.Listener, err error) {
	fail := func(err error) ([]byte, []net.Listener, error) {
		for _, ln := range listeners {
			ln.Close()
		}
		return nil, nil, err
	}
	for !bytes.HasSuffix(line, []byte("\n")) {
		buf, oob := make([]byte, 4096), make([]byte, syscall.CmsgSpace(8*4))
		n, oobn, _, _, err := uc.ReadMsgUnix(buf, oob)
		if err != nil {
			return fail(err)
		}
		if n == 0 {
			return fail(io.ErrUnexpectedEOF)
		}
		line = append(line, buf[:n]...)
		msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			return fail(err)
		}
		for _, m := range msgs {
			fds, err := syscall.ParseUnixRights(&m)
			if err != nil {
				return fail(err)
			}
			for _, fd := range fds {
				f := os.NewFile(uintptr(fd), "socket")
				ln, lerr := net.FileListener(f)
				f.Close()
				if lerr != nil {
					err = lerr
					continue
				}
				listeners = append(listeners, ln)
			}
			if err != nil {
				return fail(err)
			}
		}
		if len(line) > maxRequest {
			return fail(errors.New("the answer does not end"))
		}
	}
	return line, listeners, nil
}

var _ cell.Runner = (*Client)(nil)
