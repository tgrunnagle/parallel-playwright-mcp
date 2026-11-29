package shutdown

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// maxSweepInterval caps the time between idle sweeps.
const maxSweepInterval = time.Minute

// IdleCleaner closes sessions idle for longer than a timeout. The session
// manager implements it.
type IdleCleaner interface {
	Cleanup(ctx context.Context, idleTimeout time.Duration) (int, error)
}

// IdleSweeper periodically closes browser sessions that have been idle for
// longer than the idle timeout. It is a component of the shutdown Coordinator,
// which stops it before closing all sessions.
type IdleSweeper struct {
	cleaner     IdleCleaner
	idleTimeout time.Duration
	interval    time.Duration

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewIdleSweeper returns a sweeper that runs cleaner.Cleanup every
// min(idleTimeout/2, 1m). It does nothing until Start is called.
func NewIdleSweeper(cleaner IdleCleaner, idleTimeout time.Duration) *IdleSweeper {
	return newIdleSweeper(cleaner, idleTimeout, min(idleTimeout/2, maxSweepInterval))
}

func newIdleSweeper(cleaner IdleCleaner, idleTimeout, interval time.Duration) *IdleSweeper {
	return &IdleSweeper{
		cleaner:     cleaner,
		idleTimeout: idleTimeout,
		interval:    interval,
		done:        make(chan struct{}),
	}
}

// Start launches the sweep loop. Calling it more than once, or after Stop,
// does nothing.
func (s *IdleSweeper) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped || s.idleTimeout <= 0 || s.interval <= 0 {
		return
	}
	s.started = true

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go s.run(ctx)
	slog.Debug("idle sweeper started", "idleTimeout", s.idleTimeout, "interval", s.interval)
}

func (s *IdleSweeper) run(ctx context.Context) {
	defer close(s.done)

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		// A tick and a stop can be ready together; never start a sweep after Stop.
		if ctx.Err() != nil {
			return
		}
		s.sweep(ctx)
	}
}

// sweep runs one cleanup pass and logs it when it closed sessions.
func (s *IdleSweeper) sweep(ctx context.Context) {
	closed, err := s.cleaner.Cleanup(ctx, s.idleTimeout)
	if err != nil && ctx.Err() == nil {
		slog.Error("idle session sweep failed", "error", err, "closed", closed)
	}
	if closed > 0 {
		slog.Info("closed idle browser sessions", "count", closed, "idleTimeout", s.idleTimeout)
	}
}

// Stop ends the sweep loop and waits for a sweep in progress to return, or
// for ctx to expire. A sweep in progress sees its context cancelled and stops
// between sessions. No sweep starts after Stop returns.
func (s *IdleSweeper) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	cancel := s.cancel
	s.mu.Unlock()

	if cancel == nil {
		// Never started.
		return nil
	}
	cancel()
	select {
	case <-s.done:
		slog.Debug("idle sweeper stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
