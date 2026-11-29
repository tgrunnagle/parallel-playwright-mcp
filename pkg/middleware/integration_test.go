//go:build integration

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// skipIfPlaywrightNotInstalled skips the test when the Playwright driver or a
// browser is missing. A missing browser first shows up when a session is
// created, not when the pool starts.
func skipIfPlaywrightNotInstalled(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	errStr := err.Error()
	if strings.Contains(errStr, "please install the driver") ||
		strings.Contains(errStr, "executable file not found") ||
		strings.Contains(errStr, "Playwright") {
		t.Skipf("Playwright not installed. Run 'task playwright:install' to install browsers.\nOriginal error: %v", err)
	}
}

// TestSessionEndMiddlewareIntegration checks that a DELETE behind the
// middleware, with a real manager and pool, closes the browser contexts of the
// ended MCP session and no others.
func TestSessionEndMiddlewareIntegration(t *testing.T) {
	ctx := context.Background()
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true})
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Start failed: %v", err)
	}
	defer pool.Stop(ctx)
	mgr := session.NewManager(pool)
	defer mgr.CloseAll(ctx)

	active := func() int {
		return pool.Stats().Browsers[browser.BrowserChromium].ActiveContexts
	}
	create := func(mcpSessionID string) string {
		t.Helper()
		s, err := mgr.CreateSession(ctx, mcpSessionID, session.SessionOptions{})
		if err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("CreateSession(%q) failed: %v", mcpSessionID, err)
		}
		return s.ID
	}
	handler := SessionEnd(mgr, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	del := func(mcpSessionID string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
		if mcpSessionID != "" {
			req.Header.Set("Mcp-Session-Id", mcpSessionID)
		}
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}

	// Sessions of the empty ID and of another client, which must survive.
	unowned := create("")
	other := create("mcp-other")

	before := active()
	create("mcp-ended")
	create("mcp-ended")
	if got := active(); got != before+2 {
		t.Fatalf("ActiveContexts = %d after creating two sessions, want %d", got, before+2)
	}

	del("mcp-ended")
	if got := active(); got != before {
		t.Errorf("ActiveContexts = %d after DELETE, want %d", got, before)
	}
	if n := len(mgr.ListSessions("mcp-ended")); n != 0 {
		t.Errorf("ended MCP session still lists %d sessions", n)
	}

	del("")
	if _, ok := mgr.GetSession("", unowned); !ok {
		t.Error("DELETE without an ID closed a session owned by the empty ID")
	}
	if _, ok := mgr.GetSession("mcp-other", other); !ok {
		t.Error("DELETE for one MCP session closed another's session")
	}
	if got := active(); got != before {
		t.Errorf("ActiveContexts = %d, want %d", got, before)
	}
}
