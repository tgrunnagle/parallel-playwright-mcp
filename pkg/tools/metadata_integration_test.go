//go:build integration

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

// TestNavigateAndExtractTextTimeoutIntegration checks that the timeout argument
// bounds navigate_and_extract_text's navigation, not just its context.
func TestNavigateAndExtractTextTimeoutIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	mux := http.NewServeMux()
	mux.HandleFunc("/fast", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body><p>fast</p></body></html>")
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body><p>slow</p></body></html>")
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
	call := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := handler(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "navigate_and_extract_text", Arguments: args},
		})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		return result
	}

	// Launch the browser first, so the timed call measures only its navigation.
	if warm := call(map[string]any{"url": ts.URL + "/fast"}); warm.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(warm))
		t.Fatalf("warm-up call failed: %s", extractTextContent(warm.Content))
	}

	start := time.Now()
	result := call(map[string]any{"url": ts.URL + "/slow", "timeout": float64(500)})
	elapsed := time.Since(start)

	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32003]") {
		t.Errorf("result = %q (error %v), want a [-32003] timeout error", text, result.IsError)
	}
	// The 500 ms budget plus headroom for a loaded CI runner, well short of the
	// 2 s the page takes to load.
	const limit = 1800 * time.Millisecond
	if elapsed > limit {
		t.Errorf("call took %v, want at most %v", elapsed, limit)
	}
}

// TestInspectionSelectorMissingIntegration checks that the inspection tools that
// take a selector fail at once with [-32002] when it matches nothing, instead of
// waiting out the element timeout as a bare locator would.
func TestInspectionSelectorMissingIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ctx := context.Background()

	// A long element timeout makes waiting on the locator unmistakable.
	timeouts := DefaultTimeoutConfig()
	timeouts.Element = 10 * time.Second
	timeouts.Default = 10 * time.Second

	created, err := SessionCreateHandler(mgr, timeouts, nil, true, nil)(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "session_create", Arguments: map[string]any{}},
	})
	if err != nil {
		t.Fatalf("session_create returned error: %v", err)
	}
	if created.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(created))
		t.Fatalf("session_create failed: %s", extractTextContent(created.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(created.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	nav, err := NavigateHandler(mgr, timeouts, nil, nil)(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{
			"sessionId": sessionID,
			"url":       "data:text/html,<html><body><p>Only a paragraph</p></body></html>",
		}},
	})
	if err != nil || nav.IsError {
		t.Fatalf("navigate failed: %v %s", err, extractTextContent(nav.Content))
	}

	// Far enough below the 10 s element timeout to show the call did not wait
	// for it, with headroom for a loaded CI runner.
	const limit = 5 * time.Second
	for _, tc := range []struct {
		name    string
		handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)
	}{
		{"extract_text", ExtractTextHandler(mgr, timeouts, DefaultResponseConfig())},
		{"get_html", GetHTMLHandler(mgr, timeouts, DefaultResponseConfig())},
		{"screenshot", ScreenshotHandler(mgr, timeouts)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			result, err := tc.handler(ctx, mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: tc.name, Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "role=main",
				}},
			})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32002]") {
				t.Errorf("result = %q, want [-32002]", text)
			}
			if elapsed >= limit {
				t.Errorf("took %v, want under %v", elapsed, limit)
			}
		})
	}

	// A selector Playwright cannot parse is an invalid parameter, reported with
	// the parser's message, not an element to look for.
	t.Run("malformed selector", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)
		}{
			{"extract_text", ExtractTextHandler(mgr, timeouts, DefaultResponseConfig())},
			{"get_html", GetHTMLHandler(mgr, timeouts, DefaultResponseConfig())},
			{"screenshot", ScreenshotHandler(mgr, timeouts)},
		} {
			start := time.Now()
			result, err := tc.handler(ctx, mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: tc.name, Arguments: map[string]any{
					"sessionId": sessionID,
					"selector":  "div[[[bad",
				}},
			})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("%s returned error: %v", tc.name, err)
			}
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "(parameter: selector)") {
				t.Errorf("%s = %q, want [-32602] naming selector", tc.name, text)
			}
			if !strings.Contains(text, "while parsing css selector") {
				t.Errorf("%s = %q, want the parser's message", tc.name, text)
			}
			if strings.Contains(text, "ensure the element exists") {
				t.Errorf("%s = %q, should not suggest the element is missing", tc.name, text)
			}
			if elapsed >= limit {
				t.Errorf("%s took %v, want under %v", tc.name, elapsed, limit)
			}
		}
	})
}
