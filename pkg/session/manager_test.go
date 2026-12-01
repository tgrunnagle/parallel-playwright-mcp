package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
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
}

func (m *mockPage) OnClose(fn func(playwright.Page)) {
	m.closeHandlers = append(m.closeHandlers, fn)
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
		if len(mgr.mcpSessions) != 0 {
			t.Errorf("mcpSessions map should be empty, got %d entries", len(mgr.mcpSessions))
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
			session, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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

		session, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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

	t.Run("adds session ID to mcpSessions index", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		mcpID := "mcp-test-1"
		session, err := mgr.CreateSession(ctx, mcpID, SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}

		sessionIDs, exists := mgr.mcpSessions[mcpID]
		if !exists {
			t.Error("mcpSessions entry not created")
		}
		found := false
		for _, id := range sessionIDs {
			if id == session.ID {
				found = true
				break
			}
		}
		if !found {
			t.Error("session ID not added to mcpSessions index")
		}
	})

	t.Run("appends to existing mcpSessions slice", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		mcpID := "mcp-multi"
		session1, _ := mgr.CreateSession(ctx, mcpID, SessionOptions{})
		session2, _ := mgr.CreateSession(ctx, mcpID, SessionOptions{})

		sessionIDs := mgr.mcpSessions[mcpID]
		if len(sessionIDs) != 2 {
			t.Errorf("expected 2 sessions for MCP, got %d", len(sessionIDs))
		}
		hasSession1 := false
		hasSession2 := false
		for _, id := range sessionIDs {
			if id == session1.ID {
				hasSession1 = true
			}
			if id == session2.ID {
				hasSession2 = true
			}
		}
		if !hasSession1 || !hasSession2 {
			t.Error("not all session IDs found in mcpSessions index")
		}
	})

	t.Run("sets CreatedAt and LastAccess timestamps", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		before := time.Now()
		session, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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

		session, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}

		if len(session.Pages) != 1 {
			t.Errorf("expected 1 page, got %d", len(session.Pages))
		}
		if session.ActiveTabID == "" {
			t.Error("ActiveTabID not set")
		}
		if len(session.ActiveTabID) < 4 || session.ActiveTabID[:4] != "tab-" {
			t.Errorf("ActiveTabID should start with 'tab-', got %s", session.ActiveTabID)
		}
		if _, exists := session.Pages[session.ActiveTabID]; !exists {
			t.Error("ActiveTabID not found in Pages map")
		}
	})

	t.Run("defaults to chromium when BrowserType is empty", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		session, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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

		session, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{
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

		_, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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

		_, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{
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

		_, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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

		_, err := mgr.CreateSession(ctx, "mcp-1", opts)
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
	t.Run("returns session when ownership matches", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		retrieved, ok := mgr.GetSession("mcp-1", created.ID)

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

		session, ok := mgr.GetSession("mcp-1", "nonexistent")
		if ok {
			t.Error("GetSession should return false for nonexistent session")
		}
		if session != nil {
			t.Error("GetSession should return nil for nonexistent session")
		}
	})

	t.Run("returns nil,false when MCP ownership does not match", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-owner", SessionOptions{})
		session, ok := mgr.GetSession("mcp-other", created.ID)

		if ok {
			t.Error("GetSession should return false for wrong owner")
		}
		if session != nil {
			t.Error("GetSession should return nil for wrong owner")
		}
	})

	t.Run("updates LastAccess on successful retrieval", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		originalAccess := created.LastAccess

		time.Sleep(10 * time.Millisecond)

		retrieved, ok := mgr.GetSession("mcp-1", created.ID)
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

		err := mgr.CloseSession(ctx, "mcp-1", "nonexistent")
		if !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("expected ErrSessionNotFound, got %v", err)
		}
	})

	t.Run("returns ErrUnauthorized when ownership does not match", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-owner", SessionOptions{})
		err := mgr.CloseSession(ctx, "mcp-other", created.ID)

		if !errors.Is(err, ErrUnauthorized) {
			t.Errorf("expected ErrUnauthorized, got %v", err)
		}
	})

	t.Run("removes session from sessions map", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		err := mgr.CloseSession(ctx, "mcp-1", created.ID)

		if err != nil {
			t.Fatalf("CloseSession failed: %v", err)
		}
		if _, exists := mgr.sessions[created.ID]; exists {
			t.Error("session should be removed from sessions map")
		}
	})

	t.Run("removes session ID from mcpSessions index", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		_ = mgr.CloseSession(ctx, "mcp-1", created.ID)

		sessionIDs, exists := mgr.mcpSessions["mcp-1"]
		if exists && len(sessionIDs) > 0 {
			for _, id := range sessionIDs {
				if id == created.ID {
					t.Error("session ID should be removed from mcpSessions index")
				}
			}
		}
	})

	t.Run("removes empty MCP session entry", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		_ = mgr.CloseSession(ctx, "mcp-1", created.ID)

		if _, exists := mgr.mcpSessions["mcp-1"]; exists {
			t.Error("empty MCP session entry should be removed")
		}
	})

	t.Run("only removes target session when MCP has multiple sessions", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		session1, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		session2, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

		_ = mgr.CloseSession(ctx, "mcp-1", session1.ID)

		if _, exists := mgr.sessions[session2.ID]; !exists {
			t.Error("other sessions should not be affected")
		}
		sessionIDs := mgr.mcpSessions["mcp-1"]
		if len(sessionIDs) != 1 || sessionIDs[0] != session2.ID {
			t.Error("only target session should be removed from index")
		}
	})
}

func TestListSessions(t *testing.T) {
	t.Run("returns empty slice for unknown MCP session", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)

		result := mgr.ListSessions("unknown-mcp")
		if result == nil {
			t.Error("should return empty slice, not nil")
		}
		if len(result) != 0 {
			t.Errorf("expected empty slice, got %d items", len(result))
		}
	})

	t.Run("returns session info for MCP connection", func(t *testing.T) {
		mockCtx := &mockBrowserContext{}
		mockPage := &mockPage{url: "https://example.com", title: "Example"}
		mockCtx.newPageFunc = func() (playwright.Page, error) {
			return mockPage, nil
		}
		pool := &mockBrowserPool{
			newContextFunc: func(ctx context.Context, bt browser.BrowserType, opts browser.ContextOptions) (playwright.BrowserContext, error) {
				return mockCtx, nil
			},
		}
		mgr := NewManager(pool)
		ctx := context.Background()

		created, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{
			BrowserType: browser.BrowserFirefox,
		})

		result := mgr.ListSessions("mcp-1")
		if len(result) != 1 {
			t.Fatalf("expected 1 session, got %d", len(result))
		}

		info := result[0]
		if info.ID != created.ID {
			t.Errorf("ID mismatch: got %s, want %s", info.ID, created.ID)
		}
		if info.BrowserType != browser.BrowserFirefox {
			t.Errorf("BrowserType mismatch: got %s, want %s", info.BrowserType, browser.BrowserFirefox)
		}
		if info.URL != "https://example.com" {
			t.Errorf("URL mismatch: got %s, want %s", info.URL, "https://example.com")
		}
		if info.Title != "Example" {
			t.Errorf("Title mismatch: got %s, want %s", info.Title, "Example")
		}
	})

	t.Run("returns multiple sessions for MCP connection", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

		result := mgr.ListSessions("mcp-1")
		if len(result) != 3 {
			t.Errorf("expected 3 sessions, got %d", len(result))
		}
	})
}

func TestCloseAllForMCP(t *testing.T) {
	t.Run("returns nil when MCP session has no browser sessions", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		err := mgr.CloseAllForMCP(ctx, "nonexistent")
		if err != nil {
			t.Errorf("expected nil error, got %v", err)
		}
	})

	t.Run("closes all sessions for MCP connection", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

		err := mgr.CloseAllForMCP(ctx, "mcp-1")
		if err != nil {
			t.Fatalf("CloseAllForMCP failed: %v", err)
		}

		if len(mgr.sessions) != 0 {
			t.Errorf("expected 0 sessions, got %d", len(mgr.sessions))
		}
	})

	t.Run("removes MCP session entry from mcpSessions", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		_ = mgr.CloseAllForMCP(ctx, "mcp-1")

		if _, exists := mgr.mcpSessions["mcp-1"]; exists {
			t.Error("MCP session entry should be removed")
		}
	})

	t.Run("does not affect other MCP connections", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		session1, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		session2, _ := mgr.CreateSession(ctx, "mcp-2", SessionOptions{})

		_ = mgr.CloseAllForMCP(ctx, "mcp-1")

		if _, exists := mgr.sessions[session1.ID]; exists {
			t.Error("mcp-1 session should be closed")
		}
		if _, exists := mgr.sessions[session2.ID]; !exists {
			t.Error("mcp-2 session should not be affected")
		}
	})
}

func TestCleanup(t *testing.T) {
	t.Run("returns 0 when idleTimeout is 0", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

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

		session, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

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

		session, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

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
				session, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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

		session, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

		var wg sync.WaitGroup
		for i := 0; i < 100; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				retrieved, ok := mgr.GetSession("mcp-1", session.ID)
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
			go func(mcpID string) {
				defer wg.Done()
				for j := 0; j < 10; j++ {
					_, err := mgr.CreateSession(ctx, mcpID, SessionOptions{})
					if err != nil {
						t.Errorf("CreateSession failed: %v", err)
					}
				}
			}(string(rune('a' + i)))
		}

		wg.Wait()

		// Verify all sessions were created
		totalSessions := 0
		for i := 0; i < 10; i++ {
			mcpID := string(rune('a' + i))
			sessions := mgr.ListSessions(mcpID)
			totalSessions += len(sessions)
		}
		if totalSessions != 100 {
			t.Errorf("expected 100 total sessions, got %d", totalSessions)
		}
	})
}

func TestRemoveFromMCPIndex(t *testing.T) {
	t.Run("removes session ID from middle of slice", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool).(*manager)
		ctx := context.Background()

		s1, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		s2, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		s3, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})

		mgr.mu.Lock()
		mgr.removeFromMCPIndex("mcp-1", s2.ID)
		mgr.mu.Unlock()

		sessionIDs := mgr.mcpSessions["mcp-1"]
		if len(sessionIDs) != 2 {
			t.Errorf("expected 2 sessions, got %d", len(sessionIDs))
		}
		for _, id := range sessionIDs {
			if id == s2.ID {
				t.Error("removed session ID should not be in slice")
			}
		}
		hasS1, hasS3 := false, false
		for _, id := range sessionIDs {
			if id == s1.ID {
				hasS1 = true
			}
			if id == s3.ID {
				hasS3 = true
			}
		}
		if !hasS1 || !hasS3 {
			t.Error("remaining sessions should still be in slice")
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
	t.Run("closes all sessions regardless of MCP connection", func(t *testing.T) {
		pool := &mockBrowserPool{}
		mgr := NewManager(pool)
		ctx := context.Background()

		// Create sessions in multiple MCP connections
		s1, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		s2, _ := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		s3, _ := mgr.CreateSession(ctx, "mcp-2", SessionOptions{})

		// Verify sessions exist
		if len(mgr.ListSessions("mcp-1")) != 2 {
			t.Fatal("expected 2 sessions for mcp-1")
		}
		if len(mgr.ListSessions("mcp-2")) != 1 {
			t.Fatal("expected 1 session for mcp-2")
		}

		// Close all sessions
		err := mgr.CloseAll(ctx)
		if err != nil {
			t.Fatalf("CloseAll failed: %v", err)
		}

		// Verify all sessions are closed
		if len(mgr.ListSessions("mcp-1")) != 0 {
			t.Error("expected 0 sessions for mcp-1 after CloseAll")
		}
		if len(mgr.ListSessions("mcp-2")) != 0 {
			t.Error("expected 0 sessions for mcp-2 after CloseAll")
		}

		// Verify sessions are not accessible
		_, ok := mgr.GetSession("mcp-1", s1.ID)
		if ok {
			t.Error("session s1 should not be accessible after CloseAll")
		}
		_, ok = mgr.GetSession("mcp-1", s2.ID)
		if ok {
			t.Error("session s2 should not be accessible after CloseAll")
		}
		_, ok = mgr.GetSession("mcp-2", s3.ID)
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
			if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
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
		if len(mgr.ListSessions("mcp-1")) != 0 {
			t.Error("expected 0 sessions for mcp-1 after CloseAll")
		}
	})
}

// TestCreateSessionLimits covers the per-connection and total limits.
func TestCreateSessionLimits(t *testing.T) {
	ctx := context.Background()

	t.Run("third session for one connection is refused", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxPerConnection: 2})

		for i := 0; i < 2; i++ {
			if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d failed: %v", i+1, err)
			}
		}
		_, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		if !errors.Is(err, ErrSessionLimit) {
			t.Fatalf("third CreateSession error = %v, want ErrSessionLimit", err)
		}
		var limitErr *LimitError
		if !errors.As(err, &limitErr) || limitErr.Limit != LimitMaxPerConnection || limitErr.Value != 2 {
			t.Errorf("error = %#v, want LimitError{maxPerConnection, 2}", err)
		}

		if _, err := mgr.CreateSession(ctx, "mcp-2", SessionOptions{}); err != nil {
			t.Errorf("another connection's CreateSession failed: %v", err)
		}
	})

	t.Run("closing a session frees its slot", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxPerConnection: 1})

		first, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession failed: %v", err)
		}
		if err := mgr.CloseSession(ctx, "mcp-1", first.ID); err != nil {
			t.Fatalf("CloseSession failed: %v", err)
		}
		if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
			t.Errorf("CreateSession after close failed: %v", err)
		}
	})

	t.Run("total limit applies across connections", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxPerConnection: 5, MaxTotal: 2})

		if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.CreateSession(ctx, "mcp-2", SessionOptions{}); err != nil {
			t.Fatal(err)
		}
		_, err := mgr.CreateSession(ctx, "mcp-3", SessionOptions{})
		var limitErr *LimitError
		if !errors.As(err, &limitErr) || limitErr.Limit != LimitMaxTotal || limitErr.Value != 2 {
			t.Errorf("error = %v, want LimitError{maxTotal, 2}", err)
		}
	})

	t.Run("temporary sessions count toward maxTotal only", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxPerConnection: 1, MaxTotal: 3})

		if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
			t.Fatal(err)
		}
		// At the per-connection limit, temporary sessions still fit under maxTotal.
		for i := 0; i < 2; i++ {
			if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{Temporary: true}); err != nil {
				t.Fatalf("temporary CreateSession %d failed: %v", i+1, err)
			}
		}
		_, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{Temporary: true})
		var limitErr *LimitError
		if !errors.As(err, &limitErr) || limitErr.Limit != LimitMaxTotal {
			t.Errorf("error = %v, want LimitError{maxTotal}", err)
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
		mgr := NewManagerWithOptions(pool, ManagerOptions{MaxPerConnection: 1, MaxTotal: 1})

		if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err == nil || errors.Is(err, ErrSessionLimit) {
			t.Fatalf("CreateSession error = %v, want the pool's error", err)
		}
		fail = false
		if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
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

		if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err == nil {
			t.Fatal("CreateSession should fail when the initial page cannot be created")
		}
		fail = false
		if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
			t.Errorf("CreateSession after failed page = %v, want success", err)
		}
	})

	t.Run("zero means unlimited", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{})
		for i := 0; i < 60; i++ {
			if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d failed: %v", i+1, err)
			}
		}
	})

	t.Run("CloseAllForMCP and Cleanup free slots", func(t *testing.T) {
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{MaxPerConnection: 2, MaxTotal: 2}).(*manager)

		for i := 0; i < 2; i++ {
			if _, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{}); err != nil {
				t.Fatalf("CreateSession %d failed: %v", i+1, err)
			}
		}
		if err := mgr.CloseAllForMCP(ctx, "mcp-1"); err != nil {
			t.Fatal(err)
		}
		s, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession after CloseAllForMCP failed: %v", err)
		}
		s.mu.Lock()
		s.LastAccess = time.Now().Add(-time.Hour)
		s.mu.Unlock()
		if n, err := mgr.Cleanup(ctx, time.Minute); err != nil || n != 1 {
			t.Fatalf("Cleanup = %d, %v; want 1, nil", n, err)
		}
		if mgr.total != 0 || len(mgr.perConnection) != 0 {
			t.Errorf("counters after cleanup: total=%d perConnection=%v, want 0 and empty", mgr.total, mgr.perConnection)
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
			_, err := mgr.CreateSession(ctx, fmt.Sprintf("mcp-%d", i), SessionOptions{})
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
}

// TestCleanupConcurrentAccess checks that Cleanup and GetSession on the same
// session do not race (run under -race where cgo is available), and that a
// session touched between Cleanup's scan and its close stays open.
func TestCleanupConcurrentAccess(t *testing.T) {
	ctx := context.Background()

	t.Run("concurrent GetSession and Cleanup", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{})
		s, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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
					mgr.GetSession("mcp-1", s.ID)
				}
			}
		}()
		for i := 0; i < 200; i++ {
			if _, err := mgr.Cleanup(ctx, time.Hour); err != nil {
				t.Errorf("Cleanup failed: %v", err)
			}
			mgr.ListSessions("mcp-1")
		}
		close(stop)
		wg.Wait()

		if _, ok := mgr.GetSession("mcp-1", s.ID); !ok {
			t.Error("session in use should not have been cleaned up")
		}
	})

	t.Run("session touched after scan stays open", func(t *testing.T) {
		mgr := NewManager(&mockBrowserPool{}).(*manager)
		touched, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
		if err != nil {
			t.Fatal(err)
		}
		idle, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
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
			if _, ok := mgr.GetSession("mcp-1", touched.ID); !ok {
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
	slow, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := mgr.CreateSession(ctx, "mcp-1", SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}

	closed := make(chan error, 1)
	go func() { closed <- mgr.CloseSession(ctx, "mcp-1", slow.ID) }()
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
			_, ok := mgr.GetSession("mcp-1", other.ID)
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

		listed := make(chan int, 1)
		go func() { listed <- len(mgr.ListSessions("mcp-1")) }()
		select {
		case n := <-listed:
			if n != 1 {
				t.Errorf("ListSessions returned %d sessions, want 1", n)
			}
		case <-time.After(2 * time.Second):
			t.Error("ListSessions blocked behind a closing context")
		}
	})

	t.Run("closing session is gone", func(t *testing.T) {
		if _, ok := mgr.GetSession("mcp-1", slow.ID); ok {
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

	s, err := mgr.CreateSession(context.Background(), "mcp-1", SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()

	if err := mgr.CloseSession(expired, "mcp-1", s.ID); err != nil {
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

	s, err := mgr.CreateSession(context.Background(), "mcp-1", SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err = mgr.CloseSession(context.Background(), "mcp-1", s.ID)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("CloseSession waited %v for a hung context, want about %v", elapsed, mgr.closeWait)
	}
	if err == nil {
		t.Error("CloseSession returned nil for a close that did not finish")
	}
	if _, ok := mgr.GetSession("mcp-1", s.ID); ok {
		t.Error("session still listed after its close timed out")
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
		s, err := mgr.CreateSession(context.Background(), "mcp-1", SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession %d failed: %v", i+1, err)
		}
		s.mu.Lock()
		s.LastAccess = time.Now().Add(-time.Hour)
		s.mu.Unlock()
	}
}

// assertNoSessions checks that the maps are empty and every slot was released.
func assertNoSessions(t *testing.T, mgr *manager) {
	t.Helper()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	if len(mgr.sessions) != 0 || len(mgr.mcpSessions) != 0 {
		t.Errorf("maps after close: %d sessions, %d MCP entries, want none", len(mgr.sessions), len(mgr.mcpSessions))
	}
	if mgr.total != 0 || len(mgr.perConnection) != 0 {
		t.Errorf("counters after close: total=%d perConnection=%v, want 0 and empty", mgr.total, mgr.perConnection)
	}
}

// multiClosePaths are the close paths that close several sessions at once.
var multiClosePaths = map[string]func(ctx context.Context, mgr *manager) error{
	"CloseAllForMCP": func(ctx context.Context, mgr *manager) error { return mgr.CloseAllForMCP(ctx, "mcp-1") },
	"CloseAll":       func(ctx context.Context, mgr *manager) error { return mgr.CloseAll(ctx) },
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
			mgr := NewManagerWithOptions(pool, ManagerOptions{MaxPerConnection: 2, MaxTotal: 2}).(*manager)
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
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("CloseAll error = %v, want context.DeadlineExceeded", err)
	}
	assertNoSessions(t, mgr)
}
