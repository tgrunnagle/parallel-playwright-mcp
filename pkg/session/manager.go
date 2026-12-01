// Package session implements the 1:N browser session management model.
package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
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
	// ErrUnauthorized indicates the MCP session does not own the browser session.
	ErrUnauthorized = errors.New("unauthorized: MCP session does not own this browser session")
	// ErrSessionLimit indicates a session limit is reached. The error returned by
	// CreateSession is a *LimitError naming the limit; errors.Is matches it.
	ErrSessionLimit = errors.New("session limit reached")
)

// Names of the session limits, as the configuration spells them.
const (
	LimitMaxPerConnection = "maxPerConnection"
	LimitMaxTotal         = "maxTotal"
)

// LimitError reports which session limit CreateSession hit and its value.
type LimitError struct {
	// Limit is LimitMaxPerConnection or LimitMaxTotal.
	Limit string
	// Value is the configured value of the limit.
	Value int
}

// Error implements error.
func (e *LimitError) Error() string {
	return fmt.Sprintf("%s: %s is %d", ErrSessionLimit, e.Limit, e.Value)
}

// Is reports whether target is ErrSessionLimit.
func (e *LimitError) Is(target error) bool {
	return target == ErrSessionLimit
}

// ManagerOptions configures the session limits. Zero means unlimited.
type ManagerOptions struct {
	// MaxPerConnection caps the sessions one MCP connection holds at once.
	// Temporary sessions do not count toward it.
	MaxPerConnection int
	// MaxTotal caps the sessions held across all connections, temporary
	// sessions included.
	MaxTotal int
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
	// navigate_and_extract_text's. It counts toward MaxTotal only.
	Temporary bool
}

// SessionInfo provides metadata about a browser session for listing.
type SessionInfo struct {
	// ID is the browser session identifier.
	ID string
	// BrowserType is the browser engine type.
	BrowserType browser.BrowserType
	// URL is the current page URL.
	URL string
	// Title is the current page title.
	Title string
	// CreatedAt is the session creation timestamp.
	CreatedAt time.Time
	// LastAccess is the timestamp of the last activity.
	LastAccess time.Time
	// TabCount is the number of tabs the session tracks.
	TabCount int
}

// BrowserSessionManager manages browser sessions within MCP connections.
// It implements the 1:N model where one MCP connection can own multiple
// browser sessions, each with full isolation.
type BrowserSessionManager interface {
	// CreateSession creates a new browser session for an MCP connection.
	// The session is associated with the given mcpSessionID for ownership tracking.
	// Over a session limit it returns a *LimitError matching ErrSessionLimit.
	CreateSession(ctx context.Context, mcpSessionID string, opts SessionOptions) (*BrowserSession, error)

	// GetSession retrieves a browser session by ID.
	// Returns the session and true if found and owned by the given MCP session,
	// or nil and false otherwise.
	GetSession(mcpSessionID, browserSessionID string) (*BrowserSession, bool)

	// CloseSession terminates a specific browser session.
	// Returns an error if the session doesn't exist or isn't owned by the MCP session.
	CloseSession(ctx context.Context, mcpSessionID, browserSessionID string) error

	// ListSessions returns metadata for all browser sessions owned by an MCP connection.
	ListSessions(mcpSessionID string) []*SessionInfo

	// CloseAllForMCP closes all browser sessions when an MCP connection ends.
	// This should be called during MCP session cleanup.
	CloseAllForMCP(ctx context.Context, mcpSessionID string) error

	// CloseAll closes all browser sessions regardless of MCP connection.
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
	// mcpSessions maps MCP session ID to list of owned browser session IDs.
	mcpSessions map[string][]string
	// total counts the sessions held plus the slots reserved by creates in flight.
	total int
	// perConnection counts, per MCP session ID, the non-temporary sessions held
	// plus the non-temporary slots reserved by creates in flight.
	perConnection map[string]int
	// closeWait bounds how long a close path waits for one session to close.
	closeWait time.Duration
	// afterCleanupScan, when set, runs between Cleanup's scan and its closes.
	// Tests use it to touch a session in that window.
	afterCleanupScan func()
	// mu protects sessions, mcpSessions, total, and perConnection.
	mu sync.RWMutex
}

// NewManager creates a new browser session manager with no session limits.
// The pool parameter provides browser context creation capabilities.
func NewManager(pool browser.BrowserPool) BrowserSessionManager {
	return NewManagerWithOptions(pool, ManagerOptions{})
}

// NewManagerWithOptions creates a new browser session manager that enforces
// the given session limits.
func NewManagerWithOptions(pool browser.BrowserPool, opts ManagerOptions) BrowserSessionManager {
	return &manager{
		pool:          pool,
		opts:          opts,
		closeWait:     closeTimeout,
		sessions:      make(map[string]*BrowserSession),
		mcpSessions:   make(map[string][]string),
		perConnection: make(map[string]int),
	}
}

// reserve takes a slot for a session about to be created, or returns a
// *LimitError when a limit is reached.
func (m *manager) reserve(mcpSessionID string, temporary bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !temporary && m.opts.MaxPerConnection > 0 && m.perConnection[mcpSessionID] >= m.opts.MaxPerConnection {
		return &LimitError{Limit: LimitMaxPerConnection, Value: m.opts.MaxPerConnection}
	}
	if m.opts.MaxTotal > 0 && m.total >= m.opts.MaxTotal {
		return &LimitError{Limit: LimitMaxTotal, Value: m.opts.MaxTotal}
	}

	m.total++
	if !temporary {
		m.perConnection[mcpSessionID]++
	}
	return nil
}

// releaseLocked gives back a slot taken by reserve, or held by a session that has
// been removed from the maps. Caller must hold the write lock.
func (m *manager) releaseLocked(mcpSessionID string, temporary bool) {
	m.total--
	if temporary {
		return
	}
	m.perConnection[mcpSessionID]--
	if m.perConnection[mcpSessionID] <= 0 {
		delete(m.perConnection, mcpSessionID)
	}
}

// release is releaseLocked for callers that do not hold the lock.
func (m *manager) release(mcpSessionID string, temporary bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releaseLocked(mcpSessionID, temporary)
}

// CreateSession creates a new browser session for an MCP connection.
// It reserves a slot under the session limits, generates a unique session ID,
// creates an isolated browser context via the pool, and establishes MCP
// ownership tracking. The slot is released if creation fails.
func (m *manager) CreateSession(ctx context.Context, mcpSessionID string, opts SessionOptions) (*BrowserSession, error) {
	slog.Debug("creating browser session", "mcpSessionID", mcpSessionID, "browserType", opts.BrowserType)

	if err := m.reserve(mcpSessionID, opts.Temporary); err != nil {
		slog.Warn("session limit reached", "mcpSessionID", mcpSessionID, "error", err)
		return nil, err
	}

	session, err := m.newSession(ctx, mcpSessionID, opts)
	if err != nil {
		m.release(mcpSessionID, opts.Temporary)
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Store session in sessions map
	m.sessions[session.ID] = session

	// Update MCP session ownership index
	m.mcpSessions[mcpSessionID] = append(m.mcpSessions[mcpSessionID], session.ID)

	slog.Info("browser session created", "sessionID", LogID(session.ID), "mcpSessionID", mcpSessionID, "browserType", session.BrowserType)
	return session, nil
}

// newSession creates the browser context and initial page for a session. It
// does not touch the manager's maps.
func (m *manager) newSession(ctx context.Context, mcpSessionID string, opts SessionOptions) (*BrowserSession, error) {
	// Apply default browser type if not specified
	browserType := opts.BrowserType
	if browserType == "" {
		browserType = browser.BrowserChromium
	}

	// Generate unique session ID with "sess-" prefix
	sessionID := "sess-" + uuid.New().String()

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
	}

	// Create browser context via pool (may trigger lazy browser launch)
	browserContext, err := m.pool.NewContext(ctx, browserType, contextOpts)
	if err != nil {
		slog.Error("failed to create browser context for session", "mcpSessionID", mcpSessionID, "browserType", browserType, "error", err)
		return nil, fmt.Errorf("failed to create browser context: %w", err)
	}

	// Initialize network log buffer before any route can mark a request in it
	networkLogs := NewNetworkLogBuffer(DefaultNetworkLogBufferSize)

	if len(opts.BlockResources) > 0 {
		if err := BlockResources(browserContext, opts.BlockResources, networkLogs); err != nil {
			slog.Error("failed to register resource-blocking route", "sessionID", LogID(sessionID), "error", err)
			_ = m.pool.CloseContext(context.WithoutCancel(ctx), browserContext)
			return nil, fmt.Errorf("failed to block resources: %w", err)
		}
	}

	// Create initial page in the context
	page, err := browserContext.NewPage()
	if err != nil {
		slog.Error("failed to create initial page", "sessionID", LogID(sessionID), "error", err)
		// Clean up context if page creation fails - use pool.CloseContext to maintain proper tracking
		// The call's context may have expired; the pool refuses an expired one.
		_ = m.pool.CloseContext(context.WithoutCancel(ctx), browserContext)
		return nil, fmt.Errorf("failed to create initial page: %w", err)
	}

	// Generate tab ID for initial page
	initialTabID := "tab-" + uuid.New().String()

	// Initialize console log buffer
	consoleLogs := NewConsoleLogBuffer(DefaultConsoleLogBufferSize)

	// Attach console handler to initial page
	attachConsoleHandler(page, consoleLogs)

	// Setup network logging for initial page
	networkCleanup := SetupNetworkLogging(page, networkLogs)

	now := time.Now()
	session := &BrowserSession{
		ID:              sessionID,
		MCPSessionID:    mcpSessionID,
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
		temporary:       opts.Temporary,
	}
	session.trackTabs(initialTabID, page)
	return session, nil
}

// GetSession retrieves a browser session by ID.
// Returns the session and true if found and owned by the given MCP session,
// or nil and false otherwise. This method validates MCP ownership to ensure
// sessions cannot be accessed by unauthorized MCP connections.
func (m *manager) GetSession(mcpSessionID, browserSessionID string) (*BrowserSession, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	// Look up session by browser session ID
	session, exists := m.sessions[browserSessionID]
	if !exists {
		slog.Debug("session not found", "sessionID", LogID(browserSessionID), "mcpSessionID", mcpSessionID)
		return nil, false
	}

	// Validate MCP session ownership
	if session.MCPSessionID != mcpSessionID {
		slog.Warn("unauthorized session access attempt", "sessionID", LogID(browserSessionID), "mcpSessionID", mcpSessionID, "ownerMCPSessionID", session.MCPSessionID)
		return nil, false
	}

	// Update last access time for idle timeout tracking. Cleanup re-reads it
	// under the write lock, so a touch here cannot race a close decision.
	session.UpdateLastAccess()

	return session, true
}

// CloseSession terminates a specific browser session.
// It validates MCP ownership and removes the session from the tracking maps
// under the lock, then closes its pages and browser context through the pool
// after releasing the lock, so other sessions' tools are not blocked.
func (m *manager) CloseSession(ctx context.Context, mcpSessionID, browserSessionID string) error {
	slog.Debug("closing session", "sessionID", LogID(browserSessionID), "mcpSessionID", mcpSessionID)

	m.mu.Lock()
	session, exists := m.sessions[browserSessionID]
	if !exists {
		m.mu.Unlock()
		slog.Error("cannot close session: not found", "sessionID", LogID(browserSessionID))
		return ErrSessionNotFound
	}
	if session.MCPSessionID != mcpSessionID {
		m.mu.Unlock()
		slog.Warn("unauthorized session close attempt", "sessionID", LogID(browserSessionID), "mcpSessionID", mcpSessionID, "ownerMCPSessionID", session.MCPSessionID)
		return ErrUnauthorized
	}
	m.removeLocked(session)
	m.mu.Unlock()

	if err := m.closeSessionResources(ctx, session); err != nil {
		return err
	}

	slog.Info("session closed", "sessionID", LogID(browserSessionID), "mcpSessionID", mcpSessionID)
	return nil
}

// ListSessions returns metadata for all browser sessions owned by an MCP connection.
// Returns an empty slice if the MCP session has no browser sessions or does not exist.
// This method provides a point-in-time snapshot; session state may change after return.
// Page URLs and titles are read after the lock is released, so a slow page
// cannot hold up other sessions.
func (m *manager) ListSessions(mcpSessionID string) []*SessionInfo {
	slog.Debug("listing sessions", "mcpSessionID", mcpSessionID)

	m.mu.RLock()
	sessionIDs := m.mcpSessions[mcpSessionID]
	owned := make([]*BrowserSession, 0, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		if session, exists := m.sessions[sessionID]; exists {
			owned = append(owned, session)
		}
	}
	m.mu.RUnlock()

	result := make([]*SessionInfo, 0, len(owned))
	for _, session := range owned {
		// Get URL and title safely using ActivePageInfo to avoid data races
		url, title := session.ActivePageInfo()

		result = append(result, &SessionInfo{
			ID:          session.ID,
			BrowserType: session.BrowserType,
			URL:         url,
			Title:       title,
			CreatedAt:   session.CreatedAt,
			LastAccess:  session.LastAccessTime(),
			TabCount:    session.PageCount(),
		})
	}

	return result
}

// CloseAllForMCP closes all browser sessions when an MCP connection ends.
// The sessions leave the maps under the lock and are closed after it is
// released. It continues closing remaining sessions even if some fail.
func (m *manager) CloseAllForMCP(ctx context.Context, mcpSessionID string) error {
	slog.Debug("closing all sessions for MCP connection", "mcpSessionID", mcpSessionID)

	m.mu.Lock()
	sessionIDs := m.mcpSessions[mcpSessionID]
	toClose := make([]*BrowserSession, 0, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		if session, exists := m.sessions[sessionID]; exists {
			toClose = append(toClose, session)
		}
	}
	for _, session := range toClose {
		m.removeLocked(session)
	}
	m.mu.Unlock()

	if len(toClose) == 0 {
		// No sessions to close - not an error
		return nil
	}

	errs := m.closeAllResources(ctx, toClose)

	slog.Info("closed browser sessions for ended MCP session", "mcpSessionID", mcpSessionID, "count", len(toClose))
	return errors.Join(errs...)
}

// CloseAll closes all browser sessions regardless of MCP connection.
// The sessions leave the maps under the lock and are closed after it is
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

	// This loop, unlike closeAllResources, stops on cancellation: at shutdown
	// the pool's Stop closes the contexts left over. CloseAllForMCP has no such
	// backstop, so it closes every session whatever the context.
	var errs []error
	for i, session := range toClose {
		// The sessions not yet closed are already out of the maps.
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

// removeLocked removes a session from the tracking maps and releases its slot.
// Caller must hold the write lock.
func (m *manager) removeLocked(session *BrowserSession) {
	delete(m.sessions, session.ID)
	m.removeFromMCPIndex(session.MCPSessionID, session.ID)
	m.releaseLocked(session.MCPSessionID, session.temporary)
}

// closeAllResources closes each session's resources and collects the errors.
func (m *manager) closeAllResources(ctx context.Context, sessions []*BrowserSession) []error {
	var errs []error
	for _, session := range sessions {
		if err := m.closeSessionResources(ctx, session); err != nil {
			errs = append(errs, fmt.Errorf("failed to close session %s: %w", LogID(session.ID), err))
		}
	}
	return errs
}

// closeSessionResources closes a session's pages and browser context through
// the pool, so the pool's statistics stay accurate. The session must already
// be out of the maps, and the caller must not hold the manager's lock.
//
// The close runs on a context detached from ctx's cancellation: the pool
// refuses an expired context, and a navigate_and_extract_text call that timed
// out closes its temporary session with one. Playwright's close calls take no
// context, so the wait is bounded here instead: after m.closeWait, or when a
// ctx that was live at the start ends, the caller gets an error and the close
// finishes in the background. Ending with ctx keeps CloseAll within the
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
		return fmt.Errorf("closing session %s: %w", LogID(session.ID), ctx.Err())
	case <-timer.C:
		slog.Warn("session close is taking longer than the close timeout; finishing in the background", "sessionID", LogID(session.ID), "timeout", m.closeWait)
		return fmt.Errorf("closing session %s did not finish within %v", LogID(session.ID), m.closeWait)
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

// removeFromMCPIndex removes a browser session ID from the MCP session's list.
// Caller must hold the write lock.
func (m *manager) removeFromMCPIndex(mcpSessionID, browserSessionID string) {
	sessionIDs := m.mcpSessions[mcpSessionID]
	for i, id := range sessionIDs {
		if id == browserSessionID {
			m.mcpSessions[mcpSessionID] = append(sessionIDs[:i], sessionIDs[i+1:]...)
			break
		}
	}
	// If MCP session has no more browser sessions, remove the entry
	if len(m.mcpSessions[mcpSessionID]) == 0 {
		delete(m.mcpSessions, mcpSessionID)
	}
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
