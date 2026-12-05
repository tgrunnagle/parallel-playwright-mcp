//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
)

// mcpCall posts one JSON-RPC request to url, carrying and recording the MCP
// session ID, and returns the decoded response.
func mcpCall(t *testing.T, url string, legacySession *string, id int, method string, params any) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatalf("marshal %s: %v", method, err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if *legacySession != "" {
		req.Header.Set("Mcp-Session-Id", *legacySession)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		*legacySession = sid
	}
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: status %d: %s", method, resp.StatusCode, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: decode %q: %v", method, raw, err)
	}
	return out
}

// toolText returns the first text block of a tools/call result, failing the
// test when the call returned an error.
func toolText(t *testing.T, resp map[string]any) string {
	t.Helper()
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result in %v", resp)
	}
	if isErr, _ := result["isError"].(bool); isErr {
		t.Fatalf("tool error: %v", result["content"])
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("empty content in %v", result)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

// logTestServer serves the server's handler, with debug logging through
// newLogHandler on a buffer it returns, backed by a real browser pool. It also
// serves an HTML fixture whose paths ending "fail" drop the connection
// unanswered.
// It returns the MCP endpoint's URL, the legacy MCP session it initialized,
// and the fixture.
func logTestServer(t *testing.T) (logs *lockedBuffer, mcpURL string, legacySession *string, fixture *httptest.Server) {
	t.Helper()
	cfg := config.LoadWithDefaults()
	cfg.Logging.Level = "debug"
	logs = &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(newLogHandler(logs, cfg.Logging.Format, cfg.Logging.Level)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	ctx := context.Background()
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true})
	if err := pool.Start(ctx); err != nil {
		t.Skipf("browser pool unavailable (run 'task setup'): %v", err)
	}
	t.Cleanup(func() { pool.Stop(context.Background()) })

	// The fixture is served from 127.0.0.1, which the default policy refuses.
	cfg.Tools.AllowPrivateNetwork = true
	mgr := session.NewManagerWithOptions(pool, session.ManagerOptions{MaxTotal: cfg.Session.MaxTotal})
	t.Cleanup(func() { mgr.CloseAll(context.Background()) })

	srv := httptest.NewServer(newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, mgr, nil), shutdown.NewRequestTracker(), nil))
	t.Cleanup(srv.Close)
	fixture = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "fail") {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><head><title>Fixture</title></head><body>hello</body></html>")
	}))
	t.Cleanup(fixture.Close)

	mcpURL = srv.URL + "/mcp"
	legacySession = new(string)
	mcpCall(t, mcpURL, legacySession, 1, "initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "log-test", "version": "1.0.0"},
	})
	return logs, mcpURL, legacySession, fixture
}

// createSession calls session_create and returns the new session's ID.
func createSession(t *testing.T, mcpURL string, legacySession *string, id int) string {
	t.Helper()
	created := toolText(t, mcpCall(t, mcpURL, legacySession, id, "tools/call", map[string]any{
		"name": "session_create", "arguments": map[string]any{},
	}))
	sessionID := strings.TrimPrefix(created, "Created session: ")
	if !regexp.MustCompile(`^sess-[0-9a-f-]{36}$`).MatchString(sessionID) {
		t.Fatalf("session_create returned %q, want a session ID", created)
	}
	return sessionID
}

// TestLogsRedactSessionIDs runs session_create, navigate, and session_close
// through the server's handler with debug logging, and checks that no log line
// carries the full browser session ID, only its short form.
func TestLogsRedactSessionIDs(t *testing.T) {
	logs, url, legacySession, fixture := logTestServer(t)
	sessionID := createSession(t, url, legacySession, 2)

	toolText(t, mcpCall(t, url, legacySession, 3, "tools/call", map[string]any{
		"name": "navigate", "arguments": map[string]any{"sessionId": sessionID, "url": fixture.URL},
	}))
	closed := toolText(t, mcpCall(t, url, legacySession, 4, "tools/call", map[string]any{
		"name": "session_close", "arguments": map[string]any{"sessionId": sessionID},
	}))
	if closed != fmt.Sprintf("Closed session: %s", sessionID) {
		t.Errorf("session_close returned %q", closed)
	}

	out := logs.String()
	for i, line := range strings.Split(out, "\n") {
		if strings.Contains(line, sessionID) {
			t.Errorf("log line %d carries the full session ID: %s", i+1, line)
		}
	}
	if short := session.LogID(sessionID); !strings.Contains(out, short) {
		t.Errorf("no log line carries the short session ID %s; logs:\n%s", short, out)
	}
}

// TestLogsRedactURLs runs navigate, fetch, two navigates (one with a literal
// space in its query) and a fetch that fail, and a navigate to a data: URL,
// each carrying SECRET, through the server's
// handler with debug logging, and checks that no log line carries SECRET while
// the lines still name the fixture's host and paths. A fetch that succeeds
// logs no URL, so the failing one shows fetch's lines are cut.
func TestLogsRedactURLs(t *testing.T) {
	logs, url, legacySession, fixture := logTestServer(t)
	sessionID := createSession(t, url, legacySession, 2)

	toolText(t, mcpCall(t, url, legacySession, 3, "tools/call", map[string]any{
		"name": "navigate", "arguments": map[string]any{"sessionId": sessionID, "url": fixture.URL + "/page?token=SECRET"},
	}))
	toolText(t, mcpCall(t, url, legacySession, 4, "tools/call", map[string]any{
		"name": "fetch", "arguments": map[string]any{"url": fixture.URL + "/fetched?token=SECRET"},
	}))
	for i, call := range []map[string]any{
		{"name": "navigate", "arguments": map[string]any{"sessionId": sessionID, "url": fixture.URL + "/fail?token=SECRET"}},
		// A query with a literal space, which the error text repeats.
		{"name": "navigate", "arguments": map[string]any{"sessionId": sessionID, "url": fixture.URL + "/spacefail?q=a b c&token=SECRET"}},
		// The fetch also gives the failed navigations' error pages time to
		// load before the data: navigation.
		{"name": "fetch", "arguments": map[string]any{"url": fixture.URL + "/fetchfail?token=SECRET"}},
	} {
		failed := mcpCall(t, url, legacySession, 5+i, "tools/call", call)
		if result, _ := failed["result"].(map[string]any); result == nil || result["isError"] != true {
			t.Fatalf("%s to a dropped connection: %v, want a tool error", call["name"], failed)
		}
	}
	toolText(t, mcpCall(t, url, legacySession, 8, "tools/call", map[string]any{
		"name": "navigate", "arguments": map[string]any{"sessionId": sessionID, "url": "data:text/html,<p>SECRET</p>"},
	}))

	out := logs.String()
	for i, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "SECRET") {
			t.Errorf("log line %d carries SECRET: %s", i+1, line)
		}
	}
	host := strings.TrimPrefix(fixture.URL, "http://")
	for _, want := range []string{
		"http://" + host + "/page?[redacted]",
		"http://" + host + "/fail?[redacted]",
		"http://" + host + "/fetchfail?[redacted]",
		"http://" + host + "/spacefail?[redacted]",
		"data:[redacted]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no log line names %s; logs:\n%s", want, out)
		}
	}
}
