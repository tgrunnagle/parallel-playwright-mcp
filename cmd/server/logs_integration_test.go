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
	"sync"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/tools"
)

// lockedBuffer is a bytes.Buffer safe for the concurrent writes of a slog
// handler shared by request goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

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

// TestLogsRedactSessionIDs runs session_create, navigate, and session_close
// through the server's handler with debug logging, and checks that no log line
// carries the full browser session ID, only its short form.
func TestLogsRedactSessionIDs(t *testing.T) {
	logs := &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	ctx := context.Background()
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true, ReadEngine: tools.ReadEngine()})
	if err := pool.Start(ctx); err != nil {
		t.Skipf("browser pool unavailable (run 'task setup'): %v", err)
	}
	t.Cleanup(func() { pool.Stop(context.Background()) })

	cfg := config.LoadWithDefaults()
	cfg.Logging.Level = "debug"
	// The fixture is served from 127.0.0.1, which the default policy refuses.
	cfg.Tools.AllowPrivateNetwork = true
	mgr := session.NewManagerWithOptions(pool, session.ManagerOptions{MaxTotal: cfg.Session.MaxTotal})
	t.Cleanup(func() { mgr.CloseAll(context.Background()) })

	srv := httptest.NewServer(newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, mgr, nil), shutdown.NewRequestTracker(), nil))
	t.Cleanup(srv.Close)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><head><title>Fixture</title></head><body>hello</body></html>")
	}))
	t.Cleanup(fixture.Close)

	url := srv.URL + "/mcp"
	var legacySession string
	mcpCall(t, url, &legacySession, 1, "initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "log-test", "version": "1.0.0"},
	})

	created := toolText(t, mcpCall(t, url, &legacySession, 2, "tools/call", map[string]any{
		"name": "session_create", "arguments": map[string]any{},
	}))
	sessionID := strings.TrimPrefix(created, "Created session: ")
	if !regexp.MustCompile(`^sess-[0-9a-f-]{36}$`).MatchString(sessionID) {
		t.Fatalf("session_create returned %q, want a session ID", created)
	}

	toolText(t, mcpCall(t, url, &legacySession, 3, "tools/call", map[string]any{
		"name": "navigate", "arguments": map[string]any{"sessionId": sessionID, "url": fixture.URL},
	}))
	closed := toolText(t, mcpCall(t, url, &legacySession, 4, "tools/call", map[string]any{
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
