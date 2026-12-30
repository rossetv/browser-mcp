// Command browser-mcp lets Claude use a signed-in Chrome that its owner can take over.
// Each container of a deployment runs one of its commands.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"browser-mcp/internal/chromefiles"
	"browser-mcp/internal/config"
	"browser-mcp/internal/egress"
	"browser-mcp/internal/hand"
	"browser-mcp/internal/wire"
)

const usage = `usage: browser-mcp <command>
  gate           serve the owner's page and Claude's tools
  idle           succeed when nobody is using the browser
  hand           run the screen and Chrome
  native         pass the extension's messages to hand (Chrome starts this)
  egress         run the proxy that is the only way out
  update         fetch Chrome, then keep it up to date
  health <what>  check gate, hand, egress or update`

// Replaced by tests, which hold what the egress command is started with.
var serveEgress = egress.Run

// Where the health checks reach each program on this machine.
var (
	handURL    = "http://127.0.0.1:7000"
	selfURL    = "http://" + selfAddr
	egressAddr = "127.0.0.1:" + egress.Port
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	err := run(ctx, os.Args[1:])
	switch {
	case errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	case errors.Is(err, errInUse):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	case err != nil && !errors.Is(err, context.Canceled):
		slog.Error("stopped", "error", err)
		os.Exit(1)
	}
}

var (
	errUsage = errors.New("usage")
	errInUse = errors.New("the browser is in use")
)

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "gate":
		return serveGate(ctx)
	case "idle":
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return ask(ctx, "/idle")
	case "hand":
		return hand.Run(ctx, hand.Options{})
	case "native":
		// Chrome adds arguments of its own, which are of no use.
		return hand.Native(os.Stdin, os.Stdout)
	case "egress":
		o, err := config.LoadEgress()
		if err != nil {
			return err
		}
		return serveEgress(ctx, o)
	case "update":
		hour, err := config.LoadUpdateHour()
		if err != nil {
			return err
		}
		return chromefiles.Run(ctx, chromefiles.Options{Hour: hour})
	case "health":
		if len(args) != 2 {
			return errUsage
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return health(ctx, args[1])
	}
	return errUsage
}

func health(ctx context.Context, what string) error {
	switch what {
	case "gate":
		return ask(ctx, "/health")
	case "egress":
		return egressHealth(ctx)
	case "update":
		return chromefiles.Health(chromefiles.Options{})
	case "hand":
		return handHealth(ctx)
	}
	return errUsage
}

// handHealth passes while Chrome is up, or on its way.
func handHealth(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, handURL+"/state", nil)
	if err != nil {
		return err
	}
	req.Host = wire.HandHost
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	var s wire.State
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("hand answered %d", res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
		return err
	}
	if s.Chrome == wire.ChromeDown {
		return errors.New("chrome is down")
	}
	return nil
}

// ask puts a question to the gate running in this container.
func ask(ctx context.Context, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, selfURL+path, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusConflict:
		return errInUse
	}
	return fmt.Errorf("the gate answered %d", res.StatusCode)
}

// egressHealth passes once the proxy judges addresses. Until the blocked homes are looked up it
// refuses everything, and an update would start only to fail.
func egressHealth(ctx context.Context) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", egressAddr)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := c.SetDeadline(deadline); err != nil {
			return err
		}
	}
	// A name no resolver is asked for, so the answer is 502 unless everything is refused.
	if _, err := io.WriteString(c, "CONNECT -.invalid:443 HTTP/1.1\r\nHost: -.invalid:443\r\n\r\n"); err != nil {
		return err
	}
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadGateway {
		return errors.New("the proxy refuses everything: a blocked home is not looked up yet")
	}
	return nil
}
