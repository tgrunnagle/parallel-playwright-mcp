//go:build integration

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/server"
)

// headerRecorder is an HTTP fixture that records the headers of each request
// it serves, by path, and echoes the User-Agent and X-Test headers in the page.
type headerRecorder struct {
	mu      sync.Mutex
	headers map[string]http.Header
}

func (h *headerRecorder) get(path string) http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.headers[path]
}

func startHeaderEchoServer(t *testing.T) (*httptest.Server, *headerRecorder) {
	t.Helper()
	rec := &headerRecorder{headers: map[string]http.Header{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.headers[r.URL.Path] = r.Header.Clone()
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<html><body><p id=ua>%s</p><p id=x>%s</p></body></html>", r.UserAgent(), r.Header.Get("X-Test"))
	}))
	t.Cleanup(ts.Close)
	return ts, rec
}

// createSessionWith calls session_create with args and returns the session ID,
// skipping the test when Playwright is not installed.
func createSessionWith(t *testing.T, create server.ToolHandlerFunc, args map[string]any) string {
	t.Helper()
	result := callTool(t, create, "session_create", args)
	if result.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
		t.Fatalf("session_create failed: %s", extractTextContent(result.Content))
	}
	return strings.TrimPrefix(extractTextContent(result.Content), "Created session: ")
}

func TestSessionCreateOptionsIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	create := SessionCreateHandler(mgr, DefaultTimeoutConfig())
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil)
	evaluate := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ts, rec := startHeaderEchoServer(t)

	t.Run("user agent and extra headers reach the server", func(t *testing.T) {
		const ua = "ResearchBot admin@example.com"
		id := createSessionWith(t, create, map[string]any{
			"userAgent":    ua,
			"extraHeaders": map[string]any{"X-Test": "1"},
		})
		defer mgr.CloseSession(context.Background(), "", id)

		result := callTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/echo"})
		if result.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(result.Content))
		}
		h := rec.get("/echo")
		if h == nil {
			t.Fatal("fixture saw no request for /echo")
		}
		if got := h.Get("User-Agent"); got != ua {
			t.Errorf("User-Agent = %q, want %q", got, ua)
		}
		if got := h.Get("X-Test"); got != "1" {
			t.Errorf("X-Test = %q, want 1", got)
		}
	})

	t.Run("locale", func(t *testing.T) {
		id := createSessionWith(t, create, map[string]any{"locale": "de-DE"})
		defer mgr.CloseSession(context.Background(), "", id)

		result := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": "navigator.language"})
		if result.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(result.Content))
		}
		if got := extractTextContent(result.Content); got != `"de-DE"` {
			t.Errorf("navigator.language = %s, want \"de-DE\"", got)
		}
	})

	t.Run("timezone", func(t *testing.T) {
		id := createSessionWith(t, create, map[string]any{"timezoneId": "America/New_York"})
		defer mgr.CloseSession(context.Background(), "", id)

		result := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": "Intl.DateTimeFormat().resolvedOptions().timeZone"})
		if result.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(result.Content))
		}
		if got := extractTextContent(result.Content); got != `"America/New_York"` {
			t.Errorf("time zone = %s, want \"America/New_York\"", got)
		}
	})

	t.Run("invalid timezone", func(t *testing.T) {
		result := callTool(t, create, "session_create", map[string]any{"timezoneId": "Not/AZone"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "timezoneId") {
			t.Fatalf("result = %q (error %v), want a [-32602] error naming timezoneId", text, result.IsError)
		}
		if n := len(mgr.ListSessions("")); n != 0 {
			t.Errorf("%d sessions left open after a failed create", n)
		}
	})
}
