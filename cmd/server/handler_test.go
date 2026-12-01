package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
)

// TestHTTPHandlerUsesConfiguredAllowedOrigins checks that server.allowedOrigins
// reaches the CORS middleware: with a configured list, a loopback origin the
// default list would admit is refused, and the configured origin is served.
func TestHTTPHandlerUsesConfiguredAllowedOrigins(t *testing.T) {
	cfg := config.LoadWithDefaults()
	cfg.Server.AllowedOrigins = []string{"https://app.example"}
	// The requests never create a browser session, so no pool is needed.
	handler := newHTTPHandler(cfg, session.NewManager(nil), shutdown.NewRequestTracker())

	post := func(origin string) *httptest.ResponseRecorder {
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
			`"capabilities":{},"clientInfo":{"name":"handler-test","version":"1.0.0"}}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("http://localhost:6274"); rec.Code != http.StatusForbidden {
		t.Errorf("Origin http://localhost:6274: status = %d, want 403", rec.Code)
	}

	rec := post("https://app.example")
	if rec.Code != http.StatusOK {
		t.Errorf("Origin https://app.example: status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Errorf("Access-Control-Allow-Origin = %q, want https://app.example", got)
	}
}
