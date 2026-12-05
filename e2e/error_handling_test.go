//go:build e2e

package e2e

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
)

// Error codes from pkg/errors/errors.go
const (
	codeSessionNotFound  = -32001
	codeElementNotFound  = -32002
	codeTimeout          = -32003
	codeNavigationFailed = -32004
)

// errorCodeRe matches error codes in the format [-NNNNN] in error text.
var errorCodeRe = regexp.MustCompile(`\[(-?\d+)\]`)

// TestInvalidSessionID verifies error code -32001 when using a non-existent session ID.
func TestInvalidSessionID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// session_save_profile checks the profile directory before the session.
	server := helpers.NewTestServer(t, helpers.WithEnv("MCP_PROFILE_DIR="+filepath.Join(t.TempDir(), "profiles")))
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	invalidSessionID := "invalid-session-00000000-0000-0000-0000-000000000000"

	result, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": invalidSessionID,
		"url":       "https://example.com",
	})
	if err != nil {
		t.Fatalf("tool call should not return transport error: %v", err)
	}

	if !result.IsError {
		t.Fatal("result should be an error")
	}

	errText := getErrorText(result)
	t.Logf("Error response: %s", errText)

	errCode := parseErrorCode(t, errText)
	if errCode != codeSessionNotFound {
		t.Errorf("expected error code %d, got %d", codeSessionNotFound, errCode)
	}

	if !containsIgnoreCase(errText, "session") {
		t.Errorf("error message should mention 'session', got: %s", errText)
	}

	if !strings.Contains(errText, invalidSessionID) {
		t.Errorf("error message should contain the session ID %q, got: %s", invalidSessionID, errText)
	}

	// session_close reports an unknown ID as not found, not as a closed
	// session whose cleanup is still running.
	result, err = client.CallTool(ctx, "session_close", map[string]any{"sessionId": invalidSessionID})
	if err != nil {
		t.Fatalf("tool call should not return transport error: %v", err)
	}
	errText = getErrorText(result)
	if !result.IsError || parseErrorCode(t, errText) != codeSessionNotFound || !strings.Contains(errText, invalidSessionID) {
		t.Errorf("session_close with an unknown sessionId = %q, want a [%d] error naming it", errText, codeSessionNotFound)
	}

	// Every tool that takes sessionId reports an unknown ID as session not
	// found. The arguments are only what each tool's schema requires, filled
	// with placeholders; the lookup fails before any of them is used.
	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("tools/list failed: %v", err)
	}
	checked := 0
	for _, tool := range tools {
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if _, ok := props["sessionId"]; !ok {
			continue
		}
		checked++
		t.Run(tool.Name, func(t *testing.T) {
			args := placeholderArgs(tool.InputSchema)
			args["sessionId"] = invalidSessionID
			result, err := client.CallTool(ctx, tool.Name, args)
			if err != nil {
				t.Fatalf("tool call should not return transport error: %v", err)
			}
			errText := getErrorText(result)
			if !result.IsError || parseErrorCode(t, errText) != codeSessionNotFound {
				t.Fatalf("%s with an unknown sessionId = %q, want a [%d] error", tool.Name, errText, codeSessionNotFound)
			}
			if !strings.Contains(errText, invalidSessionID) {
				t.Errorf("error message should contain the session ID %q, got: %s", invalidSessionID, errText)
			}
		})
	}
	if checked < 20 {
		t.Errorf("only %d tools take sessionId, want every session tool checked", checked)
	}
}

// placeholderArgs returns a value for each property the schema requires (a
// URL for url, otherwise a value of the property's type), and a selector for
// tools that take one.
func placeholderArgs(schema map[string]any) map[string]any {
	args := map[string]any{}
	props, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]any)
	for _, r := range required {
		name, _ := r.(string)
		prop, _ := props[name].(map[string]any)
		switch prop["type"] {
		case "number", "integer":
			args[name] = 1
		case "boolean":
			args[name] = true
		case "array":
			args[name] = []any{"x"}
		case "object":
			args[name] = map[string]any{}
		default:
			args[name] = "x"
		}
		if name == "url" {
			args[name] = "https://example.com"
		}
	}
	// Element tools need exactly one target before they look the session up.
	if _, ok := props["selector"]; ok {
		args["selector"] = "body"
	}
	return args
}

// TestElementNotFound verifies error handling when interacting with non-existent selectors.
//
// Playwright's action model waits for elements to appear within the timeout period.
// When a selector matches no elements, Playwright waits until the timeout expires and
// reports a timeout error. The server's handleInteractionError classifies this as:
//   - -32003 (Timeout) when the error message contains "timeout" or "exceeded"
//   - -32002 (Element Not Found) when Playwright reports element state errors
//     (e.g., "not visible", "not attached", "strict mode violation")
//
// For non-existent selectors, Playwright consistently produces timeout errors (-32003).
// The -32002 code path handles cases where elements exist but are in an invalid state.
func TestElementNotFound(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	fixtures := helpers.NewFixtureServer(t)
	defer fixtures.Close()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		client.CloseSession(cleanupCtx, sessionID)
	})

	// Navigate to a page so we have a loaded DOM
	if err := client.Navigate(ctx, sessionID, fixtures.URL("simple.html")); err != nil {
		t.Fatalf("navigation failed: %v", err)
	}

	nonExistentSelector := "#this-element-does-not-exist-12345"

	t.Run("Click", func(t *testing.T) {
		result, err := client.CallTool(ctx, "click", map[string]any{
			"sessionId": sessionID,
			"selector":  nonExistentSelector,
			"timeout":   3000,
		})
		if err != nil {
			t.Fatalf("tool call should not return transport error: %v", err)
		}

		if !result.IsError {
			t.Fatal("result should be an error")
		}

		errText := getErrorText(result)
		t.Logf("Error response: %s", errText)

		errCode := parseErrorCode(t, errText)
		// Playwright waits for the element to appear, then times out.
		// handleInteractionError classifies timeout messages as -32003.
		if errCode != codeElementNotFound && errCode != codeTimeout {
			t.Errorf("expected error code %d or %d, got %d", codeElementNotFound, codeTimeout, errCode)
		}

		if !strings.Contains(errText, nonExistentSelector) {
			t.Errorf("error message should contain the selector %q, got: %s", nonExistentSelector, errText)
		}
	})

	t.Run("Fill", func(t *testing.T) {
		result, err := client.CallTool(ctx, "fill", map[string]any{
			"sessionId": sessionID,
			"selector":  nonExistentSelector,
			"value":     "test text",
			"timeout":   3000,
		})
		if err != nil {
			t.Fatalf("tool call should not return transport error: %v", err)
		}

		if !result.IsError {
			t.Fatal("result should be an error")
		}

		errText := getErrorText(result)
		t.Logf("Error response: %s", errText)

		errCode := parseErrorCode(t, errText)
		if errCode != codeElementNotFound && errCode != codeTimeout {
			t.Errorf("expected error code %d or %d, got %d", codeElementNotFound, codeTimeout, errCode)
		}

		if !strings.Contains(errText, nonExistentSelector) {
			t.Errorf("error message should contain the selector %q, got: %s", nonExistentSelector, errText)
		}
	})
}

// TestNavigationTimeout verifies error code -32003 when navigation times out.
func TestNavigationTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		client.CloseSession(cleanupCtx, sessionID)
	})

	// Start a server that accepts connections but delays response.
	// The handler uses a channel so it can be interrupted during test cleanup
	// instead of blocking httptest.Server.Close() for the full sleep duration.
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
	}))
	defer slowServer.Close()

	result, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": sessionID,
		"url":       slowServer.URL,
		"timeout":   3000, // 3 second timeout to trigger timeout quickly
	})
	if err != nil {
		t.Fatalf("tool call should not return transport error: %v", err)
	}

	if !result.IsError {
		t.Fatal("result should be an error")
	}

	errText := getErrorText(result)
	t.Logf("Error response: %s", errText)

	errCode := parseErrorCode(t, errText)
	// The slow server accepts connections but never responds, so Playwright's
	// navigation timeout fires reliably, producing a timeout error classified as -32003
	// by handleNavigationError via isTimeoutError().
	if errCode != codeTimeout {
		t.Errorf("expected error code %d (Timeout), got %d", codeTimeout, errCode)
	}

	if !containsIgnoreCase(errText, "timeout") {
		t.Errorf("error message should mention timeout, got: %s", errText)
	}

	if !strings.Contains(errText, slowServer.URL) {
		t.Errorf("error message should contain the target URL %q, got: %s", slowServer.URL, errText)
	}
}

// TestNavigationFailed verifies error code -32004 when navigating to an invalid URL.
func TestNavigationFailed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		client.CloseSession(cleanupCtx, sessionID)
	})

	// A closed port on loopback fails the navigation once it has started.
	// (An unsupported scheme is refused earlier, with [-32602], by the URL
	// policy.)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve a port: %v", err)
	}
	invalidURL := "http://" + listener.Addr().String() + "/page"
	listener.Close()

	result, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": sessionID,
		"url":       invalidURL,
	})
	if err != nil {
		t.Fatalf("tool call should not return transport error: %v", err)
	}

	if !result.IsError {
		t.Fatal("result should be an error")
	}

	errText := getErrorText(result)
	t.Logf("Error response: %s", errText)

	errCode := parseErrorCode(t, errText)
	if errCode != codeNavigationFailed {
		t.Errorf("expected error code %d, got %d", codeNavigationFailed, errCode)
	}

	if !containsIgnoreCase(errText, "navigation") && !containsIgnoreCase(errText, "failed") {
		t.Errorf("error message should mention navigation failure, got: %s", errText)
	}

	if !strings.Contains(errText, invalidURL) {
		t.Errorf("error message should contain the target URL %q, got: %s", invalidURL, errText)
	}
}

// TestErrorResponseStructure verifies the complete error response format.
// Checks that error responses have the expected structure: IsError flag,
// error code prefix, descriptive message, and relevant context.
func TestErrorResponseStructure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	// Trigger an error with invalid session ID on session_close
	result, err := client.CallTool(ctx, "session_close", map[string]any{
		"sessionId": "nonexistent-session",
	})
	if err != nil {
		t.Fatalf("tool call should not return transport error: %v", err)
	}

	t.Run("IsErrorFlagSet", func(t *testing.T) {
		if !result.IsError {
			t.Error("result.IsError should be true for error responses")
		}
	})

	t.Run("HasContent", func(t *testing.T) {
		if len(result.Content) == 0 {
			t.Fatal("error response should have at least one content block")
		}
		if result.Content[0].Type != "text" {
			t.Errorf("content type should be 'text', got %q", result.Content[0].Type)
		}
	})

	t.Run("HasErrorCode", func(t *testing.T) {
		errText := getErrorText(result)
		errCode := parseErrorCode(t, errText)
		if errCode == 0 {
			t.Errorf("error response should contain an error code, got text: %s", errText)
		}
	})

	t.Run("HasDescriptiveMessage", func(t *testing.T) {
		errText := getErrorText(result)
		if errText == "" {
			t.Error("error message should not be empty")
		}
		// Error text should be more than just the code bracket
		codePrefix := errorCodeRe.FindString(errText)
		messageAfterCode := strings.TrimSpace(strings.TrimPrefix(errText, codePrefix))
		if messageAfterCode == "" {
			t.Error("error message should contain descriptive text after the error code")
		}
	})

	t.Run("ContainsContextData", func(t *testing.T) {
		errText := getErrorText(result)
		if !strings.Contains(errText, "nonexistent-session") {
			t.Errorf("error message should contain the session ID context, got: %s", errText)
		}
	})

	t.Run("SuggestionVerification", func(t *testing.T) {
		// Tool handlers use FormatErrorForTool() which includes actionable suggestions
		// from the errors package. For session-not-found errors, the suggestion is
		// "Verify the session ID or create a new session with session_create".
		errText := getErrorText(result)
		hasSuggestion := containsIgnoreCase(errText, "verify") ||
			containsIgnoreCase(errText, "check") ||
			containsIgnoreCase(errText, "try") ||
			containsIgnoreCase(errText, "ensure") ||
			containsIgnoreCase(errText, "create a new session")
		if !hasSuggestion {
			t.Errorf("error response should contain an actionable suggestion, got: %s", errText)
		}
	})
}

// TestMultipleErrorScenarios runs through session-not-found errors across multiple tools.
func TestMultipleErrorScenarios(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	fakeSessionID := "fake-session-id"

	testCases := []struct {
		name         string
		toolName     string
		args         map[string]any
		expectedCode int
	}{
		{
			name:         "InvalidSessionOnNavigate",
			toolName:     "navigate",
			args:         map[string]any{"sessionId": fakeSessionID, "url": "https://example.com"},
			expectedCode: codeSessionNotFound,
		},
		{
			name:         "InvalidSessionOnClick",
			toolName:     "click",
			args:         map[string]any{"sessionId": fakeSessionID, "selector": "#btn"},
			expectedCode: codeSessionNotFound,
		},
		{
			name:         "InvalidSessionOnScreenshot",
			toolName:     "screenshot",
			args:         map[string]any{"sessionId": fakeSessionID},
			expectedCode: codeSessionNotFound,
		},
		{
			name:         "InvalidSessionOnExtractText",
			toolName:     "extract_text",
			args:         map[string]any{"sessionId": fakeSessionID},
			expectedCode: codeSessionNotFound,
		},
		{
			name:         "InvalidSessionOnSessionClose",
			toolName:     "session_close",
			args:         map[string]any{"sessionId": fakeSessionID},
			expectedCode: codeSessionNotFound,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := client.CallTool(ctx, tc.toolName, tc.args)
			if err != nil {
				t.Fatalf("tool call should not return transport error: %v", err)
			}

			if !result.IsError {
				t.Fatalf("expected error for %s", tc.name)
			}

			errText := getErrorText(result)
			t.Logf("Error response for %s: %s", tc.name, errText)

			errCode := parseErrorCode(t, errText)
			if errCode != tc.expectedCode {
				t.Errorf("expected error code %d, got %d for %s", tc.expectedCode, errCode, tc.name)
			}

			if !containsIgnoreCase(errText, "session") {
				t.Errorf("error message should mention 'session' for %s, got: %s", tc.name, errText)
			}
		})
	}
}

// parseErrorCode extracts the error code from the [CODE] prefix in error text.
func parseErrorCode(t *testing.T, errText string) int {
	t.Helper()
	matches := errorCodeRe.FindStringSubmatch(errText)
	if len(matches) < 2 {
		t.Logf("no error code found in text: %s", errText)
		return 0
	}
	code, err := strconv.Atoi(matches[1])
	if err != nil {
		t.Logf("failed to parse error code from %q: %v", matches[1], err)
		return 0
	}
	return code
}

// getErrorText extracts the text content from a ToolResult.
func getErrorText(result *helpers.ToolResult) string {
	if result == nil || len(result.Content) == 0 {
		return ""
	}
	for _, block := range result.Content {
		if block.Text != "" {
			return block.Text
		}
	}
	return ""
}

// containsIgnoreCase checks if s contains substr, case-insensitive.
func containsIgnoreCase(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

// TestErrorHintsRespectEnabledTools verifies that on a server serving only some
// tools, a click whose selector matches two elements suggests a more specific
// selector and does not name get_accessibility_tree, which is not served.
func TestErrorHintsRespectEnabledTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	server := helpers.NewTestServer(t, helpers.WithEnv("MCP_ENABLED_TOOLS=session_create,session_close,navigate,click"))
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	fixture := helpers.NewInlineFixtureServer("<html><body><button>One</button><button>Two</button></body></html>")
	defer fixture.Close()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create session: %v", err)
	}
	defer client.CloseSession(ctx, sessionID)
	if err := client.Navigate(ctx, sessionID, fixture.URL()); err != nil {
		t.Fatalf("failed to navigate: %v", err)
	}

	result, err := client.CallTool(ctx, "click", map[string]any{"sessionId": sessionID, "selector": "button"})
	if err != nil {
		t.Fatalf("tool call should not return transport error: %v", err)
	}
	text := extractTextContent(result)
	if !result.IsError || !strings.Contains(text, "["+strconv.Itoa(codeElementNotFound)+"]") {
		t.Fatalf("click on two matches = %q, want a [%d] error", text, codeElementNotFound)
	}
	if !strings.Contains(text, "Use a more specific selector") {
		t.Errorf("error = %q, want it to suggest a more specific selector", text)
	}
	if strings.Contains(text, "get_accessibility_tree") {
		t.Errorf("error = %q, names get_accessibility_tree, which the server does not serve", text)
	}
}

// TestToolDescriptionsNameEnabledTools verifies that a server serving the
// min-tools list (MIN_TOOLS in the Taskfile) describes its tools without
// naming the tools it does not serve.
func TestToolDescriptionsNameEnabledTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// minTools in pkg/tools/registry_test.go parses MIN_TOOLS the same way; a
	// change to how the Taskfile writes it has to be made in both.
	taskfile, err := os.ReadFile(filepath.Join("..", "Taskfile.yml"))
	if err != nil {
		t.Fatalf("failed to read Taskfile.yml: %v", err)
	}
	m := regexp.MustCompile(`(?m)^\s*MIN_TOOLS:\s*'([^']+)'`).FindSubmatch(taskfile)
	if m == nil {
		t.Fatal("Taskfile.yml does not set MIN_TOOLS")
	}

	server := helpers.NewTestServer(t, helpers.WithEnv("MCP_ENABLED_TOOLS="+string(m[1])))
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	defer server.Stop()

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	defer client.Close(ctx)

	tools, err := client.ListTools(ctx)
	if err != nil {
		t.Fatalf("failed to list tools: %v", err)
	}
	descriptions := map[string]string{}
	for _, tool := range tools {
		descriptions[tool.Name] = tool.Description
	}
	for tool, absent := range map[string][]string{
		"navigate":     {"go_back", "go_forward", "reload", "get_accessibility_tree"},
		"extract_text": {"get_accessibility_tree"},
	} {
		desc, ok := descriptions[tool]
		if !ok {
			t.Fatalf("tools/list does not include %s", tool)
		}
		for _, name := range absent {
			if regexp.MustCompile(`\b` + name + `\b`).MatchString(desc) {
				t.Errorf("%s description names %s, which the server does not serve: %q", tool, name, desc)
			}
		}
	}
}
