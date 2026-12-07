package tools

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// openTabOperation names opening a tab in a timeout error.
const openTabOperation = "opening a new tab"

// TabNewResult is the result of tab_new.
type TabNewResult struct {
	// TabID identifies the new tab within its session.
	TabID string `json:"tabId"`
	// URL is the tab's URL: about:blank without a url argument, and otherwise
	// the URL loaded, after any redirects.
	URL string `json:"url"`
	// HTTPStatus is the response status of the document the tab shows, after
	// any script redirect; omitted without a url argument and when the
	// document had no response, as for about:blank or a data: URL.
	HTTPStatus *int `json:"httpStatus,omitempty"`
	// SuspectedBlock is a short reason when the loaded page looks like a bot
	// challenge or block page; omitted otherwise.
	SuspectedBlock string `json:"suspectedBlock,omitempty"`
	// Challenge classifies the suspected block, set exactly when
	// SuspectedBlock is.
	Challenge *challenge `json:"challenge,omitempty"`
}

// TabNewTool returns the tab_new MCP tool definition.
func TabNewTool() mcp.Tool {
	return mcp.NewTool("tab_new",
		pageChangeHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Open a new tab in an existing browser session, sharing its cookies and storage, optionally load a URL in it, and return the new tab's tabId and url, plus, when a url was loaded, the httpStatus of the document the tab shows and, when the page looks like a bot challenge or block page, a suspectedBlock reason and a challenge object ("+challengeDescription+"). "+
			"The new tab does not become the active tab: the session's other tools keep acting on the tab they acted on before"+
			errors.ToolClause("tab_switch", " until tab_switch makes the new tab active")+". "+
			fmt.Sprintf("Before any tab opens, an unknown sessionId returns [-32001], a url the server refuses or a bad waitUntil returns [-32602], and a session already holding %d tabs, the most it may, returns [-32603]. ", session.MaxTabs)+
			"After the tab opens, a url that fails to load, starts a download, or shows a PDF in the browser's viewer returns [-32004]"+errors.ToolClause("fetch", ", pointing to fetch for a download or a PDF")+", and running out of time returns [-32003], each closing the new tab."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID to open the tab in"),
		),
		mcp.WithString("url",
			mcp.Description("URL to load in the new tab, waiting for the waitUntil condition; omit to open a blank tab. Accepts an "+browserURLParamDescription),
		),
		mcp.WithString("waitUntil",
			mcp.Description("Wait condition: load (default), domcontentloaded, or networkidle"),
			mcp.Enum("load", "domcontentloaded", "networkidle"),
		),
	)
}

// TabNewHandler returns the handler function for tab_new. policy decides
// which URLs it may load; nil applies the scheme rules only.
func TabNewHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, policy *URLPolicy) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "tab_new")

		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "tab_new")
			return requiredParamResult("sessionId"), nil
		}

		url := ""
		if raw, ok := args["url"]; ok && raw != nil {
			if url, ok = raw.(string); !ok {
				return paramErrorResult("url", "url must be a string"), nil
			}
		}
		if url != "" {
			if _, err := policy.checkURL(ctx, url, useBrowser); err != nil {
				slog.Debug("url refused", "tool", "tab_new", "sessionID", session.LogID(sessionID), "error", err)
				return errorResult(err), nil
			}
		}
		// A bad waitUntil is rejected before the session is looked up, as
		// navigate rejects it.
		waitUntil, err := waitUntilArg(args)
		if err != nil {
			return errorResult(err), nil
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "tab_new", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		tabID, page, err := sess.NewTab(ctx)
		if err != nil {
			return newTabErrorResult(ctx, sessionID, err), nil
		}

		result := TabNewResult{TabID: tabID}
		if url != "" {
			resp, failed := loadNewTab(ctx, sess, tabID, page, url, waitUntil)
			if failed != nil {
				return failed, nil
			}
			// An error page is returned with its status, not refused, as
			// navigate returns it. The block check is bounded like the PDF
			// check, so a page busy running script leaves it out.
			result.HTTPStatus = shownStatus(sess, page, resp)
			checkCtx, cancelCheck := context.WithTimeout(ctx, documentCheckTimeout)
			block := checkShownPage(checkCtx, sess, page, result.HTTPStatus)
			result.SuspectedBlock, result.Challenge = block.reason, block.challenge
			cancelCheck()
		}
		result.URL = page.URL()

		data, err := json.Marshal(result)
		if err != nil {
			slog.Error("failed to serialize result", "tool", "tab_new", "sessionID", session.LogID(sessionID), "error", err)
			return internalErrorResult("failed to serialize tab_new result: %v", err), nil
		}
		slog.Info("tab opened", "tool", "tab_new", "sessionID", session.LogID(sessionID), "tabID", tabID)
		return mcp.NewToolResultStructured(result, fmt.Sprintf("Opened tab %s\n%s", tabID, data)), nil
	}
}

// newTabErrorResult renders a failure of sess.NewTab: the tab limit, the
// call's deadline, or the browser refusing to open the page.
func newTabErrorResult(ctx context.Context, sessionID string, err error) *mcp.CallToolResult {
	if stderrors.Is(err, session.ErrTabLimit) {
		slog.Warn("tab limit reached", "tool", "tab_new", "sessionID", session.LogID(sessionID))
		return internalErrorResult("Tab limit reached: %v.%s", err,
			errors.ToolClause("session_create", " Open the page in a new session with session_create instead."))
	}
	if ctxErr := HandleContextError(ctx, openTabOperation); ctxErr != nil {
		slog.Error("opening tab timed out", "tool", "tab_new", "sessionID", session.LogID(sessionID), "error", err)
		return errorResult(ctxErr)
	}
	slog.Error("failed to open tab", "tool", "tab_new", "sessionID", session.LogID(sessionID), "error", err)
	return internalErrorResult("%v", err)
}

// loadNewTab loads url in the new tab page, waiting for waitUntil (nil for
// load), and returns the navigation's response and a nil result when it
// loads. When it fails, the tab leaves the session and is closed in the
// background, since the browser may not be answering, and the error result is
// returned: [-32004] for a navigation the session's egress proxy refused, that
// failed, or that shows a PDF in the browser's viewer, [-32003] for one that
// ran out of time.
func loadNewTab(ctx context.Context, sess *session.BrowserSession, tabID string, page playwright.Page, url string, waitUntil *playwright.WaitUntilState) (playwright.Response, *mcp.CallToolResult) {
	sess.TakeRefusedNavigation(page)
	resp, err := page.Goto(url, playwright.PageGotoOptions{Timeout: PlaywrightTimeoutFromContext(ctx), WaitUntil: waitUntil})
	if err == nil {
		// A PDF the browser shows in its viewer, rather than downloading, has
		// no text to read, so it is pointed to fetch like a download. A check
		// that does not answer in time leaves the tab open.
		checkCtx, cancelCheck := context.WithTimeout(ctx, documentCheckTimeout)
		result, nonHTML := nonHTMLDocumentResult(checkCtx, page, false)
		cancelCheck()
		if !nonHTML {
			return resp, nil
		}
		discardNewTab(sess, tabID, page)
		return nil, result
	}

	var result *mcp.CallToolResult
	if refused, ok := navigationRefusedResult(sess, page, url); ok {
		result = refused
	} else if ctxErr := HandleContextError(ctx, fmt.Sprintf("navigation to %s", url)); ctxErr != nil {
		slog.Error("navigation context error", "tool", "tab_new", "sessionID", session.LogID(sess.ID), "url", url, "error", ctxErr)
		result = errorResult(ctxErr)
	} else {
		slog.Error("navigation failed", "tool", "tab_new", "sessionID", session.LogID(sess.ID), "url", url, "error", err)
		result = handleNavigationError(err, url)
	}
	discardNewTab(sess, tabID, page)
	return nil, result
}

// discardNewTab removes the tab whose load failed from the session and closes
// it in the background, since the browser may not be answering. RemoveTab,
// unlike RemovePage, moves the active tab off this one, which it became if the
// active tab closed while it loaded.
func discardNewTab(sess *session.BrowserSession, tabID string, page playwright.Page) {
	sess.RemoveTab(tabID)
	go func() {
		if _, err := safeCall("tab_new", func() (any, error) { return nil, page.Close() }); err != nil {
			slog.Debug("failed to close tab after its load failed", "tool", "tab_new", "sessionID", session.LogID(sess.ID), "tabID", tabID, "error", err)
		}
	}()
}

// tabTitleWait caps how long tab_list and tab_switch wait for a tab's title;
// tab_list reads its tabs' titles at once. A page busy running script answers
// late, and its title is then left out rather than holding up the call. Both
// tools' descriptions derive their wait from this value; the README and the
// design doc state it too.
const tabTitleWait = 2 * time.Second

// TabListResult is the result of tab_list, shaped like session_list's
// {"sessions": [...]}.
type TabListResult struct {
	// Tabs lists the session's open tabs, oldest first; empty, not null, when
	// it has none.
	Tabs []session.TabInfo `json:"tabs"`
}

// TabListTool returns the tab_list MCP tool definition.
func TabListTool() mcp.Tool {
	return mcp.NewTool("tab_list",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription(`List the tabs open in a browser session, oldest first, as {"tabs": [...]}: each tab's tabId, url, title, and isActive, which is true for the one tab the session's other tools act on. `+
			fmt.Sprintf("A title the page does not give within %d seconds, or before the call's timeout, is left empty. ", int(tabTitleWait.Seconds()))+
			"Listing does not change the tabs or the active tab. An unknown sessionId returns [-32001]."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID whose tabs to list"),
		),
	)
}

// TabListHandler returns the handler function for tab_list.
func TabListHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "tab_list")

		ctx, cancel := ApplyTimeout(ctx, req.GetArguments(), TimeoutDefault, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "tab_list")
			return requiredParamResult("sessionId"), nil
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "tab_list", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		tabs := sess.ListPages(ctx, tabTitleWait)
		if tabs == nil {
			tabs = []session.TabInfo{}
		}
		result := TabListResult{Tabs: tabs}
		data, err := json.Marshal(result)
		if err != nil {
			slog.Error("failed to serialize result", "tool", "tab_list", "sessionID", session.LogID(sessionID), "error", err)
			return internalErrorResult("failed to serialize tab_list result: %v", err), nil
		}
		slog.Debug("tabs listed", "tool", "tab_list", "sessionID", session.LogID(sessionID), "count", len(tabs))
		return mcp.NewToolResultStructured(result, string(data)), nil
	}
}

// switchTabOperation names bringing a tab to the front in a timeout error.
const switchTabOperation = "switching tabs"

// TabSwitchResult is the result of tab_switch.
type TabSwitchResult struct {
	// TabID identifies the tab that is now the session's active tab.
	TabID string `json:"tabId"`
	// URL is the tab's URL.
	URL string `json:"url"`
	// Title is the tab's title, omitted when the page does not give it in
	// time or has none.
	Title string `json:"title,omitempty"`
}

// TabSwitchTool returns the tab_switch MCP tool definition.
func TabSwitchTool() mcp.Tool {
	return mcp.NewTool("tab_switch",
		tabSwitchHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Make a tab the active tab of a browser session, the tab the session's other tools act on, bring it to the front, and return its tabId, url, and title, "+
			fmt.Sprintf("the title omitted when the page does not give it within %d seconds, or before the call's timeout. ", int(tabTitleWait.Seconds()))+
			"Element refs belong to the tab they came from, so take a new snapshot"+errors.ToolClause("get_accessibility_tree", " with get_accessibility_tree")+" before acting by ref on the tab now active. "+
			"Switching to the tab that is already active succeeds and changes nothing. "+
			"An unknown sessionId returns [-32001]; a tabId the session does not have open returns [-32602]; running out of time returns [-32003] and any other browser failure [-32603], each leaving the active tab unchanged."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID whose active tab to change"),
		),
		mcp.WithString("tabId",
			mcp.Required(),
			mcp.Description("ID of the tab to switch to"+wrapClause(", as ", toolList("or", "tab_new", "tab_list"), " returns it")),
		),
	)
}

// TabSwitchHandler returns the handler function for tab_switch.
func TabSwitchHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "tab_switch")

		ctx, cancel := ApplyTimeout(ctx, req.GetArguments(), TimeoutDefault, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "tab_switch")
			return requiredParamResult("sessionId"), nil
		}
		tabID := req.GetString("tabId", "")
		if tabID == "" {
			slog.Error("missing required tabId", "tool", "tab_switch", "sessionID", session.LogID(sessionID))
			return requiredParamResult("tabId"), nil
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "tab_switch", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		page, ok := sess.GetPage(tabID)
		if !ok {
			return tabNotFoundResult("tab_switch", sessionID, tabID), nil
		}

		// Making the tab active is the last step: the tab is brought to the
		// front and its URL and title read first, so any failure leaves the
		// session acting on the tab it acted on before. BringToFront takes no
		// timeout, so the call's deadline bounds it.
		if _, err := callWithContext(ctx, func() (any, error) { return nil, page.BringToFront() }); err != nil {
			if _, open := sess.GetPage(tabID); !open {
				return tabNotFoundResult("tab_switch", sessionID, tabID), nil
			}
			if ctxErr := HandleContextError(ctx, switchTabOperation); ctxErr != nil {
				slog.Error("bringing tab to front timed out", "tool", "tab_switch", "sessionID", session.LogID(sessionID), "tabID", tabID, "error", err)
				return errorResult(ctxErr), nil
			}
			slog.Error("failed to bring tab to front", "tool", "tab_switch", "sessionID", session.LogID(sessionID), "tabID", tabID, "error", err)
			return internalErrorResult("failed to bring tab %s to the front: %v", tabID, err), nil
		}
		url, title, ok := sess.TabPageInfo(ctx, tabID, tabTitleWait)
		if !ok {
			return tabNotFoundResult("tab_switch", sessionID, tabID), nil
		}
		if !sess.SetActiveTab(tabID) {
			return tabNotFoundResult("tab_switch", sessionID, tabID), nil
		}

		result := TabSwitchResult{TabID: tabID, URL: url, Title: title}
		data, err := json.Marshal(result)
		if err != nil {
			slog.Error("failed to serialize result", "tool", "tab_switch", "sessionID", session.LogID(sessionID), "error", err)
			return internalErrorResult("failed to serialize tab_switch result: %v", err), nil
		}
		slog.Info("tab switched", "tool", "tab_switch", "sessionID", session.LogID(sessionID), "tabID", tabID)
		return mcp.NewToolResultStructured(result, fmt.Sprintf("Switched to tab %s\n%s", tabID, data)), nil
	}
}

// closeTabOperation names closing a tab in a timeout error.
const closeTabOperation = "closing a tab"

// TabCloseResult is the result of tab_close.
type TabCloseResult struct {
	// ClosedTabID identifies the tab that was closed.
	ClosedTabID string `json:"closedTabId"`
	// NewActiveTabID is the session's active tab after the close, set only
	// when the closed tab was the active one.
	NewActiveTabID string `json:"newActiveTabId,omitempty"`
	// RemainingTabs is the number of tabs still open in the session.
	RemainingTabs int `json:"remainingTabs"`
}

// TabCloseTool returns the tab_close MCP tool definition.
func TabCloseTool() mcp.Tool {
	return mcp.NewTool("tab_close",
		tabCloseHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Close a tab in a browser session and return its closedTabId and remainingTabs, the number of tabs still open; a session keeps at least one tab, so closing its last open tab returns [-32602] and closes nothing. "+
			"Closing the active tab makes another tab active, the tab that opened it if still open and otherwise the most recently opened one, brings it to the front, and returns it as newActiveTabId; closing any other tab leaves the active tab unchanged. "+
			"Element refs belong to the tab they came from, so take a new snapshot"+errors.ToolClause("get_accessibility_tree", " with get_accessibility_tree")+" before acting by ref on the new active tab. "+
			"An unknown sessionId returns [-32001]; a tabId the session does not have open returns [-32602]; running out of time returns [-32003], though the tab may still close; any other browser failure returns [-32603] and leaves the tab open."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID whose tab to close"),
		),
		mcp.WithString("tabId",
			mcp.Required(),
			mcp.Description("ID of the tab to close"+wrapClause(", as ", toolList("or", "tab_new", "tab_list"), " returns it")),
		),
	)
}

// TabCloseHandler returns the handler function for tab_close.
func TabCloseHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "tab_close")

		ctx, cancel := ApplyTimeout(ctx, req.GetArguments(), TimeoutDefault, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "tab_close")
			return requiredParamResult("sessionId"), nil
		}
		tabID := req.GetString("tabId", "")
		if tabID == "" {
			slog.Error("missing required tabId", "tool", "tab_close", "sessionID", session.LogID(sessionID))
			return requiredParamResult("tabId"), nil
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "tab_close", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		activeTabID, remaining, err := sess.CloseTab(ctx, tabID)
		if err != nil {
			return closeTabErrorResult(ctx, sessionID, tabID, err), nil
		}
		if activeTabID != "" {
			bringActiveTabToFront(ctx, sess, activeTabID)
		}

		result := TabCloseResult{ClosedTabID: tabID, NewActiveTabID: activeTabID, RemainingTabs: remaining}
		data, err := json.Marshal(result)
		if err != nil {
			slog.Error("failed to serialize result", "tool", "tab_close", "sessionID", session.LogID(sessionID), "error", err)
			return internalErrorResult("failed to serialize tab_close result: %v", err), nil
		}
		slog.Info("tab closed", "tool", "tab_close", "sessionID", session.LogID(sessionID), "tabID", tabID, "activeTabID", activeTabID, "remainingTabs", remaining)
		return mcp.NewToolResultStructured(result, fmt.Sprintf("Closed tab %s\n%s", tabID, data)), nil
	}
}

// closeTabErrorResult renders a failure of sess.CloseTab: an unknown tab, the
// session's last tab, the call's deadline, or the browser failing to close
// the page.
func closeTabErrorResult(ctx context.Context, sessionID, tabID string, err error) *mcp.CallToolResult {
	switch {
	case stderrors.Is(err, session.ErrTabNotOpen):
		return tabNotFoundResult("tab_close", sessionID, tabID)
	case stderrors.Is(err, session.ErrLastTab):
		slog.Debug("refused to close the last tab", "tool", "tab_close", "sessionID", session.LogID(sessionID), "tabID", tabID)
		return paramErrorResult("tabId", fmt.Sprintf("tab %q is the session's last open tab, and a session keeps at least one", tabID)+
			errors.ToolClause("session_close", "; close the session with session_close instead"))
	}
	if ctxErr := HandleContextError(ctx, closeTabOperation); ctxErr != nil {
		slog.Error("closing tab timed out", "tool", "tab_close", "sessionID", session.LogID(sessionID), "tabID", tabID, "error", err)
		return errorResult(ctxErr)
	}
	slog.Error("failed to close tab", "tool", "tab_close", "sessionID", session.LogID(sessionID), "tabID", tabID, "error", err)
	return internalErrorResult("failed to close tab %s: %v", tabID, err)
}

// bringActiveTabToFront brings the tab that became active when tab_close
// closed the active tab to the front. The tab is already active and the close
// done, so a failure is logged rather than failing the call. BringToFront
// takes no timeout, so the call's deadline bounds it.
func bringActiveTabToFront(ctx context.Context, sess *session.BrowserSession, tabID string) {
	page, ok := sess.GetPage(tabID)
	if !ok {
		return
	}
	if _, err := callWithContext(ctx, func() (any, error) { return nil, page.BringToFront() }); err != nil {
		slog.Warn("failed to bring the new active tab to the front", "tool", "tab_close", "sessionID", session.LogID(sess.ID), "tabID", tabID, "error", err)
	}
}

// tabNotFoundResult is tool's [-32602] error for a tabId the session does not
// have open.
func tabNotFoundResult(tool, sessionID, tabID string) *mcp.CallToolResult {
	slog.Debug("tab not found", "tool", tool, "sessionID", session.LogID(sessionID), "tabID", tabID)
	return paramErrorResult("tabId", fmt.Sprintf("tab %q is not open in this session", tabID)+
		errors.ToolClause("tab_list", "; list the session's open tabs with tab_list"))
}
