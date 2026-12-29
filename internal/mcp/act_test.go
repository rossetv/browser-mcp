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
