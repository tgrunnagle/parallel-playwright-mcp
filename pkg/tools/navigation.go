// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// NavigateTool returns the navigate MCP tool definition.
// Navigate loads a URL in the browser session with configurable wait conditions.
func NavigateTool() mcp.Tool {
	return mcp.NewTool("navigate",
		pageChangeHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Load an http, https, or data: URL, or about:blank, in the session's active page and return a state summary of the page after it loads, including the HTTP status of the document the tab shows and, when the page looks like a bot challenge or block page, a suspectedBlock reason; any other scheme, or a private network address the server refuses, returns [-32602]; a URL that starts a download, or a PDF the browser shows in its viewer, returns [-32004] pointing to fetch; and a load that times out after the page's document arrived returns [-32003] saying the page can be read as it is. "+
			"Use go_back, go_forward, or reload to move through history instead, or navigate_and_extract_text for a one-off read with no session. "+
			"Set includeSnapshot to get element refs for the next action without another call."+
			" "+openedTabDescription),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("url",
			mcp.Required(),
			mcp.Description("URL to navigate to: "+browserURLParamDescription),
		),
		mcp.WithString("waitUntil",
			mcp.Description("Wait condition: load (default), domcontentloaded, or networkidle"),
			mcp.Enum("load", "domcontentloaded", "networkidle"),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription),
		),
	)
}

// NavigateHandler returns the handler function for navigate. policy decides
// which URLs it may load; nil applies the scheme rules only.
func NavigateHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig, policy *URLPolicy) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "navigate")

		// Apply timeout with navigation category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		// Parse and validate required sessionId parameter
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "navigate")
			return requiredParamResult("sessionId"), nil
		}

		// Parse and validate required url parameter
		url := req.GetString("url", "")
		if url == "" {
			slog.Error("missing required url", "tool", "navigate", "sessionID", session.LogID(sessionID))
			return requiredParamResult("url"), nil
		}
		if _, err := policy.checkURL(ctx, url, useBrowser); err != nil {
			slog.Debug("url refused", "tool", "navigate", "sessionID", session.LogID(sessionID), "error", err)
			return errorResult(err), nil
		}

		slog.Debug("navigating", "tool", "navigate", "sessionID", session.LogID(sessionID), "url", url)

		// Build Playwright options from optional parameters. A bad waitUntil
		// is rejected before the session is looked up.
		opts, err := buildGotoOptions(args)
		if err != nil {
			return errorResult(err), nil
		}

		// Retrieve browser session
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "navigate", "sessionID", session.LogID(sessionID))
			return newNavigationSessionNotFoundError(sessionID), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "navigate", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		rec := startAction(ctx, sess, page, "navigate", "", args, timeoutConfig, responseConfig)

		// Mark the document the tab shows, so a timeout can tell whether the
		// navigation brought a new one. A page that does not answer delays the
		// navigation by at most documentCheckTimeout, and is left unmarked.
		markCtx, cancelMark := context.WithTimeout(ctx, documentCheckTimeout)
		marked := markShownDocument(markCtx, page)
		cancelMark()

		// The navigation gets what is left of the call's timeout after the
		// mark, even when the caller set one.
		if remaining := PlaywrightTimeoutFromContext(ctx); remaining != nil && (opts.Timeout == nil || *remaining < *opts.Timeout) {
			opts.Timeout = remaining
		}

		// Execute navigation
		sess.TakeRefusedNavigation(page)
		resp, err := page.Goto(url, opts)
		if err != nil {
			if result, ok := navigationRefusedResult(sess, page, url); ok {
				return result, nil
			}
			operation := fmt.Sprintf("navigation to %s", url)
			if ctxErr := HandleContextError(ctx, operation); ctxErr != nil {
				slog.Error("navigation context error", "tool", "navigate", "sessionID", session.LogID(sessionID), "url", url, "error", ctxErr)
				var timeoutErr *errors.TimeoutError
				if stderrors.As(ctxErr, &timeoutErr) {
					addReadableHint(ctx, page, marked, timeoutErr)
				}
				return errorResult(ctxErr), nil
			}
			if result, ok := downloadStartedResult(err, url); ok {
				return result, nil
			}
			if isTimeoutError(err) {
				slog.Error("navigation timeout", "tool", "navigate", "sessionID", session.LogID(sessionID), "url", url, "error", err)
				timeoutErr := errors.WrapTimeoutError(operation, 0, err)
				addReadableHint(ctx, page, marked, timeoutErr)
				return errorResult(timeoutErr), nil
			}
			slog.Error("navigation failed", "tool", "navigate", "sessionID", session.LogID(sessionID), "url", url, "error", err)
			return handleNavigationError(err, url), nil
		}
		rec.navigated(resp)

		// A PDF the browser shows in its viewer, rather than downloading, has
		// no text to read, so it is pointed to fetch like a download.
		if result, ok := nonHTMLDocumentResult(ctx, page, false); ok {
			return result, nil
		}

		slog.Info("navigation completed", "tool", "navigate", "sessionID", session.LogID(sessionID), "url", url)
		return rec.finish(ctx, fmt.Sprintf("Navigated to %s", url)), nil
	}
}

// GoBackTool returns the go_back MCP tool definition.
// GoBack navigates to the previous page in browser history.
func GoBackTool() mcp.Tool {
	return mcp.NewTool("go_back",
		pageChangeHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Go back one page in the session's history and return a state summary of the page reached. "+
			"Use navigate to load a specific URL instead, and go_forward to undo. "+
			"With no previous page it reports 'No previous page in history' and leaves the page as it is."+
			" "+openedTabDescription),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("waitUntil",
			mcp.Description("Wait condition: load (default), domcontentloaded, or networkidle"),
			mcp.Enum("load", "domcontentloaded", "networkidle"),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription),
		),
	)
}

// GoBackHandler returns the handler function for go_back.
func GoBackHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "go_back")

		// Apply timeout with navigation category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		// Parse and validate required sessionId parameter
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "go_back")
			return requiredParamResult("sessionId"), nil
		}

		// Build Playwright options from optional parameters. A bad waitUntil
		// is rejected before the session is looked up.
		opts, err := buildGoBackOptions(args)
		if err != nil {
			return errorResult(err), nil
		}

		// Retrieve browser session
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "go_back", "sessionID", session.LogID(sessionID))
			return newNavigationSessionNotFoundError(sessionID), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "go_back", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		rec := startAction(ctx, sess, page, "go_back", "", args, timeoutConfig, responseConfig)

		if opts.Timeout == nil {
			opts.Timeout = PlaywrightTimeoutFromContext(ctx)
		}

		// Execute back navigation
		resp, err := page.GoBack(opts)
		if err != nil {
			if ctxErr := HandleContextError(ctx, "go_back"); ctxErr != nil {
				slog.Error("go_back context error", "tool", "go_back", "sessionID", session.LogID(sessionID), "error", ctxErr)
				return errorResult(ctxErr), nil
			}
			slog.Error("go_back failed", "tool", "go_back", "sessionID", session.LogID(sessionID), "error", err)
			return handleNavigationError(err, "back"), nil
		}
		rec.navigated(resp)

		// Handle case where no previous page exists
		if resp == nil {
			slog.Debug("no previous page in history", "tool", "go_back", "sessionID", session.LogID(sessionID))
			return rec.finish(ctx, "No previous page in history"), nil
		}

		slog.Debug("navigated back", "tool", "go_back", "sessionID", session.LogID(sessionID), "url", resp.URL())
		return rec.finish(ctx, fmt.Sprintf("Navigated back to %s", resp.URL())), nil
	}
}

// GoForwardTool returns the go_forward MCP tool definition.
// GoForward navigates to the next page in browser history.
func GoForwardTool() mcp.Tool {
	return mcp.NewTool("go_forward",
		pageChangeHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Go forward one page in the session's history and return a state summary of the page reached. "+
			"Use go_back to undo, or navigate to load a specific URL. "+
			"With no next page it reports 'No forward page in history' and leaves the page as it is."+
			" "+openedTabDescription),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("waitUntil",
			mcp.Description("Wait condition: load (default), domcontentloaded, or networkidle"),
			mcp.Enum("load", "domcontentloaded", "networkidle"),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription),
		),
	)
}

// GoForwardHandler returns the handler function for go_forward.
func GoForwardHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "go_forward")

		// Apply timeout with navigation category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		// Parse and validate required sessionId parameter
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "go_forward")
			return requiredParamResult("sessionId"), nil
		}

		// Build Playwright options from optional parameters. A bad waitUntil
		// is rejected before the session is looked up.
		opts, err := buildGoForwardOptions(args)
		if err != nil {
			return errorResult(err), nil
		}

		// Retrieve browser session
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "go_forward", "sessionID", session.LogID(sessionID))
			return newNavigationSessionNotFoundError(sessionID), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "go_forward", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		rec := startAction(ctx, sess, page, "go_forward", "", args, timeoutConfig, responseConfig)

		if opts.Timeout == nil {
			opts.Timeout = PlaywrightTimeoutFromContext(ctx)
		}

		// Execute forward navigation
		resp, err := page.GoForward(opts)
		if err != nil {
			if ctxErr := HandleContextError(ctx, "go_forward"); ctxErr != nil {
				slog.Error("go_forward context error", "tool", "go_forward", "sessionID", session.LogID(sessionID), "error", ctxErr)
				return errorResult(ctxErr), nil
			}
			slog.Error("go_forward failed", "tool", "go_forward", "sessionID", session.LogID(sessionID), "error", err)
			return handleNavigationError(err, "forward"), nil
		}
		rec.navigated(resp)

		// Handle case where no forward page exists
		if resp == nil {
			slog.Debug("no forward page in history", "tool", "go_forward", "sessionID", session.LogID(sessionID))
			return rec.finish(ctx, "No forward page in history"), nil
		}

		slog.Debug("navigated forward", "tool", "go_forward", "sessionID", session.LogID(sessionID), "url", resp.URL())
		return rec.finish(ctx, fmt.Sprintf("Navigated forward to %s", resp.URL())), nil
	}
}

// ReloadTool returns the reload MCP tool definition.
// Reload refreshes the current page.
func ReloadTool() mcp.Tool {
	return mcp.NewTool("reload",
		pageChangeHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Reload the session's current page and return a state summary after it loads. "+
			"Use it to pick up content that changed on the server; use navigate to load a different URL. "+
			"Unsaved form input on the page is lost."+
			" "+openedTabDescription),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("waitUntil",
			mcp.Description("Wait condition: load (default), domcontentloaded, or networkidle"),
			mcp.Enum("load", "domcontentloaded", "networkidle"),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription),
		),
	)
}

// ReloadHandler returns the handler function for reload.
func ReloadHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "reload")

		// Apply timeout with navigation category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		// Parse and validate required sessionId parameter
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "reload")
			return requiredParamResult("sessionId"), nil
		}

		// Build Playwright options from optional parameters. A bad waitUntil
		// is rejected before the session is looked up.
		opts, err := buildReloadOptions(args)
		if err != nil {
			return errorResult(err), nil
		}

		// Retrieve browser session
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "reload", "sessionID", session.LogID(sessionID))
			return newNavigationSessionNotFoundError(sessionID), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "reload", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		rec := startAction(ctx, sess, page, "reload", "", args, timeoutConfig, responseConfig)

		if opts.Timeout == nil {
			opts.Timeout = PlaywrightTimeoutFromContext(ctx)
		}

		// Execute reload
		resp, err := page.Reload(opts)
		if err != nil {
			if ctxErr := HandleContextError(ctx, "reload"); ctxErr != nil {
				slog.Error("reload context error", "tool", "reload", "sessionID", session.LogID(sessionID), "error", ctxErr)
				return errorResult(ctxErr), nil
			}
			slog.Error("reload failed", "tool", "reload", "sessionID", session.LogID(sessionID), "error", err)
			return handleNavigationError(err, "reload"), nil
		}
		rec.navigated(resp)

		slog.Debug("page reloaded", "tool", "reload", "sessionID", session.LogID(sessionID), "url", page.URL())
		return rec.finish(ctx, fmt.Sprintf("Reloaded page: %s", page.URL())), nil
	}
}

// buildGotoOptions constructs Playwright PageGotoOptions from tool arguments.
func buildGotoOptions(args map[string]any) (playwright.PageGotoOptions, error) {
	opts := playwright.PageGotoOptions{}

	waitUntil, err := waitUntilArg(args)
	if err != nil {
		return opts, err
	}
	opts.WaitUntil = waitUntil

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts, nil
}

// buildGoBackOptions constructs Playwright PageGoBackOptions from tool arguments.
func buildGoBackOptions(args map[string]any) (playwright.PageGoBackOptions, error) {
	opts := playwright.PageGoBackOptions{}

	waitUntil, err := waitUntilArg(args)
	if err != nil {
		return opts, err
	}
	opts.WaitUntil = waitUntil

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts, nil
}

// buildGoForwardOptions constructs Playwright PageGoForwardOptions from tool arguments.
func buildGoForwardOptions(args map[string]any) (playwright.PageGoForwardOptions, error) {
	opts := playwright.PageGoForwardOptions{}

	waitUntil, err := waitUntilArg(args)
	if err != nil {
		return opts, err
	}
	opts.WaitUntil = waitUntil

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts, nil
}

// buildReloadOptions constructs Playwright PageReloadOptions from tool arguments.
func buildReloadOptions(args map[string]any) (playwright.PageReloadOptions, error) {
	opts := playwright.PageReloadOptions{}

	waitUntil, err := waitUntilArg(args)
	if err != nil {
		return opts, err
	}
	opts.WaitUntil = waitUntil

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts, nil
}

// waitUntilValues are the wait conditions the navigation tools accept.
const waitUntilValues = "load, domcontentloaded, networkidle"

// mapWaitUntil converts a wait condition to its Playwright WaitUntilState.
// An empty value is load; any other unknown value is an InvalidParamsError
// listing the accepted values.
func mapWaitUntil(waitUntil string) (*playwright.WaitUntilState, error) {
	switch waitUntil {
	case "", "load":
		return playwright.WaitUntilStateLoad, nil
	case "domcontentloaded":
		return playwright.WaitUntilStateDomcontentloaded, nil
	case "networkidle":
		return playwright.WaitUntilStateNetworkidle, nil
	default:
		return nil, errors.NewInvalidParamsError("waitUntil", fmt.Sprintf("invalid waitUntil %q: must be one of %s", waitUntil, waitUntilValues))
	}
}

// waitUntilArg reads the optional waitUntil argument. It returns nil when the
// argument is absent, null, or empty, and an InvalidParamsError for a value
// that is not one of the accepted wait conditions.
func waitUntilArg(args map[string]any) (*playwright.WaitUntilState, error) {
	raw, ok := args["waitUntil"]
	if !ok || raw == nil {
		return nil, nil
	}
	waitUntil, ok := raw.(string)
	if !ok {
		return nil, errors.NewInvalidParamsError("waitUntil", "waitUntil must be one of "+waitUntilValues)
	}
	if waitUntil == "" {
		return nil, nil
	}
	return mapWaitUntil(waitUntil)
}

// newNavigationSessionNotFoundError creates an error result for invalid session ID.
// Uses error code -32001 (Session Not Found).
func newNavigationSessionNotFoundError(sessionID string) *mcp.CallToolResult {
	return mcp.NewToolResultError(errors.FormatErrorForTool(errors.NewSessionNotFoundError(sessionID)))
}

// handleNavigationError classifies navigation errors and returns appropriate error results.
// Timeout errors get code -32003, other navigation failures get code -32004.
func handleNavigationError(err error, target string) *mcp.CallToolResult {
	if result, ok := downloadStartedResult(err, target); ok {
		return result
	}
	if isTimeoutError(err) {
		slog.Error("navigation timeout", "target", target, "error", err)
		return mcp.NewToolResultError(errors.FormatErrorForTool(
			errors.WrapTimeoutError(fmt.Sprintf("navigation to %s", target), 0, err)))
	}
	slog.Error("navigation failed", "target", target, "error", err)
	return mcp.NewToolResultError(errors.FormatErrorForTool(
		errors.WrapNavigationError(target, "", err)))
}

// downloadStartedMarker is in the error Playwright returns when a navigation
// starts a download instead of loading a page, as a PDF does in headless
// Chromium.
const downloadStartedMarker = "Download is starting"

// downloadStartedReason returns the reason given for a navigation that started
// a download. It names fetch, which reads such URLs, when fetch is enabled.
func downloadStartedReason() string {
	return "URL starts a download" + errors.ToolClause("fetch", "; use fetch to read it")
}

// downloadStartedResult returns the [-32004] error pointing to fetch when err
// is a navigation that started a download, and false otherwise.
func downloadStartedResult(err error, target string) (*mcp.CallToolResult, bool) {
	if !strings.Contains(err.Error(), downloadStartedMarker) {
		return nil, false
	}
	slog.Warn("navigation started a download", "target", target)
	return errorResult(errors.NewNavigationError(target, downloadStartedReason())), true
}

// isTimeoutError checks if the error is a timeout error based on error message.
func isTimeoutError(err error) bool {
	errMsg := strings.ToLower(err.Error())
	return strings.Contains(errMsg, "timeout") || strings.Contains(errMsg, "exceeded")
}
