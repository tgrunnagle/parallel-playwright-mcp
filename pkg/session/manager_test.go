package session

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// mockBrowserContext is a mock implementation of playwright.BrowserContext for testing.
type mockBrowserContext struct {
	playwright.BrowserContext
	pages       []playwright.Page
	closed      bool
	closeErr    error
	newPageErr  error
	newPageFunc func() (playwright.Page, error)
	// routeErr is returned by Route; route holds the last handler registered.
	routeErr error
	route    func(playwright.Route)
	// pageHandlers holds the handlers registered with OnPage.
	pageHandlers []func(playwright.Page)
	// browser is returned by Browser; nil by default.
	browser playwright.Browser
}

func (m *mockBrowserContext) Browser() playwright.Browser {
	return m.browser
}

func (m *mockBrowserContext) OnPage(fn func(playwright.Page)) {
	m.pageHandlers = append(m.pageHandlers, fn)
}

// The context-level logging subscriptions do nothing in the mock.
func (m *mockBrowserContext) OnConsole(func(playwright.ConsoleMessage)) {}
func (m *mockBrowserContext) OnRequest(func(playwright.Request))        {}
func (m *mockBrowserContext) OnResponse(func(playwright.Response))      {}
func (m *mockBrowserContext) OnRequestFailed(func(playwright.Request))  {}

// openPage fires the context's page event for page, as a popup would.
func (m *mockBrowserContext) openPage(page playwright.Page) {
	for _, h := range m.pageHandlers {
		h(page)
	}
}

func (m *mockBrowserContext) Route(url any, handler func(playwright.Route), times ...int) error {
	if m.routeErr != nil {
		return m.routeErr
	}
	m.route = handler
	return nil
}

func (m *mockBrowserContext) NewPage() (playwright.Page, error) {
	if m.newPageFunc != nil {
		return m.newPageFunc()
	}
	if m.newPageErr != nil {
		return nil, m.newPageErr
	}
	page := &mockPage{}
	m.pages = append(m.pages, page)
	return page, nil
}

func (m *mockBrowserContext) Close(options ...playwright.BrowserContextCloseOptions) error {
	m.closed = true
	return m.closeErr
}

// mockPage is a mock implementation of playwright.Page for testing.
type mockPage struct {
	playwright.Page
	url             string
	title           string
	titleErr        error
	closed          bool
	closeErr        error
	consoleHandlers []func(playwright.ConsoleMessage)
	// closeHandlers holds the handlers registered with OnClose.
	closeHandlers []func(playwright.Page)
	// opener is the page Opener returns.
	opener playwright.Page
	// closeCalls receives a value each time Close is called, when non-nil.
	closeCalls chan struct{}
	// titleBlock, when non-nil, makes Title wait until it is closed, as a
	// page busy running script does.
	titleBlock chan struct{}
	// titleCalls counts Title calls.
	titleCalls atomic.Int32
}

func (m *mockPage) OnClose(fn func(playwright.Page)) {
	m.closeHandlers = append(m.closeHandlers, fn)
}

// IsClosed reports whether Close was called, or the test marked the page closed.
func (m *mockPage) IsClosed() bool {
	return m.closed
}

func (m *mockPage) Opener() (playwright.Page, error) {
	return m.opener, nil
}

// fireClose fires the page's close event, as the browser does when it closes.
func (m *mockPage) fireClose() {
	for _, h := range m.closeHandlers {
		h(m)
	}
}

func (m *mockPage) URL() string {
	return m.url
}

func (m *mockPage) Title() (string, error) {
	m.titleCalls.Add(1)
	if m.titleBlock != nil {
		<-m.titleBlock
	}
	return m.title, m.titleErr
}

func (m *mockPage) Close(options ...playwright.PageCloseOptions) error {
	m.closed = true
	if m.closeCalls != nil {
		m.closeCalls <- struct{}{}
	}
	return m.closeErr
}

func (m *mockPage) On(event string, handler interface{}) {
	if event == "console" {
		if h, ok := handler.(func(playwright.ConsoleMessage)); ok {
			m.consoleHandlers = append(m.consoleHandlers, h)
		}
	}
	// Network events are handled but not stored (for simplicity in these tests)
}

func (m *mockPage) RemoveListener(event string, handler interface{}) {
	// No-op for mock - just prevents panic when cleanup is called
}

// simulateConsoleMessage simulates a console message being emitted for testing.
func (m *mockPage) simulateConsoleMessage(msg playwright.ConsoleMessage) {
	for _, h := range m.consoleHandlers {
		h(msg)
	}
}

// mockConsoleMessage is a mock implementation of playwright.ConsoleMessage for testing.
type mockConsoleMessage struct {
	playwright.ConsoleMessage
	msgType  string
	text     string
	location *playwright.ConsoleMessageLocation
}

func (m *mockConsoleMessage) Type() string {
	return m.msgType
}

func (m *mockConsoleMessage) Text() string {
	return m.text
}

func (m *mockConsoleMessage) Location() *playwright.ConsoleMessageLocation {
	return m.location
}

// mockBrowserPool is a mock implementation of browser.BrowserPool for testing.
type mockBrowserPool struct {
	newContextFunc func(ctx context.Context, browserType browser.BrowserType, opts browser.ContextOptions) (playwright.BrowserContext, error)
	newContextErr  error
	// checkContextFunc, when set, answers CheckContext; nil answers nil.
	checkContextFunc func(playwright.BrowserContext) error
	// lostHandler is the handler the manager registered.
	lostHandler browser.ContextsLostHandler
}

func (m *mockBrowserPool) Start(ctx context.Context) error {
	return nil
}

func (m *mockBrowserPool) Stop(ctx context.Context) error {
	return nil
}

func (m *mockBrowserPool) NewContext(ctx context.Context, browserType browser.BrowserType, opts browser.ContextOptions) (playwright.BrowserContext, error) {
	if m.newContextFunc != nil {
		return m.newContextFunc(ctx, browserType, opts)
	}
	if m.newContextErr != nil {
		return nil, m.newContextErr
	}
	return &mockBrowserContext{}, nil
}

func (m *mockBrowserPool) CloseContext(ctx context.Context, browserContext playwright.BrowserContext) error {
	return browserContext.Close()
}

func (m *mockBrowserPool) Stats() browser.PoolStats {
	return browser.PoolStats{}
}

func (m *mockBrowserPool) SetContextsLostHandler(handler browser.ContextsLostHandler) {
	m.lostHandler = handler
}

func (m *mockBrowserPool) CheckContext(browserContext playwright.BrowserContext) error {
	if m.checkContextFunc != nil {
		return m.checkContextFunc(browserContext)
	}
	return nil
}

func (m *mockBrowserPool) Engines() map[browser.BrowserType]browser.EngineStatus {
	return nil
}

func (m *mockBrowserPool) ProbeFailures() map[browser.BrowserType]browser.ProbeFailure {
	return nil
}

func TestNewManager(t *testing.T) {
	t.Run("returns non-nil manager", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		if mgr == nil {
			t.Error("NewManager returned nil")
		}
	})

	t.Run("initializes with empty session maps", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)

		if len(mgr.sessions) != 0 {
			t.Errorf("sessions map should be empty, got %d entries", len(mgr.sessions))
		}
	})
}

func TestCreateSession(t *testing.T) {
	t.Run("generates unique session IDs with sess- prefix", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		sessionIDs := make(map[string]bool)
		for i := 0; i < 100; i++ {
			session, err := mgr.CreateSession(ctx, SessionOptions{})
			if err != nil {
				t.Fatalf("CreateSession failed: %v", err)
			}
			if sessionIDs[session.ID] {
				t.Errorf("duplicate session ID generated: %s", session.ID)
			}
			sessionIDs[session.ID] = true

			if len(session.ID) < 5 || session.ID[:5] != "sess-" {
				t.Errorf("session ID should start with 'sess-', got %s", session.ID)
			}
		}
	})

	t.Run("stores session in sessions map", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		session, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}

		stored, exists := mgr.sessions[session.ID]
		if !exists {
			t.Error("session not stored in sessions map")
		}
		if stored != session {
			t.Error("stored session does not match returned session")
		}
	})

	t.Run("sets CreatedAt and LastAccess timestamps", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		before := time.Now()
		session, err := mgr.CreateSession(ctx, SessionOptions{})
		after := time.Now()

		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}
		if session.CreatedAt.Before(before) || session.CreatedAt.After(after) {
			t.Error("CreatedAt not set to current time")
		}
		if session.LastAccess.Before(before) || session.LastAccess.After(after) {
			t.Error("LastAccess not set to current time")
		}
	})

	t.Run("creates initial page with tab ID", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		session, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}

		if len(session.Pages) != 1 {
			t.Errorf("expected 1 page, got %d", len(session.Pages))
		}
		if session.ActiveTabID == "" {
			t.Error("ActiveTabID not set")
		}
		if !tabIDPattern.MatchString(session.ActiveTabID) {
			t.Errorf("ActiveTabID = %q, want it to match %s", session.ActiveTabID, tabIDPattern)
		}
		if _, exists := session.Pages[session.ActiveTabID]; !exists {
			t.Error("ActiveTabID not found in Pages map")
		}
	})

	t.Run("defaults to chromium when BrowserType is empty", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		session, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}
		if session.BrowserType != browser.BrowserChromium {
			t.Errorf("expected BrowserChromium, got %s", session.BrowserType)
		}
	})

	t.Run("uses specified BrowserType", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		session, err := mgr.CreateSession(ctx, SessionOptions{
			BrowserType: browser.BrowserFirefox,
		})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}
		if session.BrowserType != browser.BrowserFirefox {
			t.Errorf("expected BrowserFirefox, got %s", session.BrowserType)
		}
	})

	t.Run("returns error when pool.NewContext fails", func(t *testing.T) {
		expectedErr := errors.New("pool error")
		pool := &mockBrowserPool{newContextErr: expectedErr}
		mgr := NewManager(pool)
		ctx := context.Background()

		_, err := mgr.CreateSession(ctx, SessionOptions{})
		if err == nil {
			t.Error("expected error, got nil")
		}
		if !errors.Is(err, expectedErr) {
			t.Errorf("error should wrap pool error: %v", err)
		}
	})

	t.Run("returns error for invalid browser type", func(t *testing.T) {
		pool := &mockBrowserPool{
			newContextErr: browser.ErrInvalidBrowserType,
		}
		mgr := NewManager(pool)
		ctx := context.Background()

		_, err := mgr.CreateSession(ctx, SessionOptions{
			BrowserType: browser.BrowserType("invalid"),
		})
		if err == nil {
			t.Error("expected error for invalid browser type")
		}
		if !errors.Is(err, browser.ErrInvalidBrowserType) {
			t.Errorf("error should wrap ErrInvalidBrowserType: %v", err)
		}
	})

	t.Run("returns error when initial page creation fails", func(t *testing.T) {
		pageErr := errors.New("page creation failed")
		mockCtx := &mockBrowserContext{newPageErr: pageErr}
		pool := &mockBrowserPool{
			newContextFunc: func(ctx context.Context, bt browser.BrowserType, opts browser.ContextOptions) (playwright.BrowserContext, error) {
				return mockCtx, nil
			},
		}
		mgr := NewManager(pool)
		ctx := context.Background()

		_, err := mgr.CreateSession(ctx, SessionOptions{})
		if err == nil {
			t.Error("expected error, got nil")
		}
		if !mockCtx.closed {
			t.Error("context should be closed when page creation fails")
		}
	})

	t.Run("translates SessionOptions to ContextOptions", func(t *testing.T) {
		var capturedOpts browser.ContextOptions
		pool := &mockBrowserPool{
			newContextFunc: func(ctx context.Context, bt browser.BrowserType, opts browser.ContextOptions) (playwright.BrowserContext, error) {
				capturedOpts = opts
				return &mockBrowserContext{}, nil
			},
		}
		mgr := NewManager(pool)
		ctx := context.Background()

		viewport := &browser.Viewport{Width: 1920, Height: 1080}
		opts := SessionOptions{
			BrowserType:  browser.BrowserWebKit,
			Headless:     true,
			Viewport:     viewport,
			UserAgent:    "Test Agent",
			Locale:       "en-GB",
			TimezoneID:   "Europe/London",
			ExtraHeaders: map[string]string{"X-Test": "value"},
		}

		_, err := mgr.CreateSession(ctx, opts)
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}

		if capturedOpts.Headless != opts.Headless {
			t.Error("Headless not translated")
		}
		if capturedOpts.Viewport != viewport {
			t.Error("Viewport not translated")
		}
		if capturedOpts.UserAgent != opts.UserAgent {
			t.Error("UserAgent not translated")
		}
		if capturedOpts.Locale != opts.Locale {
			t.Error("Locale not translated")
		}
		if capturedOpts.TimezoneID != opts.TimezoneID {
			t.Error("TimezoneID not translated")
		}
		if capturedOpts.ExtraHeaders["X-Test"] != "value" {
			t.Error("ExtraHeaders not translated")
		}
	})
}

func TestGetSession(t *testing.T) {
	t.Run("returns session for its handle", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, SessionOptions{})
		retrieved, ok := mgr.GetSession(context.Background(), created.ID)

		if !ok {
			t.Fatal("GetSession should return true")
		}
		if retrieved == nil {
			t.Fatal("GetSession should return session")
		}
		if retrieved.ID != created.ID {
			t.Error("returned session ID mismatch")
		}
	})

	t.Run("returns nil,false when session does not exist", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)

		session, ok := mgr.GetSession(context.Background(), "nonexistent")
		if ok {
			t.Error("GetSession should return false for nonexistent session")
		}
		if session != nil {
			t.Error("GetSession should return nil for nonexistent session")
		}
	})

	t.Run("any caller holding the handle gets the session", func(t *testing.T) {
		// Without EnforceOwnership (auth off) the handle alone is enough, so
		// a second lookup with no other context succeeds too.
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, SessionOptions{})
		for i := 0; i < 2; i++ {
			if got, ok := mgr.GetSession(context.Background(), created.ID); !ok || got != created {
				t.Fatalf("GetSession #%d = %v, %v; want the created session", i+1, got, ok)
			}
		}
	})

	t.Run("updates LastAccess on successful retrieval", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, SessionOptions{})
		originalAccess := created.LastAccess

		time.Sleep(10 * time.Millisecond)

		retrieved, ok := mgr.GetSession(context.Background(), created.ID)
		if !ok || retrieved == nil {
			t.Fatal("GetSession failed")
		}
		if !retrieved.LastAccess.After(originalAccess) {
			t.Error("LastAccess should be updated")
		}
	})
}

func TestCloseSession(t *testing.T) {
	t.Run("returns ErrSessionNotFound for nonexistent session", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		err := mgr.CloseSession(ctx, "nonexistent")
		if !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("expected ErrSessionNotFound, got %v", err)
		}
	})

	t.Run("removes session from sessions map", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, SessionOptions{})
		err := mgr.CloseSession(ctx, created.ID)

		if err != nil {
			t.Fatalf("CloseSession failed: %v", err)
		}
		if _, exists := mgr.sessions[created.ID]; exists {
			t.Error("session should be removed from sessions map")
		}
	})

	t.Run("only removes target session", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		session1, _ := mgr.CreateSession(ctx, SessionOptions{})
		session2, _ := mgr.CreateSession(ctx, SessionOptions{})

		_ = mgr.CloseSession(ctx, session1.ID)

		if _, exists := mgr.sessions[session2.ID]; !exists {
			t.Error("other sessions should not be affected")
		}
		if len(mgr.sessions) != 1 {
			t.Errorf("sessions after close = %d, want 1", len(mgr.sessions))
		}
	})

	t.Run("closed handle is not found again", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{})
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, SessionOptions{})
		if err := mgr.CloseSession(ctx, created.ID); err != nil {
			t.Fatalf("CloseSession failed: %v", err)
		}
		if got, ok := mgr.GetSession(context.Background(), created.ID); ok || got != nil {
			t.Errorf("GetSession after close = %v, %v; want nil, false", got, ok)
		}
		if err := mgr.CloseSession(ctx, created.ID); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("second CloseSession = %v, want ErrSessionNotFound", err)
		}
	})
}

func TestCleanup(t *testing.T) {
	t.Run("returns 0 when idleTimeout is 0", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		mgr.CreateSession(ctx, SessionOptions{})

		count, err := mgr.Cleanup(ctx, 0)
		if err != nil {
			t.Fatalf("Cleanup failed: %v", err)
		}
		if count != 0 {
			t.Errorf("expected 0 cleaned, got %d", count)
		}
	})

	t.Run("returns 0 when no sessions exist", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		count, err := mgr.Cleanup(ctx, time.Minute)
		if err != nil {
			t.Fatalf("Cleanup failed: %v", err)
		}
		if count != 0 {
			t.Errorf("expected 0 cleaned, got %d", count)
		}
	})

	t.Run("cleans up expired sessions", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		session, _ := mgr.CreateSession(ctx, SessionOptions{})

		// Manually set LastAccess to the past
		mgr.mu.Lock()
		session.LastAccess = time.Now().Add(-time.Hour)
		mgr.mu.Unlock()

		count, err := mgr.Cleanup(ctx, time.Minute)
		if err != nil {
			t.Fatalf("Cleanup failed: %v", err)
		}
		if count != 1 {
			t.Errorf("expected 1 cleaned, got %d", count)
		}
		if _, exists := mgr.sessions[session.ID]; exists {
			t.Error("expired session should be removed")
		}
	})

	t.Run("does not clean active sessions", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		session, _ := mgr.CreateSession(ctx, SessionOptions{})

		count, err := mgr.Cleanup(ctx, time.Hour)
		if err != nil {
			t.Fatalf("Cleanup failed: %v", err)
		}
		if count != 0 {
			t.Errorf("expected 0 cleaned, got %d", count)
		}
		if _, exists := mgr.sessions[session.ID]; !exists {
			t.Error("active session should not be removed")
		}
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // Cancel immediately

		_, err := mgr.Cleanup(ctx, time.Minute)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("expected context.Canceled, got %v", err)
		}
	})
}

func TestConcurrentAccess(t *testing.T) {
	t.Run("two principals never get each other's sessions", concurrentTwoPrincipals)

	t.Run("concurrent CreateSession calls are thread-safe", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		var wg sync.WaitGroup
		sessionIDs := make(chan string, 100)

		for i := 0; i < 100; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				session, err := mgr.CreateSession(ctx, SessionOptions{})
				if err != nil {
					t.Errorf("CreateSession failed: %v", err)
					return
				}
				sessionIDs <- session.ID
			}()
		}

		wg.Wait()
		close(sessionIDs)

		// Check all session IDs are unique
		ids := make(map[string]bool)
		for id := range sessionIDs {
			if ids[id] {
				t.Errorf("duplicate session ID: %s", id)
			}
			ids[id] = true
		}
		if len(ids) != 100 {
			t.Errorf("expected 100 unique sessions, got %d", len(ids))
		}
	})

	t.Run("concurrent GetSession calls are thread-safe", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		session, _ := mgr.CreateSession(ctx, SessionOptions{})

		var wg sync.WaitGroup
		for i := 0; i < 100; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				retrieved, ok := mgr.GetSession(context.Background(), session.ID)
				if !ok || retrieved == nil {
					t.Error("GetSession should succeed")
				}
			}()
		}
		wg.Wait()
	})

	t.Run("concurrent operations on different sessions are thread-safe", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		var wg sync.WaitGroup

		// Create sessions
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 10; j++ {
					_, err := mgr.CreateSession(ctx, SessionOptions{})
					if err != nil {
						t.Errorf("CreateSession failed: %v", err)
					}
				}
			}()
		}

		wg.Wait()

		// Verify all sessions were created
		if totalSessions := sessionCount(mgr); totalSessions != 100 {
			t.Errorf("expected 100 total sessions, got %d", totalSessions)
		}
	})
}

func TestAttachConsoleHandler(t *testing.T) {
	t.Run("attaches handler to page", func(t *testing.T) {
		page := &mockPage{}
		buffer := NewConsoleLogBuffer(10)

		AttachConsoleHandler(page, buffer)

		if len(page.consoleHandlers) != 1 {
			t.Errorf("expected 1 console handler, got %d", len(page.consoleHandlers))
		}
	})

	t.Run("handler captures console messages", func(t *testing.T) {
		page := &mockPage{}
		buffer := NewConsoleLogBuffer(10)

		AttachConsoleHandler(page, buffer)

		// Simulate a console message
		msg := &mockConsoleMessage{
			msgType: "log",
			text:    "test message",
			location: &playwright.ConsoleMessageLocation{
				URL:          "https://example.com/app.js",
				LineNumber:   42,
				ColumnNumber: 15,
			},
		}

		page.simulateConsoleMessage(msg)

		entries := buffer.Get(0, "")
		if len(entries) != 1 {
			t.Fatalf("expected 1 entry, got %d", len(entries))
		}

		entry := entries[0]
		if entry.Level != ConsoleLogLevelLog {
			t.Errorf("expected level 'log', got '%s'", entry.Level)
		}
		if entry.Text != "test message" {
			t.Errorf("expected text 'test message', got '%s'", entry.Text)
		}
		if entry.URL != "https://example.com/app.js" {
			t.Errorf("expected URL 'https://example.com/app.js', got '%s'", entry.URL)
		}
		if entry.Line != 42 {
			t.Errorf("expected line 42, got %d", entry.Line)
		}
		if entry.Column != 15 {
			t.Errorf("expected column 15, got %d", entry.Column)
		}
	})

	t.Run("handler captures different log levels", func(t *testing.T) {
		page := &mockPage{}
		buffer := NewConsoleLogBuffer(10)

		AttachConsoleHandler(page, buffer)

		// Simulate different log levels
		levels := []string{"log", "warning", "error", "info", "debug"}
		for _, lvl := range levels {
			msg := &mockConsoleMessage{
				msgType:  lvl,
				text:     lvl + " message",
				location: nil, // No location info
			}
			page.simulateConsoleMessage(msg)
		}

		entries := buffer.Get(0, "")
		if len(entries) != 5 {
			t.Fatalf("expected 5 entries, got %d", len(entries))
		}

		// Verify warning maps to warn
		warnEntries := buffer.Get(0, ConsoleLogLevelWarn)
		if len(warnEntries) != 1 {
			t.Errorf("expected 1 warn entry, got %d", len(warnEntries))
		}

		errorEntries := buffer.Get(0, ConsoleLogLevelError)
		if len(errorEntries) != 1 {
			t.Errorf("expected 1 error entry, got %d", len(errorEntries))
		}
	})

	t.Run("multiple handlers can be attached to same page", func(t *testing.T) {
		page := &mockPage{}
		buffer1 := NewConsoleLogBuffer(10)
		buffer2 := NewConsoleLogBuffer(10)

		AttachConsoleHandler(page, buffer1)
		AttachConsoleHandler(page, buffer2)

		if len(page.consoleHandlers) != 2 {
			t.Errorf("expected 2 console handlers, got %d", len(page.consoleHandlers))
		}

		// Simulate a console message
		msg := &mockConsoleMessage{
			msgType:  "log",
			text:     "broadcast message",
			location: nil, // No location info
		}
		page.simulateConsoleMessage(msg)

		// Both buffers should receive the message
		if buffer1.Len() != 1 {
			t.Errorf("buffer1 should have 1 entry, got %d", buffer1.Len())
		}
		if buffer2.Len() != 1 {
			t.Errorf("buffer2 should have 1 entry, got %d", buffer2.Len())
		}
	})
}

func TestCloseAll(t *testing.T) {
	t.Run("closes all sessions", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		s1, _ := mgr.CreateSession(ctx, SessionOptions{})
		s2, _ := mgr.CreateSession(ctx, SessionOptions{})
		s3, _ := mgr.CreateSession(ctx, SessionOptions{})

		if n := sessionCount(mgr); n != 3 {
			t.Fatalf("expected 3 sessions, got %d", n)
		}

		// Close all sessions
		err := mgr.CloseAll(ctx)
		if err != nil {
			t.Fatalf("CloseAll failed: %v", err)
		}

		if n := sessionCount(mgr); n != 0 {
			t.Errorf("expected 0 sessions after CloseAll, got %d", n)
		}

		// Verify sessions are not accessible
		_, ok := mgr.GetSession(context.Background(), s1.ID)
		if ok {
			t.Error("session s1 should not be accessible after CloseAll")
		}
		_, ok = mgr.GetSession(context.Background(), s2.ID)
		if ok {
			t.Error("session s2 should not be accessible after CloseAll")
		}
		_, ok = mgr.GetSession(context.Background(), s3.ID)
		if ok {
			t.Error("session s3 should not be accessible after CloseAll")
		}
	})

	t.Run("returns nil when no sessions exist", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		err := mgr.CloseAll(ctx)
		if err != nil {
			t.Errorf("CloseAll with no sessions should return nil, got: %v", err)
		}
	})

	t.Run("continues closing sessions even if some fail", func(t *testing.T) {
		closeErr := errors.New("context close failed")
		var contexts []*mockBrowserContext
		pool := &mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				c := &mockBrowserContext{}
				if len(contexts) == 0 {
					c.closeErr = closeErr
				}
				contexts = append(contexts, c)
				return c, nil
			},
		}
		mgr := NewManager(pool)
		ctx := context.Background()
		for i := 0; i < 3; i++ {
			if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d failed: %v", i+1, err)
			}
		}

		if err := mgr.CloseAll(ctx); !errors.Is(err, closeErr) {
			t.Errorf("CloseAll error = %v, want it to wrap %v", err, closeErr)
		}
		for i, c := range contexts {
			if !c.closed {
				t.Errorf("context %d was not closed", i+1)
			}
		}
		if n := sessionCount(mgr); n != 0 {
			t.Errorf("expected 0 sessions after CloseAll, got %d", n)
		}
	})
}

// TestCreateSessionLimits covers the maxTotal limit. It is the only limit:
// with no MCP session to count per, there is no per-connection limit.
func TestCreateSessionLimits(t *testing.T) {
	ctx := context.Background()

	t.Run("per principal", perPrincipalLimits)

	t.Run("session past maxTotal is refused", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxTotal: 2})

		for i := 0; i < 2; i++ {
			if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d failed: %v", i+1, err)
			}
		}
		_, err := mgr.CreateSession(ctx, SessionOptions{})
		if !errors.Is(err, ErrSessionLimit) {
			t.Fatalf("third CreateSession error = %v, want ErrSessionLimit", err)
		}
		var limitErr *LimitError
		if !errors.As(err, &limitErr) || limitErr.Limit != LimitMaxTotal || limitErr.Value != 2 {
			t.Errorf("error = %#v, want LimitError{maxTotal, 2}", err)
		}
		if !strings.Contains(err.Error(), "maxTotal") {
			t.Errorf("error %q does not name maxTotal", err)
		}
	})

	t.Run("closing a session frees its slot", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxTotal: 1})

		first, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}
		if err := mgr.CloseSession(ctx, first.ID); err != nil {
			t.Fatalf("CloseSession failed: %v", err)
		}
		if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
			t.Errorf("CreateSession after close failed: %v", err)
		}
	})

	t.Run("failed create releases slot", func(t *testing.T) {
		fail := true
		pool := &mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				if fail {
					return nil, errors.New("launch failed")
				}
				return &mockBrowserContext{}, nil
			},
		}
		mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 1})

		if _, err := mgr.CreateSession(ctx, SessionOptions{}); err == nil || errors.Is(err, ErrSessionLimit) {
			t.Fatalf("CreateSession error = %v, want the pool's error", err)
		}
		fail = false
		if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
			t.Errorf("CreateSession after failed create = %v, want success", err)
		}
	})

	t.Run("failed initial page releases slot", func(t *testing.T) {
		fail := true
		pool := &mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				if fail {
					return &mockBrowserContext{newPageErr: errors.New("no page")}, nil
				}
				return &mockBrowserContext{}, nil
			},
		}
		mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 1})

		if _, err := mgr.CreateSession(ctx, SessionOptions{}); err == nil {
			t.Fatal("CreateSession should fail when the initial page cannot be created")
		}
		fail = false
		if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
			t.Errorf("CreateSession after failed page = %v, want success", err)
		}
	})

	t.Run("zero means unlimited", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{})
		for i := 0; i < 60; i++ {
			if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d failed: %v", i+1, err)
			}
		}
	})

	t.Run("CloseAll and Cleanup free slots", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxTotal: 2}).(*manager)

		for i := 0; i < 2; i++ {
			if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d failed: %v", i+1, err)
			}
		}
		if err := mgr.CloseAll(ctx); err != nil {
			t.Fatal(err)
		}
		s, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession after CloseAll failed: %v", err)
		}
		s.mu.Lock()
		s.LastAccess = time.Now().Add(-time.Hour)
		s.mu.Unlock()
		if n, err := mgr.Cleanup(ctx, time.Minute); err != nil || n != 1 {
			t.Fatalf("Cleanup = %d, %v; want 1, nil", n, err)
		}
		if mgr.total != 0 {
			t.Errorf("total after cleanup = %d, want 0", mgr.total)
		}
	})
}

// perPrincipalLimits checks maxPerPrincipal; TestCreateSessionLimits runs it
// as its per principal subtests.
func perPrincipalLimits(t *testing.T) {
	newMgr := func(pool *mockBrowserPool) *manager {
		return NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 50, EnforceOwnership: true, MaxPerPrincipal: 2}).(*manager)
	}
	fill := func(t *testing.T, mgr *manager, p auth.Principal) []*BrowserSession {
		t.Helper()
		var out []*BrowserSession
		for i := 0; i < 2; i++ {
			s, err := mgr.CreateSession(as(p), SessionOptions{})
			if err != nil {
				t.Fatalf("CreateSession %d for %s: %v", i+1, p.Subject, err)
			}
			out = append(out, s)
		}
		return out
	}
	wantPerPrincipalLimit := func(t *testing.T, err error) {
		t.Helper()
		var limitErr *LimitError
		if !errors.As(err, &limitErr) || limitErr.Limit != LimitMaxPerPrincipal || limitErr.Value != 2 {
			t.Fatalf("error = %v, want LimitError{maxPerPrincipal, 2}", err)
		}
		if !errors.Is(err, ErrSessionLimit) || !strings.Contains(err.Error(), "maxPerPrincipal") {
			t.Errorf("error %q does not match ErrSessionLimit naming maxPerPrincipal", err)
		}
	}

	t.Run("third create is refused, another principal still succeeds", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		fill(t, mgr, alice)
		_, err := mgr.CreateSession(as(alice), SessionOptions{})
		wantPerPrincipalLimit(t, err)
		_, err = mgr.CreateSession(as(alice), SessionOptions{Temporary: true})
		wantPerPrincipalLimit(t, err)
		if _, err := mgr.CreateSession(as(bob), SessionOptions{}); err != nil {
			t.Errorf("bob's CreateSession: %v", err)
		}
		if _, err := mgr.CreateSession(as(aliceOther), SessionOptions{}); err != nil {
			t.Errorf("alice from another issuer: CreateSession: %v", err)
		}
	})

	t.Run("temporary sessions count", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		for i := 0; i < 2; i++ {
			if _, err := mgr.CreateSession(as(alice), SessionOptions{Temporary: true}); err != nil {
				t.Fatalf("temporary CreateSession %d: %v", i+1, err)
			}
		}
		_, err := mgr.CreateSession(as(alice), SessionOptions{})
		wantPerPrincipalLimit(t, err)
	})

	t.Run("closing a session frees its slot", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		held := fill(t, mgr, alice)
		if err := mgr.CloseSession(as(alice), held[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.CreateSession(as(alice), SessionOptions{}); err != nil {
			t.Errorf("CreateSession after close: %v", err)
		}
	})

	t.Run("the idle sweep frees a slot", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		held := fill(t, mgr, alice)
		held[0].mu.Lock()
		held[0].LastAccess = time.Now().Add(-time.Hour)
		held[0].mu.Unlock()
		if n, err := mgr.Cleanup(context.Background(), time.Minute); err != nil || n != 1 {
			t.Fatalf("Cleanup = %d, %v; want 1, nil", n, err)
		}
		if _, err := mgr.CreateSession(as(alice), SessionOptions{}); err != nil {
			t.Errorf("CreateSession after idle sweep: %v", err)
		}
	})

	t.Run("a create that failed in the pool frees its slot", func(t *testing.T) {
		fail := false
		mgr := newMgr(&mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				if fail {
					return nil, errors.New("launch failed")
				}
				return &mockBrowserContext{}, nil
			},
		})
		mgr.CreateSession(as(alice), SessionOptions{})
		fail = true
		if _, err := mgr.CreateSession(as(alice), SessionOptions{}); err == nil || errors.Is(err, ErrSessionLimit) {
			t.Fatalf("CreateSession error = %v, want the pool's error", err)
		}
		fail = false
		if _, err := mgr.CreateSession(as(alice), SessionOptions{}); err != nil {
			t.Errorf("CreateSession after a failed create: %v", err)
		}
	})

	t.Run("CloseAll frees every slot", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		fill(t, mgr, alice)
		if err := mgr.CloseAll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(mgr.perPrincipal) != 0 || mgr.total != 0 {
			t.Errorf("after CloseAll: perPrincipal = %v, total = %d; want empty, 0", mgr.perPrincipal, mgr.total)
		}
		fill(t, mgr, alice)
	})

	t.Run("maxTotal still bounds the server", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxTotal: 3, EnforceOwnership: true, MaxPerPrincipal: 2})
		mgr.CreateSession(as(alice), SessionOptions{})
		mgr.CreateSession(as(alice), SessionOptions{})
		mgr.CreateSession(as(bob), SessionOptions{})
		_, err := mgr.CreateSession(as(bob), SessionOptions{})
		var limitErr *LimitError
		if !errors.As(err, &limitErr) || limitErr.Limit != LimitMaxTotal {
			t.Errorf("error = %v, want LimitError{maxTotal}", err)
		}
	})

	t.Run("not applied without ownership", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxPerPrincipal: 2})
		for i := 0; i < 3; i++ {
			if _, err := mgr.CreateSession(as(alice), SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d: %v", i+1, err)
			}
		}
	})
}

// TestCreateSessionLimitsConcurrent checks that concurrent creates never
// exceed maxTotal and that the pool is not asked for more contexts than fit.
// Run it under -race where cgo is available.
func TestCreateSessionLimitsConcurrent(t *testing.T) {
	var newContextCalls atomic.Int32
	pool := &mockBrowserPool{
		newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
			newContextCalls.Add(1)
			// Widen the window between reserving a slot and storing the session.
			time.Sleep(5 * time.Millisecond)
			return &mockBrowserContext{}, nil
		},
	}
	mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 3})
	ctx := context.Background()

	var wg sync.WaitGroup
	var created, limited atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := mgr.CreateSession(ctx, SessionOptions{})
			switch {
			case err == nil:
				created.Add(1)
			case errors.Is(err, ErrSessionLimit):
				limited.Add(1)
			default:
				t.Errorf("CreateSession error = %v", err)
			}
		}(i)
	}
	wg.Wait()

	if created.Load() != 3 {
		t.Errorf("created %d sessions, want 3", created.Load())
	}
	if limited.Load() != 7 {
		t.Errorf("%d creates hit the limit, want 7", limited.Load())
	}
	if n := newContextCalls.Load(); n > 3 {
		t.Errorf("pool.NewContext called %d times, want at most 3", n)
	}

	t.Run("per principal", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				time.Sleep(5 * time.Millisecond)
				return &mockBrowserContext{}, nil
			},
		}, ManagerOptions{MaxTotal: 50, EnforceOwnership: true, MaxPerPrincipal: 3})

		var wg sync.WaitGroup
		var created, limited atomic.Int32
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := mgr.CreateSession(as(alice), SessionOptions{})
				switch {
				case err == nil:
					created.Add(1)
				case errors.Is(err, ErrSessionLimit):
					limited.Add(1)
				default:
					t.Errorf("CreateSession error = %v", err)
				}
			}()
		}
		wg.Wait()
		if created.Load() != 3 || limited.Load() != 7 {
			t.Errorf("created %d, limited %d; want 3 and 7", created.Load(), limited.Load())
		}
		if n := sessionCount(mgr); n != 3 {
			t.Errorf("%d sessions held, want 3", n)
		}
	})
}

// TestCleanupConcurrentAccess checks that Cleanup and GetSession on the same
// session do not race (run under -race where cgo is available), and that a
// session touched between Cleanup's scan and its close stays open.
func TestCleanupConcurrentAccess(t *testing.T) {
	ctx := context.Background()

	t.Run("concurrent GetSession and Cleanup", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{})
		s, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		stop := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					mgr.GetSession(context.Background(), s.ID)
				}
			}
		}()
		for i := 0; i < 200; i++ {
			if _, err := mgr.Cleanup(ctx, time.Hour); err != nil {
				t.Errorf("Cleanup failed: %v", err)
			}
			sessionCount(mgr)
		}
		close(stop)
		wg.Wait()

		if _, ok := mgr.GetSession(context.Background(), s.ID); !ok {
			t.Error("session in use should not have been cleaned up")
		}
	})

	t.Run("session touched after scan stays open", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{}).(*manager)
		touched, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		idle, err := mgr.CreateSession(ctx, SessionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []*BrowserSession{touched, idle} {
			s.mu.Lock()
			s.LastAccess = time.Now().Add(-time.Hour)
			s.mu.Unlock()
		}

		// Both sessions are expired at the scan; one is used before the close.
		mgr.afterCleanupScan = func() {
			if _, ok := mgr.GetSession(context.Background(), touched.ID); !ok {
				t.Error("GetSession failed between scan and close")
			}
		}

		n, err := mgr.Cleanup(ctx, time.Minute)
		if err != nil {
			t.Fatalf("Cleanup failed: %v", err)
		}
		if n != 1 {
			t.Errorf("Cleanup closed %d sessions, want 1", n)
		}
		if _, ok := mgr.sessions[touched.ID]; !ok {
			t.Error("session touched after the scan was closed")
		}
		if _, ok := mgr.sessions[idle.ID]; ok {
			t.Error("idle session was not closed")
		}
	})
}

// blockingBrowserContext is a mock context whose Close blocks until released.
type blockingBrowserContext struct {
	mockBrowserContext
	closing chan struct{}
	release chan struct{}
}

func (b *blockingBrowserContext) Close(...playwright.BrowserContextCloseOptions) error {
	close(b.closing)
	<-b.release
	return nil
}

// TestCloseSessionDoesNotBlockOthers checks that closing one session's browser
// context does not hold the manager lock, and that the closing session is gone
// from the maps as soon as the close starts.
func TestCloseSessionDoesNotBlockOthers(t *testing.T) {
	ctx := context.Background()
	blocking := &blockingBrowserContext{closing: make(chan struct{}), release: make(chan struct{})}
	first := true
	pool := &mockBrowserPool{
		newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
			if first {
				first = false
				return blocking, nil
			}
			return &mockBrowserContext{}, nil
		},
	}
	mgr := NewManager(pool)
	slow, err := mgr.CreateSession(ctx, SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := mgr.CreateSession(ctx, SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}

	closed := make(chan error, 1)
	go func() { closed <- mgr.CloseSession(ctx, slow.ID) }()
	<-blocking.closing
	defer func() {
		close(blocking.release)
		if err := <-closed; err != nil {
			t.Errorf("CloseSession failed: %v", err)
		}
	}()

	t.Run("other session is not blocked", func(t *testing.T) {
		got := make(chan bool, 1)
		go func() {
			_, ok := mgr.GetSession(context.Background(), other.ID)
			got <- ok
		}()
		select {
		case ok := <-got:
			if !ok {
				t.Error("GetSession for the other session returned not found")
			}
		case <-time.After(2 * time.Second):
			t.Error("GetSession for another session blocked behind a closing context")
		}

		counted := make(chan int, 1)
		go func() { counted <- sessionCount(mgr) }()
		select {
		case n := <-counted:
			if n != 1 {
				t.Errorf("manager holds %d sessions, want 1", n)
			}
		case <-time.After(2 * time.Second):
			t.Error("reading the session map blocked behind a closing context")
		}
	})

	t.Run("closing session is gone", func(t *testing.T) {
		if _, ok := mgr.GetSession(context.Background(), slow.ID); ok {
			t.Error("GetSession found a session whose close has started")
		}
	})
}

// countingClosePool is a mock pool whose CloseContext, like the real pool's,
// refuses an expired context, and counts the closes it performs.
type countingClosePool struct {
	mockBrowserPool
	closed atomic.Int32
}

func (p *countingClosePool) CloseContext(ctx context.Context, c playwright.BrowserContext) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.Close(); err != nil {
		return err
	}
	p.closed.Add(1)
	return nil
}

// TestCloseUsesDetachedContext checks that a session closed with an expired
// context, as navigate_and_extract_text does after a timeout, still has its
// browser context closed through the pool.
func TestCloseUsesDetachedContext(t *testing.T) {
	pool := &countingClosePool{}
	mgr := NewManager(pool)

	s, err := mgr.CreateSession(context.Background(), SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()

	if err := mgr.CloseSession(expired, s.ID); err != nil {
		t.Fatalf("CloseSession with expired context failed: %v", err)
	}
	if n := pool.closed.Load(); n != 1 {
		t.Errorf("pool.CloseContext closed %d contexts, want 1", n)
	}
}

// TestCloseSessionTimeout checks that a close path stops waiting for a hung
// browser context after closeWait, and that the close still completes in the
// background.
func TestCloseSessionTimeout(t *testing.T) {
	blocking := &blockingBrowserContext{closing: make(chan struct{}), release: make(chan struct{})}
	pool := &countingClosePool{}
	pool.newContextFunc = func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
		return blocking, nil
	}
	mgr := NewManager(pool).(*manager)
	mgr.closeWait = 20 * time.Millisecond

	s, err := mgr.CreateSession(context.Background(), SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err = mgr.CloseSession(context.Background(), s.ID)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CloseSession waited %v for a hung context, want about %v", elapsed, mgr.closeWait)
	}
	if !errors.Is(err, ErrCloseTimeout) {
		t.Errorf("CloseSession error = %v, want %v", err, ErrCloseTimeout)
	}
	if _, ok := mgr.GetSession(context.Background(), s.ID); ok {
		t.Error("session still listed after its close timed out")
	}
	if err := mgr.CloseSession(context.Background(), s.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("second CloseSession error = %v, want %v", err, ErrSessionNotFound)
	}

	close(blocking.release)
	deadline := time.Now().Add(5 * time.Second)
	for pool.closed.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the background close never went through the pool")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// createIdleSessions creates n sessions for mcp-1 and marks them idle for an
// hour, so that Cleanup with a shorter timeout closes them all.
func createIdleSessions(t *testing.T, mgr *manager, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		s, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession %d failed: %v", i+1, err)
		}
		s.mu.Lock()
		s.LastAccess = time.Now().Add(-time.Hour)
		s.mu.Unlock()
	}
}

// assertNoSessions checks that the map is empty and every slot was released.
func assertNoSessions(t *testing.T, mgr *manager) {
	t.Helper()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	if len(mgr.sessions) != 0 {
		t.Errorf("map after close: %d sessions, want none", len(mgr.sessions))
	}
	if mgr.total != 0 {
		t.Errorf("total after close = %d, want 0", mgr.total)
	}
}

// multiClosePaths are the close paths that close several sessions at once.
var multiClosePaths = map[string]func(ctx context.Context, mgr *manager) error{
	"CloseAll": func(ctx context.Context, mgr *manager) error { return mgr.CloseAll(ctx) },
	"Cleanup": func(ctx context.Context, mgr *manager) error {
		_, err := mgr.Cleanup(ctx, time.Minute)
		return err
	},
}

// TestClosePathsFailures checks that a failed close is reported by every
// multi-session close path, joined with the others, and that the sessions are
// still removed and their slots released.
func TestClosePathsFailures(t *testing.T) {
	closeErr := errors.New("context close failed")
	for name, closeAll := range multiClosePaths {
		t.Run(name, func(t *testing.T) {
			pool := &mockBrowserPool{
				newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
					return &mockBrowserContext{closeErr: closeErr}, nil
				},
			}
			mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 2}).(*manager)
			createIdleSessions(t, mgr, 2)

			err := closeAll(context.Background(), mgr)
			if !errors.Is(err, closeErr) {
				t.Fatalf("error = %v, want it to wrap %v", err, closeErr)
			}
			if n := strings.Count(err.Error(), closeErr.Error()); n != 2 {
				t.Errorf("error reports %d failed closes, want 2: %v", n, err)
			}
			assertNoSessions(t, mgr)
		})
	}
}

// cancellingBrowserContext is a mock context whose Close cancels a context,
// as a shutdown deadline expiring partway through a close loop would.
type cancellingBrowserContext struct {
	mockBrowserContext
	cancel context.CancelFunc
	closes *atomic.Int32
}

func (c *cancellingBrowserContext) Close(...playwright.BrowserContextCloseOptions) error {
	c.closes.Add(1)
	c.cancel()
	return nil
}

// TestClosePathsCancellation checks that CloseAll and Cleanup stop closing
// once their context is cancelled, and what each leaves behind: CloseAll has
// already removed every session (the pool's Stop closes the rest), while
// Cleanup leaves the unclosed sessions tracked for the next sweep.
func TestClosePathsCancellation(t *testing.T) {
	setup := func(t *testing.T) (*manager, context.Context, *atomic.Int32) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		closes := &atomic.Int32{}
		pool := &mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				return &cancellingBrowserContext{cancel: cancel, closes: closes}, nil
			},
		}
		mgr := NewManager(pool).(*manager)
		createIdleSessions(t, mgr, 3)
		return mgr, ctx, closes
	}

	t.Run("CloseAll", func(t *testing.T) {
		mgr, ctx, closes := setup(t)
		if err := mgr.CloseAll(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("CloseAll error = %v, want context.Canceled", err)
		}
		if n := closes.Load(); n != 1 {
			t.Errorf("closed %d contexts, want 1 before the cancellation stopped the loop", n)
		}
		assertNoSessions(t, mgr)
	})

	t.Run("Cleanup", func(t *testing.T) {
		mgr, ctx, closes := setup(t)
		n, err := mgr.Cleanup(ctx, time.Minute)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Cleanup error = %v, want context.Canceled", err)
		}
		if n != 1 || closes.Load() != 1 {
			t.Errorf("Cleanup reported %d and closed %d contexts, want 1 and 1", n, closes.Load())
		}
		mgr.mu.RLock()
		defer mgr.mu.RUnlock()
		if len(mgr.sessions) != 2 || mgr.total != 2 {
			t.Errorf("after cancelled cleanup: %d sessions, total=%d; want 2 and 2", len(mgr.sessions), mgr.total)
		}
	})
}

// newBlockingManager returns a manager whose sessions each get their own
// blocking context, and a function that releases every one of them.
func newBlockingManager(t *testing.T) (*manager, func()) {
	var mu sync.Mutex
	var contexts []*blockingBrowserContext
	pool := &mockBrowserPool{
		newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
			c := &blockingBrowserContext{closing: make(chan struct{}), release: make(chan struct{})}
			mu.Lock()
			contexts = append(contexts, c)
			mu.Unlock()
			return c, nil
		},
	}
	release := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range contexts {
			close(c.release)
		}
		contexts = nil
	}
	t.Cleanup(release)
	return NewManager(pool).(*manager), release
}

// TestClosePathsTimeout checks that every multi-session close path stops
// waiting for hung contexts after closeWait, and still removes the sessions
// and releases their slots.
func TestClosePathsTimeout(t *testing.T) {
	for name, closeAll := range multiClosePaths {
		t.Run(name, func(t *testing.T) {
			mgr, _ := newBlockingManager(t)
			mgr.closeWait = 20 * time.Millisecond
			createIdleSessions(t, mgr, 2)

			start := time.Now()
			err := closeAll(context.Background(), mgr)
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("waited %v for two hung contexts, want about %v", elapsed, 2*mgr.closeWait)
			}
			if err == nil {
				t.Error("returned nil for closes that did not finish")
			}
			assertNoSessions(t, mgr)
		})
	}
}

// TestCloseAllHonoursDeadline checks that CloseAll stops waiting for a hung
// close when its context ends, rather than running on to closeWait, so that
// shutdown keeps its phase deadline and leaves time for the pool's Stop.
func TestCloseAllHonoursDeadline(t *testing.T) {
	mgr, _ := newBlockingManager(t)
	mgr.closeWait = time.Hour
	createIdleSessions(t, mgr, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := mgr.CloseAll(ctx)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("CloseAll waited %v past a 50ms deadline", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrCloseTimeout) {
		t.Errorf("CloseAll error = %v, want context.DeadlineExceeded and %v", err, ErrCloseTimeout)
	}
	assertNoSessions(t, mgr)
}

// sessionCount returns how many sessions the manager holds.
func sessionCount(mgr BrowserSessionManager) int {
	m := mgr.(*manager)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.sessions)
}

// Principals used by the ownership tests: alice and bob from one issuer, and
// alice again from a second issuer, which is a different owner.
var (
	alice      = auth.Principal{Issuer: "https://idp-a.example", Subject: "alice"}
	bob        = auth.Principal{Issuer: "https://idp-a.example", Subject: "bob"}
	aliceOther = auth.Principal{Issuer: "https://idp-b.example", Subject: "alice"}
)

// as returns a context carrying p.
func as(p auth.Principal) context.Context {
	return auth.WithPrincipal(context.Background(), p)
}

// TestOwnershipEnforced checks that with EnforceOwnership a session handle
// works only for the principal that created it.
func TestOwnershipEnforced(t *testing.T) {
	newMgr := func(pool *mockBrowserPool) *manager {
		return NewManagerWithOptions(pool, ManagerOptions{EnforceOwnership: true}).(*manager)
	}

	t.Run("owner is recorded and can get and close", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		s, err := mgr.CreateSession(as(alice), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if s.Owner != alice {
			t.Errorf("Owner = %+v, want %+v", s.Owner, alice)
		}
		if got, ok := mgr.GetSession(as(alice), s.ID); !ok || got != s {
			t.Errorf("owner GetSession = %v, %v; want the session", got, ok)
		}
		if err := mgr.CloseSession(as(alice), s.ID); err != nil {
			t.Errorf("owner CloseSession: %v", err)
		}
	})

	t.Run("foreign handle is not found", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		s, _ := mgr.CreateSession(as(alice), SessionOptions{})
		if got, ok := mgr.GetSession(as(bob), s.ID); ok || got != nil {
			t.Errorf("foreign GetSession = %v, %v; want nil, false", got, ok)
		}
		if err := mgr.CloseSession(as(bob), s.ID); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("foreign CloseSession = %v, want ErrSessionNotFound", err)
		}
		// The foreign close left the session open for its owner.
		if _, ok := mgr.GetSession(as(alice), s.ID); !ok {
			t.Error("owner lost the session after a foreign close")
		}
	})

	t.Run("same subject from two issuers is two owners", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		s, _ := mgr.CreateSession(as(alice), SessionOptions{})
		if _, ok := mgr.GetSession(as(aliceOther), s.ID); ok {
			t.Error("alice from another issuer got the session")
		}
		if err := mgr.CloseSession(as(aliceOther), s.ID); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("CloseSession from another issuer = %v, want ErrSessionNotFound", err)
		}
	})

	t.Run("no principal fails closed", func(t *testing.T) {
		var calls atomic.Int32
		pool := &mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				calls.Add(1)
				return &mockBrowserContext{}, nil
			},
		}
		mgr := newMgr(pool)
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); !errors.Is(err, ErrNoPrincipal) {
			t.Errorf("CreateSession with no principal = %v, want ErrNoPrincipal", err)
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("pool.NewContext called %d times, want 0", n)
		}
		if mgr.total != 0 {
			t.Errorf("total = %d after a refused create, want 0", mgr.total)
		}

		s, err := mgr.CreateSession(as(alice), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, ok := mgr.GetSession(context.Background(), s.ID); ok {
			t.Error("GetSession with no principal found the session")
		}
		if err := mgr.CloseSession(context.Background(), s.ID); !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("CloseSession with no principal = %v, want ErrSessionNotFound", err)
		}
	})

	t.Run("foreign lookup does not touch", func(t *testing.T) {
		mgr := newMgr(&mockBrowserPool{})
		s, _ := mgr.CreateSession(as(alice), SessionOptions{})
		past := time.Now().Add(-time.Hour)
		s.mu.Lock()
		s.LastAccess = past
		s.mu.Unlock()

		mgr.GetSession(as(bob), s.ID)
		mgr.GetSession(context.Background(), s.ID)
		if got := s.LastAccessTime(); !got.Equal(past) {
			t.Errorf("LastAccess = %v after foreign lookups, want %v", got, past)
		}
		// So the idle sweep still closes it.
		if n, err := mgr.Cleanup(context.Background(), time.Minute); err != nil || n != 1 {
			t.Errorf("Cleanup = %d, %v; want 1, nil", n, err)
		}
	})

	t.Run("without enforcement no owner is recorded", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{})
		s, err := mgr.CreateSession(as(alice), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if s.Owner != (auth.Principal{}) {
			t.Errorf("Owner = %+v, want zero with ownership off", s.Owner)
		}
		if _, ok := mgr.GetSession(as(bob), s.ID); !ok {
			t.Error("with ownership off, another caller should get the session")
		}
	})
}

// concurrentTwoPrincipals runs creates, gets, and closes by two principals at
// once (run it under -race) and checks that neither ever gets the other's
// session. It is TestConcurrentAccess's two-principal variant.
func concurrentTwoPrincipals(t *testing.T) {
	mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{EnforceOwnership: true})

	var (
		mu    sync.Mutex
		owned = map[auth.Principal][]string{}
	)
	var wg sync.WaitGroup
	for _, p := range []auth.Principal{alice, bob} {
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(p auth.Principal) {
				defer wg.Done()
				s, err := mgr.CreateSession(as(p), SessionOptions{})
				if err != nil {
					t.Errorf("CreateSession(%s): %v", p.Subject, err)
					return
				}
				mu.Lock()
				owned[p] = append(owned[p], s.ID)
				mu.Unlock()
			}(p)
		}
	}
	wg.Wait()

	other := map[auth.Principal]auth.Principal{alice: bob, bob: alice}
	for _, p := range []auth.Principal{alice, bob} {
		for i, id := range owned[p] {
			wg.Add(1)
			go func(p auth.Principal, id string, closeIt bool) {
				defer wg.Done()
				if s, ok := mgr.GetSession(as(other[p]), id); ok {
					t.Errorf("%s got %s's session %s", other[p].Subject, s.Owner.Subject, LogID(id))
				}
				if err := mgr.CloseSession(as(other[p]), id); !errors.Is(err, ErrSessionNotFound) {
					t.Errorf("%s closing %s's session = %v, want ErrSessionNotFound", other[p].Subject, p.Subject, err)
				}
				s, ok := mgr.GetSession(as(p), id)
				if !ok || s.Owner != p {
					t.Errorf("%s GetSession(own %s) = %v, %v", p.Subject, LogID(id), s, ok)
				}
				if closeIt {
					if err := mgr.CloseSession(as(p), id); err != nil {
						t.Errorf("%s CloseSession(own): %v", p.Subject, err)
					}
				}
			}(p, id, i%2 == 0)
		}
	}
	wg.Wait()

	if n := sessionCount(mgr); n != 20 {
		t.Errorf("%d sessions left, want 20", n)
	}
}

// TestListSessions checks that ListSessions returns only the caller's own
// sessions, oldest first, never temporary ones, without touching LastAccess,
// and nothing when ownership is not enforced.
func TestListSessions(t *testing.T) {
	mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{EnforceOwnership: true})

	a1, _ := mgr.CreateSession(as(alice), SessionOptions{})
	time.Sleep(time.Millisecond)
	a2, _ := mgr.CreateSession(as(alice), SessionOptions{BrowserType: browser.BrowserFirefox})
	_, _ = mgr.CreateSession(as(alice), SessionOptions{Temporary: true})
	b1, _ := mgr.CreateSession(as(bob), SessionOptions{})
	_, _ = mgr.CreateSession(as(aliceOther), SessionOptions{})

	past := time.Now().Add(-time.Hour)
	a1.mu.Lock()
	a1.LastAccess = past
	a1.mu.Unlock()

	got := mgr.ListSessions(as(alice))
	if len(got) != 2 || got[0].ID != a1.ID || got[1].ID != a2.ID {
		t.Fatalf("alice's list = %v, want [%s %s]", infoIDs(got), LogID(a1.ID), LogID(a2.ID))
	}
	if got[1].BrowserType != browser.BrowserFirefox || !got[0].CreatedAt.Equal(a1.CreatedAt) || !got[0].LastAccess.Equal(past) {
		t.Errorf("alice's list entries = %+v, %+v", *got[0], *got[1])
	}
	if !a1.LastAccessTime().Equal(past) {
		t.Error("ListSessions touched LastAccess")
	}

	if got := mgr.ListSessions(as(bob)); len(got) != 1 || got[0].ID != b1.ID {
		t.Errorf("bob's list = %v, want [%s]", infoIDs(got), LogID(b1.ID))
	}
	if got := mgr.ListSessions(context.Background()); len(got) != 0 {
		t.Errorf("list with no principal = %v, want empty", infoIDs(got))
	}

	off := NewManager(&mockBrowserPool{})
	_, _ = off.CreateSession(as(alice), SessionOptions{})
	if got := off.ListSessions(as(alice)); len(got) != 0 {
		t.Errorf("list with ownership off = %v, want empty", infoIDs(got))
	}
}

func infoIDs(infos []*SessionInfo) []string {
	ids := make([]string, 0, len(infos))
	for _, i := range infos {
		ids = append(ids, LogID(i.ID))
	}
	return ids
}

// TestListSessionsBusyPage checks that a page whose title cannot be read, as
// when it is busy running script, does not hold session_list past its
// deadline: the session is still listed, with its URL and no title.
func TestListSessionsBusyPage(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	pages := []*mockPage{
		{url: "https://busy.example/", title: "Busy", titleBlock: block},
		{url: "https://idle.example/", title: "Idle"},
	}
	var next atomic.Int32
	pool := &mockBrowserPool{
		newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
			page := pages[next.Add(1)-1]
			return &mockBrowserContext{newPageFunc: func() (playwright.Page, error) { return page, nil }}, nil
		},
	}
	mgr := NewManagerWithOptions(pool, ManagerOptions{EnforceOwnership: true})
	busy, _ := mgr.CreateSession(as(alice), SessionOptions{})
	time.Sleep(time.Millisecond)
	idle, _ := mgr.CreateSession(as(alice), SessionOptions{})

	ctx, cancel := context.WithTimeout(as(alice), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := mgr.ListSessions(ctx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("ListSessions took %v with a busy page, want it bounded by the 200ms deadline", elapsed)
	}
	if len(got) != 2 || got[0].ID != busy.ID || got[1].ID != idle.ID {
		t.Fatalf("list = %v, want [%s %s]", infoIDs(got), LogID(busy.ID), LogID(idle.ID))
	}
	if got[0].URL != "https://busy.example/" || got[0].Title != "" {
		t.Errorf("busy session = %q, %q; want its URL and no title", got[0].URL, got[0].Title)
	}
	if got[1].URL != "https://idle.example/" || got[1].Title != "Idle" {
		t.Errorf("idle session = %q, %q; want its URL and title", got[1].URL, got[1].Title)
	}

	t.Run("title wait caps the list without a deadline", func(t *testing.T) {
		mgr.(*manager).titleWait = 50 * time.Millisecond
		start := time.Now()
		got := mgr.ListSessions(as(alice))
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("ListSessions took %v with a busy page, want it bounded by the 50ms title wait", elapsed)
		}
		if len(got) != 2 || got[0].ID != busy.ID || got[0].Title != "" {
			t.Fatalf("list = %v, want the busy session first with no title", infoIDs(got))
		}
		if got[1].Title != "Idle" {
			t.Errorf("idle session title = %q, want Idle", got[1].Title)
		}
	})

	t.Run("one title read in flight per session", func(t *testing.T) {
		mgr.(*manager).titleWait = time.Millisecond
		for range 5 {
			mgr.ListSessions(as(alice))
		}
		if n := pages[0].titleCalls.Load(); n != 1 {
			t.Errorf("busy page Title called %d times, want 1 while the first read is pending", n)
		}
		if n := pages[1].titleCalls.Load(); n < 2 {
			t.Errorf("idle page Title called %d times, want a fresh read per list", n)
		}
	})
}

// hangingPageContext is a mock context whose NewPage blocks until the context
// is closed, as a browser that stopped answering would. When closeRelease is
// set, Close returns only once it is closed.
type hangingPageContext struct {
	mockBrowserContext
	closeOnce    sync.Once
	closedCh     chan struct{}
	closeRelease chan struct{}
}

func (c *hangingPageContext) NewPage() (playwright.Page, error) {
	<-c.closedCh
	return nil, errors.New("target closed")
}

func (c *hangingPageContext) Close(...playwright.BrowserContextCloseOptions) error {
	c.closeOnce.Do(func() { close(c.closedCh) })
	if c.closeRelease != nil {
		<-c.closeRelease
	}
	return nil
}

// TestCreateSessionDeadline checks that CreateSession returns the deadline
// error when the pool's context creation or the first page does not finish
// in time, that the slot it reserved stays held, counted toward the limits,
// until the creation's background work ends, and that the abandoned creation
// is logged once, with its owner when ownership is enforced.
func TestCreateSessionDeadline(t *testing.T) {
	const deadline = 100 * time.Millisecond
	const finishingNote = "1 of them are session creations that timed out and are still finishing; retry shortly."

	// abandoningPool returns a pool whose first NewContext waits for its
	// caller's ctx to end and returns an *AbandonedError whose Done closes
	// when the returned function is called, as the real pool does; later
	// calls succeed at once.
	abandoningPool := func() (*mockBrowserPool, func()) {
		var mu sync.Mutex
		calls := 0
		ended := make(chan struct{})
		pool := &mockBrowserPool{
			newContextFunc: func(ctx context.Context, _ browser.BrowserType, _ browser.ContextOptions) (playwright.BrowserContext, error) {
				mu.Lock()
				calls++
				first := calls == 1
				mu.Unlock()
				if !first {
					return &mockBrowserContext{}, nil
				}
				<-ctx.Done()
				return nil, &browser.AbandonedError{Err: ctx.Err(), Done: ended}
			},
		}
		var once sync.Once
		return pool, func() { once.Do(func() { close(ended) }) }
	}

	// pageHangingPool returns a pool whose first context's NewPage hangs and
	// whose Close returns only when the returned function is called, so the
	// creation is abandoned at the page stage and its background close runs
	// until then; later contexts work.
	pageHangingPool := func() (*mockBrowserPool, *hangingPageContext, func()) {
		hanging := &hangingPageContext{closedCh: make(chan struct{}), closeRelease: make(chan struct{})}
		var mu sync.Mutex
		calls := 0
		pool := &mockBrowserPool{
			newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				if calls == 1 {
					return hanging, nil
				}
				return &mockBrowserContext{}, nil
			},
		}
		var once sync.Once
		return pool, hanging, func() { once.Do(func() { close(hanging.closeRelease) }) }
	}

	// createTimesOut calls CreateSession for ctx's principal with the short
	// deadline and expects the deadline error.
	createTimesOut := func(t *testing.T, mgr *manager, owner context.Context) {
		t.Helper()
		ctx, cancel := context.WithTimeout(owner, deadline)
		defer cancel()
		start := time.Now()
		s, err := mgr.CreateSession(ctx, SessionOptions{})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("CreateSession returned after %v, want about %v", elapsed, deadline)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("CreateSession error = %v, want %v", err, context.DeadlineExceeded)
		}
		if s != nil {
			t.Errorf("CreateSession returned session %v, want nil", s)
		}
	}

	// waitReleased waits until no abandoned creation holds a slot.
	waitReleased := func(t *testing.T, mgr *manager) {
		t.Helper()
		for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
			mgr.mu.RLock()
			finishing := mgr.finishing
			mgr.mu.RUnlock()
			if finishing == 0 {
				return
			}
			if time.Since(start) > 5*time.Second {
				t.Fatal("the abandoned creation's slot was not released")
			}
		}
	}

	t.Run("pool context creation blocks", func(t *testing.T) {
		pool, finish := abandoningPool()
		t.Cleanup(finish)
		mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 1}).(*manager)

		createTimesOut(t, mgr, context.Background())
		// maxTotal is 1 and the creation is still finishing.
		_, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if !errors.Is(err, ErrSessionLimit) || !strings.HasSuffix(err.Error(), finishingNote) {
			t.Fatalf("CreateSession while the creation finishes = %v, want a limit error ending %q", err, finishingNote)
		}

		finish()
		waitReleased(t, mgr)
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err != nil {
			t.Errorf("CreateSession after the abandoned creation ended failed: %v; its slot was not released", err)
		}
	})

	t.Run("NewPage blocks", func(t *testing.T) {
		pool, hanging, finish := pageHangingPool()
		t.Cleanup(finish)
		mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 1}).(*manager)

		createTimesOut(t, mgr, context.Background())
		select {
		case <-hanging.closedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("context of the abandoned create was not closed")
		}
		// The close has started but not returned, so the slot is held.
		_, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if !errors.Is(err, ErrSessionLimit) || !strings.HasSuffix(err.Error(), finishingNote) {
			t.Fatalf("CreateSession while the close runs = %v, want a limit error ending %q", err, finishingNote)
		}

		// The slot is released once the background close returns.
		finish()
		waitReleased(t, mgr)
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err != nil {
			t.Errorf("CreateSession after the timed-out one failed: %v; its slot was not released", err)
		}
	})

	t.Run("slot held until the creation ends", func(t *testing.T) {
		pool, finish := abandoningPool()
		t.Cleanup(finish)
		mgr := NewManagerWithOptions(pool, ManagerOptions{EnforceOwnership: true, MaxPerPrincipal: 1}).(*manager)

		createTimesOut(t, mgr, as(alice))
		_, err := mgr.CreateSession(as(alice), SessionOptions{})
		var limitErr *LimitError
		if !errors.As(err, &limitErr) || limitErr.Limit != LimitMaxPerPrincipal || limitErr.Finishing != 1 {
			t.Fatalf("alice's CreateSession while her creation finishes = %v, want the maxPerPrincipal limit with 1 finishing", err)
		}
		if !strings.HasSuffix(err.Error(), finishingNote) {
			t.Errorf("limit error = %q, want it to end %q", err.Error(), finishingNote)
		}
		if _, err := mgr.CreateSession(as(bob), SessionOptions{}); err != nil {
			t.Errorf("bob's CreateSession = %v, want it to succeed: the held slot is alice's", err)
		}

		finish()
		waitReleased(t, mgr)
		if _, err := mgr.CreateSession(as(alice), SessionOptions{}); err != nil {
			t.Errorf("alice's CreateSession after her creation ended = %v, want it to succeed", err)
		}
	})

	t.Run("abandoned creation is logged with its owner", func(t *testing.T) {
		var mu sync.Mutex
		var records []map[string]any
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(writerFunc(func(b []byte) (int, error) {
			var rec map[string]any
			if err := json.Unmarshal(b, &rec); err != nil {
				return 0, err
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.HasPrefix(rec["msg"].(string), "abandoned session creation") {
				records = append(records, rec)
			}
			return len(b), nil
		}), &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(prev) })
		take := func() []map[string]any {
			mu.Lock()
			defer mu.Unlock()
			got := records
			records = nil
			return got
		}

		contextStage := func() (*mockBrowserPool, func()) { return abandoningPool() }
		pageStage := func() (*mockBrowserPool, func()) {
			pool, _, finish := pageHangingPool()
			return pool, finish
		}
		for _, tt := range []struct {
			name      string
			opts      ManagerOptions
			ctx       context.Context
			wantOwner bool
			stage     string
			pool      func() (*mockBrowserPool, func())
		}{
			{"auth on", ManagerOptions{EnforceOwnership: true}, as(alice), true, "context", contextStage},
			{"auth off", ManagerOptions{}, context.Background(), false, "context", contextStage},
			{"page stage", ManagerOptions{EnforceOwnership: true}, as(alice), true, "page", pageStage},
		} {
			t.Run(tt.name, func(t *testing.T) {
				pool, finish := tt.pool()
				t.Cleanup(finish)
				mgr := NewManagerWithOptions(pool, tt.opts).(*manager)

				createTimesOut(t, mgr, tt.ctx)
				got := take()
				if len(got) != 1 {
					t.Fatalf("logged %d abandoned-creation warnings, want 1: %v", len(got), got)
				}
				rec := got[0]
				if rec["level"] != "WARN" || rec["browserType"] != string(browser.BrowserChromium) || rec["stage"] != tt.stage {
					t.Errorf("warning = %v, want level WARN, browserType chromium, stage %s", rec, tt.stage)
				}
				if _, ok := rec["waited"]; !ok {
					t.Errorf("warning = %v, want a waited key", rec)
				}
				_, hasIssuer := rec["ownerIssuer"]
				_, hasSubject := rec["ownerSubject"]
				if tt.wantOwner {
					if rec["ownerIssuer"] != alice.Issuer || rec["ownerSubject"] != alice.Subject {
						t.Errorf("warning = %v, want ownerIssuer %q and ownerSubject %q", rec, alice.Issuer, alice.Subject)
					}
				} else if hasIssuer || hasSubject {
					t.Errorf("warning = %v, want no owner keys with auth off", rec)
				}

				// The background work ending logs nothing more.
				finish()
				waitReleased(t, mgr)
				if got := take(); len(got) != 0 {
					t.Errorf("logged %v after the creation ended, want nothing", got)
				}
			})
		}
	})
}

// writerFunc adapts a function to io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// TestDropLostContexts checks that the sessions whose context a lost engine
// took with it are removed and release their slots, matched by context, with
// nothing closed, and that other sessions stay.
func TestDropLostContexts(t *testing.T) {
	ctx := context.Background()
	pool := &mockBrowserPool{}
	mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 2}).(*manager)
	if pool.lostHandler == nil {
		t.Fatal("the manager registered no lost-contexts handler with the pool")
	}

	lost, err := mgr.CreateSession(ctx, SessionOptions{BrowserType: browser.BrowserChromium})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// Same browser type, different context: it must stay.
	kept, err := mgr.CreateSession(ctx, SessionOptions{BrowserType: browser.BrowserChromium})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if got := pool.lostHandler(browser.BrowserChromium, []playwright.BrowserContext{lost.Context}); len(got) != 1 || got[0] != lost.Context {
		t.Errorf("handler returned %v, want only the lost session's context", got)
	}
	if _, ok := mgr.GetSession(ctx, lost.ID); ok {
		t.Error("session on the lost context is still found")
	}
	if _, ok := mgr.GetSession(ctx, kept.ID); !ok {
		t.Error("session on a live context was dropped")
	}
	if lost.Context.(*mockBrowserContext).closed {
		t.Error("lost context was closed; it went with its engine")
	}
	if _, err := mgr.CreateSession(ctx, SessionOptions{}); err != nil {
		t.Errorf("CreateSession after the drop = %v, want the freed slot used", err)
	}
}

// TestCreateSessionEngineLost checks that a session whose context the pool no
// longer tracks by the time it would join the map is refused with
// ErrEngineLost and keeps no slot.
func TestCreateSessionEngineLost(t *testing.T) {
	ctx := context.Background()
	pool := &mockBrowserPool{checkContextFunc: func(playwright.BrowserContext) error { return browser.ErrEngineLost }}
	mgr := NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 1}).(*manager)

	s, err := mgr.CreateSession(ctx, SessionOptions{})
	if !errors.Is(err, browser.ErrEngineLost) || s != nil {
		t.Fatalf("CreateSession = %v, %v; want nil, %v", s, err, browser.ErrEngineLost)
	}
	if mgr.total != 0 || len(mgr.sessions) != 0 {
		t.Errorf("total = %d, sessions = %d after a lost creation, want 0, 0", mgr.total, len(mgr.sessions))
	}
}

// disconnectedBrowser is a playwright.Browser that is no longer connected.
type disconnectedBrowser struct {
	playwright.Browser
}

func (disconnectedBrowser) IsConnected() bool { return false }

// TestOpenInitialPageEngineLost checks that a first page failing because the
// engine was lost reports ErrEngineLost and keeps no slot, whether the pool
// has handled the disconnect (the context went with the engine and is not
// closed) or not yet (the browser is disconnected and the context is closed
// through the pool).
func TestOpenInitialPageEngineLost(t *testing.T) {
	tests := []struct {
		name       string
		pool       *mockBrowserPool
		browser    playwright.Browser
		wantClosed bool
	}{
		{
			name:       "pool handled the disconnect",
			pool:       &mockBrowserPool{checkContextFunc: func(playwright.BrowserContext) error { return browser.ErrEngineLost }},
			wantClosed: false,
		},
		{
			name:       "disconnect not handled yet",
			pool:       &mockBrowserPool{},
			browser:    disconnectedBrowser{},
			wantClosed: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bc := &mockBrowserContext{newPageErr: errors.New("target closed"), browser: tt.browser}
			tt.pool.newContextFunc = func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
				return bc, nil
			}
			mgr := NewManagerWithOptions(tt.pool, ManagerOptions{MaxTotal: 1}).(*manager)

			s, err := mgr.CreateSession(context.Background(), SessionOptions{})
			if !errors.Is(err, browser.ErrEngineLost) || s != nil {
				t.Fatalf("CreateSession = %v, %v; want nil, %v", s, err, browser.ErrEngineLost)
			}
			if bc.closed != tt.wantClosed {
				t.Errorf("context closed = %v, want %v", bc.closed, tt.wantClosed)
			}
			if mgr.total != 0 || len(mgr.sessions) != 0 {
				t.Errorf("total = %d, sessions = %d after a lost creation, want 0, 0", mgr.total, len(mgr.sessions))
			}
		})
	}
}

// TestOpenInitialPageConnectedFailure checks that a first page failing on a
// connected engine is not reported as a lost engine.
func TestOpenInitialPageConnectedFailure(t *testing.T) {
	bc := &mockBrowserContext{newPageErr: errors.New("no page"), browser: &connectedBrowser{}}
	pool := &mockBrowserPool{newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
		return bc, nil
	}}
	mgr := NewManagerWithOptions(pool, ManagerOptions{}).(*manager)
	if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err == nil || errors.Is(err, browser.ErrEngineLost) {
		t.Errorf("CreateSession error = %v, want a page error that is not %v", err, browser.ErrEngineLost)
	}
	if !bc.closed {
		t.Error("context was left open after the first page failed")
	}
}

// connectedBrowser is a playwright.Browser that is connected until closed.
type connectedBrowser struct {
	playwright.Browser
	closed atomic.Bool
}

func (b *connectedBrowser) IsConnected() bool { return !b.closed.Load() }

// TestOpenInitialPageFailureClosesOwnEngine checks that a first page failing
// on a connected engine is not reported as lost when closing the context
// closes the session's own engine, as the pool does with auth off.
func TestOpenInitialPageFailureClosesOwnEngine(t *testing.T) {
	b := &connectedBrowser{}
	bc := &mockBrowserContext{newPageErr: errors.New("Invalid timezone ID"), browser: b}
	pool := &closingPool{mockBrowserPool: mockBrowserPool{newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
		return bc, nil
	}}, browser: b}
	mgr := NewManagerWithOptions(pool, ManagerOptions{}).(*manager)
	_, err := mgr.CreateSession(context.Background(), SessionOptions{})
	if err == nil || errors.Is(err, browser.ErrEngineLost) || !strings.Contains(err.Error(), "Invalid timezone ID") {
		t.Errorf("CreateSession error = %v, want the page error, not %v", err, browser.ErrEngineLost)
	}
	if !b.closed.Load() {
		t.Error("the session's engine was not closed with its context")
	}
}

// closingPool is a mockBrowserPool whose CloseContext also closes browser,
// as the pool closes a session's own engine with its last context.
type closingPool struct {
	mockBrowserPool
	browser *connectedBrowser
}

func (p *closingPool) CloseContext(ctx context.Context, browserContext playwright.BrowserContext) error {
	p.browser.closed.Store(true)
	return p.mockBrowserPool.CloseContext(ctx, browserContext)
}

// TestCreateSessionOwner checks the engine owner the manager passes the pool:
// with ownership enforced, the caller's principal, for a temporary session
// too; without it, each session's own ID, with its log form.
func TestCreateSessionOwner(t *testing.T) {
	newPool := func() (*mockBrowserPool, *[]browser.EngineOwner) {
		var mu sync.Mutex
		owners := &[]browser.EngineOwner{}
		return &mockBrowserPool{newContextFunc: func(_ context.Context, _ browser.BrowserType, opts browser.ContextOptions) (playwright.BrowserContext, error) {
			mu.Lock()
			defer mu.Unlock()
			*owners = append(*owners, opts.Owner)
			return &mockBrowserContext{}, nil
		}}, owners
	}

	t.Run("principal with ownership enforced", func(t *testing.T) {
		pool, owners := newPool()
		mgr := NewManagerWithOptions(pool, ManagerOptions{EnforceOwnership: true})
		for _, opts := range []SessionOptions{{}, {Temporary: true}} {
			if _, err := mgr.CreateSession(as(alice), opts); err != nil {
				t.Fatalf("CreateSession(%+v): %v", opts, err)
			}
		}
		if _, err := mgr.CreateSession(as(bob), SessionOptions{}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		want := []browser.EngineOwner{browser.PrincipalOwner(alice), browser.PrincipalOwner(alice), browser.PrincipalOwner(bob)}
		if len(*owners) != len(want) {
			t.Fatalf("pool got owners %v, want %v", *owners, want)
		}
		for i := range want {
			if (*owners)[i] != want[i] {
				t.Errorf("owner %d = %+v, want %+v", i, (*owners)[i], want[i])
			}
		}
	})

	t.Run("session without ownership", func(t *testing.T) {
		pool, owners := newPool()
		mgr := NewManagerWithOptions(pool, ManagerOptions{})
		var ids []string
		for _, opts := range []SessionOptions{{}, {Temporary: true}} {
			s, err := mgr.CreateSession(context.Background(), opts)
			if err != nil {
				t.Fatalf("CreateSession(%+v): %v", opts, err)
			}
			ids = append(ids, s.ID)
		}
		if len(*owners) != len(ids) {
			t.Fatalf("pool got owners %v, want one per session", *owners)
		}
		for i, id := range ids {
			if want := browser.SessionOwner(id, LogID(id)); (*owners)[i] != want {
				t.Errorf("owner %d = %+v, want %+v", i, (*owners)[i], want)
			}
		}
		if (*owners)[0] == (*owners)[1] {
			t.Error("two sessions got one owner")
		}
	})
}

// TestSessionCreatedLogNamesOwner checks the Info line "browser session
// created": with ownership enforced it carries ownerIssuer, ownerSubject, and
// the short session ID; with auth off it carries the short ID and neither
// owner key.
func TestSessionCreatedLogNamesOwner(t *testing.T) {
	var mu sync.Mutex
	var records []map[string]any
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(writerFunc(func(b []byte) (int, error) {
		var rec map[string]any
		if err := json.Unmarshal(b, &rec); err != nil {
			return 0, err
		}
		mu.Lock()
		defer mu.Unlock()
		if rec["msg"] == "browser session created" {
			records = append(records, rec)
		}
		return len(b), nil
	}), &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	tests := []struct {
		name      string
		opts      ManagerOptions
		ctx       context.Context
		wantOwner bool
	}{
		{"ownership enforced", ManagerOptions{EnforceOwnership: true}, as(alice), true},
		{"auth off", ManagerOptions{}, context.Background(), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mu.Lock()
			records = nil
			mu.Unlock()
			mgr := NewManagerWithOptions(&mockBrowserPool{}, tt.opts)
			s, err := mgr.CreateSession(tt.ctx, SessionOptions{})
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(records) != 1 {
				t.Fatalf("got %d \"browser session created\" lines, want 1: %v", len(records), records)
			}
			rec := records[0]
			if rec["level"] != "INFO" || rec["sessionID"] != LogID(s.ID) {
				t.Errorf("line = %v, want INFO with sessionID %s", rec, LogID(s.ID))
			}
			_, hasIssuer := rec["ownerIssuer"]
			_, hasSubject := rec["ownerSubject"]
			if tt.wantOwner {
				if rec["ownerIssuer"] != alice.Issuer || rec["ownerSubject"] != alice.Subject {
					t.Errorf("line = %v, want ownerIssuer %s and ownerSubject %s", rec, alice.Issuer, alice.Subject)
				}
			} else if hasIssuer || hasSubject {
				t.Errorf("line = %v, want no owner keys with auth off", rec)
			}
		})
	}
}
