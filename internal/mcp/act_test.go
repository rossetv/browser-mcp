package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"browser-mcp/internal/cdp"
	"browser-mcp/internal/drive"
)

func TestAnActThatWasDoneIsNeverCalledFailed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	r.browser.fail = &drive.Sent{Err: context.DeadlineExceeded}
	a := r.call("click", map[string]any{"task": task, "ref": 1})
	if !strings.Contains(a.text, "sent to the page") || !strings.Contains(a.text, "Do not do it again") ||
		strings.Contains(a.text, "did not work") || strings.Contains(a.text, "too long") {
		t.Errorf("%+v", a)
	}
}

func TestAnActThatControlWasTakenFromIsSaidToBeSent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	taken := make(chan error, 1)
	r.browser.fail = &drive.Sent{Err: context.Canceled}
	r.browser.during = func(ctx context.Context) {
		go func() { taken <- r.wheel.Take(context.Background(), "page", "") }()
		<-ctx.Done()
	}
	a := r.call("scroll", map[string]any{"task": task, "direction": "down"})
	if err := <-taken; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.text, "The person has control") || !strings.Contains(a.text, "Do not do it again") {
		t.Errorf("%+v", a)
	}
}

func TestAWaitWithTheWordOfAnEndedTaskIsNotToBeRepeated(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	r.call("finish", map[string]any{"task": task})
	if err := r.wheel.Take(context.Background(), "page", ""); err != nil {
		t.Fatal(err)
	}
	a := r.call("wait_for_person", map[string]any{"task": task})
	if !a.failed || !strings.Contains(a.text, "task has ended") || !strings.Contains(a.text, "open_page") ||
		strings.Contains(a.text, "wait_for_person") {
		t.Errorf("%+v", a)
	}
}

func TestAChromeThatStartsIsSaidWithNothingFromInside(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	inside := errors.New(`cdp: failed to WebSocket dial: Get "http://browser:7000/cdp": dial tcp 192.0.2.7:7000: connection refused`)
	for _, err := range []error{
		fmt.Errorf("%w: %w", drive.ErrStarting, inside),
		fmt.Errorf("the page did not load: %w", fmt.Errorf("%w: %w", cdp.ErrClosed, inside)),
	} {
		r.browser.fail = err
		a := r.call("read_page", map[string]any{"task": task})
		if !a.failed || !strings.Contains(a.text, "Chrome is starting") || !strings.Contains(a.text, "again in a few seconds") ||
			strings.Contains(a.text, "cdp") || strings.Contains(a.text, "browser:7000") {
			t.Errorf("%+v", a)
		}
	}

	// What else the connection says is as raw. What is ours beside it stays.
	r.browser.fail = fmt.Errorf("the fields before [2] were filled, but not that one: %w", &cdp.Error{Code: -32000, Message: "No node with given id"})
	a := r.call("click", map[string]any{"task": task, "ref": 1})
	if !strings.Contains(a.text, "the fields before [2] were filled") || strings.Contains(a.text, "cdp") || strings.Contains(a.text, "given id") {
		t.Errorf("%+v", a)
	}
	r.browser.fail = fmt.Errorf("the page did not load: %w", errors.New("cdp: navigate: net::ERR_NAME_NOT_RESOLVED"))
	if a := r.call("click", map[string]any{"task": task, "ref": 1}); !strings.Contains(a.text, "net::ERR_NAME_NOT_RESOLVED") {
		t.Errorf("%+v", a)
	}
	for _, refused := range []string{"net::ERR_TUNNEL_CONNECTION_FAILED", "net::ERR_HTTP_RESPONSE_CODE_FAILURE"} { // over https, and over http
		r.browser.fail = fmt.Errorf("the page did not load: %w", errors.New("cdp: navigate: "+refused))
		if a := r.call("click", map[string]any{"task": task, "ref": 1}); !strings.Contains(a.text, "could not get through") || strings.Contains(a.text, "net::") {
			t.Errorf("%+v", a)
		}
	}
}

func TestATaskThatCannotBeginIsNotToldWhatIsInside(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if a := r.server.refused(errors.New(`Post "http://browser:7000/restart": connection refused`), ""); !a.IsError ||
		strings.Contains(a.Content[0].(*sdk.TextContent).Text, "7000") {
		t.Errorf("%+v", a.Content[0])
	}
}

func TestAPanicDoesNotHideThatAnActMayBeDone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	task := r.open()
	r.browser.during = func(context.Context) { panic("a page's words") }
	a := r.call("click", map[string]any{"task": task, "ref": 1})
	if !a.failed || !strings.Contains(a.text, "may be done") || strings.Contains(a.text+r.log.String(), "a page's words") {
		t.Errorf("%+v\n%s", a, r.log)
	}
}
