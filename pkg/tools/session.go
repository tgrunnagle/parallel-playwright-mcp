// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// Default viewport dimensions when not specified.
const (
	defaultViewportWidth  = 1280
	defaultViewportHeight = 720
)

// SessionCreateTool returns the session_create MCP tool definition.
func SessionCreateTool() mcp.Tool {
	return mcp.NewTool("session_create",
		sessionCreateHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Create an isolated browser session, with its own cookies and storage, and return 'Created session: <id>'. "+
			"Pass the ID as sessionId to the other tools and close the session with session_close when done; a session unused for the server's idle timeout (15 minutes by default) is closed, and its ID then returns a session-not-found error. "+
			"A connection holds a limited number of sessions, and over the limit this returns an error naming the limit. "+
			"For a one-off read of a single URL, navigate_and_extract_text needs no session."),
		mcp.WithString("browserType",
			mcp.Description("Browser engine to use (chromium, firefox, or webkit)"),
			mcp.Enum("chromium", "firefox", "webkit"),
		),
		mcp.WithBoolean("headless",
			mcp.Description("Run browser in headless mode (default: true)"),
		),
		mcp.WithObject("viewport",
			mcp.Description("Viewport size (default: 1280x720)"),
			mcp.Properties(map[string]any{
				"width": map[string]any{
					"type":        "number",
					"description": "Viewport width in pixels",
				},
				"height": map[string]any{
					"type":        "number",
					"description": "Viewport height in pixels",
				},
			}),
		),
		mcp.WithString("userAgent",
			mcp.Description("User-Agent header and navigator.userAgent for this session. Some sites, SEC EDGAR among them, require it to name the requester with contact details. Default: a user agent matching the bundled browser"),
		),
		mcp.WithObject("extraHeaders",
			mcp.Description("Extra HTTP headers, as header name to string value, sent with every request the session makes. "+
				"They go to every origin a page loads from, third-party hosts included, so never put credentials or tokens here"),
			mcp.AdditionalProperties(map[string]any{"type": "string"}),
		),
		mcp.WithString("locale",
			mcp.Description("Browser locale, such as en-US; sets navigator.language and the Accept-Language header"),
		),
		mcp.WithString("timezoneId",
			mcp.Description("IANA time zone for the page, such as America/New_York"),
		),
		mcp.WithString("profile",
			mcp.Description("Saved sign-in to start from: loads the cookies and storage session_save_profile saved under this name. "+
				"A name with no saved profile yet starts a clean session, so the first sign-in can create it. "+
				"Names use 1 to 64 characters from a-z, 0-9, _ and -. Profiles are shared by every connection to this server, and work only when the server sets session.profileDir"),
		),
		mcp.WithArray("blockResources",
			mcp.Description("Resource types whose requests the session aborts, to load ad-heavy pages faster: any of image, media, font, stylesheet. "+
				"Page text still loads. Blocked requests appear in get_network_logs with blocked: true and are left out of a summary's failedRequests. "+
				"Blocking routes every request, which turns off the browser's HTTP cache for the session, so scripts and pages that are not blocked are fetched again on every load. Default: block nothing"),
			mcp.WithStringEnumItems(session.BlockableResourceTypes),
		),
	)
}

// SessionCreateHandler returns the handler function for session_create.
// profiles locates saved sign-ins; nil disables them.
func SessionCreateHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, profiles *ProfileConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_create")

		// Apply timeout with default category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Extract MCP session ID from context for ownership tracking
		mcpSessionID := getMCPSessionID(ctx)

		// Parse arguments with defaults
		opts := session.SessionOptions{
			BrowserType: browser.BrowserChromium,
			Headless:    true,
			Viewport:    &browser.Viewport{Width: defaultViewportWidth, Height: defaultViewportHeight},
		}

		// Parse browserType if provided
		browserType := req.GetString("browserType", "")
		if browserType != "" {
			switch browserType {
			case "chromium":
				opts.BrowserType = browser.BrowserChromium
			case "firefox":
				opts.BrowserType = browser.BrowserFirefox
			case "webkit":
				opts.BrowserType = browser.BrowserWebKit
			default:
				slog.Error("invalid browser type", "tool", "session_create", "browserType", browserType)
				return paramErrorResult("browserType", fmt.Sprintf("Invalid browserType: %s. Must be chromium, firefox, or webkit", browserType)), nil
			}
		}

		// Parse headless if provided
		// GetArguments returns a map[string]any that we can check for key existence
		if _, ok := args["headless"]; ok {
			opts.Headless = req.GetBool("headless", true)
		}

		// Parse viewport if provided
		if vpArg, ok := args["viewport"]; ok && vpArg != nil {
			if vpMap, ok := vpArg.(map[string]any); ok {
				viewport := parseViewport(vpMap)
				if viewport != nil {
					opts.Viewport = viewport
				}
			}
		}

		if bad := parseContextOptions(args, &opts, profiles); bad != nil {
			return bad, nil
		}

		slog.Debug("creating session", "tool", "session_create", "mcpSessionID", mcpSessionID, "browserType", opts.BrowserType)

		// Create the browser session
		sess, err := mgr.CreateSession(ctx, mcpSessionID, opts)
		if err != nil {
			if result, ok := sessionLimitResult(err); ok {
				slog.Warn("session limit reached", "tool", "session_create", "mcpSessionID", mcpSessionID, "error", err)
				return result, nil
			}
			if opts.TimezoneID != "" && isInvalidTimezoneError(err) {
				return paramErrorResult("timezoneId", fmt.Sprintf("Invalid timezoneId %q: %v", opts.TimezoneID, err)), nil
			}
			slog.Error("failed to create session", "tool", "session_create", "mcpSessionID", mcpSessionID, "error", err)
			return internalErrorResult("Failed to create session: %v", err), nil
		}

		slog.Info("session created via tool", "tool", "session_create", "sessionID", session.LogID(sess.ID), "mcpSessionID", mcpSessionID)
		return mcp.NewToolResultText(fmt.Sprintf("Created session: %s", sess.ID)), nil
	}
}

// SessionListTool returns the session_list MCP tool definition.
func SessionListTool() mcp.Tool {
	return mcp.NewTool("session_list",
		readOnlyLocalHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("List the browser sessions this connection owns, as JSON with each session's ID, browser type, current URL, title, creation time, and tabCount, the number of open tabs it tracks. "+
			"Use it to recover a session ID; session_create starts a new session. Sessions of other connections are never listed."),
	)
}

// SessionListHandler returns the handler function for session_list.
func SessionListHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_list")

		// Apply timeout with default category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Extract MCP session ID from context for ownership scoping
		mcpSessionID := getMCPSessionID(ctx)

		// Get all sessions for this MCP connection
		sessions := mgr.ListSessions(mcpSessionID)

		slog.Debug("sessions listed", "tool", "session_list", "mcpSessionID", mcpSessionID, "count", len(sessions))

		// Format response as JSON
		response, err := formatSessionList(sessions)
		if err != nil {
			slog.Error("failed to format session list", "tool", "session_list", "error", err)
			return internalErrorResult("Failed to format session list: %v", err), nil
		}

		return mcp.NewToolResultText(response), nil
	}
}

// SessionCloseTool returns the session_close MCP tool definition.
func SessionCloseTool() mcp.Tool {
	return mcp.NewTool("session_close",
		sessionCloseHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Close a browser session and release its browser context, pages, and logs. "+
			"The session ID stops working afterwards, and closing it again returns a session-not-found error. "+
			"Use it when done with a session; navigate_and_extract_text closes its temporary session itself."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID to close"),
		),
	)
}

// SessionCloseHandler returns the handler function for session_close.
func SessionCloseHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_close")

		// Apply timeout with default category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Extract MCP session ID from context for ownership validation
		mcpSessionID := getMCPSessionID(ctx)

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "session_close")
			return requiredParamResult("sessionId"), nil
		}

		slog.Debug("closing session via tool", "tool", "session_close", "sessionID", session.LogID(sessionID), "mcpSessionID", mcpSessionID)

		// Close the session (manager handles ownership validation and cleanup)
		if err := mgr.CloseSession(ctx, mcpSessionID, sessionID); err != nil {
			slog.Error("failed to close session", "tool", "session_close", "sessionID", session.LogID(sessionID), "error", err)
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		slog.Info("session closed via tool", "tool", "session_close", "sessionID", session.LogID(sessionID))
		return mcp.NewToolResultText(fmt.Sprintf("Closed session: %s", sessionID)), nil
	}
}

// SessionSaveProfileTool returns the session_save_profile MCP tool definition.
func SessionSaveProfileTool() mcp.Tool {
	return mcp.NewTool("session_save_profile",
		sessionSaveProfileHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Save a session's sign-in (cookies, local storage, and IndexedDB) as a named profile, replacing any profile saved earlier under that name, and return 'Saved profile: <name>'. "+
			"Pass the name as profile to session_create to start a later session already signed in, from this or any other connection. "+
			"The file holds live session cookies but not sessionStorage, and saving works only when the server sets session.profileDir."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID whose sign-in to save"),
		),
		mcp.WithString("profile",
			mcp.Required(),
			mcp.Description("Profile name, 1 to 64 characters from a-z, 0-9, _ and -"),
		),
	)
}

// SessionSaveProfileHandler returns the handler function for session_save_profile.
// profiles locates saved sign-ins; nil disables them.
func SessionSaveProfileHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, profiles *ProfileConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_save_profile")

		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		mcpSessionID := getMCPSessionID(ctx)

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			return requiredParamResult("sessionId"), nil
		}
		profile, bad := optionalString(args, "profile")
		if bad != nil {
			return bad, nil
		}
		if profile == "" {
			return requiredParamResult("profile"), nil
		}
		path, bad := profiles.profilePath(profile)
		if bad != nil {
			return bad, nil
		}

		sess, ok := mgr.GetSession(mcpSessionID, sessionID)
		if !ok {
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		if err := saveProfile(sess.Context, path); err != nil {
			slog.Error("failed to save profile", "tool", "session_save_profile", "sessionID", session.LogID(sessionID), "profile", profile, "error", err)
			return internalErrorResult("Failed to save profile %s: %v", profile, err), nil
		}

		slog.Info("profile saved", "tool", "session_save_profile", "sessionID", session.LogID(sessionID), "profile", profile)
		return mcp.NewToolResultText(fmt.Sprintf("Saved profile: %s", profile)), nil
	}
}

// getMCPSessionID extracts the MCP session ID from the context.
// The mcp-go library stores session information in the context during request handling.
func getMCPSessionID(ctx context.Context) string {
	clientSession := server.ClientSessionFromContext(ctx)
	if clientSession != nil {
		return clientSession.SessionID()
	}
	return ""
}

// parseContextOptions reads session_create's browser context options into
// opts: userAgent, locale, timezoneId, extraHeaders, blockResources, and the
// profile to load. It returns a tool error result for the first bad argument.
func parseContextOptions(args map[string]any, opts *session.SessionOptions, profiles *ProfileConfig) *mcp.CallToolResult {
	var bad *mcp.CallToolResult
	if opts.UserAgent, bad = optionalString(args, "userAgent"); bad != nil {
		return bad
	}
	if opts.Locale, bad = optionalString(args, "locale"); bad != nil {
		return bad
	}
	if opts.TimezoneID, bad = optionalString(args, "timezoneId"); bad != nil {
		return bad
	}
	if opts.ExtraHeaders, bad = parseExtraHeaders(args); bad != nil {
		return bad
	}
	if opts.BlockResources, bad = parseBlockResources(args); bad != nil {
		return bad
	}
	profile, bad := optionalString(args, "profile")
	if bad != nil || profile == "" {
		return bad
	}
	opts.StorageStatePath, bad = profiles.loadPath(profile)
	return bad
}

// optionalString returns the string argument name, or "" when it is absent or
// null. A value of another type is a -32602 error.
func optionalString(args map[string]any, name string) (string, *mcp.CallToolResult) {
	v, ok := args[name]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", paramErrorResult(name, fmt.Sprintf("%s must be a string", name))
	}
	return s, nil
}

// parseExtraHeaders returns the extraHeaders argument as a header map, or nil
// when it is absent. A value that is not an object, or a header whose value is
// not a string, is a -32602 error naming the header.
func parseExtraHeaders(args map[string]any) (map[string]string, *mcp.CallToolResult) {
	v, ok := args["extraHeaders"]
	if !ok || v == nil {
		return nil, nil
	}
	raw, ok := v.(map[string]any)
	if !ok {
		return nil, paramErrorResult("extraHeaders", "extraHeaders must be an object of header name to string value")
	}
	if len(raw) == 0 {
		return nil, nil
	}
	headers := make(map[string]string, len(raw))
	for name, value := range raw {
		s, ok := value.(string)
		if !ok {
			return nil, paramErrorResult("extraHeaders", fmt.Sprintf("extraHeaders value for %q must be a string", name))
		}
		headers[name] = s
	}
	return headers, nil
}

// parseBlockResources returns the blockResources argument without duplicates,
// or nil when it is absent or empty. A value that is not an array of
// blockable resource types is a -32602 error.
func parseBlockResources(args map[string]any) ([]string, *mcp.CallToolResult) {
	v, ok := args["blockResources"]
	if !ok || v == nil {
		return nil, nil
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, paramErrorResult("blockResources", "blockResources must be an array of resource types")
	}
	var types []string
	for _, item := range raw {
		t, ok := item.(string)
		if !ok || !slices.Contains(session.BlockableResourceTypes, t) {
			return nil, paramErrorResult("blockResources", fmt.Sprintf("invalid resource type %v: must be one of %s", item, strings.Join(session.BlockableResourceTypes, ", ")))
		}
		if !slices.Contains(types, t) {
			types = append(types, t)
		}
	}
	return types, nil
}

// isInvalidTimezoneError reports whether a session creation error is
// Playwright rejecting the timezoneId.
func isInvalidTimezoneError(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "invalid timezone")
}

// parseViewport extracts width and height from a viewport parameter object.
// Returns nil if the viewport cannot be parsed or is invalid.
func parseViewport(vp map[string]any) *browser.Viewport {
	var width, height int

	// Parse width (may come as float64 from JSON)
	switch w := vp["width"].(type) {
	case float64:
		width = int(w)
	case int:
		width = w
	default:
		return nil
	}

	// Parse height (may come as float64 from JSON)
	switch h := vp["height"].(type) {
	case float64:
		height = int(h)
	case int:
		height = h
	default:
		return nil
	}

	// Validate dimensions are positive
	if width <= 0 || height <= 0 {
		return nil
	}

	return &browser.Viewport{Width: width, Height: height}
}

// SessionListResponse represents the JSON response structure for session_list.
type SessionListResponse struct {
	Sessions []SessionListItem `json:"sessions"`
}

// SessionListItem represents a single session in the list response.
type SessionListItem struct {
	SessionID   string `json:"sessionId"`
	BrowserType string `json:"browserType"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	CreatedAt   string `json:"createdAt"`
	TabCount    int    `json:"tabCount"`
}

// formatSessionList converts SessionInfo slice to JSON string response.
func formatSessionList(sessions []*session.SessionInfo) (string, error) {
	items := make([]SessionListItem, 0, len(sessions))

	for _, sess := range sessions {
		items = append(items, SessionListItem{
			SessionID:   sess.ID,
			BrowserType: string(sess.BrowserType),
			URL:         sess.URL,
			Title:       sess.Title,
			CreatedAt:   sess.CreatedAt.Format(time.RFC3339),
			TabCount:    sess.TabCount,
		})
	}

	response := SessionListResponse{Sessions: items}

	jsonBytes, err := json.MarshalIndent(response, "", "  ")
	if err != nil {
		return "", err
	}

	return string(jsonBytes), nil
}

// createTemporarySession creates the headless temporary session a tool runs
// in when it is called without a sessionId, and returns it with the function
// that closes it. The close runs without ctx's deadline, which may have passed
// by then. When the session cannot be created it returns the error result
// instead: the session-limit error, or [-32603].
func createTemporarySession(ctx context.Context, mgr session.BrowserSessionManager, mcpSessionID, tool string, browserType browser.BrowserType) (*session.BrowserSession, func(), *mcp.CallToolResult) {
	slog.Debug("creating temporary session", "tool", tool, "browserType", browserType)
	sess, err := mgr.CreateSession(ctx, mcpSessionID, session.SessionOptions{
		BrowserType: browserType,
		Headless:    true,
		Temporary:   true,
	})
	if err != nil {
		if result, ok := sessionLimitResult(err); ok {
			slog.Warn("session limit reached", "tool", tool, "mcpSessionID", mcpSessionID, "error", err)
			return nil, nil, result
		}
		slog.Error("failed to create temporary session", "tool", tool, "error", err)
		return nil, nil, internalErrorResult("Failed to create temporary session: %v", err)
	}
	release := func() {
		_ = mgr.CloseSession(context.WithoutCancel(ctx), mcpSessionID, sess.ID)
	}
	return sess, release, nil
}
