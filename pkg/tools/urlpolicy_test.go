package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestURLPolicyCheck calls each browser tool that takes a URL with URLs the
// policy refuses, on a manager that fails the test if a session is created or
// looked up: the check runs before any browser call.
func TestURLPolicyCheck(t *testing.T) {
	tools := []struct {
		name    string
		handler func(session.BrowserSessionManager) server.ToolHandlerFunc
		args    map[string]any
	}{
		{"navigate", func(m session.BrowserSessionManager) server.ToolHandlerFunc {
			return NavigateHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		}, map[string]any{"sessionId": "sess-x"}},
		{"get_links", func(m session.BrowserSessionManager) server.ToolHandlerFunc {
			return GetLinksHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		}, map[string]any{"sessionId": "sess-x"}},
		{"navigate_and_extract_text", func(m session.BrowserSessionManager) server.ToolHandlerFunc {
			return NavigateAndExtractTextHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		}, map[string]any{}},
	}
	urls := []struct {
		url  string
		want string
	}{
		{"file:///etc/passwd", `scheme "file"`},
		{"chrome://version", `scheme "chrome"`},
		{"view-source:https://example.com", `scheme "view-source"`},
		{"http:127.0.0.1/", "URL has no host"},
		{"javascript:document.title='x'", `scheme "javascript"`},
		{"JavaScript:alert(1)", `scheme "javascript"`},
		{"example.com/page", noSchemeReason},
		{"about:srcdoc", `scheme "about"`},
		{"https:///path", "URL has no host"},
	}
	for _, tool := range tools {
		for _, u := range urls {
			t.Run(tool.name+" "+u.url, func(t *testing.T) {
				mgr := &mockSessionManager{
					createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
						t.Error("a session was created for a refused URL")
						return nil, context.Canceled
					},
					getSessionFunc: func(string) (*session.BrowserSession, bool) {
						t.Error("a session was looked up for a refused URL")
						return nil, false
					},
				}
				args := map[string]any{"url": u.url}
				for k, v := range tool.args {
					args[k] = v
				}
				result, err := tool.handler(mgr)(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: tool.name, Arguments: args},
				})
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				text := extractTextContent(result.Content)
				if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, u.want) {
					t.Errorf("want [-32602] containing %q, got %q", u.want, text)
				}
			})
		}
	}
}

// TestCheckURLAccepts checks the URLs each use accepts.
func TestCheckURLAccepts(t *testing.T) {
	var p *URLPolicy
	for _, tc := range []struct {
		url string
		use urlUse
		ok  bool
	}{
		{"about:blank", useBrowser, true},
		{"data:text/html,<p>hi</p>", useBrowser, true},
		{"https://example.com/", useBrowser, true},
		{"http://example.com:8080/x?y=1", useBrowser, true},
		{"about:blank", useFetch, false},
		{"data:text/plain,hi", useFetch, false},
		{"https://example.com/", useFetch, true},
	} {
		_, err := p.checkURL(context.Background(), tc.url, tc.use)
		if (err == nil) != tc.ok {
			t.Errorf("checkURL(%q, %d) error = %v, want ok=%v", tc.url, tc.use, err, tc.ok)
		}
	}
}
