package testchrome

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChromeGoesWithTheTestProcessThatIsKilled(t *testing.T) {
	const child = "TESTCHROME_CHILD"
	if os.Getenv(child) != "" {
		address, _, err := Start()
		fmt.Println("at", address, err)
		select {}
	}
	if _, err := find(); errors.Is(err, ErrNone) && os.Getenv("CI") == "" {
		t.Skip(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run="+t.Name())
	temp := t.TempDir()
	cmd.Env = append(os.Environ(), child+"=1", "TMPDIR="+temp)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	fields := strings.Fields(line)
	links, _ := filepath.Glob(filepath.Join(temp, "test-chrome-*", "SingletonSocket"))
	if len(links) != 1 {
		t.Errorf("the profile's links to a socket: %q", links)
	}
	var socket string
	for _, link := range links {
		if socket, err = os.Readlink(link); err != nil {
			t.Error(err)
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if len(fields) < 2 || !strings.HasPrefix(fields[1], "ws://") {
		t.Fatalf("the child said %q", line)
	}
	at, err := url.Parse(fields[1])
	if err != nil {
		t.Fatal(err)
	}

	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		c, err := net.Dial("tcp", at.Host)
		if err == nil {
			_ = c.Close()
		}
		left, _ := os.ReadDir(temp)
		if err != nil && len(left) == 0 {
			if _, err := os.Stat(filepath.Dir(socket)); err == nil {
				t.Errorf("Chrome's folder for its socket is left: %s", filepath.Dir(socket))
			}
			return
		}
		if time.Now().After(end) {
			t.Fatalf("Chrome still listens: %v, and left %v", err == nil, left)
		}
	}
}
