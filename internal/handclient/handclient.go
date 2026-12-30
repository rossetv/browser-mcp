// Package handclient is the gate's side of the calls to hand, which runs in the
// browser's container.
package handclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"browser-mcp/internal/wheel"
	"browser-mcp/internal/wire"
)

// A cut of Claude's relay waits for Chrome and may restart it, which takes
// about 21 s at worst.
const callLimit = 30 * time.Second

var errGetting = errors.New("chrome is still being downloaded")

var _ wheel.Hand = (*Client)(nil)

// Client calls hand. It is safe for concurrent use.
type Client struct {
	base  string
	retry time.Duration
}

// New takes hand's address, "http://browser:7000" in the running stack: hand
// answers to no other Host.
func New(base string) *Client {
	return &Client{base: strings.TrimSuffix(base, "/"), retry: 200 * time.Millisecond}
}

// Base is the address given to New.
func (c *Client) Base() string { return c.base }

// Claude lets Claude's relay in, or cuts it and returns once nothing of
// Claude's can still land.
func (c *Client) Claude(ctx context.Context, in bool) error {
	return c.order(ctx, "/claude", wire.ClaudeRequest{In: in})
}

// Restart ends Chrome and starts the newest.
func (c *Client) Restart(ctx context.Context) error { return c.order(ctx, "/restart", nil) }

// Wake has Chrome started if it sleeps. It does not wait for that: Up does.
func (c *Client) Wake(ctx context.Context) error { return c.order(ctx, "/wake", nil) }

// Sleep ends Chrome and its screen until the next Wake, and returns once they have gone.
func (c *Client) Sleep(ctx context.Context) error { return c.order(ctx, "/sleep", nil) }

// ClosePage closes the page in front, if another is left.
func (c *Client) ClosePage(ctx context.Context) error { return c.order(ctx, "/close", nil) }

// Back goes back one page in the page in front.
func (c *Client) Back(ctx context.Context) error { return c.order(ctx, "/back", nil) }

// Open opens an address in the signed-in window. Just after a start of Chrome
// the extension is not there yet, so it is asked again until it is.
func (c *Client) Open(ctx context.Context, o wire.OpenRequest) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	for {
		err := c.order(ctx, "/open", o)
		// Only "no extension" says that nothing was sent to it.
		var refused *refusal
		if !errors.As(err, &refused) || refused.said != "no extension" {
			return err
		}
		select {
		case <-time.After(c.retry):
		case <-ctx.Done():
			return err
		}
	}
}

// Up returns when Chrome is up, or with an error where it is not even downloaded.
func (c *Client) Up(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var last wire.Chrome
	err := c.Events(ctx, func(s wire.State) {
		last = s.Chrome
		if last == wire.ChromeUp || last == wire.ChromeGetting {
			cancel()
		}
	})
	switch last {
	case wire.ChromeUp:
		return nil
	case wire.ChromeGetting:
		return errGetting
	}
	return err
}

// State is what hand knows now.
func (c *Client) State(ctx context.Context) (s wire.State, err error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	res, err := c.do(ctx, http.MethodGet, "/state", nil)
	if err != nil {
		return s, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return s, fmt.Errorf("hand /state: status %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, wire.MaxState)).Decode(&s); err != nil {
		return s, fmt.Errorf("hand /state: %w", err)
	}
	return s, nil
}

// Events calls f with the state now and after each change, until ctx is done or
// the connection is lost. It always returns an error.
func (c *Client) Events(ctx context.Context, f func(wire.State)) error {
	ws, err := c.dial(ctx, "/events")
	if err != nil {
		return err
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(wire.MaxState)
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			return fmt.Errorf("hand /events: %w", err)
		}
		var s wire.State
		if err := json.Unmarshal(b, &s); err != nil {
			return fmt.Errorf("hand /events: %w", err)
		}
		f(s)
	}
}

// Screen is a connection to the virtual screen, which ends with ctx.
func (c *Client) Screen(ctx context.Context) (io.ReadWriteCloser, error) {
	ws, err := c.dial(ctx, "/rfb")
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(-1)
	return websocket.NetConn(ctx, ws, websocket.MessageBinary), nil
}

func (c *Client) dial(ctx context.Context, path string) (*websocket.Conn, error) {
	ws, res, err := websocket.Dial(ctx, c.base+path, &websocket.DialOptions{HTTPClient: wire.ToHand})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("hand %s: %w", path, err)
	}
	return ws, nil
}

func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("hand %s: %w", path, err)
	}
	res, err := wire.ToHand.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hand %s: %w", path, err)
	}
	return res, nil
}

type refusal struct {
	path   string
	status int
	said   string
}

func (r *refusal) Error() string {
	return fmt.Sprintf("hand %s: status %d: %s", r.path, r.status, r.said)
}

// order makes one of hand's calls that answers 204.
func (c *Client) order(ctx context.Context, path string, body any) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return fmt.Errorf("hand %s: %w", path, err)
		}
	}
	res, err := c.do(ctx, http.MethodPost, path, b)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusNoContent {
		said, _ := io.ReadAll(io.LimitReader(res.Body, 100))
		return &refusal{path: path, status: res.StatusCode, said: strings.TrimSpace(string(said))}
	}
	return nil
}
