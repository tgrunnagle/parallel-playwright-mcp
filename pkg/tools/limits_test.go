package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestNavigateAndExtractTextTemporarySession checks that navigate_and_extract_text
// reports the maxTotal limit when its temporary session cannot be created.
func TestNavigateAndExtractTextTemporarySession(t *testing.T) {
	mgr := &mockSessionManager{
		createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, &session.LimitError{Limit: session.LimitMaxTotal, Value: 3}
		},
	}
	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "navigate_and_extract_text", Arguments: map[string]any{"url": "https://example.com"}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "maxTotal") {
		t.Errorf("result = %q (error %v), want a [-32603] error naming maxTotal", text, result.IsError)
	}
}

// TestPerPrincipalLimitResult checks that hitting maxPerPrincipal tells the
// caller to close one of its own sessions, and how to find them.
func TestPerPrincipalLimitResult(t *testing.T) {
	limit := &session.LimitError{Limit: session.LimitMaxPerPrincipal, Value: 2}
	for name, handler := range map[string]func(*mockSessionManager) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error){
		"session_create": func(m *mockSessionManager) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return SessionCreateHandler(m, DefaultTimeoutConfig(), nil, true, nil)
		},
		"navigate_and_extract_text": func(m *mockSessionManager) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return NavigateAndExtractTextHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
				return nil, limit
			}}
			result, err := handler(mgr)(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: name, Arguments: map[string]any{"url": "https://example.com"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			text := extractTextContent(result.Content)
			for _, want := range []string{"[-32603]", "maxPerPrincipal (2)", "session_close", "session_list"} {
				if !result.IsError || !strings.Contains(text, want) {
					t.Errorf("result = %q, want an error containing %q", text, want)
				}
			}
			if name == "navigate_and_extract_text" && !mgr.lastCreateOpts.Temporary {
				t.Error("navigate_and_extract_text's session is not marked Temporary")
			}
		})
	}
}

// TestEngineErrorThroughHandlers checks that session_create and a
// temporary-session tool map a creation the engine refused through
// engineErrorResult: [-32003] naming the engine when it is not responding,
// [-32603] when it was lost, and [-32603] at the browser process limit.
func TestEngineErrorThroughHandlers(t *testing.T) {
	handlers := map[string]func(*mockSessionManager) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error){
		"session_create": func(m *mockSessionManager) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return SessionCreateHandler(m, DefaultTimeoutConfig(), nil, true, nil)
		},
		"navigate_and_extract_text": func(m *mockSessionManager) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return NavigateAndExtractTextHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
		},
	}
	errs := []struct {
		name string
		err  error
		want []string
	}{
		{"unresponsive", fmt.Errorf("failed to create browser context: %w", &browser.EngineUnresponsiveError{BrowserType: browser.BrowserChromium}),
			[]string{"[-32003]", "the chromium engine is not responding"}},
		{"lost", fmt.Errorf("failed to create browser context: %w", browser.ErrEngineLost),
			[]string{"[-32603]", "the browser engine was lost"}},
		{"process limit", fmt.Errorf("failed to create browser context: %w", &browser.ProcessLimitError{Max: 2}),
			[]string{"[-32603]", "Browser limit reached: the server-wide limit of browser.maxProcesses (2) browser processes is in use."}},
	}
	for name, handler := range handlers {
		for _, e := range errs {
			t.Run(name+"/"+e.name, func(t *testing.T) {
				mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
					return nil, e.err
				}}
				result, err := handler(mgr)(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: name, Arguments: map[string]any{"url": "https://example.com"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				text := extractTextContent(result.Content)
				for _, want := range e.want {
					if !result.IsError || !strings.HasPrefix(text, e.want[0]) || !strings.Contains(text, want) {
						t.Errorf("result = %q, want an error starting %s and containing %q", text, e.want[0], want)
					}
				}
			})
		}
	}
}
