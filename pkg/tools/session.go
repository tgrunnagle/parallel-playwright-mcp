// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"math"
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

// Bounds, inclusive, on each viewport dimension session_create accepts. The
// size goes straight to the browser, and an oversized one can stall the engine
// for every session.
const (
	minViewportSize = 100
	maxViewportSize = 4096
)

// SessionCreateTool returns the session_create MCP tool definition.
func SessionCreateTool() mcp.Tool {
	return mcp.NewTool("session_create",
		sessionCreateHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Create an isolated browser session, with its own cookies and storage, and return 'Created session: <id>'. "+
			"Pass the ID as sessionId to the other tools"+errors.ToolClause("session_close", " and close the session with session_close when done")+"; a session unused for the server's idle timeout (15 minutes by default) is closed, a session ends if its browser engine crashes and is restarted, and either way its ID then returns a session-not-found error. "+
			"The server holds a limited number of sessions across all clients, and, when it requires sign-in tokens, per caller; over a limit this returns [-32603] naming the limit, as does a creation that fails otherwise, such as when the browser engine is lost, an invalid option returns [-32602], and a creation that times out or finds the browser engine unresponsive returns [-32003]."+
			errors.ToolClause("navigate_and_extract_text", " For a one-off read of a single URL, navigate_and_extract_text needs no session.")),
		mcp.WithString("browserType",
			mcp.Description("Browser engine to use (chromium, firefox, or webkit)"),
			mcp.Enum("chromium", "firefox", "webkit"),
		),
		mcp.WithBoolean("headless",
			mcp.Description("Leave unset: the server's browser.headless setting decides headless mode for every session, and a value that differs from it is rejected"),
		),
		mcp.WithObject("viewport",
			mcp.Description(fmt.Sprintf("Viewport size in pixels, width and height each a whole number from %d to %d (default: %dx%d)", minViewportSize, maxViewportSize, defaultViewportWidth, defaultViewportHeight)),
			mcp.Properties(map[string]any{
				"width": map[string]any{
					"type":        "integer",
					"description": fmt.Sprintf("Viewport width in pixels, %d to %d", minViewportSize, maxViewportSize),
					"minimum":     minViewportSize,
					"maximum":     maxViewportSize,
				},
				"height": map[string]any{
					"type":        "integer",
					"description": fmt.Sprintf("Viewport height in pixels, %d to %d", minViewportSize, maxViewportSize),
					"minimum":     minViewportSize,
					"maximum":     maxViewportSize,
				},
			}),
		),
		mcp.WithString("userAgent",
			mcp.Description("User-Agent header and navigator.userAgent for this session. Some sites, SEC EDGAR among them, require it to name the requester with contact details. Default: a user agent matching the bundled browser and naming the server's platform. "+
				"In Chromium, Client Hints (the Sec-CH-UA headers and navigator.userAgentData) keep the browser's own brands and version and name the platform this user agent names, Windows when it names none, "+
				"so a user agent naming another browser version, or no platform, disagrees with them"),
		),
		mcp.WithObject("extraHeaders",
			mcp.Description("Extra HTTP headers, as header name to string value, sent with every request the session makes. "+
				"They go to every origin a page loads from, third-party hosts included, and follow redirects to other hosts, so never put credentials or tokens here. "+
				"Headers that route or frame a request are refused with [-32602]: "+refusedHeaderList+". "+
				"So is a name that is not a valid HTTP header name, or a value with a control character such as a line break"),
			mcp.AdditionalProperties(map[string]any{"type": "string"}),
		),
		mcp.WithString("locale",
			mcp.Description("Browser locale, such as en-US; sets navigator.language and the Accept-Language header. Default: the server's browser.locale setting, or the host's locale when that is empty"),
		),
		mcp.WithString("timezoneId",
			mcp.Description("IANA time zone for the page, such as America/New_York. Default: the server's browser.timezoneId setting, or the host's time zone when that is empty; a server default the browser rejects returns [-32602] on this parameter, and passing a valid timezoneId avoids it"),
		),
		mcp.WithString("profile",
			mcp.Description("Saved sign-in to start from: loads the cookies and storage"+errors.ToolClause("session_save_profile", " session_save_profile")+" saved under this name. "+
				"A name with no saved profile yet starts a clean session, so the first sign-in can create it. "+
				"Names use 1 to 64 characters from a-z, 0-9, _ and -. When the server requires sign-in tokens, each caller has its own profiles; otherwise profiles are shared by every connection to this server. Profiles work only when the server sets session.profileDir"),
		),
		mcp.WithArray("blockResources",
			mcp.Description("Resource types whose requests the session aborts, to load ad-heavy pages faster: any of image, media, font, stylesheet. "+
				"Page text still loads. Blocked requests "+errors.ToolClause("get_network_logs", "appear in get_network_logs with blocked: true and ")+"are left out of a summary's failedRequests. "+
				"Blocking routes every request, which turns off the browser's HTTP cache for the session, so scripts and pages that are not blocked are fetched again on every load. Default: block nothing"),
			mcp.WithStringEnumItems(session.BlockableResourceTypes),
		),
	)
}

// SessionCreateHandler returns the handler function for session_create.
// profiles locates saved sign-ins; nil disables them. headless is the server's
// browser.headless setting: a headless argument that differs from it is
// rejected, since the browser is launched once for every session. engines are
// the browser types a call may ask for and the one it gets without asking;
// nil allows all three, with Chromium the default.
func SessionCreateHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, profiles *ProfileConfig, headless bool, engines *BrowserTypes) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_create")

		// Apply timeout with default category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Parse arguments with defaults. An engine the server has not
		// enabled is refused before the manager is called.
		browserType, bad := engines.resolve(req.GetString("browserType", ""))
		if bad != nil {
			slog.Debug("browser type refused", "tool", "session_create", "browserType", req.GetString("browserType", ""))
			return bad, nil
		}
		opts := session.SessionOptions{
			BrowserType: browserType,
			Headless:    headless,
			Viewport:    &browser.Viewport{Width: defaultViewportWidth, Height: defaultViewportHeight},
		}

		if bad := checkHeadless(args, headless); bad != nil {
			return bad, nil
		}

		// Parse viewport if provided
		if vpArg, ok := args["viewport"]; ok && vpArg != nil {
			vpMap, ok := vpArg.(map[string]any)
			if !ok {
				return errorResult(viewportError()), nil
			}
			viewport, err := parseViewport(vpMap)
			if err != nil {
				return errorResult(err), nil
			}
			opts.Viewport = viewport
		}

		if bad := parseContextOptions(ctx, args, &opts, profiles); bad != nil {
			return bad, nil
		}

		slog.Debug("creating session", "tool", "session_create", "browserType", opts.BrowserType)

		// Create the browser session
		sess, err := mgr.CreateSession(ctx, opts)
		if err != nil {
			if result, ok := sessionLimitResult(err); ok {
				slog.Warn("session limit reached", "tool", "session_create", "error", err)
				return result, nil
			}
			if result, ok := engineErrorResult(err); ok {
				slog.Debug("browser engine refused session creation", "tool", "session_create", "error", err)
				return result, nil
			}
			if result, ok := engines.disabledErrorResult(err, opts.BrowserType); ok {
				slog.Debug("browser pool refused a disabled browser type", "tool", "session_create", "browserType", opts.BrowserType)
				return result, nil
			}
			if stderrors.Is(err, browser.ErrStorageState) {
				profile, _ := optionalString(args, "profile")
				slog.Error("failed to load profile", "tool", "session_create", "profile", profile, "error", err)
				return profileErrorResult("Failed to load profile %s: the saved profile could not be read; save it again%s",
					profile, errors.ToolClause("session_delete_profile", " or delete it with session_delete_profile")), nil
			}
			if result, ok := sessionCreateTimeoutResult(err); ok {
				slog.Debug("session creation timed out", "tool", "session_create", "error", err)
				return result, nil
			}
			if isInvalidTimezoneError(err) {
				if opts.TimezoneID != "" {
					return paramErrorResult("timezoneId", fmt.Sprintf("Invalid timezoneId %q: %v", opts.TimezoneID, err)), nil
				}
				// With no timezoneId, the zone is the server's
				// browser.timezoneId, which passed only a form check.
				slog.Error("the browser refused the server's default time zone; set browser.timezoneId to a zone it knows", "tool", "session_create", "error", err)
				return paramErrorResult("timezoneId", fmt.Sprintf("The server's default time zone (browser.timezoneId) is not one the browser accepts (%v); pass a timezoneId such as America/New_York", err)), nil
			}
			slog.Error("failed to create session", "tool", "session_create", "error", err)
			return internalErrorResult("Failed to create session: %v", err), nil
		}

		slog.Info("session created via tool", "tool", "session_create", "sessionID", session.LogID(sess.ID))
		return mcp.NewToolResultText(fmt.Sprintf("Created session: %s", sess.ID)), nil
	}
}

// SessionCloseTool returns the session_close MCP tool definition.
func SessionCloseTool() mcp.Tool {
	return mcp.NewTool("session_close",
		sessionCloseHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Close a browser session and release its browser context, pages, and logs. "+
			"The session ID stops working afterwards, and closing it again, or closing an unknown ID, returns [-32001]; when the browser is slow to clean up, the result says so, but the session is already closed. "+
			"Use it when done with a session"+
			errors.ToolClause("navigate_and_extract_text", "; navigate_and_extract_text closes its temporary session itself")+"."),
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

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "session_close")
			return requiredParamResult("sessionId"), nil
		}

		slog.Debug("closing session via tool", "tool", "session_close", "sessionID", session.LogID(sessionID))

		// With auth on, another principal's session is not found, and gets
		// the same error as an unknown handle. Any other error comes after the
		// session was removed, so the close succeeded as far as the caller is
		// concerned and only the browser cleanup is reported.
		err := mgr.CloseSession(ctx, sessionID)
		switch {
		case err == nil:
		case stderrors.Is(err, session.ErrSessionNotFound):
			slog.Debug("cannot close session: not found", "tool", "session_close", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		case stderrors.Is(err, session.ErrCloseTimeout):
			slog.Warn("session closed; browser cleanup is still running", "tool", "session_close", "sessionID", session.LogID(sessionID), "error", err)
			return mcp.NewToolResultText(fmt.Sprintf("Session %s closed; browser cleanup is still finishing in the background", sessionID)), nil
		default:
			slog.Warn("session closed; browser cleanup failed", "tool", "session_close", "sessionID", session.LogID(sessionID), "error", err)
			return mcp.NewToolResultText(fmt.Sprintf("Session %s closed; browser cleanup reported an error: %v", sessionID, err)), nil
		}

		slog.Info("session closed via tool", "tool", "session_close", "sessionID", session.LogID(sessionID))
		return mcp.NewToolResultText(fmt.Sprintf("Closed session: %s", sessionID)), nil
	}
}

// unlistedSessionsDescription is session_list's third sentence, naming the
// tools whose temporary sessions it never lists when they are enabled.
func unlistedSessionsDescription() string {
	if temporary := toolList("and", "navigate_and_extract_text", "fetch"); temporary != "" {
		return "Sessions other callers own, and the temporary sessions " + temporary + " open, are never listed."
	}
	return "Sessions other callers own are never listed."
}

// SessionListTool returns the session_list MCP tool definition. The server
// registers it only with auth enabled, since only then has a session an owner
// to scope the list to.
func SessionListTool() mcp.Tool {
	return mcp.NewTool("session_list",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("List the browser sessions your credentials own, oldest first, as JSON: each session's sessionId, browserType, the active tab's url and title, createdAt, and lastAccess. "+
			"Use it to recover a session ID or to find a session to close"+errors.ToolClause("session_close", " with session_close")+". "+
			unlistedSessionsDescription()+" Listing does not keep a session from idling out."),
	)
}

// SessionListHandler returns the handler function for session_list.
func SessionListHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_list")

		ctx, cancel := ApplyTimeout(ctx, req.GetArguments(), TimeoutDefault, timeoutConfig)
		defer cancel()

		sessions := mgr.ListSessions(ctx)
		slog.Debug("sessions listed", "tool", "session_list", "count", len(sessions))

		text, err := formatSessionList(sessions)
		if err != nil {
			slog.Error("failed to format session list", "tool", "session_list", "error", err)
			return internalErrorResult("Failed to format session list: %v", err), nil
		}
		return mcp.NewToolResultText(text), nil
	}
}

// sessionListResponse is session_list's JSON result.
type sessionListResponse struct {
	Sessions []sessionListItem `json:"sessions"`
}

// sessionListItem is one session in session_list's result.
type sessionListItem struct {
	SessionID   string `json:"sessionId"`
	BrowserType string `json:"browserType"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	CreatedAt   string `json:"createdAt"`
	LastAccess  string `json:"lastAccess"`
}

// formatSessionList renders sessions as session_list's JSON result.
func formatSessionList(sessions []*session.SessionInfo) (string, error) {
	items := make([]sessionListItem, 0, len(sessions))
	for _, s := range sessions {
		items = append(items, sessionListItem{
			SessionID:   s.ID,
			BrowserType: string(s.BrowserType),
			URL:         s.URL,
			Title:       s.Title,
			CreatedAt:   s.CreatedAt.UTC().Format(time.RFC3339),
			LastAccess:  s.LastAccess.UTC().Format(time.RFC3339),
		})
	}
	b, err := json.MarshalIndent(sessionListResponse{Sessions: items}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// SessionSaveProfileTool returns the session_save_profile MCP tool definition.
func SessionSaveProfileTool() mcp.Tool {
	return mcp.NewTool("session_save_profile",
		sessionSaveProfileHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Save a session's sign-in (cookies, local storage, and IndexedDB) as a named profile, replacing any profile saved earlier under that name, and return 'Saved profile: <name>'. "+
			"Pass the name as profile"+errors.ToolClause("session_create", " to session_create")+" to start a later session already signed in, from this or any other connection; when the server requires sign-in tokens, only your own credentials can load it. "+
			"The file holds live session cookies but not sessionStorage; saving works only when the server sets session.profileDir, and the server limits a profile's size and how many are kept, though replacing a profile under an existing name is always allowed. "+
			"An unknown session returns [-32001], a bad profile name or a server with no session.profileDir returns [-32602], and a save over a limit, naming it, or a save that fails returns [-32603]."),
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
		path, bad := profiles.profilePath(ctx, profile)
		if bad != nil {
			return bad, nil
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		if err := profiles.save(sess.Context, path); err != nil {
			var limitErr *profileLimitError
			if stderrors.As(err, &limitErr) {
				slog.Debug("profile limit reached", "tool", "session_save_profile", "sessionID", session.LogID(sessionID), "profile", profile, "limit", limitErr.limit)
				return limitErr.result(), nil
			}
			slog.Error("failed to save profile", "tool", "session_save_profile", "sessionID", session.LogID(sessionID), "profile", profile, "error", err)
			return profileStorageResult("save", profile), nil
		}

		slog.Info("profile saved", "tool", "session_save_profile", "sessionID", session.LogID(sessionID), "profile", profile)
		return mcp.NewToolResultText(fmt.Sprintf("Saved profile: %s", profile)), nil
	}
}

// SessionDeleteProfileTool returns the session_delete_profile MCP tool
// definition.
func SessionDeleteProfileTool() mcp.Tool {
	return mcp.NewTool("session_delete_profile",
		sessionSaveProfileHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Delete a saved profile and return 'Deleted profile: <name>', or 'No profile saved as <name>' when there is none, which is not an error. "+
			"Use it to make room when the server's profile limit refuses a save. "+
			"When the server requires sign-in tokens, it deletes only your own profiles; otherwise profiles are shared by every connection to this server, and any connection can delete any profile by name, as any connection can overwrite it. "+
			"A bad profile name or a server with no session.profileDir returns [-32602], and a delete that fails returns [-32603]."),
		mcp.WithString("profile",
			mcp.Required(),
			mcp.Description("Profile name, 1 to 64 characters from a-z, 0-9, _ and -"),
		),
	)
}

// SessionDeleteProfileHandler returns the handler function for
// session_delete_profile. profiles locates saved sign-ins; nil disables them.
func SessionDeleteProfileHandler(timeoutConfig *TimeoutConfig, profiles *ProfileConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_delete_profile")

		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		profile, bad := optionalString(args, "profile")
		if bad != nil {
			return bad, nil
		}
		if profile == "" {
			return requiredParamResult("profile"), nil
		}
		path, bad := profiles.profilePath(ctx, profile)
		if bad != nil {
			return bad, nil
		}

		err := profiles.remove(path)
		switch {
		case err == nil:
		case stderrors.Is(err, errNoProfile):
			slog.Debug("no profile to delete", "tool", "session_delete_profile", "profile", profile)
			return mcp.NewToolResultText(fmt.Sprintf("No profile saved as %s", profile)), nil
		default:
			slog.Error("failed to delete profile", "tool", "session_delete_profile", "profile", profile, "error", err)
			return profileStorageResult("delete", profile), nil
		}

		slog.Info("profile deleted", "tool", "session_delete_profile", "profile", profile)
		return mcp.NewToolResultText(fmt.Sprintf("Deleted profile: %s", profile)), nil
	}
}

// SessionListProfilesTool returns the session_list_profiles MCP tool
// definition. The server registers it only with auth enabled, since only then
// are profiles scoped to a caller.
func SessionListProfilesTool() mcp.Tool {
	return mcp.NewTool("session_list_profiles",
		readOnlyLocalHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("List the profiles your credentials have saved, by name, as JSON: each profile's name, its size in bytes, and savedAt, when it was last saved; and limit, how many profiles you may keep. "+
			"Use it to recover a profile name"+errors.ToolClause("session_create", " for session_create")+errors.ToolClause("session_delete_profile", ", or to choose one to delete with session_delete_profile when a save reaches the limit")+". "+
			"Other callers' profiles are never listed. Listing works only when the server sets session.profileDir; without it, or when listing fails, this returns [-32603]."),
	)
}

// SessionListProfilesHandler returns the handler function for
// session_list_profiles. profiles locates saved sign-ins; nil disables them.
func SessionListProfilesHandler(timeoutConfig *TimeoutConfig, profiles *ProfileConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "session_list_profiles")

		ctx, cancel := ApplyTimeout(ctx, req.GetArguments(), TimeoutDefault, timeoutConfig)
		defer cancel()

		if !profiles.enabled() {
			return profileErrorResult("Failed to list profiles: %s", profilesNotConfigured), nil
		}
		dir, err := profiles.callerDir(ctx)
		if err != nil {
			slog.Error("refusing profile list", "tool", "session_list_profiles", "error", err)
			return internalErrorResult("Failed to list profiles: %v", err), nil
		}
		list, err := listCallerProfiles(profiles, dir)
		if err != nil {
			slog.Error("failed to list profiles", "tool", "session_list_profiles", "error", err)
			return profileErrorResult("Failed to list profiles: %s", profileStorageUnavailable), nil
		}
		slog.Debug("profiles listed", "tool", "session_list_profiles", "count", len(list.Profiles))

		b, err := json.MarshalIndent(list, "", "  ")
		if err != nil {
			slog.Error("failed to format profile list", "tool", "session_list_profiles", "error", err)
			return internalErrorResult("Failed to format profile list: %v", err), nil
		}
		return mcp.NewToolResultText(string(b)), nil
	}
}

// profileListResponse is session_list_profiles' JSON result.
type profileListResponse struct {
	Profiles []profileEntry `json:"profiles"`
	Limit    int            `json:"limit"`
}

// listCallerProfiles checks the profile directories and returns the profile
// files in dir, the caller's profile directory.
func listCallerProfiles(profiles *ProfileConfig, dir string) (profileListResponse, error) {
	if err := profiles.checkDirs(dir); err != nil {
		return profileListResponse{}, err
	}
	list, err := listProfileFiles(dir)
	if err != nil {
		return profileListResponse{}, err
	}
	if list == nil {
		list = []profileEntry{}
	}
	return profileListResponse{Profiles: list, Limit: profiles.MaxCount}, nil
}

// parseContextOptions reads session_create's browser context options into
// opts: userAgent, locale, timezoneId, extraHeaders, blockResources, and the
// profile to load. It returns a tool error result for the first bad argument.
func parseContextOptions(ctx context.Context, args map[string]any, opts *session.SessionOptions, profiles *ProfileConfig) *mcp.CallToolResult {
	var bad *mcp.CallToolResult
	if opts.UserAgent, bad = headerValueString(args, "userAgent"); bad != nil {
		return bad
	}
	if opts.Locale, bad = headerValueString(args, "locale"); bad != nil {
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
	opts.StorageStatePath, bad = profiles.loadPath(ctx, profile)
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

// checkHeadless returns a -32602 error result when args carries a headless
// value that is not a boolean or differs from the server's setting, and nil
// otherwise. An absent or null headless is fine.
func checkHeadless(args map[string]any, serverHeadless bool) *mcp.CallToolResult {
	raw, ok := args["headless"]
	if !ok || raw == nil {
		return nil
	}
	v, ok := raw.(bool)
	if !ok {
		return paramErrorResult("headless", "headless must be a boolean")
	}
	if v != serverHeadless {
		return paramErrorResult("headless", fmt.Sprintf("headless is set by the server's browser.headless setting (%t); omit headless", serverHeadless))
	}
	return nil
}

// viewportError is the -32602 error for a viewport argument session_create
// rejects. It names the accepted range.
func viewportError() error {
	return errors.NewInvalidParamsError("viewport", fmt.Sprintf("viewport must be an object whose width and height are whole numbers from %d to %d", minViewportSize, maxViewportSize))
}

// parseViewport extracts width and height from a viewport parameter object.
// Both must be whole numbers from minViewportSize to maxViewportSize; anything
// else, a missing dimension included, is viewportError.
func parseViewport(vp map[string]any) (*browser.Viewport, error) {
	width, ok := viewportDimension(vp["width"])
	if !ok {
		return nil, viewportError()
	}
	height, ok := viewportDimension(vp["height"])
	if !ok {
		return nil, viewportError()
	}
	return &browser.Viewport{Width: width, Height: height}, nil
}

// viewportDimension returns v as a viewport dimension, and false when it is
// not a whole number in the accepted range. JSON numbers arrive as float64.
func viewportDimension(v any) (int, bool) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case int:
		f = float64(n)
	default:
		return 0, false
	}
	if f != math.Trunc(f) || f < minViewportSize || f > maxViewportSize {
		return 0, false
	}
	return int(f), true
}

// createTemporarySession creates the headless temporary session a tool runs
// in when it is called without a sessionId, and returns it with the function
// that closes it. It counts toward maxTotal like any session. The close runs
// without ctx's deadline, which may have passed by then. When the session
// cannot be created it returns the error result instead: the session-limit
// error, [-32003] when ctx ended first or the engine is not responding,
// [-32602] when the pool refuses browserType as not enabled (engines name the
// enabled types), or [-32603].
func createTemporarySession(ctx context.Context, mgr session.BrowserSessionManager, tool string, browserType browser.BrowserType, engines *BrowserTypes) (*session.BrowserSession, func(), *mcp.CallToolResult) {
	slog.Debug("creating temporary session", "tool", tool, "browserType", browserType)
	sess, err := mgr.CreateSession(ctx, session.SessionOptions{
		BrowserType: browserType,
		Headless:    true,
		Temporary:   true,
	})
	if err != nil {
		if result, ok := sessionLimitResult(err); ok {
			slog.Warn("session limit reached", "tool", tool, "error", err)
			return nil, nil, result
		}
		if result, ok := engineErrorResult(err); ok {
			slog.Debug("browser engine refused temporary session creation", "tool", tool, "error", err)
			return nil, nil, result
		}
		if result, ok := engines.disabledErrorResult(err, browserType); ok {
			slog.Debug("browser pool refused a disabled browser type", "tool", tool, "browserType", browserType)
			return nil, nil, result
		}
		if result, ok := sessionCreateTimeoutResult(err); ok {
			slog.Debug("temporary session creation timed out", "tool", tool, "error", err)
			return nil, nil, result
		}
		slog.Error("failed to create temporary session", "tool", tool, "error", err)
		return nil, nil, internalErrorResult("Failed to create temporary session: %v", err)
	}
	release := func() {
		_ = mgr.CloseSession(context.WithoutCancel(ctx), sess.ID)
	}
	return sess, release, nil
}
