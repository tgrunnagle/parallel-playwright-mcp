package browser

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// This file holds the virtual displays: on Linux with DISPLAY empty, the pool
// starts an Xvfb server for each headed engine before its launch, so each
// engine draws on, and copies to the clipboard of, a display of its own. The
// display holds its engine's process slot with it: it is stopped wherever the
// slot is given back.

// XvfbCommand is the X server a virtual display runs, looked up on the PATH.
const XvfbCommand = "Xvfb"

// errVirtualDisplay wraps the error of a headed launch whose virtual display
// failed to start; the browser itself was never launched.
var errVirtualDisplay = errors.New("failed to start a virtual display")

// Virtual display settings.
const (
	// displayStartTimeout bounds the wait for a new Xvfb to report its
	// display number; one that has not is stopped and fails the launch.
	displayStartTimeout = 5 * time.Second
	// displayStopWait is how long a stopping Xvfb is given to exit after
	// SIGTERM, which lets it remove its socket, before it is killed.
	displayStopWait = 2 * time.Second
	// displayScreen is the screen every virtual display has. It only bounds
	// window placement: every context reports the emulated screen the pool
	// sets from its viewport (screenForViewport).
	displayScreen = "1920x1080x24"
	// displayDirPrefix begins the name of each display's cookie directory
	// under os.TempDir().
	displayDirPrefix = "playwright-mcp-display-"
	// displayAuthFile is the cookie file's name in that directory.
	displayAuthFile = "Xauthority"
)

// UsesVirtualDisplays reports whether a headed engine gets a virtual display of
// its own on a host whose operating system is goos (runtime.GOOS) and whose
// DISPLAY is display: on Linux with DISPLAY empty. Elsewhere headed engines
// use the host's display, as they always have.
func UsesVirtualDisplays(goos, display string) bool {
	return goos == "linux" && display == ""
}

// virtualDisplay is a display the pool started for one engine.
type virtualDisplay struct {
	// name is the display's name, such as ":99", which DISPLAY carries.
	name string
	// authFile is the path of the display's cookie file, which XAUTHORITY
	// carries.
	authFile string
	// dir is the cookie file's directory, and pid the display server's
	// process ID. The pool does not read them; tests do, to check that a
	// stopped display's server and directory are gone.
	dir string
	pid int
	// stopFunc stops the display's server and removes its cookie directory.
	stopFunc func()
	once     sync.Once
}

// stop stops d, once, and waits for it. It is never called with the pool lock
// held.
func (d *virtualDisplay) stop() {
	if d == nil {
		return
	}
	d.once.Do(d.stopFunc)
}

// env returns the environment a launch on d gets: the server's own, with
// DISPLAY and XAUTHORITY naming d. Playwright gives a browser exactly the
// environment the launch passes, so the server's is passed along with them.
func (d *virtualDisplay) env() map[string]string {
	env := make(map[string]string)
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			env[k] = v
		}
	}
	env["DISPLAY"] = d.name
	env["XAUTHORITY"] = d.authFile
	return env
}

// stopDisplays stops every display in displays, at once, and waits for them.
func stopDisplays(displays []*virtualDisplay) {
	var wg sync.WaitGroup
	for _, d := range displays {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.stop()
		}()
	}
	wg.Wait()
}

// displayStarter starts a virtual display.
type displayStarter func() (*virtualDisplay, error)

// startXvfb starts an Xvfb server for one engine, allowing it
// displayStartTimeout to report its display.
func startXvfb() (*virtualDisplay, error) {
	return startXvfbWithin(displayStartTimeout)
}

// startXvfbWithin starts an Xvfb server for one engine. It writes a fresh
// MIT-MAGIC-COOKIE-1 to a cookie file in a new 0700 directory under
// os.TempDir() (newCookieDir) and starts Xvfb with that file as its -auth, so
// only a client presenting the cookie may connect: the server's abstract
// socket is reachable from any process on the host. Xvfb listens on no TCP
// port, picks a free display number itself, and reports it through
// -displayfd (readDisplayNumber). A server that fails to start, exits, or
// reports no number within timeout is stopped, and its cookie directory
// removed, before the error returns.
func startXvfbWithin(timeout time.Duration) (*virtualDisplay, error) {
	dir, authFile, err := newCookieDir()
	if err != nil {
		return nil, err
	}
	removeDir := func() {
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("failed to remove a virtual display's cookie directory", "dir", dir, "error", err)
		}
	}

	r, w, err := os.Pipe()
	if err != nil {
		removeDir()
		return nil, fmt.Errorf("creating the display's number pipe: %w", err)
	}
	// The pipe's write end is the child's descriptor 3: ExtraFiles start
	// there.
	cmd := exec.Command(XvfbCommand,
		"-displayfd", "3",
		"-nolisten", "tcp",
		"-screen", "0", displayScreen,
		"-auth", authFile,
	)
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = displaySysProcAttr()
	var stderr boundedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		removeDir()
		return nil, fmt.Errorf("starting %s: %w", XvfbCommand, err)
	}
	// Only the child holds the write end now, so the read ends at its exit.
	_ = w.Close()
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	stopServer := func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(displayStopWait):
			_ = cmd.Process.Kill()
			<-exited
		}
		removeDir()
	}

	n, err := readDisplayNumber(r, timeout)
	_ = r.Close()
	if err != nil {
		stopServer()
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	name := ":" + strconv.Itoa(n)
	slog.Debug("virtual display started", "display", name, "pid", cmd.Process.Pid)
	return &virtualDisplay{
		name:     name,
		authFile: authFile,
		dir:      dir,
		pid:      cmd.Process.Pid,
		stopFunc: func() {
			stopServer()
			slog.Debug("virtual display stopped", "display", name)
		},
	}, nil
}

// newCookieDir creates a new 0700 directory under os.TempDir() holding a
// cookie file with a fresh random MIT-MAGIC-COOKIE-1 (xauthorityEntry), and
// returns both paths. On an error it leaves no directory behind.
func newCookieDir() (dir, authFile string, err error) {
	dir, err = os.MkdirTemp("", displayDirPrefix)
	if err != nil {
		return "", "", fmt.Errorf("creating the display's cookie directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("restricting the display's cookie directory: %w", err)
	}
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		return "", "", fmt.Errorf("generating the display's cookie: %w", err)
	}
	authFile = filepath.Join(dir, displayAuthFile)
	if err := os.WriteFile(authFile, xauthorityEntry(cookie), 0o600); err != nil {
		return "", "", fmt.Errorf("writing the display's cookie file: %w", err)
	}
	return dir, authFile, nil
}

// readDisplayNumber reads the display number an Xvfb started with
// -displayfd writes to r, followed by a newline, waiting up to timeout. It
// fails when r ends first (the server exited), when the line is not a
// display number, or at the timeout; the caller closes r, which ends the
// read.
func readDisplayNumber(r io.Reader, timeout time.Duration) (int, error) {
	type number struct {
		n   int
		err error
	}
	reported := make(chan number, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadString('\n')
		if err != nil {
			reported <- number{err: fmt.Errorf("%s exited before reporting its display: %w", XvfbCommand, err)}
			return
		}
		n, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil || n < 0 {
			reported <- number{err: fmt.Errorf("%s reported display %q", XvfbCommand, strings.TrimSpace(line))}
			return
		}
		reported <- number{n: n}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case got := <-reported:
		return got.n, got.err
	case <-timer.C:
		return 0, fmt.Errorf("%s did not report its display within %v", XvfbCommand, timeout)
	}
}

// xauthorityEntry returns an Xauthority file holding one MIT-MAGIC-COOKIE-1
// entry for cookie. Its family is FamilyWild and its display number is
// empty, so a client finds it for whichever display Xvfb picks; Xvfb itself
// reads every cookie in its -auth file whatever the entry's address.
func xauthorityEntry(cookie []byte) []byte {
	const familyWild = 0xffff
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint16(familyWild))
	for _, field := range [][]byte{nil, nil, []byte("MIT-MAGIC-COOKIE-1"), cookie} {
		_ = binary.Write(&b, binary.BigEndian, uint16(len(field)))
		b.Write(field)
	}
	return b.Bytes()
}

// boundedBuffer keeps the first 4 KiB written to it, for an Xvfb's error
// output. It is safe for concurrent use.
type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := 4096 - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
