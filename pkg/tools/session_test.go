package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// mockSessionManager is a mock implementation of session.BrowserSessionManager for testing.
type mockSessionManager struct {
	createSessionFunc    func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error)
	getSessionFunc       func(browserSessionID string) (*session.BrowserSession, bool)
	closeSessionFunc     func(ctx context.Context, browserSessionID string) error
	cleanupFunc          func(ctx context.Context, idleTimeout time.Duration) (int, error)
	listSessionsFunc     func(ctx context.Context) []*session.SessionInfo
	lastCreateOpts       session.SessionOptions
	lastBrowserSessionID string
}

func (m *mockSessionManager) CreateSession(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
	m.lastCreateOpts = opts
	if m.createSessionFunc != nil {
		return m.createSessionFunc(ctx, opts)
	}
	return &session.BrowserSession{ID: "sess-test-123"}, nil
}

func (m *mockSessionManager) GetSession(_ context.Context, browserSessionID string) (*session.BrowserSession, bool) {
	if m.getSessionFunc != nil {
		return m.getSessionFunc(browserSessionID)
	}
	return nil, false
}

func (m *mockSessionManager) CloseSession(ctx context.Context, browserSessionID string) error {
	m.lastBrowserSessionID = browserSessionID
	if m.closeSessionFunc != nil {
		return m.closeSessionFunc(ctx, browserSessionID)
	}
	return nil
}

func (m *mockSessionManager) ListSessions(ctx context.Context) []*session.SessionInfo {
	if m.listSessionsFunc != nil {
		return m.listSessionsFunc(ctx)
	}
	return nil
}

func (m *mockSessionManager) CloseAll(_ context.Context) error {
	return nil
}

func (m *mockSessionManager) Cleanup(ctx context.Context, idleTimeout time.Duration) (int, error) {
	if m.cleanupFunc != nil {
		return m.cleanupFunc(ctx, idleTimeout)
	}
	return 0, nil
}

// TestSessionCreateTool tests the session_create tool definition.
func TestSessionCreateTool(t *testing.T) {
	tool := SessionCreateTool()

	if tool.Name != "session_create" {
		t.Errorf("Expected tool name 'session_create', got '%s'", tool.Name)
	}

	if tool.Description == "" {
		t.Error("Tool description should not be empty")
	}

	// Verify input schema has expected properties
	schema := tool.InputSchema
	if schema.Type != "object" {
		t.Errorf("Expected input schema type 'object', got '%s'", schema.Type)
	}

	// Check that browserType, headless, and viewport properties exist
	props := schema.Properties
	if props == nil {
		t.Fatal("Input schema properties should not be nil")
	}

	if _, ok := props["browserType"]; !ok {
		t.Error("Expected 'browserType' property in input schema")
	}
	if _, ok := props["headless"]; !ok {
		t.Error("Expected 'headless' property in input schema")
	}
	viewport, ok := props["viewport"].(map[string]any)
	if !ok {
		t.Fatal("Expected 'viewport' property in input schema")
	}
	dims, _ := viewport["properties"].(map[string]any)
	for _, name := range []string{"width", "height"} {
		dim, _ := dims[name].(map[string]any)
		if dim["type"] != "integer" || dim["minimum"] != minViewportSize || dim["maximum"] != maxViewportSize {
			t.Errorf("viewport %s schema = %v, want an integer from %d to %d", name, dim, minViewportSize, maxViewportSize)
		}
	}

	// The userAgent description says what Chromium's Client Hints report.
	ua, _ := props["userAgent"].(map[string]any)
	desc, _ := ua["description"].(string)
	for _, want := range []string{
		"naming the server's platform",
		"Client Hints (the Sec-CH-UA headers and navigator.userAgentData) keep the browser's own brands and version and name the platform this user agent names, Windows when it names none",
		"a user agent naming another browser version, or no platform, disagrees with them",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("userAgent description = %q, want it to contain %q", desc, want)
		}
	}
}

// TestSessionCloseTool tests the session_close tool definition.
func TestSessionCloseTool(t *testing.T) {
	tool := SessionCloseTool()

	if tool.Name != "session_close" {
		t.Errorf("Expected tool name 'session_close', got '%s'", tool.Name)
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
}

// TestSessionCreateHandler tests the session_create handler.
func TestSessionCreateHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		createFunc     func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error)
		expectedResult string
		expectError    bool
		checkOpts      func(t *testing.T, opts session.SessionOptions)
		profiles       *ProfileConfig
		// missingDirCfg enables profiles in a directory that does not exist,
		// under the test's own temporary directory.
		missingDirCfg bool
		// headedServer runs the handler as a server configured with
		// browser.headless false.
		headedServer bool
	}{
		{
			name:      "default values",
			arguments: map[string]any{},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.BrowserType != browser.BrowserChromium {
					t.Errorf("Expected default browserType chromium, got %s", opts.BrowserType)
				}
				if !opts.Headless {
					t.Error("Expected default headless true")
				}
				if opts.Viewport == nil {
					t.Fatal("Expected default viewport to be set")
				}
				if opts.Viewport.Width != 1280 || opts.Viewport.Height != 720 {
					t.Errorf("Expected default viewport 1280x720, got %dx%d", opts.Viewport.Width, opts.Viewport.Height)
				}
			},
		},
		{
			name: "firefox browser type",
			arguments: map[string]any{
				"browserType": "firefox",
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.BrowserType != browser.BrowserFirefox {
					t.Errorf("Expected browserType firefox, got %s", opts.BrowserType)
				}
			},
		},
		{
			name: "webkit browser type",
			arguments: map[string]any{
				"browserType": "webkit",
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.BrowserType != browser.BrowserWebKit {
					t.Errorf("Expected browserType webkit, got %s", opts.BrowserType)
				}
			},
		},
		{
			name: "headless false",
			arguments: map[string]any{
				"headless": false,
			},
			expectedResult: "[-32602] Invalid parameters (parameter: headless) (reason: headless is set by the server's browser.headless setting",
			expectError:    true,
		},
		{
			name: "headless true matches the server",
			arguments: map[string]any{
				"headless": true,
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if !opts.Headless {
					t.Error("Expected headless true")
				}
			},
		},
		{
			name:         "headed server, headless omitted",
			arguments:    map[string]any{},
			headedServer: true,
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.Headless {
					t.Error("Expected headless false, the server's setting")
				}
			},
		},
		{
			name:         "headed server, headless false matches the server",
			arguments:    map[string]any{"headless": false},
			headedServer: true,
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.Headless {
					t.Error("Expected headless false")
				}
			},
		},
		{
			name:           "headed server, headless true",
			arguments:      map[string]any{"headless": true},
			headedServer:   true,
			expectedResult: "[-32602] Invalid parameters (parameter: headless) (reason: headless is set by the server's browser.headless setting (false)",
			expectError:    true,
		},
		{
			name:           "headless not a boolean",
			arguments:      map[string]any{"headless": "false"},
			expectedResult: "[-32602] Invalid parameters (parameter: headless)",
			expectError:    true,
		},
		{
			name: "viewport out of range",
			arguments: map[string]any{
				"viewport": map[string]any{"width": float64(100000), "height": float64(100000)},
			},
			createFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				t.Error("CreateSession called for an out-of-range viewport")
				return nil, errors.New("unexpected create")
			},
			expectedResult: "[-32602] Invalid parameters (parameter: viewport) (reason: viewport must be an object whose width and height are whole numbers from 100 to 4096)",
			expectError:    true,
		},
		{
			name:           "viewport not an object",
			arguments:      map[string]any{"viewport": "1280x720"},
			expectedResult: "[-32602] Invalid parameters (parameter: viewport)",
			expectError:    true,
		},
		{
			name: "viewport at the bounds",
			arguments: map[string]any{
				"viewport": map[string]any{"width": float64(100), "height": float64(4096)},
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.Viewport == nil || opts.Viewport.Width != 100 || opts.Viewport.Height != 4096 {
					t.Errorf("Viewport = %+v, want 100x4096", opts.Viewport)
				}
			},
		},
		{
			name:      "null viewport keeps the default",
			arguments: map[string]any{"viewport": nil},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.Viewport == nil || opts.Viewport.Width != 1280 || opts.Viewport.Height != 720 {
					t.Errorf("Viewport = %+v, want the 1280x720 default", opts.Viewport)
				}
			},
		},
		{
			name: "custom viewport",
			arguments: map[string]any{
				"viewport": map[string]any{
					"width":  float64(1920),
					"height": float64(1080),
				},
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.Viewport == nil {
					t.Fatal("Expected viewport to be set")
				}
				if opts.Viewport.Width != 1920 || opts.Viewport.Height != 1080 {
					t.Errorf("Expected viewport 1920x1080, got %dx%d", opts.Viewport.Width, opts.Viewport.Height)
				}
			},
		},
		{
			name: "invalid browser type",
			arguments: map[string]any{
				"browserType": "invalid",
			},
			expectedResult: "Invalid browserType",
			expectError:    true,
		},
		{
			name: "context options",
			arguments: map[string]any{
				"userAgent":    "ResearchBot admin@example.com",
				"extraHeaders": map[string]any{"X-Test": "1"},
				"locale":       "de-DE",
				"timezoneId":   "America/New_York",
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.UserAgent != "ResearchBot admin@example.com" {
					t.Errorf("UserAgent = %q", opts.UserAgent)
				}
				if opts.ExtraHeaders["X-Test"] != "1" || len(opts.ExtraHeaders) != 1 {
					t.Errorf("ExtraHeaders = %v", opts.ExtraHeaders)
				}
				if opts.Locale != "de-DE" {
					t.Errorf("Locale = %q", opts.Locale)
				}
				if opts.TimezoneID != "America/New_York" {
					t.Errorf("TimezoneID = %q", opts.TimezoneID)
				}
			},
		},
		{
			name:      "context options absent",
			arguments: map[string]any{},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.UserAgent != "" || opts.Locale != "" || opts.TimezoneID != "" || opts.ExtraHeaders != nil {
					t.Errorf("expected no context options, got %+v", opts)
				}
			},
		},
		{
			name: "non-string header",
			arguments: map[string]any{
				"extraHeaders": map[string]any{"X-Test": float64(1)},
			},
			expectedResult: `[-32602] Invalid parameters (parameter: extraHeaders) (reason: extraHeaders value for "X-Test" must be a string)`,
			expectError:    true,
		},
		{
			name: "extraHeaders not an object",
			arguments: map[string]any{
				"extraHeaders": "X-Test: 1",
			},
			expectedResult: "[-32602]",
			expectError:    true,
		},
		{
			name: "non-string userAgent",
			arguments: map[string]any{
				"userAgent": float64(5),
			},
			expectedResult: "[-32602] Invalid parameters (parameter: userAgent)",
			expectError:    true,
		},
		{
			name: "invalid timezone from playwright",
			arguments: map[string]any{
				"timezoneId": "Not/AZone",
			},
			createFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return nil, errors.New("failed to create browser context: browser.newContext: Invalid timezone ID: Not/AZone")
			},
			expectedResult: "[-32602] Invalid parameters (parameter: timezoneId)",
			expectError:    true,
		},
		{
			name:      "server default timezone refused",
			arguments: map[string]any{},
			createFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return nil, errors.New("failed to create initial page: playwright: Invalid timezone ID: Mars/Olympus")
			},
			expectedResult: `[-32602] Invalid parameters (parameter: timezoneId) (reason: The server's default time zone (browser.timezoneId) is not one the browser accepts (failed to create initial page: playwright: Invalid timezone ID: Mars/Olympus); pass a timezoneId such as America/New_York)`,
			expectError:    true,
		},
		{
			name:      "block resources",
			arguments: map[string]any{"blockResources": []any{"image", "font", "image"}},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if !slices.Equal(opts.BlockResources, []string{"image", "font"}) {
					t.Errorf("BlockResources = %v, want [image font]", opts.BlockResources)
				}
			},
		},
		{
			name:      "empty block resources",
			arguments: map[string]any{"blockResources": []any{}},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.BlockResources != nil {
					t.Errorf("BlockResources = %v, want nil", opts.BlockResources)
				}
			},
		},
		{
			name:           "invalid resource type",
			arguments:      map[string]any{"blockResources": []any{"script"}},
			expectedResult: "[-32602] Invalid parameters (parameter: blockResources) (reason: invalid resource type script: must be one of image, media, font, stylesheet)",
			expectError:    true,
		},
		{
			name:           "blockResources not an array",
			arguments:      map[string]any{"blockResources": "image"},
			expectedResult: "[-32602] Invalid parameters (parameter: blockResources)",
			expectError:    true,
		},
		{
			name: "null new parameters are absent",
			arguments: map[string]any{
				"userAgent": nil, "locale": nil, "timezoneId": nil,
				"extraHeaders": nil, "profile": nil, "blockResources": nil,
			},
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.UserAgent != "" || opts.Locale != "" || opts.TimezoneID != "" ||
					opts.ExtraHeaders != nil || opts.StorageStatePath != "" || opts.BlockResources != nil {
					t.Errorf("opts = %+v, want no new options set for null arguments", opts)
				}
			},
		},
		{
			name:           "profiles disabled",
			arguments:      map[string]any{"profile": "edgar"},
			expectedResult: "[-32602] Invalid parameters (parameter: profile) (reason: profiles are not configured; the server operator must set session.profileDir (MCP_PROFILE_DIR))",
			expectError:    true,
		},
		{
			name:           "profiles disabled by empty dir",
			arguments:      map[string]any{"profile": "edgar"},
			profiles:       &ProfileConfig{},
			expectedResult: "session.profileDir",
			expectError:    true,
		},
		{
			name:           "invalid profile name",
			arguments:      map[string]any{"profile": "../x"},
			profiles:       &ProfileConfig{Dir: os.TempDir()},
			expectedResult: "[-32602] Invalid parameters (parameter: profile)",
			expectError:    true,
		},
		{
			name:          "profile not saved yet starts clean",
			arguments:     map[string]any{"profile": "not-saved-yet"},
			missingDirCfg: true,
			checkOpts: func(t *testing.T, opts session.SessionOptions) {
				if opts.StorageStatePath != "" {
					t.Errorf("StorageStatePath = %q, want empty for a missing profile", opts.StorageStatePath)
				}
			},
		},
		{
			name:      "session creation times out",
			arguments: map[string]any{},
			createFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return nil, fmt.Errorf("failed to create browser context: %w", context.DeadlineExceeded)
			},
			expectedResult: "[-32003] Operation timed out (operation: creating a browser session)",
			expectError:    true,
		},
		{
			name:      "manager error",
			arguments: map[string]any{},
			createFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return nil, errors.New("pool not running")
			},
			expectedResult: "Failed to create session",
			expectError:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				createSessionFunc: tt.createFunc,
			}
			profiles := tt.profiles
			if tt.missingDirCfg {
				profiles = &ProfileConfig{Dir: filepath.Join(t.TempDir(), "missing")}
			}
			handler := SessionCreateHandler(mgr, DefaultTimeoutConfig(), profiles, !tt.headedServer, nil)

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "session_create",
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

			// Check if it's an error result
			if tt.expectError {
				if !result.IsError {
					t.Error("Expected error result")
				}
				// Check error message contains expected text
				text := extractTextContent(result.Content)
				if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
					t.Errorf("Expected error message to contain '%s', got '%s'", tt.expectedResult, text)
				}
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", extractTextContent(result.Content))
				}
				if tt.checkOpts != nil {
					tt.checkOpts(t, mgr.lastCreateOpts)
				}
			}
		})
	}

	limitCases := []struct {
		name       string
		err        error
		wantNames  []string
		wantAbsent string
		wantSuffix string
	}{
		{
			name:       "limit reached: maxTotal",
			err:        &session.LimitError{Limit: session.LimitMaxTotal, Value: 50},
			wantNames:  []string{"maxTotal", "(50)", "session_close", "retry later", "other clients"},
			wantAbsent: "maxPerConnection",
		},
		{
			name:      "limit reached: wrapped",
			err:       fmt.Errorf("wrapped: %w", &session.LimitError{Limit: session.LimitMaxTotal, Value: 2}),
			wantNames: []string{"maxTotal", "(2)"},
		},
		{
			name:       "limit reached: abandoned creations finishing",
			err:        &session.LimitError{Limit: session.LimitMaxPerPrincipal, Value: 2, Finishing: 2},
			wantNames:  []string{"maxPerPrincipal", "(2)", "session_close"},
			wantSuffix: "2 of them are session creations that timed out and are still finishing; retry shortly.",
		},
	}
	for _, tc := range limitCases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
					return nil, tc.err
				},
			}
			result, err := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: "session_create", Arguments: map[string]any{}},
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32603]") {
				t.Fatalf("result = %q (error %v), want a [-32603] error", text, result.IsError)
			}
			for _, want := range tc.wantNames {
				if !strings.Contains(text, want) {
					t.Errorf("error %q does not contain %q", text, want)
				}
			}
			if tc.wantAbsent != "" && strings.Contains(text, tc.wantAbsent) {
				t.Errorf("error %q should not mention %q", text, tc.wantAbsent)
			}
			if tc.wantSuffix != "" && !strings.HasSuffix(text, " "+tc.wantSuffix) {
				t.Errorf("error %q does not end with %q", text, tc.wantSuffix)
			}
			if tc.wantSuffix == "" && strings.Contains(text, "still finishing") {
				t.Errorf("error %q mentions finishing creations, want none", text)
			}
		})
	}

	// callCreate runs session_create with args on a manager that records
	// whether it was asked to create a session.
	callCreate := func(t *testing.T, args map[string]any) (text string, isError, created bool) {
		t.Helper()
		mgr := &mockSessionManager{
			createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
				created = true
				return &session.BrowserSession{ID: "sess-test-123"}, nil
			},
		}
		result, err := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "session_create", Arguments: args},
		})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		return extractTextContent(result.Content), result.IsError, created
	}

	t.Run("refused header creates no session", func(t *testing.T) {
		for _, name := range []string{"Host", "host", "HOST", "content-length", "Transfer-Encoding", "trailer", "te", "Expect", "CONNECTION", "keep-alive", "Upgrade", "Proxy-Authorization", "proxy-connection"} {
			text, isError, created := callCreate(t, map[string]any{"extraHeaders": map[string]any{name: "v"}})
			want := fmt.Sprintf(`[-32602] Invalid parameters (parameter: extraHeaders) (reason: extraHeaders may not set %q: the server refuses headers that route or frame a request).`, name)
			if !isError || !strings.HasPrefix(text, want) {
				t.Errorf("%s: result = %q, want %q", name, text, want)
			}
			if created {
				t.Errorf("%s: the manager was asked to create a session", name)
			}
		}
	})

	t.Run("control character", func(t *testing.T) {
		const secret = "SECRET-VALUE"
		tests := []struct {
			name, param, reason string
			args                map[string]any
		}{
			{"header value CR LF", "extraHeaders", `extraHeaders value for "X-Test" contains a control character`,
				map[string]any{"extraHeaders": map[string]any{"X-Test": secret + "\r\nX-Injected: 1"}}},
			{"header value LF", "extraHeaders", `extraHeaders value for "X-Test" contains a control character`,
				map[string]any{"extraHeaders": map[string]any{"X-Test": secret + "\nX-Injected: 1"}}},
			{"header value NUL", "extraHeaders", `extraHeaders value for "X-Test" contains a control character`,
				map[string]any{"extraHeaders": map[string]any{"X-Test": secret + "\x00"}}},
			{"name with a space", "extraHeaders", `extraHeaders name "Bad Name" is not a valid HTTP header name`,
				map[string]any{"extraHeaders": map[string]any{"Bad Name": secret}}},
			{"name with a colon", "extraHeaders", `extraHeaders name "X:Y" is not a valid HTTP header name`,
				map[string]any{"extraHeaders": map[string]any{"X:Y": secret}}},
			{"empty name", "extraHeaders", `extraHeaders name "" is not a valid HTTP header name`,
				map[string]any{"extraHeaders": map[string]any{"": secret}}},
			{"userAgent CR LF", "userAgent", "userAgent contains a control character",
				map[string]any{"userAgent": "UA " + secret + "\r\nX-Injected: 1"}},
			{"locale CR LF", "locale", "locale contains a control character",
				map[string]any{"locale": "en-US" + secret + "\r\nX-Injected: 1"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				text, isError, created := callCreate(t, tt.args)
				want := fmt.Sprintf("[-32602] Invalid parameters (parameter: %s) (reason: %s)", tt.param, tt.reason)
				if !isError || !strings.HasPrefix(text, want) {
					t.Errorf("result = %q, want %q", text, want)
				}
				if strings.Contains(text, secret) || strings.Contains(text, "X-Injected") {
					t.Errorf("result %q repeats the value", text)
				}
				if created {
					t.Error("the manager was asked to create a session")
				}
			})
		}
	})

	firefoxOnly := &BrowserTypes{Enabled: []browser.BrowserType{browser.BrowserFirefox}, Default: browser.BrowserFirefox}
	chromiumOnly := &BrowserTypes{Enabled: []browser.BrowserType{browser.BrowserChromium}, Default: browser.BrowserChromium}

	t.Run("default engine", func(t *testing.T) {
		mgr := &mockSessionManager{}
		result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, firefoxOnly), "session_create", map[string]any{})
		if result.IsError {
			t.Fatalf("session_create failed: %s", extractTextContent(result.Content))
		}
		if mgr.lastCreateOpts.BrowserType != browser.BrowserFirefox {
			t.Errorf("BrowserType = %q, want the server's default firefox", mgr.lastCreateOpts.BrowserType)
		}
	})

	t.Run("disabled engine", func(t *testing.T) {
		for _, requested := range []string{"firefox", "webkit"} {
			called := false
			mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
				called = true
				return nil, fmt.Errorf("must not be called")
			}}
			result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, chromiumOnly), "session_create", map[string]any{"browserType": requested})
			want := "[-32602] Invalid parameters (parameter: browserType) (reason: browserType " + requested + " is not enabled on this server; enabled: chromium"
			if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, want) {
				t.Errorf("result = %q (error %v), want %q", text, result.IsError, want)
			}
			if called {
				t.Errorf("%s: the session manager was called for a disabled engine", requested)
			}
		}
	})

	t.Run("disabled engine refused by the pool", func(t *testing.T) {
		mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, fmt.Errorf("failed to create browser context: %w: firefox", browser.ErrBrowserTypeDisabled)
		}}
		result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil), "session_create", map[string]any{"browserType": "firefox"})
		want := "browserType firefox is not enabled on this server; enabled: chromium, firefox, webkit"
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, want) {
			t.Errorf("result = %q (error %v), want [-32602] containing %q", text, result.IsError, want)
		}
	})

	t.Run("nil engines accept all three", func(t *testing.T) {
		for _, requested := range []browser.BrowserType{browser.BrowserChromium, browser.BrowserFirefox, browser.BrowserWebKit} {
			mgr := &mockSessionManager{}
			result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil), "session_create", map[string]any{"browserType": string(requested)})
			if result.IsError || mgr.lastCreateOpts.BrowserType != requested {
				t.Errorf("%s: result %q, BrowserType %q; want success on %s", requested, extractTextContent(result.Content), mgr.lastCreateOpts.BrowserType, requested)
			}
		}
	})
}

// TestSessionCloseHandler tests the session_close handler.
func TestSessionCloseHandler(t *testing.T) {
	tests := []struct {
		name           string
		arguments      map[string]any
		closeFunc      func(ctx context.Context, browserSessionID string) error
		expectError    bool
		expectedResult string
	}{
		{
			name: "successful close",
			arguments: map[string]any{
				"sessionId": "sess-123",
			},
			expectedResult: "Closed session: sess-123",
		},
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
			closeFunc: func(ctx context.Context, browserSessionID string) error {
				return session.ErrSessionNotFound
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name:      "wrapped session not found",
			arguments: map[string]any{"sessionId": "sess-invalid"},
			closeFunc: func(ctx context.Context, browserSessionID string) error {
				return fmt.Errorf("lookup: %w", session.ErrSessionNotFound)
			},
			expectError:    true,
			expectedResult: "[-32001] Session not found",
		},
		{
			name:      "close times out",
			arguments: map[string]any{"sessionId": "sess-123"},
			closeFunc: func(ctx context.Context, browserSessionID string) error {
				return fmt.Errorf("closing session sess-123: %w: still running after 10s", session.ErrCloseTimeout)
			},
			expectedResult: "Session sess-123 closed; browser cleanup is still finishing in the background",
		},
		{
			name:      "cleanup error",
			arguments: map[string]any{"sessionId": "sess-123"},
			closeFunc: func(ctx context.Context, browserSessionID string) error {
				return errors.New("failed to close browser context: target crashed")
			},
			expectedResult: "Session sess-123 closed; browser cleanup reported an error: failed to close browser context: target crashed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := &mockSessionManager{
				closeSessionFunc: tt.closeFunc,
			}
			handler := SessionCloseHandler(mgr, DefaultTimeoutConfig())

			req := mcp.CallToolRequest{
				Params: mcp.CallToolParams{
					Name:      "session_close",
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
			} else {
				if result.IsError {
					t.Errorf("Expected success result, got error: %s", text)
				}
			}

			if tt.expectedResult != "" && !strings.Contains(text, tt.expectedResult) {
				t.Errorf("Expected result to contain '%s', got '%s'", tt.expectedResult, text)
			}
		})
	}
}

// TestMCPSessionIsolation tests that handlers correctly pass MCP session IDs to manager
// TestSessionHandleWithoutOwner checks that the session tools pass the
// handle straight to the manager, with no MCP session to scope it: while auth
// is off, holding the handle is the only authority needed.
func TestSessionHandleWithoutOwner(t *testing.T) {
	t.Run("session_close closes whatever session the handle names", func(t *testing.T) {
		var closed string
		mgr := &mockSessionManager{
			closeSessionFunc: func(ctx context.Context, browserSessionID string) error {
				closed = browserSessionID
				return nil
			},
		}
		handler := SessionCloseHandler(mgr, DefaultTimeoutConfig())
		result, err := handler(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "session_close", Arguments: map[string]any{"sessionId": "sess-created-elsewhere"}},
		})
		if err != nil || result.IsError {
			t.Fatalf("session_close = %v, %v; want success", result, err)
		}
		if closed != "sess-created-elsewhere" {
			t.Errorf("manager closed %q, want sess-created-elsewhere", closed)
		}
	})

	t.Run("unknown handle is session not found", func(t *testing.T) {
		mgr := &mockSessionManager{
			closeSessionFunc: func(ctx context.Context, browserSessionID string) error {
				return session.ErrSessionNotFound
			},
		}
		handler := SessionCloseHandler(mgr, DefaultTimeoutConfig())
		result, err := handler(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "session_close", Arguments: map[string]any{"sessionId": "sess-unknown"}},
		})
		if err != nil {
			t.Fatalf("Handler returned unexpected error: %v", err)
		}
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.Contains(text, "[-32001]") || !strings.Contains(text, "sess-unknown") {
			t.Errorf("result = %q, want a [-32001] session-not-found error naming sess-unknown", text)
		}
	})
}

// TestParseViewport tests the parseViewport helper function.
func TestParseViewport(t *testing.T) {
	tests := []struct {
		name           string
		input          map[string]any
		expectedWidth  int
		expectedHeight int
		expectErr      bool
	}{
		{
			name: "valid float64 values",
			input: map[string]any{
				"width":  float64(1920),
				"height": float64(1080),
			},
			expectedWidth:  1920,
			expectedHeight: 1080,
		},
		{
			name: "valid int values",
			input: map[string]any{
				"width":  800,
				"height": 600,
			},
			expectedWidth:  800,
			expectedHeight: 600,
		},
		{
			name:           "lower bound",
			input:          map[string]any{"width": float64(100), "height": float64(100)},
			expectedWidth:  100,
			expectedHeight: 100,
		},
		{
			name:           "upper bound",
			input:          map[string]any{"width": float64(4096), "height": float64(4096)},
			expectedWidth:  4096,
			expectedHeight: 4096,
		},
		{
			name:      "missing width",
			input:     map[string]any{"height": float64(1080)},
			expectErr: true,
		},
		{
			name:      "missing height",
			input:     map[string]any{"width": float64(800)},
			expectErr: true,
		},
		{
			name:      "zero width and height",
			input:     map[string]any{"width": float64(0), "height": float64(0)},
			expectErr: true,
		},
		{
			name:      "negative height",
			input:     map[string]any{"width": float64(1920), "height": float64(-100)},
			expectErr: true,
		},
		{
			name:      "invalid width type",
			input:     map[string]any{"width": "invalid", "height": float64(1080)},
			expectErr: true,
		},
		{
			name:      "below the lower bound",
			input:     map[string]any{"width": float64(99), "height": float64(600)},
			expectErr: true,
		},
		{
			name:      "above the upper bound",
			input:     map[string]any{"width": float64(100000), "height": float64(100000)},
			expectErr: true,
		},
		{
			name:      "fractional size",
			input:     map[string]any{"width": 390.5, "height": float64(844)},
			expectErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := parseViewport(tt.input)

			if tt.expectErr {
				if err == nil {
					t.Fatalf("Expected an error, got viewport %+v", result)
				}
				text := extractTextContent(errorResult(err).Content)
				if !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "(parameter: viewport)") || !strings.Contains(text, "100 to 4096") {
					t.Errorf("error = %q, want [-32602] naming viewport and the range", text)
				}
				return
			}

			if err != nil {
				t.Fatalf("parseViewport error = %v", err)
			}
			if result.Width != tt.expectedWidth {
				t.Errorf("Expected width %d, got %d", tt.expectedWidth, result.Width)
			}
			if result.Height != tt.expectedHeight {
				t.Errorf("Expected height %d, got %d", tt.expectedHeight, result.Height)
			}
		})
	}
}

// Returns the text from the first TextContent item found.
func extractTextContent(content []mcp.Content) string {
	for _, c := range content {
		if tc, ok := mcp.AsTextContent(c); ok {
			return tc.Text
		}
	}
	return ""
}

// TestSessionCreateHandlerLoadsSavedProfile checks that a saved profile's file
// is passed to the manager as the session's storage state.
func TestSessionCreateHandlerLoadsSavedProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "edgar.json")
	if err := os.WriteFile(path, []byte(`{"cookies":[],"origins":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := &mockSessionManager{}
	result := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), &ProfileConfig{Dir: dir}, true, nil), "session_create", map[string]any{"profile": "edgar"})
	if result.IsError {
		t.Fatalf("session_create failed: %s", extractTextContent(result.Content))
	}
	if mgr.lastCreateOpts.StorageStatePath != path {
		t.Errorf("StorageStatePath = %q, want %q", mgr.lastCreateOpts.StorageStatePath, path)
	}
}

// TestSessionSaveProfileHandler covers session_save_profile's argument checks,
// none of which reach the browser.
func TestSessionSaveProfileHandler(t *testing.T) {
	found := func(string) (*session.BrowserSession, bool) {
		return &session.BrowserSession{ID: "sess-1"}, true
	}
	tests := []struct {
		name     string
		args     map[string]any
		profiles func(dir string) *ProfileConfig
		getFunc  func(string) (*session.BrowserSession, bool)
		want     string
	}{
		{
			name:     "invalid name",
			args:     map[string]any{"sessionId": "sess-1", "profile": "../x"},
			profiles: func(dir string) *ProfileConfig { return &ProfileConfig{Dir: dir} },
			getFunc:  found,
			want:     "[-32602] Invalid parameters (parameter: profile) (reason: invalid profile name \"../x\"",
		},
		{
			name:     "uppercase name",
			args:     map[string]any{"sessionId": "sess-1", "profile": "Edgar"},
			profiles: func(dir string) *ProfileConfig { return &ProfileConfig{Dir: dir} },
			getFunc:  found,
			want:     "[-32602] Invalid parameters (parameter: profile)",
		},
		{
			name:     "name too long",
			args:     map[string]any{"sessionId": "sess-1", "profile": strings.Repeat("a", 65)},
			profiles: func(dir string) *ProfileConfig { return &ProfileConfig{Dir: dir} },
			getFunc:  found,
			want:     "[-32602] Invalid parameters (parameter: profile)",
		},
		{
			name:     "profiles disabled",
			args:     map[string]any{"sessionId": "sess-1", "profile": "edgar"},
			profiles: func(string) *ProfileConfig { return nil },
			getFunc:  found,
			want:     "[-32602] Invalid parameters (parameter: profile) (reason: profiles are not configured; the server operator must set session.profileDir",
		},
		{
			name:     "missing profile",
			args:     map[string]any{"sessionId": "sess-1"},
			profiles: func(dir string) *ProfileConfig { return &ProfileConfig{Dir: dir} },
			getFunc:  found,
			want:     "[-32602] Invalid parameters (parameter: profile) (reason: profile is required)",
		},
		{
			name:     "missing sessionId",
			args:     map[string]any{"profile": "edgar"},
			profiles: func(dir string) *ProfileConfig { return &ProfileConfig{Dir: dir} },
			getFunc:  found,
			want:     "[-32602] Invalid parameters (parameter: sessionId)",
		},
		{
			name:     "session not found",
			args:     map[string]any{"sessionId": "sess-missing", "profile": "edgar"},
			profiles: func(dir string) *ProfileConfig { return &ProfileConfig{Dir: dir} },
			want:     "[-32001]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			mgr := &mockSessionManager{getSessionFunc: tt.getFunc}
			handler := SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), tt.profiles(dir))
			result := callTool(t, handler, "session_save_profile", tt.args)
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, tt.want) {
				t.Errorf("result = %q (error %v), want prefix %q", text, result.IsError, tt.want)
			}
			// Nothing is written, in the profile directory or where "../x" points.
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("profile directory entries = %v (%v), want none", entries, err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "x.json")); err == nil {
				t.Error("x.json was written outside the profile directory")
			}
		})
	}
}

// TestSessionSaveProfileTool checks the tool's schema.
func TestSessionSaveProfileTool(t *testing.T) {
	tool := SessionSaveProfileTool()
	if tool.Name != "session_save_profile" {
		t.Errorf("name = %q", tool.Name)
	}
	for _, p := range []string{"sessionId", "profile", "timeout"} {
		if _, ok := tool.InputSchema.Properties[p]; !ok {
			t.Errorf("schema lacks %q", p)
		}
	}
	if !slices.Contains(tool.InputSchema.Required, "sessionId") || !slices.Contains(tool.InputSchema.Required, "profile") {
		t.Errorf("required = %v, want sessionId and profile", tool.InputSchema.Required)
	}
}

// TestSessionListHandler checks session_list's JSON for the manager's list.
func TestSessionListHandler(t *testing.T) {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mgr := &mockSessionManager{
		listSessionsFunc: func(context.Context) []*session.SessionInfo {
			return []*session.SessionInfo{{
				ID: "sess-1", BrowserType: "firefox", URL: "https://example.com/", Title: "Example",
				CreatedAt: created, LastAccess: created.Add(time.Minute),
			}}
		},
	}
	result := callTool(t, SessionListHandler(mgr, DefaultTimeoutConfig()), "session_list", map[string]any{})
	if result.IsError {
		t.Fatalf("session_list returned an error: %v", result.Content)
	}
	var got struct {
		Sessions []map[string]string `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(extractTextContent(result.Content)), &got); err != nil {
		t.Fatalf("decoding result: %v", err)
	}
	want := map[string]string{
		"sessionId": "sess-1", "browserType": "firefox", "url": "https://example.com/", "title": "Example",
		"createdAt": "2026-12-01T10:00:00Z", "lastAccess": "2026-12-01T10:01:00Z",
	}
	if len(got.Sessions) != 1 || !reflect.DeepEqual(got.Sessions[0], want) {
		t.Errorf("sessions = %v, want [%v]", got.Sessions, want)
	}

	empty := callTool(t, SessionListHandler(&mockSessionManager{}, DefaultTimeoutConfig()), "session_list", map[string]any{})
	if text := extractTextContent(empty.Content); !strings.Contains(text, `"sessions": []`) {
		t.Errorf("empty list = %s, want an empty sessions array", text)
	}
}

// TestSessionDeleteProfileHandler checks session_delete_profile: it removes the
// profile file, reports a name with none as a non-error, and rejects an
// invalid name.
func TestSessionDeleteProfileHandler(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shop.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	del := SessionDeleteProfileHandler(DefaultTimeoutConfig(), &ProfileConfig{Dir: dir})

	r := callTool(t, del, "session_delete_profile", map[string]any{"profile": "shop"})
	if text := extractTextContent(r.Content); r.IsError || text != "Deleted profile: shop" {
		t.Errorf("first delete = %q (error %v), want Deleted profile: shop", text, r.IsError)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("profile file still present: %v", err)
	}

	r = callTool(t, del, "session_delete_profile", map[string]any{"profile": "shop"})
	if text := extractTextContent(r.Content); r.IsError || text != "No profile saved as shop" {
		t.Errorf("second delete = %q (error %v), want No profile saved as shop", text, r.IsError)
	}

	for _, args := range []map[string]any{{"profile": "../shop"}, {"profile": "Shop"}, {"profile": 7}, {}} {
		r = callTool(t, del, "session_delete_profile", args)
		if text := extractTextContent(r.Content); !r.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Errorf("delete %v = %q, want [-32602]", args, text)
		}
	}

	r = callTool(t, SessionDeleteProfileHandler(DefaultTimeoutConfig(), nil), "session_delete_profile", map[string]any{"profile": "shop"})
	if text := extractTextContent(r.Content); !r.IsError || !strings.Contains(text, "profiles are not configured") {
		t.Errorf("delete with profiles off = %q, want the not-configured error", text)
	}
}

// TestSessionListProfilesHandler checks session_list_profiles: profile files
// only, sorted by name, with sizes, save times, and the limit.
func TestSessionListProfilesHandler(t *testing.T) {
	dir := t.TempDir()
	saved := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for name, content := range map[string]string{
		"shop.json":         "{}",
		"bank.json":         `{"cookies":[]}`,
		".shop.json-1.tmp":  "partial",
		"notes.txt":         "x",
		"Upper.json":        "{}",
		"with.dot.json":     "{}",
		"zeta-profile.json": "1234",
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, saved, saved); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A <name>.json symlink is not a profile file, so it is not listed.
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(dir, "shop.json"), filepath.Join(dir, "link.json")); err != nil {
			t.Fatal(err)
		}
	}
	list := SessionListProfilesHandler(DefaultTimeoutConfig(), &ProfileConfig{Dir: dir, MaxCount: 20})

	r := callTool(t, list, "session_list_profiles", map[string]any{})
	if r.IsError {
		t.Fatalf("session_list_profiles: %s", extractTextContent(r.Content))
	}
	var got profileListResponse
	if err := json.Unmarshal([]byte(extractTextContent(r.Content)), &got); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	want := profileListResponse{Limit: 20, Profiles: []profileEntry{
		{Name: "bank", Bytes: 14, SavedAt: "2026-03-04T05:06:07Z"},
		{Name: "shop", Bytes: 2, SavedAt: "2026-03-04T05:06:07Z"},
		{Name: "zeta-profile", Bytes: 4, SavedAt: "2026-03-04T05:06:07Z"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("session_list_profiles = %+v, want %+v", got, want)
	}

	t.Run("missing directory is an empty list", func(t *testing.T) {
		missing := SessionListProfilesHandler(DefaultTimeoutConfig(), &ProfileConfig{Dir: filepath.Join(dir, "missing"), MaxCount: 3})
		r := callTool(t, missing, "session_list_profiles", map[string]any{})
		var got map[string]any
		if err := json.Unmarshal([]byte(extractTextContent(r.Content)), &got); r.IsError || err != nil {
			t.Fatalf("session_list_profiles = %s (%v)", extractTextContent(r.Content), err)
		}
		if profiles, ok := got["profiles"].([]any); !ok || len(profiles) != 0 || got["limit"] != float64(3) {
			t.Errorf("session_list_profiles = %v, want an empty profiles array and limit 3", got)
		}
	})

	t.Run("profiles disabled", func(t *testing.T) {
		r := callTool(t, SessionListProfilesHandler(DefaultTimeoutConfig(), &ProfileConfig{}), "session_list_profiles", map[string]any{})
		text := extractTextContent(r.Content)
		if !r.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "profiles are not configured") {
			t.Errorf("session_list_profiles = %q, want [-32603] not configured", text)
		}
	})
}

// TestSessionCreateUnreadableProfile checks that a profile the browser cannot
// load fails session_create with the could-not-be-read text and no cause.
func TestSessionCreateUnreadableProfile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shop.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
		return nil, fmt.Errorf("failed to create browser context: %w", fmt.Errorf("%w: open %s: bad json", browser.ErrStorageState, dir))
	}}
	r := callTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), &ProfileConfig{Dir: dir}, true, nil), "session_create", map[string]any{"profile": "shop"})
	want := "[-32603] Failed to load profile shop: the saved profile could not be read; save it again or delete it with session_delete_profile"
	if text := extractTextContent(r.Content); !r.IsError || text != want {
		t.Errorf("session_create = %q, want %q", text, want)
	}
}
