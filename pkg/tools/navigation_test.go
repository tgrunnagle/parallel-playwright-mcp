package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	pkgerrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// mockPage is a mock implementation of playwright.Page for testing.
type mockPage struct {
	playwright.Page
	gotoFunc      func(url string, opts playwright.PageGotoOptions) (playwright.Response, error)
	goBackFunc    func(opts playwright.PageGoBackOptions) (playwright.Response, error)
	goForwardFunc func(opts playwright.PageGoForwardOptions) (playwright.Response, error)
	reloadFunc    func(opts playwright.PageReloadOptions) (playwright.Response, error)
	urlFunc       func() string
	titleFunc     func() (string, error)
}

func (m *mockPage) Title() (string, error) {
	if m.titleFunc != nil {
		return m.titleFunc()
	}
	return "Example", nil
}

func (m *mockPage) WaitForLoadState(...playwright.PageWaitForLoadStateOptions) error {
	return nil
}

func (m *mockPage) Goto(url string, opts ...playwright.PageGotoOptions) (playwright.Response, error) {
	if m.gotoFunc != nil {
		opt := playwright.PageGotoOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.gotoFunc(url, opt)
	}
	return nil, nil
}

func (m *mockPage) GoBack(opts ...playwright.PageGoBackOptions) (playwright.Response, error) {
	if m.goBackFunc != nil {
		opt := playwright.PageGoBackOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.goBackFunc(opt)
	}
	return nil, nil
}

func (m *mockPage) GoForward(opts ...playwright.PageGoForwardOptions) (playwright.Response, error) {
	if m.goForwardFunc != nil {
		opt := playwright.PageGoForwardOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.goForwardFunc(opt)
	}
	return nil, nil
}

func (m *mockPage) Reload(opts ...playwright.PageReloadOptions) (playwright.Response, error) {
	if m.reloadFunc != nil {
		opt := playwright.PageReloadOptions{}
		if len(opts) > 0 {
			opt = opts[0]
		}
		return m.reloadFunc(opt)
	}
	return nil, nil
}

// Evaluate answers the suspected-block check the navigation tools run: no
// marker matched.
func (m *mockPage) Evaluate(expression string, arg ...any) (any, error) {
	return map[string]any{"reason": ""}, nil
}

func (m *mockPage) URL() string {
	if m.urlFunc != nil {
		return m.urlFunc()
	}
	return "https://example.com"
}

// mockResponse is a mock implementation of playwright.Response for testing.
type mockResponse struct {
	playwright.Response
	urlFunc    func() string
	statusFunc func() int
}

func (m *mockResponse) Status() int {
	if m.statusFunc != nil {
		return m.statusFunc()
	}
	return 200
}

func (m *mockResponse) URL() string {
	if m.urlFunc != nil {
		return m.urlFunc()
	}
	return "https://example.com"
}

// TestNavigateTool tests the navigate tool definition.
func TestNavigateTool(t *testing.T) {
	tool := NavigateTool()

	wantDescriptionContains(t, tool, "[-32602]", "[-32004]", "[-32003]", "httpStatus", "suspectedBlock")

	if tool.Name != "navigate" {
		t.Errorf("Expected tool name 'navigate', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify input schema has expected properties
	schema := tool.InputSchema
	if schema.Type != "object" {
		t.Errorf("Expected input schema type 'object', got '%s'", schema.Type)
	}

	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	// Check required parameters
	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["url"]; !ok {
		t.Error("Expected 'url' property in input schema")
	}
	// Check optional parameters
	if _, ok := props["waitUntil"]; !ok {
		t.Error("Expected 'waitUntil' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify sessionId and url are in required
	required := schema.Required
	foundSessionId := false
	foundUrl := false
	for _, r := range required {
		if r == "sessionId" {
			foundSessionId = true
		}
		if r == "url" {
			foundUrl = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	if !foundUrl {
		t.Error("Expected 'url' to be in required properties")
	}
}

// TestGoBackTool tests the go_back tool definition.
func TestGoBackTool(t *testing.T) {
	tool := GoBackTool()

	wantDescriptionContains(t, tool, "[-32001]", "[-32602]", "[-32004]", "[-32003]", "httpStatus", "suspectedBlock")

	if tool.Name != "go_back" {
		t.Errorf("Expected tool name 'go_back', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["waitUntil"]; !ok {
		t.Error("Expected 'waitUntil' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify sessionId is in required
	required := schema.Required
	found := false
	for _, r := range required {
		if r == "sessionId" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected 'sessionId' to be in required properties")
	}
}

// TestGoForwardTool tests the go_forward tool definition.
func TestGoForwardTool(t *testing.T) {
	tool := GoForwardTool()

	wantDescriptionContains(t, tool, "[-32001]", "[-32602]", "[-32004]", "[-32003]", "httpStatus", "suspectedBlock")

	if tool.Name != "go_forward" {
		t.Errorf("Expected tool name 'go_forward', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["waitUntil"]; !ok {
		t.Error("Expected 'waitUntil' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify sessionId is in required
	required := schema.Required
	found := false
	for _, r := range required {
		if r == "sessionId" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected 'sessionId' to be in required properties")
	}
}

// TestReloadTool tests the reload tool definition.
func TestReloadTool(t *testing.T) {
	tool := ReloadTool()

	wantDescriptionContains(t, tool, "[-32001]", "[-32602]", "[-32004]", "[-32003]", "httpStatus", "suspectedBlock")

	if tool.Name != "reload" {
		t.Errorf("Expected tool name 'reload', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	schema := tool.InputSchema
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["waitUntil"]; !ok {
		t.Error("Expected 'waitUntil' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}

	// Verify sessionId is in required
	required := schema.Required
	found := false
	for _, r := range required {
		if r == "sessionId" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected 'sessionId' to be in required properties")
	}
}

// createSessionWithMockPage creates a BrowserSession with a mockPage for testing.
func createSessionWithMockPage(page *mockPage) *session.BrowserSession {
	sess := &session.BrowserSession{
		ID:          "sess-123",
		ActiveTabID: "tab-1",
		Pages:       make(map[string]playwright.Page),
	}
	if page != nil {
		sess.Pages["tab-1"] = page
	}
	return sess
}

// TestNavigateHandler tests the navigate handler.
func TestNavigateHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"url": "https://example.com",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "empty sessionId",
			arguments: map[string]any{
				"sessionId": "",
				"url":       "https://example.com",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing url",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			expectError:    true,
			expectedResult: "url is required",
		},
		{
			name: "unknown waitUntil",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"url":       "https://example.com",
				"waitUntil": "commit",
			},
			expectError:    true,
			expectedResult: `[-32602] Invalid parameters (parameter: waitUntil) (reason: invalid waitUntil "commit": must be one of load, domcontentloaded, networkidle)`,
		},
		{
			name: "empty url",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"url":       "",
			},
			expectError:    true,
			expectedResult: "url is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"url":       "https://example.com",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"url":       "https://example.com",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful navigation",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"url":       "https://example.com",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					gotoFunc: func(url string, opts playwright.PageGotoOptions) (playwright.Response, error) {
						return nil, nil
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Navigated to https://example.com",
		},
		{
			name: "successful navigation with options",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"url":       "https://example.com",
				"waitUntil": "networkidle",
				"timeout":   float64(5000),
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					gotoFunc: func(url string, opts playwright.PageGotoOptions) (playwright.Response, error) {
						// Verify options are passed correctly
						if opts.WaitUntil == nil {
							return nil, errors.New("expected WaitUntil to be set")
						}
						// navigate passes what is left of the call's
						// timeout after the document mark, so any value in
						// (0, 5000] is right.
						if opts.Timeout == nil {
							return nil, errors.New("expected Timeout in (0, 5000], got none")
						}
						if *opts.Timeout <= 0 || *opts.Timeout > 5000 {
							return nil, fmt.Errorf("expected Timeout in (0, 5000], got %v", *opts.Timeout)
						}
						return nil, nil
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Navigated to https://example.com",
		},
		{
			name: "navigation timeout error",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"url":       "https://slow.example.com",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					gotoFunc: func(url string, opts playwright.PageGotoOptions) (playwright.Response, error) {
						return nil, errors.New("navigation timeout exceeded")
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "[-32003] Operation timed out",
		},
		{
			name: "navigation failure error",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"url":       "https://invalid.example",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					gotoFunc: func(url string, opts playwright.PageGotoOptions) (playwright.Response, error) {
						return nil, errors.New("net::ERR_NAME_NOT_RESOLVED")
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "[-32004] Navigation failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "navigate",
					Arguments: tt.arguments,
				},
			}

			ctx := context.Background()
			result, err := handler(ctx, req)

			if err != nil {
				t.Fatalf("Handler returned unexpected error: %v", err)
			}

			if result == nil {
				t.Fatal("Expected result, got nil")
			}

			text := extractTextContent(result.Content)

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
			}

			if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
				t.Errorf("Expected result to contain '%s', got '%s'", tt.expectedResult, text)
			}
		})
	}
}

// TestGoBackHandler tests the go_back handler.
func TestGoBackHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name:           "missing sessionId",
			arguments:      map[string]any{},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "empty sessionId",
			arguments: map[string]any{
				"sessionId": "",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful go_back",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					goBackFunc: func(opts playwright.PageGoBackOptions) (playwright.Response, error) {
						return &mockResponse{urlFunc: func() string { return "https://previous.example.com" }}, nil
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Navigated back to https://previous.example.com",
		},
		{
			name: "no previous page in history",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					goBackFunc: func(opts playwright.PageGoBackOptions) (playwright.Response, error) {
						return nil, nil // nil response indicates no history
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "No previous page in history",
		},
		{
			name: "go_back timeout error",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					goBackFunc: func(opts playwright.PageGoBackOptions) (playwright.Response, error) {
						return nil, errors.New("navigation timeout")
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "[-32003] Operation timed out",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := GoBackHandler(mgr, DefaultTimeoutConfig(), nil)

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "go_back",
					Arguments: tt.arguments,
				},
			}

			ctx := context.Background()
			result, err := handler(ctx, req)

			if err != nil {
				t.Fatalf("Handler returned unexpected error: %v", err)
			}

			if result == nil {
				t.Fatal("Expected result, got nil")
			}

			text := extractTextContent(result.Content)

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
			}

			if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
				t.Errorf("Expected result to contain '%s', got '%s'", tt.expectedResult, text)
			}
		})
	}
}

// TestGoForwardHandler tests the go_forward handler.
func TestGoForwardHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name:           "missing sessionId",
			arguments:      map[string]any{},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "empty sessionId",
			arguments: map[string]any{
				"sessionId": "",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful go_forward",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					goForwardFunc: func(opts playwright.PageGoForwardOptions) (playwright.Response, error) {
						return &mockResponse{urlFunc: func() string { return "https://next.example.com" }}, nil
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Navigated forward to https://next.example.com",
		},
		{
			name: "no forward page in history",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					goForwardFunc: func(opts playwright.PageGoForwardOptions) (playwright.Response, error) {
						return nil, nil // nil response indicates no forward history
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "No forward page in history",
		},
		{
			name: "go_forward navigation error",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					goForwardFunc: func(opts playwright.PageGoForwardOptions) (playwright.Response, error) {
						return nil, errors.New("network error")
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "[-32004] Navigation failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := GoForwardHandler(mgr, DefaultTimeoutConfig(), nil)

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "go_forward",
					Arguments: tt.arguments,
				},
			}

			ctx := context.Background()
			result, err := handler(ctx, req)

			if err != nil {
				t.Fatalf("Handler returned unexpected error: %v", err)
			}

			if result == nil {
				t.Fatal("Expected result, got nil")
			}

			text := extractTextContent(result.Content)

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
			}

			if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
				t.Errorf("Expected result to contain '%s', got '%s'", tt.expectedResult, text)
			}
		})
	}
}

// TestReloadHandler tests the reload handler.
func TestReloadHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
	}{
		{
			name:           "missing sessionId",
			arguments:      map[string]any{},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "empty sessionId",
			arguments: map[string]any{
				"sessionId": "",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "nil page in session",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createSessionWithMockPage(nil), true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "successful reload",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					reloadFunc: func(opts playwright.PageReloadOptions) (playwright.Response, error) {
						return nil, nil
					},
					urlFunc: func() string {
						return "https://example.com"
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Reloaded page: https://example.com",
		},
		{
			name: "reload with waitUntil option",
			arguments: map[string]any{
				"sessionId": "sess-123",
				"waitUntil": "domcontentloaded",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					reloadFunc: func(opts playwright.PageReloadOptions) (playwright.Response, error) {
						if opts.WaitUntil == nil {
							return nil, errors.New("expected WaitUntil to be set")
						}
						return nil, nil
					},
					urlFunc: func() string {
						return "https://example.com"
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    false,
			expectedResult: "Reloaded page: https://example.com",
		},
		{
			name: "reload timeout error",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				page := &mockPage{
					reloadFunc: func(opts playwright.PageReloadOptions) (playwright.Response, error) {
						return nil, errors.New("timeout exceeded waiting for page")
					},
				}
				return createSessionWithMockPage(page), true
			},
			expectError:    true,
			expectedResult: "[-32003] Operation timed out",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := ReloadHandler(mgr, DefaultTimeoutConfig(), nil)

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "reload",
					Arguments: tt.arguments,
				},
			}

			ctx := context.Background()
			result, err := handler(ctx, req)

			if err != nil {
				t.Fatalf("Handler returned unexpected error: %v", err)
			}

			if result == nil {
				t.Fatal("Expected result, got nil")
			}

			text := extractTextContent(result.Content)

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
			}

			if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
				t.Errorf("Expected result to contain '%s', got '%s'", tt.expectedResult, text)
			}
		})
	}
}

// TestBuildGotoOptions tests the buildGotoOptions helper function.
func TestBuildGotoOptions(t *testing.T) {
	tests := []struct {
		name         string
		args         map[string]any
		expectWait   bool
		waitValue    string
		expectTime   bool
		timeoutValue float64
		wantErr      bool
	}{
		{
			name:       "empty args",
			args:       map[string]any{},
			expectWait: false,
			expectTime: false,
		},
		{
			name:    "unknown waitUntil is rejected",
			args:    map[string]any{"waitUntil": "commit"},
			wantErr: true,
		},
		{
			name:    "non-string waitUntil is rejected",
			args:    map[string]any{"waitUntil": float64(1)},
			wantErr: true,
		},
		{
			name:       "null waitUntil is absent",
			args:       map[string]any{"waitUntil": nil},
			expectWait: false,
		},
		{
			name: "waitUntil load",
			args: map[string]any{
				"waitUntil": "load",
			},
			expectWait: true,
			waitValue:  "load",
		},
		{
			name: "waitUntil domcontentloaded",
			args: map[string]any{
				"waitUntil": "domcontentloaded",
			},
			expectWait: true,
			waitValue:  "domcontentloaded",
		},
		{
			name: "waitUntil networkidle",
			args: map[string]any{
				"waitUntil": "networkidle",
			},
			expectWait: true,
			waitValue:  "networkidle",
		},
		{
			name: "timeout only",
			args: map[string]any{
				"timeout": float64(5000),
			},
			expectTime:   true,
			timeoutValue: 5000,
		},
		{
			name: "all options",
			args: map[string]any{
				"waitUntil": "networkidle",
				"timeout":   float64(10000),
			},
			expectWait:   true,
			waitValue:    "networkidle",
			expectTime:   true,
			timeoutValue: 10000,
		},
		{
			name: "empty waitUntil",
			args: map[string]any{
				"waitUntil": "",
			},
			expectWait: false,
		},
		{
			name: "zero timeout",
			args: map[string]any{
				"timeout": float64(0),
			},
			expectTime: false,
		},
		{
			name: "negative timeout",
			args: map[string]any{
				"timeout": float64(-100),
			},
			expectTime: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildGotoOptions(tt.args)
			if tt.wantErr {
				var invalid *pkgerrors.InvalidParamsError
				if !errors.As(err, &invalid) || invalid.Param != "waitUntil" {
					t.Fatalf("buildGotoOptions error = %v, want an InvalidParamsError naming waitUntil", err)
				}
				for _, want := range []string{"load", "domcontentloaded", "networkidle"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not list %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("buildGotoOptions error = %v", err)
			}

			if tt.expectWait {
				if opts.WaitUntil == nil {
					t.Error("Expected WaitUntil to be set")
				}
			} else {
				if opts.WaitUntil != nil {
					t.Error("Expected WaitUntil to be nil")
				}
			}

			if tt.expectTime {
				if opts.Timeout == nil {
					t.Error("Expected Timeout to be set")
				} else if *opts.Timeout != tt.timeoutValue {
					t.Errorf("Expected timeout %f, got %f", tt.timeoutValue, *opts.Timeout)
				}
			} else {
				if opts.Timeout != nil {
					t.Error("Expected Timeout to be nil")
				}
			}
		})
	}
}

// TestBuildGoBackOptions tests the buildGoBackOptions helper function.
func TestBuildGoBackOptions(t *testing.T) {
	tests := []struct {
		name         string
		args         map[string]any
		expectWait   bool
		expectTime   bool
		timeoutValue float64
	}{
		{
			name:       "empty args",
			args:       map[string]any{},
			expectWait: false,
			expectTime: false,
		},
		{
			name: "waitUntil set",
			args: map[string]any{
				"waitUntil": "domcontentloaded",
			},
			expectWait: true,
		},
		{
			name: "timeout set",
			args: map[string]any{
				"timeout": float64(3000),
			},
			expectTime:   true,
			timeoutValue: 3000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildGoBackOptions(tt.args)
			if err != nil {
				t.Fatalf("buildGoBackOptions error = %v", err)
			}

			if tt.expectWait {
				if opts.WaitUntil == nil {
					t.Error("Expected WaitUntil to be set")
				}
			} else {
				if opts.WaitUntil != nil {
					t.Error("Expected WaitUntil to be nil")
				}
			}

			if tt.expectTime {
				if opts.Timeout == nil {
					t.Error("Expected Timeout to be set")
				} else if *opts.Timeout != tt.timeoutValue {
					t.Errorf("Expected timeout %f, got %f", tt.timeoutValue, *opts.Timeout)
				}
			}
		})
	}
}

// TestBuildGoForwardOptions tests the buildGoForwardOptions helper function.
func TestBuildGoForwardOptions(t *testing.T) {
	tests := []struct {
		name         string
		args         map[string]any
		expectWait   bool
		expectTime   bool
		timeoutValue float64
	}{
		{
			name:       "empty args",
			args:       map[string]any{},
			expectWait: false,
			expectTime: false,
		},
		{
			name: "waitUntil set",
			args: map[string]any{
				"waitUntil": "networkidle",
			},
			expectWait: true,
		},
		{
			name: "timeout set",
			args: map[string]any{
				"timeout": float64(7500),
			},
			expectTime:   true,
			timeoutValue: 7500,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildGoForwardOptions(tt.args)
			if err != nil {
				t.Fatalf("buildGoForwardOptions error = %v", err)
			}

			if tt.expectWait {
				if opts.WaitUntil == nil {
					t.Error("Expected WaitUntil to be set")
				}
			} else {
				if opts.WaitUntil != nil {
					t.Error("Expected WaitUntil to be nil")
				}
			}

			if tt.expectTime {
				if opts.Timeout == nil {
					t.Error("Expected Timeout to be set")
				} else if *opts.Timeout != tt.timeoutValue {
					t.Errorf("Expected timeout %f, got %f", tt.timeoutValue, *opts.Timeout)
				}
			}
		})
	}
}

// TestBuildReloadOptions tests the buildReloadOptions helper function.
func TestBuildReloadOptions(t *testing.T) {
	tests := []struct {
		name         string
		args         map[string]any
		expectWait   bool
		expectTime   bool
		timeoutValue float64
	}{
		{
			name:       "empty args",
			args:       map[string]any{},
			expectWait: false,
			expectTime: false,
		},
		{
			name: "waitUntil set",
			args: map[string]any{
				"waitUntil": "load",
			},
			expectWait: true,
		},
		{
			name: "timeout set",
			args: map[string]any{
				"timeout": float64(15000),
			},
			expectTime:   true,
			timeoutValue: 15000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := buildReloadOptions(tt.args)
			if err != nil {
				t.Fatalf("buildReloadOptions error = %v", err)
			}

			if tt.expectWait {
				if opts.WaitUntil == nil {
					t.Error("Expected WaitUntil to be set")
				}
			} else {
				if opts.WaitUntil != nil {
					t.Error("Expected WaitUntil to be nil")
				}
			}

			if tt.expectTime {
				if opts.Timeout == nil {
					t.Error("Expected Timeout to be set")
				} else if *opts.Timeout != tt.timeoutValue {
					t.Errorf("Expected timeout %f, got %f", tt.timeoutValue, *opts.Timeout)
				}
			}
		})
	}
}

// TestMapWaitUntil tests the mapWaitUntil helper function.
func TestMapWaitUntil(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected playwright.WaitUntilState
		wantErr  bool
	}{
		{
			name:     "load",
			input:    "load",
			expected: *playwright.WaitUntilStateLoad,
		},
		{
			name:     "domcontentloaded",
			input:    "domcontentloaded",
			expected: *playwright.WaitUntilStateDomcontentloaded,
		},
		{
			name:     "networkidle",
			input:    "networkidle",
			expected: *playwright.WaitUntilStateNetworkidle,
		},
		{
			name:    "unknown is rejected",
			input:   "commit",
			wantErr: true,
		},
		{
			name:     "empty defaults to load",
			input:    "",
			expected: *playwright.WaitUntilStateLoad,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := mapWaitUntil(tt.input)
			if tt.wantErr {
				var invalid *pkgerrors.InvalidParamsError
				if !errors.As(err, &invalid) || invalid.Param != "waitUntil" {
					t.Fatalf("mapWaitUntil(%q) error = %v, want an InvalidParamsError naming waitUntil", tt.input, err)
				}
				text := pkgerrors.FormatErrorForTool(err)
				if !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "load, domcontentloaded, networkidle") {
					t.Errorf("formatted error = %q, want [-32602] listing the accepted values", text)
				}
				return
			}
			if err != nil {
				t.Fatalf("mapWaitUntil(%q) error = %v", tt.input, err)
			}
			if result == nil {
				t.Fatal("Expected non-nil result")
			}
			if *result != tt.expected {
				t.Errorf("Expected %v, got %v", tt.expected, *result)
			}
		})
	}
}

// TestIsTimeoutError tests the isTimeoutError helper function.
func TestIsTimeoutError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "contains timeout lowercase",
			err:      errors.New("navigation timeout"),
			expected: true,
		},
		{
			name:     "contains Timeout uppercase",
			err:      errors.New("Timeout waiting for page"),
			expected: true,
		},
		{
			name:     "contains exceeded",
			err:      errors.New("time exceeded"),
			expected: true,
		},
		{
			name:     "contains EXCEEDED uppercase",
			err:      errors.New("TIMEOUT EXCEEDED"),
			expected: true,
		},
		{
			name:     "regular error",
			err:      errors.New("network error"),
			expected: false,
		},
		{
			name:     "connection error",
			err:      errors.New("connection refused"),
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isTimeoutError(tt.err)
			if result != tt.expected {
				t.Errorf("Expected %v, got %v for error '%s'", tt.expected, result, tt.err.Error())
			}
		})
	}
}

// TestHandleNavigationError tests the handleNavigationError helper function.
func TestHandleNavigationError(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		target      string
		expectCode  string
		expectInMsg string
		// enabled, when non-nil, is the enabled tool set for the row.
		enabled []string
		// notInMsg must not appear in the message.
		notInMsg string
	}{
		{
			name:        "timeout error",
			err:         errors.New("navigation timeout"),
			target:      "https://example.com",
			expectCode:  "[-32003]",
			expectInMsg: "Operation timed out",
		},
		{
			name:        "navigation failure",
			err:         errors.New("net::ERR_NAME_NOT_RESOLVED"),
			target:      "https://invalid.example",
			expectCode:  "[-32004]",
			expectInMsg: "Navigation failed",
		},
		{
			name:        "connection error",
			err:         errors.New("connection refused"),
			target:      "back",
			expectCode:  "[-32004]",
			expectInMsg: "Navigation failed",
		},
		{
			name:        "download started",
			err:         errors.New("playwright: Download is starting\nCall log:\n  - navigating to \"https://example.com/report.pdf\""),
			target:      "https://example.com/report.pdf",
			expectCode:  "[-32004]",
			expectInMsg: "URL starts a download; use fetch to read it",
		},
		{
			name:        "download started without fetch",
			err:         errors.New("playwright: Download is starting"),
			target:      "https://example.com/report.pdf",
			expectCode:  "[-32004]",
			expectInMsg: "(reason: URL starts a download)",
			enabled:     []string{"navigate"},
			notInMsg:    "fetch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.enabled != nil {
				pkgerrors.SetEnabledTools(tt.enabled)
				t.Cleanup(func() { pkgerrors.SetEnabledTools(nil) })
			}
			result := handleNavigationError(tt.err, tt.target)

			if result == nil {
				t.Fatal("Expected result, got nil")
			}

			if !result.IsError {
				t.Error("Expected error result")
			}

			text := extractTextContent(result.Content)

			if !strings.Contains(text, tt.expectCode) {
				t.Errorf("Expected result to contain code '%s', got '%s'", tt.expectCode, text)
			}

			if !strings.Contains(text, tt.expectInMsg) {
				t.Errorf("Expected result to contain '%s', got '%s'", tt.expectInMsg, text)
			}

			if !strings.Contains(text, tt.target) {
				t.Errorf("Expected result to contain target '%s', got '%s'", tt.target, text)
			}

			if tt.notInMsg != "" && strings.Contains(text, tt.notInMsg) {
				t.Errorf("Expected result not to contain '%s', got '%s'", tt.notInMsg, text)
			}
		})
	}
}

// TestNewNavigationSessionNotFoundError tests the newNavigationSessionNotFoundError helper.
func TestNewNavigationSessionNotFoundError(t *testing.T) {
	sessionID := "sess-test-123"
	result := newNavigationSessionNotFoundError(sessionID)

	if result == nil {
		t.Fatal("Expected result, got nil")
	}

	if !result.IsError {
		t.Error("Expected error result")
	}

	text := extractTextContent(result.Content)

	if !strings.Contains(text, "[-32001]") {
		t.Errorf("Expected result to contain error code '[-32001]', got '%s'", text)
	}

	if !strings.Contains(text, sessionID) {
		t.Errorf("Expected result to contain session ID '%s', got '%s'", sessionID, text)
	}

	if !strings.Contains(text, "Session not found") {
		t.Errorf("Expected result to contain 'Session not found', got '%s'", text)
	}
}

// historyTool is one of go_back, go_forward, and reload, with a constructor for
// a page whose history navigation returns resp and err.
type historyTool struct {
	name    string
	handler func(session.BrowserSessionManager, *TimeoutConfig, *ResponseConfig) server.ToolHandlerFunc
	page    func(resp playwright.Response, err error) mockPage
	// noResponse is in the tool's result when its navigation returns no
	// response.
	noResponse string
}

// historyTools lists the history navigation tools.
var historyTools = []historyTool{
	{"go_back", GoBackHandler, func(resp playwright.Response, err error) mockPage {
		return mockPage{goBackFunc: func(playwright.PageGoBackOptions) (playwright.Response, error) { return resp, err }}
	}, "No previous page in history"},
	{"go_forward", GoForwardHandler, func(resp playwright.Response, err error) mockPage {
		return mockPage{goForwardFunc: func(playwright.PageGoForwardOptions) (playwright.Response, error) { return resp, err }}
	}, "No forward page in history"},
	{"reload", ReloadHandler, func(resp playwright.Response, err error) mockPage {
		return mockPage{reloadFunc: func(playwright.PageReloadOptions) (playwright.Response, error) { return resp, err }}
	}, "Reloaded page: "},
}

// TestHistoryToolsNonHTMLDocument checks that go_back, go_forward, and reload
// point a PDF the browser shows in its viewer to fetch, as navigate does, and
// return the state summary of an HTML page.
func TestHistoryToolsNonHTMLDocument(t *testing.T) {
	for _, tool := range historyTools {
		run := func(contentType string) (*mcp.CallToolResult, string) {
			page := &documentNavPage{mockPage: tool.page(&mockResponse{}, nil), eval: documentEval(contentType, true)}
			result := callTool(t, tool.handler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig()), tool.name, map[string]any{"sessionId": "sess-test"})
			return result, extractTextContent(result.Content)
		}
		t.Run(tool.name+" pdf", func(t *testing.T) {
			result, text := run(pdfContentType)
			want := "the document is application/pdf, not an HTML page; use fetch to read it"
			if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, want) {
				t.Errorf("result = %q, want [-32004] with %q", text, want)
			}
		})
		t.Run(tool.name+" html", func(t *testing.T) {
			if result, text := run("text/html"); result.IsError || !strings.Contains(text, `"httpStatus":200`) {
				t.Errorf("result = %q, want a state summary with httpStatus 200", text)
			}
		})
		// A load with no response, as with no history entry, skips the
		// check even on a page that reports a PDF.
		t.Run(tool.name+" no response", func(t *testing.T) {
			page := &documentNavPage{mockPage: tool.page(nil, nil), eval: documentEval(pdfContentType, true)}
			result := callTool(t, tool.handler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig()), tool.name, map[string]any{"sessionId": "sess-test"})
			if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, tool.noResponse) {
				t.Errorf("result = %q, want a summary with %q", text, tool.noResponse)
			}
		})
	}
}

// TestHistoryToolsDownload checks that go_back, go_forward, and reload point
// a navigation that starts a download to fetch.
func TestHistoryToolsDownload(t *testing.T) {
	for _, tool := range historyTools {
		t.Run(tool.name, func(t *testing.T) {
			page := &documentNavPage{mockPage: tool.page(nil, errors.New("Download is starting")), eval: documentEval("text/html", true)}
			result := callTool(t, tool.handler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig()), tool.name, map[string]any{"sessionId": "sess-test"})
			if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "use fetch to read it") {
				t.Errorf("result = %q, want [-32004] pointing to fetch", text)
			}
		})
	}
}

// wantDescriptionContains fails the test unless tool's description contains
// each of want.
func wantDescriptionContains(t *testing.T, tool mcp.Tool, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(tool.Description, w) {
			t.Errorf("%s description does not contain %q: %q", tool.Name, w, tool.Description)
		}
	}
}

// Locator answers the read engine's selectors through Evaluate.
func (m *mockPage) Locator(selector string, _ ...playwright.PageLocatorOptions) playwright.Locator {
	if r := readFor(selector, m.Evaluate); r != nil {
		return r
	}
	panic("mockPage: unexpected Locator " + selector)
}
