//go:build integration

package browser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// TestVirtualDisplayPerEngine checks, with real browsers and Xvfb, that each
// headed engine gets a display of its own: two sessions' engines draw on two
// displays and do not share a clipboard, a display ends with its engine
// whether the engine is closed, lost, or stopped with the pool, and a client
// without the display's cookie cannot connect to it. It runs on Linux with
// Xvfb on the PATH.
func TestVirtualDisplayPerEngine(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("virtual displays are started only on Linux")
	}
	if _, err := exec.LookPath(XvfbCommand); err != nil {
		skipUnlessCI(t, "%s is not on the PATH: %v", XvfbCommand, err)
	}
	// Cookie directories go to a temp directory of this test's own, so the
	// stop subtest's check sees no other process's.
	t.Setenv("TMPDIR", t.TempDir())
	ctx := context.Background()

	// A secure context, which the clipboard API needs: 127.0.0.1 is one.
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>display</title><p>display</p>`))
	}))
	t.Cleanup(fixture.Close)

	// newPool returns a started headed pool that gives each engine a display
	// of its own, whatever this host's DISPLAY.
	newPool := func(t *testing.T) *browserPool {
		t.Helper()
		pool := NewBrowserPoolWithOptions(PoolOptions{DefaultHeadless: false}).(*browserPool)
		pool.virtualDisplays = true
		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		t.Cleanup(func() {
			if pool.running {
				_ = pool.Stop(ctx)
			}
			pool.background.Wait()
		})
		return pool
	}
	newContext := func(t *testing.T, pool *browserPool, owner EngineOwner) playwright.BrowserContext {
		t.Helper()
		c, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{
			Owner:       owner,
			Permissions: []string{"clipboard-read", "clipboard-write"},
		})
		if err != nil {
			t.Fatalf("NewContext(%v) failed: %v", owner, err)
		}
		return c
	}
	newPage := func(t *testing.T, c playwright.BrowserContext) playwright.Page {
		t.Helper()
		page, err := c.NewPage()
		if err != nil {
			t.Fatalf("NewPage failed: %v", err)
		}
		if _, err := page.Goto(fixture.URL); err != nil {
			t.Fatalf("Goto failed: %v", err)
		}
		if err := page.BringToFront(); err != nil {
			t.Fatalf("BringToFront failed: %v", err)
		}
		return page
	}
	// displayOf returns the display of the engine that serves owner.
	displayOf := func(t *testing.T, pool *browserPool, owner EngineOwner) *virtualDisplay {
		t.Helper()
		pool.mu.RLock()
		defer pool.mu.RUnlock()
		browser, ok := pool.browsers[engineKey{browserType: BrowserChromium, owner: owner}]
		if !ok {
			t.Fatalf("no engine for %v", owner)
		}
		d := pool.displays[browser]
		if d == nil {
			t.Fatalf("the engine for %v has no virtual display", owner)
		}
		return d
	}
	// waitGone waits for d's server process and cookie directory to be gone.
	waitGone := func(t *testing.T, d *virtualDisplay) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			_, procErr := os.Stat(filepathProc(d.pid))
			_, dirErr := os.Stat(d.dir)
			if os.IsNotExist(procErr) && os.IsNotExist(dirErr) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("display %s: Xvfb process %d present = %v, cookie directory %s present = %v; want both gone",
					d.name, d.pid, procErr == nil, d.dir, dirErr == nil)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	assertRunning := func(t *testing.T, d *virtualDisplay) {
		t.Helper()
		cmdline, err := os.ReadFile(filepathProc(d.pid) + "/cmdline")
		if err != nil || !strings.HasPrefix(string(cmdline), XvfbCommand) {
			t.Fatalf("display %s: process %d is not a running Xvfb (cmdline %q, %v)", d.name, d.pid, cmdline, err)
		}
		info, err := os.Stat(d.dir)
		if err != nil {
			t.Fatalf("display %s: cookie directory: %v", d.name, err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("display %s: cookie directory mode %o, want 700", d.name, perm)
		}
	}

	t.Run("clipboard per engine", func(t *testing.T) {
		pool := newPool(t)
		alicePage := newPage(t, newContext(t, pool, sessionOwnerFor("clip-a")))
		bobPage := newPage(t, newContext(t, pool, sessionOwnerFor("clip-b")))
		aliceDisplay, bobDisplay := displayOf(t, pool, sessionOwnerFor("clip-a")), displayOf(t, pool, sessionOwnerFor("clip-b"))
		if aliceDisplay.name == bobDisplay.name {
			t.Fatalf("both engines draw on display %s, want two displays", aliceDisplay.name)
		}
		assertRunning(t, aliceDisplay)
		assertRunning(t, bobDisplay)

		const text = "virtual-display-clipboard"
		if _, err := alicePage.Evaluate(`text => navigator.clipboard.writeText(text)`, text); err != nil {
			t.Fatalf("writeText: %v", err)
		}
		got, err := alicePage.Evaluate(`() => navigator.clipboard.readText()`)
		if err != nil || got != text {
			t.Fatalf("readText in the writing session = %v, %v; want %q: the premise of this test does not hold", got, err, text)
		}
		got, err = bobPage.Evaluate(`() => navigator.clipboard.readText()`)
		if err != nil {
			t.Fatalf("readText in the other session: %v", err)
		}
		if got == text {
			t.Errorf("the other session's readText = %q: the clipboard is shared between engines", got)
		}
	})

	t.Run("display ends with the engine", func(t *testing.T) {
		pool := newPool(t)
		owner := sessionOwnerFor("ends")
		c := newContext(t, pool, owner)
		d := displayOf(t, pool, owner)
		assertRunning(t, d)
		// A session's engine closes with its last context.
		if err := pool.CloseContext(ctx, c); err != nil {
			t.Fatalf("CloseContext: %v", err)
		}
		waitGone(t, d)
	})

	t.Run("lost engine", func(t *testing.T) {
		pool := newPool(t)
		owner := sessionOwnerFor("lost")
		newPage(t, newContext(t, pool, owner))
		d := displayOf(t, pool, owner)
		assertRunning(t, d)
		// Kill every process of the engine's browser: those launched with
		// the display's cookie file.
		killed := 0
		procs, _ := filepath.Glob("/proc/[0-9]*/environ")
		for _, environ := range procs {
			data, err := os.ReadFile(environ)
			if err != nil || !slices.Contains(strings.Split(string(data), "\x00"), "XAUTHORITY="+d.authFile) {
				continue
			}
			pid, err := strconv.Atoi(filepath.Base(filepath.Dir(environ)))
			if err != nil {
				continue
			}
			if proc, err := os.FindProcess(pid); err == nil && proc.Kill() == nil {
				killed++
			}
		}
		if killed == 0 {
			t.Fatalf("found no browser process with XAUTHORITY=%s", d.authFile)
		}
		waitGone(t, d)
		pool.mu.RLock()
		_, held := pool.browsers[engineKey{browserType: BrowserChromium, owner: owner}]
		pool.mu.RUnlock()
		if held {
			t.Error("the pool still holds the killed engine")
		}
	})

	t.Run("stop", func(t *testing.T) {
		pool := newPool(t)
		newContext(t, pool, sessionOwnerFor("stop-a"))
		newContext(t, pool, sessionOwnerFor("stop-b"))
		displays := []*virtualDisplay{displayOf(t, pool, sessionOwnerFor("stop-a")), displayOf(t, pool, sessionOwnerFor("stop-b"))}
		if err := pool.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		// Stop waits for the displays, so they are gone when it returns.
		for _, d := range displays {
			if _, err := os.Stat(filepathProc(d.pid)); !os.IsNotExist(err) {
				t.Errorf("display %s: Xvfb process %d remains after Stop", d.name, d.pid)
			}
			if _, err := os.Stat(d.dir); !os.IsNotExist(err) {
				t.Errorf("display %s: cookie directory %s remains after Stop", d.name, d.dir)
			}
		}
		if left, _ := filepath.Glob(filepath.Join(os.TempDir(), displayDirPrefix+"*")); len(left) != 0 {
			t.Errorf("cookie directories remain under %s after Stop: %v", os.TempDir(), left)
		}
	})

	t.Run("no cookie", func(t *testing.T) {
		xdpyinfo, err := exec.LookPath("xdpyinfo")
		if err != nil {
			skipUnlessCI(t, "xdpyinfo is not on the PATH: %v", err)
		}
		pool := newPool(t)
		owner := sessionOwnerFor("cookie")
		newContext(t, pool, owner)
		d := displayOf(t, pool, owner)
		// HOME is a fresh directory, so no ~/.Xauthority stands in for the
		// missing XAUTHORITY.
		home := t.TempDir()
		run := func(env ...string) ([]byte, error) {
			cmd := exec.Command(xdpyinfo, "-display", d.name)
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, env...)
			return cmd.CombinedOutput()
		}
		if out, err := run("XAUTHORITY=" + d.authFile); err != nil {
			t.Fatalf("xdpyinfo with the cookie failed: %v\n%s: the premise of this test does not hold", err, out)
		}
		out, err := run()
		if err == nil {
			t.Fatalf("xdpyinfo without the cookie connected to %s:\n%s", d.name, out)
		}
		t.Logf("xdpyinfo without the cookie: %v: %s", err, strings.TrimSpace(string(out)))
	})
}

// skipUnlessCI skips the test with the message, or fails it when the CI
// environment variable is set: the integration workflow installs Xvfb and
// xdpyinfo, so their absence there is a broken workflow, not a reason to skip.
func skipUnlessCI(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatalf(format+" (CI is set: the integration workflow installs it)", args...)
	}
	t.Skipf(format, args...)
}

// sessionOwnerFor returns the owner for a session named id, as the session
// manager passes with auth off.
func sessionOwnerFor(id string) EngineOwner {
	return SessionOwner("sess-"+id, "sess-"+id)
}

// filepathProc returns the /proc directory of process pid.
func filepathProc(pid int) string {
	return "/proc/" + strconv.Itoa(pid)
}
