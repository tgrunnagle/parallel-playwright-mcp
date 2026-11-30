// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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
	)
}

// SessionCreateHandler returns the handler function for session_create.
func SessionCreateHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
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

		slog.Debug("creating session", "tool", "session_create", "mcpSessionID", mcpSessionID, "browserType", opts.BrowserType)

		// Create the browser session
		sess, err := mgr.CreateSession(ctx, mcpSessionID, opts)
		if err != nil {
			if result, ok := sessionLimitResult(err); ok {
				slog.Warn("session limit reached", "tool", "session_create", "mcpSessionID", mcpSessionID, "error", err)
				return result, nil
			}
			slog.Error("failed to create session", "tool", "session_create", "mcpSessionID", mcpSessionID, "error", err)
			return internalErrorResult("Failed to create session: %v", err), nil
		}

		slog.Info("session created via tool", "tool", "session_create", "sessionID", sess.ID, "mcpSessionID", mcpSessionID)
		return mcp.NewToolResultText(fmt.Sprintf("Created session: %s", sess.ID)), nil
	}
}

// SessionListTool returns the session_list MCP tool definition.
func SessionListTool() mcp.Tool {
	return mcp.NewTool("session_list",
		readOnlyLocalHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("List the browser sessions this connection owns, as JSON with each session's ID, browser type, current URL, title, and creation time. "+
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

		slog.Debug("closing session via tool", "tool", "session_close", "sessionID", sessionID, "mcpSessionID", mcpSessionID)

		// Close the session (manager handles ownership validation and cleanup)
		if err := mgr.CloseSession(ctx, mcpSessionID, sessionID); err != nil {
			slog.Error("failed to close session", "tool", "session_close", "sessionID", sessionID, "error", err)
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		slog.Info("session closed via tool", "tool", "session_close", "sessionID", sessionID)
		return mcp.NewToolResultText(fmt.Sprintf("Closed session: %s", sessionID)), nil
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
