// Package mcp gives the owner's Claude its tools for the browser. No tool acts or answers unless Claude has
// control, and there is none that runs a script or touches files or cookies.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"browser-mcp/internal/access"
	"browser-mcp/internal/drive"
	"browser-mcp/internal/wheel"
)

const (
	// maxBody is far more than any call to these tools needs.
	maxBody = 64 << 10
	// callTimeout bounds one call. waitFor keeps a silent answer well inside what Cloudflare and the Claude app
	// allow, with room to read the page after it.
	callTimeout = time.Minute
	waitFor     = 90 * time.Second
	readLimit   = 20 * time.Second
)

// Browser is what the tools and the wheel need of Claude's control; *drive.Driver is it.
type Browser interface {
	Open(ctx context.Context, address string) (string, error)
	Read(ctx context.Context, part int) (string, error)
	Click(ctx context.Context, ref int) (string, error)
	Fill(ctx context.Context, fields []drive.Field, submit bool) (string, error)
	Choose(ctx context.Context, ref int, option string) (string, error)
	Press(ctx context.Context, key string) (string, error)
	Scroll(ctx context.Context, ref int, direction string) (string, error)
	Back(ctx context.Context) (string, error)
	SwitchTab(ctx context.Context, tab int) (string, error)
	CloseTab(ctx context.Context, tab int) (string, error)
	AnswerDialog(ctx context.Context, accept bool, text string) (string, error)
	Picture(ctx context.Context) ([]byte, error)
	// Close ends the task, and lists the tabs that it leaves open.
	Close(ctx context.Context) (kept string, err error)
	// Resume gives a *drive.Restarted if Chrome was started again and nothing has said so yet.
	Resume(ctx context.Context) error
	Where() (address string, clean bool)
	Tab(ctx context.Context) (address, target string, err error)
	Attach(ctx context.Context, target string) error
	DismissDialog(ctx context.Context) error
	DisposeClean(ctx context.Context) error
	Rest(ctx context.Context)
	Holds(ctx context.Context) bool
}

var _ Browser = (*drive.Driver)(nil)

// ForWheel makes the wheel.Drive of a browser.
func ForWheel(b Browser) wheel.Drive { return wheelDrive{b} }

type wheelDrive struct{ Browser }

func (d wheelDrive) Page(ctx context.Context) (address, target string, err error) { return d.Tab(ctx) }

func (d wheelDrive) CloseClean(ctx context.Context) error { return d.DisposeClean(ctx) }

// Options is what the handler is made with. Every field but Log is needed.
type Options struct {
	// URL is the address of the person's page, such as https://browser.example.com.
	URL     string
	Access  *access.Checker
	Wheel   *wheel.Wheel
	Browser Browser
	Log     *slog.Logger
}

type server struct {
	Options
	link    string // the person's page, with its slash
	waitFor time.Duration

	mu       sync.Mutex
	waitTask string // whose waits are counted
	waits    int
}

// Handler serves /mcp. Every request needs the Access proof of the owner for the mcp part; anything else gets a
// 403 with an empty body.
func Handler(o Options) http.Handler { return newServer(o).handler() }

func newServer(o Options) *server {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &server{Options: o, link: strings.TrimSuffix(o.URL, "/") + "/", waitFor: waitFor}
}

func (s *server) handler() http.Handler {
	m := sdk.NewServer(&sdk.Implementation{Name: "browser", Title: "Browser", Version: "1"},
		&sdk.ServerOptions{Instructions: instructions,
			// The tool list never changes while the server runs, so no change notices are offered.
			Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}}})
	names := s.register(m)
	m.AddReceivingMiddleware(logged(s.Log, names))
	// The SDK's own Host check refuses a proxy on the same host that passes on the public name. The proof below
	// is what keeps a stranger's web page out.
	served := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return m },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		defer func() {
			if p := recover(); p != nil {
				s.Log.Error("mcp panic", "panic", fmt.Sprintf("%T", p))
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		refused := func(status int, reason string) {
			s.Log.Warn("mcp refused", "status", status, "reason", reason)
		}
		if _, err := s.Access.Owner(r.Header, access.MCP); err != nil {
			refused(http.StatusForbidden, err.Error())
			w.WriteHeader(http.StatusForbidden)
			return
		}
		// Only a web page sends an Origin, and none has business here.
		if len(r.Header.Values("Origin")) > 0 {
			refused(http.StatusForbidden, "origin")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if status, reason := screen(w, r); reason != "" {
			refused(status, reason)
			return
		}
		served.ServeHTTP(w, r)
	})
}

// screen reads the body within the size cap and answers, itself, a request the SDK must not get. For such a
// request it gives the status it answered with and a fixed reason to log.
func screen(w http.ResponseWriter, r *http.Request) (status int, reason string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, fmt.Sprintf("request body exceeds %d bytes", tooBig.Limit), http.StatusRequestEntityTooLarge)
			return http.StatusRequestEntityTooLarge, "request body too large"
		}
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return http.StatusBadRequest, "unreadable request body"
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		rpcError(w, http.StatusBadRequest, nil, jsonrpc.CodeInvalidRequest, "Batches are not accepted: send one request at a time.")
		return http.StatusBadRequest, "batch"
	}
	// The SDK's own decoder, so both read the same method.
	msg, err := jsonrpc.DecodeMessage(body)
	if req, ok := msg.(*jsonrpc.Request); err == nil && ok && req.Method == "subscriptions/listen" {
		// This server sends no notices, so it offers no stream to listen on.
		rpcError(w, http.StatusNotFound, req.ID.Raw(), jsonrpc.CodeMethodNotFound, "subscriptions/listen is not supported.")
		return http.StatusNotFound, "subscriptions/listen"
	}
	return 0, ""
}

func rpcError(w http.ResponseWriter, status int, id any, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message}})
}

// outcome is how a call that did not work is named in the log: fixed words of ours.
type outcome string

func (o outcome) Error() string { return string(o) }

// logged writes one line for each tool call, with nothing that came from Claude, the person or a page.
func logged(log *slog.Logger, tools map[string]bool) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (res sdk.Result, err error) {
			call, ok := req.(*sdk.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}
			name := call.Params.Name
			if !tools[name] {
				name = "unregistered"
			}
			start := time.Now()
			defer func() {
				if p := recover(); p != nil {
					log.Error("mcp panic", "tool", name, "panic", fmt.Sprintf("%T", p), "stack", string(debug.Stack()))
					// Nobody knows how far it came.
					res, err = problem("panic", "Something broke in these tools in the middle of that call. If it was to press, "+
						"fill or send something, it may be done: call read_page to see before you do it again."), nil
				}
			}()
			res, err = next(ctx, method, req)
			kind := outcome("ok")
			if r, ok := res.(*sdk.CallToolResult); ok && r != nil && r.IsError {
				// Any other error is the SDK's, and it repeats the arguments.
				if !errors.As(r.GetError(), &kind) {
					kind = "bad-arguments"
				}
			}
			if err != nil {
				kind = "error"
			}
			log.Info("mcp", "tool", name, "outcome", string(kind), "duration", time.Since(start).Round(time.Millisecond))
			return res, err
		}
	}
}
