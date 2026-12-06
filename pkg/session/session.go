package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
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

// newTabIDLocked returns an ID from generate that no tracked tab uses,
// generating again while the ID is taken. The caller holds the lock.
func (s *BrowserSession) newTabIDLocked(generate func() string) string {
	for {
		id := generate()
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
	// refusals records the targets the session's egress listener refused,
	// and the navigations that failed for them; nil without a listener.
	refusals *refusalRecord
	// egress is the session's listener on the egress proxy, which its
	// browser context sends every connection through; nil when the server
	// runs no proxy. It is closed when the session leaves the manager.
	egress *egress.Listener
	// tabOrder lists the open tab IDs, oldest first.
	tabOrder []string
	// tabOpeners maps a tab ID to the ID of the tab that opened it.
	tabOpeners map[string]string
	// tabWatches holds the agent actions running now. A tab opened while any
	// is running becomes the active tab.
	tabWatches map[*TabWatch]struct{}
	// tabCapWarned records that the MaxTabs warning has been logged.
	tabCapWarned bool
	// newTabsOpening counts the NewTab calls waiting on the browser for
	// their page. While any is, a page without an opener is never made the
	// active tab, since it may be one of theirs: the page event arrives
	// before NewPage returns, so nothing yet tells NewTab's page apart. The
	// cost falls on other tools: a popup opened without an opener, such as
	// a rel=noopener link, by an action running at the same moment is
	// tracked but neither made active nor claimed by the action's watch.
	newTabsOpening int
	// closingPastCap holds the pages pageOpened closed past MaxTabs while a
	// NewTab waited, so NewTab reports ErrTabLimit for its own page rather
	// than tracking a page that is closing. Cleared when no NewTab waits.
	closingPastCap map[playwright.Page]struct{}
	// titleReads holds the page title reads in flight, at most one per page.
	// A later read of a page's title waits on its read rather than starting
	// another, so reads do not pile up on a page that does not answer.
	titleReads map[playwright.Page]*titleRead
	// shownDocs holds each page's shown-document record, from the page's
	// first navigation response until it closes or leaves the session.
	shownDocs map[playwright.Page]*shownDocument
	// closingTabs counts, per tab ID, the CloseTab calls closing that tab
	// now. CloseTab refuses to close the last tab no other call is closing.
	closingTabs map[string]int
	// mu protects concurrent access to Pages, ActiveTabID, LastAccess,
	// titleReads, shownDocs, and the tab tracking fields.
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

// EndTabWatch ends w, if it is still running, and returns the ID and page of
// the last tab opened while it ran, or "" and nil when none was or that tab
// has closed since. Ending a watch again returns the same tab, so a caller
// that finds its watch already ended, as when a deadline ended it, still
// learns which tab the action opened.
func (s *BrowserSession) EndTabWatch(w *TabWatch) (string, playwright.Page) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tabWatches, w)
	if w.openedTabID == "" {
		return "", nil
	}
	page, ok := s.Pages[w.openedTabID]
	if !ok {
		return "", nil
	}
	return w.openedTabID, page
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
		if s.newTabsOpening > 0 {
			if s.closingPastCap == nil {
				s.closingPastCap = make(map[playwright.Page]struct{})
			}
			s.closingPastCap[page] = struct{}{}
		}
		s.mu.Unlock()
		s.closeTabPastCap(page)
		return
	}

	tabID := s.newTabIDLocked(generateTabID)
	s.addPageWithLoggingLocked(tabID, page)
	if openerID, ok := s.tabIDForLocked(opener); ok {
		if s.tabOpeners == nil {
			s.tabOpeners = make(map[string]string)
		}
		s.tabOpeners[tabID] = openerID
	}
	// A page NewTab opens has no opener and must not become active, even
	// while an action's watch runs.
	activate := len(s.tabWatches) > 0 && (opener != nil || s.newTabsOpening == 0)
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

// ErrTabLimit is returned by NewTab when the session already tracks MaxTabs
// tabs.
var ErrTabLimit = fmt.Errorf("the session already has its limit of %d tabs", MaxTabs)

// errNoContext is returned by NewTab for a session without a browser context.
var errNoContext = errors.New("session has no browser context")

// NewTab opens a new, blank tab in the session's context and returns its tab
// ID and page. The tab is tracked like any page the context opens, but never
// becomes the active tab. NewTab returns ErrTabLimit, without opening a page,
// when the session's tracked tabs and the NewTab calls still opening theirs
// reach MaxTabs, or when other tabs fill the session while the page opens,
// closing the page then.
//
// Opening the page waits for the browser, so it runs on its own goroutine and
// NewTab returns ctx's error as soon as ctx ends; a page that opens after that
// is closed in the background.
func (s *BrowserSession) NewTab(ctx context.Context) (string, playwright.Page, error) {
	if s.Context == nil {
		return "", nil, errNoContext
	}
	s.mu.Lock()
	// Counting the opens in flight keeps concurrent calls from each opening
	// a page the cap would only close again.
	if len(s.Pages)+s.newTabsOpening >= MaxTabs {
		s.mu.Unlock()
		return "", nil, ErrTabLimit
	}
	s.newTabsOpening++
	s.mu.Unlock()

	type opened struct {
		page    playwright.Page
		err     error
		pastCap bool
	}
	done := make(chan opened, 1)
	go func() {
		page, err := s.Context.NewPage()
		// playwright-go delivers the context's page event, and so runs
		// pageOpened, before NewPage returns, so the page is tracked, or
		// closed past the cap, by now.
		s.mu.Lock()
		_, pastCap := s.closingPastCap[page]
		delete(s.closingPastCap, page)
		s.newTabsOpening--
		if s.newTabsOpening == 0 {
			s.closingPastCap = nil
		}
		s.mu.Unlock()
		done <- opened{page, err, pastCap}
	}()

	var page playwright.Page
	select {
	case r := <-done:
		if r.err != nil {
			return "", nil, fmt.Errorf("failed to open a new tab: %w", r.err)
		}
		if r.pastCap {
			return "", nil, ErrTabLimit
		}
		page = r.page
	case <-ctx.Done():
		slog.Warn("abandoned new tab: the call's deadline passed before the browser opened the page; closing it in the background",
			"sessionID", LogID(s.ID), "error", ctx.Err())
		go func() {
			if r := <-done; r.page != nil {
				_ = r.page.Close()
			}
		}()
		return "", nil, fmt.Errorf("failed to open a new tab: %w", ctx.Err())
	}

	s.mu.Lock()
	tabID, tracked := s.tabIDForLocked(page)
	if tracked {
		s.mu.Unlock()
		return tabID, page, nil
	}
	// The page event has not tracked the page: it was closed past the cap,
	// or it has not been seen, so track the page here.
	if s.atTabCapLocked() {
		s.mu.Unlock()
		s.closeTabPastCap(page)
		return "", nil, ErrTabLimit
	}
	tabID = s.newTabIDLocked(generateTabID)
	s.addPageWithLoggingLocked(tabID, page)
	s.mu.Unlock()

	page.OnClose(func(playwright.Page) { s.pageClosed(tabID) })
	// A close before the handler was registered would leave the tab tracked.
	if page.IsClosed() {
		s.pageClosed(tabID)
	}
	slog.Debug("new tab tracked", "sessionID", LogID(s.ID), "tabID", tabID, "active", false)
	return tabID, page, nil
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
// opened tab, passing over tabs a CloseTab call is still closing unless every
// remaining tab is; with no tabs left the session has no active page.
func (s *BrowserSession) pageClosed(tabID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pageClosedLocked(tabID)
}

// pageClosedLocked is pageClosed for callers that hold the write lock.
func (s *BrowserSession) pageClosedLocked(tabID string) {
	if _, tracked := s.Pages[tabID]; !tracked {
		return
	}
	opener := s.tabOpeners[tabID]
	s.removePageLocked(tabID)
	if s.ActiveTabID != tabID {
		return
	}
	s.ActiveTabID = s.successorTabLocked(opener)
	slog.Debug("active tab closed", "sessionID", LogID(s.ID), "closedTabID", tabID, "activeTabID", s.ActiveTabID)
}

// successorTabLocked picks the tab that becomes active when the active tab
// closes: opener if still open, and otherwise the most recently opened tab.
// A tab a CloseTab call is still closing is passed over, since it is about to
// go, unless every remaining tab is closing. It returns "" when no tab is
// left. The caller holds the lock.
func (s *BrowserSession) successorTabLocked(opener string) string {
	for _, skipClosing := range []bool{true, false} {
		usable := func(id string) bool { return !skipClosing || s.closingTabs[id] == 0 }
		if s.Pages[opener] != nil && usable(opener) {
			return opener
		}
		for i := len(s.tabOrder) - 1; i >= 0; i-- {
			if usable(s.tabOrder[i]) {
				return s.tabOrder[i]
			}
		}
	}
	return ""
}

// RemoveTab stops tracking tabID as its close event would: when it was the
// active tab, the tab that opened it, or else the most recently opened tab,
// becomes active, as pageClosed chooses. Use it rather than RemovePage for a
// tab that is being closed, since the close event then finds the tab gone and
// does nothing.
func (s *BrowserSession) RemoveTab(tabID string) {
	s.pageClosed(tabID)
}

// ErrTabNotOpen is returned by CloseTab for a tab ID the session does not
// track.
var ErrTabNotOpen = errors.New("the tab is not open in this session")

// ErrLastTab is returned by CloseTab for the session's last open tab.
var ErrLastTab = errors.New("the tab is the session's last open tab")

// CloseTab closes tabID's page and stops tracking it as its close event
// would: when it was the active tab, the tab that opened it, or else the most
// recently opened tab, becomes active, passing over tabs other calls are
// still closing. It returns the tab that is active after
// the close when the closed tab was the active one, and otherwise "", and the
// number of tabs still open.
//
// CloseTab returns ErrTabNotOpen for a tab the session does not track, and
// ErrLastTab, closing nothing, when every other open tab is being closed by
// another CloseTab call, so concurrent calls never close the last tab.
//
// Closing waits for the browser, so it runs on its own goroutine and CloseTab
// returns ctx's error as soon as ctx ends. The tab stays tracked until the
// close finishes in the background, and counts as closing until then.
func (s *BrowserSession) CloseTab(ctx context.Context, tabID string) (activeTabID string, remaining int, err error) {
	s.mu.Lock()
	page, open := s.Pages[tabID]
	if !open {
		s.mu.Unlock()
		return "", 0, ErrTabNotOpen
	}
	if s.closingTabs[tabID] == 0 && s.openTabsNotClosingLocked() <= 1 {
		s.mu.Unlock()
		return "", 0, ErrLastTab
	}
	if s.closingTabs == nil {
		s.closingTabs = make(map[string]int)
	}
	s.closingTabs[tabID]++
	wasActive := s.ActiveTabID == tabID
	s.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- page.Close() }()

	select {
	case err = <-done:
	case <-ctx.Done():
		slog.Warn("tab close abandoned: the call's deadline passed before the browser closed the page; finishing it in the background",
			"sessionID", LogID(s.ID), "tabID", tabID, "error", ctx.Err())
		go func() {
			err := <-done
			s.closeTabFinished(tabID, page, err)
		}()
		return "", 0, fmt.Errorf("failed to close the tab: %w", ctx.Err())
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	wasActive = wasActive || s.ActiveTabID == tabID
	if !s.closeTabFinishedLocked(tabID, page, err) {
		return "", 0, fmt.Errorf("failed to close the tab: %w", err)
	}
	if wasActive {
		activeTabID = s.ActiveTabID
	}
	return activeTabID, len(s.Pages), nil
}

// closeTabFinished is closeTabFinishedLocked for callers without the lock.
func (s *BrowserSession) closeTabFinished(tabID string, page playwright.Page, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeTabFinishedLocked(tabID, page, err)
}

// closeTabFinishedLocked ends a CloseTab call's claim on tabID once page.Close
// returned err, and stops tracking the tab when the page closed: Close
// returned no error, or the page reports itself closed, as one that closed
// first does. It reports whether the page closed. The caller holds the write
// lock.
func (s *BrowserSession) closeTabFinishedLocked(tabID string, page playwright.Page, err error) bool {
	if s.closingTabs[tabID]--; s.closingTabs[tabID] <= 0 {
		delete(s.closingTabs, tabID)
	}
	if err != nil && !page.IsClosed() {
		slog.Debug("failed to close tab", "sessionID", LogID(s.ID), "tabID", tabID, "error", err)
		return false
	}
	// The close event may have untracked the tab already; then this does
	// nothing.
	s.pageClosedLocked(tabID)
	return true
}

// openTabsNotClosingLocked counts the tracked tabs no CloseTab call is
// closing. The caller holds the lock.
func (s *BrowserSession) openTabsNotClosingLocked() int {
	n := 0
	for id := range s.Pages {
		if s.closingTabs[id] == 0 {
			n++
		}
	}
	return n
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
// The title read joins the page's read in flight, if any, and finishes in the
// background.
func (s *BrowserSession) activePageInfo(ctx context.Context, wait time.Duration) (url, title string) {
	s.mu.Lock()
	page := s.Pages[s.ActiveTabID]
	if page == nil {
		s.mu.Unlock()
		return "", ""
	}
	read := s.titleReadLocked(page)
	s.mu.Unlock()

	return page.URL(), waitTitles(ctx, wait, []*titleRead{read})[0]
}

// TabPageInfo returns the URL and title of the tab tabID, bounded in time as
// ListPages is: the title is left empty when ctx ends or wait passes before
// the page gives it. ok is false when the session does not track the tab.
func (s *BrowserSession) TabPageInfo(ctx context.Context, tabID string, wait time.Duration) (url, title string, ok bool) {
	s.mu.Lock()
	page := s.Pages[tabID]
	if page == nil {
		s.mu.Unlock()
		return "", "", false
	}
	read := s.titleReadLocked(page)
	s.mu.Unlock()

	return page.URL(), waitTitles(ctx, wait, []*titleRead{read})[0], true
}

// titleReadLocked returns page's title read in flight, starting one when none
// is. The caller holds the write lock.
func (s *BrowserSession) titleReadLocked(page playwright.Page) *titleRead {
	if read := s.titleReads[page]; read != nil {
		return read
	}
	read := &titleRead{page: page, done: make(chan struct{})}
	if s.titleReads == nil {
		s.titleReads = make(map[playwright.Page]*titleRead)
	}
	s.titleReads[page] = read
	go s.readTitle(read)
	return read
}

// readTitle runs read's page.Title call and clears it from the session. A
// title that cannot be read is empty.
func (s *BrowserSession) readTitle(read *titleRead) {
	if title, err := read.page.Title(); err == nil {
		read.title = title
	}
	s.mu.Lock()
	if s.titleReads[read.page] == read {
		delete(s.titleReads, read.page)
	}
	s.mu.Unlock()
	close(read.done)
}

// waitTitles waits for reads until each is done, ctx ends, or wait passes,
// and returns their titles in order. A title not read by then, or whose read
// is nil, is empty.
func waitTitles(ctx context.Context, wait time.Duration, reads []*titleRead) []string {
	titles := make([]string, len(reads))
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
				titles[i] = read.title
				continue
			case <-ctx.Done():
			case <-timer.C:
			}
			expired = true
		}
		// Past the bound, take only a title already read.
		select {
		case <-read.done:
			titles[i] = read.title
		default:
		}
	}
	return titles
}

// TakeRefusedNavigation reports why a main-frame navigation of page failed
// since the last call because the egress proxy refused its target or could
// not connect to it, egress.ReasonNone when none did, and forgets it. For
// egress.ReasonConnect the string is the reason to report, "could not connect to
// <host>:<port>: <cause>". A tool calls it before a navigation, to clear an
// old refusal, and after the navigation fails, to tell a refusal from any
// other failure. It is always egress.ReasonNone for a session without an
// egress listener.
func (s *BrowserSession) TakeRefusedNavigation(page playwright.Page) (egress.Reason, string) {
	if s.refusals == nil {
		return egress.ReasonNone, ""
	}
	return s.refusals.takeRefusedNavigation(page)
}

// AwaitRefusedNavigation waits until the browser has finished a main-frame
// navigation of page that failed because the egress proxy refused its target
// or could not connect to it. Chromium commits its error page, and Firefox an
// error page at the failed URL, a few tens of milliseconds after page.Goto
// returns the failure, and a navigation sent before that commit is
// interrupted by it. It returns at once when no such navigation awaits its
// commit, as always on WebKit, which commits none, and for a session without
// an egress listener; otherwise when the commit comes, ctx ends, or a bound
// of 2 seconds passes. A tool calls it before a navigation, and after one
// fails, so it returns once the browser has finished it.
func (s *BrowserSession) AwaitRefusedNavigation(ctx context.Context, page playwright.Page) {
	if s.refusals == nil {
		return
	}
	s.refusals.awaitRefusedNavigation(ctx, page)
}

// closeEgress closes the session's egress listener and its connections, open
// tunnels included, and its refusal record, so a connection the proxy is
// still refusing adds nothing to the session's network log once it returns.
func (s *BrowserSession) closeEgress() {
	if s.egress != nil {
		s.egress.Close()
	}
	if s.refusals != nil {
		s.refusals.close()
	}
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
// left empty, as is one that cannot be read. Each read joins the page's read
// in flight, if any, and finishes in the background.
func (s *BrowserSession) ListPages(ctx context.Context, wait time.Duration) []TabInfo {
	s.mu.Lock()
	ids := s.orderedTabIDsLocked()
	infos := make([]TabInfo, len(ids))
	pages := make([]playwright.Page, len(ids))
	reads := make([]*titleRead, len(ids))
	for i, id := range ids {
		infos[i] = TabInfo{TabID: id, IsActive: id == s.ActiveTabID}
		pages[i] = s.Pages[id]
		if pages[i] != nil {
			reads[i] = s.titleReadLocked(pages[i])
		}
	}
	s.mu.Unlock()

	for i, page := range pages {
		if page != nil {
			infos[i].URL = page.URL()
		}
	}
	for i, title := range waitTitles(ctx, wait, reads) {
		infos[i].Title = title
	}
	return infos
}

// orderedTabIDsLocked returns the tracked tab IDs in tab order, then any
// tracked tab missing from the order, sorted by ID. The caller holds the lock.
func (s *BrowserSession) orderedTabIDsLocked() []string {
	ids := make([]string, 0, len(s.Pages))
	for _, id := range s.tabOrder {
		if _, ok := s.Pages[id]; ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == len(s.Pages) {
		return ids
	}
	var unordered []string
	for id := range s.Pages {
		if !slices.Contains(s.tabOrder, id) {
			unordered = append(unordered, id)
		}
	}
	slices.Sort(unordered)
	return append(ids, unordered...)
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
