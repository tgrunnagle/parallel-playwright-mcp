// Package session manages isolated browser sessions, each reached by its
// session handle: the ID CreateSession returns.
package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
)

// closeTimeout is how long a close path waits for one session's pages and
// browser context to close. A close still running then finishes in the
// background, so the pool's statistics stay accurate, and the caller moves on.
//
// The session's slot is released before its close starts, so a close stalled
// past closeTimeout no longer counts against MaxTotal. That is deliberate:
// holding the slot until a close that may never finish would shrink capacity
// for good.
const closeTimeout = 10 * time.Second

// Error definitions for session operations.
var (
	// ErrSessionNotFound indicates the browser session ID does not exist.
	ErrSessionNotFound = errors.New("session not found")
	// ErrSessionLimit indicates a session limit is reached. The error returned by
	// CreateSession is a *LimitError naming the limit; errors.Is matches it.
	ErrSessionLimit = errors.New("session limit reached")
	// ErrNoPrincipal indicates ownership is enforced but the request carries
	// no principal. CreateSession refuses it rather than create an unowned
	// session.
	ErrNoPrincipal = errors.New("no authenticated principal in the request")
	// ErrCloseTimeout indicates a session's browser cleanup did not finish
	// in time: it ran past closeTimeout, or the caller's context ended
	// first. The session is already removed and its slot released; the
	// cleanup finishes in the background.
	ErrCloseTimeout = errors.New("session close did not finish in time")
)

// Names of the session limits, as the configuration spells them.
const (
	LimitMaxTotal        = "maxTotal"
	LimitMaxPerPrincipal = "maxPerPrincipal"
)

// LimitError reports which session limit CreateSession hit and its value.
type LimitError struct {
	// Limit is LimitMaxTotal or LimitMaxPerPrincipal.
	Limit string
	// Value is the configured value of the limit.
	Value int
	// Finishing is how many of the slots the limit counts are held by
	// session creations that timed out and are still finishing.
	Finishing int
}

// Error implements error.
func (e *LimitError) Error() string {
	msg := fmt.Sprintf("%s: %s is %d", ErrSessionLimit, e.Limit, e.Value)
	if note := e.FinishingNote(); note != "" {
		msg += "; " + note
	}
	return msg
}

// FinishingNote returns the sentence a limit error ends with while
// abandoned creations hold some of the limit's slots, or "" when none do.
func (e *LimitError) FinishingNote() string {
	if e.Finishing == 0 {
		return ""
	}
	return fmt.Sprintf("%d of them are session creations that timed out and are still finishing; retry shortly.", e.Finishing)
}

// Is reports whether target is ErrSessionLimit.
func (e *LimitError) Is(target error) bool {
	return target == ErrSessionLimit
}

// ManagerOptions configures session ownership and the session limits. A zero
// limit means unlimited.
type ManagerOptions struct {
	// MaxTotal caps the sessions the server holds at once, the temporary
	// sessions tools open for a single call included.
	MaxTotal int
	// EnforceOwnership makes a session usable only by the principal that
	// created it. It is set when auth is enabled. A caller whose context
	// carries no principal can then neither create nor find a session.
	EnforceOwnership bool
	// MaxPerPrincipal caps the sessions one principal holds at once,
	// temporary sessions included. It applies only with EnforceOwnership.
	MaxPerPrincipal int
	// Egress, when set, is the filtering proxy every session's browser
	// context connects through. Each session gets its own listener, opened
	// before its context and closed when the session closes, its creation
	// fails, or its engine is lost. Nil, as when private network addresses
	// are allowed, lets browsers connect by themselves.
	Egress EgressProxy
}

// EgressProxy opens a session's listener on the egress proxy. *egress.Proxy
// implements it.
type EgressProxy interface {
	// Listen opens a listener on 127.0.0.1 whose refusals are told to rec.
	Listen(rec egress.Recorder) (*egress.Listener, error)
}

// SessionOptions configures a new browser session.
type SessionOptions struct {
	// BrowserType specifies the browser engine to use.
	BrowserType browser.BrowserType
	// Headless is reserved for future use. In Playwright, headless mode is a
	// browser-level setting configured via pool options, not per-context.
	// This field is currently ignored.
	Headless bool
	// Viewport sets the browser viewport size. If nil, uses browser default.
	Viewport *browser.Viewport
	// UserAgent overrides the default user agent string.
	UserAgent string
	// Locale sets the browser locale (e.g., "en-US").
	Locale string
	// TimezoneID sets the browser timezone (e.g., "America/New_York").
	TimezoneID string
	// ExtraHeaders adds HTTP headers to all requests.
	ExtraHeaders map[string]string
	// StorageStatePath loads cookies, local storage, and IndexedDB from a saved
	// Playwright storage state file into the new context. Empty starts a clean
	// context.
	StorageStatePath string
	// BlockResources lists resource types (see BlockableResourceTypes) whose
	// requests the session aborts. Empty blocks nothing and adds no route.
	BlockResources []string
	// Timeout sets the default timeout for operations in this session.
	Timeout time.Duration
	// Temporary marks a session a single tool call opens and closes, such as
	// navigate_and_extract_text's. It counts toward the limits like any
	// session but is never listed.
	Temporary bool
}

// SessionInfo describes a browser session for session_list.
type SessionInfo struct {
	// ID is the session handle.
	ID string
	// BrowserType is the browser engine.
	BrowserType browser.BrowserType
	// URL is the active page's URL.
	URL string
	// Title is the active page's title.
	Title string
	// CreatedAt is when the session was created.
	CreatedAt time.Time
	// LastAccess is when a tool last used the session.
	LastAccess time.Time
}

// BrowserSessionManager manages isolated browser sessions. A session's ID is
// its handle. MCP 2026-07-28 has no protocol-level session to key on, so no MCP
// session owns a browser session.
//
// With auth off, the handle, an unguessable random UUID, is the only
// authority: any request that presents it can use or close the session. With
// ManagerOptions.EnforceOwnership (auth on), a session belongs to the principal
// (iss, sub) whose request created it, and a handle presented by any other
// caller reads exactly as an unknown handle does.
type BrowserSessionManager interface {
	// CreateSession creates a new browser session and returns it; its ID is
	// the session handle and its owner is ctx's principal. Over a session
	// limit it returns a *LimitError matching ErrSessionLimit. With ownership
	// enforced and no principal in ctx it returns ErrNoPrincipal.
	CreateSession(ctx context.Context, opts SessionOptions) (*BrowserSession, error)

	// GetSession retrieves a browser session by its handle.
	// Returns the session and true if found and visible to ctx's principal,
	// or nil and false otherwise.
	GetSession(ctx context.Context, browserSessionID string) (*BrowserSession, bool)

	// CloseSession terminates a browser session by its handle.
	// Returns ErrSessionNotFound if no session with that ID is visible to
	// ctx's principal.
	CloseSession(ctx context.Context, browserSessionID string) error

	// ListSessions returns the sessions ctx's principal owns, oldest first,
	// temporary sessions left out, without touching their LastAccess. With
	// ownership not enforced it returns nothing: with no owner to scope the
	// list to, it would hand out every handle.
	ListSessions(ctx context.Context) []*SessionInfo

	// CloseAll closes all browser sessions.
	// This should be called during server shutdown to ensure all sessions are closed.
	CloseAll(ctx context.Context) error

	// Cleanup removes expired/orphaned sessions that exceed the idle timeout.
	// Returns the number of sessions cleaned up.
	Cleanup(ctx context.Context, idleTimeout time.Duration) (int, error)
}

// manager is the concrete implementation of BrowserSessionManager.
type manager struct {
	// pool provides browser context creation capabilities.
	pool browser.BrowserPool
	// opts holds the session limits.
	opts ManagerOptions
	// sessions maps browser session ID to BrowserSession.
	sessions map[string]*BrowserSession
	// total counts the sessions held plus the slots reserved by creates in
	// flight, abandoned ones included.
	total int
	// perPrincipal counts the same per owner, with ownership enforced. An
	// owner with no sessions has no entry.
	perPrincipal map[auth.Principal]int
	// finishing counts the slots held by abandoned creations still finishing
	// in the background, and finishingPer the same per owner, with ownership
	// enforced. They are part of total and perPrincipal.
	finishing    int
	finishingPer map[auth.Principal]int
	// closeWait bounds how long a close path waits for one session to close.
	closeWait time.Duration
	// titleWait bounds how long ListSessions waits for one page's title.
	titleWait time.Duration
	// afterCleanupScan, when set, runs between Cleanup's scan and its closes.
	// Tests use it to touch a session in that window.
	afterCleanupScan func()
	// mu protects sessions, total, perPrincipal, finishing, and
	// finishingPer.
	mu sync.RWMutex
}

// NewManager creates a new browser session manager with no session limits.
// The pool parameter provides browser context creation capabilities.
func NewManager(pool browser.BrowserPool) BrowserSessionManager {
	return NewManagerWithOptions(pool, ManagerOptions{})
}

// NewManagerWithOptions creates a new browser session manager that enforces
// the given session limits. It registers with pool to drop the sessions an
// engine takes with it when its browser disconnects.
func NewManagerWithOptions(pool browser.BrowserPool, opts ManagerOptions) BrowserSessionManager {
	m := &manager{
		pool:         pool,
		opts:         opts,
		closeWait:    closeTimeout,
		titleWait:    listTitleWait,
		sessions:     make(map[string]*BrowserSession),
		perPrincipal: make(map[auth.Principal]int),
		finishingPer: make(map[auth.Principal]int),
	}
	if pool != nil {
		pool.SetContextsLostHandler(m.dropLostContexts)
	}
	return m
}

// dropLostContexts removes the sessions whose browser context is in lost,
// which a lost engine took with it, and releases their slots. Their pages and
// contexts went with the engine, so nothing is closed. It returns the contexts
// it dropped a session for. Sessions are matched by context, never by browser
// type.
func (m *manager) dropLostContexts(browserType browser.BrowserType, lost []playwright.BrowserContext) []playwright.BrowserContext {
	gone := make(map[playwright.BrowserContext]struct{}, len(lost))
	for _, c := range lost {
		gone[c] = struct{}{}
	}

	m.mu.Lock()
	var dropped []*BrowserSession
	for _, session := range m.sessions {
		if _, ok := gone[session.Context]; ok {
			dropped = append(dropped, session)
		}
	}
	for _, session := range dropped {
		m.removeLocked(session)
	}
	m.mu.Unlock()

	contexts := make([]playwright.BrowserContext, 0, len(dropped))
	for _, session := range dropped {
		slog.Info("session dropped: its browser engine was lost", "sessionID", LogID(session.ID), "browserType", browserType)
		contexts = append(contexts, session.Context)
	}
	return contexts
}

// reserve takes a slot for a session owner is about to create, or returns a
// *LimitError when a limit is reached. With ownership enforced it takes the
// owner's per-principal slot along with the total slot, under one lock.
func (m *manager) reserve(owner auth.Principal) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.opts.EnforceOwnership && m.opts.MaxPerPrincipal > 0 && m.perPrincipal[owner] >= m.opts.MaxPerPrincipal {
		return &LimitError{Limit: LimitMaxPerPrincipal, Value: m.opts.MaxPerPrincipal, Finishing: m.finishingPer[owner]}
	}
	if m.opts.MaxTotal > 0 && m.total >= m.opts.MaxTotal {
		return &LimitError{Limit: LimitMaxTotal, Value: m.opts.MaxTotal, Finishing: m.finishing}
	}
	m.total++
	if m.opts.EnforceOwnership {
		m.perPrincipal[owner]++
	}
	return nil
}

// releaseLocked gives back the slots taken by reserve for owner, or held by
// owner's session that has been removed from the map. Caller must hold the
// write lock.
func (m *manager) releaseLocked(owner auth.Principal) {
	m.total--
	if !m.opts.EnforceOwnership {
		return
	}
	if m.perPrincipal[owner] <= 1 {
		delete(m.perPrincipal, owner)
		return
	}
	m.perPrincipal[owner]--
}

// release is releaseLocked for callers that do not hold the lock.
func (m *manager) release(owner auth.Principal) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releaseLocked(owner)
}

// releaseWhenDone keeps the slot owner reserved for an abandoned creation,
// counted as finishing, until done closes, and then releases it. A caller
// whose creations time out on a stalled engine thereby keeps holding the
// slots, rather than queueing work on it without limit.
func (m *manager) releaseWhenDone(owner auth.Principal, done <-chan struct{}) {
	if done == nil {
		m.release(owner)
		return
	}
	m.mu.Lock()
	m.finishing++
	if m.opts.EnforceOwnership {
		m.finishingPer[owner]++
	}
	m.mu.Unlock()
	go func() {
		<-done
		m.mu.Lock()
		defer m.mu.Unlock()
		m.finishing--
		if m.opts.EnforceOwnership {
			if m.finishingPer[owner] <= 1 {
				delete(m.finishingPer, owner)
			} else {
				m.finishingPer[owner]--
			}
		}
		m.releaseLocked(owner)
	}()
}

// abandonedCreation is a session creation whose caller's context ended
// first. Its work goes on in the background until done closes.
type abandonedCreation struct {
	// err is the error CreateSession returns; it wraps the context's error.
	err error
	// browserType is the session's browser type.
	browserType browser.BrowserType
	// stage is "context" when the browser context was not created in time
	// and "page" when the first page was not.
	stage string
	// done is closed once the background work has ended.
	done <-chan struct{}
}

// Error implements error.
func (e *abandonedCreation) Error() string {
	return e.err.Error()
}

// Unwrap returns the wrapped error.
func (e *abandonedCreation) Unwrap() error {
	return e.err
}

// CreateSession creates a new browser session. It reserves a slot under the
// session limit, generates a unique session ID, and creates an isolated
// browser context via the pool. The slot is released if creation fails, or,
// when the call's context ended first, once the creation's background work
// has ended.
func (m *manager) CreateSession(ctx context.Context, opts SessionOptions) (*BrowserSession, error) {
	slog.Debug("creating browser session", "browserType", opts.BrowserType)
	start := time.Now()

	owner, ok := m.caller(ctx)
	if !ok {
		slog.Warn("refusing to create a session: ownership is enforced and the request carries no principal")
		return nil, ErrNoPrincipal
	}

	if err := m.reserve(owner); err != nil {
		slog.Warn("session limit reached", "error", err)
		return nil, err
	}

	session, err := m.newSession(ctx, opts, owner)
	if err != nil {
		var abandoned *abandonedCreation
		if !errors.As(err, &abandoned) {
			m.release(owner)
			return nil, err
		}
		attrs := []any{"browserType", abandoned.browserType, "stage", abandoned.stage, "waited", time.Since(start), "error", ctx.Err()}
		if owner != (auth.Principal{}) {
			attrs = append(attrs, "ownerIssuer", owner.Issuer, "ownerSubject", owner.Subject)
		}
		slog.Warn("abandoned session creation: the call's deadline passed before the browser answered; it finishes in the background and holds its slot until then", attrs...)
		m.releaseWhenDone(owner, abandoned.done)
		return nil, err
	}
	session.Owner = owner
	session.temporary = opts.Temporary

	m.mu.Lock()
	defer m.mu.Unlock()
	// The engine may have been lost after the pool handed over the context
	// and before the session joined the map, where dropLostContexts would
	// have found it. The pool records a lost context before it calls
	// dropLostContexts, which waits for this lock, and keeps it until checked
	// when no session was dropped for it, so checking here closes that gap.
	// CheckContext never waits on the pool lock, which Stop holds while it
	// closes browsers.
	if err := m.pool.CheckContext(session.Context); err != nil {
		m.releaseLocked(owner)
		session.closeEgress()
		slog.Warn("browser session lost before it was ready", "sessionID", LogID(session.ID), "browserType", session.BrowserType, "error", err)
		return nil, fmt.Errorf("failed to create browser context: %w", err)
	}
	m.sessions[session.ID] = session

	attrs := []any{"sessionID", LogID(session.ID), "browserType", session.BrowserType}
	if owner != (auth.Principal{}) {
		attrs = append(attrs, "ownerIssuer", owner.Issuer, "ownerSubject", owner.Subject)
	}
	slog.Info("browser session created", attrs...)
	return session, nil
}

// newSession creates the browser context and initial page for a session that
// owner creates. It does not touch the manager's map. The context's engine
// serves owner when ownership is enforced, and the new session alone
// otherwise.
func (m *manager) newSession(ctx context.Context, opts SessionOptions, owner auth.Principal) (*BrowserSession, error) {
	// Apply default browser type if not specified
	browserType := opts.BrowserType
	if browserType == "" {
		browserType = browser.BrowserChromium
	}

	// Generate the session handle: the "sess-" prefix and a random UUID. With
	// auth off it is the only authority over the session, so it must not be
	// guessable.
	sessionID := sessionIDPrefix + uuid.New().String()

	// Translate SessionOptions to ContextOptions
	// Note: Headless is passed but currently ignored by browser.ContextOptions
	contextOpts := browser.ContextOptions{
		Headless:         opts.Headless,
		Viewport:         opts.Viewport,
		UserAgent:        opts.UserAgent,
		Locale:           opts.Locale,
		TimezoneID:       opts.TimezoneID,
		ExtraHeaders:     opts.ExtraHeaders,
		StorageStatePath: opts.StorageStatePath,
		Owner:            browser.SessionOwner(sessionID, LogID(sessionID)),
	}
	if m.opts.EnforceOwnership {
		contextOpts.Owner = browser.PrincipalOwner(owner)
	}

	// The network log comes first, so the refusal record can add the
	// listener's refusals to it from the start.
	networkLogs := NewNetworkLogBuffer(DefaultNetworkLogBufferSize)

	// Open the session's egress listener first, so its context sends every
	// connection through it from the start. Any failure below closes it.
	var refusals *refusalRecord
	var listener *egress.Listener
	if m.opts.Egress != nil {
		// WebKit commits no document after a failed navigation, so it has
		// no commit to wait for.
		refusals = newRefusalRecord(sessionID, networkLogs, browserType != browser.BrowserWebKit)
		var err error
		listener, err = m.opts.Egress.Listen(refusals)
		if err != nil {
			slog.Error("failed to open the session's egress listener", "sessionID", LogID(sessionID), "error", err)
			return nil, fmt.Errorf("failed to create browser context: %w", err)
		}
		contextOpts.Proxy = listener.URL()
	}
	closeListener := func() {
		if listener != nil {
			listener.Close()
		}
	}

	// Create browser context via pool (may trigger lazy browser launch). The
	// pool returns an *AbandonedError wrapping ctx's error when ctx ends
	// first.
	browserContext, err := m.pool.NewContext(ctx, browserType, contextOpts)
	if err != nil {
		closeListener()
		var abandoned *browser.AbandonedError
		if errors.As(err, &abandoned) {
			return nil, &abandonedCreation{
				err:         fmt.Errorf("failed to create browser context: %w", err),
				browserType: browserType,
				stage:       "context",
				done:        abandoned.Done,
			}
		}
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, browser.ErrEngineUnresponsive):
			// The pool logs the engine's state when it changes, not per call.
			slog.Debug("browser engine is not responding; session not created", "browserType", browserType)
		case errors.Is(err, browser.ErrProcessLimit):
			// The pool logs refusals, at most one warn per 10 seconds.
			slog.Debug("browser process limit reached; session not created", "browserType", browserType)
		case errors.Is(err, browser.ErrBrowserTypeDisabled):
			slog.Debug("browser type not enabled; session not created", "browserType", browserType)
		default:
			slog.Error("failed to create browser context for session", "browserType", browserType, "error", err)
		}
		return nil, fmt.Errorf("failed to create browser context: %w", err)
	}

	// Give the network log the record before any route can mark a request
	// in it or any request fails.
	networkLogs.refusals = refusals

	page, err := m.openInitialPage(ctx, browserType, browserContext, opts.BlockResources, networkLogs)
	if err != nil {
		closeListener()
		// CreateSession logs an abandoned creation.
		if ctx.Err() == nil {
			slog.Error("failed to set up session page", "sessionID", LogID(sessionID), "error", err)
		}
		return nil, err
	}

	// Generate tab ID for initial page
	initialTabID := generateTabID()

	// Initialize console log buffer
	consoleLogs := NewConsoleLogBuffer(DefaultConsoleLogBufferSize)

	// Attach console handler to initial page
	attachConsoleHandler(page, consoleLogs)

	// Setup network logging for initial page
	networkCleanup := SetupNetworkLogging(page, networkLogs)

	now := time.Now()
	session := &BrowserSession{
		ID:              sessionID,
		BrowserType:     browserType,
		Context:         browserContext,
		Pages:           map[string]playwright.Page{initialTabID: page},
		ActiveTabID:     initialTabID,
		ConsoleLogs:     consoleLogs,
		NetworkLogs:     networkLogs,
		CreatedAt:       now,
		LastAccess:      now,
		Metadata:        make(map[string]any),
		ExtraHeaders:    opts.ExtraHeaders,
		networkCleanups: map[string]func(){initialTabID: networkCleanup},
		refusals:        refusals,
		egress:          listener,
	}
	session.trackTabs(initialTabID, page)
	return session, nil
}

// openInitialPage registers the session's route, when blockResources is set,
// and opens the session's first page in browserContext. As in the
// pool's NewContext, the calls run in their own goroutine and openInitialPage
// returns an *abandonedCreation wrapping ctx's error as soon as ctx ends. On
// any failure the context is closed through the pool, in the background when
// ctx ended, since the browser may not be answering; the abandoned creation
// is done once that close returns.
func (m *manager) openInitialPage(ctx context.Context, browserType browser.BrowserType, browserContext playwright.BrowserContext, blockResources []string, networkLogs *NetworkLogBuffer) (playwright.Page, error) {
	type result struct {
		page playwright.Page
		err  error
	}
	done := make(chan result, 1)
	go func() {
		// The route is registered only when it has something to refuse,
		// since routing turns off the browser's HTTP cache.
		if len(blockResources) > 0 {
			if err := routeRequests(browserContext, blockResources, networkLogs); err != nil {
				done <- result{err: fmt.Errorf("failed to route requests: %w", err)}
				return
			}
		}
		page, err := browserContext.NewPage()
		if err != nil {
			err = fmt.Errorf("failed to create initial page: %w", err)
		}
		done <- result{page, err}
	}()

	// The pool refuses an expired context, so every close here is detached.
	detached := context.WithoutCancel(ctx)
	select {
	case r := <-done:
		if r.err != nil {
			// A lost engine fails the page too; say so, as the pool does
			// for a context. When the pool has handled the disconnect, the
			// context went with the engine and is not closed.
			if errors.Is(m.pool.CheckContext(browserContext), browser.ErrEngineLost) {
				return nil, fmt.Errorf("%w: %w", r.err, browser.ErrEngineLost)
			}
			// The pool handles a disconnect in the background, so the
			// engine may be gone before it has. Ask before the close below,
			// which closes a session's own engine with its context.
			b := browserContext.Browser()
			lost := b != nil && !b.IsConnected()
			// The close untracks the context either way.
			_ = m.pool.CloseContext(detached, browserContext)
			if lost {
				return nil, fmt.Errorf("%w: %w", r.err, browser.ErrEngineLost)
			}
		}
		return r.page, r.err
	case <-ctx.Done():
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			_ = m.pool.CloseContext(detached, browserContext)
		}()
		return nil, &abandonedCreation{
			err:         fmt.Errorf("failed to create initial page: %w", ctx.Err()),
			browserType: browserType,
			stage:       "page",
			done:        closed,
		}
	}
}

// GetSession retrieves a browser session by its handle.
// Returns the session and true if found, or nil and false otherwise.
//
// With ownership enforced, a session owned by another principal, or any
// session when ctx carries no principal, is not found: the lookup logs what an
// unknown handle logs and leaves LastAccess alone, so a foreign caller can
// neither tell the session exists nor keep it alive.
func (m *manager) GetSession(ctx context.Context, browserSessionID string) (*BrowserSession, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	session, exists := m.sessions[browserSessionID]
	if !exists || !m.visible(ctx, session) {
		slog.Debug("session not found", "sessionID", LogID(browserSessionID))
		return nil, false
	}

	// Update last access time for idle timeout tracking. Cleanup re-reads it
	// under the write lock, so a touch here cannot race a close decision.
	session.UpdateLastAccess()

	return session, true
}

// CloseSession terminates a browser session by its handle. It removes the
// session from the map under the lock, then closes its pages and browser
// context through the pool after releasing the lock, so other sessions' tools
// are not blocked.
//
// As with GetSession, a session another principal owns is not found when
// ownership is enforced.
func (m *manager) CloseSession(ctx context.Context, browserSessionID string) error {
	slog.Debug("closing session", "sessionID", LogID(browserSessionID))

	m.mu.Lock()
	session, exists := m.sessions[browserSessionID]
	if !exists || !m.visible(ctx, session) {
		m.mu.Unlock()
		slog.Error("cannot close session: not found", "sessionID", LogID(browserSessionID))
		return ErrSessionNotFound
	}
	m.removeLocked(session)
	m.mu.Unlock()

	if err := m.closeSessionResources(ctx, session); err != nil {
		return err
	}

	slog.Info("session closed", "sessionID", LogID(browserSessionID))
	return nil
}

// ListSessions returns the sessions ctx's principal owns. Page URLs and titles
// are read after the lock is released, so a slow page cannot hold up other
// sessions.
func (m *manager) ListSessions(ctx context.Context) []*SessionInfo {
	if !m.opts.EnforceOwnership {
		return nil
	}
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return nil
	}

	m.mu.RLock()
	var owned []*BrowserSession
	for _, session := range m.sessions {
		if session.Owner == p && !session.temporary {
			owned = append(owned, session)
		}
	}
	m.mu.RUnlock()

	sort.Slice(owned, func(i, j int) bool { return owned[i].CreatedAt.Before(owned[j].CreatedAt) })
	result := make([]*SessionInfo, len(owned))
	var wg sync.WaitGroup
	for i, session := range owned {
		result[i] = &SessionInfo{
			ID:          session.ID,
			BrowserType: session.BrowserType,
			CreatedAt:   session.CreatedAt,
			LastAccess:  session.LastAccessTime(),
		}
		wg.Add(1)
		go func(info *SessionInfo, session *BrowserSession) {
			defer wg.Done()
			info.URL, info.Title = session.activePageInfo(ctx, m.titleWait)
		}(result[i], session)
	}
	wg.Wait()
	return result
}

// listTitleWait caps how long ListSessions waits for one page's title. A
// page busy running script answers late, and its title is then left empty
// rather than holding up the list.
const listTitleWait = 2 * time.Second

// CloseAll closes all browser sessions.
// The sessions leave the map under the lock and are closed after it is
// released. It continues closing remaining sessions even if some fail.
// This is used during server shutdown to ensure all resources are released.
func (m *manager) CloseAll(ctx context.Context) error {
	m.mu.Lock()
	toClose := make([]*BrowserSession, 0, len(m.sessions))
	for _, session := range m.sessions {
		toClose = append(toClose, session)
	}
	for _, session := range toClose {
		m.removeLocked(session)
	}
	m.mu.Unlock()

	if len(toClose) == 0 {
		slog.Debug("no sessions to close")
		return nil
	}

	slog.Info("closing all browser sessions", "sessionCount", len(toClose))

	// This loop stops on cancellation: at shutdown the pool's Stop closes the
	// contexts left over.
	var errs []error
	for i, session := range toClose {
		// The sessions not yet closed are already out of the map.
		if err := ctx.Err(); err != nil {
			slog.Warn("context cancelled during CloseAll", "error", err, "remaining", len(toClose)-i)
			errs = append(errs, err)
			return errors.Join(errs...)
		}
		slog.Debug("closing session", "sessionID", LogID(session.ID))
		if err := m.closeSessionResources(ctx, session); err != nil {
			errs = append(errs, fmt.Errorf("failed to close session %s: %w", LogID(session.ID), err))
		}
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	slog.Info("all browser sessions closed")
	return nil
}

// Cleanup removes expired/orphaned sessions based on idle timeout.
// It returns the number of sessions closed and any errors encountered.
// Sessions with LastAccess older than idleTimeout are considered expired.
// A session touched after the scan, before it is closed, stays open.
// A zero idleTimeout means no cleanup will be performed.
func (m *manager) Cleanup(ctx context.Context, idleTimeout time.Duration) (int, error) {
	slog.Debug("running session cleanup", "idleTimeout", idleTimeout)

	// Zero timeout means no cleanup
	if idleTimeout == 0 {
		return 0, nil
	}

	// Check for context cancellation
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	// Calculate cutoff time
	cutoff := time.Now().Add(-idleTimeout)

	// Identify expired sessions under read lock. LastAccess is read under the
	// session's own lock, since GetSession writes it holding only the read lock.
	m.mu.RLock()
	var expired []string
	for sessionID, session := range m.sessions {
		if session.LastAccessTime().Before(cutoff) {
			expired = append(expired, sessionID)
		}
	}
	m.mu.RUnlock()

	if m.afterCleanupScan != nil {
		m.afterCleanupScan()
	}

	// No expired sessions found
	if len(expired) == 0 {
		slog.Debug("no expired sessions found during cleanup")
		return 0, nil
	}

	var errs []error
	cleanedCount := 0

	for _, sessionID := range expired {
		// Check for context cancellation between operations
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			return cleanedCount, errors.Join(errs...)
		}

		// Re-check under the write lock: GetSession touches LastAccess under
		// the read lock, so no touch can land between this check and removal.
		m.mu.Lock()
		session, exists := m.sessions[sessionID]
		if !exists || !session.LastAccessTime().Before(cutoff) {
			m.mu.Unlock()
			continue
		}
		m.removeLocked(session)
		m.mu.Unlock()

		if err := m.closeSessionResources(ctx, session); err != nil {
			errs = append(errs, fmt.Errorf("cleanup session %s: %w", LogID(sessionID), err))
		}
		cleanedCount++
	}

	if len(errs) > 0 {
		return cleanedCount, errors.Join(errs...)
	}

	slog.Debug("session cleanup completed", "cleanedCount", cleanedCount)
	return cleanedCount, nil
}

// caller returns the owner to record for a session ctx creates: ctx's
// principal, or the zero Principal when ownership is not enforced. It reports
// false when ownership is enforced and ctx carries no principal.
func (m *manager) caller(ctx context.Context) (auth.Principal, bool) {
	if !m.opts.EnforceOwnership {
		return auth.Principal{}, true
	}
	return auth.PrincipalFromContext(ctx)
}

// visible reports whether ctx's caller may reach session: always when
// ownership is not enforced, otherwise only when ctx carries the session's
// owner. It fails closed for a ctx with no principal.
func (m *manager) visible(ctx context.Context, session *BrowserSession) bool {
	if !m.opts.EnforceOwnership {
		return true
	}
	p, ok := auth.PrincipalFromContext(ctx)
	return ok && p == session.Owner
}

// removeLocked removes a session from the map, releases its slot, and closes
// its egress listener, so nothing its browser context still holds can
// connect anywhere. Caller must hold the write lock.
func (m *manager) removeLocked(session *BrowserSession) {
	delete(m.sessions, session.ID)
	m.releaseLocked(session.Owner)
	session.closeEgress()
}

// closeSessionResources closes a session's pages and browser context through
// the pool, so the pool's statistics stay accurate. The session must already
// be out of the map, and the caller must not hold the manager's lock.
//
// The close runs on a context detached from ctx's cancellation: the pool
// refuses an expired context, and a navigate_and_extract_text call that timed
// out closes its temporary session with one. Playwright's close calls take no
// context, so the wait is bounded here instead: after m.closeWait, or when a
// ctx that was live at the start ends, the caller gets an error matching
// ErrCloseTimeout (and, for an ended ctx, ctx's error) and the close finishes
// in the background. Ending with ctx keeps CloseAll within the
// shutdown phase's deadline. A ctx already done at the start gets the full
// closeWait, so a timed-out tool call still waits for its close.
func (m *manager) closeSessionResources(ctx context.Context, session *BrowserSession) error {
	detached := context.WithoutCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- m.closeSessionNow(detached, session) }()

	var ctxDone <-chan struct{} // nil, so never ready, when ctx is already done
	if ctx.Err() == nil {
		ctxDone = ctx.Done()
	}
	timer := time.NewTimer(m.closeWait)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctxDone:
		slog.Warn("context ended while closing session; finishing in the background", "sessionID", LogID(session.ID), "error", ctx.Err())
		return fmt.Errorf("closing session %s: %w: %w", LogID(session.ID), ErrCloseTimeout, ctx.Err())
	case <-timer.C:
		slog.Warn("session close is taking longer than the close timeout; finishing in the background", "sessionID", LogID(session.ID), "timeout", m.closeWait)
		return fmt.Errorf("closing session %s: %w: still running after %v", LogID(session.ID), ErrCloseTimeout, m.closeWait)
	}
}

// closeSessionNow closes a session's network listeners, pages, and browser
// context, waiting for each.
func (m *manager) closeSessionNow(ctx context.Context, session *BrowserSession) error {
	// Clean up network event listeners
	session.CleanupNetworkListeners()

	// Close all pages in the session. Each close fires the page's close
	// handler, which changes Pages under the session lock, so iterate a copy
	// taken under that lock.
	for _, page := range session.pageSnapshot() {
		if err := page.Close(); err != nil {
			// Log but continue - we still want to close the context
			slog.Error("failed to close page", "sessionID", LogID(session.ID), "error", err)
		}
	}

	// Close the browser context
	if err := m.pool.CloseContext(ctx, session.Context); err != nil {
		slog.Error("failed to close browser context", "sessionID", LogID(session.ID), "error", err)
		return fmt.Errorf("failed to close browser context: %w", err)
	}
	return nil
}

// attachConsoleHandler attaches a console event handler to a page that captures
// console messages and stores them in the provided buffer.
// This function should be called for each new page (initial page and new tabs).
func attachConsoleHandler(page playwright.Page, buffer *ConsoleLogBuffer) {
	page.On("console", func(msg playwright.ConsoleMessage) {
		// Map Playwright console message type to ConsoleLogLevel
		level := MapConsoleType(msg.Type())

		// Create log entry with current timestamp
		entry := ConsoleLogEntry{
			Timestamp: time.Now(),
			Level:     level,
			Text:      msg.Text(),
		}

		// Get source location if available
		if location := msg.Location(); location != nil {
			entry.URL = location.URL
			entry.Line = location.LineNumber
			entry.Column = location.ColumnNumber
		}

		// Add to buffer (thread-safe)
		buffer.Add(entry)
	})
}

// AttachConsoleHandler is the exported version of attachConsoleHandler for use
// by external packages (e.g., tab management tools) when creating new pages.
func AttachConsoleHandler(page playwright.Page, buffer *ConsoleLogBuffer) {
	attachConsoleHandler(page, buffer)
}
