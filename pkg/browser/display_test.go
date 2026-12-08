package browser

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeXvfb puts an executable shell script named Xvfb, with body script, first
// on the PATH, and points the temp directory at a fresh one, which it
// returns, so a test sees every cookie directory startXvfbWithin makes.
func fakeXvfb(t *testing.T, script string) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, XvfbCommand), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	return tmp
}

// cookieDirs returns the cookie directories under tmp.
func cookieDirs(t *testing.T, tmp string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(tmp, displayDirPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// TestStartXvfbFailures checks the real starter against fake Xvfb scripts:
// one that fails, one that exits without a number, one that reports a
// non-number, and one that never reports. Each fails the start with an error
// saying why and leaves no cookie directory behind; and a server that
// reports a number gives a display whose stop removes its directory and ends
// its process.
func TestStartXvfbFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Xvfb is a shell script")
	}
	const timeout = 300 * time.Millisecond
	for _, tc := range []struct {
		name, script, want string
	}{
		{"exits with an error", `echo "fake Xvfb failed" >&2; exit 1`, "fake Xvfb failed"},
		{"exits without a number", `exit 0`, "exited before reporting its display"},
		{"reports a non-number", `echo nonsense >&3; exec sleep 30`, `reported display "nonsense"`},
		{"never reports", `exec sleep 30`, "did not report its display within"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := fakeXvfb(t, tc.script)
			start := time.Now()
			d, err := startXvfbWithin(timeout)
			if err == nil {
				d.stop()
				t.Fatal("startXvfbWithin succeeded, want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("startXvfbWithin = %v, want an error containing %q", err, tc.want)
			}
			if elapsed := time.Since(start); elapsed > timeout+displayStopWait+time.Second {
				t.Errorf("startXvfbWithin took %v", elapsed)
			}
			if left := cookieDirs(t, tmp); len(left) != 0 {
				t.Errorf("cookie directories left after the failed start: %v", left)
			}
		})
	}

	t.Run("reports a number", func(t *testing.T) {
		tmp := fakeXvfb(t, `echo 7 >&3; exec sleep 30`)
		// The full start timeout: this start must succeed, even on a loaded
		// runner.
		d, err := startXvfbWithin(displayStartTimeout)
		if err != nil {
			t.Fatalf("startXvfbWithin = %v", err)
		}
		if d.name != ":7" || d.authFile != filepath.Join(d.dir, displayAuthFile) {
			t.Errorf("display %q with cookie file %q in %q, want :7 and %s in its directory", d.name, d.authFile, d.dir, displayAuthFile)
		}
		info, err := os.Stat(d.dir)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("cookie directory %s: %v, %v; want mode 700", d.dir, info, err)
		}
		if data, err := os.ReadFile(d.authFile); err != nil || len(data) != len(xauthorityEntry(make([]byte, 16))) {
			t.Errorf("cookie file holds %d bytes (%v), want one entry", len(data), err)
		}
		d.stop()
		if left := cookieDirs(t, tmp); len(left) != 0 {
			t.Errorf("cookie directories left after stop: %v", left)
		}
		if _, err := os.Stat("/proc/" + strconv.Itoa(d.pid)); runtime.GOOS == "linux" && !os.IsNotExist(err) {
			t.Errorf("Xvfb process %d remains after stop", d.pid)
		}
	})
}
