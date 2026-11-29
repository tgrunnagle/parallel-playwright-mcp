package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestNavigateAndExtractTextTemporarySession checks that navigate_and_extract_text
// asks for a temporary session, so it counts toward maxTotal only, and reports
// the total limit when it is reached.
func TestNavigateAndExtractTextTemporarySession(t *testing.T) {
	mgr := &mockSessionManager{
		createSessionFunc: func(context.Context, string, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, &session.LimitError{Limit: session.LimitMaxTotal, Value: 3}
		},
	}
	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "navigate_and_extract_text", Arguments: map[string]any{"url": "https://example.com"}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if !mgr.lastCreateOpts.Temporary {
		t.Error("navigate_and_extract_text did not ask for a temporary session")
	}
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "maxTotal") {
		t.Errorf("result = %q (error %v), want a [-32603] error naming maxTotal", text, result.IsError)
	}
}
