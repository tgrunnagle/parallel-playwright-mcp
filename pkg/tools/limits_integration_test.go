//go:build integration

package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestNavigateAndExtractTextLimitsIntegration checks that the temporary session
// of navigate_and_extract_text counts toward maxTotal only: it still works when
// the connection is at maxPerConnection, and is refused at maxTotal.
func TestNavigateAndExtractTextLimitsIntegration(t *testing.T) {
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true})
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Failed to start pool: %v", err)
	}
	defer pool.Stop(ctx)
	mgr := session.NewManagerWithOptions(pool, session.ManagerOptions{MaxPerConnection: 1, MaxTotal: 2})
	defer mgr.CloseAll(ctx)

	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	call := func() *mcp.CallToolResult {
		t.Helper()
		result, err := handler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "navigate_and_extract_text", Arguments: map[string]any{
				"url": "data:text/html,<html><body><p>Limits fixture</p></body></html>",
			}},
		})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		return result
	}

	// Tool calls without a client session are owned by the empty MCP session ID.
	if _, err := mgr.CreateSession(ctx, "", session.SessionOptions{}); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("CreateSession failed: %v", err)
	}
	if _, err := mgr.CreateSession(ctx, "", session.SessionOptions{}); !errors.Is(err, session.ErrSessionLimit) {
		t.Fatalf("second CreateSession error = %v, want the per-connection limit", err)
	}

	t.Run("per-connection limit reached", func(t *testing.T) {
		result := call()
		text := extractTextContent(result.Content)
		if result.IsError {
			t.Fatalf("navigate_and_extract_text failed at maxPerConnection: %s", text)
		}
		if !strings.Contains(text, "Limits fixture") {
			t.Errorf("text = %q, want the fixture's text", text)
		}
	})

	t.Run("total limit", func(t *testing.T) {
		if _, err := mgr.CreateSession(ctx, "other-connection", session.SessionOptions{}); err != nil {
			t.Fatalf("CreateSession for another connection failed: %v", err)
		}
		result := call()
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32603]") {
			t.Fatalf("result = %q (error %v), want a [-32603] error", text, result.IsError)
		}
		if !strings.Contains(text, "maxTotal") {
			t.Errorf("error %q does not name maxTotal", text)
		}
	})
}
