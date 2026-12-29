// Package chromefiles fetches Chrome from Google, tries it, and keeps it up to date.
//
// Under Options.Dir, "current" links to the folder of the version in use,
// "checked" holds when the last check that worked was made and "failed" the
// version that last failed its trial, and when.
package chromefiles

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxAge     = 7 * 24 * time.Hour
	retryAfter = time.Hour
	staleAfter = 24 * time.Hour
	// tryAgain is when a version that failed its trial gets another: a busy night
	// may have been the reason.
	tryAgain = 7 * 24 * time.Hour

	pkg = "google-chrome-stable"
	// inFolder is where Chrome is inside a version's folder.
	inFolder = "opt/google/chrome/chrome"
)

// Options names every path and command. A zero field takes the real value.
type Options struct {
	Dir string
	// Hour is the hour of the nightly check, in the machine's time zone.
	Hour int

	AptGet  string
	DpkgDeb string
	Ldd     string
	// Keyring is Google's signing key, against which apt checks the download.
	Keyring string
	// Status is dpkg's list of installed packages.
	Status string
	Arch   string
	Proxy  string

	// Timeout limits each call of apt-get and dpkg-deb, TryTimeout each trial of Chrome.
	Timeout    time.Duration
	TryTimeout time.Duration

	Now func() time.Time
	// Wait returns after d, or earlier with an error when ctx ends.
	Wait func(ctx context.Context, d time.Duration) error
}

func (o Options) withDefaults() Options {
	o.Dir = cmp.Or(o.Dir, "/chrome")
	o.AptGet = cmp.Or(o.AptGet, "apt-get")
	o.DpkgDeb = cmp.Or(o.DpkgDeb, "dpkg-deb")
	o.Ldd = cmp.Or(o.Ldd, "ldd")
	o.Keyring = cmp.Or(o.Keyring, "/usr/share/keyrings/google-chrome.asc")
	o.Status = cmp.Or(o.Status, "/var/lib/dpkg/status")
	o.Arch = cmp.Or(o.Arch, runtime.GOARCH)
	o.Proxy = cmp.Or(o.Proxy, os.Getenv("HTTPS_PROXY"))
	o.Timeout = cmp.Or(o.Timeout, 30*time.Minute)
	o.TryTimeout = cmp.Or(o.TryTimeout, 2*time.Minute)
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Wait == nil {
		o.Wait = wait
	}
	return o
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Run checks at once when there is no Chrome or the last check is a day old,
// then every night at the hour, and an hour after a check that failed. It
// returns when ctx ends.
func Run(ctx context.Context, o Options) error {
	o = o.withDefaults()
	started := filepath.Join(o.Dir, "started")
	if _, err := os.Stat(started); errors.Is(err, fs.ErrNotExist) {
		if err := writeTime(started, o.Now()); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	next := nextNight(o.Now(), o.Hour)
	_, missing := os.Stat(filepath.Join(o.Dir, "current", inFolder))
	// A machine that is off at night would otherwise never be checked.
	last, err := readTime(filepath.Join(o.Dir, "checked"))
	if missing != nil || err != nil || o.Now().Sub(last) > staleAfter {
		next = o.Now()
	}
	for {
		// In short steps, by the wall clock: a timer stands still while the machine sleeps.
		for left := next.Sub(o.Now()); left > 0; left = next.Sub(o.Now()) {
			if err := o.Wait(ctx, min(left, time.Minute)); err != nil {
				return err
			}
		}
		err := o.check(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			slog.Error("Chrome was not updated; trying again in an hour", "error", err)
			next = o.Now().Add(retryAfter)
		} else {
			next = nextNight(o.Now(), o.Hour)
		}
	}
}

func nextNight(now time.Time, hour int) time.Time {
	y, m, d := now.Date()
	next := time.Date(y, m, d, hour, 0, 0, 0, now.Location())
	if !next.After(now) {
		next = time.Date(y, m, d+1, hour, 0, 0, 0, now.Location())
	}
	return next
}

// Health fails when no check has worked for seven days, counted from the first
// start where none ever has.
func Health(o Options) error {
	o = o.withDefaults()
	last, err := readTime(filepath.Join(o.Dir, "checked"))
	if errors.Is(err, fs.ErrNotExist) {
		last, err = readTime(filepath.Join(o.Dir, "started"))
	}
	if err != nil {
		return err
	}
	if o.Now().Sub(last) >= maxAge {
		return fmt.Errorf("chrome has not been checked with success since %s", last.Format(time.RFC3339))
	}
	return nil
}

func readTime(path string) (time.Time, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
}

func writeTime(path string, t time.Time) error {
	return writeLine(path, t.UTC().Format(time.RFC3339))
}

func writeLine(path, s string) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(s+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// check brings Chrome up to date and records that it did. It records nothing where
// the version on offer is left out for having failed, so that Health tells in the end.
func (o Options) check(ctx context.Context) error {
	work := filepath.Join(o.Dir, ".work")
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(work); err != nil {
			slog.Warn("could not empty the work folder", "error", err)
		}
	}()
	for _, d := range []string{"state/lists/partial", "cache/archives/partial", "deb", "home"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			return err
		}
	}

	apt, err := o.update(ctx, work)
	if err != nil {
		return err
	}
	// The version is asked for first: the package is over 100 MB.
	out, err := apt("--print-uris", "download", pkg)
	if err != nil {
		return err
	}
	offered, err := offeredVersion(out)
	if err != nil {
		return err
	}

	current := ""
	if target, err := os.Readlink(filepath.Join(o.Dir, "current")); err == nil {
		current = filepath.Base(target)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, missing := os.Stat(filepath.Join(o.Dir, "current", inFolder))
	failed, err := o.failed()
	if err != nil {
		return err
	}
	have, ok := parseVersion(current)
	want, _ := parseVersion(offered)
	switch order := slices.Compare(want, have); {
	// A profile does not open in an older Chrome.
	case ok && order < 0:
		slog.Warn("kept Chrome, as an older version was offered", "current", current, "offered", offered)
	case ok && order == 0 && missing == nil:
	case missing == nil && failed == offered:
		slog.Warn("kept Chrome, as the version on offer failed its trial", "current", current, "offered", offered)
		return nil
	default:
		if _, err := apt("download", pkg); err != nil {
			return err
		}
		debs, err := filepath.Glob(filepath.Join(work, "deb", "*.deb"))
		if err != nil || len(debs) != 1 {
			return fmt.Errorf("apt-get left %d packages", len(debs))
		}
		if err := o.install(ctx, work, debs[0], offered, current); err != nil {
			return err
		}
		slog.Info("Chrome updated", "version", offered)
	}
	return writeTime(filepath.Join(o.Dir, "checked"), o.Now())
}

// failed is the version that failed its trial not long ago, "" for none.
func (o Options) failed() (string, error) {
	line, err := os.ReadFile(filepath.Join(o.Dir, "failed"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if version, at, ok := strings.Cut(strings.TrimSpace(string(line)), " "); ok {
		if t, err := time.Parse(time.RFC3339, at); err == nil && o.Now().Sub(t) < tryAgain {
			return version, nil
		}
	}
	return "", nil
}

// update reads Google's package list, so that apt checks Google's signature,
// and gives apt-get as set up for that list.
func (o Options) update(ctx context.Context, work string) (func(...string) (string, error), error) {
	list := filepath.Join(work, "list")
	line := fmt.Sprintf("deb [arch=%s signed-by=%s] https://dl.google.com/linux/chrome-stable/deb stable main\n", o.Arch, o.Keyring)
	if err := os.WriteFile(list, []byte(line), 0o644); err != nil {
		return nil, err
	}
	args := []string{
		"-o", "Dir::State=" + filepath.Join(work, "state"),
		"-o", "Dir::Cache=" + filepath.Join(work, "cache"),
		"-o", "Dir::Etc::SourceList=" + list,
		"-o", "Dir::Etc::SourceParts=-",
		"-o", "Dir::State::status=" + o.Status,
		// Without this an update that fetched nothing still exits with success.
		"-o", "APT::Update::Error-Mode=any",
	}
	if o.Proxy != "" {
		args = append(args, "-o", "Acquire::http::Proxy="+o.Proxy, "-o", "Acquire::https::Proxy="+o.Proxy)
	}
	apt := func(command ...string) (string, error) {
		return run(ctx, o.Timeout, filepath.Join(work, "deb"), nil, o.AptGet, append(slices.Clip(args), command...)...)
	}
	_, err := apt("update")
	return apt, err
}

// offeredVersion reads the version in the file name that apt-get gives for a
// download: 'url' name_version_arch.deb size hash.
func offeredVersion(uris string) (string, error) {
	if fields := strings.Fields(uris); len(fields) >= 2 {
		if name := strings.Split(fields[1], "_"); len(name) == 3 {
			if _, ok := parseVersion(name[1]); ok {
				return name[1], nil
			}
		}
	}
	return "", fmt.Errorf("apt-get offers %q", tail(uris))
}

// install unpacks and tries the package, and only then makes it current.
func (o Options) install(ctx context.Context, work, deb, version, old string) error {
	unpacked := filepath.Join(work, "unpacked")
	if _, err := run(ctx, o.Timeout, "", nil, o.DpkgDeb, "-x", deb, unpacked); err != nil {
		return err
	}
	if err := o.try(ctx, work, filepath.Join(unpacked, inFolder)); err != nil {
		err = fmt.Errorf("version %s failed its trial: %w", version, err)
		// A trial cut short by a stop says nothing about the version.
		if ctx.Err() == nil {
			err = errors.Join(err, writeLine(filepath.Join(o.Dir, "failed"), version+" "+o.Now().UTC().Format(time.RFC3339)))
		}
		return err
	}

	folder := filepath.Join(o.Dir, version)
	// Left by a crash before the link was moved, or lacking Chrome.
	if err := os.RemoveAll(folder); err != nil {
		return err
	}
	if err := os.Rename(unpacked, folder); err != nil {
		return err
	}
	link := filepath.Join(work, "current")
	if err := os.Symlink(version, link); err != nil {
		return err
	}
	// After a power cut the link must not lead to files that never reached the disk.
	syscall.Sync() //nolint:errcheck // it returns nothing on Linux
	if err := os.Rename(link, filepath.Join(o.Dir, "current")); err != nil {
		return err
	}
	if old != version {
		o.prune(version, old)
	}
	return nil
}

func (o Options) try(ctx context.Context, work, chrome string) error {
	out, err := run(ctx, o.TryTimeout, "", nil, o.Ldd, chrome)
	if err != nil {
		return err
	}
	if strings.Contains(out, "not found") {
		return fmt.Errorf("a library is missing: %s", tail(out))
	}
	home := filepath.Join(work, "home")
	// The script joins the two halves, so the whole word shows only if the page ran.
	out, err = run(ctx, o.TryTimeout, "", []string{"HOME=" + home}, chrome,
		"--headless=new", "--user-data-dir="+filepath.Join(home, "profile"),
		"--no-first-run", "--no-default-browser-check", "--disable-dev-shm-usage",
		"--disable-breakpad", "--dump-dom",
		`data:text/html,<script>document.write("chrome-"+"works")</script>`)
	if err != nil {
		return err
	}
	if !strings.Contains(out, "chrome-works") {
		return errors.New("the headless page did not show")
	}
	return nil
}

// prune removes every version but these two: Chrome may still run from the old one.
func (o Options) prune(current, old string) {
	entries, err := os.ReadDir(o.Dir)
	if err != nil {
		slog.Warn("could not remove old versions", "error", err)
		return
	}
	for _, e := range entries {
		if _, ok := parseVersion(e.Name()); !ok || !e.IsDir() || e.Name() == current || e.Name() == old {
			continue
		}
		if err := os.RemoveAll(filepath.Join(o.Dir, e.Name())); err != nil {
			slog.Warn("could not remove an old version", "error", err)
		}
	}
}

// parseVersion reads a Debian version of Chrome, such as 159.0.8154.112-1.
func parseVersion(s string) ([]int, bool) {
	var v []int
	for _, part := range strings.Split(strings.ReplaceAll(s, "-", "."), ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return nil, false
		}
		v = append(v, n)
	}
	return v, true
}

// run gives back what the command wrote to standard output. The command and its
// children are killed when it takes longer than limit.
func run(ctx context.Context, limit time.Duration, dir string, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var stdout, stderr strings.Builder
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if cmd.Process != nil {
		// Children that outlived it.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", filepath.Base(name), err, tail(stderr.String()))
	}
	return stdout.String(), nil
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	return s[max(0, len(s)-500):]
}
