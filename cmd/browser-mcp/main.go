// Command browser-mcp lets Claude use a signed-in Chrome that its owner can take over.
// Each container of a deployment runs one of its commands.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"browser-mcp/internal/chromefiles"
	"browser-mcp/internal/egress"
	"browser-mcp/internal/hand"
	"browser-mcp/internal/wire"
)

const usage = `usage: browser-mcp <command>
  hand           run the screen and Chrome
  native         pass the extension's messages to hand (Chrome starts this)
  egress         run the proxy that is the only way out
  update         fetch Chrome, then keep it up to date
  health <what>  check hand, egress or update`

// Replaced by tests, which hold what the egress command is started with.
var serveEgress = egress.Run

// handURL is hand on this machine, as its health check reaches it.
var handURL = "http://127.0.0.1:7000"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	err := run(ctx, os.Args[1:])
	switch {
	case errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	case err != nil && !errors.Is(err, context.Canceled):
		slog.Error("stopped", "error", err)
		os.Exit(1)
	}
}

var errUsage = errors.New("usage")

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "hand":
		return hand.Run(ctx, hand.Options{})
	case "native":
		// Chrome adds arguments of its own, which are of no use.
		return hand.Native(os.Stdin, os.Stdout)
	case "egress":
		return serveEgress(ctx, egressOptions(os.Getenv))
	case "update":
		o, err := updateOptions(os.Getenv)
		if err != nil {
			return err
		}
		return chromefiles.Run(ctx, o)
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

// egressOptions reads the proxy's settings. Options.Map stays empty: it sends
// made-up names to any address, unjudged, and is for tests alone.
func egressOptions(getenv func(string) string) egress.Options {
	list := func(name string) []string {
		return strings.FieldsFunc(getenv(name), func(r rune) bool { return r == ',' || r == ' ' })
	}
	return egress.Options{
		Resolvers:    list("BROWSER_MCP_RESOLVER"),
		BlockedSites: list("BROWSER_MCP_BLOCKED_SITES"),
		BlockedHomes: list("BROWSER_MCP_BLOCKED_HOMES"),
	}
}

func updateOptions(getenv func(string) string) (chromefiles.Options, error) {
	o := chromefiles.Options{Hour: 4}
	if s := getenv("BROWSER_MCP_UPDATE_HOUR"); s != "" {
		hour, err := strconv.Atoi(s)
		if err != nil || hour < 0 || hour > 23 {
			return o, errors.New("BROWSER_MCP_UPDATE_HOUR must be an hour from 0 to 23")
		}
		o.Hour = hour
	}
	return o, nil
}

func health(ctx context.Context, what string) error {
	switch what {
	case "egress":
		return egress.Check(ctx)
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
