package shutdown

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// sweepRecorder is a session manager whose Cleanup can block until released,
// and which records the order of Cleanup and CloseAll calls.
type sweepRecorder struct {
	orderedMockSessionManager

	mu         sync.Mutex
	events     []string
	inCleanup  bool
	sweeps     int
	block      chan struct{} // when non-nil, the first Cleanup waits on it
	cleanupHit chan struct{} // closed when the first Cleanup starts
	cleaned    int
}

func newSweepRecorder() *sweepRecorder {
	r := &sweepRecorder{cleanupHit: make(chan struct{})}
	r.orderedMockSessionManager = orderedMockSessionManager{order: &[]string{}, mu: &sync.Mutex{}}
	return r
}

func (r *sweepRecorder) Cleanup(_ context.Context, _ time.Duration) (int, error) {
	r.mu.Lock()
	r.sweeps++
	first := r.sweeps == 1
	r.inCleanup = true
	r.events = append(r.events, "sweep-start")
	block := r.block
	r.mu.Unlock()

	if first {
		close(r.cleanupHit)
		if block != nil {
			// Ignore ctx on purpose: shutdown must wait for the sweep to return.
			<-block
		}
	}

	r.mu.Lock()
	r.inCleanup = false
	r.events = append(r.events, "sweep-end")
	n := r.cleaned
	r.mu.Unlock()
	return n, nil
}

func (r *sweepRecorder) CloseAll(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inCleanup {
		r.events = append(r.events, "closeall-during-sweep")
	}
	r.events = append(r.events, "closeall")
	return nil
}

func (r *sweepRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

var _ session.BrowserSessionManager = (*sweepRecorder)(nil)

// TestIdleSweeperStopsOnShutdown checks that shutdown waits for a sweep in
// progress to return before CloseAll starts, and that no sweep starts after.
func TestIdleSweeperStopsOnShutdown(t *testing.T) {
	mgr := newSweepRecorder()
	mgr.block = make(chan struct{})

	sweeper := newIdleSweeper(mgr, time.Minute, 10*time.Millisecond)
	coord := NewCoordinator(DefaultConfig().WithPhaseTimeout(5*time.Second), nil, mgr, newMockBrowserPool(), nil)
	coord.SetIdleSweeper(sweeper)
	sweeper.Start()

	select {
	case <-mgr.cleanupHit:
	case <-time.After(5 * time.Second):
		t.Fatal("sweeper never ran Cleanup")
	}

	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- coord.Shutdown(context.Background()) }()

	// While the sweep is blocked, CloseAll must not start.
	time.Sleep(100 * time.Millisecond)
	for _, e := range mgr.snapshot() {
		if e == "closeall" {
			t.Fatal("CloseAll started while a sweep was in progress")
		}
	}

	close(mgr.block)
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("Shutdown() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not finish after the sweep returned")
	}

	// Give a stray ticker several intervals to fire a sweep that should not run.
	time.Sleep(100 * time.Millisecond)

	events := mgr.snapshot()
	closeAt := -1
	for i, e := range events {
		switch e {
		case "closeall-during-sweep":
			t.Errorf("CloseAll ran during a sweep: %v", events)
		case "closeall":
			closeAt = i
		}
	}
	if closeAt == -1 {
		t.Fatalf("CloseAll never ran: %v", events)
	}
	for _, e := range events[closeAt+1:] {
		if e == "sweep-start" {
			t.Errorf("a sweep started after CloseAll: %v", events)
		}
	}
	if events[closeAt-1] != "sweep-end" {
		t.Errorf("CloseAll did not follow the end of the sweep: %v", events)
	}
}

// TestIdleSweeper covers the sweeper on its own.
func TestIdleSweeper(t *testing.T) {
	t.Run("interval is half the idle timeout, at most a minute", func(t *testing.T) {
		if got := NewIdleSweeper(nil, 2*time.Second).interval; got != time.Second {
			t.Errorf("interval for 2s = %v, want 1s", got)
		}
		if got := NewIdleSweeper(nil, 15*time.Minute).interval; got != time.Minute {
			t.Errorf("interval for 15m = %v, want 1m", got)
		}
	})

	t.Run("sweeps repeatedly until stopped", func(t *testing.T) {
		mgr := newSweepRecorder()
		mgr.cleaned = 1
		sweeper := newIdleSweeper(mgr, time.Minute, 5*time.Millisecond)
		sweeper.Start()
		deadline := time.Now().Add(5 * time.Second)
		for {
			mgr.mu.Lock()
			n := mgr.sweeps
			mgr.mu.Unlock()
			if n >= 3 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("only %d sweeps ran", n)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := sweeper.Stop(context.Background()); err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
		mgr.mu.Lock()
		after := mgr.sweeps
		mgr.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		if mgr.sweeps != after {
			t.Errorf("sweeps ran after Stop: %d then %d", after, mgr.sweeps)
		}
	})

	t.Run("stop without start, and start after stop, do nothing", func(t *testing.T) {
		mgr := newSweepRecorder()
		sweeper := newIdleSweeper(mgr, time.Minute, 5*time.Millisecond)
		if err := sweeper.Stop(context.Background()); err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
		if err := sweeper.Stop(context.Background()); err != nil {
			t.Fatalf("second Stop() error = %v", err)
		}
		sweeper.Start()
		time.Sleep(50 * time.Millisecond)
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		if mgr.sweeps != 0 {
			t.Errorf("%d sweeps ran after Stop", mgr.sweeps)
		}
	})

	t.Run("shutdown without a sweeper still closes sessions", func(t *testing.T) {
		mgr := newSweepRecorder()
		coord := NewCoordinator(DefaultConfig(), nil, mgr, newMockBrowserPool(), nil)
		if err := coord.Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown() error = %v", err)
		}
		if events := mgr.snapshot(); len(events) != 1 || events[0] != "closeall" {
			t.Errorf("events = %v, want [closeall]", events)
		}
	})
}
