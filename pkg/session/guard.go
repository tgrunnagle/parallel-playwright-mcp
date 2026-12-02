package session

import (
	"context"
	"log/slog"
	"net"
	"net/url"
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
	// because its lookup failed; the request is refused then too.
	RefusesHost(ctx context.Context, host string, port int) (bool, error)
}

// hostDecisionTTL is how long a session remembers whether a host is refused,
// so a page's requests to one host pay for one lookup.
const hostDecisionTTL = 60 * time.Second

// hostCheckTimeout bounds judging one host, its lookup included. A request
// whose host takes longer is refused.
const hostCheckTimeout = 2 * time.Second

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

	mu        sync.Mutex
	decisions map[string]hostDecision
	refused   map[playwright.Page]struct{}
}

// hostDecision is a cached RefusesHost result.
type hostDecision struct {
	refused bool
	expires time.Time
}

// newHostGuard returns a guard applying policy to the session sessionID.
func newHostGuard(policy HostPolicy, sessionID string) *hostGuard {
	return &hostGuard{
		policy:    policy,
		sessionID: sessionID,
		now:       time.Now,
		decisions: make(map[string]hostDecision),
		refused:   make(map[playwright.Page]struct{}),
	}
}

// refuses reports whether a request for rawURL must be aborted, and its host.
// Only http and https requests are judged; data:, blob:, and the like make no
// network request. A URL the browser reports that cannot be parsed is refused.
func (g *hostGuard) refuses(rawURL string) (bool, string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return true, ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false, ""
	}
	host := u.Hostname()
	port := defaultPort(u)
	key := net.JoinHostPort(host, strconv.Itoa(port))

	g.mu.Lock()
	d, ok := g.decisions[key]
	g.mu.Unlock()
	if ok && g.now().Before(d.expires) {
		return d.refused, host
	}

	ctx, cancel := context.WithTimeout(context.Background(), hostCheckTimeout)
	defer cancel()
	refused, err := g.policy.RefusesHost(ctx, host, port)
	if err != nil {
		// Not cached, so the next request tries the lookup again.
		slog.Debug("could not judge a page request's host; refusing it", "host", host, "sessionID", LogID(g.sessionID), "error", err)
		return true, host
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
	g.decisions[key] = hostDecision{refused: refused, expires: now.Add(hostDecisionTTL)}
	return refused, host
}

// noteRefused records a refused request that was its page's main-frame
// navigation.
func (g *hostGuard) noteRefused(request playwright.Request) {
	if !request.IsNavigationRequest() {
		return
	}
	frame := request.Frame()
	if frame == nil || frame.ParentFrame() != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused[frame.Page()] = struct{}{}
}

// takeRefusedNavigation reports whether a main-frame navigation of page was
// refused since the last call, and forgets it.
func (g *hostGuard) takeRefusedNavigation(page playwright.Page) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.refused[page]
	delete(g.refused, page)
	return ok
}

// defaultPort returns u's port, or the default port of its scheme.
func defaultPort(u *url.URL) int {
	if p := u.Port(); p != "" {
		if port, err := strconv.Atoi(p); err == nil {
			return port
		}
		return -1
	}
	if u.Scheme == "https" {
		return 443
	}
	return 80
}
