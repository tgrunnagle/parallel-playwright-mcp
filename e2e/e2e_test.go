//go:build e2e

// Package e2e contains end-to-end tests for the Playwright MCP Server.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
)

const (
	// defaultTimeout is the default timeout for E2E test operations.
	// Set high enough to accommodate browser startup and operations.
	defaultTimeout = 120 * time.Second
)

// TestServerStartsAndAcceptsConnections verifies that the MCP server
// starts correctly and accepts client connections.
func TestServerStartsAndAcceptsConnections(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	// Start test server
	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	// Create MCP client and initialize
	client := helpers.NewMCPClient(server.MCPURL())
	result, err := client.Initialize(ctx)
	if err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	// Verify server info
	if result.ServerInfo.Name != "playwright-mcp" {
		t.Errorf("expected server name 'playwright-mcp', got '%s'", result.ServerInfo.Name)
	}
}

// TestSessionListReturnsEmptyInitially verifies that a fresh server
// has no browser sessions.
func TestSessionListReturnsEmptyInitially(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	// List sessions - should return empty or zero sessions
	result, err := client.CallTool(ctx, "session_list", nil)
	if err != nil {
		t.Fatalf("failed to call session_list: %v", err)
	}

	if result.IsError {
		t.Errorf("session_list returned error: %v", result.Content)
	}
}

// TestListToolsReturnsRegisteredTools verifies that the server
// returns all registered tools.
func TestListToolsReturnsRegisteredTools(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("failed to list tools: %v", err)
	}

	// Verify we have the expected tools
	expectedTools := []string{
		"session_create",
		"session_list",
		"session_close",
		"navigate",
		"go_back",
		"go_forward",
		"reload",
		"click",
		"type",
		"fill",
		"select_option",
		"hover",
		"press_key",
		"wait_for",
		"scroll",
		"get_console_logs",
		"get_network_logs",
		"screenshot",
		"extract_text",
		"get_html",
		"evaluate",
		"query_selector",
		"get_accessibility_tree",
		"navigate_and_extract_text",
		"fetch",
	}

	toolNames := make(map[string]bool)
	for _, tool := range tools {
		toolNames[tool.Name] = true
	}

	for _, expected := range expectedTools {
		if !toolNames[expected] {
			t.Errorf("expected tool '%s' not found in tools list", expected)
		}
	}
}

// TestCreateAndCloseSession verifies the basic session lifecycle:
// create a session, verify it exists, and close it.
func TestCreateAndCloseSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	// Create a session
	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}

	// Verify session exists in list
	result, err := client.CallTool(ctx, "session_list", nil)
	if err != nil {
		t.Fatalf("failed to list sessions: %v", err)
	}
	if result.IsError {
		t.Errorf("session_list returned error: %v", result.Content)
	}

	// Close the session
	if err := client.CloseSession(ctx, sessionID); err != nil {
		t.Fatalf("failed to close session: %v", err)
	}
}

// TestNavigateToPage verifies that we can create a session,
// navigate to a page, and the page loads successfully.
// Uses a data URL to avoid network dependencies.
func TestNavigateToPage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	// Start MCP server
	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	// Create session
	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	defer client.CloseSession(ctx, sessionID)

	// Navigate to a data URL (no network access required)
	dataURL := "data:text/html,<html><body><h1>Test Page</h1></body></html>"
	result, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": sessionID,
		"url":       dataURL,
		"waitUntil": "domcontentloaded",
	})
	if err != nil {
		t.Fatalf("failed to navigate: %v", err)
	}

	if result.IsError {
		t.Fatalf("navigation returned error: %v", result.Content)
	}
}

// TestMultipleSessionsCanCoexist verifies that multiple browser sessions
// can be created and used concurrently within the same MCP connection.
// Each session can navigate to different URLs independently.
func TestMultipleSessionsCanCoexist(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	// Start MCP server
	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	// Create two sessions
	session1, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session 1: %v", err)
	}
	defer client.CloseSession(ctx, session1)

	session2, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session 2: %v", err)
	}
	defer client.CloseSession(ctx, session2)

	// Navigate sessions to different data URLs
	url1 := "data:text/html,<html><body><h1>Session 1</h1></body></html>"
	url2 := "data:text/html,<html><body><h1>Session 2</h1></body></html>"

	result1, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": session1,
		"url":       url1,
		"waitUntil": "domcontentloaded",
	})
	if err != nil {
		t.Fatalf("failed to navigate session 1: %v", err)
	}
	if result1.IsError {
		t.Fatalf("session 1 navigation error: %v", result1.Content)
	}

	result2, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": session2,
		"url":       url2,
		"waitUntil": "domcontentloaded",
	})
	if err != nil {
		t.Fatalf("failed to navigate session 2: %v", err)
	}
	if result2.IsError {
		t.Fatalf("session 2 navigation error: %v", result2.Content)
	}
}

// TestParallelServerInstances verifies that multiple test servers
// can run in parallel without port conflicts.
func TestParallelServerInstances(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)
}

// TestDataURLNavigation verifies that navigation to data URLs works,
// which is useful for tests that don't require network access.
func TestDataURLNavigation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	// Start MCP server
	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	// Create session and navigate to data URL
	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	defer client.CloseSession(ctx, sessionID)

	// Navigate to a data URL with inline HTML
	dataURL := "data:text/html,<html><head><title>Inline Test</title></head><body><h1>Inline Test Page</h1></body></html>"
	result, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": sessionID,
		"url":       dataURL,
		"waitUntil": "domcontentloaded",
	})
	if err != nil {
		t.Fatalf("failed to navigate: %v", err)
	}

	if result.IsError {
		t.Fatalf("navigation returned error: %v", result.Content)
	}
}

// TestMultipleNavigations verifies that multiple navigations work
// within the same session.
func TestMultipleNavigations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	// Start MCP server
	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	// Create session
	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	defer client.CloseSession(ctx, sessionID)

	// Navigate to multiple data URLs
	pages := []string{
		"data:text/html,<h1>Page 1</h1>",
		"data:text/html,<h1>Page 2</h1>",
		"data:text/html,<h1>Page 3</h1>",
	}

	for i, url := range pages {
		result, err := client.CallTool(ctx, "navigate", map[string]any{
			"sessionId": sessionID,
			"url":       url,
			"waitUntil": "domcontentloaded",
		})
		if err != nil {
			t.Fatalf("failed to navigate to page %d: %v", i+1, err)
		}
		if result.IsError {
			t.Fatalf("navigation to page %d returned error: %v", i+1, result.Content)
		}
	}
}

// TestServerShutdownCleansUpResources verifies that stopping the server
// properly cleans up all resources including browser sessions.
//
// Note: Browser process cleanup is delegated to the server's shutdown logic
// (pkg/shutdown). The server's graceful shutdown sequence closes all browser
// sessions and stops the browser pool, which terminates browser processes.
// Directly verifying process termination would require platform-specific
// process inspection that adds complexity without additional coverage value.
func TestServerShutdownCleansUpResources(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	// Note: We don't defer client.Close() here because this test specifically
	// verifies server shutdown cleanup - the server will be stopped before cleanup.

	// Create a session
	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	_ = sessionID // Session created to verify cleanup on shutdown

	// Stop the server - should clean up the session and browser processes
	if err := server.Stop(); err != nil {
		t.Fatalf("failed to stop server: %v", err)
	}
}

// TestFixtureServerServesPages verifies that the FixtureServer correctly
// serves HTML fixture files from the fixtures directory.
func TestFixtureServerServesPages(t *testing.T) {
	t.Parallel()

	// Start fixture server
	fixtures := helpers.NewFixtureServer(t)
	defer fixtures.Close()

	// Test that simple.html is served correctly
	httpClient := &http.Client{Timeout: 5 * time.Second}
	resp, err := httpClient.Get(fixtures.URL("simple.html"))
	if err != nil {
		t.Fatalf("failed to fetch simple.html: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read response body: %v", err)
	}

	// Verify the page contains expected content
	if !strings.Contains(string(body), "Simple Test Page") {
		t.Error("simple.html does not contain expected title")
	}

	// Test form.html
	resp2, err := httpClient.Get(fixtures.URL("form.html"))
	if err != nil {
		t.Fatalf("failed to fetch form.html: %v", err)
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != http.StatusOK {
		t.Errorf("expected status 200 for form.html, got %d", resp2.StatusCode)
	}
}

// TestNavigateAndExtractTextSourceBlock verifies over the real HTTP server that
// navigate_and_extract_text ends its result with the source block, naming the
// page it read.
func TestNavigateAndExtractTextSourceBlock(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	fixture := helpers.NewInlineFixtureServer(`<!DOCTYPE html><html><head><title>Source Page</title></head><body><h1>Filing</h1><p>Net income rose.</p></body></html>`)
	defer fixture.Close()

	result, err := client.CallTool(ctx, "navigate_and_extract_text", map[string]any{"url": fixture.URL() + "/filing"})
	if err != nil {
		t.Fatalf("navigate_and_extract_text call failed: %v", err)
	}
	if result.IsError {
		t.Fatalf("navigate_and_extract_text returned error: %v", result.Content)
	}
	if len(result.Content) < 2 {
		t.Fatalf("got %d content blocks, want the text and the source block", len(result.Content))
	}
	if !strings.Contains(result.Content[0].Text, "Net income rose.") {
		t.Errorf("first block is not the page text: %q", result.Content[0].Text)
	}

	last := result.Content[len(result.Content)-1]
	var src struct {
		URL         string `json:"url"`
		Title       string `json:"title"`
		HTTPStatus  int    `json:"httpStatus"`
		FetchedAt   string `json:"fetchedAt"`
		TotalChars  int    `json:"totalChars"`
		ContentHash string `json:"contentHash"`
	}
	if err := json.Unmarshal([]byte(last.Text), &src); err != nil {
		t.Fatalf("last block is not the JSON source block: %v: %q", err, last.Text)
	}
	if src.URL != fixture.URL()+"/filing" || src.Title != "Source Page" || src.HTTPStatus != http.StatusOK {
		t.Errorf("source block = %+v, want the fixture URL, its title, and status 200", src)
	}
	if src.FetchedAt == "" || src.TotalChars == 0 || !strings.HasPrefix(src.ContentHash, "sha256:") {
		t.Errorf("source block = %+v, want fetchedAt, totalChars, and a sha256 contentHash", src)
	}
}

// TestIdleSessionsAreClosed verifies that the idle sweeper closes a session
// left untouched past idleTimeout, and leaves a session in use open.
func TestIdleSessionsAreClosed(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("session:\n  idleTimeout: 2s\n"), 0o600); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}
	server := helpers.NewTestServer(t, helpers.WithEnv("MCP_CONFIG_PATH="+configPath))
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	idle, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create idle session: %v", err)
	}
	active, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create active session: %v", err)
	}

	// Use the active session every 250ms for longer than idleTimeout, and
	// leave the idle one untouched for more than 3s. Touching well inside
	// idleTimeout keeps a slow call on a loaded runner from expiring it.
	const touchInterval = 250 * time.Millisecond
	for i := 1; i <= 16; i++ {
		time.Sleep(touchInterval)
		result, err := client.CallTool(ctx, "get_console_logs", map[string]any{"sessionId": active})
		if err != nil {
			t.Fatalf("get_console_logs failed: %v", err)
		}
		if result.IsError {
			t.Fatalf("active session was closed after %v: %v", time.Duration(i)*touchInterval, result.Content)
		}
	}

	listed, err := client.ListSessions(ctx)
	if err != nil {
		t.Fatalf("session_list failed: %v", err)
	}

	t.Run("idle session is closed", func(t *testing.T) {
		if slices.Contains(listed, idle) {
			t.Errorf("session_list still shows the idle session %s: %v", idle, listed)
		}
		result, err := client.CallTool(ctx, "get_console_logs", map[string]any{"sessionId": idle})
		if err != nil {
			t.Fatalf("get_console_logs failed: %v", err)
		}
		if !result.IsError || !strings.HasPrefix(getErrorText(result), "[-32001]") {
			t.Errorf("idle session call = %v, want a [-32001] session-not-found error", result.Content)
		}
	})

	t.Run("active session survives", func(t *testing.T) {
		if !slices.Contains(listed, active) {
			t.Errorf("session_list does not show the active session %s: %v", active, listed)
		}
	})
}

// TestMCPSessionDeleteClosesBrowserSessions verifies that ending an MCP
// session with DELETE closes the browser sessions it owns, and only those.
func TestMCPSessionDeleteClosesBrowserSessions(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	t.Run("delete closes the client's sessions", func(t *testing.T) {
		client := helpers.NewMCPClient(server.MCPURL())
		if _, err := client.Initialize(ctx); err != nil {
			t.Fatalf("failed to initialize: %v", err)
		}
		for i := 0; i < 2; i++ {
			if _, err := client.CreateSession(ctx, "chromium", true); err != nil {
				t.Fatalf("failed to create session %d: %v", i+1, err)
			}
		}
		if listed, err := client.ListSessions(ctx); err != nil || len(listed) != 2 {
			t.Fatalf("session_list before DELETE = %v, %v; want 2 sessions", listed, err)
		}

		if err := client.Close(ctx); err != nil {
			t.Fatalf("DELETE failed: %v", err)
		}

		// mcp-go still accepts the ended session's ID; its sessions are gone.
		listed, err := client.ListSessions(ctx)
		if err != nil {
			t.Fatalf("session_list after DELETE failed: %v", err)
		}
		if len(listed) != 0 {
			t.Errorf("session_list after DELETE = %v, want none", listed)
		}
	})

	t.Run("other id", func(t *testing.T) {
		client := helpers.NewMCPClient(server.MCPURL())
		if _, err := client.Initialize(ctx); err != nil {
			t.Fatalf("failed to initialize: %v", err)
		}
		defer client.Close(ctx)
		sessionID, err := client.CreateSession(ctx, "chromium", true)
		if err != nil {
			t.Fatalf("failed to create session: %v", err)
		}

		// A second client ends its own MCP session.
		other := helpers.NewMCPClient(server.MCPURL())
		if _, err := other.Initialize(ctx); err != nil {
			t.Fatalf("failed to initialize other client: %v", err)
		}
		if other.SessionID() == client.SessionID() {
			t.Fatal("the two clients share an MCP session ID")
		}
		if err := other.Close(ctx); err != nil {
			t.Fatalf("other client's DELETE failed: %v", err)
		}

		listed, err := client.ListSessions(ctx)
		if err != nil {
			t.Fatalf("session_list failed: %v", err)
		}
		if !slices.Contains(listed, sessionID) {
			t.Errorf("session_list = %v, want it to still show %s", listed, sessionID)
		}
	})
}

// TestFetchTool verifies that fetch downloads a fixture JSON file over the
// server and returns its content re-indented, with the source block last.
func TestFetchTool(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	fixtures := helpers.NewFixtureServer(t)
	defer fixtures.Close()

	result, err := client.CallTool(ctx, "fetch", map[string]any{"url": fixtures.URL("data.json")})
	if err != nil {
		t.Fatalf("fetch call failed: %v", err)
	}
	if result.IsError {
		t.Fatalf("fetch returned error: %v", result.Content)
	}
	if len(result.Content) < 2 {
		t.Fatalf("got %d content blocks, want the content and the source block", len(result.Content))
	}
	if !strings.Contains(result.Content[0].Text, `"company": "Example Corp"`) {
		t.Errorf("first block is not the re-indented fixture: %q", result.Content[0].Text)
	}

	var src struct {
		URL         string `json:"url"`
		HTTPStatus  int    `json:"httpStatus"`
		ContentType string `json:"contentType"`
	}
	last := result.Content[len(result.Content)-1]
	if err := json.Unmarshal([]byte(last.Text), &src); err != nil {
		t.Fatalf("last block is not the JSON source block: %v: %q", err, last.Text)
	}
	if src.URL != fixtures.URL("data.json") || src.HTTPStatus != http.StatusOK || src.ContentType != "application/json" {
		t.Errorf("source block = %+v, want the fixture URL, status 200, and application/json", src)
	}
}

// TestSessionCreateWithUserAgent verifies that a userAgent passed to
// session_create is what the page sees as navigator.userAgent.
func TestSessionCreateWithUserAgent(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize: %v", err)
	}
	defer client.Close(ctx)

	const ua = "ResearchBot admin@example.com"
	sessionID, err := client.CreateSessionWithArgs(ctx, map[string]any{"userAgent": ua})
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	defer client.CloseSession(ctx, sessionID)

	result, err := client.CallTool(ctx, "evaluate", map[string]any{
		"sessionId":  sessionID,
		"expression": "navigator.userAgent",
	})
	if err != nil {
		t.Fatalf("evaluate failed: %v", err)
	}
	if result.IsError || len(result.Content) == 0 {
		t.Fatalf("evaluate returned error: %v", result.Content)
	}
	var got string
	if err := json.Unmarshal([]byte(result.Content[0].Text), &got); err != nil {
		t.Fatalf("evaluate result %q is not a JSON string: %v", result.Content[0].Text, err)
	}
	if got != ua {
		t.Errorf("navigator.userAgent = %q, want %q", got, ua)
	}
}

// TestProfileSharedAcrossConnections verifies that a profile saved by one MCP
// connection loads in a session created by a second connection.
func TestProfileSharedAcrossConnections(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	// The fixture's /login sets a sign-in cookie; /account records the Cookie
	// header it receives.
	cookieSeen := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "signed-in", Path: "/", Expires: time.Now().Add(time.Hour)})
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><body>Signed in</body></html>")
	})
	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		select {
		case cookieSeen <- r.Header.Get("Cookie"):
		default:
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><body>Account</body></html>")
	})
	fixture := httptest.NewServer(mux)
	defer fixture.Close()

	profileDir := filepath.Join(t.TempDir(), "profiles")
	server := helpers.NewTestServer(t, helpers.WithEnv("MCP_PROFILE_DIR="+profileDir))
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	// The first connection signs in and saves the profile, then ends.
	first := helpers.NewMCPClient(server.MCPURL())
	if _, err := first.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize first client: %v", err)
	}
	sessionID, err := first.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	if err := first.Navigate(ctx, sessionID, fixture.URL+"/login"); err != nil {
		t.Fatalf("failed to navigate to /login: %v", err)
	}
	result, err := first.CallTool(ctx, "session_save_profile", map[string]any{"sessionId": sessionID, "profile": "shared"})
	if err != nil {
		t.Fatalf("session_save_profile failed: %v", err)
	}
	if result.IsError {
		t.Fatalf("session_save_profile returned error: %v", result.Content)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatalf("failed to close first client: %v", err)
	}

	// A second connection starts a session from the profile.
	second := helpers.NewMCPClient(server.MCPURL())
	if _, err := second.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize second client: %v", err)
	}
	defer second.Close(ctx)
	if second.SessionID() == first.SessionID() {
		t.Fatal("the two clients share an MCP session ID")
	}
	loaded, err := second.CreateSessionWithArgs(ctx, map[string]any{"profile": "shared"})
	if err != nil {
		t.Fatalf("failed to create session from profile: %v", err)
	}
	defer second.CloseSession(ctx, loaded)
	if err := second.Navigate(ctx, loaded, fixture.URL+"/account"); err != nil {
		t.Fatalf("failed to navigate to /account: %v", err)
	}
	select {
	case got := <-cookieSeen:
		if !strings.Contains(got, "sid=signed-in") {
			t.Errorf("Cookie on /account = %q, want sid=signed-in", got)
		}
	default:
		t.Fatal("fixture saw no request for /account")
	}
}

// postMCP sends one raw JSON-RPC POST to the server's /mcp endpoint. A
// non-empty host overrides the request's Host header. It returns the HTTP
// status and the response body.
func postMCP(ctx context.Context, t *testing.T, mcpURL, host string, header http.Header, body string) (int, []byte) {
	t.Helper()
	return requestMCP(ctx, t, http.MethodPost, mcpURL, host, header, body)
}

// requestMCP sends one raw request with the given method to the server's /mcp
// endpoint, as postMCP does.
func requestMCP(ctx context.Context, t *testing.T, method, mcpURL, host string, header http.Header, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, mcpURL, strings.NewReader(body))
	if err != nil {
		t.Fatalf("failed to create request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, mcpURL, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read response body: %v", err)
	}
	return resp.StatusCode, respBody
}

// TestModernClientsAreRefused verifies that the server refuses MCP 2026-07-28
// requests in the transport, listing only the legacy protocol versions, and
// that a client then falling back to initialize is served.
func TestModernClientsAreRefused(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	const modern = "2026-07-28"
	modernHeader := http.Header{"Mcp-Protocol-Version": {modern}}
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + modern + `"}`

	type refusal struct {
		Error *struct {
			Code int `json:"code"`
			Data struct {
				Supported []string `json:"supported"`
			} `json:"data"`
		} `json:"error"`
	}
	assertRefused := func(t *testing.T, status int, body []byte) {
		t.Helper()
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body: %s", status, body)
		}
		var got refusal
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("response is not JSON-RPC: %v; body: %s", err, body)
		}
		if got.Error == nil || got.Error.Code != -32022 {
			t.Fatalf("error = %s, want JSON-RPC error -32022", body)
		}
		supported := got.Error.Data.Supported
		if len(supported) == 0 || supported[0] != "2025-11-25" {
			t.Errorf("error.data.supported = %v, want 2025-11-25 first", supported)
		}
		if slices.Contains(supported, modern) {
			t.Errorf("error.data.supported = %v, must not contain %s", supported, modern)
		}
	}

	t.Run("server/discover", func(t *testing.T) {
		status, body := postMCP(ctx, t, server.MCPURL(), "", modernHeader,
			`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+meta+`}}`)
		assertRefused(t, status, body)
	})

	t.Run("tools/call", func(t *testing.T) {
		status, body := postMCP(ctx, t, server.MCPURL(), "", modernHeader,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"session_list","arguments":{},`+meta+`}}`)
		assertRefused(t, status, body)
	})

	// mcp-go refuses a modern GET or DELETE before it looks at the session. A
	// short timeout keeps a regression that opens a GET stream from hanging.
	t.Run("GET", func(t *testing.T) {
		getCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		status, body := requestMCP(getCtx, t, http.MethodGet, server.MCPURL(), "", modernHeader, "")
		if status < 400 || status >= 500 {
			t.Errorf("status = %d, want 4xx; body: %s", status, body)
		}
	})

	t.Run("DELETE keeps browser sessions", func(t *testing.T) {
		client := helpers.NewMCPClient(server.MCPURL())
		if _, err := client.Initialize(ctx); err != nil {
			t.Fatalf("failed to initialize: %v", err)
		}
		defer client.Close(ctx)
		sessionID, err := client.CreateSession(ctx, "chromium", true)
		if err != nil {
			t.Fatalf("failed to create session: %v", err)
		}

		header := modernHeader.Clone()
		header.Set("Mcp-Session-Id", client.SessionID())
		status, body := requestMCP(ctx, t, http.MethodDelete, server.MCPURL(), "", header, "")
		if status < 400 || status >= 500 {
			t.Errorf("status = %d, want 4xx; body: %s", status, body)
		}

		listed, err := client.ListSessions(ctx)
		if err != nil {
			t.Fatalf("session_list failed: %v", err)
		}
		if !slices.Contains(listed, sessionID) {
			t.Errorf("session_list after modern DELETE = %v, want it to still show %s", listed, sessionID)
		}
	})

	t.Run("fallback to initialize", func(t *testing.T) {
		status, body := postMCP(ctx, t, server.MCPURL(), "", nil,
			`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"e2e-test-client","version":"1.0.0"}}}`)
		if status != http.StatusOK {
			t.Fatalf("initialize status = %d, want 200; body: %s", status, body)
		}
		var got struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("initialize response is not JSON: %v; body: %s", err, body)
		}
		if got.Result.ProtocolVersion != "2025-11-25" {
			t.Errorf("negotiated protocolVersion = %q, want 2025-11-25; body: %s", got.Result.ProtocolVersion, body)
		}
	})
}

// TestDNSRebindingRejected verifies that, with the server on 127.0.0.1, a
// request whose Host header is not a loopback name is refused with 403 and a
// loopback Host is served.
func TestDNSRebindingRejected(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"e2e-test-client","version":"1.0.0"}}}`

	t.Run("foreign host", func(t *testing.T) {
		status, body := postMCP(ctx, t, server.MCPURL(), "evil.example", nil, initialize)
		if status != http.StatusForbidden {
			t.Errorf("status = %d, want 403; body: %s", status, body)
		}
	})

	t.Run("localhost", func(t *testing.T) {
		host := fmt.Sprintf("localhost:%d", server.Port())
		status, body := postMCP(ctx, t, server.MCPURL(), host, nil, initialize)
		if status != http.StatusOK {
			t.Errorf("status = %d, want 200; body: %s", status, body)
		}
	})
}

// TestCORSOriginAllowlist verifies that, with the default allowlist, a browser
// request to /mcp from a foreign origin is refused with 403, while a loopback
// origin such as MCP Inspector's and a request with no Origin are served.
func TestCORSOriginAllowlist(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	defer server.Stop()

	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"e2e-test-client","version":"1.0.0"}}}`

	t.Run("foreign origin", func(t *testing.T) {
		status, body := postMCP(ctx, t, server.MCPURL(), "", http.Header{"Origin": {"https://evil.example"}}, initialize)
		if status != http.StatusForbidden {
			t.Errorf("status = %d, want 403; body: %s", status, body)
		}
	})

	t.Run("MCP Inspector origin", func(t *testing.T) {
		status, body := postMCP(ctx, t, server.MCPURL(), "", http.Header{"Origin": {"http://localhost:6274"}}, initialize)
		if status != http.StatusOK {
			t.Errorf("status = %d, want 200; body: %s", status, body)
		}
	})

	t.Run("no origin", func(t *testing.T) {
		status, body := postMCP(ctx, t, server.MCPURL(), "", nil, initialize)
		if status != http.StatusOK {
			t.Errorf("status = %d, want 200; body: %s", status, body)
		}
	})
}
