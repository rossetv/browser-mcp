//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

// running is the folder of the Chrome that runs now, "" while none does.
func running(t *testing.T) string {
	t.Helper()
	out := mustCompose(t, "exec", "-T", "browser", "sh", "-c",
		`cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' '\n' | grep -a '^/chrome/' | head -n 1`)
	parts := strings.Split(strings.TrimSpace(out), "/")
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

// newVersion does what the updater does with one: a folder of its own, and the link moved to it.
func newVersion(t *testing.T, old string) string {
	t.Helper()
	newer := old + "-next"
	mustCompose(t, "exec", "-T", "updater", "sh", "-c", "cp -al /chrome/"+old+" /chrome/"+newer+" && ln -sfn "+newer+" /chrome/current")
	t.Cleanup(func() {
		mustCompose(t, "exec", "-T", "updater", "ln", "-sfn", old, "/chrome/current")
		mustCompose(t, "restart", "browser") // Chrome may still run from the folder
		mustCompose(t, "exec", "-T", "updater", "rm", "-rf", "/chrome/"+newer)
	})
	return newer
}

// The gate looks once a minute, so this waits for two looks.
func TestAnUpdateWaitsForTheBrowserToBeFreeAndKeepsTheLogin(t *testing.T) {
	signedIn(t)
	// A hand-back counts as use for a while, which a restart of the gate takes from this file's time.
	mustCompose(t, "exec", "-T", "gate", "rm", "/data/state.json.used")
	c := restartGate(t)
	task, page := c.open(t, harbour+"/")
	wants(t, page, account)
	old := running(t)
	if old == "" {
		t.Fatal("no Chrome runs")
	}

	newer := newVersion(t, old)
	// A time, not a state: nothing shows that the gate looked and held back.
	time.Sleep(62 * time.Second)
	if got := running(t); got != old {
		t.Fatalf("Chrome was restarted under a task: %s", got)
	}
	if _, err := compose("exec", "-T", "gate", "/usr/local/bin/browser-mcp", "idle"); err == nil {
		t.Fatal("the gate calls a browser in use free")
	}

	c.finish(t, task)
	for deadline := time.Now().Add(90 * time.Second); running(t) != newer; time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("Chrome %s still runs", running(t))
		}
	}
	_, page = c.openOnceUp(t, harbour+"/")
	wants(t, page, "Window: signed-in", account)
}
