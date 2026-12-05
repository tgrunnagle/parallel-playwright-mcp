package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
)

// stopPool is a browser.BrowserPool whose Stop waits until release is closed,
// ignoring its context as a pool waiting on a hung browser's close does.
type stopPool struct {
	browser.BrowserPool
	release chan struct{}
}

func (p *stopPool) Stop(context.Context) error {
	<-p.release
	return nil
}

// TestShutdownWithin checks that shutdownWithin returns the shutdown's result
// when it finishes, and an error at the limit when the pool's Stop hangs.
func TestShutdownWithin(t *testing.T) {
	newCoordinator := func(pool browser.BrowserPool) *shutdown.Coordinator {
		config := shutdown.DefaultConfig().
			WithDrainTimeout(50 * time.Millisecond).
			WithPhaseTimeout(50 * time.Millisecond).
			WithTotalTimeout(200 * time.Millisecond)
		return shutdown.NewCoordinator(config, &http.Server{Addr: "127.0.0.1:0"}, nil, pool, nil)
	}

	t.Run("finishes", func(t *testing.T) {
		release := make(chan struct{})
		close(release)
		if err := shutdownWithin(newCoordinator(&stopPool{release: release}), 5*time.Second); err != nil {
			t.Errorf("shutdownWithin() = %v, want nil", err)
		}
	})

	t.Run("pool hangs", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		const limit = 300 * time.Millisecond
		start := time.Now()
		err := shutdownWithin(newCoordinator(&stopPool{release: release}), limit)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("shutdownWithin() = nil, want an error at the limit")
		}
		if elapsed < limit || elapsed > limit+2*time.Second {
			t.Errorf("shutdownWithin returned after %v, want about %v", elapsed, limit)
		}
	})
}

// TestUnresponsiveExitRun checks that run returns at once when disabled, and
// otherwise checks on each tick, exits once an engine's failed-probe streak
// is long and old enough, and returns when its context ends.
func TestUnresponsiveExitRun(t *testing.T) {
	// The streak began well past the limit: check reads its clock before
	// the report, so a Since exactly unresponsiveLimit before the report
	// would be a few nanoseconds short on a fine-grained clock.
	since := time.Now().Add(-2 * unresponsiveLimit)
	unresponsive := func() map[browser.BrowserType]browser.ProbeFailure {
		return map[browser.BrowserType]browser.ProbeFailure{
			browser.BrowserChromium: {Streak: unresponsiveStreak, Since: since},
		}
	}

	t.Run("disabled", func(t *testing.T) {
		w := newUnresponsiveExit(false, unresponsive, func(int) { t.Error("exit called while disabled") })
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.run(context.Background(), time.Millisecond)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("run did not return at once while disabled")
		}
	})

	t.Run("enabled", func(t *testing.T) {
		exits := make(chan int, 1)
		w := newUnresponsiveExit(true, unresponsive, func(code int) { exits <- code })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			w.run(ctx, time.Millisecond)
		}()
		select {
		case code := <-exits:
			if code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("run did not exit for an engine with a long, old failed-probe streak")
		}
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("run did not return after its context ended")
		}
	})
}

// TestExitStatus checks the status main exits with for each way run ends.
func TestExitStatus(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"clean", nil, 0},
		{"signal", context.Canceled, 0},
		{"server error", errors.New("listen: address in use"), 1},
		{"unresponsive engine", &exitStatusError{code: 1, reason: "a browser engine stayed unresponsive"}, 1},
		{"wrapped exit status", fmt.Errorf("run: %w", &exitStatusError{code: 3, reason: "test"}), 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := exitStatus(tt.err); got != tt.want {
				t.Errorf("exitStatus(%v) = %d, want %d", tt.err, got, tt.want)
			}
		})
	}
}
