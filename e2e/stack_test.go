//go:build e2e

// Package e2e starts the whole development stack and plays both sides of it: Claude, as an MCP
// client, and the person, in a headless Chrome the size of a phone.
package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"browser-mcp/cmd/dev/samplesite"
)

const (
	project     = "browser-mcp-e2e"
	port        = "18743"
	controlPort = "18744"
	site        = "https://browser.localhost:" + port
	harbour     = "https://" + samplesite.Host
	ferry       = "https://" + samplesite.OtherHost + "/"
)

// web reaches the pretend Access, trusting the development authority alone.
var web *http.Client

func compose(args ...string) (string, error) {
	cmd := exec.Command("docker", append([]string{"compose", "-p", project, "--env-file", "e2e/dev.env",
		"-f", "deploy/compose.yml", "-f", "e2e/compose.yml"}, args...)...)
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "DEV_PORT="+port, "DEV_CONTROL_PORT="+controlPort)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("docker compose %s: %w: %s", strings.Join(args, " "), err, errs.String())
	}
	return out.String(), nil
}

func mustCompose(t *testing.T, args ...string) string {
	t.Helper()
	out, err := compose(args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		return 1
	}
	build := exec.Command("docker", "build", "-q", "--target", "dev", "-t", "browser-mcp-dev:local", ".")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		return fail(fmt.Errorf("the image was not built: %w: %s", err, out))
	}
	// Before as well: a run that was killed leaves its stack up, with tabs and added sites.
	down()
	defer down()
	if _, err := compose("up", "-d", "--wait"); err != nil {
		return fail(err)
	}
	if err := waitForChrome(); err != nil {
		return fail(err)
	}
	if err := trust(); err != nil {
		return fail(err)
	}
	stopPhone, err := startPhone()
	if err != nil {
		return fail(err)
	}
	defer stopPhone()

	code := m.Run()
	if said := heardThePassword(); said != "" {
		fmt.Fprintln(os.Stderr, "e2e: an answer to Claude held the typed password:", said)
		code = 1
	}
	if code != 0 {
		logs, _ := compose("logs", "--tail=40", "gate", "browser", "egress", "front")
		fmt.Fprintln(os.Stderr, logs)
	}
	return code
}

// down stops the stack and forgets what it saved, all but Chrome, which takes a while to fetch.
func down() {
	if _, err := compose("down"); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
	}
	// There is none before the first run.
	_ = exec.Command("docker", "volume", "rm", "-f", project+"_data", project+"_profile").Run()
}

// The updater fetches Chrome at the first start of a new volume.
func waitForChrome() error {
	for deadline := time.Now().Add(15 * time.Minute); ; time.Sleep(time.Second) {
		_, err := compose("exec", "-T", "updater", "test", "-x", "/chrome/current/opt/google/chrome/chrome")
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("chrome was not fetched: %w", err)
		}
	}
}

func trust() error {
	ca, err := compose("exec", "-T", "front", "cat", "/usr/local/share/ca-certificates/browser-mcp-dev.crt")
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		return fmt.Errorf("the development authority's certificate is not one")
	}
	var dialer net.Dialer
	web = &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		// The name is the site's own, on this machine.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, "127.0.0.1:"+port)
		},
	}}
	return nil
}

// sampleState is what happened on the made-up sites, and where things are on the last page of one.
type sampleState struct {
	Bookings []samplesite.Booking `json:"bookings"`
	SignedIn []string             `json:"signedIn"`
	Code     string               `json:"code"`
	Layout   samplesite.Layout    `json:"layout"`
}

func sampled(t *testing.T, host string) sampleState {
	t.Helper()
	res, err := http.Get("http://127.0.0.1:" + controlPort + "/state?host=" + host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var s sampleState
	if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// forgetLayouts empties what the sites said of their pages, which they say again while they are shown.
func forgetLayouts(t *testing.T) {
	t.Helper()
	res, err := http.Post("http://127.0.0.1:"+controlPort+"/unseen", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

// until polls for a state, never for a time.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never came: %s", what)
		}
	}
}

// restartGate starts the gate again, which forgets the tasks and keeps what it saved, and waits
// until it lets Claude in or says why not.
func restartGate(t *testing.T) *claude {
	t.Helper()
	mustCompose(t, "restart", "-t", "5", "gate")
	c := newClaude(t)
	until(t, "a gate that answers", func() bool {
		text, failed := c.try("open_page", args{"url": ferry})
		if failed {
			return strings.Contains(text, "locked") || strings.Contains(text, "person has control")
		}
		c.finish(t, taskOf(text))
		return true
	})
	return c
}

// fresh starts with no site added, nobody signed in and no tab of an earlier test.
func fresh(t *testing.T) *claude {
	t.Helper()
	res, err := http.Post("http://127.0.0.1:"+controlPort+"/reset", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	mustCompose(t, "exec", "-T", "gate", "rm", "-f", "/data/state.json")
	// Chrome brings its tabs back from its profile, and Claude closes none of the person's, so
	// they would fill the browser.
	mustCompose(t, "rm", "-s", "-f", "browser")
	if out, err := exec.Command("docker", "volume", "rm", project+"_profile").CombinedOutput(); err != nil {
		t.Fatalf("the profile was not removed: %v: %s", err, out)
	}
	mustCompose(t, "up", "-d", "--wait", "browser")
	return restartGate(t)
}
