package tools

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
)

// limitTier names the tier of a principalLimiter that refused a caller.
type limitTier int

const (
	// tierNone means the caller was not refused.
	tierNone limitTier = iota
	// tierShare means the caller's principal held its whole share.
	tierShare
	// tierTotal means the server-wide limit was held.
	tierTotal
)

// principalLimiter bounds how many places of one resource are held at once:
// server-wide, and by each principal (its share). A tier of zero or less is no
// limit, and a nil *principalLimiter is no limit at all. A request with no
// principal counts as the zero principal, which with auth off is every request.
//
// A caller takes its principal's share first, then the server-wide place; one
// that does not get the second gives the first back, so a caller waiting on
// its own share holds no server-wide place. A principal's entry is removed
// when its count returns to zero, so the map holds only principals with
// places in use.
type principalLimiter struct {
	total int
	share int

	mu     sync.Mutex
	held   int
	shares map[auth.Principal]int
	// freed is closed, and replaced, each time a place is given back, so
	// waiters check again.
	freed chan struct{}
}

// newPrincipalLimiter returns a limiter with total places server-wide and
// share places per principal, or nil when neither tier is a limit.
func newPrincipalLimiter(total, share int) *principalLimiter {
	if total <= 0 && share <= 0 {
		return nil
	}
	return &principalLimiter{
		total:  total,
		share:  share,
		shares: make(map[auth.Principal]int),
		freed:  make(chan struct{}),
	}
}

// principalOf returns the principal in ctx, or the zero principal when the
// request has none.
func principalOf(ctx context.Context) auth.Principal {
	p, _ := auth.PrincipalFromContext(ctx)
	return p
}

// tryAcquire takes a place for p at once. It returns the function that gives
// the place back, or the tier that refused it. The release function may be
// called more than once.
func (l *principalLimiter) tryAcquire(p auth.Principal) (func(), limitTier) {
	if l == nil {
		return func() {}, tierNone
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if tier := l.takeLocked(p); tier != tierNone {
		return nil, tier
	}
	return l.releaseFunc(p), tierNone
}

// acquire waits for a place for p. It returns the function that gives the
// place back, or, when ctx ends first, ctx's error and the tier the caller was
// last waiting on. A caller waiting holds no place. The release function may
// be called more than once.
func (l *principalLimiter) acquire(ctx context.Context, p auth.Principal) (func(), limitTier, error) {
	if l == nil {
		return func() {}, tierNone, nil
	}
	for {
		l.mu.Lock()
		tier := l.takeLocked(p)
		freed := l.freed
		l.mu.Unlock()
		if tier == tierNone {
			return l.releaseFunc(p), tierNone, nil
		}
		select {
		case <-freed:
		case <-ctx.Done():
			return nil, tier, ctx.Err()
		}
	}
}

// takeLocked takes p's share and then a server-wide place, giving the share
// back when the server-wide place is not free. l.mu must be held.
func (l *principalLimiter) takeLocked(p auth.Principal) limitTier {
	if l.share > 0 {
		if l.shares[p] >= l.share {
			return tierShare
		}
		l.shares[p]++
	}
	if l.total > 0 && l.held >= l.total {
		l.giveShareLocked(p)
		return tierTotal
	}
	l.held++
	return tierNone
}

// giveShareLocked gives back one of p's share, removing p's entry at zero.
// l.mu must be held.
func (l *principalLimiter) giveShareLocked(p auth.Principal) {
	if l.share <= 0 {
		return
	}
	if n := l.shares[p] - 1; n > 0 {
		l.shares[p] = n
	} else {
		delete(l.shares, p)
	}
}

// releaseFunc returns the function that gives back the place p took; calls
// after the first do nothing.
func (l *principalLimiter) releaseFunc(p auth.Principal) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.held--
			l.giveShareLocked(p)
			close(l.freed)
			l.freed = make(chan struct{})
		})
	}
}

// counts returns the server-wide count, p's count, and the number of
// principals with an entry.
func (l *principalLimiter) counts(p auth.Principal) (total, principal, entries int) {
	if l == nil {
		return 0, 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held, l.shares[p], len(l.shares)
}

// limitWarnInterval is the least time between two warnings for one limit.
const limitWarnInterval = 10 * time.Second

// limitWarner logs refusals by a limit. Every refusal is one debug line, and
// each limit has at most one warning per limitWarnInterval, carrying the
// limit, its value, how many refusals it made since its last warning, and,
// when the latest refused caller has a principal, that principal's issuer and
// subject. attrs are added to both lines, so a limit that belongs to one tool
// can name it. A nil logger logs to slog.Default; a nil now uses time.Now.
type limitWarner struct {
	logger *slog.Logger
	now    func() time.Time
	attrs  []any

	mu     sync.Mutex
	limits map[string]*limitWarnState
}

// limitWarnState is one limit's warning state.
type limitWarnState struct {
	warned  bool
	last    time.Time
	refused int
}

// refused logs one refusal by limit, whose setting is value. debugMsg is the
// debug line's message and attrs its attributes after w.attrs; warnMsg is the
// warning's, which carries w.attrs only.
func (w *limitWarner) refused(ctx context.Context, limit string, value int, debugMsg, warnMsg string, attrs ...any) {
	logger := w.logger
	if logger == nil {
		logger = slog.Default()
	}
	now := time.Now
	if w.now != nil {
		now = w.now
	}
	debugAttrs := append(append(append([]any{}, w.attrs...), attrs...), "limit", limit, "value", value)
	logger.Debug(debugMsg, debugAttrs...)

	w.mu.Lock()
	if w.limits == nil {
		w.limits = make(map[string]*limitWarnState)
	}
	st := w.limits[limit]
	if st == nil {
		st = &limitWarnState{}
		w.limits[limit] = st
	}
	st.refused++
	t := now()
	if st.warned && t.Sub(st.last) < limitWarnInterval {
		w.mu.Unlock()
		return
	}
	refused := st.refused
	st.warned, st.last, st.refused = true, t, 0
	w.mu.Unlock()

	warnAttrs := append(append([]any{}, w.attrs...), "limit", limit, "value", value, "refused", refused)
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		warnAttrs = append(warnAttrs, "ownerIssuer", p.Issuer, "ownerSubject", p.Subject)
	}
	logger.Warn(warnMsg, warnAttrs...)
}
