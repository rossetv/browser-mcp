package chromefiles

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The tests do not run in parallel: starting a script while another test
// writes one can fail with "text file busy".

// scripts holds each fake program once, however many tests link to it: macOS
// takes a third of a second to start a program it has not seen.
var scripts = struct {
	dir    string
	byBody map[string]string
}{byBody: map[string]string{}}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "chromefiles")
	if err != nil {
		panic(err)
	}
	scripts.dir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// link puts a program with this body at path. It finds its test's files beside path.
func link(t *testing.T, path, body string) {
	t.Helper()
	real, ok := scripts.byBody[body]
	if !ok {
		real = filepath.Join(scripts.dir, strconv.Itoa(len(scripts.byBody)))
		if err := os.WriteFile(real, []byte("#!/bin/sh\nctl=${0%/*}\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		scripts.byBody[body] = real
	}
	_ = os.Remove(path)
	if err := os.Symlink(real, path); err != nil {
		t.Fatal(err)
	}
}

const goodChrome = `echo '<html><body>chrome-works</body></html>'`

type fake struct {
	t   *testing.T
	ctl string
	now time.Time
	o   Options
}

// newFake has fake apt-get, dpkg-deb, ldd and Chrome. Files in ctl say what they do.
func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, ctl: t.TempDir(), now: time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)}
	script := func(name, body string) string {
		path := filepath.Join(f.ctl, name)
		link(t, path, body)
		return path
	}
	f.o = Options{
		Dir: t.TempDir(),
		AptGet: script("apt-get", `echo "$*" >>"$ctl/apt.log"
for a; do case $a in
Dir::Etc::SourceList=*) cp "${a#*=}" "$ctl/list" ;;
update) [ ! -e "$ctl/update" ] || . "$ctl/update" ;;
--print-uris) echo "'https://dl.google.com/x.deb' google-chrome-stable_$(cat "$ctl/version")_arm64.deb 1 SHA256:0"; exit ;;
download) [ ! -e "$ctl/download" ] || . "$ctl/download"
  cp "$ctl/version" google-chrome-stable_x.deb ;;
esac; done`),
		DpkgDeb: script("dpkg-deb", `case $1 in
-x) [ ! -e "$ctl/unpack" ] || . "$ctl/unpack"
  mkdir -p "$3/opt/google/chrome" && ln -s "$(readlink "$ctl/chrome")" "$3/opt/google/chrome/chrome" ;;
esac`),
		Ldd:     script("ldd", `cat "$ctl/libs" 2>/dev/null || echo 'libc.so.6 => /lib/libc.so.6'`),
		Keyring: "/keys/google.asc",
		Arch:    "arm64",
		Proxy:   "http://proxy.example.com:3128",
		Now:     func() time.Time { return f.now },
	}
	f.chrome(goodChrome)
	f.offer("100.0.0.1-1")
	return f
}

func (f *fake) set(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.ctl, name), []byte(content+"\n"), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) offer(version string) { f.set("version", version) }
func (f *fake) chrome(body string)   { link(f.t, filepath.Join(f.ctl, "chrome"), body) }

func (f *fake) check() error { return f.o.withDefaults().check(context.Background()) }

func (f *fake) mustCheck() {
	f.t.Helper()
	if err := f.check(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) read(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// files is what is in the Chrome folder, the record of a failed trial aside, and
// where current leads.
func (f *fake) files() (names, current string) {
	f.t.Helper()
	entries, err := os.ReadDir(f.o.Dir)
	if err != nil {
		f.t.Fatal(err)
	}
	var all []string
	for _, e := range entries {
		if e.Name() != "failed" {
			all = append(all, e.Name())
		}
	}
	current, _ = os.Readlink(filepath.Join(f.o.Dir, "current"))
	return strings.Join(all, " "), current
}

func (f *fake) want(names, current string) {
	f.t.Helper()
	if n, c := f.files(); n != names || c != current {
		f.t.Errorf("folder holds %q and current is %q, want %q and %q", n, c, names, current)
	}
}

func (f *fake) checked() string { return f.read(filepath.Join(f.o.Dir, "checked")) }

func TestFirstFetchMakesChromeCurrent(t *testing.T) {
	f := newFake(t)
	f.mustCheck()

	f.want("100.0.0.1-1 checked current", "100.0.0.1-1")
	if _, err := os.Stat(filepath.Join(f.o.Dir, "current", inFolder)); err != nil {
		t.Error(err)
	}
	if got := f.checked(); got != "2027-01-10T12:00:00Z\n" {
		t.Errorf("checked holds %q", got)
	}
	want := "deb [arch=arm64 signed-by=/keys/google.asc] https://dl.google.com/linux/chrome-stable/deb stable main\n"
	if got := f.read(filepath.Join(f.ctl, "list")); got != want {
		t.Errorf("apt's list is %q", got)
	}
	log := f.read(filepath.Join(f.ctl, "apt.log"))
	for _, arg := range []string{"Acquire::https::Proxy=http://proxy.example.com:3128", "Error-Mode=any", "Dir::Etc::SourceParts=-"} {
		if strings.Count(log, arg) != 3 {
			t.Errorf("apt-get was not given %s every time:\n%s", arg, log)
		}
	}
}

func TestNothingNewerIsStillACheck(t *testing.T) {
	f := newFake(t)
	f.mustCheck()
	// Nothing newer is on offer, so nothing is downloaded either.
	f.set("download", "exit 1")
	f.now = f.now.Add(24 * time.Hour)
	f.mustCheck()

	if got := f.checked(); got != "2027-01-11T12:00:00Z\n" {
		t.Errorf("checked holds %q", got)
	}
}

func TestOlderVersionIsNeverInstalled(t *testing.T) {
	f := newFake(t)
	f.offer("100.0.0.10-1")
	f.mustCheck()
	f.offer("100.0.0.9-1")
	f.mustCheck()

	f.want("100.0.0.10-1 checked current", "100.0.0.10-1")
}

func TestTwoVersionsAreKept(t *testing.T) {
	f := newFake(t)
	for _, v := range []string{"100.0.0.1-1", "100.0.0.2-1", "101.0.0.0-1"} {
		f.offer(v)
		f.mustCheck()
	}
	f.want("100.0.0.2-1 101.0.0.0-1 checked current", "101.0.0.0-1")
}

func TestAFailureKeepsTheOldChrome(t *testing.T) {
	for name, breakIt := range map[string]func(*fake){
		"update":          func(f *fake) { f.set("update", "exit 100") },
		"download":        func(f *fake) { f.set("download", "exit 100") },
		"unpacking":       func(f *fake) { f.set("unpack", `mkdir -p "$3/opt"; exit 2`) },
		"missing library": func(f *fake) { f.set("libs", "libnss3.so => not found") },
		"crashing trial":  func(f *fake) { f.chrome("echo chrome-works; exit 133") },
		"blank page":      func(f *fake) { f.chrome("echo '<html></html>'") },
		"odd version":     func(f *fake) { f.offer("../../x") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.mustCheck()
			before := f.checked()
			f.offer("101.0.0.0-1")
			breakIt(f)
			f.now = f.now.Add(24 * time.Hour)

			if err := f.check(); err == nil {
				t.Fatal("the check passed")
			}
			f.want("100.0.0.1-1 checked current", "100.0.0.1-1")
			if f.checked() != before {
				t.Error("the failed check was recorded")
			}
		})
	}
}

func TestAHangIsStoppedWithItsChildren(t *testing.T) {
	for name, breakIt := range map[string]func(f *fake, hang string){
		"download": func(f *fake, hang string) { f.set("download", hang); f.o.Timeout = 2 * time.Second },
		"unpack":   func(f *fake, hang string) { f.set("unpack", hang); f.o.Timeout = 2 * time.Second },
		"trial":    func(f *fake, hang string) { f.chrome(hang); f.o.TryTimeout = 2 * time.Second },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			pidFile := filepath.Join(f.ctl, "child")
			breakIt(f, "sleep 60 & echo $! >'"+pidFile+"'; wait")

			if err := f.check(); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("got %v", err)
			}
			f.want("", "")
			pid, err := strconv.Atoi(strings.TrimSpace(f.read(pidFile)))
			if err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Fatal("the child still runs")
				}
			}
		})
	}
}

func TestLeftoversOfACrashAreClearedAway(t *testing.T) {
	f := newFake(t)
	f.mustCheck()
	// As after a crash between the last two renames, and in the middle of a download.
	for _, d := range []string{"101.0.0.0-1/half", ".work/deb"} {
		if err := os.MkdirAll(filepath.Join(f.o.Dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.o.Dir, ".work/deb/half.deb"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f.offer("101.0.0.0-1")
	f.mustCheck()

	f.want("100.0.0.1-1 101.0.0.0-1 checked current", "101.0.0.0-1")
	if _, err := os.Stat(filepath.Join(f.o.Dir, "current/half")); err == nil {
		t.Error("the half unpacked folder was used")
	}
}

func TestACurrentChromeThatIsGoneIsFetchedAgain(t *testing.T) {
	f := newFake(t)
	f.mustCheck()
	if err := os.Remove(filepath.Join(f.o.Dir, "current", inFolder)); err != nil {
		t.Fatal(err)
	}
	f.mustCheck()

	if _, err := os.Stat(filepath.Join(f.o.Dir, "current", inFolder)); err != nil {
		t.Error(err)
	}
}

// checkTimes runs Run on a clock that jumps, and gives the times of its first n checks.
func (f *fake) checkTimes(n int, before func(check int)) []time.Time {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var times []time.Time
	seen := 0
	look := func() {
		if c := strings.Count(f.read(filepath.Join(f.ctl, "apt.log")), " update\n"); c > seen {
			seen = c
			times = append(times, f.now)
			if before != nil {
				before(c)
			}
		}
		if len(times) >= n {
			cancel()
		}
	}
	f.o.Wait = func(ctx context.Context, d time.Duration) error {
		look()
		if ctx.Err() == nil {
			f.now = f.now.Add(d)
		}
		return ctx.Err()
	}
	if err := Run(ctx, f.o); !errors.Is(err, context.Canceled) {
		f.t.Fatal(err)
	}
	return times
}

func equalTimes(t *testing.T, got []time.Time, want ...string) {
	t.Helper()
	var s []string
	for _, g := range got {
		s = append(s, g.Format(time.RFC3339))
	}
	if strings.Join(s, " ") != strings.Join(want, " ") {
		t.Errorf("checked at %v, want %v", s, want)
	}
}

func TestRunFetchesAtOnceThenRetriesAfterAnHourThenNightly(t *testing.T) {
	f := newFake(t)
	f.o.Hour = 4
	f.set("download", "exit 1")

	got := f.checkTimes(3, func(check int) {
		if check == 1 {
			if err := os.Remove(filepath.Join(f.ctl, "download")); err != nil {
				t.Fatal(err)
			}
		}
	})

	equalTimes(t, got, "2027-01-10T12:00:00Z", "2027-01-10T13:00:00Z", "2027-01-11T04:00:00Z")
}

func TestRunKeepsTheHourAcrossSummerTime(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		start time.Time
		want  []string
	}{
		{time.Date(2027, 3, 27, 12, 0, 0, 0, zone), []string{"2027-03-28T04:00:00+02:00", "2027-03-29T04:00:00+02:00"}},
		{time.Date(2027, 10, 30, 12, 0, 0, 0, zone), []string{"2027-10-31T04:00:00+01:00", "2027-11-01T04:00:00+01:00"}},
	} {
		f := newFake(t)
		// Checked just now, so the start itself has nothing to make up.
		f.now = c.start
		f.mustCheck()
		if err := os.Remove(filepath.Join(f.ctl, "apt.log")); err != nil {
			t.Fatal(err)
		}
		f.o.Hour = 4

		equalTimes(t, f.checkTimes(2, nil), c.want...)
	}
}

func TestRunChecksAtOnceWhenTheLastCheckIsOld(t *testing.T) {
	for name, c := range map[string]struct {
		age  time.Duration // none where nothing is written
		want string
	}{
		"older than a day": {25 * time.Hour, "2027-01-10T12:00:00Z"},
		"never written":    {0, "2027-01-10T12:00:00Z"},
		"within a day":     {23 * time.Hour, "2027-01-11T04:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			start := f.now
			f.now = start.Add(-c.age)
			f.mustCheck()
			if c.age == 0 {
				if err := os.Remove(filepath.Join(f.o.Dir, "checked")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(filepath.Join(f.ctl, "apt.log")); err != nil {
				t.Fatal(err)
			}
			f.now = start
			f.o.Hour = 4

			equalTimes(t, f.checkTimes(1, nil), c.want)
		})
	}
}

func TestHealthFailsAfterSevenDaysWithoutACheck(t *testing.T) {
	f := newFake(t)
	if Health(f.o) == nil {
		t.Error("healthy before the first start")
	}
	f.set("download", "exit 1")
	start := f.now
	f.checkTimes(1, nil)

	at := func(since time.Time, d time.Duration, healthy bool) {
		t.Helper()
		f.now = since.Add(d)
		if err := Health(f.o); (err == nil) != healthy {
			t.Errorf("%v after %v: %v", d, since, err)
		}
	}
	week := 7 * 24 * time.Hour
	// A later start does not count the week again.
	f.now = start.Add(week - time.Hour)
	f.checkTimes(2, nil)
	at(start, week-time.Second, true)
	at(start, week, false)

	if err := os.Remove(filepath.Join(f.ctl, "download")); err != nil {
		t.Fatal(err)
	}
	f.mustCheck()
	worked := f.now
	at(worked, week-time.Second, true)
	at(worked, week, false)
}

func TestAVersionThatFailedItsTrialIsNotFetchedAgain(t *testing.T) {
	f := newFake(t)
	f.mustCheck()
	f.offer("101.0.0.0-1")
	f.set("libs", "libnss3.so => not found")
	if err := f.check(); err == nil {
		t.Fatal("the trial passed")
	}

	// A check after a restart knows only what is on disk.
	f.set("download", "exit 1")
	f.now = f.now.Add(24 * time.Hour)
	f.mustCheck()

	f.want("100.0.0.1-1 checked current", "100.0.0.1-1")
	// Chrome is behind what is on offer, so this is no check that worked.
	if got := f.checked(); got != "2027-01-10T12:00:00Z\n" {
		t.Errorf("checked holds %q", got)
	}

	// With nothing newer than the Chrome in use on offer, it is.
	f.offer("100.0.0.1-1")
	f.mustCheck()
	if got := f.checked(); got != "2027-01-11T12:00:00Z\n" {
		t.Errorf("checked holds %q", got)
	}

	for _, broken := range []string{"download", "libs"} {
		if err := os.Remove(filepath.Join(f.ctl, broken)); err != nil {
			t.Fatal(err)
		}
	}
	f.offer("101.0.0.1-1")
	f.mustCheck()
	f.want("100.0.0.1-1 101.0.0.1-1 checked current", "101.0.0.1-1")
}

func TestAVersionThatFailedItsTrialIsTriedAgainOnceAWeek(t *testing.T) {
	f := newFake(t)
	f.mustCheck()
	f.offer("101.0.0.0-1")
	good := f.read(filepath.Join(f.ctl, "chrome"))
	f.chrome("exit 1")
	fetched := func() int {
		return strings.Count(f.read(filepath.Join(f.ctl, "apt.log")), " download google-chrome-stable\n")
	}
	// Every check asks where the package is, which is a download that is only printed.
	for _, day := range []struct {
		hours int
		tries bool
	}{{0, true}, {24, false}, {6 * 24, true}, {24, false}} {
		f.now = f.now.Add(time.Duration(day.hours) * time.Hour)
		before := fetched()
		err := f.check()
		if tried := fetched()-before == 2; tried != day.tries || tried != (err != nil) {
			t.Errorf("after %d more hours: tried %v, %v", day.hours, tried, err)
		}
	}

	f.now = f.now.Add(7 * 24 * time.Hour)
	f.chrome(good)
	f.mustCheck()
	f.want("100.0.0.1-1 101.0.0.0-1 checked current", "101.0.0.0-1")
}

func TestWithoutAChromeAVersionThatFailedIsFetchedAgain(t *testing.T) {
	f := newFake(t)
	f.set("libs", "libnss3.so => not found")
	if err := f.check(); err == nil {
		t.Fatal("the trial passed")
	}
	if err := os.Remove(filepath.Join(f.ctl, "libs")); err != nil {
		t.Fatal(err)
	}
	f.mustCheck()

	f.want("100.0.0.1-1 checked current", "100.0.0.1-1")
}

func TestATrialCutShortByAStopIsNotAFailedOne(t *testing.T) {
	f := newFake(t)
	trying := filepath.Join(f.ctl, "trying")
	f.chrome(": >'" + trying + "'; exec sleep 60")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.o.withDefaults().check(ctx) }()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(trying); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the trial never began")
		}
	}
	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.o.Dir, "failed")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the version was recorded as failed: %v", err)
	}
}
