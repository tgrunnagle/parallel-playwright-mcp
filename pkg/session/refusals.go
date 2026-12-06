package session

import (
	"context"
	"errors"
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

// refusalWindow is how long a refusal stays in a session's record. A request
// that fails later than this after the proxy refused its target is not read
// as refused.
const refusalWindow = 5 * time.Second

// reportWindow is how long repeats of a target's refusal, or of its failed
// connection, add nothing to the session's network log and debug log after
// the one that did. Firefox retries a refused plain request 10 times, and a
// page can loop.
const reportWindow = 10 * time.Second

// refusedCommitWait bounds each wait of awaitRefusedNavigation for the commit
// that ends a refused navigation. The commit comes tens of milliseconds after
// the failure; the bound matters only when it never comes.
const refusedCommitWait = 2 * time.Second

// targetRefusal is one entry of a refusal record.
type targetRefusal struct {
	reason egress.Reason
	// detail is the tool's reason for egress.ReasonConnect: "could not
	// connect to <host>:<port>: <cause>".
	detail string
	at     time.Time
}

// refusalRecord is a session's record of the targets (host:port) its egress
// listener refused or could not reach in the last refusalWindow, with the
// reason, and of the main-frame navigations that failed for one of them. The
// proxy writes a target's entry before it closes the browser's connection,
// so the entry is there when the browser reports the failed request. It also
// adds each refused target to the session's network log as a connection
// entry, at most once per reportWindow.
type refusalRecord struct {
	sessionID string
	now       func() time.Time
	// network is the session's network log, which gets the connection
	// entries; nil adds none.
	network *NetworkLogBuffer

	// commitsErrorPage says whether the session's engine commits a document
	// in the main frame after a navigation fails: Chromium its error page,
	// Firefox an error page at the failed URL. A navigation sent before that
	// commit is interrupted by it. WebKit commits nothing.
	commitsErrorPage bool
	// commitWait bounds each wait of awaitRefusedNavigation.
	commitWait time.Duration

	mu          sync.Mutex
	targets     map[string]targetRefusal
	navigations map[playwright.Page]targetRefusal
	// uncommitted holds, for each page whose main-frame navigation failed
	// for a refused or unreachable target, the mark that waits for the
	// commit ending it. Only kept when commitsErrorPage is set.
	uncommitted map[playwright.Page]*uncommittedNavigation
	// reported holds when each target's refusal, or failed connection, was
	// last logged, keyed by reportKey.
	reported map[string]time.Time
	// closed is set when the session closes; refusals after it are dropped.
	closed bool
}

// chromiumErrorPageURL is the URL of the error page Chromium commits after a
// failed navigation.
const chromiumErrorPageURL = "chrome-error://chromewebdata/"

// uncommittedNavigation is a page's mark of a failed main-frame navigation
// awaiting the commit that ends it.
type uncommittedNavigation struct {
	// failedURL is the URL of the request that failed. Firefox commits its
	// error page at it.
	failedURL string
	// done is closed when the mark is released.
	done chan struct{}
}

// endedBy reports whether the main frame committing url ends the failed
// navigation: Chromium's error page, or Firefox's at the failed URL. Any
// other commit, such as a same-document navigation of the page still shown,
// does not.
func (n *uncommittedNavigation) endedBy(url string) bool {
	return url == chromiumErrorPageURL || url == n.failedURL
}

// newRefusalRecord returns the empty record of session sessionID, which adds
// its connection entries to network. commitsErrorPage says whether the
// session's engine commits a document after a failed navigation.
func newRefusalRecord(sessionID string, network *NetworkLogBuffer, commitsErrorPage bool) *refusalRecord {
	return &refusalRecord{
		sessionID:        sessionID,
		now:              time.Now,
		network:          network,
		commitsErrorPage: commitsErrorPage,
		commitWait:       refusedCommitWait,
		targets:          make(map[string]targetRefusal),
		navigations:      make(map[playwright.Page]targetRefusal),
		uncommitted:      make(map[playwright.Page]*uncommittedNavigation),
		reported:         make(map[string]time.Time),
	}
}

// targetKey is the record's key for host and port.
func targetKey(host string, port int) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")), ".")
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// Refused implements egress.Recorder: it records that the session's listener
// refused, or could not make, a connection to host on port. The first time
// in reportWindow for the target it logs a debug line, and for a refusal,
// not a failed connection to an allowed target, it adds a connection entry
// to the session's network log: the target as host:port, method, status 0,
// blocked. Nothing is recorded once the session has closed.
func (r *refusalRecord) Refused(method, host string, port int, reason egress.Reason, err error) {
	if reason == egress.ReasonNone {
		return
	}
	var detail string
	if reason == egress.ReasonConnect && err != nil {
		detail = err.Error()
	}
	key := targetKey(host, port)
	if r.record(method, key, reason, detail) {
		// Logged after the lock is released, so a slow log sink never holds
		// up lookup on the driver's event loop.
		slog.Debug("egress proxy refused a connection", "host", host, "port", port, "reason", reason.String(), "sessionID", LogID(r.sessionID), "error", err)
	}
}

// record stores the refusal of the target key and, the first time in
// reportWindow for the target, adds its connection entry to the network log.
// It reports whether the refusal is to be logged: false once the session has
// closed or when the target was already reported in the window.
func (r *refusalRecord) record(method, key string, reason egress.Reason, detail string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	now := r.now()
	for k, old := range r.targets {
		if now.Sub(old.at) >= refusalWindow {
			delete(r.targets, k)
		}
	}
	r.targets[key] = targetRefusal{reason: reason, detail: detail, at: now}

	for k, at := range r.reported {
		if now.Sub(at) >= reportWindow {
			delete(r.reported, k)
		}
	}
	rk := reportKey(key, reason)
	if _, seen := r.reported[rk]; seen {
		return false
	}
	r.reported[rk] = now
	if reason != egress.ReasonConnect && r.network != nil {
		r.network.Add(NetworkLogEntry{
			Timestamp:    now,
			Method:       method,
			URL:          key,
			ResourceType: ResourceTypeConnection,
			Blocked:      true,
		})
	}
	return true
}

// reportKey is the reported map's key for a target: refusals and failed
// connections to an allowed target are collapsed apart.
func reportKey(target string, reason egress.Reason) string {
	if reason == egress.ReasonConnect {
		return "connect " + target
	}
	return "refused " + target
}

// close drops every refusal from now on, so nothing is added to the
// session's network log after the session closes. The proxy may still be
// handling a connection when the session's listener closes.
func (r *refusalRecord) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	for page := range r.uncommitted {
		r.releaseLocked(page)
	}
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
// takeRefusedNavigation and, on an engine that commits an error page, its
// page is marked as awaiting that commit until navigationCommitted. It
// reports whether the request is logged as blocked: refused, rather than a
// target the proxy could not reach. It reads only what the request carries,
// so it can run on the driver's event loop.
func (r *refusalRecord) requestFailed(request playwright.Request) bool {
	entry, ok := r.lookup(request.URL())
	if !ok {
		return false
	}
	if request.IsNavigationRequest() {
		if frame := request.Frame(); frame != nil && frame.ParentFrame() == nil {
			page := frame.Page()
			r.mu.Lock()
			r.navigations[page] = entry
			if r.commitsErrorPage && !r.closed {
				// A later failure before the commit keeps the mark and its
				// waits, and waits for its own error page, the one shown last.
				mark := r.uncommitted[page]
				if mark == nil {
					mark = &uncommittedNavigation{done: make(chan struct{})}
					r.uncommitted[page] = mark
				}
				mark.failedURL = request.URL()
			}
			r.mu.Unlock()
		}
	}
	return entry.reason != egress.ReasonConnect
}

// navigationCommitted records that page's main frame committed a navigation
// to url, and, when that commit is the error page ending a failed navigation
// awaiting its commit, releases the waits on it. It runs on the driver's
// event loop, after the requestfailed event of the navigation it ends.
func (r *refusalRecord) navigationCommitted(page playwright.Page, url string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if mark := r.uncommitted[page]; mark != nil && mark.endedBy(url) {
		r.releaseLocked(page)
	}
}

// releaseLocked drops page's mark of a failed navigation awaiting its
// commit, releasing the waits on it. The caller holds the lock.
func (r *refusalRecord) releaseLocked(page playwright.Page) {
	if mark, ok := r.uncommitted[page]; ok {
		close(mark.done)
		delete(r.uncommitted, page)
	}
}

// awaitRefusedNavigation waits until the browser has finished a main-frame
// navigation of page that failed for a refused or unreachable target: until
// the main frame commits the document that ends it, ctx ends, or commitWait
// passes, whichever is first. It returns at once when page has no such
// navigation awaiting its commit. At the bound the mark is dropped, so a
// commit that never comes delays one wait only.
func (r *refusalRecord) awaitRefusedNavigation(ctx context.Context, page playwright.Page) {
	r.mu.Lock()
	mark := r.uncommitted[page]
	r.mu.Unlock()
	if mark == nil {
		return
	}
	timer := time.NewTimer(r.commitWait)
	defer timer.Stop()
	select {
	case <-mark.done:
	case <-ctx.Done():
	case <-timer.C:
		r.mu.Lock()
		if r.uncommitted[page] == mark {
			r.releaseLocked(page)
		}
		r.mu.Unlock()
		slog.Debug("no commit ended the refused navigation in time", "sessionID", LogID(r.sessionID), "wait", r.commitWait)
	}
}

// takeRefusedNavigation reports why a main-frame navigation of page failed
// for a refused or unreachable target since the last call, egress.ReasonNone
// when none did, and forgets it. The string is the egress.ReasonConnect
// detail.
func (r *refusalRecord) takeRefusedNavigation(page playwright.Page) (egress.Reason, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.navigations[page]
	delete(r.navigations, page)
	if !ok {
		return egress.ReasonNone, ""
	}
	return entry.reason, entry.detail
}

// forgetPage drops page's recorded navigation, and its mark of one awaiting
// its commit, releasing the waits on it, when it leaves the session.
func (r *refusalRecord) forgetPage(page playwright.Page) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.navigations, page)
	r.releaseLocked(page)
}
