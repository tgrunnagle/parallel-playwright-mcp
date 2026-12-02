package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// HostPolicy decides which hosts the pages of a session may request. The
// tools package's URLPolicy implements it from the tools.allowPrivateNetwork
// setting.
type HostPolicy interface {
	// RefusesHost reports whether a request to host on port must be
	// refused. An error means the host could not be judged, for example
	// because its lookup failed; the request is refused then too, except
	// that a name that does not exist (a *net.DNSError with IsNotFound) is
	// let through when the session's browser is not proxied, since the
	// browser cannot resolve it either.
	RefusesHost(ctx context.Context, host string, port int) (bool, error)
}

// IsHostNotFound reports whether err is a lookup's answer that the name does
// not exist.
func IsHostNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// hostDecisionTTL is how long a session remembers whether a host is refused,
// so a page's requests to one host pay for one lookup.
const hostDecisionTTL = 60 * time.Second

// hostCheckTimeout bounds judging one host, its lookup included. A request
// whose host takes longer is refused.
const hostCheckTimeout = 2 * time.Second

// Refusal is whether, and why, a session's host guard refused a request.
type Refusal int

const (
	// NotRefused means the request was not refused.
	NotRefused Refusal = iota
	// RefusedPrivate means the request's host is a private network address.
	RefusedPrivate
	// RefusedUnchecked means the request's host could not be judged, as when
	// its lookup failed or timed out, or its URL could not be read.
	RefusedUnchecked
)

// String returns the constant's name.
func (r Refusal) String() string {
	switch r {
	case NotRefused:
		return "NotRefused"
	case RefusedPrivate:
		return "RefusedPrivate"
	case RefusedUnchecked:
		return "RefusedUnchecked"
	}
	return fmt.Sprintf("Refusal(%d)", int(r))
}

// hostDecisionPruneSize is the cache size past which expired decisions are
// dropped when a new one is stored.
const hostDecisionPruneSize = 256

// hostGuard applies a HostPolicy to the requests of one session's pages. It
// caches each decision for hostDecisionTTL and remembers which pages had a
// main-frame navigation refused, so a tool can tell that refusal from other
// navigation failures.
type hostGuard struct {
	policy    HostPolicy
	sessionID string
	now       func() time.Time
	timeout   time.Duration
	// refuseNotFound refuses a name the server's resolver does not find,
	// because the session's browser sends its requests through a proxy whose
	// resolver may find it.
	refuseNotFound bool

	mu        sync.Mutex
	decisions map[string]hostDecision
	refused   map[playwright.Page]Refusal
}

// hostDecision is a cached RefusesHost result.
type hostDecision struct {
	refusal Refusal
	expires time.Time
}

// newHostGuard returns a guard applying policy to the session sessionID.
// refuseNotFound is set for a session whose browser is proxied.
func newHostGuard(policy HostPolicy, sessionID string, refuseNotFound bool) *hostGuard {
	return &hostGuard{
		policy:         policy,
		refuseNotFound: refuseNotFound,
		sessionID:      sessionID,
		now:            time.Now,
		timeout:        hostCheckTimeout,
		decisions:      make(map[string]hostDecision),
		refused:        make(map[playwright.Page]Refusal),
	}
}

// refuses reports whether, and why, a request for rawURL must be aborted, and
// its host. Only http and https requests are judged; data:, blob:, and the
// like make no network request. A URL whose host cannot be read is refused as
// unchecked.
func (g *hostGuard) refuses(rawURL string) (Refusal, string) {
	u, err := ParseURLHost(rawURL)
	if err != nil {
		return RefusedUnchecked, ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return NotRefused, ""
	}
	host := u.Hostname()
	port := URLPort(u)
	key := net.JoinHostPort(host, strconv.Itoa(port))

	g.mu.Lock()
	d, ok := g.decisions[key]
	g.mu.Unlock()
	if ok && g.now().Before(d.expires) {
		return d.refusal, host
	}

	ctx, cancel := context.WithTimeout(context.Background(), g.timeout)
	defer cancel()
	refused, err := g.policy.RefusesHost(ctx, host, port)
	if IsHostNotFound(err) && !g.refuseNotFound {
		// The browser resolves the name the same way and fails it.
		refused, err = false, nil
	}
	if err != nil {
		// Not cached, so the next request tries the lookup again.
		slog.Debug("could not judge a page request's host", "host", host, "sessionID", LogID(g.sessionID), "error", err)
		return RefusedUnchecked, host
	}
	refusal := NotRefused
	if refused {
		refusal = RefusedPrivate
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if len(g.decisions) >= hostDecisionPruneSize {
		for k, old := range g.decisions {
			if !now.Before(old.expires) {
				delete(g.decisions, k)
			}
		}
	}
	g.decisions[key] = hostDecision{refusal: refusal, expires: now.Add(hostDecisionTTL)}
	return refusal, host
}

// noteRefused records a request refused for refusal, when it was its page's
// main-frame navigation.
func (g *hostGuard) noteRefused(request playwright.Request, refusal Refusal) {
	if !request.IsNavigationRequest() {
		return
	}
	frame := request.Frame()
	if frame == nil || frame.ParentFrame() != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused[frame.Page()] = refusal
}

// takeRefusedNavigation reports why a main-frame navigation of page was
// refused since the last call, NotRefused when none was, and forgets it.
func (g *hostGuard) takeRefusedNavigation(page playwright.Page) Refusal {
	g.mu.Lock()
	defer g.mu.Unlock()
	refusal, ok := g.refused[page]
	delete(g.refused, page)
	if !ok {
		return NotRefused
	}
	return refusal
}
