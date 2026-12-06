package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
)

const (
	// unresponsiveLimit is the least age of a browser type's failed-probe
	// streak at which the server exits, with browser.exitWhenUnresponsive on.
	unresponsiveLimit = 60 * time.Second
	// unresponsiveStreak is the least failed-probe streak that exits: one
	// failed probe is not enough.
	unresponsiveStreak = 5
	// unresponsiveCheckInterval is how often the engines are checked.
	unresponsiveCheckInterval = 5 * time.Second
)

// enginesFunc reports each launched engine's status, as BrowserPool.Engines
// does.
type enginesFunc func() map[browser.BrowserType]browser.EngineStatus

// probeFailuresFunc reports the failed-probe streak of each browser type
// reported unresponsive, as BrowserPool.ProbeFailures does.
type probeFailuresFunc func() map[browser.BrowserType]browser.ProbeFailure

// exitStatusError ends run and tells main which status to exit with.
type exitStatusError struct {
	code   int
	reason string
}

// Error implements error.
func (e *exitStatusError) Error() string {
	return fmt.Sprintf("exiting with status %d: %s", e.code, e.reason)
}

// unresponsiveExit calls exit, once, when a browser type reported
// unresponsive has a failed-probe streak at least streak probes long that
// began at least limit ago. Disabled, it never does. It keeps no clock of its
// own: the pool reports when each type's streak began, and a probe that
// answers ends the streak, so the count starts over. One owner's engine
// never makes a type unresponsive (see BrowserPool.Engines).
type unresponsiveExit struct {
	enabled  bool
	failures probeFailuresFunc
	streak   int
	limit    time.Duration
	now      func() time.Time
	exit     func(code int)

	exited bool
}

// newUnresponsiveExit returns the watch for browser.exitWhenUnresponsive, with
// the real clock, unresponsiveStreak, and unresponsiveLimit.
func newUnresponsiveExit(enabled bool, failures probeFailuresFunc, exit func(code int)) *unresponsiveExit {
	return &unresponsiveExit{
		enabled:  enabled,
		failures: failures,
		streak:   unresponsiveStreak,
		limit:    unresponsiveLimit,
		now:      time.Now,
		exit:     exit,
	}
}

// check reads each unresponsive browser type's failed-probe streak and calls
// exit with status 1 if one is long enough and old enough. It is not safe for concurrent use.
func (w *unresponsiveExit) check() {
	if !w.enabled || w.exited {
		return
	}
	now := w.now()
	for browserType, failure := range w.failures() {
		unresponsiveFor := now.Sub(failure.Since)
		if failure.Streak < w.streak || unresponsiveFor < w.limit {
			continue
		}
		w.exited = true
		slog.Error("browser type unresponsive past the limit: shutting down so the server's supervisor restarts it",
			"browserType", browserType, "failedProbes", failure.Streak, "unresponsiveFor", unresponsiveFor, "limit", w.limit)
		w.exit(1)
		return
	}
}

// run calls check every interval until ctx ends. Disabled, it returns at once.
func (w *unresponsiveExit) run(ctx context.Context, interval time.Duration) {
	if !w.enabled {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.check()
		}
	}
}

// shutdownWithin runs coord's graceful shutdown and waits for it at most
// limit. A phase can outlast its own deadline when a browser does not answer
// a close, so the caller gets an error at limit and the shutdown goes on in
// the background until the process exits.
func shutdownWithin(coord *shutdown.Coordinator, limit time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- coord.Shutdown(context.Background()) }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return fmt.Errorf("graceful shutdown still running after %v", limit)
	}
}
