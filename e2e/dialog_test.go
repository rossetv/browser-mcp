//go:build e2e

package e2e

import (
	"testing"
	"time"

	"browser-mcp/cmd/dev/samplesite"
)

// A page's dialog left open at the hand-back is dismissed, never accepted, unless dismissing it
// would leave the page, which is the person's to decide.
func TestADialogOpenAtTheHandBackIsNeverAccepted(t *testing.T) {
	c, task, _ := signedIn(t)
	t.Cleanup(func() {
		// No page of this test may stay in the browser for the next to find.
		mustCompose(t, "restart", "-t", "5", "browser")
		mustCompose(t, "up", "-d", "--wait")
	})
	for _, d := range []struct{ button, said string }{
		{"notice", "The notice was closed."},
		{"cancel", "Declined."},
		{"leave", "ask the person"},
	} {
		c.call(t, "open_page", args{"url": harbour + "/office", "task": task})
		p := openPhone(t, c.ask(t, task))
		p.inControl()
		p.tap(samplesite.Host, d.button)
		onPage(t, samplesite.Host, "/office", "asking")
		start := time.Now()
		p.give()
		p.close()

		page := c.call(t, "wait_for_person", args{"task": task})

		t.Logf("%s: Claude had the page after %s", d.button, time.Since(start).Round(100*time.Millisecond))
		wants(t, page, d.said, "/office")
		lacks(t, page, "Accepted.")
	}
}
