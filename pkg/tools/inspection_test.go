package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestGetConsoleLogsTool tests the get_console_logs tool definition.
func TestGetConsoleLogsTool(t *testing.T) {
	tool := GetConsoleLogsTool()

	if tool.Name != "get_console_logs" {
		t.Errorf("Expected tool name 'get_console_logs', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId is in required
	required := tool.InputSchema.Required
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

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["limit"]; !ok {
		t.Error("Expected 'limit' property in input schema")
	}
	if _, ok := props["level"]; !ok {
		t.Error("Expected 'level' property in input schema")
	}
}

// TestGetConsoleLogsHandler tests the get_console_logs handler.
func TestGetConsoleLogsHandler(t *testing.T) {
	// Helper to create a session with console logs
	createSessionWithLogs := func(entries []session.ConsoleLogEntry) *session.BrowserSession {
		buf := session.NewConsoleLogBuffer(100)
		for _, e := range entries {
			buf.Add(e)
		}
		return &session.BrowserSession{
			ID:          "sess-test",
			ConsoleLogs: buf,
		}
	}

	tests := []struct {
		name           string
		arguments      map[string]any
		getSessionFunc func(browserSessionID string) (*session.BrowserSession, bool)
		expectError    bool
		expectedResult string
		checkResult    func(t *testing.T, result *mcp.CallToolResult)
	}{
		{
			name: "missing sessionId",
			arguments: map[string]any{
				"limit": float64(10),
			},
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
			name: "empty console logs",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createSessionWithLogs([]session.ConsoleLogEntry{}), true
			},
			checkResult: func(t *testing.T, result *mcp.CallToolResult) {
				text := extractTextContent(result.Content)
				var entries []session.ConsoleLogEntry
				if err := json.Unmarshal([]byte(text), &entries); err != nil {
					t.Fatalf("Failed to parse response: %v", err)
				}
				if len(entries) != 0 {
					t.Errorf("Expected empty entries, got %d", len(entries))
				}
			},
		},
		{
			name: "retrieve all logs without filters",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				entries := []session.ConsoleLogEntry{
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelLog, Text: "log message"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelError, Text: "error message"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelWarn, Text: "warn message"},
				}
				return createSessionWithLogs(entries), true
			},
			checkResult: func(t *testing.T, result *mcp.CallToolResult) {
				text := extractTextContent(result.Content)
				var entries []session.ConsoleLogEntry
				if err := json.Unmarshal([]byte(text), &entries); err != nil {
					t.Fatalf("Failed to parse response: %v", err)
				}
				if len(entries) != 3 {
					t.Errorf("Expected 3 entries, got %d", len(entries))
				}
			},
		},
		{
			name: "retrieve with limit",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"limit":     float64(2),
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				entries := []session.ConsoleLogEntry{
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelLog, Text: "message 1"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelLog, Text: "message 2"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelLog, Text: "message 3"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelLog, Text: "message 4"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelLog, Text: "message 5"},
				}
				return createSessionWithLogs(entries), true
			},
			checkResult: func(t *testing.T, result *mcp.CallToolResult) {
				text := extractTextContent(result.Content)
				var entries []session.ConsoleLogEntry
				if err := json.Unmarshal([]byte(text), &entries); err != nil {
					t.Fatalf("Failed to parse response: %v", err)
				}
				if len(entries) != 2 {
					t.Errorf("Expected 2 entries (limited), got %d", len(entries))
				}
			},
		},
		{
			name: "retrieve with level filter",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"level":     "error",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				entries := []session.ConsoleLogEntry{
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelLog, Text: "log"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelError, Text: "error1"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelWarn, Text: "warn"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelError, Text: "error2"},
				}
				return createSessionWithLogs(entries), true
			},
			checkResult: func(t *testing.T, result *mcp.CallToolResult) {
				text := extractTextContent(result.Content)
				var entries []session.ConsoleLogEntry
				if err := json.Unmarshal([]byte(text), &entries); err != nil {
					t.Fatalf("Failed to parse response: %v", err)
				}
				if len(entries) != 2 {
					t.Errorf("Expected 2 error entries, got %d", len(entries))
				}
				for _, e := range entries {
					if e.Level != session.ConsoleLogLevelError {
						t.Errorf("Expected error level, got %s", e.Level)
					}
				}
			},
		},
		{
			name: "retrieve with both limit and level filter",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"limit":     float64(1),
				"level":     "warn",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				entries := []session.ConsoleLogEntry{
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelWarn, Text: "warn1"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelWarn, Text: "warn2"},
					{Timestamp: time.Now(), Level: session.ConsoleLogLevelWarn, Text: "warn3"},
				}
				return createSessionWithLogs(entries), true
			},
			checkResult: func(t *testing.T, result *mcp.CallToolResult) {
				text := extractTextContent(result.Content)
				var entries []session.ConsoleLogEntry
				if err := json.Unmarshal([]byte(text), &entries); err != nil {
					t.Fatalf("Failed to parse response: %v", err)
				}
				if len(entries) != 1 {
					t.Errorf("Expected 1 entry, got %d", len(entries))
				}
			},
		},
		{
			name: "default limit is 50",
			arguments: map[string]any{
				"sessionId": "sess-test",
				// no limit specified, should default to 50
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				// Add 100 entries
				entries := make([]session.ConsoleLogEntry, 100)
				for i := 0; i < 100; i++ {
					entries[i] = session.ConsoleLogEntry{
						Timestamp: time.Now(),
						Level:     session.ConsoleLogLevelLog,
						Text:      "message",
					}
				}
				return createSessionWithLogs(entries), true
			},
			checkResult: func(t *testing.T, result *mcp.CallToolResult) {
				text := extractTextContent(result.Content)
				var entries []session.ConsoleLogEntry
				if err := json.Unmarshal([]byte(text), &entries); err != nil {
					t.Fatalf("Failed to parse response: %v", err)
				}
				if len(entries) != 50 {
					t.Errorf("Expected 50 entries (default limit), got %d", len(entries))
				}
			},
		},
		{
			name: "entry includes all fields",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				entries := []session.ConsoleLogEntry{
					{
						Timestamp: time.Date(2024, 1, 15, 10, 30, 45, 123000000, time.UTC),
						Level:     session.ConsoleLogLevelError,
						Text:      "Test error message",
						URL:       "https://example.com/app.js",
						Line:      42,
						Column:    15,
					},
				}
				return createSessionWithLogs(entries), true
			},
			checkResult: func(t *testing.T, result *mcp.CallToolResult) {
				text := extractTextContent(result.Content)
				var entries []session.ConsoleLogEntry
				if err := json.Unmarshal([]byte(text), &entries); err != nil {
					t.Fatalf("Failed to parse response: %v", err)
				}
				if len(entries) != 1 {
					t.Fatalf("Expected 1 entry, got %d", len(entries))
				}
				e := entries[0]
				if e.Level != session.ConsoleLogLevelError {
					t.Errorf("Level = %s, want error", e.Level)
				}
				if e.Text != "Test error message" {
					t.Errorf("Text = %s, want 'Test error message'", e.Text)
				}
				if e.URL != "https://example.com/app.js" {
					t.Errorf("URL = %s, want 'https://example.com/app.js'", e.URL)
				}
				if e.Line != 42 {
					t.Errorf("Line = %d, want 42", e.Line)
				}
				if e.Column != 15 {
					t.Errorf("Column = %d, want 15", e.Column)
				}
			},
		},
		{
			name: "nil console buffer returns error",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{
					ID:          "sess-test",
					ConsoleLogs: nil, // nil buffer
				}, true
			},
			expectError:    true,
			expectedResult: "Console log buffer not initialized",
		},
		{
			name: "invalid level returns error",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"level":     "invalid_level",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return createSessionWithLogs([]session.ConsoleLogEntry{}), true
			},
			expectError:    true,
			expectedResult: "Invalid level: invalid_level",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := GetConsoleLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "get_console_logs",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					text := extractTextContent(result.Content)
					t.Errorf("Expected success result, got error: %s", text)
				}
				if tt.checkResult != nil {
					tt.checkResult(t, result)
				}
			}
		})
	}

	t.Run("pagination", testConsoleLogsPagination)
}

// TestGetConsoleLogsHandler_AllLevels tests that all log levels work correctly.
func TestGetConsoleLogsHandler_AllLevels(t *testing.T) {
	levels := []session.ConsoleLogLevel{
		session.ConsoleLogLevelLog,
		session.ConsoleLogLevelInfo,
		session.ConsoleLogLevelWarn,
		session.ConsoleLogLevelError,
		session.ConsoleLogLevelDebug,
	}

	for _, level := range levels {
		t.Run(string(level), func(t *testing.T) {
			// Create a session with entries of all levels
			buf := session.NewConsoleLogBuffer(100)
			for _, l := range levels {
				buf.Add(session.ConsoleLogEntry{
					Timestamp: time.Now(),
					Level:     l,
					Text:      "message for " + string(l),
				})
			}

			mgr := &mockSessionManager{
				getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
					return &session.BrowserSession{
						ID:          "sess-test",
						ConsoleLogs: buf,
					}, true
				},
			}
			handler := GetConsoleLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name: "get_console_logs",
					Arguments: map[string]any{
						"sessionId": "sess-test",
						"level":     string(level),
					},
				},
			}

			result, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("Handler error: %v", err)
			}

			if result.IsError {
				t.Errorf("Expected success, got error: %s", extractTextContent(result.Content))
				return
			}

			text := extractTextContent(result.Content)
			var entries []session.ConsoleLogEntry
			if err := json.Unmarshal([]byte(text), &entries); err != nil {
				t.Fatalf("Failed to parse response: %v", err)
			}

			if len(entries) != 1 {
				t.Errorf("Expected 1 entry for level %s, got %d", level, len(entries))
			}

			if len(entries) > 0 && entries[0].Level != level {
				t.Errorf("Expected level %s, got %s", level, entries[0].Level)
			}
		})
	}
}

// TestGetConsoleLogsHandler_LooksUpHandle tests that the handler looks the
// session up by the handle it was given, and reports an unknown handle as
// session not found.
func TestGetConsoleLogsHandler_LooksUpHandle(t *testing.T) {
	var capturedBrowserSessionID string

	mgr := &mockSessionManager{
		getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
			capturedBrowserSessionID = browserSessionID
			return nil, false
		},
	}
	handler := GetConsoleLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "get_console_logs",
			Arguments: map[string]any{
				"sessionId": "sess-123",
			},
		},
	}

	result, _ := handler(context.Background(), req)

	if capturedBrowserSessionID != "sess-123" {
		t.Errorf("Expected browser session ID 'sess-123', got %q", capturedBrowserSessionID)
	}
	if !result.IsError {
		t.Error("Expected error result when session not found")
	}
	text := extractTextContent(result.Content)
	if !strings.Contains(text, "Session not found") {
		t.Errorf("Expected 'Session not found' in error message, got %q", text)
	}
}

// TestScreenshotTool tests the screenshot tool definition.
func TestScreenshotTool(t *testing.T) {
	tool := ScreenshotTool()

	if tool.Name != "screenshot" {
		t.Errorf("Expected tool name 'screenshot', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId is in required
	required := tool.InputSchema.Required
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

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["fullPage"]; !ok {
		t.Error("Expected 'fullPage' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["viewport"]; !ok {
		t.Error("Expected 'viewport' property in input schema")
	}
}

// TestScreenshotHandler tests the screenshot handler.
func TestScreenshotHandler(t *testing.T) {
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
				"fullPage": true,
			},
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
			name: "no active page in session",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				// Return session with empty Pages map - ActivePage() will return nil
				return &session.BrowserSession{
					ID:          "sess-test",
					Pages:       map[string]playwright.Page{},
					ActiveTabID: "non-existent-tab",
				}, true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
		{
			name: "selector with fullPage",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"selector":  "#chart",
				"fullPage":  true,
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector) (reason: selector captures one element and cannot be combined with fullPage",
		},
		{
			name: "selector with viewport",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"selector":  "#chart",
				"viewport":  map[string]any{"x": float64(0), "y": float64(0), "width": float64(100), "height": float64(50)},
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector) (reason: selector captures one element and cannot be combined with viewport",
		},
		{
			name: "incomplete clip",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"viewport":  map[string]any{"x": float64(0), "y": float64(0), "width": float64(100)},
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: viewport)",
		},
		{
			name: "zero-height clip",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"viewport":  map[string]any{"x": float64(0), "y": float64(0), "width": float64(100), "height": float64(0)},
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: viewport)",
		},
		{
			name: "clip with a string coordinate",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"viewport":  map[string]any{"x": "0", "y": float64(0), "width": float64(100), "height": float64(50)},
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: viewport)",
		},
		{
			name: "clip that is not an object",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"viewport":  "100x50",
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: viewport)",
		},
		{
			name: "selector with fullPage and viewport names viewport",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"selector":  "#chart",
				"fullPage":  true,
				"viewport":  map[string]any{"x": float64(0), "y": float64(0), "width": float64(100), "height": float64(50)},
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: selector) (reason: selector captures one element and cannot be combined with viewport",
		},
		{
			name: "selector with an invalid viewport names viewport",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"selector":  "#chart",
				"viewport":  map[string]any{"x": float64(0)},
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: viewport)",
		},
		{
			name: "selector with fullPage false passes validation",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"selector":  "#chart",
				"fullPage":  false,
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "selector with null viewport passes validation",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"selector":  "#chart",
				"viewport":  nil,
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "fullPage with viewport passes validation",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"fullPage":  true,
				"viewport":  map[string]any{"x": float64(0), "y": float64(0), "width": float64(100), "height": float64(50)},
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getSession := tt.getSessionFunc
			if getSession == nil {
				// Validation fails before the session is looked up.
				getSession = func(string) (*session.BrowserSession, bool) {
					t.Error("session was looked up")
					return nil, false
				}
			}
			mgr := &mockSessionManager{
				getSessionFunc: getSession,
			}
			handler := ScreenshotHandler(mgr, DefaultTimeoutConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "screenshot",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	t.Run("clip over the limit", func(t *testing.T) {
		page := &mockScreenshotPage{}
		handler := ScreenshotHandler(sessionWithPage(page), DefaultTimeoutConfig())
		result := callTool(t, handler, "screenshot", map[string]any{
			"sessionId": "sess-test",
			"viewport":  map[string]any{"x": 0.0, "y": 0.0, "width": 5000.0, "height": 5000.0},
		})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.Contains(text, "[-32602]") || !strings.Contains(text, "viewport") ||
			!strings.Contains(text, "5000x5000") || !strings.Contains(text, "16777216") {
			t.Errorf("result = %q, want [-32602] on viewport naming 5000x5000 and the limit", text)
		}
		if page.captures != 0 {
			t.Errorf("%d captures made, want none", page.captures)
		}
	})

	t.Run("element over the limit", func(t *testing.T) {
		element := &mockScreenshotElement{box: &playwright.Rect{Width: 500, Height: 40000}}
		page := &mockScreenshotPage{element: element}
		handler := ScreenshotHandler(sessionWithPage(page), DefaultTimeoutConfig())
		result := callTool(t, handler, "screenshot", map[string]any{"sessionId": "sess-test", "selector": "#tall"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.Contains(text, "[-32602]") || !strings.Contains(text, "selector") ||
			!strings.Contains(text, "500x40000") || !strings.Contains(text, "16777216") {
			t.Errorf("result = %q, want [-32602] on selector naming 500x40000 and the limit", text)
		}
		if element.captures != 0 || page.captures != 0 {
			t.Errorf("%d captures made, want none", element.captures+page.captures)
		}
	})

	t.Run("element under the limit is captured", func(t *testing.T) {
		element := &mockScreenshotElement{box: &playwright.Rect{Width: 500, Height: 400}}
		page := &mockScreenshotPage{element: element}
		handler := ScreenshotHandler(sessionWithPage(page), DefaultTimeoutConfig())
		result := callTool(t, handler, "screenshot", map[string]any{"sessionId": "sess-test", "selector": "#box"})
		if result.IsError || element.captures != 1 {
			t.Errorf("result error = %v with %d captures, want one capture", result.IsError, element.captures)
		}
	})

	t.Run("full page is captured with a clip", func(t *testing.T) {
		tests := []struct {
			name          string
			width, height float64
			clipW, clipH  float64
			wantNotice    string
		}{
			{"under the limit", 1280, 5000, 1280, 5000, ""},
			{"at the limit", 4096, 4096, 4096, 4096, ""},
			{"taller than the limit", 1280, 50000, 1280, 13107, "[truncated: the page is 1280x50000 pixels; the image shows the top-left 1280x13107]"},
			{"wider than the cut width", 10000, 3000, 4096, 3000, "[truncated: the page is 10000x3000 pixels; the image shows the top-left 4096x3000]"},
			{"wide and short within the limit", 5000, 100, 5000, 100, ""},
			{"wide and tall", 20000, 20000, 4096, 4096, "[truncated: the page is 20000x20000 pixels; the image shows the top-left 4096x4096]"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				page := &mockScreenshotPage{size: map[string]any{"width": tt.width, "height": tt.height}}
				handler := ScreenshotHandler(sessionWithPage(page), DefaultTimeoutConfig())
				result := callTool(t, handler, "screenshot", map[string]any{"sessionId": "sess-test", "fullPage": true})
				if result.IsError {
					t.Fatalf("screenshot failed: %s", extractTextContent(result.Content))
				}
				if page.captures != 1 || page.opts.Clip == nil || page.opts.FullPage == nil || !*page.opts.FullPage {
					t.Fatalf("captures = %d with options %+v, want one full-page capture with a clip", page.captures, page.opts)
				}
				if c := page.opts.Clip; c.X != 0 || c.Y != 0 || c.Width != tt.clipW || c.Height != tt.clipH {
					t.Errorf("clip = %+v, want 0,0 %vx%v", *c, tt.clipW, tt.clipH)
				}
				// The image result is a caption and the image; a cut adds the notice.
				if tt.wantNotice == "" {
					if len(result.Content) != 2 {
						t.Errorf("result has %d blocks, want the caption and the image", len(result.Content))
					}
					return
				}
				if len(result.Content) != 3 {
					t.Fatalf("result has %d blocks, want the caption, the image, and the notice", len(result.Content))
				}
				if _, ok := mcp.AsImageContent(result.Content[1]); !ok {
					t.Errorf("block 1 is %T, want the image", result.Content[1])
				}
				if notice, ok := mcp.AsTextContent(result.Content[2]); !ok || notice.Text != tt.wantNotice {
					t.Errorf("notice = %+v, want %q", result.Content[2], tt.wantNotice)
				}
			})
		}
	})
}

// mockScreenshotPage is a playwright.Page that answers fullPageSizeJS with
// size, or sizeErr when set, lets its locators match element, and counts its
// captures.
type mockScreenshotPage struct {
	playwright.Page
	size     any
	sizeErr  error
	element  playwright.ElementHandle
	captures int
	opts     playwright.PageScreenshotOptions
}

func (m *mockScreenshotPage) Evaluate(expression string, arg ...any) (any, error) {
	if expression != fullPageSizeJS {
		return nil, fmt.Errorf("unexpected script %.40q", expression)
	}
	return m.size, m.sizeErr
}

func (m *mockScreenshotPage) Screenshot(options ...playwright.PageScreenshotOptions) ([]byte, error) {
	m.captures++
	if len(options) > 0 {
		m.opts = options[0]
	}
	return []byte("png"), nil
}

func (m *mockScreenshotPage) Locator(selector string, options ...playwright.PageLocatorOptions) playwright.Locator {
	return &mockLocator{
		countFunc:         func() (int, error) { return 1, nil },
		elementHandleFunc: func() (playwright.ElementHandle, error) { return m.element, nil },
	}
}

// TestFullPageSize covers the values the page can return for its size.
func TestFullPageSize(t *testing.T) {
	tests := []struct {
		name          string
		size          any
		sizeErr       error
		width, height int
		wantErr       string
	}{
		{"whole numbers", map[string]any{"width": 1280.0, "height": 5000.0}, nil, 1280, 5000, ""},
		{"ints", map[string]any{"width": 1280, "height": 720}, nil, 1280, 720, ""},
		{"fractions round up", map[string]any{"width": 1280.2, "height": 719.5}, nil, 1281, 720, ""},
		{"zero counts as 1", map[string]any{"width": 0.0, "height": 0.0}, nil, 1, 1, ""},
		{"missing or wrong types count as 1", map[string]any{"width": "wide"}, nil, 1, 1, ""},
		{"not an object", 42.0, nil, 0, 0, "unexpected result type float64"},
		{"a thrown error", string(boundedThrown) + boundedText("Error: boom"), nil, 0, 0, "Error: boom"},
		{"the marker", pageAlteredMarker, nil, 0, 0, errPageAltered.Error()},
		{"evaluate fails", nil, fmt.Errorf("page closed"), 0, 0, "page closed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := &mockScreenshotPage{size: tt.size, sizeErr: tt.sizeErr}
			width, height, err := fullPageSize(context.Background(), page)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || width != tt.width || height != tt.height {
				t.Errorf("fullPageSize = %d, %d, %v; want %d, %d, nil", width, height, err, tt.width, tt.height)
			}
		})
	}
}

// mockScreenshotElement is a playwright.ElementHandle with a bounding box that
// counts its captures.
type mockScreenshotElement struct {
	playwright.ElementHandle
	box      *playwright.Rect
	captures int
}

func (m *mockScreenshotElement) BoundingBox() (*playwright.Rect, error) { return m.box, nil }

func (m *mockScreenshotElement) Screenshot(options ...playwright.ElementHandleScreenshotOptions) ([]byte, error) {
	m.captures++
	return []byte("png"), nil
}

func (m *mockScreenshotElement) Dispose() error { return nil }

// TestExtractTextTool tests the extract_text tool definition.
func TestExtractTextTool(t *testing.T) {
	tool := ExtractTextTool()

	if tool.Name != "extract_text" {
		t.Errorf("Expected tool name 'extract_text', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId is in required
	required := tool.InputSchema.Required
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

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
}

// TestExtractTextHandler tests the extract_text handler.
func TestExtractTextHandler(t *testing.T) {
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
				"selector": "body",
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
			name: "no active page in session",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{
					ID:          "sess-test",
					Pages:       map[string]playwright.Page{},
					ActiveTabID: "non-existent-tab",
				}, true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "extract_text",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	t.Run("pagination", testExtractTextPagination)
	t.Run("text the page cut", testExtractTextCut)
}

// TestGetHTMLTool tests the get_html tool definition.
func TestGetHTMLTool(t *testing.T) {
	tool := GetHTMLTool()

	if tool.Name != "get_html" {
		t.Errorf("Expected tool name 'get_html', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId is in required
	required := tool.InputSchema.Required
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

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["outer"]; !ok {
		t.Error("Expected 'outer' property in input schema")
	}
}

// TestGetHTMLHandler tests the get_html handler.
func TestGetHTMLHandler(t *testing.T) {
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
				"selector": "body",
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
			name: "no active page in session",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{
					ID:          "sess-test",
					Pages:       map[string]playwright.Page{},
					ActiveTabID: "non-existent-tab",
				}, true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := GetHTMLHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "get_html",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	t.Run("pagination", testGetHTMLPagination)
}

// TestEvaluateTool tests the evaluate tool definition.
func TestEvaluateTool(t *testing.T) {
	tool := EvaluateTool()

	if tool.Name != "evaluate" {
		t.Errorf("Expected tool name 'evaluate', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId and expression are in required
	required := tool.InputSchema.Required
	foundSessionId := false
	foundExpression := false
	for _, r := range required {
		if r == "sessionId" {
			foundSessionId = true
		}
		if r == "expression" {
			foundExpression = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	if !foundExpression {
		t.Error("Expected 'expression' to be in required properties")
	}

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["expression"]; !ok {
		t.Error("Expected 'expression' property in input schema")
	}
}

// TestEvaluateHandler tests the evaluate handler.
func TestEvaluateHandler(t *testing.T) {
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
				"expression": "1 + 1",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing expression",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{ID: "sess-test"}, true
			},
			expectError:    true,
			expectedResult: "expression is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId":  "sess-invalid",
				"expression": "1 + 1",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "no active page in session",
			arguments: map[string]any{
				"sessionId":  "sess-test",
				"expression": "1 + 1",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{
					ID:          "sess-test",
					Pages:       map[string]playwright.Page{},
					ActiveTabID: "non-existent-tab",
				}, true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "evaluate",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	t.Run("pagination", testEvaluateTruncation)
}

// TestQuerySelectorTool tests the query_selector tool definition.
func TestQuerySelectorTool(t *testing.T) {
	tool := QuerySelectorTool()

	if tool.Name != "query_selector" {
		t.Errorf("Expected tool name 'query_selector', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId and selector are in required
	required := tool.InputSchema.Required
	foundSessionId := false
	foundSelector := false
	for _, r := range required {
		if r == "sessionId" {
			foundSessionId = true
		}
		if r == "selector" {
			foundSelector = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}
	if !foundSelector {
		t.Error("Expected 'selector' to be in required properties")
	}

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["all"]; !ok {
		t.Error("Expected 'all' property in input schema")
	}
}

// TestQuerySelectorHandler tests the query_selector handler.
func TestQuerySelectorHandler(t *testing.T) {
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
				"selector": "#test",
			},
			expectError:    true,
			expectedResult: "sessionId is required",
		},
		{
			name: "missing selector",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{ID: "sess-test"}, true
			},
			expectError:    true,
			expectedResult: "selector is required",
		},
		{
			name: "session not found",
			arguments: map[string]any{
				"sessionId": "sess-invalid",
				"selector":  "#test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return nil, false
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name: "no active page in session",
			arguments: map[string]any{
				"sessionId": "sess-test",
				"selector":  "#test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{
					ID:          "sess-test",
					Pages:       map[string]playwright.Page{},
					ActiveTabID: "non-existent-tab",
				}, true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := QuerySelectorHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "query_selector",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	t.Run("pagination", testQuerySelectorPagination)
}

// TestGetAccessibilityTreeTool tests the get_accessibility_tree tool definition.
func TestGetAccessibilityTreeTool(t *testing.T) {
	tool := GetAccessibilityTreeTool()

	if tool.Name != "get_accessibility_tree" {
		t.Errorf("Expected tool name 'get_accessibility_tree', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId is in required
	required := tool.InputSchema.Required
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

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
}

// TestGetAccessibilityTreeHandlerValidation tests the get_accessibility_tree handler.
func TestGetAccessibilityTreeHandlerValidation(t *testing.T) {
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
			name: "no active page in session",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{
					ID:          "sess-test",
					Pages:       map[string]playwright.Page{},
					ActiveTabID: "non-existent-tab",
				}, true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := GetAccessibilityTreeHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "get_accessibility_tree",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}
}

// TestNavigateAndExtractTextTool tests the navigate_and_extract_text tool definition.
func TestNavigateAndExtractTextTool(t *testing.T) {
	tool := NavigateAndExtractTextTool()

	if tool.Name != "navigate_and_extract_text" {
		t.Errorf("Expected tool name 'navigate_and_extract_text', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify url is in required
	required := tool.InputSchema.Required
	found := false
	for _, r := range required {
		if r == "url" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected 'url' to be in required properties")
	}

	// sessionId should NOT be required for this tool
	for _, r := range required {
		if r == "sessionId" {
			t.Error("'sessionId' should NOT be in required properties for navigate_and_extract_text")
		}
	}

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["url"]; !ok {
		t.Error("Expected 'url' property in input schema")
	}
	if _, ok := props["waitUntil"]; !ok {
		t.Error("Expected 'waitUntil' property in input schema")
	}
	if _, ok := props["selector"]; !ok {
		t.Error("Expected 'selector' property in input schema")
	}
	if _, ok := props["browserType"]; !ok {
		t.Error("Expected 'browserType' property in input schema")
	}
	wait, ok := props["waitForSelector"].(map[string]any)
	if !ok {
		t.Fatal("Expected 'waitForSelector' property in input schema")
	}
	if desc, _ := wait["description"].(string); !strings.Contains(desc, "text=") || !strings.Contains(desc, selectorSyntaxDescription) {
		t.Errorf("waitForSelector description = %q, want text=... and the selector syntax", desc)
	}
}

// TestNavigateAndExtractTextHandler tests the navigate_and_extract_text handler.
func TestNavigateAndExtractTextHandler(t *testing.T) {
	tests := []struct {
		name              string
		arguments         map[string]any
		createSessionFunc func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error)
		expectError       bool
		expectedResult    string
		checkOpts         func(t *testing.T, opts session.SessionOptions)
	}{
		{
			name:           "missing url",
			arguments:      map[string]any{},
			expectError:    true,
			expectedResult: "url is required",
		},
		{
			name: "empty url",
			arguments: map[string]any{
				"url": "",
			},
			expectError:    true,
			expectedResult: "url is required",
		},
		{
			name: "invalid browserType",
			arguments: map[string]any{
				"url":         "https://example.com",
				"browserType": "invalid",
			},
			expectError:    true,
			expectedResult: "Invalid browserType: invalid",
		},
		{
			name: "session creation times out",
			arguments: map[string]any{
				"url": "https://example.com",
			},
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return nil, fmt.Errorf("failed to create browser context: %w", context.DeadlineExceeded)
			},
			expectError:    true,
			expectedResult: "[-32003] Operation timed out (operation: creating a browser session)",
		},
		{
			name: "unknown waitUntil",
			arguments: map[string]any{
				"url":       "https://example.com",
				"waitUntil": "commit",
			},
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				t.Error("CreateSession called for an unknown waitUntil")
				return nil, context.Canceled
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: waitUntil)",
		},
		{
			name: "empty waitForSelector",
			arguments: map[string]any{
				"url":             "https://example.com",
				"waitForSelector": "",
			},
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				t.Error("CreateSession called for an empty waitForSelector")
				return nil, context.Canceled
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: waitForSelector)",
		},
		{
			name: "non-string waitForSelector",
			arguments: map[string]any{
				"url":             "https://example.com",
				"waitForSelector": float64(3),
			},
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				t.Error("CreateSession called for a non-string waitForSelector")
				return nil, context.Canceled
			},
			expectError:    true,
			expectedResult: "[-32602] Invalid parameters (parameter: waitForSelector)",
		},
		{
			name: "default browserType is chromium",
			arguments: map[string]any{
				"url": "https://example.com",
			},
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				// Return error to prevent further execution
				return nil, context.Canceled
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.BrowserType != browser.BrowserChromium {
					t.Errorf("Expected default browserType chromium, got %s", opts.BrowserType)
				}
			},
			expectError: true, // Because we return an error from createSessionFunc
		},
		{
			name: "firefox browserType",
			arguments: map[string]any{
				"url":         "https://example.com",
				"browserType": "firefox",
			},
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return nil, context.Canceled
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.BrowserType != browser.BrowserFirefox {
					t.Errorf("Expected browserType firefox, got %s", opts.BrowserType)
				}
			},
			expectError: true,
		},
		{
			name: "webkit browserType",
			arguments: map[string]any{
				"url":         "https://example.com",
				"browserType": "webkit",
			},
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return nil, context.Canceled
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.BrowserType != browser.BrowserWebKit {
					t.Errorf("Expected browserType webkit, got %s", opts.BrowserType)
				}
			},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				createSessionFunc: tt.createSessionFunc,
			}
			handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "navigate_and_extract_text",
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

			if tt.checkOpts != nil {
				tt.checkOpts(t, mgr.lastCreateOpts)
			}

			if tt.expectError {
				if !result.IsError {
					text := extractTextContent(result.Content)
					t.Errorf("Expected error result, got success: %s", text)
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	t.Run("pagination", testNavigateAndExtractTextPagination)

	t.Run("refused scheme creates no session", func(t *testing.T) {
		created := false
		mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			created = true
			return nil, context.Canceled
		}}
		handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
		result, err := handler(context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{
			Name:      "navigate_and_extract_text",
			Arguments: map[string]any{"url": "file:///etc/passwd"},
		}})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, `"file"`) {
			t.Errorf("want [-32602] naming the scheme file, got %q", text)
		}
		if created {
			t.Error("a temporary session was created for a refused URL")
		}
	})

	t.Run("disabled engine", func(t *testing.T) {
		called := false
		mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			called = true
			return nil, fmt.Errorf("must not be called")
		}}
		engines := &BrowserTypes{Enabled: []browser.BrowserType{browser.BrowserChromium, browser.BrowserWebKit}}
		result := callTool(t, NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, engines),
			"navigate_and_extract_text", map[string]any{"url": "https://example.com", "browserType": "firefox"})
		want := "[-32602] Invalid parameters (parameter: browserType) (reason: browserType firefox is not enabled on this server; enabled: chromium, webkit"
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, want) {
			t.Errorf("result = %q (error %v), want %q", text, result.IsError, want)
		}
		if called {
			t.Error("the session manager was called for a disabled engine")
		}
	})

	t.Run("default engine", func(t *testing.T) {
		mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, &session.LimitError{Limit: session.LimitMaxTotal, Value: 1}
		}}
		engines := &BrowserTypes{Enabled: []browser.BrowserType{browser.BrowserWebKit}, Default: browser.BrowserWebKit}
		callTool(t, NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, engines),
			"navigate_and_extract_text", map[string]any{"url": "https://example.com"})
		if mgr.lastCreateOpts.BrowserType != browser.BrowserWebKit {
			t.Errorf("BrowserType = %q, want the server's default webkit", mgr.lastCreateOpts.BrowserType)
		}
	})
}

// TestElementInfoStructure tests the ElementInfo type serialization.
func TestElementInfoStructure(t *testing.T) {
	info := ElementInfo{
		Tag: "button",
		Attributes: map[string]string{
			"id":    "submit-btn",
			"class": "btn primary",
		},
		Text: "Submit",
		BoundingBox: &BoundingBox{
			X:      10.5,
			Y:      20.5,
			Width:  100,
			Height: 40,
		},
	}

	jsonBytes, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("Failed to marshal ElementInfo: %v", err)
	}

	var decoded ElementInfo
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		t.Fatalf("Failed to unmarshal ElementInfo: %v", err)
	}

	if decoded.Tag != "button" {
		t.Errorf("Expected tag 'button', got %s", decoded.Tag)
	}
	if decoded.Text != "Submit" {
		t.Errorf("Expected text 'Submit', got %s", decoded.Text)
	}
	if decoded.Attributes["id"] != "submit-btn" {
		t.Errorf("Expected id 'submit-btn', got %s", decoded.Attributes["id"])
	}
	if decoded.BoundingBox == nil {
		t.Fatal("Expected bounding box to be set")
	}
	if decoded.BoundingBox.Width != 100 {
		t.Errorf("Expected width 100, got %f", decoded.BoundingBox.Width)
	}
}

// TestElementInfoOmitsEmptyFields tests that ElementInfo omits empty fields when serializing.
func TestElementInfoOmitsEmptyFields(t *testing.T) {
	info := ElementInfo{
		Tag: "div",
	}

	jsonBytes, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("Failed to marshal ElementInfo: %v", err)
	}

	jsonStr := string(jsonBytes)

	// Should not contain empty fields
	if strings.Contains(jsonStr, "attributes") {
		t.Error("Empty attributes should be omitted from JSON")
	}
	if strings.Contains(jsonStr, "text") {
		t.Error("Empty text should be omitted from JSON")
	}
	if strings.Contains(jsonStr, "boundingBox") {
		t.Error("Nil boundingBox should be omitted from JSON")
	}
}

// TestGetLinksTool tests the get_links tool definition.
func TestGetLinksTool(t *testing.T) {
	tool := GetLinksTool()

	if tool.Name != "get_links" {
		t.Errorf("Expected tool name 'get_links', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify sessionId is in required
	required := tool.InputSchema.Required
	foundSessionId := false
	for _, r := range required {
		if r == "sessionId" {
			foundSessionId = true
		}
	}
	if !foundSessionId {
		t.Error("Expected 'sessionId' to be in required properties")
	}

	// url should NOT be required
	for _, r := range required {
		if r == "url" {
			t.Error("'url' should NOT be in required properties")
		}
	}

	// Verify properties exist
	props := tool.InputSchema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["sessionId"]; !ok {
		t.Error("Expected 'sessionId' property in input schema")
	}
	if _, ok := props["url"]; !ok {
		t.Error("Expected 'url' property in input schema")
	}
	if _, ok := props["waitUntil"]; !ok {
		t.Error("Expected 'waitUntil' property in input schema")
	}
	if _, ok := props["timeout"]; !ok {
		t.Error("Expected 'timeout' property in input schema")
	}
	description := func(name string) string {
		prop, ok := props[name].(map[string]any)
		if !ok {
			t.Errorf("Expected '%s' property in input schema", name)
			return ""
		}
		desc, _ := prop["description"].(string)
		return desc
	}
	if desc := description("selector"); !strings.Contains(desc, selectorSyntaxDescription) || !strings.Contains(desc, "#results") {
		t.Errorf("selector description = %q, want the selector syntax and a results-container example", desc)
	}
	if desc := description("filter"); !strings.Contains(desc, ".pdf") {
		t.Errorf("filter description = %q, want the .pdf example", desc)
	}
}

// TestGetLinksHandler tests the get_links handler.
func TestGetLinksHandler(t *testing.T) {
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
			name: "no active page in session",
			arguments: map[string]any{
				"sessionId": "sess-test",
			},
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{
					ID:          "sess-test",
					Pages:       map[string]playwright.Page{},
					ActiveTabID: "non-existent-tab",
				}, true
			},
			expectError:    true,
			expectedResult: "no active page in session",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: tt.getSessionFunc,
			}
			handler := GetLinksHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "get_links",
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

			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			}
		})
	}

	t.Run("pagination", testGetLinksPagination)

	t.Run("selector matches nothing", func(t *testing.T) {
		page := &noMatchContentPage{mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			t.Error("page evaluated, want the call to fail before listing links")
			return nil, nil
		}}}
		handler := GetLinksHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		result := callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test", "selector": "#results"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32002]") {
			t.Errorf("result = %q, want [-32002]", text)
		}
	})

	t.Run("evaluation times out", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			<-release
			return boundedText("[]"), nil
		}}
		handler := GetLinksHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		start := time.Now()
		result := callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test", "timeout": float64(50)})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Errorf("result = %q, want [-32003]", text)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("call took %v, want it to return at the 50ms deadline", elapsed)
		}
	})

	t.Run("element evaluation times out", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			<-release
			return boundedText("[]"), nil
		}}
		handler := GetLinksHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		result := callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test", "selector": "#results", "timeout": float64(50)})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Errorf("result = %q, want [-32003]", text)
		}
	})

	t.Run("evaluation fails", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			result any
			err    error
			want   string
		}{
			{"script error", nil, fmt.Errorf("boom"), "Failed to extract links: boom"},
			{"not flagged", "links", nil, "unexpected result without a flag"},
			{"not a list", boundedText(`{"href":"x"}`), nil, "Failed to extract links: json"},
			{"page altered", pageAlteredMarker, nil, "the page altered the functions the server reads results with"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return tc.result, tc.err }}
				handler := GetLinksHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
				result := callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test"})
				text := extractTextContent(result.Content)
				if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, tc.want) {
					t.Errorf("result = %q, want [-32603] containing %q", text, tc.want)
				}
			})
		}
	})

	t.Run("selector and filter reach the script", func(t *testing.T) {
		var expressions []string
		var args []any
		page := &mockContentPage{evaluateFunc: func(expression string, arg ...any) (any, error) {
			if expression == detectSuspectedBlockJS {
				return map[string]any{"reason": ""}, nil
			}
			expressions = append(expressions, expression)
			args = append(args, arg...)
			return boundedText("[]"), nil
		}}
		handler := GetLinksHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)

		callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test", "filter": ".PDF"})
		callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test", "selector": "#results", "filter": "annual"})
		if len(expressions) != 2 || expressions[0] != getLinksJS || expressions[1] != collectLinksJS {
			t.Fatalf("evaluated %d scripts, want the page script then the element script", len(expressions))
		}
		filterOf := func(arg any) any { m, _ := arg.(map[string]any); return m["filter"] }
		if len(args) != 2 || filterOf(args[0]) != ".PDF" || filterOf(args[1]) != "annual" {
			t.Errorf("script args = %v, want each call's filter", args)
		}
	})
}

// noMatchContentPage is a mockContentPage on which every selector matches
// nothing.
type noMatchContentPage struct {
	mockContentPage
}

func (p *noMatchContentPage) Locator(string, ...playwright.PageLocatorOptions) playwright.Locator {
	return &mockLocator{countFunc: zero}
}

// TestLinkInfoStructure tests the LinkInfo type serialization.
func TestLinkInfoStructure(t *testing.T) {
	link := LinkInfo{
		ID:    "nav-home",
		Href:  "https://example.com/",
		Label: "Home",
	}

	jsonBytes, err := json.Marshal(link)
	if err != nil {
		t.Fatalf("Failed to marshal LinkInfo: %v", err)
	}

	var decoded LinkInfo
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		t.Fatalf("Failed to unmarshal LinkInfo: %v", err)
	}

	if decoded.ID != "nav-home" {
		t.Errorf("Expected id 'nav-home', got %s", decoded.ID)
	}
	if decoded.Href != "https://example.com/" {
		t.Errorf("Expected href 'https://example.com/', got %s", decoded.Href)
	}
	if decoded.Label != "Home" {
		t.Errorf("Expected label 'Home', got %s", decoded.Label)
	}
}

// TestLinkInfoOmitsEmptyID tests that LinkInfo omits empty ID when serializing.
func TestLinkInfoOmitsEmptyID(t *testing.T) {
	link := LinkInfo{
		Href:  "https://example.com/",
		Label: "Home",
	}

	jsonBytes, err := json.Marshal(link)
	if err != nil {
		t.Fatalf("Failed to marshal LinkInfo: %v", err)
	}

	jsonStr := string(jsonBytes)
	if strings.Contains(jsonStr, `"id"`) {
		t.Error("Empty ID should be omitted from JSON")
	}
}

// TestParseClipRegion covers the clip regions screenshot accepts.
func TestParseClipRegion(t *testing.T) {
	clip, err := parseClipRegion(nil)
	if clip != nil || err != nil {
		t.Errorf("nil viewport = %v, %v; want no clip and no error", clip, err)
	}
	clip, err = parseClipRegion(map[string]any{"x": float64(10), "y": 20, "width": float64(30.5), "height": float64(40)})
	if err != nil || clip == nil || *clip != (playwright.Rect{X: 10, Y: 20, Width: 30.5, Height: 40}) {
		t.Errorf("full viewport = %v, %v", clip, err)
	}
	if _, err = parseClipRegion(map[string]any{}); err == nil {
		t.Error("empty viewport was accepted")
	}
	if _, err = parseClipRegion(map[string]any{"x": float64(0), "y": float64(0), "width": float64(-1), "height": float64(10)}); err == nil {
		t.Error("negative width was accepted")
	}
}

// TestPageReadersNonHTMLDocument checks that get_html and
// get_accessibility_tree refuse a PDF shown in the viewer, without a
// selector, with [-32004] pointing to fetch, and read any other document.
func TestPageReadersNonHTMLDocument(t *testing.T) {
	// Each page answers the selector #doc with one element.
	readers := []struct {
		tool    string
		handler func(page playwright.Page) server.ToolHandlerFunc
		page    func(info pageInfo) playwright.Page
	}{
		{
			"get_html",
			func(page playwright.Page) server.ToolHandlerFunc {
				return GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
			},
			func(info pageInfo) playwright.Page {
				return &mockQueryPage{html: "<embed>", pageInfo: info, elements: []playwright.ElementHandle{&mockElementHandle{html: "<p>doc</p>"}}}
			},
		},
		{
			"get_accessibility_tree",
			func(page playwright.Page) server.ToolHandlerFunc {
				return GetAccessibilityTreeHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
			},
			func(info pageInfo) playwright.Page {
				return &mockSnapshotPage{snapshot: "- document", pageInfo: info, locators: map[string]*mockLocator{
					"#doc": {
						countFunc:        func() (int, error) { return 1, nil },
						ariaSnapshotFunc: func(playwright.LocatorAriaSnapshotOptions) (string, error) { return "- paragraph: doc", nil },
					},
				}}
			},
		},
	}
	doc := func(contentType string) pageInfo {
		return pageInfo{url: "https://example.com/r.pdf", contentType: contentType}
	}
	for _, r := range readers {
		t.Run(r.tool+" refuses a PDF", func(t *testing.T) {
			result := callTool(t, r.handler(r.page(doc("application/pdf"))), r.tool, map[string]any{"sessionId": "sess-test"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "fetch") {
				t.Errorf("result = %q, want [-32004] naming fetch", text)
			}
			if !strings.Contains(text, "the document is application/pdf, not an HTML page") {
				t.Errorf("result = %q, want the fixed PDF reason", text)
			}
		})
		t.Run(r.tool+" reads an XML document", func(t *testing.T) {
			result := callTool(t, r.handler(r.page(doc("application/xml"))), r.tool, map[string]any{"sessionId": "sess-test"})
			if result.IsError || len(result.Content) != 2 {
				t.Errorf("result = %+v, want the content and the source block", result.Content)
			}
		})
		t.Run(r.tool+" reads an XML document with no body", func(t *testing.T) {
			info := doc("application/xml")
			info.noBody = true
			result := callTool(t, r.handler(r.page(info)), r.tool, map[string]any{"sessionId": "sess-test"})
			if result.IsError || len(result.Content) != 2 {
				t.Fatalf("result = %+v, want the content and the source block", result.Content)
			}
			decodeSourceBlock(t, textBlocks(t, result)[1])
		})
		t.Run(r.tool+" with a selector reads a PDF's element", func(t *testing.T) {
			result := callTool(t, r.handler(r.page(doc("application/pdf"))), r.tool, map[string]any{"sessionId": "sess-test", "selector": "#doc"})
			if text := extractTextContent(result.Content); result.IsError || len(result.Content) != 2 {
				t.Fatalf("result = %q (error %v), want the element's content and the source block, not [-32004]", text, result.IsError)
			}
			decodeSourceBlock(t, textBlocks(t, result)[1])
		})
	}
}
