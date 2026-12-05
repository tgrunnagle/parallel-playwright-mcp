package session

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
)

// IsHostNotFound reports whether err is a lookup's answer that the name does
// not exist.
func IsHostNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// Refusal is whether, and why, the egress proxy refused, or could not make,
// the connection a session's request needed.
type Refusal int

const (
	// NotRefused means the request was not refused.
	NotRefused Refusal = iota
	// RefusedPrivate means the request's target is a private network
	// address.
	RefusedPrivate
	// RefusedUnchecked means the request's host could not be judged: its
	// lookup failed, timed out, or found no such name.
	RefusedUnchecked
	// RefusedUpstream means the environment would send the request through
	// an upstream proxy, which tools.allowUpstreamProxy does not allow.
	RefusedUpstream
	// RefusedConnect means the target was allowed but the proxy could not
	// connect to it.
	RefusedConnect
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
	case RefusedUpstream:
		return "RefusedUpstream"
	case RefusedConnect:
		return "RefusedConnect"
	}
	return fmt.Sprintf("Refusal(%d)", int(r))
}

// refusalOf maps the proxy's reason to a Refusal.
func refusalOf(reason egress.Reason) Refusal {
	switch reason {
	case egress.ReasonPrivate:
		return RefusedPrivate
	case egress.ReasonUnresolved:
		return RefusedUnchecked
	case egress.ReasonUpstream:
		return RefusedUpstream
	case egress.ReasonConnect:
		return RefusedConnect
	}
	return NotRefused
}

// refusalWindow is how long a refusal stays in a session's record. A request
// that fails later than this after the proxy refused its target is not read
// as refused.
const refusalWindow = 5 * time.Second

// targetRefusal is one entry of a refusal record.
type targetRefusal struct {
	refusal Refusal
	// detail is the tool's reason for a RefusedConnect: "could not connect
	// to <host>:<port>: <cause>".
	detail string
	at     time.Time
}

// refusalRecord is a session's record of the targets (host:port) its egress
// listener refused or could not reach in the last refusalWindow, with the
// reason, and of the main-frame navigations that failed for one of them. The
// proxy writes a target's entry before it closes the browser's connection,
// so the entry is there when the browser reports the failed request.
type refusalRecord struct {
	sessionID string
	now       func() time.Time

	mu          sync.Mutex
	targets     map[string]targetRefusal
	navigations map[playwright.Page]targetRefusal
}

// newRefusalRecord returns the empty record of session sessionID.
func newRefusalRecord(sessionID string) *refusalRecord {
	return &refusalRecord{
		sessionID:   sessionID,
		now:         time.Now,
		targets:     make(map[string]targetRefusal),
		navigations: make(map[playwright.Page]targetRefusal),
	}
}

// targetKey is the record's key for host and port.
func targetKey(host string, port int) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")), ".")
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// Refused implements egress.Recorder: it records that the session's listener
// refused, or could not make, a connection to host on port.
func (r *refusalRecord) Refused(host string, port int, reason egress.Reason, err error) {
	refusal := refusalOf(reason)
	if refusal == NotRefused {
		return
	}
	slog.Debug("egress proxy refused a connection", "host", host, "port", port, "reason", reason.String(), "sessionID", LogID(r.sessionID), "error", err)
	var detail string
	if refusal == RefusedConnect && err != nil {
		detail = err.Error()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for key, old := range r.targets {
		if now.Sub(old.at) >= refusalWindow {
			delete(r.targets, key)
		}
	}
	r.targets[targetKey(host, port)] = targetRefusal{refusal: refusal, detail: detail, at: now}
}

// lookup returns the entry for rawURL's host and port, when one was recorded
// in the last refusalWindow. Only http and https URLs have one.
func (r *refusalRecord) lookup(rawURL string) (targetRefusal, bool) {
	u, err := ParseURLHost(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return targetRefusal{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.targets[targetKey(u.Hostname(), URLPort(u))]
	if !ok || r.now().Sub(entry.at) >= refusalWindow {
		return targetRefusal{}, false
	}
	return entry, true
}

// requestFailed reads the record for a request the browser reports failed.
// When its target was refused or unreachable and it was its page's
// main-frame navigation, the navigation is recorded for
// takeRefusedNavigation. It reports whether the request is logged as
// blocked: refused, rather than a target the proxy could not reach. It reads
// only what the request carries, so it can run on the driver's event loop.
func (r *refusalRecord) requestFailed(request playwright.Request) bool {
	entry, ok := r.lookup(request.URL())
	if !ok {
		return false
	}
	if request.IsNavigationRequest() {
		if frame := request.Frame(); frame != nil && frame.ParentFrame() == nil {
			r.mu.Lock()
			r.navigations[frame.Page()] = entry
			r.mu.Unlock()
		}
	}
	return entry.refusal != RefusedConnect
}

// takeRefusedNavigation reports why a main-frame navigation of page failed
// for a refused or unreachable target since the last call, NotRefused when
// none did, and forgets it. The string is the RefusedConnect detail.
func (r *refusalRecord) takeRefusedNavigation(page playwright.Page) (Refusal, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.navigations[page]
	delete(r.navigations, page)
	if !ok {
		return NotRefused, ""
	}
	return entry.refusal, entry.detail
}

// forgetPage drops page's recorded navigation, when it leaves the session.
func (r *refusalRecord) forgetPage(page playwright.Page) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.navigations, page)
}
