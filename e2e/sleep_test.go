//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

func TestChromeSleepsWhileNobodyUsesItAndLosesNothing(t *testing.T) {
	c, task, _ := signedIn(t)
	// Of this pass the site's cookie says no more than that it lasts for the browser's session.
	page := c.call(t, "open_page", args{"url": harbour + "/check", "task": task})
	if strings.Contains(page, "Are you a person?") { // or it was passed in this Chrome before
		page = c.call(t, "click", args{"ref": refOf(t, page, "I am not a robot"), "task": task})
	}
	wants(t, page, "Stay two nights")
	c.finish(t, task)
	old := running(t)
	p := openPhone(t, site+"/")
	p.click("#lock")
	p.see("the locked screen", "!d.getElementById('locked').hidden")
	p.close()

	// Without this file the gate knows of no use before its start, and need not wait minutes. It looks once a minute.
	mustCompose(t, "exec", "-T", "gate", "rm", "/data/state.json.used")
	mustCompose(t, "restart", "-t", "5", "gate")
	for deadline := time.Now().Add(90 * time.Second); running(t) != ""; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("Chrome still runs")
		}
	}

	if left := mustCompose(t, "exec", "-T", "browser", "sh", "-c", `cat /proc/[0-9]*/comm`); strings.Contains(left, "Xvnc") || strings.Contains(left, "openbox") {
		t.Errorf("still running: %s", strings.Fields(left))
	}
	// Ended in any other way, Chrome may lose the last seconds' sign-ins.
	mustCompose(t, "exec", "-T", "browser", "grep", "-q", `"exit_type":"Normal"`, "/profile/p/Default/Preferences")
	mustCompose(t, "exec", "-T", "browser", "/usr/local/bin/browser-mcp", "health", "hand")
	mustCompose(t, "exec", "-T", "gate", "/usr/local/bin/browser-mcp", "idle")
	c = newClaude(t)
	wants(t, c.refused(t, "open_page", args{"url": ferry}), "locked")
	newer := newVersion(t, old)
	if got := running(t); got != "" {
		t.Fatalf("woken by a refused call or an update: %s", got)
	}

	p = openPhone(t, site+"/")
	p.click("#unlock")
	p.see("the live page", "d.getElementById('locked').hidden && d.getElementById('starting').hidden")
	p.close()
	if got := running(t); got != newer {
		t.Errorf("Chrome %q runs, want the updated one", got)
	}

	// As after a restart of the machine, there is none again until somebody needs it.
	connections := func() int { return strings.Count(mustCompose(t, "logs", "gate"), "connected to the browser") }
	before := connections()
	mustCompose(t, "restart", "browser")
	if got := running(t); got != "" {
		t.Errorf("started for nobody: %s", got)
	}
	until(t, "the gate to find the browser again", func() bool { return connections() > before })
	task, page = c.open(t, harbour+"/check")
	wants(t, page, "Window: signed-in", "Stay two nights")
	lacks(t, page, "started again")
	wants(t, c.call(t, "open_page", args{"url": harbour + "/", "task": task}), account)
}
