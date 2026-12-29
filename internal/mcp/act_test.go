package mcp

import (
	"context"
	"strings"
	"testing"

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
