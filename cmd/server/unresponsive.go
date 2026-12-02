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
	// unresponsiveLimit is how long an engine stays unresponsive before the
	// server exits, with browser.exitWhenUnresponsive on.
	unresponsiveLimit = 60 * time.Second
	// unresponsiveCheckInterval is how often the engines are checked.
	unresponsiveCheckInterval = 5 * time.Second
)

// enginesFunc reports each launched engine's status, as BrowserPool.Engines
// does.
type enginesFunc func() map[browser.BrowserType]browser.EngineStatus

// exitStatusError ends run and tells main which status to exit with.
type exitStatusError struct {
	code   int
	reason string
}

// Error implements error.
func (e *exitStatusError) Error() string {
	return fmt.Sprintf("exiting with status %d: %s", e.code, e.reason)
}

// unresponsiveExit calls exit, once, when an engine has been unresponsive for
// limit. Disabled, it never does. It measures from the first check that sees
// the engine unresponsive; an engine seen responding again starts over.
type unresponsiveExit struct {
	enabled bool
	engines enginesFunc
	limit   time.Duration
	now     func() time.Time
	exit    func(code int)

	since  map[browser.BrowserType]time.Time
	exited bool
}

// newUnresponsiveExit returns the watch for browser.exitWhenUnresponsive, with
// the real clock and unresponsiveLimit.
func newUnresponsiveExit(enabled bool, engines enginesFunc, exit func(code int)) *unresponsiveExit {
	return &unresponsiveExit{
		enabled: enabled,
		engines: engines,
		limit:   unresponsiveLimit,
		now:     time.Now,
		exit:    exit,
		since:   make(map[browser.BrowserType]time.Time),
	}
}

// check reads the engines and calls exit with status 1 if one has been
// unresponsive for the limit. It is not safe for concurrent use.
func (w *unresponsiveExit) check() {
	if !w.enabled || w.exited {
		return
	}
	now := w.now()
	engines := w.engines()
	for browserType := range w.since {
		if engines[browserType] != browser.EngineUnresponsive {
			delete(w.since, browserType)
		}
	}
	for browserType, status := range engines {
		if status != browser.EngineUnresponsive {
			continue
		}
		first, seen := w.since[browserType]
		if !seen {
			w.since[browserType] = now
			continue
		}
		if unresponsiveFor := now.Sub(first); unresponsiveFor >= w.limit {
			w.exited = true
			slog.Error("browser engine unresponsive past the limit: shutting down so the server's supervisor restarts it",
				"browserType", browserType, "unresponsiveFor", unresponsiveFor, "limit", w.limit)
			w.exit(1)
			return
		}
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
