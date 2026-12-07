package tools

import (
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// AllToolNames contains the names of all available MCP tools.
// This is used for configuration validation and tool filtering, and must list
// exactly the tools Registry returns.
var AllToolNames = []string{
	// Session management
	"session_create",
	"session_close",
	"session_save_profile",
	"session_delete_profile",
	"session_list",
	"session_list_profiles",

	// Navigation
	"navigate",
	"go_back",
	"go_forward",
	"reload",

	// Tabs
	"tab_new",
	"tab_list",
	"tab_switch",
	"tab_close",

	// Interaction
	"click",
	"type",
	"fill",
	"select_option",
	"hover",
	"press_key",
	"wait_for",
	"scroll",
	"mouse_click",
	"mouse_move",
	"mouse_drag",

	// Inspection
	"get_console_logs",
	"get_network_logs",
	"screenshot",
	"extract_text",
	"get_html",
	"evaluate",
	"query_selector",
	"get_accessibility_tree",
	"navigate_and_extract_text",
	"get_links",
	"fetch",
}

// Registry returns every MCP tool the server offers, each paired with its
// handler. The server registers tools from this list, so it is the one place a
// new tool is added. session_list and session_list_profiles are in it, but the
// server serves them only with auth enabled. profiles locates saved sign-ins;
// nil disables them. headless is the server's browser.headless setting, which
// session_create's headless argument must match. urlPolicy decides which URLs
// and addresses the tools that load a URL may reach; nil applies the scheme
// rules only and allows private network addresses. fetchOptions configures
// fetch's user agent and its fetch slots; nil sets no limit on them.
// callLimits bounds the tool calls in flight; nil sets no limit. engines are
// the browser types session_create, navigate_and_extract_text, and fetch's PDF
// session may use, and the default one; nil allows all three, with Chromium
// the default.
//
// Every tool whose openWorld hint is true, because its result can carry page
// content, has pageContentNotice appended to its description.
//
// withRecovery wraps every handler outermost: a panic anywhere in the call
// returns the fixed panicResultText error, never the panic value. Inside it,
// withTimeoutCheck rejects a timeout outside 1 to MaxTimeoutMs before the
// handler runs, so a rejected call takes no call slot. Inside that, one call
// limiter shared by every handler holds a call slot until the handler returns
// and refuses a call over callLimits at once.
func Registry(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig, profiles *ProfileConfig, headless bool, urlPolicy *URLPolicy, fetchOptions *FetchOptions, callLimits *CallLimits, engines *BrowserTypes) []server.ServerTool {
	tools := []server.ServerTool{
		// Session management
		{Tool: SessionCreateTool(), Handler: SessionCreateHandler(mgr, timeoutConfig, profiles, headless, engines)},
		{Tool: SessionCloseTool(), Handler: SessionCloseHandler(mgr, timeoutConfig)},
		{Tool: SessionSaveProfileTool(), Handler: SessionSaveProfileHandler(mgr, timeoutConfig, profiles)},
		{Tool: SessionDeleteProfileTool(), Handler: SessionDeleteProfileHandler(timeoutConfig, profiles)},
		{Tool: SessionListTool(), Handler: SessionListHandler(mgr, timeoutConfig)},
		{Tool: SessionListProfilesTool(), Handler: SessionListProfilesHandler(timeoutConfig, profiles)},

		// Inspection
		{Tool: GetConsoleLogsTool(), Handler: GetConsoleLogsHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: GetNetworkLogsTool(), Handler: GetNetworkLogsHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: ScreenshotTool(), Handler: ScreenshotHandler(mgr, timeoutConfig)},
		{Tool: ExtractTextTool(), Handler: ExtractTextHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: GetHTMLTool(), Handler: GetHTMLHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: EvaluateTool(), Handler: EvaluateHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: QuerySelectorTool(), Handler: QuerySelectorHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: GetAccessibilityTreeTool(), Handler: GetAccessibilityTreeHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: NavigateAndExtractTextTool(), Handler: NavigateAndExtractTextHandler(mgr, timeoutConfig, responseConfig, urlPolicy, engines)},
		{Tool: GetLinksTool(), Handler: GetLinksHandler(mgr, timeoutConfig, responseConfig, urlPolicy)},
		{Tool: FetchTool(), Handler: FetchHandler(mgr, timeoutConfig, responseConfig, urlPolicy, fetchOptions, engines)},

		// Navigation
		{Tool: NavigateTool(), Handler: NavigateHandler(mgr, timeoutConfig, responseConfig, urlPolicy)},
		{Tool: GoBackTool(), Handler: GoBackHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: GoForwardTool(), Handler: GoForwardHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: ReloadTool(), Handler: ReloadHandler(mgr, timeoutConfig, responseConfig)},

		// Tabs
		{Tool: TabNewTool(), Handler: TabNewHandler(mgr, timeoutConfig, urlPolicy)},
		{Tool: TabListTool(), Handler: TabListHandler(mgr, timeoutConfig)},
		{Tool: TabSwitchTool(), Handler: TabSwitchHandler(mgr, timeoutConfig)},
		{Tool: TabCloseTool(), Handler: TabCloseHandler(mgr, timeoutConfig)},

		// Interaction
		{Tool: ClickTool(), Handler: ClickHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: TypeTool(), Handler: TypeHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: FillTool(), Handler: FillHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: SelectOptionTool(), Handler: SelectOptionHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: HoverTool(), Handler: HoverHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: PressKeyTool(), Handler: PressKeyHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: WaitForTool(), Handler: WaitForHandler(mgr, timeoutConfig)},
		{Tool: ScrollTool(), Handler: ScrollHandler(mgr, timeoutConfig)},
		{Tool: MouseClickTool(), Handler: MouseClickHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: MouseMoveTool(), Handler: MouseMoveHandler(mgr, timeoutConfig, responseConfig)},
		{Tool: MouseDragTool(), Handler: MouseDragHandler(mgr, timeoutConfig, responseConfig)},
	}
	calls := newCallLimiter(callLimits)
	for i := range tools {
		if hint := tools[i].Tool.Annotations.OpenWorldHint; hint != nil && *hint {
			tools[i].Tool.Description += " " + pageContentNotice
		}
		tools[i].Handler = wrapHandler(tools[i].Tool.Name, tools[i].Handler, withTimeoutCheck, calls.wrap)
	}
	return tools
}
