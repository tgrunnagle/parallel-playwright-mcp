package session

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// MaxTabs caps the tabs a session tracks. A page opened past it is closed at
// once and never tracked.
const MaxTabs = 20

// tabIDPrefix starts every tab ID.
const tabIDPrefix = "tab-"

// tabIDLength is the number of random characters after tabIDPrefix.
const tabIDLength = 8

// generateTabID returns a tab ID: tabIDPrefix and tabIDLength lowercase hex
// characters from a random UUID. A tab ID needs to be unique only within its
// session, and it grants nothing; the session ID is the handle.
func generateTabID() string {
	id := strings.ReplaceAll(uuid.New().String(), "-", "")
	return tabIDPrefix + id[:tabIDLength]
}

// newTabIDLocked returns a generated tab ID that no tracked tab uses. The
// caller holds the lock.
func (s *BrowserSession) newTabIDLocked() string {
	for {
		id := generateTabID()
		if _, taken := s.Pages[id]; !taken {
			return id
		}
	}
}

// TabInfo describes one tab of a session.
type TabInfo struct {
	// TabID is the tab's identifier within the session.
	TabID string `json:"tabId"`
	// URL is the page's current URL.
	URL string `json:"url"`
	// Title is the page's title, or empty when it could not be read.
	Title string `json:"title"`
	// IsActive reports whether the tab is the session's active tab.
	IsActive bool `json:"isActive"`
}

// BrowserSession represents an isolated browser session, reached by its ID.
// Each session contains a Playwright browser context with one or more pages (tabs).
type BrowserSession struct {
	// ID is the session handle: "sess-" and a random UUID. With auth off,
	// holding it is the only authority needed to use or close the session;
	// with ownership enforced, it works only for Owner.
	ID string
	// Owner is the principal whose request created the session. It is the
	// zero Principal when auth is off.
	Owner auth.Principal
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
	// temporary marks a session a single tool call opens and closes; it is
	// never listed.
	temporary bool
	// networkCleanups holds cleanup functions for each page's network logging.
	networkCleanups map[string]func()
	// guard applies the manager's HostPolicy to the session's requests; nil
	// when there is none.
	guard *hostGuard
	// tabOrder lists the open tab IDs, oldest first.
	tabOrder []string
	// tabOpeners maps a tab ID to the ID of the tab that opened it.
	tabOpeners map[string]string
	// tabWatches holds the agent actions running now. A tab opened while any
	// is running becomes the active tab.
	tabWatches map[*TabWatch]struct{}
	// tabCapWarned records that the MaxTabs warning has been logged.
	tabCapWarned bool
	// titleRead is the activePageInfo title read in flight, or nil when none
	// is. Later reads wait on it rather than starting another.
	titleRead *titleRead
	// tabTitleReads holds the ListPages title reads in flight, at most one
	// per page. A later listing waits on a page's read rather than starting
	// another, so reads do not pile up on a page that does not answer.
	tabTitleReads map[playwright.Page]*titleRead
	// shownDocs holds each page's shown-document record, from the page's
	// first navigation response until it closes or leaves the session.
	shownDocs map[playwright.Page]*shownDocument
	// mu protects concurrent access to Pages, ActiveTabID, LastAccess,
	// titleRead, tabTitleReads, shownDocs, and the tab tracking fields.
	mu sync.RWMutex
}

// TabWatch marks an agent action that is running, from WatchTabs until
// EndTabWatch. A tab opened in that window becomes the session's active tab.
type TabWatch struct {
	// page is the page the action runs on. A tab that page opens belongs to
	// this action rather than to another one running at the same time.
	page playwright.Page
	// openedTabID is the last tab the action opened. It stops changing once
	// the watch ends.
	openedTabID string
}

// WatchTabs starts a watch for tabs an agent action on page opens. Until
// EndTabWatch, a page the context opens becomes the active tab; at any other
// time a new page is tracked but leaves the active tab alone, so a page script
// cannot change what the next tool reads.
func (s *BrowserSession) WatchTabs(page playwright.Page) *TabWatch {
	w := &TabWatch{page: page}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tabWatches == nil {
		s.tabWatches = make(map[*TabWatch]struct{})
	}
	s.tabWatches[w] = struct{}{}
	return w
}

// EndTabWatch ends w, if it is still running, and returns the page of the
// last tab opened while it ran, or nil when none was or that tab has closed
// since. Ending a watch again returns the same tab, so a caller that finds its
// watch already ended, as when a deadline ended it, still learns which tab the
// action opened.
func (s *BrowserSession) EndTabWatch(w *TabWatch) playwright.Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tabWatches, w)
	if w.openedTabID == "" {
		return nil
	}
	return s.Pages[w.openedTabID]
}

// WatchingTabs reports whether any action's tab watch is running.
func (s *BrowserSession) WatchingTabs() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.tabWatches) > 0
}

// trackTabs starts tracking the context's tabs: initialTabID, already in
// Pages, and every page the context opens later. Call it once, after the
// session holds its first page.
func (s *BrowserSession) trackTabs(initialTabID string, initial playwright.Page) {
	s.mu.Lock()
	if !slices.Contains(s.tabOrder, initialTabID) {
		s.tabOrder = append(s.tabOrder, initialTabID)
	}
	s.mu.Unlock()
	initial.OnClose(func(playwright.Page) { s.pageClosed(initialTabID) })

	// The browser sends console and network events only to subscribers, and
	// a new tab's own subscription, sent when its logging handlers attach,
	// reaches the browser after the tab has started loading, so its first
	// messages and requests would be lost. Subscribing the context covers
	// every tab from its creation. playwright-go hands each event to the
	// page's own handlers as well, so these listeners do nothing themselves,
	// except the response listener, which records each tab's shown document.
	s.Context.OnConsole(func(playwright.ConsoleMessage) {})
	s.Context.OnRequest(func(playwright.Request) {})
	s.Context.OnResponse(s.responseReceived)
	s.Context.OnRequestFailed(func(playwright.Request) {})

	s.Context.OnPage(s.pageOpened)
}

// pageOpened tracks a page the context opened, through target="_blank",
// window.open, or anything else. playwright-go calls it on its event dispatch
// goroutine, so it only records the page and never waits on the browser: a
// call that waited for a reply would stall every event, that reply included.
func (s *BrowserSession) pageOpened(page playwright.Page) {
	// Opener reads the page's initializer; it does not call the browser.
	opener, _ := page.Opener()

	s.mu.Lock()
	if _, tracked := s.tabIDForLocked(page); tracked {
		s.mu.Unlock()
		return
	}
	if s.atTabCapLocked() {
		s.mu.Unlock()
		s.closeTabPastCap(page)
		return
	}

	tabID := s.newTabIDLocked()
	s.addPageWithLoggingLocked(tabID, page)
	if openerID, ok := s.tabIDForLocked(opener); ok {
		if s.tabOpeners == nil {
			s.tabOpeners = make(map[string]string)
		}
		s.tabOpeners[tabID] = openerID
	}
	activate := len(s.tabWatches) > 0
	if activate {
		s.ActiveTabID = tabID
		s.claimTabLocked(tabID, opener)
	}
	tabCount := len(s.Pages)
	s.mu.Unlock()

	// The close event cannot arrive before this handler returns, since both
	// run on the dispatch goroutine.
	page.OnClose(func(playwright.Page) { s.pageClosed(tabID) })
	slog.Debug("new tab tracked", "sessionID", LogID(s.ID), "tabID", tabID, "active", activate, "tabCount", tabCount)
}

// tabIDForLocked returns the tab ID tracking page. The caller holds the lock.
func (s *BrowserSession) tabIDForLocked(page playwright.Page) (string, bool) {
	if page == nil {
		return "", false
	}
	for id, tracked := range s.Pages {
		if tracked == page {
			return id, true
		}
	}
	return "", false
}

// atTabCapLocked reports whether the session tracks MaxTabs tabs, and logs
// the first time it does. The caller holds the write lock.
func (s *BrowserSession) atTabCapLocked() bool {
	if len(s.Pages) < MaxTabs {
		return false
	}
	if !s.tabCapWarned {
		s.tabCapWarned = true
		slog.Warn("session tab limit reached; closing tabs opened past it", "sessionID", LogID(s.ID), "maxTabs", MaxTabs)
	}
	return true
}

// closeTabPastCap closes a page opened past MaxTabs. Close waits for the
// browser, so it runs on its own goroutine, off the dispatch goroutine.
func (s *BrowserSession) closeTabPastCap(page playwright.Page) {
	go func() {
		if err := page.Close(); err != nil {
			slog.Debug("failed to close tab opened past the limit", "sessionID", LogID(s.ID), "error", err)
		}
	}()
}

// claimTabLocked records tabID as the tab the running actions opened. A tab
// opened by the page an action runs on belongs to that action alone, so two
// actions running at once on one session do not both claim it. When no
// action runs on the opener, as when the page was opened without one, every
// running action claims it. The caller holds the write lock.
func (s *BrowserSession) claimTabLocked(tabID string, opener playwright.Page) {
	claimed := false
	if opener != nil {
		for w := range s.tabWatches {
			if w.page == opener {
				w.openedTabID = tabID
				claimed = true
			}
		}
	}
	if claimed {
		return
	}
	for w := range s.tabWatches {
		w.openedTabID = tabID
	}
}

// pageClosed stops tracking a closed tab. When it was the active tab, the tab
// that opened it becomes active if still open, and otherwise the most recently
// opened tab; with no tabs left the session has no active page.
func (s *BrowserSession) pageClosed(tabID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, tracked := s.Pages[tabID]; !tracked {
		return
	}
	opener := s.tabOpeners[tabID]
	s.removePageLocked(tabID)
	if s.ActiveTabID != tabID {
		return
	}
	switch {
	case s.Pages[opener] != nil:
		s.ActiveTabID = opener
	case len(s.tabOrder) > 0:
		s.ActiveTabID = s.tabOrder[len(s.tabOrder)-1]
	default:
		s.ActiveTabID = ""
	}
	slog.Debug("active tab closed", "sessionID", LogID(s.ID), "closedTabID", tabID, "activeTabID", s.ActiveTabID)
}

// ActivePage returns the currently active page in the session.
// Returns nil if no active page is set or if the active tab ID doesn't exist.
func (s *BrowserSession) ActivePage() playwright.Page {
	s.mu.RLock()
	defer s.mu.RUnlock()
	page := s.Pages[s.ActiveTabID]
	if page == nil {
		slog.Warn("no active page found", "sessionID", LogID(s.ID), "activeTabID", s.ActiveTabID)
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

// titleRead is one page.Title call running in the background. title is set
// before done is closed.
type titleRead struct {
	page  playwright.Page
	done  chan struct{}
	title string
}

// activePageInfo is ActivePageInfo bounded in time. The URL is read locally
// and never blocks; the title is evaluated in the page, which waits for the
// page's main thread, so it is left empty when ctx ends or wait passes first.
// The title read finishes in the background, and a session has at most one
// in flight: a later call waits on that read, or, when the active tab has
// changed since it started, leaves the title empty.
func (s *BrowserSession) activePageInfo(ctx context.Context, wait time.Duration) (url, title string) {
	s.mu.Lock()
	page := s.Pages[s.ActiveTabID]
	if page == nil {
		s.mu.Unlock()
		return "", ""
	}
	read := s.titleRead
	if read == nil {
		read = &titleRead{page: page, done: make(chan struct{})}
		s.titleRead = read
		go s.readTitle(read)
	}
	s.mu.Unlock()

	url = page.URL()
	if read.page != page {
		return url, ""
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-read.done:
		title = read.title
	case <-ctx.Done():
	case <-timer.C:
	}
	return url, title
}

// readTitle runs read's page.Title call and clears it from the session.
func (s *BrowserSession) readTitle(read *titleRead) {
	read.title, _ = read.page.Title()
	s.mu.Lock()
	if s.titleRead == read {
		s.titleRead = nil
	}
	s.mu.Unlock()
	close(read.done)
}

// TakeRefusedNavigation reports why the session's host policy aborted a
// main-frame navigation of page since the last call, NotRefused when it did
// not, and forgets it. A tool calls it before a navigation, to clear an old
// refusal, and after the navigation fails, to tell a refusal from any other
// failure. It is always NotRefused for a session without a host policy.
func (s *BrowserSession) TakeRefusedNavigation(page playwright.Page) Refusal {
	if s.guard == nil {
		return NotRefused
	}
	return s.guard.takeRefusedNavigation(page)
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
	if s.Pages == nil {
		s.Pages = make(map[string]playwright.Page)
	}
	if _, exists := s.Pages[tabID]; !exists {
		s.tabOrder = append(s.tabOrder, tabID)
	}
	s.Pages[tabID] = page
	slog.Debug("page added to session", "sessionID", LogID(s.ID), "tabID", tabID)
}

// RemovePage removes a page from the session by tab ID.
// Returns the removed page, or nil if the tab ID didn't exist.
// Also cleans up any associated network logging event handlers.
func (s *BrowserSession) RemovePage(tabID string) playwright.Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removePageLocked(tabID)
}

// removePageLocked is RemovePage for callers that hold the write lock. It also
// drops the tab from the tab order and the opener map.
func (s *BrowserSession) removePageLocked(tabID string) playwright.Page {
	page, exists := s.Pages[tabID]
	if exists {
		delete(s.Pages, tabID)
		// Clean up network logging for this page
		if cleanup, ok := s.networkCleanups[tabID]; ok {
			cleanup()
			delete(s.networkCleanups, tabID)
		}
		delete(s.shownDocs, page)
		slog.Debug("page removed from session", "sessionID", LogID(s.ID), "tabID", tabID)
	}
	s.tabOrder = slices.DeleteFunc(s.tabOrder, func(id string) bool { return id == tabID })
	delete(s.tabOpeners, tabID)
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
		slog.Debug("active tab set", "sessionID", LogID(s.ID), "tabID", tabID)
		return true
	}
	slog.Warn("attempted to set non-existent tab as active", "sessionID", LogID(s.ID), "tabID", tabID)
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

// ListPages describes the session's tabs, oldest first. A tab added without a
// place in the tab order, as by setting Pages directly, follows the rest in
// tab ID order.
//
// The URL is read locally and never blocks. Titles are evaluated in the pages,
// which wait for each page's main thread, so they are read after the lock is
// released, all at once, and a title not read when ctx ends or wait passes is
// left empty, as is one that cannot be read. A page has at most one title read
// in flight: a later listing waits on it rather than starting another, and a
// read left behind finishes in the background.
func (s *BrowserSession) ListPages(ctx context.Context, wait time.Duration) []TabInfo {
	type tab struct {
		id   string
		page playwright.Page
	}
	s.mu.Lock()
	tabs := make([]tab, 0, len(s.Pages))
	for _, id := range s.tabOrder {
		if page, ok := s.Pages[id]; ok {
			tabs = append(tabs, tab{id, page})
		}
	}
	if len(tabs) < len(s.Pages) {
		var unordered []string
		for id := range s.Pages {
			if !slices.Contains(s.tabOrder, id) {
				unordered = append(unordered, id)
			}
		}
		slices.Sort(unordered)
		for _, id := range unordered {
			tabs = append(tabs, tab{id, s.Pages[id]})
		}
	}
	infos := make([]TabInfo, len(tabs))
	reads := make([]*titleRead, len(tabs))
	for i, t := range tabs {
		infos[i] = TabInfo{TabID: t.id, IsActive: t.id == s.ActiveTabID}
		if t.page == nil {
			continue
		}
		read := s.tabTitleReads[t.page]
		if read == nil {
			read = &titleRead{page: t.page, done: make(chan struct{})}
			if s.tabTitleReads == nil {
				s.tabTitleReads = make(map[playwright.Page]*titleRead)
			}
			s.tabTitleReads[t.page] = read
			go s.readTabTitle(read)
		}
		reads[i] = read
	}
	s.mu.Unlock()

	for i, t := range tabs {
		if t.page != nil {
			infos[i].URL = t.page.URL()
		}
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	expired := false
	for i, read := range reads {
		if read == nil {
			continue
		}
		if !expired {
			select {
			case <-read.done:
				infos[i].Title = read.title
				continue
			case <-ctx.Done():
			case <-timer.C:
			}
			expired = true
		}
		// Past the bound, take only a title already read.
		select {
		case <-read.done:
			infos[i].Title = read.title
		default:
		}
	}
	return infos
}

// readTabTitle runs read's page.Title call for ListPages and clears it from
// the session. A title that cannot be read is empty.
func (s *BrowserSession) readTabTitle(read *titleRead) {
	title, err := read.page.Title()
	if err == nil {
		read.title = title
	}
	s.mu.Lock()
	if s.tabTitleReads[read.page] == read {
		delete(s.tabTitleReads, read.page)
	}
	s.mu.Unlock()
	close(read.done)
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
		slog.Debug("network listeners cleaned up", "sessionID", LogID(s.ID), "count", count)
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
	slog.Debug("adding page with logging", "sessionID", LogID(s.ID), "tabID", tabID)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.addPageWithLoggingLocked(tabID, page)
}

// addPageWithLoggingLocked is AddPageWithLogging for callers that hold the
// write lock. It records a new tab ID as the most recently opened tab.
func (s *BrowserSession) addPageWithLoggingLocked(tabID string, page playwright.Page) {
	if s.Pages == nil {
		s.Pages = make(map[string]playwright.Page)
	}
	// Clean up existing page if present
	if _, exists := s.Pages[tabID]; !exists {
		s.tabOrder = append(s.tabOrder, tabID)
	} else {
		slog.Debug("replacing existing page", "sessionID", LogID(s.ID), "tabID", tabID)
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
