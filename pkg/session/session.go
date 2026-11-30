// Package session implements the 1:N browser session management model.
package session

import (
	"log/slog"
	"sync"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// BrowserSession represents an isolated browser session owned by an MCP connection.
// Each session contains a Playwright browser context with one or more pages (tabs).
type BrowserSession struct {
	// ID is the unique browser session identifier (e.g., "sess-abc123").
	ID string
	// MCPSessionID is the owning MCP connection identifier.
	MCPSessionID string
	// BrowserType is the browser engine (chromium, firefox, or webkit).
	BrowserType browser.BrowserType
	// Context is the Playwright browser context for this session.
	Context playwright.BrowserContext
	// Pages maps tab IDs to Playwright pages within this session.
	Pages map[string]playwright.Page
	// ActiveTabID is the currently active tab identifier.
	ActiveTabID string
	// ConsoleLogs is the circular buffer for captured console messages.
	ConsoleLogs *ConsoleLogBuffer
	// NetworkLogs is the circular buffer for captured network activity.
	NetworkLogs *NetworkLogBuffer
	// CreatedAt is the session creation timestamp.
	CreatedAt time.Time
	// LastAccess is the timestamp of the last activity in this session.
	LastAccess time.Time
	// Metadata holds additional session-specific data.
	Metadata map[string]any
	// ExtraHeaders are the HTTP headers the session's context adds to every
	// request. Tools that make requests outside the browser, such as fetch,
	// send them too.
	ExtraHeaders map[string]string
	// networkCleanups holds cleanup functions for each page's network logging.
	networkCleanups map[string]func()
	// temporary marks a session one tool call opens and closes. It counts
	// toward the manager's MaxTotal limit only.
	temporary bool
	// mu protects concurrent access to Pages, ActiveTabID, and LastAccess.
	mu sync.RWMutex
}

// ActivePage returns the currently active page in the session.
// Returns nil if no active page is set or if the active tab ID doesn't exist.
func (s *BrowserSession) ActivePage() playwright.Page {
	s.mu.RLock()
	defer s.mu.RUnlock()
	page := s.Pages[s.ActiveTabID]
	if page == nil {
		slog.Warn("no active page found", "sessionID", s.ID, "activeTabID", s.ActiveTabID)
	}
	return page
}

// ActivePageInfo returns the URL and title of the active page.
// This method safely captures page information while holding the session lock,
// preventing data races when the page might be closed concurrently.
// Returns empty strings if no active page exists or if page methods fail.
func (s *BrowserSession) ActivePageInfo() (url, title string) {
	s.mu.RLock()
	page := s.Pages[s.ActiveTabID]
	s.mu.RUnlock()

	if page == nil {
		return "", ""
	}

	// Capture URL and title - these methods are safe to call even on a closed page
	// (Playwright returns empty values rather than panicking)
	url = page.URL()
	title, _ = page.Title()
	return url, title
}

// UpdateLastAccess updates the LastAccess timestamp to the current time.
func (s *BrowserSession) UpdateLastAccess() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LastAccess = time.Now()
}

// LastAccessTime returns the LastAccess timestamp, read under the session's lock.
func (s *BrowserSession) LastAccessTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.LastAccess
}

// pageSnapshot returns the session's pages, copied under the session's lock.
func (s *BrowserSession) pageSnapshot() []playwright.Page {
	s.mu.RLock()
	defer s.mu.RUnlock()
	pages := make([]playwright.Page, 0, len(s.Pages))
	for _, page := range s.Pages {
		pages = append(pages, page)
	}
	return pages
}

// AddPage adds a new page to the session with the given tab ID.
// If a page with the same tab ID already exists, it will be replaced.
func (s *BrowserSession) AddPage(tabID string, page playwright.Page) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Pages[tabID] = page
	slog.Debug("page added to session", "sessionID", s.ID, "tabID", tabID)
}

// RemovePage removes a page from the session by tab ID.
// Returns the removed page, or nil if the tab ID didn't exist.
// Also cleans up any associated network logging event handlers.
func (s *BrowserSession) RemovePage(tabID string) playwright.Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, exists := s.Pages[tabID]
	if exists {
		delete(s.Pages, tabID)
		// Clean up network logging for this page
		if cleanup, ok := s.networkCleanups[tabID]; ok {
			cleanup()
			delete(s.networkCleanups, tabID)
		}
		slog.Debug("page removed from session", "sessionID", s.ID, "tabID", tabID)
	}
	return page
}

// GetPage retrieves a page by tab ID.
// Returns the page and true if found, or nil and false otherwise.
func (s *BrowserSession) GetPage(tabID string) (playwright.Page, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	page, exists := s.Pages[tabID]
	return page, exists
}

// SetActiveTab sets the active tab ID.
// Returns true if the tab ID exists in the Pages map, false otherwise.
func (s *BrowserSession) SetActiveTab(tabID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.Pages[tabID]; exists {
		s.ActiveTabID = tabID
		slog.Debug("active tab set", "sessionID", s.ID, "tabID", tabID)
		return true
	}
	slog.Warn("attempted to set non-existent tab as active", "sessionID", s.ID, "tabID", tabID)
	return false
}

// PageCount returns the number of pages in the session.
func (s *BrowserSession) PageCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.Pages)
}

// TabIDs returns a slice of all tab IDs in the session.
func (s *BrowserSession) TabIDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]string, 0, len(s.Pages))
	for id := range s.Pages {
		ids = append(ids, id)
	}
	return ids
}

// CleanupNetworkListeners calls and removes all network cleanup functions for the session.
// This should be called before closing the session to properly remove event listeners.
// Safe to call even if networkCleanups is nil or empty.
func (s *BrowserSession) CleanupNetworkListeners() {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := len(s.networkCleanups)
	for tabID, cleanup := range s.networkCleanups {
		if cleanup != nil {
			cleanup()
		}
		delete(s.networkCleanups, tabID)
	}
	if count > 0 {
		slog.Debug("network listeners cleaned up", "sessionID", s.ID, "count", count)
	}
}

// AddNetworkCleanup registers a cleanup function for network logging on a page.
// This should be called after SetupNetworkLogging when adding a new tab.
func (s *BrowserSession) AddNetworkCleanup(tabID string, cleanup func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.networkCleanups == nil {
		s.networkCleanups = make(map[string]func())
	}
	s.networkCleanups[tabID] = cleanup
}

// AddPageWithLogging adds a new page to the session with console and network logging
// automatically configured. This is the recommended method for adding new tabs/pages
// as it ensures all event handlers are properly attached.
// If a page with the same tab ID already exists, it will be replaced (and its cleanup
// functions will be called first).
func (s *BrowserSession) AddPageWithLogging(tabID string, page playwright.Page) {
	slog.Debug("adding page with logging", "sessionID", s.ID, "tabID", tabID)

	s.mu.Lock()
	defer s.mu.Unlock()

	// Clean up existing page if present
	if _, exists := s.Pages[tabID]; exists {
		slog.Debug("replacing existing page", "sessionID", s.ID, "tabID", tabID)
		if cleanup, ok := s.networkCleanups[tabID]; ok {
			cleanup()
			delete(s.networkCleanups, tabID)
		}
	}

	// Add the page
	s.Pages[tabID] = page

	// Attach console handler if buffer exists
	if s.ConsoleLogs != nil {
		AttachConsoleHandler(page, s.ConsoleLogs)
	}

	// Setup network logging if buffer exists
	if s.NetworkLogs != nil {
		cleanup := SetupNetworkLogging(page, s.NetworkLogs)
		if s.networkCleanups == nil {
			s.networkCleanups = make(map[string]func())
		}
		s.networkCleanups[tabID] = cleanup
	}
}
