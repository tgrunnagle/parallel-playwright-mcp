//go:build integration

package tools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestNavigateAndExtractTextLimitsIntegration checks that the temporary session
// of navigate_and_extract_text counts toward maxTotal: it works while a slot is
// free, and is refused at maxTotal.
func TestNavigateAndExtractTextLimitsIntegration(t *testing.T) {
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true, ReadEngine: ReadEngine()})
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Failed to start pool: %v", err)
	}
	defer pool.Stop(ctx)
	mgr := session.NewManagerWithOptions(pool, session.ManagerOptions{MaxTotal: 2})
	defer mgr.CloseAll(ctx)

	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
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

	if _, err := mgr.CreateSession(ctx, session.SessionOptions{}); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("CreateSession failed: %v", err)
	}

	t.Run("a slot is free", func(t *testing.T) {
		result := call()
		text := extractTextContent(result.Content)
		if result.IsError {
			t.Fatalf("navigate_and_extract_text failed with a slot free: %s", text)
		}
		if !strings.Contains(text, "Limits fixture") {
			t.Errorf("text = %q, want the fixture's text", text)
		}
	})

	t.Run("total limit", func(t *testing.T) {
		if _, err := mgr.CreateSession(ctx, session.SessionOptions{}); err != nil {
			t.Fatalf("second CreateSession failed: %v", err)
		}
		if _, err := mgr.CreateSession(ctx, session.SessionOptions{}); !errors.Is(err, session.ErrSessionLimit) {
			t.Fatalf("third CreateSession error = %v, want the maxTotal limit", err)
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

// TestNavigateAndExtractTextTimeoutClosesSession checks that a
// navigate_and_extract_text call that times out still closes its temporary
// session's browser context through the pool.
func TestNavigateAndExtractTextTimeoutClosesSession(t *testing.T) {
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true, ReadEngine: ReadEngine()})
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Failed to start pool: %v", err)
	}
	defer pool.Stop(ctx)
	mgr := session.NewManager(pool)
	defer mgr.CloseAll(ctx)

	// A fixture that never responds, until the test ends.
	hang := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	}))
	defer ts.Close()
	defer close(hang)

	// Warm the browser so the call's budget goes to the navigation.
	warm, err := mgr.CreateSession(ctx, session.SessionOptions{})
	if err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("CreateSession failed: %v", err)
	}
	if err := mgr.CloseSession(ctx, warm.ID); err != nil {
		t.Fatal(err)
	}
	active := func() int { return pool.Stats().Browsers[browser.BrowserChromium].ActiveContexts }
	before := active()

	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
	result, err := handler(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "navigate_and_extract_text", Arguments: map[string]any{
			"url":     ts.URL,
			"timeout": float64(2000), // as JSON decodes it
		}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("navigate_and_extract_text succeeded against a fixture that never responds: %s", extractTextContent(result.Content))
	}

	// The close may finish in the background when the call's context ends
	// during it, so wait for it rather than checking once.
	deadline := time.Now().Add(15 * time.Second)
	for active() != before {
		if time.Now().After(deadline) {
			t.Fatalf("ActiveContexts = %d after the timed-out call, want %d", active(), before)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, ok := mgr.GetSession(context.Background(), warm.ID); ok {
		t.Error("the closed warm-up session is still held")
	}

	// A page whose load never fires is read as it is, and its session closed too.
	notReady := startNotReadyServer(t)
	result, err = handler(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "navigate_and_extract_text", Arguments: map[string]any{
			"url":     notReady.URL + "/never-loads",
			"timeout": float64(2000),
		}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if blocks := integrationTextBlocks(t, result); result.IsError || !strings.Contains(blocks[len(blocks)-1], `"loadTimedOut":true`) {
		t.Fatalf("result = %q (error %v), want the page read with loadTimedOut", blocks, result.IsError)
	}
	deadline = time.Now().Add(15 * time.Second)
	for active() != before {
		if time.Now().After(deadline) {
			t.Fatalf("ActiveContexts = %d after the loadTimedOut call, want %d", active(), before)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
