// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// GetConsoleLogsTool returns the get_console_logs MCP tool definition.
func GetConsoleLogsTool() mcp.Tool {
	return mcp.NewTool("get_console_logs",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Return console messages logged by the session's pages as a JSON array of level, text, and timestamp, optionally filtered by level. "+
			"Use it to debug script errors and log output"+
			errors.ToolClause("get_network_logs", "; get_network_logs covers requests and responses")+". "+
			"Only the most recent 100 messages are kept, each text cut to 10000 characters and each URL to 2000 when stored, a cut value ending with …. "+
			"An unknown session returns [-32001], and a bad limit, offset, or level returns [-32602]."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithNumber("limit",
			mcp.Description("Maximum number of entries to return (default: 50). It has no upper bound; output stops at the response budget"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Number of newest matching entries to skip (default: 0). Entries are selected newest first and returned oldest first; the buffer is live, so offsets and total shift as new entries arrive. Continue with offset + returned from the second content block while hasMore is true; fewer than limit items may be returned when the response budget is reached"),
		),
		mcp.WithString("level",
			mcp.Enum("log", "info", "warn", "error", "debug"),
			mcp.Description("Filter by log level (returns all levels if not specified)"),
		),
	)
}

// GetConsoleLogsHandler returns the handler function for get_console_logs.
func GetConsoleLogsHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "get_console_logs")

		// Apply timeout with default category (log retrieval is a quick operation)
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "get_console_logs")
			return requiredParamResult("sessionId"), nil
		}

		limit, offset, err := listPageParams(args)
		if err != nil {
			return errorResult(err), nil
		}

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "get_console_logs", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Check if ConsoleLogs buffer exists
		if sess.ConsoleLogs == nil {
			return internalErrorResult("Console log buffer not initialized for this session"), nil
		}

		// Extract and validate level filter parameter
		var level session.ConsoleLogLevel
		levelStr := req.GetString("level", "")
		if levelStr != "" {
			switch levelStr {
			case "log", "info", "warn", "error", "debug":
				level = session.ConsoleLogLevel(levelStr)
			default:
				return paramErrorResult("level", fmt.Sprintf("Invalid level: %s. Must be one of: log, info, warn, error, debug", levelStr)), nil
			}
		}

		// Retrieve all matching entries (chronological), then select newest first:
		// offset k skips the k newest entries. The page is returned oldest first.
		entries := sess.ConsoleLogs.Get(0, level)
		slices.Reverse(entries)

		result, err := paginateItems(entries, offset, limit, responseConfig.budget(), true)
		if err != nil {
			return internalErrorResult("Failed to serialize console logs: %v", err), nil
		}
		return result, nil
	}
}

// ScreenshotTool returns the screenshot MCP tool definition.
func ScreenshotTool() mcp.Tool {
	return mcp.NewTool("screenshot",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Capture a PNG image, one pixel per CSS pixel, of the viewport, the full page with fullPage, a clip region of the page with viewport, or one element with selector. "+
			"Use it when layout or visuals matter"+screenshotAlternativesClause()+". "+
			"selector cannot be combined with fullPage or viewport, and doing so, or giving a viewport without all four of x, y, width, and height or with a width or height not above zero, returns [-32602]. "+
			"An unknown session returns [-32001], a selector matching nothing returns [-32002] at once, a selector whose element is not ready in time returns [-32003], and a capture that fails, such as a clip outside the page, returns [-32603]; a capture covers at most 16777216 pixels (4096x4096), so a clip region or element over that returns [-32602], and a full page over it is cut to its top-left part, at most 4096 pixels wide, with a [truncated: ...] text block giving the page's size and the part shown."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithBoolean("fullPage",
			mcp.Description("Capture the full scrollable page (default: false); not with selector"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to capture instead of the page; the first match is used. Not with fullPage or viewport. "+selectorSyntaxDescription),
		),
		mcp.WithObject("viewport",
			mcp.Description("Clip region to capture, in CSS pixels of the page: x, y, width, and height, all required, with width and height above zero. It is not the browser window size"+
				errors.ToolClause("session_create", ", which session_create sets")+"; not with selector"),
			mcp.Properties(map[string]any{
				"x": map[string]any{
					"type":        "number",
					"description": "X coordinate of the clip region's left edge, in CSS pixels from the page's left",
				},
				"y": map[string]any{
					"type":        "number",
					"description": "Y coordinate of the clip region's top edge, in CSS pixels from the page's top",
				},
				"width": map[string]any{
					"type":             "number",
					"description":      "Width of the clip region in CSS pixels, above zero",
					"exclusiveMinimum": 0,
				},
				"height": map[string]any{
					"type":             "number",
					"description":      "Height of the clip region in CSS pixels, above zero",
					"exclusiveMinimum": 0,
				},
			}),
			requiredFields("x", "y", "width", "height"),
		),
	)
}

// ScreenshotHandler returns the handler function for screenshot.
func ScreenshotHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "screenshot")

		// Apply timeout with default category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "screenshot")
			return requiredParamResult("sessionId"), nil
		}

		selector := req.GetString("selector", "")
		fullPage, _ := args["fullPage"].(bool)
		clip, err := parseClipRegion(args["viewport"])
		if err != nil {
			return errorResult(err), nil
		}
		if selector != "" && (fullPage || clip != nil) {
			other := "fullPage"
			if clip != nil {
				other = "viewport"
			}
			return paramErrorResult("selector", fmt.Sprintf("selector captures one element and cannot be combined with %s; drop one of selector and %s", other, other)), nil
		}

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "screenshot", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "screenshot", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		// Element screenshot
		if selector != "" {
			element, err := firstMatch(page, selector, PlaywrightTimeoutFromContext(ctx))
			if err != nil {
				return errorResult(err), nil
			}
			defer element.Dispose()

			if box, err := element.BoundingBox(); err == nil && box != nil && box.Width*box.Height > maxScreenshotPixels {
				slog.Debug("element over the screenshot limit", "tool", "screenshot", "sessionID", session.LogID(sessionID), "width", box.Width, "height", box.Height)
				return paramErrorResult("selector", fmt.Sprintf("the element is %sx%s pixels, over the screenshot limit of %d pixels; capture a smaller element or a viewport clip",
					formatPixels(box.Width), formatPixels(box.Height), maxScreenshotPixels)), nil
			}

			screenshotBytes, err := element.Screenshot(playwright.ElementHandleScreenshotOptions{Timeout: PlaywrightTimeoutFromContext(ctx), Scale: playwright.ScreenshotScaleCss})
			if err != nil {
				if ctx.Err() != nil || stderrors.Is(err, playwright.ErrTimeout) {
					return errorResult(errors.WrapTimeoutError("screenshot of "+selector, 0, err)), nil
				}
				return internalErrorResult("Failed to capture element screenshot: %v", err), nil
			}

			base64Data := base64.StdEncoding.EncodeToString(screenshotBytes)
			return mcp.NewToolResultImage("Screenshot of element "+selector, base64Data, "image/png"), nil
		}

		// Page screenshot
		// CSS scale keeps the image's pixels in CSS pixels whatever the device
		// scale factor, the space the mouse tools' coordinates use.
		opts := playwright.PageScreenshotOptions{Clip: clip, Scale: playwright.ScreenshotScaleCss}
		if fullPage {
			opts.FullPage = playwright.Bool(true)
		}

		if opts.Clip != nil && opts.Clip.Width*opts.Clip.Height > maxScreenshotPixels {
			return paramErrorResult("viewport", fmt.Sprintf("the clip region is %sx%s pixels, over the screenshot limit of %d pixels",
				formatPixels(opts.Clip.Width), formatPixels(opts.Clip.Height), maxScreenshotPixels)), nil
		}

		// A full-page capture always goes with a clip computed here from the
		// document's size, so the page cannot grow the capture after the check.
		var notice string
		if opts.FullPage != nil && opts.Clip == nil {
			width, height, err := fullPageSize(ctx, page)
			if err != nil {
				if ctxErr := HandleContextError(ctx, "reading the page size"); ctxErr != nil {
					return errorResult(ctxErr), nil
				}
				slog.Error("failed to read the page size", "tool", "screenshot", "sessionID", session.LogID(sessionID), "error", err)
				return internalErrorResult("Failed to read the page size: %v", err), nil
			}
			clipWidth, clipHeight := fullPageClip(width, height)
			if clipWidth != width || clipHeight != height {
				notice = fmt.Sprintf("[truncated: the page is %dx%d pixels; the image shows the top-left %dx%d]", width, height, clipWidth, clipHeight)
				slog.Debug("full-page screenshot cut to the limit", "tool", "screenshot", "sessionID", session.LogID(sessionID), "width", width, "height", height)
			}
			opts.Clip = &playwright.Rect{X: 0, Y: 0, Width: float64(clipWidth), Height: float64(clipHeight)}
		}

		screenshotBytes, err := page.Screenshot(opts)
		if err != nil {
			slog.Error("failed to capture screenshot", "tool", "screenshot", "sessionID", session.LogID(sessionID), "error", err)
			return internalErrorResult("Failed to capture screenshot: %v", err), nil
		}

		slog.Debug("screenshot captured", "tool", "screenshot", "sessionID", session.LogID(sessionID), "bytes", len(screenshotBytes))
		base64Data := base64.StdEncoding.EncodeToString(screenshotBytes)
		result := mcp.NewToolResultImage("Page screenshot", base64Data, "image/png")
		if notice != "" {
			result.Content = append(result.Content, mcp.NewTextContent(notice))
		}
		return result, nil
	}
}

// maxScreenshotPixels is the largest area, in pixels, a screenshot captures:
// the area of the largest viewport session_create accepts, so a viewport
// capture always fits.
const maxScreenshotPixels = maxViewportSize * maxViewportSize

// fullPageCutWidth is the width a full-page capture over maxScreenshotPixels
// is cut to when the page is wider.
const fullPageCutWidth = maxViewportSize

// fullPageSizeJS reads the size a full-page capture covers, as Playwright
// measures it: the largest of the body's and the document element's scroll,
// offset, and client sizes. Each value is forced to a number and anything
// that is not a positive number below a billion counts as 0, so a page that
// redefines the properties cannot return anything else; an error it throws
// is returned through thrownReturnJS.
const fullPageSizeJS = `() => {
	try {
		const d = document.documentElement, b = document.body;
		const num = (v) => { v = +v; return v > 0 && v < 1e9 ? v : 0; };
		const largest = (names) => {
			let m = 0;
			for (const el of [b, d]) {
				if (!el) continue;
				for (const name of names) {
					const v = num(el[name]);
					if (v > m) m = v;
				}
			}
			return m;
		};
		return {
			width: largest(['scrollWidth', 'offsetWidth', 'clientWidth']),
			height: largest(['scrollHeight', 'offsetHeight', 'clientHeight']),
		};
	} catch (e) {
		return (` + thrownReturnJS + `)(e);
	}
}`

// fullPageSize returns the width and height, in whole pixels, a full-page
// capture of page covers, read under ctx.
func fullPageSize(ctx context.Context, page playwright.Page) (width, height int, err error) {
	v, err := evaluateWithContext(ctx, page, fullPageSizeJS)
	if err != nil {
		return 0, 0, err
	}
	if s, ok := v.(string); ok {
		_, _, err := decodeBounded(s)
		if err == nil {
			err = fmt.Errorf("unexpected text result")
		}
		return 0, 0, err
	}
	size, ok := v.(map[string]any)
	if !ok {
		return 0, 0, fmt.Errorf("unexpected result type %T", v)
	}
	dim := func(name string) int {
		switch n := size[name].(type) {
		case float64:
			return int(math.Ceil(n))
		case int:
			return n
		}
		return 0
	}
	width, height = max(dim("width"), 1), max(dim("height"), 1)
	return width, height, nil
}

// fullPageClip returns the size of the top-left region a full-page capture of
// a width x height page keeps: the whole page when its area is within
// maxScreenshotPixels, and otherwise the width cut to fullPageCutWidth when
// larger and the height cut to fit.
func fullPageClip(width, height int) (clipWidth, clipHeight int) {
	if width*height <= maxScreenshotPixels {
		return width, height
	}
	clipWidth = min(width, fullPageCutWidth)
	return clipWidth, min(height, maxScreenshotPixels/clipWidth)
}

// formatPixels formats a pixel length for a message: whole numbers without a
// fraction, others with at most one decimal.
func formatPixels(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

// requiredFields marks the named properties of an object parameter as required
// in its JSON schema.
func requiredFields(names ...string) mcp.PropertyOption {
	return func(schema map[string]any) {
		schema["required"] = names
	}
}

// clipRegionReason is the reason of the [-32602] error for a viewport that is
// not a usable clip region.
const clipRegionReason = "viewport must be an object with numbers x, y, width, and height, with width and height above zero"

// parseClipRegion reads screenshot's viewport argument, a clip region. It
// returns nil when the argument is absent or null, and an InvalidParamsError
// naming viewport when it is not an object holding all four numbers, or its
// width or height is not above zero.
func parseClipRegion(raw any) (*playwright.Rect, error) {
	if raw == nil {
		return nil, nil
	}
	vp, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.NewInvalidParamsError("viewport", clipRegionReason)
	}
	var values [4]float64
	for i, name := range []string{"x", "y", "width", "height"} {
		switch v := vp[name].(type) {
		case float64:
			values[i] = v
		case int:
			values[i] = float64(v)
		default:
			return nil, errors.NewInvalidParamsError("viewport", clipRegionReason)
		}
	}
	if values[2] <= 0 || values[3] <= 0 {
		return nil, errors.NewInvalidParamsError("viewport", clipRegionReason)
	}
	return &playwright.Rect{X: values[0], Y: values[1], Width: values[2], Height: values[3]}, nil
}

// transitCapClause describes the transit cap in the text tools' descriptions,
// as a clause ending the sentence before it.
const transitCapClause = "; the server reads at most 1048576 characters of the page's text (twice the response budget when that is larger), and from a longer text the last slice's notice is [truncated: the server read the first <n> characters of a longer text; narrow with a selector]"

// sourceBlockDescription describes the source block in the text tools'
// descriptions. loadTimedOut is set only by navigate_and_extract_text, so it is
// left out when that tool is not enabled.
func sourceBlockDescription() string {
	fields := []string{
		"url (final page URL)",
		"title",
		"httpStatus (the response status of the document the page shows, after any script redirect; omitted when it had none, as for a data: URL)",
		"fetchedAt (RFC 3339 UTC)",
		"totalChars (length of the full text before slicing)",
		"contentHash, which changes between paging calls when the page changed",
		"suspectedBlock, a reason given only when the page looks like a bot challenge or block page, and challenge with it (" + challengeDescription + ")",
		"matchedElements, given only when a supplied selector matched more than one element, of which only the first is read",
	}
	if errors.ToolEnabled("navigate_and_extract_text") {
		fields = append(fields,
			"loadTimedOut, true only when navigate_and_extract_text read a page whose load had not finished within the timeout, so late content may be missing",
			"challengeWaitedMs and challengeCleared, given only when navigate_and_extract_text waited for a challenge to clear (see its challengeWaitMs), the second only as true when it cleared")
	}
	fields = append(fields, "truncated, true only when the page's text was longer than the server reads, when totalChars and contentHash describe the text read")
	return "The last content block is the source block, a JSON object saying where the text came from: " + joinList("and", fields) + "."
}

// screenshotAlternativesClause names the cheaper readers in screenshot's
// second sentence, or is "" when neither is enabled.
func screenshotAlternativesClause() string {
	return wrapClause("; ", agreeingToolList("and", "read", "reads", "extract_text", "get_accessibility_tree"), " content in far fewer tokens")
}

// evaluateReadersClause ends evaluate's second sentence with the read tools
// that cover most reads, or is "" when none is enabled.
func evaluateReadersClause() string {
	return wrapClause(": ", agreeingToolList("and", "cover", "covers", "extract_text", "get_html", "query_selector"), " most reads, and the interaction tools cover actions")
}

// ExtractTextTool returns the extract_text MCP tool definition.
func ExtractTextTool() mcp.Tool {
	return mcp.NewTool("extract_text",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Return the page's visible text as markdown, with headings, links (a link to another part of the same page as [text](#fragment)), lists, tables (ARIA tables too, with spans aligned, SEC-style symbol cells merged, and empty columns removed), form controls as tokens such as [textbox \"Email\": a@b.c], and iframes as [iframe \"<title>\": <frame URL>] without their content; secret values such as passwords are never included. "+
			"Use it to read content"+errors.ToolClause("get_accessibility_tree", "; use get_accessibility_tree to find elements to act on")+". "+
			"Output over the response budget is cut, and the rest is read with offset; without a selector, a document that is not an HTML page, such as a PDF or an XML document with no body, returns [-32004]"+
			errors.ToolClause("fetch", " pointing to fetch")+transitCapClause+". "+
			sourceBlockDescription()),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to extract from (default: body); the first match is used. "+selectorSyntaxDescription),
		),
		mcp.WithNumber("maxChars",
			mcp.Description("Maximum characters to return (default and upper bound: the server's response budget)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Character offset to start from, for reading the next slice of truncated output (default: 0)"),
		),
	)
}

// ExtractTextHandler returns the handler function for extract_text.
func ExtractTextHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "extract_text")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "extract_text")
			return requiredParamResult("sessionId"), nil
		}

		maxChars, offset, err := textPageParams(args, responseConfig.budget())
		if err != nil {
			return errorResult(err), nil
		}

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "extract_text", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "extract_text", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		// Check the whole page for block-page markers before extracting
		status := shownStatus(sess, page, nil)
		block := checkShownPage(ctx, sess, page, status)

		if result, ok := nonHTMLBodyResult(ctx, page, args); ok {
			return result, nil
		}

		// Extract from the selector's first match, or from the body
		ext, errResult := extractMarkdown(ctx, page, req, textTransitCap(responseConfig.budget()), "extract_text", sessionID)
		if errResult != nil {
			return errResult, nil
		}

		// The source block goes last, after any pagination notice.
		return withSourceBlock(textToolResult(ext, offset, maxChars), ext.sourceBlock(page, status, block)), nil
	}
}

// extraction is what a browser text tool read from the page.
type extraction struct {
	// text is the markdown, with surrounding whitespace trimmed.
	text string
	// selectorGiven reports whether the caller supplied the selector, rather
	// than leaving it to default to body.
	selectorGiven bool
	// matched is how many elements the selector matched; only the first is read.
	matched int
	// cut reports whether the page's text was longer than the transit cap,
	// so text is only its start.
	cut bool
}

// extractMarkdown renders the first element matching the call's selector, or
// body when it gives none, as markdown, within ctx. The page returns at most
// transitCap UTF-16 code units of it. A selector matching nothing fails at
// once with [-32002], running out of time with [-32003], and a page that
// altered the built-ins the script reads its result with with [-32603]; any
// failure comes back as an error result. tool and sessionID name the call in
// the log line for a cut or altered result.
func extractMarkdown(ctx context.Context, page playwright.Page, req mcp.CallToolRequest, transitCap int, tool, sessionID string) (extraction, *mcp.CallToolResult) {
	_, given := req.GetArguments()["selector"].(string)
	ext := extraction{selectorGiven: given}
	element, matched, err := firstMatchCounted(page, req.GetString("selector", "body"), PlaywrightTimeoutFromContext(ctx))
	if err != nil {
		return ext, errorResult(err)
	}
	defer element.Dispose()
	ext.matched = matched

	result, err := callWithContext(ctx, func() (any, error) { return element.Evaluate(extractTextAsMarkdownJS, transitCap) })
	if err != nil {
		if ctxErr := HandleContextError(ctx, "reading the page"); ctxErr != nil {
			return ext, errorResult(ctxErr)
		}
		return ext, internalErrorResult("Failed to extract text: %v", err)
	}
	text, cut, err := readBounded(result, tool, sessionID)
	if err != nil {
		if stderrors.Is(err, errPageAltered) {
			return ext, errorResult(err)
		}
		return ext, internalErrorResult("Failed to extract text: %v", err)
	}
	ext.text = strings.TrimSpace(text)
	ext.cut = cut
	return ext, nil
}

// sourceBlock describes where ext came from on page. It names the match count
// when a supplied selector matched more than one element.
func (ext extraction) sourceBlock(page playwright.Page, status *int, block blockCheck) sourceBlock {
	src := newSourceBlock(page, ext.text, status, block)
	src.Truncated = ext.cut
	if ext.selectorGiven && ext.matched > 1 {
		src.MatchedElements = ext.matched
	}
	return src
}

// blockMarkerKind says how a suspected-block marker is matched against a page.
// The short-page kinds match only a page whose body has fewer than
// suspectedBlockMaxBodyChars characters of text, since an ordinary page can
// carry the same sign, such as a sign-in widget's captcha iframe, beside its
// content.
type blockMarkerKind string

const (
	// markerHeader matches a page whose shown document's response carried
	// cf-mitigated: challenge; its value is cfMitigatedChallenge.
	markerHeader blockMarkerKind = "header"
	// markerTitle matches a page whose title equals the value.
	markerTitle blockMarkerKind = "title"
	// markerTitlePrefix matches a page whose title starts with the value.
	markerTitlePrefix blockMarkerKind = "titlePrefix"
	// markerSelector matches a page with an element matching the CSS selector value.
	markerSelector blockMarkerKind = "selector"
	// markerShortPageSelector matches a short page with an element matching
	// the CSS selector value.
	markerShortPageSelector blockMarkerKind = "shortPageSelector"
	// markerShortPageTitle matches a short page whose title equals the value.
	markerShortPageTitle blockMarkerKind = "shortPageTitle"
	// markerShortPageTitleContains matches a short page whose title contains the value.
	markerShortPageTitleContains blockMarkerKind = "shortPageTitleContains"
	// markerShortPagePath matches a short page whose URL path starts with the value.
	markerShortPagePath blockMarkerKind = "shortPagePath"
	// markerStatus matches a page whose shown document answered the status in
	// the value and whose body has fewer than suspectedBlockStatusMaxBodyChars
	// characters of text.
	markerStatus blockMarkerKind = "status"
)

// suspectedBlockMaxBodyChars is the body text length under which a page
// matches the short-page markers.
const suspectedBlockMaxBodyChars = 2000

// suspectedBlockStatusMaxBodyChars is the body text length under which a page
// matches a markerStatus marker.
const suspectedBlockStatusMaxBodyChars = 200

// cfMitigatedChallenge is the header marker's value: Cloudflare's documented
// signal of a challenge page.
const cfMitigatedChallenge = "cf-mitigated: challenge"

// blockMarker is one sign that a page is a bot challenge or block page.
type blockMarker struct {
	kind  blockMarkerKind
	value string
}

// suspectedBlockMarkers are the signs that a page is a bot challenge or block
// page rather than the content asked for. Such pages often answer 200, so the
// HTTP status alone does not catch them. The first marker that matches gives the
// suspectedBlock reason; the header marker is checked first. Challenge pages
// change their titles, so a new marker is one more line here, and one more row
// in markerChallenges.
var suspectedBlockMarkers = []blockMarker{
	{markerHeader, cfMitigatedChallenge},
	{markerTitle, "Just a moment..."},
	{markerTitlePrefix, "Attention Required!"},
	{markerSelector, "#challenge-form"},
	{markerSelector, "#cf-challenge-running"},
	{markerSelector, "#px-captcha"},
	{markerShortPageSelector, `iframe[src*="captcha"]`},
	{markerShortPageTitle, "Access Denied"},
	{markerShortPageTitle, "Client Challenge"},
	{markerShortPageTitle, "Are you not a robot?"},
	{markerShortPageTitle, "Access to this page has been denied"},
	{markerShortPageTitle, "Robot or human?"},
	{markerShortPageTitleContains, "Undeclared Automated Tool"},
	{markerShortPagePath, "/showcaptcha"},
	{markerShortPagePath, "/sorry/"},
	{markerStatus, "202"},
}

// detectSuspectedBlockJS checks the page against the markers it receives and
// returns {reason, classIndex, ready}: reason names the first marker that
// matched, or is empty when none did,
// classIndex is the index of the first matching marker other than the header
// marker, or -1, and ready says the document has reached load (readyState
// complete), so a document still loading, whose title may not be parsed yet,
// is not taken for a clean one. status is the shown document's HTTP status, or null;
// challenged says its response carried cf-mitigated: challenge. The body text
// is counted in code points, once, and only when a marker needs it. An error
// the page makes it throw, such as from a redefined document.title, is caught
// and returns {failed: true}, so the thrown value never leaves the page.
const detectSuspectedBlockJS = `({markers, maxBodyChars, maxStatusBodyChars, status, challenged}) => {
	try {
		const title = document.title || '';
		const path = location.pathname || '';
		let n = -1;
		const bodyChars = () => {
			if (n < 0) n = document.body ? Array.from(document.body.innerText || '').length : 0;
			return n;
		};
		const short = () => bodyChars() < maxBodyChars;
		const withBody = (reason) => reason + ' with ' + bodyChars() + ' characters of body text';
		const match = (m) => {
			switch (m.kind) {
			case 'header':
				return challenged ? 'response header ' + m.value : '';
			case 'title':
				return title === m.value ? 'title "' + m.value + '"' : '';
			case 'titlePrefix':
				return title.startsWith(m.value) ? 'title starts with "' + m.value + '"' : '';
			case 'selector':
				return document.querySelector(m.value) ? 'element ' + m.value : '';
			case 'shortPageSelector':
				return document.querySelector(m.value) && short() ? 'element ' + m.value : '';
			case 'shortPageTitle':
				return title === m.value && short() ? withBody('title "' + m.value + '"') : '';
			case 'shortPageTitleContains':
				return title.includes(m.value) && short() ? withBody('title contains "' + m.value + '"') : '';
			case 'shortPagePath':
				return path.startsWith(m.value) && short() ? withBody('path starts with "' + m.value + '"') : '';
			case 'status':
				return status === Number(m.value) && bodyChars() < maxStatusBodyChars ? withBody('HTTP ' + m.value) : '';
			}
			return '';
		};
		const ready = document.readyState === 'complete';
		let reason = '';
		for (let i = 0; i < markers.length; i++) {
			const r = match(markers[i]);
			if (!r) continue;
			if (!reason) reason = r;
			if (markers[i].kind !== 'header') return {reason, classIndex: i, ready};
		}
		return {reason, classIndex: -1, ready};
	} catch (e) {
		return {reason: '', failed: true};
	}
}`

// evaluateWithContext runs page.Evaluate, which takes no timeout, in a
// goroutine and returns its result or, when ctx ends first, ctx's error. An
// abandoned evaluation runs on until Playwright returns or the page closes.
func evaluateWithContext(ctx context.Context, page playwright.Page, expression string, arg ...any) (any, error) {
	return callWithContext(ctx, func() (any, error) { return page.Evaluate(expression, arg...) })
}

// callWithContext runs call, a Playwright call that takes no timeout, in a
// goroutine and returns its result or, when ctx ends first, ctx's error. An
// abandoned call runs on until Playwright returns or the page closes. A panic
// in call is recovered through safeCall and returned as errCallPanicked.
func callWithContext(ctx context.Context, call func() (any, error)) (any, error) {
	type evalResult struct {
		value any
		err   error
	}
	ch := make(chan evalResult, 1)
	tool := toolFromContext(ctx)
	go func() {
		v, err := safeCall(tool, call)
		ch <- evalResult{v, err}
	}()
	select {
	case r := <-ch:
		return r.value, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// blockCheck is what detectSuspectedBlock read from a page.
type blockCheck struct {
	// reason is the suspected-block reason, empty when no marker matched or
	// the check failed.
	reason string
	// challenge classifies the suspected block; it is set exactly when reason
	// is.
	challenge *challenge
	// failed says the check failed or was abandoned, so an empty reason says
	// nothing about the page.
	failed bool
	// loading says the document had not reached load when it was checked, so
	// the challenge wait does not take its result, clean or not, as the
	// document's.
	loading bool
}

// checkShownPage runs detectSuspectedBlock on page within ctx for the
// document it shows: status is that document's HTTP status, or nil, and
// whether its response carried cf-mitigated: challenge comes from sess's
// record.
func checkShownPage(ctx context.Context, sess *session.BrowserSession, page playwright.Page, status *int) blockCheck {
	return detectSuspectedBlock(ctx, page, status, sess.ShownDocumentChallenged(page))
}

// detectSuspectedBlock checks whether page looks like a bot challenge or
// block page. The result's reason is short and set only when it does, with a
// challenge classifying it. status is the shown document's HTTP status, or nil
// when it has none; challenged says its response carried cf-mitigated:
// challenge. The frame scan and box read for the challenge widget share ctx
// with the marker check. A check that fails, or that ctx ends before it
// finishes, is logged and returns failed with no reason; it never fails the
// read.
func detectSuspectedBlock(ctx context.Context, page playwright.Page, status *int, challenged bool) blockCheck {
	if ctx.Err() != nil {
		slog.Debug("suspected-block check skipped", "error", ctx.Err())
		return blockCheck{failed: true}
	}
	markers := make([]any, 0, len(suspectedBlockMarkers))
	for _, m := range suspectedBlockMarkers {
		markers = append(markers, map[string]any{"kind": string(m.kind), "value": m.value})
	}
	// Evaluate serializes plain values only, so the status goes as an int or null.
	var statusArg any
	if status != nil {
		statusArg = *status
	}

	// page.Evaluate takes no timeout, so it runs through callWithContext,
	// bounded by ctx. On cancellation the call runs on until Playwright returns.
	result, err := callWithContext(ctx, func() (any, error) {
		return page.Evaluate(detectSuspectedBlockJS, map[string]any{
			"markers":            markers,
			"maxBodyChars":       suspectedBlockMaxBodyChars,
			"maxStatusBodyChars": suspectedBlockStatusMaxBodyChars,
			"status":             statusArg,
			"challenged":         challenged,
		})
	})
	if err != nil {
		slog.Debug("suspected-block check failed or was abandoned", "error", err)
		return blockCheck{failed: true}
	}
	obj, ok := result.(map[string]any)
	if !ok {
		slog.Debug("suspected-block check returned an unexpected result", "type", fmt.Sprintf("%T", result))
		return blockCheck{failed: true}
	}
	if failed, _ := obj["failed"].(bool); failed {
		slog.Debug("suspected-block check failed: the page threw")
		return blockCheck{failed: true}
	}
	ready, known := obj["ready"].(bool)
	loading := known && !ready
	reason, _ := obj["reason"].(string)
	if reason == "" {
		return blockCheck{loading: loading}
	}
	var marker *blockMarker
	if i, ok := markerIndex(obj["classIndex"]); ok {
		marker = &suspectedBlockMarkers[i]
	}
	vendor, box := findChallengeWidget(ctx, page)
	c := classifyChallenge(challenged, marker, vendor)
	c.Widget = box
	return blockCheck{reason: reason, challenge: c, loading: loading}
}

// markerIndex reads v, an index detectSuspectedBlockJS returned, and reports
// whether it names a marker in suspectedBlockMarkers.
func markerIndex(v any) (int, bool) {
	var i int
	switch n := v.(type) {
	case int:
		i = n
	case float64:
		if n != math.Trunc(n) {
			return 0, false
		}
		i = int(n)
	default:
		return 0, false
	}
	return i, i >= 0 && i < len(suspectedBlockMarkers)
}

// textToolResult builds the paged result of a text tool from its full extraction.
// An empty extraction reports itself only on the first call, naming the element
// rather than the page when the caller chose it with a selector; at a non-zero
// offset it falls through so the caller gets the usual end-of-content notice.
func textToolResult(ext extraction, offset, maxChars int) *mcp.CallToolResult {
	if ext.text == "" && offset == 0 {
		if !ext.selectorGiven {
			return mcp.NewToolResultText("No visible text found on the page.")
		}
		msg := "The element matched by the selector has no visible text."
		if ext.matched > 1 {
			msg += fmt.Sprintf(" The selector matched %d elements; only the first is read.", ext.matched)
		}
		return mcp.NewToolResultText(msg)
	}
	return readTextPageResult(ext.text, offset, maxChars, ext.cut)
}

// extractTextAsMarkdownJS renders the element it is evaluated on as markdown
// with renderMarkdownJS and returns it through the bounded return, cut to the
// transit cap it receives as its argument. Shared by extract_text and
// navigate_and_extract_text through extractMarkdown.
var extractTextAsMarkdownJS = boundedScript("(el, cap)", "("+renderMarkdownJS+")(el)")

// renderMarkdownJS is the JavaScript code that extracts visible text from the DOM
// and formats it as markdown. It receives the element to extract from as its
// argument.
//
// Relative link and image URLs are resolved against the page, so they come out
// absolute; absolute URLs are kept as written. A link to another part of the same
// page renders as its fragment alone, as [text](#id) or [text](#). A link with no
// rendered text to another document takes its aria-label, or else its title, as
// its text, and renders nothing without one. An image whose
// source is data: or blob: renders as its alt text alone.
// Heading and table cell content goes through the inline renderer, so links inside
// them survive. Tables read table.rows, so a nested table renders once, flattened
// into its cell. Subtrees under aria-hidden="true" are treated as hidden.
//
// A selector on a table cell, row, or section renders that part (renderRoot). A
// table part found inside the extracted element, outside any table, is a stray and
// renders nothing.
//
// An ARIA table (role table, grid, or treegrid) renders like a <table>, from its
// role="row" descendants and their cell-role descendants (ariaParts,
// ariaRowCells); its content outside rows renders ahead of it.
//
// Every table is built into a grid that keeps spanned cells aligned and is capped
// in size (buildGrid), then compacted for SEC-style statements: lone $, %, and
// parenthesis cells join their values (mergeSymbols), and empty columns and rows
// are dropped (compactGrid).
//
// Form controls render inline as [<role> "<label>": <value>]; secret values are
// never emitted, only whether the field is set. A control is secret when it is a
// password field, its autocomplete names a credential or card field, or its text
// is masked with -webkit-text-security. Open shadow roots are walked in
// place of the host's light DOM, with each slot rendering its assigned nodes.
// Iframes render as an [iframe "<title>": <src>] placeholder without their content,
// with the frame's absolute source; a source that is empty or about:, data:, blob:,
// or javascript:, or that a srcdoc overrides, is left out, as in [iframe "<title>"].
//
// A pre's code is read from its live descendants (preText). A br or a block-level
// descendant ends a line. Buttons, hidden elements, and secret content are left
// out. The fence names the language from a language-<x> or lang-<x> class.
//
// A * in text inside emphasis is escaped as \*. Sup and sub render as ^x and _x.
// MathML renders as $<tex>$ from its TeX annotation or alttext.
const renderMarkdownJS = `(el) => {
	const BT = String.fromCharCode(96);
	const SKIP = new Set(['script','style','noscript','svg','template','meta','link']);
	const TEXTBOX_TYPES = new Set(['text','email','search','tel','url']);
	const BUTTON_TYPES = new Set(['submit','button','reset','image']);
	const SECRET_AUTOCOMPLETE = new Set(['current-password','new-password','one-time-code','cc-number','cc-csc']);
	// Code blocks are wrapped in these sentinels so the final tidy pass can tell code
	// from prose without parsing the rendered markdown. Page content never carries
	// them: clean() strips them from every string taken from the page (text nodes,
	// code bodies, attribute values, control values and labels).
	const CODE_OPEN = String.fromCharCode(0);
	const CODE_CLOSE = String.fromCharCode(1);
	const SENTINELS = /[\u0000\u0001]/g;
	const clean = s => String(s).replace(SENTINELS, '');
	// A table grid is at most MAX_COLS wide and MAX_ROWS long, so one table cannot
	// grow past MAX_COLS * MAX_ROWS cells however many spanning cells it has.
	const MAX_COLS = 100;
	const MAX_ROWS = 5000;
	// Column-span copies repeat their cell's text, so one table's markdown is cut
	// at MAX_TABLE_CHARS, keeping its output linear in the page's text.
	const MAX_TABLE_CHARS = 1000000;
	const ARIA_TABLE_ROLES = new Set(['table','grid','treegrid']);
	const ARIA_CELL_ROLES = new Set(['cell','gridcell','columnheader','rowheader']);
	const CURRENCY_SYMBOLS = new Set(['$','€','£']);
	const PREFIX_SYMBOLS = new Set(['$','€','£','(']);
	const SUFFIX_SYMBOLS = new Set([')','%',')%']);
	// Inside a pre, these elements contribute nothing, and a descendant with one of
	// these displays is a line of its own.
	const PRE_SKIP = new Set(['BUTTON','SCRIPT','STYLE']);
	const PRE_LINE_DISPLAYS = new Set(['block','flex','grid','list-item','table-row']);
	// A code fence names its language from a language-<x> or lang-<x> class.
	const FENCE_LANGUAGE = /^(?:language|lang)-([A-Za-z0-9+#-]{1,20})$/;
	let cellDepth = 0;
	// emDepth counts the emphasis elements being rendered, so a literal * in
	// their text is escaped and cannot close the markers early.
	let emDepth = 0;
	// plainEm is set while a letterless emphasis renders its content again without
	// markers or escapes.
	let plainEm = false;
	// A TeX annotation inside a math element carries this encoding.
	const TEX_ENCODING = 'application/x-tex';
	// A URL with one of these schemes holds its content inline, not an address.
	const INLINE_DATA = /^(?:data|blob):/i;
	// An iframe source with one of these schemes is no address an agent can open.
	const FRAME_NO_ADDRESS = /^(?:about|data|blob|javascript):/i;

	function isHidden(node) {
		if (node.getAttribute('aria-hidden') === 'true') return true;
		try {
			const style = window.getComputedStyle(node);
			if (style.display === 'none' || style.visibility === 'hidden') return true;
		} catch(e) {}
		return false;
	}

	// resolveURL returns an absolute URL for a link or image attribute. Absolute
	// values are kept as written; relative ones use the browser-resolved property.
	function resolveURL(raw, resolved) {
		if (!raw) return '';
		return clean(/^[a-z][a-z0-9+.-]*:/i.test(raw.trim()) ? raw.trim() : (resolved || ''));
	}

	// samePageFragment returns the fragment, # included, of an anchor that links to
	// another part of the document it is in, and '' for any other anchor. The
	// anchor's resolved href and the document's URL are compared without their
	// fragments; a link to the page with no fragment is not a same-page link.
	function samePageFragment(node) {
		const href = typeof node.href === 'string' && node.getAttribute('href') ? node.href : '';
		const at = href.indexOf('#');
		if (at < 0) return '';
		const page = node.ownerDocument.URL;
		const pageAt = page.indexOf('#');
		return href.slice(0, at) === (pageAt < 0 ? page : page.slice(0, pageAt)) ? clean(href.slice(at)) : '';
	}

	// kids returns the nodes rendered in place of an element's children: an open
	// shadow root's children, a slot's assigned nodes (or its fallback content),
	// or the light-DOM children.
	function kids(node) {
		if (node.shadowRoot) return Array.from(node.shadowRoot.childNodes);
		if (node.tagName === 'SLOT') {
			const assigned = node.assignedNodes();
			if (assigned.length) return assigned;
		}
		return Array.from(node.childNodes);
	}

	// labelText returns an element's text without the text of controls or secret
	// content inside it. A value-bearing control or a secret element has no label
	// text, so aria-labelledby pointing at one cannot read its content. A button
	// keeps its text, which is visible content.
	function labelText(el) {
		if (/^(INPUT|SELECT|TEXTAREA)$/i.test(el.tagName) || isSecretContent(el)) return '';
		const clone = withoutSecrets(el);
		clone.querySelectorAll('input,select,textarea,button').forEach(c => c.remove());
		return clone.textContent.replace(/\s+/g, ' ').trim();
	}

	// controlLabel takes the label from the first of: aria-labelledby, aria-label,
	// intrinsic (a button's own text), label[for=id], a wrapping label,
	// placeholder, name.
	function controlLabel(node, intrinsic) {
		const root = node.getRootNode();
		const byId = id => (root.getElementById && root.getElementById(id)) || document.getElementById(id);
		const labelledBy = (node.getAttribute('aria-labelledby') || '').trim();
		if (labelledBy) {
			const t = labelledBy.split(/\s+/).map(byId).filter(Boolean).map(labelText).filter(Boolean).join(' ');
			if (t) return t;
		}
		const ariaLabel = (node.getAttribute('aria-label') || '').trim();
		if (ariaLabel) return ariaLabel;
		if (intrinsic) return intrinsic;
		if (node.id && root.querySelector) {
			const forLabel = root.querySelector('label[for="' + CSS.escape(node.id) + '"]');
			const t = forLabel ? labelText(forLabel) : '';
			if (t) return t;
		}
		const wrapping = node.closest('label');
		const wrapped = wrapping ? labelText(wrapping) : '';
		if (wrapped) return wrapped;
		const placeholder = (node.getAttribute('placeholder') || '').trim();
		if (placeholder) return placeholder;
		return (node.getAttribute('name') || '').trim();
	}

	function quote(s) {
		return '"' + clean(s).replace(/\\/g, '\\\\').replace(/"/g, '\\"') + '"';
	}

	function token(role, label, value) {
		const v = value === undefined ? '' : ': ' + clean(value).replace(/\s+/g, ' ').trim();
		return ' [' + role + ' ' + quote(label) + v + '] ';
	}

	function isMasked(node) {
		try {
			const style = window.getComputedStyle(node);
			const mask = style.webkitTextSecurity || style.getPropertyValue('-webkit-text-security');
			return !!mask && mask !== 'none';
		} catch(e) {
			return false;
		}
	}

	function isSecret(node, type) {
		if (type === 'password') return true;
		const ac = (node.getAttribute('autocomplete') || '').toLowerCase().split(/\s+/);
		if (ac.some(t => SECRET_AUTOCOMPLETE.has(t))) return true;
		return isMasked(node);
	}

	// isSecretContent reports whether an element's text is secret: a secret textarea,
	// or a masked contenteditable or an element inside one (both properties inherit).
	function isSecretContent(el) {
		if (/^textarea$/i.test(el.tagName)) return isSecret(el, 'textarea');
		return el.isContentEditable && isMasked(el);
	}

	// withoutSecrets returns a clone of node with its secret descendants removed.
	// They are found on the original tree, where computed style is available, and
	// the clone node at the same document-order index is dropped.
	function withoutSecrets(node) {
		const clone = node.cloneNode(true);
		if (!node.isContentEditable && !node.querySelector('textarea,[contenteditable]')) return clone;
		const copies = clone.querySelectorAll('*');
		node.querySelectorAll('*').forEach((d, i) => {
			if (isSecretContent(d)) copies[i].remove();
		});
		return clone;
	}

	// codeText returns the text of a code element without secret content, so a
	// secret textarea or masked contenteditable cannot leak through a surrounding
	// pre or code.
	function codeText(node) {
		return clean(withoutSecrets(node).textContent);
	}

	// preText returns a pre element's code, built from its live descendants so that
	// computed style is available. Text nodes are kept exactly and a br is a
	// newline. A descendant laid out as a block (PRE_LINE_DISPLAYS) starts and ends
	// a line, adding a newline only when the text does not already end with one, so
	// highlighters that put each line in its own block element keep their lines.
	// The break after a block is held until more text comes: a text node that
	// starts with a newline, as in markup with a newline between line elements,
	// supplies it, so the lines are not doubled. Spaces and tabs alone on the line
	// before a block, left by indented markup, are dropped.
	// Buttons (copy buttons), script and style, hidden elements, and secret content
	// contribute nothing. Trailing newlines are dropped.
	function preText(node) {
		// The code is collected in chunks and joined once, and line is the text
		// after the last newline written, so no step reads back the whole output
		// and the walk stays linear in the code's length.
		const chunks = [];
		let line = '';
		let empty = true;
		let pendingBreak = false;
		const append = s => {
			chunks.push(s);
			empty = false;
			const i = s.lastIndexOf('\n');
			line = i < 0 ? line + s : s.slice(i + 1);
		};
		const atLineStart = () => empty || line === '';
		const write = s => {
			if (pendingBreak) {
				pendingBreak = false;
				if (!s.startsWith('\n')) append('\n');
			}
			append(s);
		};
		// dropLine removes the current line's text from the end of the chunks.
		const dropLine = () => {
			let n = line.length;
			while (n > 0) {
				const last = chunks.pop();
				if (last.length > n) { chunks.push(last.slice(0, last.length - n)); n = 0; } else { n -= last.length; }
			}
			line = '';
		};
		const startLine = () => {
			if (pendingBreak) { pendingBreak = false; append('\n'); return; }
			if (line && /^[ \t]+$/.test(line)) dropLine();
			if (!atLineStart()) append('\n');
		};
		const walk = n => {
			for (const k of n.childNodes) {
				if (k.nodeType === Node.TEXT_NODE) { if (k.textContent) write(k.textContent); continue; }
				if (k.nodeType !== Node.ELEMENT_NODE) continue;
				if (PRE_SKIP.has(k.tagName) || isHidden(k) || isSecretContent(k)) continue;
				if (k.tagName === 'BR') { write('\n'); continue; }
				let block = false;
				try { block = PRE_LINE_DISPLAYS.has(window.getComputedStyle(k).display); } catch(e) {}
				if (block) startLine();
				walk(k);
				if (block && !atLineStart()) pendingBreak = true;
			}
		};
		walk(node);
		return clean(chunks.join('').replace(/\n+$/, ''));
	}

	// fenceLanguage returns the language named by a language-<x> or lang-<x> class
	// on a pre or its first code child, or '' when neither names a valid one.
	function fenceLanguage(pre) {
		const code = Array.from(pre.children).find(c => c.tagName === 'CODE');
		for (const el of [pre, code]) {
			if (!el) continue;
			for (const c of el.classList) {
				const m = FENCE_LANGUAGE.exec(c);
				if (m) return m[1];
			}
		}
		return '';
	}

	// secretToken renders a secret control with only whether it holds a value.
	function secretToken(node) {
		return token('password', controlLabel(node), node.value ? 'set' : 'empty');
	}

	function renderInput(node) {
		const type = (node.getAttribute('type') || 'text').toLowerCase();
		if (type === 'hidden') return '';
		if (type === 'checkbox' || type === 'radio') {
			return token(type, controlLabel(node), node.checked ? 'checked' : 'unchecked');
		}
		if (BUTTON_TYPES.has(type)) {
			let own = node.value;
			if (!own && type === 'submit') own = 'Submit';
			if (!own && type === 'reset') own = 'Reset';
			if (type === 'image') own = node.alt || own;
			return token('button', controlLabel(node, (own || '').trim()));
		}
		// Only text-entry controls can be secret: -webkit-text-security inherits, so a
		// checkbox or button inside a masked wrapper keeps its own token.
		if (isSecret(node, type)) return secretToken(node);
		const role = type === 'number' ? 'spinbutton' : 'textbox';
		return token(role, controlLabel(node), node.value);
	}

	function renderSelect(node) {
		const selected = Array.from(node.selectedOptions || []).map(o => (o.label || o.text || '').trim());
		return token('combobox', controlLabel(node), selected.join(', '));
	}

	// oneLine collapses rendered content onto a single line.
	function oneLine(s) {
		return s.replace(/\s*\n\s*/g, ' ').replace(/[ \t]+/g, ' ').trim();
	}

	// editableSecretToken renders a masked contenteditable, a custom secret field,
	// with only whether it holds text.
	function editableSecretToken(node) {
		return token('password', controlLabel(node), node.textContent.trim() ? 'set' : 'empty');
	}

	// cellContent renders a cell element's own content. A form control used as a
	// cell goes through md, so its secret check runs; a masked contenteditable
	// reports only whether it holds text.
	function cellContent(el) {
		if (/^(INPUT|TEXTAREA|SELECT|BUTTON)$/.test(el.tagName)) return md(el);
		if (el.isContentEditable && isMasked(el)) return editableSecretToken(el);
		return kids(el).map(md).join('');
	}

	// renderCell renders a cell unit {el, before, after} on one line: the cell
	// element's content, if it has one, between the loose nodes attached to it.
	// Only the outermost cell escapes pipes: a table nested in it flattens into
	// its text unescaped, so each pipe is escaped once however deep it sits.
	function renderCell(unit) {
		cellDepth++;
		try {
			const t = oneLine([...unit.before.map(md), unit.el ? cellContent(unit.el) : '', ...unit.after.map(md)].join(' '));
			return cellDepth === 1 ? t.replace(/\|/g, '\\|') : t;
		} finally {
			cellDepth--;
		}
	}

	// roleOf returns an element's first role token, lowercased.
	function roleOf(el) {
		return (el.getAttribute('role') || '').trim().split(/\s+/)[0].toLowerCase();
	}

	function isTable(el) {
		return el.tagName === 'TABLE' || ARIA_TABLE_ROLES.has(roleOf(el));
	}

	// ariaParts walks root's children in document order and splits them into the
	// visible descendants that match and the loose nodes around them: text, and
	// elements with no match inside. It does not descend into a match, a hidden or
	// skipped element, or a nested HTML or ARIA table, which is loose. onMatch and
	// onLoose receive each in order. It finds an ARIA table's rows and a row's cells.
	function ariaParts(root, match, onMatch, onLoose) {
		// contains is memoized, so the walk stays linear however deep the wrappers.
		const seen = new Map();
		const contains = node => {
			if (!seen.has(node)) {
				seen.set(node, kids(node).some(k => k.nodeType === Node.ELEMENT_NODE &&
					!SKIP.has(k.tagName.toLowerCase()) && !isTable(k) && !isHidden(k) && (match(k) || contains(k))));
			}
			return seen.get(node);
		};
		const walk = node => {
			for (const k of kids(node)) {
				if (k.nodeType === Node.ELEMENT_NODE) {
					if (SKIP.has(k.tagName.toLowerCase()) || isHidden(k)) continue;
					if (!isTable(k) && match(k)) { onMatch(k); continue; }
					if (!isTable(k) && contains(k)) { walk(k); continue; }
				} else if (k.nodeType !== Node.TEXT_NODE || !k.textContent.trim()) {
					continue;
				}
				onLoose(k);
			}
		};
		walk(root);
	}

	const isAriaRow = el => roleOf(el) === 'row';
	const isAriaCell = el => ARIA_CELL_ROLES.has(roleOf(el));

	// ariaRowCells returns a row's cell units. Loose content in the row joins the
	// cell before it, or the first cell when none comes before it; a row with no
	// cells is one unit holding all its content.
	function ariaRowCells(row) {
		const units = [];
		const leading = [];
		ariaParts(row, isAriaCell, el => units.push({el, before: [], after: []}),
			n => (units.length ? units[units.length - 1].after : leading).push(n));
		if (!units.length) return leading.length ? [{el: null, before: leading, after: []}] : [];
		units[0].before = leading;
		return units;
	}

	// span reads a cell element's column or row span from attr; a missing, zero, or
	// invalid value, or a unit with no cell element, is 1.
	function span(el, attr) {
		const n = el ? parseInt(el.getAttribute(attr), 10) : 1;
		return n >= 1 ? n : 1;
	}

	function isHeaderCell(el) {
		return !!el && (el.tagName === 'TH' || roleOf(el) === 'columnheader' || roleOf(el) === 'rowheader');
	}

	// buildGrid places the visible cell units of rows in a grid at most MAX_COLS
	// wide and MAX_ROWS long. Each position is a cell's origin ({origin: true, text,
	// orig, header, at}, where orig is the rendered text before symbol merging and
	// at lists the columns it fills), a copy made by a column span ({copy: 'col',
	// src}) or a row span ({copy: 'row', src}), or undefined. Spans reaching past
	// the edge are clipped there; rows past MAX_ROWS are dropped and counted in
	// truncated. Only placed cells are rendered.
	function buildGrid(rows, cellsOf, colAttr, rowAttr) {
		const grid = [];
		const carry = [];
		const limit = Math.min(rows.length, MAX_ROWS);
		for (let r = 0; r < limit; r++) {
			const line = [];
			carry.forEach((k, c) => {
				if (k.left > 0) {
					line[c] = {copy: 'row', src: k.src};
					k.left--;
				}
			});
			let col = 0;
			for (const unit of cellsOf(rows[r])) {
				if (unit.el && isHidden(unit.el)) continue;
				while (col < MAX_COLS && line[col] !== undefined) col++;
				if (col >= MAX_COLS) break;
				const colSpan = span(unit.el, colAttr);
				const rowSpan = span(unit.el, rowAttr);
				const text = renderCell(unit);
				const origin = {origin: true, text, orig: text, header: isHeaderCell(unit.el), at: []};
				for (let c = col; c < Math.min(col + colSpan, MAX_COLS); c++) {
					if (line[c] !== undefined) continue;
					line[c] = origin.at.length ? {copy: 'col', src: origin} : origin;
					origin.at.push(c);
					if (rowSpan > 1) carry[c] = {left: rowSpan - 1, src: origin};
				}
				col += colSpan;
			}
			grid.push(line);
		}
		return {grid, truncated: rows.length - limit};
	}

	// positionText is the text a grid position renders: a cell's origin and its
	// column-span copies carry the cell's text, row-span copies and padding are empty.
	function positionText(p) {
		if (!p || p.copy === 'row') return '';
		return p.origin ? p.text : p.src.text;
	}

	// mergeSymbols joins each symbol cell to its neighbour in the same row: $, €,
	// £, and ( prefix the next non-empty cell; ), %, and )% suffix the previous
	// one. The symbol cell becomes empty. Prefixes join right to left and suffixes
	// left to right, so cells "$", "(", "56", ")" become "$(56)". A symbol never
	// passes another period's symbol on the way: a prefix stops at an earlier
	// currency cell, and a suffix at a suffix cell other than the one just before
	// it, so a blank value keeps its symbol in its own column. Header cells
	// neither merge nor take a symbol, so a "%" column header stays a header. A
	// symbol with no neighbour to join stays where it is.
	function mergeSymbols(grid) {
		for (const line of grid) {
			const cells = line.filter(p => p && p.origin);
			for (let i = cells.length - 1; i >= 0; i--) {
				if (cells[i].header || !PREFIX_SYMBOLS.has(cells[i].text)) continue;
				let j = i + 1;
				while (j < cells.length && !cells[j].text && !CURRENCY_SYMBOLS.has(cells[j].orig)) j++;
				if (j < cells.length && cells[j].text && !cells[j].header) {
					cells[j].text = cells[i].text + cells[j].text;
					cells[i].text = '';
				}
			}
			for (let i = 0; i < cells.length; i++) {
				if (cells[i].header || !SUFFIX_SYMBOLS.has(cells[i].text)) continue;
				let j = i - 1;
				while (j >= 0 && !cells[j].text && (j === i - 1 || !SUFFIX_SYMBOLS.has(cells[j].orig))) j--;
				if (j >= 0 && cells[j].text && !cells[j].header) {
					cells[j].text += cells[i].text;
					cells[i].text = '';
				}
			}
		}
	}

	// compactGrid returns the grid's rows as cell text, without the columns and
	// rows that hold nothing. A column survives when a cell filling only that
	// column has text in it. A cell spanning several columns keeps the first of
	// them only when none survives otherwise, so a header over a $ column and a
	// spacer column does not keep those columns alive. Column-span copies in the
	// surviving columns then carry their cell's text.
	function compactGrid(grid) {
		const width = Math.max(0, ...grid.map(line => line.length));
		const keep = new Array(width).fill(false);
		const spanning = [];
		for (const line of grid) {
			for (const p of line) {
				if (!p || !p.origin || !p.text) continue;
				if (p.at.length === 1) keep[p.at[0]] = true;
				else spanning.push(p);
			}
		}
		for (const p of spanning) {
			if (!p.at.some(c => keep[c])) keep[p.at[0]] = true;
		}
		const cols = keep.flatMap((k, c) => k ? [c] : []);
		return grid.filter(line => line.some(p => p && p.origin && p.text))
			.map(line => cols.map(c => positionText(line[c])));
	}

	// truncationNote names the rows a table dropped, or is empty when it dropped none.
	function truncationNote(n) {
		return n ? '[table truncated: ' + n + ' more rows]' : '';
	}

	// renderTable renders a table's visible rows through the grid as a markdown
	// table, or flattened onto one line when the table sits inside a cell. Symbol
	// cells are merged into their neighbours, and empty columns and rows dropped.
	// caption is rendered text from outside the rows, emitted ahead of the table.
	// Column-span copies repeat text, so the markdown stops at MAX_TABLE_CHARS and
	// the rows left out are counted in the truncation row.
	function renderTable(rows, cellsOf, colAttr, rowAttr, caption) {
		const {grid, truncated} = buildGrid(rows.filter(r => !isHidden(r)), cellsOf, colAttr, rowAttr);
		mergeSymbols(grid);
		const head = oneLine(caption || '');
		if (cellDepth > 0) {
			// A table nested in a cell flattens into that cell's text, each cell once.
			const flat = grid.map(line => line.filter(p => p && p.origin && p.text).map(p => p.text).join(' ')).filter(Boolean);
			if (head) flat.unshift(head);
			if (truncated) flat.push(truncationNote(truncated));
			return flat.length ? ' ' + flat.join(' ') + ' ' : '';
		}
		const lines = compactGrid(grid);
		let out = '\n\n' + (head ? head + '\n\n' : '');
		if (!lines.length) return truncated ? out + truncationNote(truncated) + '\n\n' : (head ? out : '');
		const row = cells => '| ' + cells.join(' | ') + ' |\n';
		let dropped = truncated;
		for (let i = 0; i < lines.length; i++) {
			const text = row(lines[i]) + (i === 0 ? row(lines[i].map(() => '---')) : '');
			if (i > 0 && out.length + text.length > MAX_TABLE_CHARS) {
				dropped += lines.length - i;
				break;
			}
			out += text;
		}
		if (dropped) out += row([truncationNote(dropped), ...Array(lines[0].length - 1).fill('')]);
		return out + '\n';
	}

	// renderHTMLTable renders the rows of an HTML table, or of one of its sections.
	function renderHTMLTable(rows) {
		return renderTable(rows, r => Array.from(r.cells, el => ({el, before: [], after: []})), 'colspan', 'rowspan');
	}

	// renderRoot renders the extraction root. A table part there is what the caller
	// asked for, so it renders instead of being dropped as a stray: a cell as block
	// content, a row as a one-row table, and a section as a table of its rows.
	// Anything else, and a hidden or masked part, renders through md.
	function renderRoot(node) {
		const tag = node.nodeType === Node.ELEMENT_NODE ? node.tagName.toLowerCase() : '';
		if (!/^(td|th|tr|thead|tbody|tfoot)$/.test(tag) || isHidden(node) || (node.isContentEditable && isMasked(node))) {
			return md(node);
		}
		if (tag === 'td' || tag === 'th') return kids(node).map(md).join('');
		return renderHTMLTable(tag === 'tr' ? [node] : Array.from(node.rows));
	}

	// emphasis renders an em, i, strong, or b element between marker pairs. Its
	// text nodes escape * while it renders. Content with no letter or digit, such
	// as a lone * in a Python signature, is emitted without markers. Inside other
	// emphasis it keeps the escapes, so the outer markers cannot close early.
	// Outside, it renders once more with emDepth at 0, so its text carries no
	// escapes and inline code keeps its own text. Emphasis inside that second
	// render has no letter or digit either, so it adds no markers and does not
	// render again: each node renders at most twice.
	function emphasis(node, marker) {
		const content = () => kids(node).map(md).join('').trim();
		if (plainEm) return content();
		let t;
		emDepth++;
		try {
			t = content();
		} finally {
			emDepth--;
		}
		if (!t) return '';
		if (/[\p{L}\p{N}]/u.test(t)) return marker + t + marker;
		if (emDepth) return t;
		plainEm = true;
		try {
			return content();
		} finally {
			plainEm = false;
		}
	}

	// texOf returns a math element's TeX on one line: the text of a descendant
	// TeX annotation, or else its alttext; '' when it has neither.
	function texOf(node) {
		const ann = Array.from(node.getElementsByTagName('annotation')).find(a => a.getAttribute('encoding') === TEX_ENCODING);
		let tex = ann ? ann.textContent : '';
		if (!tex.trim()) tex = node.getAttribute('alttext') || '';
		return clean(tex).replace(/\s*[\r\n]+\s*/g, ' ').trim();
	}

	function md(node) {
		if (node.nodeType === Node.TEXT_NODE) {
			const t = clean(node.textContent).replace(/[ \t]+/g, ' ');
			return emDepth ? t.replace(/\*/g, '\\*') : t;
		}
		if (node.nodeType !== Node.ELEMENT_NODE) return '';

		const tag = node.tagName.toLowerCase();
		if (SKIP.has(tag)) return '';
		if (isHidden(node)) return '';
		// A masked contenteditable is a custom secret field: report only whether it
		// holds text, without walking its children.
		if (node.isContentEditable && isMasked(node)) return editableSecretToken(node);
		// An ARIA table renders through the same grid as <table>, with its content
		// outside rows, such as a caption or toolbar, ahead of it. One without rows
		// holding cells renders as an ordinary element, so its text is not lost.
		if (tag !== 'table' && ARIA_TABLE_ROLES.has(roleOf(node))) {
			const rows = [];
			const loose = [];
			ariaParts(node, isAriaRow, r => rows.push(r), n => loose.push(n));
			const cells = new Map(rows.map(r => [r, ariaRowCells(r)]));
			if (rows.some(r => cells.get(r).some(u => u.el))) {
				return renderTable(rows, r => cells.get(r), 'aria-colspan', 'aria-rowspan', loose.map(md).join(''));
			}
		}

		const inner = () => kids(node).map(md).join('');
		// generic renders an element with no case of its own: its content, on lines
		// of its own when it is laid out as a block.
		const generic = () => {
			const content = inner();
			try {
				const display = window.getComputedStyle(node).display;
				if (display === 'block' || display === 'flex' || display === 'grid') {
					return '\n' + content + '\n';
				}
			} catch(e) {}
			return content;
		};

		switch(tag) {
		case 'input': return renderInput(node);
		case 'textarea':
			return isSecret(node, 'textarea') ? secretToken(node) : token('textbox', controlLabel(node), node.value);
		case 'select': return renderSelect(node);
		case 'button': return token('button', controlLabel(node, node.textContent.replace(/\s+/g, ' ').trim()));
		case 'iframe': {
			// A srcdoc document replaces the src one, so src is not the frame's address.
			const src = node.hasAttribute('srcdoc') ? '' : resolveURL(node.getAttribute('src'), node.src);
			const title = (node.getAttribute('title') || '').trim();
			return src && !FRAME_NO_ADDRESS.test(src) ? token('iframe', title, src) : token('iframe', title);
		}
		case 'h1': case 'h2': case 'h3': case 'h4': case 'h5': case 'h6': {
			const t = oneLine(inner());
			return t ? '\n\n' + '#'.repeat(+tag[1]) + ' ' + t + '\n\n' : '';
		}
		case 'p': {
			const t = inner().trim();
			return t ? '\n\n' + t + '\n\n' : '';
		}
		case 'br': return '\n';
		case 'hr': return '\n\n---\n\n';
		case 'strong': case 'b': return emphasis(node, '**');
		case 'em': case 'i': return emphasis(node, '*');
		case 'sup': case 'sub': {
			// A citation marker is a linked sup; it renders as plain content.
			if (node.querySelector('a')) return generic();
			const t = oneLine(inner());
			if (!t) return '';
			return (tag === 'sup' ? '^' : '_') + (/\s/.test(t) ? '(' + t + ')' : t);
		}
		case 'math': {
			const tex = texOf(node);
			if (!tex) return generic();
			return node.getAttribute('display') === 'block' ? '\n$' + tex + '$\n' : '$' + tex + '$';
		}
		case 'a': {
			const href = resolveURL(node.getAttribute('href'), node.href);
			const fragment = samePageFragment(node);
			const usable = !!href && !/^javascript:/i.test(href);
			let t = inner().trim();
			// An anchor with no text, such as an overlay over a headline card, is
			// labelled by its aria-label or title when it leads to another document.
			if (!t && usable && !fragment) {
				const label = (node.getAttribute('aria-label') || '').trim() || (node.getAttribute('title') || '').trim();
				t = clean(label).replace(/\s+/g, ' ').trim();
				if (emDepth) t = t.replace(/\*/g, '\\*');
			}
			if (!t) return '';
			if (fragment) return '[' + t + '](' + fragment + ')';
			if (!usable) return t;
			return '[' + t + '](' + href + ')';
		}
		case 'img': {
			const alt = clean(node.alt || node.getAttribute('aria-label') || '');
			if (!alt) return '';
			const src = resolveURL(node.getAttribute('src'), node.currentSrc || node.src);
			// Inline image data carries no address an agent can use.
			return src && !INLINE_DATA.test(src) ? '![' + alt + '](' + src + ')' : alt;
		}
		case 'code': {
			if (node.parentElement && node.parentElement.tagName.toLowerCase() === 'pre') {
				return codeText(node);
			}
			const t = codeText(node);
			return t ? BT + t + BT : '';
		}
		case 'pre': {
			const t = preText(node);
			if (!t) return '';
			return '\n\n' + CODE_OPEN + BT.repeat(3) + fenceLanguage(node) + '\n' + t + '\n' + BT.repeat(3) + CODE_CLOSE + '\n\n';
		}
		case 'blockquote': {
			const t = inner().trim();
			return t ? '\n\n' + t.split('\n').map(l => '> ' + l).join('\n') + '\n\n' : '';
		}
		case 'ul': case 'ol':
			return '\n\n' + inner() + '\n';
		case 'li': {
			const parent = node.parentElement;
			const ordered = parent && parent.tagName.toLowerCase() === 'ol';
			const t = inner().trim();
			if (!t) return '';
			let marker = '- ';
			if (ordered) {
				marker = (Array.from(parent.children).filter(c => c.tagName === 'LI').indexOf(node) + 1) + '. ';
			}
			// Indent continuation lines to the item's content column, so a code block
			// inside the item stays part of it. The tidy pass trims prose lines, so only
			// code keeps the indent.
			const pad = ' '.repeat(marker.length);
			return marker + t.split('\n').map((l, k) => k ? pad + l : l).join('\n') + '\n';
		}
		case 'table':
			return renderHTMLTable(Array.from(node.rows));
		case 'thead': case 'tbody': case 'tfoot': case 'tr': case 'th': case 'td':
			// Table parts render through their table; one met on its own below the
			// extraction root is a stray and renders nothing.
			return '';
		default:
			return generic();
		}
	}

	// Tidy whitespace outside code blocks: collapse runs of spaces and trim each
	// line, so whitespace-only lines collapse with the surrounding blank lines. Code
	// blocks are the sentinel-delimited segments and keep their text as written. A
	// prose line that continues into or out of a code block is not trimmed on that
	// side. The line just before a code block can only hold a wrapper prefix (a list
	// marker, a list item's continuation indent, "> ", or a mix of them), because pre
	// emits a blank line before its sentinel, so that prefix is kept as is. Runs of
	// blank quote lines collapse like runs of blank lines.
	const parts = renderRoot(el).split(/(\u0000[^\u0000\u0001]*\u0001)/);
	const text = parts.map((part, i) => {
		if (i % 2 === 1) return part.slice(1, -1);
		const lines = part.split('\n');
		const last = lines.length - 1;
		const beforeCode = i < parts.length - 1;
		const tidied = lines.map((line, j) => {
			if (j === last && beforeCode) {
				const indent = line.match(/^(?:[ \t]*>[ \t]?)*[ \t]*/)[0];
				return indent + line.slice(indent.length).replace(/[ \t]+/g, ' ');
			}
			line = line.replace(/[ \t]+/g, ' ');
			if (j > 0 || i === 0) line = line.trimStart();
			if (j < last || i === parts.length - 1) line = line.trimEnd();
			return line;
		}).join('\n');
		return tidied.replace(/\n{3,}/g, '\n\n').replace(/^(>(?: >)*)(?:\n\1)+$/gm, '$1').replace(SENTINELS, '');
	}).join('').trim();
	return text;
}`

// GetHTMLTool returns the get_html MCP tool definition.
func GetHTMLTool() mcp.Tool {
	return mcp.NewTool("get_html",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Return the HTML of the page, or of the first element a selector matches (innerHTML, or outerHTML with outer). "+
			"Use it when markup or attributes matter"+errors.ToolClause("extract_text", "; extract_text is far shorter for reading content")+". "+
			"Output over the response budget is cut, and the rest is read with offset; without a selector, a PDF shown in the browser's viewer returns [-32004]"+
			errors.ToolClause("fetch", " pointing to fetch")+transitCapClause+". "+
			"The last content block is the source block, a JSON object saying which page was read: url, title, httpStatus (the response status of the document the page shows, omitted when it had none), fetchedAt, totalChars and contentHash of the full HTML read, suspectedBlock, a reason given only when the page looks like a bot challenge or block page, and challenge with it ("+challengeDescription+"), matchedElements, given only when the selector matched more than one element, of which only the first is read, and truncated, true only when the HTML was longer than the server reads."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Element whose HTML to return (default: the entire page); the first match is used. "+selectorSyntaxDescription),
		),
		mcp.WithBoolean("outer",
			mcp.Description("Return outerHTML instead of innerHTML (default: false)"),
		),
		mcp.WithNumber("maxChars",
			mcp.Description("Maximum characters to return (default and upper bound: the server's response budget)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Character offset to start from, for reading the next slice of truncated output (default: 0)"),
		),
	)
}

// GetHTMLHandler returns the handler function for get_html.
func GetHTMLHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "get_html")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "get_html")
			return requiredParamResult("sessionId"), nil
		}

		maxChars, offset, err := textPageParams(args, responseConfig.budget())
		if err != nil {
			return errorResult(err), nil
		}

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "get_html", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "get_html", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		selector := req.GetString("selector", "")

		// Check the whole page for block-page markers before reading it
		status := shownStatus(sess, page, nil)
		block := checkShownPage(ctx, sess, page, status)

		// A PDF in the viewer has no markup worth reading. A document with
		// no body, such as XML, still has its markup, so it is read.
		if selector == "" {
			if result, ok := nonHTMLDocumentResult(ctx, page, false); ok {
				return result, nil
			}
		}

		// Check outer parameter
		outer := false
		if outerVal, ok := args["outer"]; ok && outerVal != nil {
			if outerBool, ok := outerVal.(bool); ok {
				outer = outerBool
			}
		}

		// The page returns at most the transit cap of the HTML.
		transitCap := textTransitCap(responseConfig.budget())
		read := func() (any, error) { return page.Evaluate(pageHTMLJS, transitCap) }
		matched := 0
		if selector != "" {
			element, count, err := firstMatchCounted(page, selector, PlaywrightTimeoutFromContext(ctx))
			if err != nil {
				return errorResult(err), nil
			}
			defer element.Dispose()
			matched = count
			read = func() (any, error) {
				return element.Evaluate(elementHTMLJS, map[string]any{"cap": transitCap, "outer": outer})
			}
		}

		result, err := callWithContext(ctx, read)
		if err != nil {
			if ctxErr := HandleContextError(ctx, "reading the page"); ctxErr != nil {
				return errorResult(ctxErr), nil
			}
			return internalErrorResult("Failed to get HTML: %v", err), nil
		}
		html, cut, err := readBounded(result, "get_html", sessionID)
		if err != nil {
			if stderrors.Is(err, errPageAltered) {
				return errorResult(err), nil
			}
			return internalErrorResult("Failed to get HTML: %v", err), nil
		}

		// The source block goes last, after any pagination notice.
		src := newSourceBlock(page, html, status, block)
		src.Truncated = cut
		if matched > 1 {
			src.MatchedElements = matched
		}
		return withSourceBlock(readTextPageResult(html, offset, maxChars, cut), src), nil
	}
}

// pageHTMLJS returns the page's HTML as Playwright's page.Content builds it,
// the doctype followed by the document element's outerHTML, through the
// bounded return, cut to the transit cap it receives as its argument.
var pageHTMLJS = boundedScript("(cap)", `(() => {
		let html = '';
		if (document.doctype) html = new XMLSerializer().serializeToString(document.doctype);
		if (document.documentElement) html += document.documentElement.outerHTML;
		return html;
	})()`)

// elementHTMLJS returns the element's innerHTML, or its outerHTML when outer is
// set, through the bounded return, cut to cap.
var elementHTMLJS = boundedScript("(el, {cap, outer})", "outer ? el.outerHTML : el.innerHTML")

// EvaluateTool returns the evaluate MCP tool definition.
func EvaluateTool() mcp.Tool {
	return mcp.NewTool("evaluate",
		pageActionHints.option(),
		timeoutParam(TimeoutScript),
		mcp.WithDescription("Run a JavaScript expression in the page and return its result as JSON written by the page's JSON.stringify (undefined, NaN, and Infinity as null, a Date as its ISO string, a DOM node as {}); a value JSON cannot hold, such as a BigInt or a cyclic object, returns [-32602]. "+
			"Use it as a last resort, when no other tool can do what you need"+evaluateReadersClause()+". "+
			"The expression can change the page, and a result over the response budget is cut, not paged; "+
			"a syntax or reference error in the expression returns [-32602], any other error it throws returns [-32603], and running past the timeout returns [-32003]. "+
			"A page can alter the result."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("expression",
			mcp.Required(),
			mcp.Description("JavaScript expression to evaluate"),
		),
		mcp.WithNumber("maxChars",
			mcp.Description("Maximum characters of result JSON to return (default and upper bound: the server's response budget). Output over the limit is cut, not paged"),
		),
	)
}

// EvaluateHandler returns the handler function for evaluate.
func EvaluateHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "evaluate")

		// Apply timeout with script category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutScript, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "evaluate")
			return requiredParamResult("sessionId"), nil
		}

		// Parse and validate expression argument
		expression := req.GetString("expression", "")
		if expression == "" {
			slog.Error("missing required expression", "tool", "evaluate", "sessionID", session.LogID(sessionID))
			return requiredParamResult("expression"), nil
		}

		maxChars, err := maxCharsParam(args, responseConfig.budget())
		if err != nil {
			return errorResult(err), nil
		}

		slog.Debug("evaluating expression", "tool", "evaluate", "sessionID", session.LogID(sessionID))

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "evaluate", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "evaluate", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		// page.Evaluate takes no timeout in playwright-go, so it runs through
		// callWithContext, bounded by ctx. On cancellation the evaluation runs
		// on until Playwright returns or the page closes. The page writes the
		// result as JSON itself and returns at most twice maxChars UTF-16 code
		// units of it, which always hold maxChars characters, through the
		// bounded return.
		value, evalErr := callWithContext(ctx, func() (any, error) {
			return page.Evaluate(evaluateJS, map[string]any{
				"expression": normalizeExpression(expression),
				"cap":        2 * maxChars,
			})
		})
		if stderrors.Is(evalErr, context.DeadlineExceeded) || stderrors.Is(evalErr, context.Canceled) {
			slog.Warn("evaluate returning due to context cancellation; Playwright call still running",
				"tool", "evaluate", "sessionID", session.LogID(sessionID), "error", evalErr)
			return errorResult(errors.WrapTimeoutError("evaluate", 0, evalErr)), nil
		}
		if evalErr != nil {
			return evaluateErrorResult(evalErr, sessionID), nil
		}
		if s, ok := value.(string); ok {
			if rest, rejected := strings.CutPrefix(s, evaluateRejectedPrefix); rejected {
				err := decodeThrown(rest)
				if stderrors.Is(err, errPageAltered) {
					return errorResult(err), nil
				}
				slog.Debug("result cannot be written as JSON", "tool", "evaluate", "sessionID", session.LogID(sessionID), "error", err)
				return paramErrorResult("expression", "the result cannot be written as JSON: "+err.Error()), nil
			}
		}

		resultJSON, cut, err := readBounded(value, "evaluate", sessionID)
		if err != nil {
			if stderrors.Is(err, errPageAltered) {
				return errorResult(err), nil
			}
			var thrown *pageThrownError
			if stderrors.As(err, &thrown) {
				return evaluateErrorResult(thrown, sessionID), nil
			}
			return internalErrorResult("Failed to read the result: %v", err), nil
		}
		if cut || utf8.RuneCountInString(resultJSON) > maxChars {
			return pagedResult(runeSlice(resultJSON, 0, maxChars), evaluateTruncatedNotice), nil
		}
		return mcp.NewToolResultText(resultJSON), nil
	}
}

// evaluateErrorResult is the result for err, an error the expression threw in
// the page or one Playwright reported: [-32602] on expression for a syntax or
// reference error, and [-32603] otherwise.
func evaluateErrorResult(err error, sessionID string) *mcp.CallToolResult {
	errStr := err.Error()
	if strings.Contains(errStr, "SyntaxError") || strings.Contains(errStr, "ReferenceError") {
		slog.Error("JavaScript error", "tool", "evaluate", "sessionID", session.LogID(sessionID), "error", cutErrorText(errStr))
		return paramErrorResult("expression", "JavaScript error: "+errStr)
	}
	slog.Error("failed to evaluate expression", "tool", "evaluate", "sessionID", session.LogID(sessionID), "error", cutErrorText(errStr))
	return internalErrorResult("Failed to evaluate expression: %s", errStr)
}

// evaluateRejectedPrefix starts what evaluateJS returns in place of the
// bounded result JSON when JSON.stringify rejects the result: the prefix
// followed by the bounded return of its error message, cut to
// maxThrownChars.
const evaluateRejectedPrefix = "#"

// evaluateJS runs an evaluate call's expression as Playwright's page.Evaluate
// does and writes its result as JSON in the page. Its argument is
// {expression, cap}, the expression already normalized by
// normalizeExpression. It runs the expression with indirect eval before any
// await, as a page whose CSP forbids eval still allows, calls the result when
// it is a function, and awaits it. The result is written with JSON.stringify,
// undefined (and a function or symbol) as null; a value JSON.stringify rejects,
// such as a BigInt, a cycle, or text over the engine's string limit, gives
// evaluateRejectedPrefix and the error message instead, and an error the
// expression throws or rejects with is returned through thrownReturnJS. The
// result text goes through the bounded return, cut to cap.
const evaluateJS = `async ({expression, cap}) => {
	try {
		let result = (0, eval)(expression);
		if (typeof result === 'function') result = result();
		result = await result;
		let text;
		try {
			text = JSON.stringify(result);
		} catch (e) {
			return (` + errorReturnJS + `)(e, '` + evaluateRejectedPrefix + `');
		}
		if (text === undefined) text = 'null';
		return (` + boundedReturnJS + `)(text, cap, false);
	} catch (e) {
		return (` + thrownReturnJS + `)(e);
	}
}`

// jsSpaceClass is a regular expression class of the characters isJSSpace
// accepts, the ones \s matches in JavaScript.
const jsSpaceClass = `[\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`

// functionExpression matches an expression that starts a function
// declaration, as Playwright's /^(async)?\s*function(\s|\()/ does, which
// normalizeExpression wraps in parentheses so that it evaluates to the
// function.
var functionExpression = regexp.MustCompile(`^(async)?` + jsSpaceClass + `*function(` + jsSpaceClass + `|\()`)

// normalizeExpression prepares an evaluate expression as Playwright does: it
// trims JavaScript white space (isJSSpace, the set String.prototype.trim
// removes) and wraps a function declaration in
// parentheses.
func normalizeExpression(expression string) string {
	expression = strings.TrimFunc(expression, isJSSpace)
	if functionExpression.MatchString(expression) {
		expression = "(" + expression + ")"
	}
	return expression
}

// ElementInfo represents information about a DOM element.
type ElementInfo struct {
	Tag         string            `json:"tag"`
	Attributes  map[string]string `json:"attributes,omitempty"`
	Text        string            `json:"text,omitempty"`
	BoundingBox *BoundingBox      `json:"boundingBox,omitempty"`
}

// BoundingBox represents the bounding box of an element.
type BoundingBox struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// QuerySelectorTool returns the query_selector MCP tool definition.
func QuerySelectorTool() mcp.Tool {
	return mcp.NewTool("query_selector",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Return the tag, attributes, text (first 500 characters), and bounding box of the first element a selector matches, or of every match with all. "+
			"Use it to inspect particular elements' attributes or positions"+
			wrapClause("; use ", joinClauses(", or ",
				errors.ToolClause("get_accessibility_tree", "get_accessibility_tree to find elements to act on"),
				errors.ToolClause("extract_text", "extract_text to read content"),
			), "")+". "+
			"Without all, a selector matching nothing fails at once with [-32002]. "+
			"The second content block says which page was read: url, title, httpStatus (the response status of the document the page shows, omitted when it had none), and suspectedBlock, a reason given only when the page looks like a bot challenge or block page, and challenge with it ("+challengeDescription+"); with all, it also holds the pagination fields."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Required(),
			mcp.Description("Elements to describe; without all, the first match. "+selectorSyntaxDescription),
		),
		mcp.WithBoolean("all",
			mcp.Description("Return all matching elements (default: false, first match only)"),
		),
		mcp.WithNumber("limit",
			mcp.Description("With all: maximum number of elements to return (default: 50)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("With all: number of matching elements to skip (default: 0). Continue with offset + returned from the second content block while hasMore is true; fewer than limit items may be returned when the response budget is reached"),
		),
	)
}

// QuerySelectorHandler returns the handler function for query_selector.
func QuerySelectorHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "query_selector")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "query_selector")
			return requiredParamResult("sessionId"), nil
		}

		// Parse and validate selector argument
		selector := req.GetString("selector", "")
		if selector == "" {
			slog.Error("missing required selector", "tool", "query_selector", "sessionID", session.LogID(sessionID))
			return requiredParamResult("selector"), nil
		}

		limit, offset, err := listPageParams(args)
		if err != nil {
			return errorResult(err), nil
		}

		slog.Debug("querying selector", "tool", "query_selector", "sessionID", session.LogID(sessionID), "selector", selector)

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "query_selector", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "query_selector", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		// Check if all parameter is set
		all := false
		if allVal, ok := args["all"]; ok && allVal != nil {
			if allBool, ok := allVal.(bool); ok {
				all = allBool
			}
		}

		if all {
			// Query all matching elements
			elements, err := page.Locator(selector).ElementHandles()
			if err != nil {
				if paramErr := selectorSyntaxError(err, selector); paramErr != nil {
					return errorResult(paramErr), nil
				}
				return internalErrorResult("Failed to query elements: %v", err), nil
			}
			defer func() {
				for _, elem := range elements {
					_ = elem.Dispose()
				}
			}()

			infos := make([]ElementInfo, 0, len(elements))
			for i, elem := range elements {
				info, err := extractElementInfo(elem)
				if err != nil {
					slog.Warn("Skipping element in QuerySelectorAll due to extraction error",
						"selector", selector,
						"elementIndex", i,
						"error", err)
					continue
				}
				infos = append(infos, *info)
			}

			result, err := paginateItems(infos, offset, limit, responseConfig.budget(), false)
			if err != nil {
				return internalErrorResult("Failed to serialize element info: %v", err), nil
			}
			result, err = withPageListMeta(result, readPageRef(ctx, sess, page), false)
			if err != nil {
				return internalErrorResult("Failed to serialize element info: %v", err), nil
			}
			return result, nil
		}

		// Query single element
		element, err := firstMatch(page, selector, PlaywrightTimeoutFromContext(ctx))
		if err != nil {
			return errorResult(err), nil
		}
		defer element.Dispose()

		info, err := extractElementInfo(element)
		if err != nil {
			return internalErrorResult("Failed to extract element info: %v", err), nil
		}

		jsonBytes, err := json.Marshal(info)
		if err != nil {
			return internalErrorResult("Failed to serialize element info: %v", err), nil
		}
		if budget := responseConfig.budget(); utf8.RuneCount(jsonBytes) > budget {
			// Cut long attribute values and text so the single object fits the budget.
			if jsonBytes, err = cutItemToBudget(jsonBytes, budget); err != nil {
				return internalErrorResult("Failed to serialize element info: %v", err), nil
			}
		}

		return withPageRef(mcp.NewToolResultText(string(jsonBytes)), readPageRef(ctx, sess, page)), nil
	}
}

// readPageRef describes the page a list or element result was read from,
// checking it for block-page markers within ctx.
func readPageRef(ctx context.Context, sess *session.BrowserSession, page playwright.Page) pageRef {
	status := shownStatus(sess, page, nil)
	return newPageRef(page, status, checkShownPage(ctx, sess, page, status))
}

// extractElementInfo extracts information from a DOM element.
func extractElementInfo(element playwright.ElementHandle) (*ElementInfo, error) {
	// Get element tag name and attributes via JavaScript
	result, err := element.Evaluate(`el => ({
		tag: el.tagName.toLowerCase(),
		attributes: Object.fromEntries([...el.attributes].map(a => [a.name, a.value])),
		text: el.textContent.trim().substring(0, 500)
	})`, nil)
	if err != nil {
		return nil, err
	}

	data, ok := result.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("unexpected result type")
	}

	// The page's world runs this script, so a page can make any field
	// anything; each is read with a two-value assertion.
	tag, ok := data["tag"].(string)
	if !ok {
		return nil, fmt.Errorf("unexpected element tag of type %T", data["tag"])
	}
	info := &ElementInfo{Tag: tag}

	if attrs, ok := data["attributes"].(map[string]interface{}); ok && len(attrs) > 0 {
		info.Attributes = make(map[string]string)
		for k, v := range attrs {
			if s, ok := v.(string); ok {
				info.Attributes[k] = s
			}
		}
	}

	if text, ok := data["text"].(string); ok && text != "" {
		info.Text = text
	}

	// Get bounding box
	box, err := element.BoundingBox()
	if err == nil && box != nil {
		info.BoundingBox = &BoundingBox{
			X:      box.X,
			Y:      box.Y,
			Width:  box.Width,
			Height: box.Height,
		}
	}

	return info, nil
}

// snapshotRefsDescription explains element refs in one sentence; tool
// descriptions that return or accept refs share it.
func snapshotRefsDescription() string {
	return "Each element carries a ref such as [ref=e3] ([ref=f1e2] inside an iframe or a document loaded after the first)" +
		wrapClause(" to pass as the ref argument of ", toolList("or", "click", "type", "fill", "select_option", "hover", "press_key", "wait_for", "scroll", "mouse_click", "mouse_move", "mouse_drag"), "") +
		"; refs stay the same while the document is unchanged " +
		"and go stale when the page navigates, failing at once with 'Stale element ref', so take a new snapshot."
}

// GetAccessibilityTreeTool returns the get_accessibility_tree MCP tool definition.
func GetAccessibilityTreeTool() mcp.Tool {
	return mcp.NewTool("get_accessibility_tree",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Get an ARIA snapshot of the page: a compact YAML tree of roles, accessible names, states such as [checked], and form values (password values show as •••), "+
			"leaving out content hidden with display:none or visibility:hidden but keeping on-screen aria-hidden content. "+
			"Use it to find elements to act on"+
			wrapClause("; use ", joinClauses(", and ",
				errors.ToolClause("extract_text", "extract_text to read the page's content"),
				errors.ToolClause("screenshot", "screenshot when visuals matter"),
			), "")+". "+
			snapshotRefsDescription()+" "+
			"Output over the response budget is cut and read with offset, a PDF shown in the browser's viewer returns [-32004]"+errors.ToolClause("fetch", " pointing to fetch")+" when no selector is given, and the last content block is the source block, a JSON object saying which page was read: url, title, httpStatus (the response status of the document the page shows, omitted when it had none), fetchedAt, totalChars and contentHash of the full snapshot, and suspectedBlock, a reason given only when the page looks like a bot challenge or block page, and challenge with it ("+challengeDescription+")."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to snapshot instead of the whole page; it must match exactly one element. "+selectorSyntaxDescription),
		),
		mcp.WithNumber("depth",
			mcp.Description("Maximum depth of the tree (default: unlimited)"),
		),
		mcp.WithNumber("maxChars",
			mcp.Description("Maximum characters to return (default and upper bound: the server's response budget)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Character offset to start from, for reading the next slice of truncated output (default: 0)"),
		),
	)
}

// GetAccessibilityTreeHandler returns the handler function for get_accessibility_tree.
func GetAccessibilityTreeHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "get_accessibility_tree")

		// Apply timeout with default category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "get_accessibility_tree")
			return requiredParamResult("sessionId"), nil
		}

		maxChars, offset, err := textPageParams(args, responseConfig.budget())
		if err != nil {
			return errorResult(err), nil
		}
		depth, err := intParam(args, "depth", 0, 1)
		if err != nil {
			return errorResult(err), nil
		}

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "get_accessibility_tree", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "get_accessibility_tree", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		selector := req.GetString("selector", "")

		// Check the whole page for block-page markers before the snapshot
		status := shownStatus(sess, page, nil)
		block := checkShownPage(ctx, sess, page, status)

		// A PDF in the viewer has no tree worth reading. An empty snapshot
		// of any other document already says so below.
		if selector == "" {
			if result, ok := nonHTMLDocumentResult(ctx, page, false); ok {
				return result, nil
			}
		}

		snapshot, err := takeSnapshot(page, selector, depth, PlaywrightTimeoutFromContext(ctx))
		if err != nil {
			if ctxErr := HandleContextError(ctx, "get_accessibility_tree"); ctxErr != nil {
				return errorResult(ctxErr), nil
			}
			slog.Error("failed to get accessibility snapshot", "tool", "get_accessibility_tree", "sessionID", session.LogID(sessionID), "error", err)
			return errorResult(err), nil
		}

		result := mcp.NewToolResultText("No accessible elements found.")
		if strings.TrimSpace(snapshot) != "" || offset != 0 {
			result = textPageResult(snapshot, offset, maxChars)
		}
		// The source block goes last, after any pagination notice.
		return withSourceBlock(result, newSourceBlock(page, snapshot, status, block)), nil
	}
}

// LinkInfo represents information about a hyperlink on the page.
type LinkInfo struct {
	ID    string `json:"id,omitempty"`
	Href  string `json:"href"`
	Label string `json:"label"`
}

// GetLinksTool returns the get_links MCP tool definition.
func GetLinksTool() mcp.Tool {
	return mcp.NewTool("get_links",
		pageChangeHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Return the page's visible hyperlinks as a JSON array of href, label (the link's visible text, else its aria-label, title, or image alt), and id, optionally navigating to url first, "+
			toolClauseOr("navigate", "as navigate does and under the same URL rules", "under these URL rules")+": another scheme than http, https, or data:, or a private network address the server refuses, returns [-32602]. "+
			"Links under display: none or visibility: hidden, javascript: links, links with an empty href or one that does not parse, and repeats of an earlier link's href and label are left out; selector keeps the links inside one part of the page and filter those whose address or label contains a string"+
			errors.ToolClause("extract_text", ", and extract_text shows links in the context of their text")+". "+
			"The second content block holds the pagination fields, which count the narrowed list, and says which page the links came from: url, title, httpStatus (the response status of the document the page shows, omitted when it had none), and suspectedBlock, a reason given only when the page looks like a bot challenge or block page, and challenge with it ("+challengeDescription+"); an error page is listed, not refused. "+
			"A page whose links pass 1048576 characters of JSON (twice the response budget when that is larger) is listed only up to there, and the second block then says truncated: true and counts the links read."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("url",
			mcp.Description("Optional URL to navigate to before extracting links: "+browserURLParamDescription),
		),
		mcp.WithString("waitUntil",
			mcp.Enum("load", "domcontentloaded", "networkidle"),
			mcp.Description("Wait condition for navigation (default: load)"),
		),
		mcp.WithString("selector",
			mcp.Description("List only the links inside this element, such as a results container like #results or main (default: the whole page). "+
				"The first match is used, and a selector that matches nothing returns [-32002] at once. "+selectorSyntaxDescription),
		),
		mcp.WithString("filter",
			mcp.Description("List only links whose href or label contains this text, ignoring case, such as .pdf"),
		),
		mcp.WithNumber("limit",
			mcp.Description("Maximum number of links to return (default: 50)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Number of links to skip (default: 0). Continue with offset + returned from the second content block while hasMore is true; fewer than limit items may be returned when the response budget is reached"),
		),
	)
}

// GetLinksHandler returns the handler function for get_links.
// policy decides which URLs it may load; nil applies the scheme rules only.
func GetLinksHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig, policy *URLPolicy) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "get_links")

		// Apply timeout with navigation category (may include navigation)
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "get_links")
			return requiredParamResult("sessionId"), nil
		}

		limit, offset, err := listPageParams(args)
		if err != nil {
			return errorResult(err), nil
		}
		opts, err := buildGotoOptions(args)
		if err != nil {
			return errorResult(err), nil
		}

		// The URL, when given, is checked before the session is touched.
		url := req.GetString("url", "")
		if url != "" {
			if _, err := policy.checkURL(ctx, url, useBrowser); err != nil {
				slog.Debug("url refused", "tool", "get_links", "sessionID", session.LogID(sessionID), "error", err)
				return errorResult(err), nil
			}
		}

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "get_links", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Get the active page from the session
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "get_links", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		// If url param provided, navigate first. An error page is not refused:
		// its status goes in the second block and its links are listed.
		var resp playwright.Response
		if url != "" {
			// As in navigate: a refused navigation the browser has not
			// finished would interrupt this one, and one this call makes is
			// finished before it returns. The wait comes out of the call's
			// time, so the navigation gets what is left.
			sess.AwaitRefusedNavigation(ctx, page)
			opts.Timeout = navigationTimeout(ctx, opts.Timeout)
			sess.TakeRefusedNavigation(page)
			if resp, err = page.Goto(url, opts); err != nil {
				sess.AwaitRefusedNavigation(ctx, page)
				if result, ok := navigationRefusedResult(sess, page, url); ok {
					return result, nil
				}
				if ctxErr := HandleContextError(ctx, fmt.Sprintf("navigation to %s", url)); ctxErr != nil {
					slog.Error("get_links navigation context error", "tool", "get_links", "sessionID", session.LogID(sessionID), "url", url, "error", ctxErr)
					return errorResult(ctxErr), nil
				}
				return handleNavigationError(err, url), nil
			}
		}

		links, truncated, err := collectLinks(ctx, page, req.GetString("selector", ""), req.GetString("filter", ""), textTransitCap(responseConfig.budget()), sessionID)
		if err != nil {
			slog.Error("failed to extract links", "tool", "get_links", "sessionID", session.LogID(sessionID), "error", err)
			return errorResult(err), nil
		}

		linksPage, err := paginateItems(links, offset, limit, responseConfig.budget(), false)
		if err != nil {
			return internalErrorResult("Failed to serialize links: %v", err), nil
		}
		status := shownStatus(sess, page, resp)
		linksPage, err = withPageListMeta(linksPage, newPageRef(page, status, checkShownPage(ctx, sess, page, status)), truncated)
		if err != nil {
			return internalErrorResult("Failed to serialize links: %v", err), nil
		}
		return linksPage, nil
	}
}

// collectLinks lists the links of page, or of the first element selector
// matches when it is not empty, keeping those whose href or label contains
// filter, ignoring case. The page returns them as JSON text of at most
// transitCap UTF-16 code units, and truncated reports that the listing left
// out links to stay within it. A selector that matches nothing fails at once with
// [-32002]. The listing runs under ctx's deadline, and running out fails with
// [-32003]; a page that altered the built-ins the script reads its result
// with fails with errPageAltered, and any other failure is an internal error.
func collectLinks(ctx context.Context, page playwright.Page, selector, filter string, transitCap int, sessionID string) (links []any, truncated bool, err error) {
	arg := map[string]any{"filter": filter, "cap": transitCap}
	evaluate := func() (any, error) { return page.Evaluate(getLinksJS, arg) }
	if selector != "" {
		element, err := firstMatch(page, selector, PlaywrightTimeoutFromContext(ctx))
		if err != nil {
			return nil, false, err
		}
		evaluate = func() (any, error) {
			defer func() { _ = element.Dispose() }()
			return element.Evaluate(collectLinksJS, arg)
		}
	}

	result, err := callWithContext(ctx, evaluate)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, errors.WrapTimeoutError("listing links", 0, ctxErr)
		}
		return nil, false, fmt.Errorf("Failed to extract links: %w", err)
	}
	text, truncated, err := readBounded(result, "get_links", sessionID)
	if err != nil {
		if stderrors.Is(err, errPageAltered) {
			return nil, false, err
		}
		return nil, false, fmt.Errorf("Failed to extract links: %w", err)
	}
	if err := json.Unmarshal([]byte(text), &links); err != nil {
		return nil, false, fmt.Errorf("Failed to extract links: %w", err)
	}
	return links, truncated, nil
}

// getLinksJS lists the links of the whole document; see collectLinksJS.
var getLinksJS = `(arg) => (` + collectLinksJS + `)(document, arg)`

// collectLinksJS lists the links inside root, and root itself when it is a
// link, keeping those whose href or label contains filter, ignoring case; an
// empty filter keeps every link. It returns them as a JSON array through the
// bounded return, and leaves out each link that would take the text past cap,
// the transit cap, flagging the result as cut; a script error is returned
// through thrownReturnJS. Its argument is {filter, cap}.
//
// Only links a reader can see are listed, once each. A link is left out when
// it or an ancestor has computed display: none, when its own computed
// visibility is hidden or collapse, when its href attribute is empty, does not
// parse, or uses the javascript: scheme, or when an earlier link has the same
// href and label. A link that is off screen, fixed in place, or laid out with
// display: contents is kept. Whether an element is under display: none is
// cached, so each ancestor's style is read once.
//
// A link's label is its rendered text (innerText, so text in separate blocks is
// separated) with runs of whitespace collapsed to one space. When that is empty
// it is the aria-label, then the title, then the alt text of the first image
// inside the link. Labels are cut at 200 characters.
var collectLinksJS = `(root, {filter, cap}) => {
	try {
		const squash = (s) => (s || '').replace(/\s+/g, ' ').trim();
		const label = (a) => {
			// An SVG link has no innerText, so its text comes from textContent.
			let text = squash(typeof a.innerText === 'string' ? a.innerText : a.textContent);
			if (!text) text = squash(a.getAttribute('aria-label'));
			if (!text) text = squash(a.getAttribute('title'));
			if (!text) {
				const img = a.querySelector('img');
				text = squash(img && img.getAttribute('alt'));
			}
			return text.substring(0, 200);
		};
		const undisplayed = new Map();
		const inDisplayNone = (el) => {
			const walked = [];
			let none = false;
			for (let e = el; e; e = e.parentElement) {
				if (undisplayed.has(e)) {
					none = undisplayed.get(e);
					break;
				}
				walked.push(e);
				if (getComputedStyle(e).display === 'none') {
					none = true;
					break;
				}
			}
			for (const e of walked) undisplayed.set(e, none);
			return none;
		};
		// An SVG link's href is an SVGAnimatedString, so every link's address is
		// resolved from its attribute; one that does not parse is left out.
		const address = (a) => {
			const raw = (a.getAttribute('href') || '').trim();
			if (!raw) return '';
			try {
				const url = new URL(raw, a.baseURI);
				return url.protocol === 'javascript:' ? '' : url.href;
			} catch (e) {
				return '';
			}
		};
		const shown = (a) => {
			const visibility = getComputedStyle(a).visibility;
			if (visibility === 'hidden' || visibility === 'collapse') return false;
			return !inDisplayNone(a);
		};
		const anchors = Array.from(root.querySelectorAll('a[href]'));
		if (root.matches && root.matches('a[href]')) anchors.unshift(root);
		const needle = (filter || '').toLowerCase();
		const seen = new Set();
		let json = '[';
		let count = 0;
		let cut = false;
		for (const a of anchors) {
			const href = address(a);
			if (!href || !shown(a)) continue;
			const link = {id: a.id || null, href, label: label(a)};
			if (needle && !link.href.toLowerCase().includes(needle) && !link.label.toLowerCase().includes(needle)) continue;
			// A serialized URL holds no newlines and squash removes them from
			// labels, so the key is unambiguous.
			const key = link.href + '\n' + link.label;
			if (seen.has(key)) continue;
			seen.add(key);
			const item = JSON.stringify(link);
			// One more link, its comma, and the closing bracket must fit; a
			// link that does not is left out and the rest still listed.
			if (json.length + item.length + 2 > cap) {
				cut = true;
				continue;
			}
			json += (count ? ',' : '') + item;
			count++;
		}
		return (` + boundedReturnJS + `)(json + ']', cap, cut);
	} catch (e) {
		return (` + thrownReturnJS + `)(e);
	}
}`

// NavigateAndExtractTextTool returns the navigate_and_extract_text MCP tool definition.
func NavigateAndExtractTextTool() mcp.Tool {
	return mcp.NewTool("navigate_and_extract_text",
		pageChangeHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Open a URL in a temporary browser session that starts without the cookies of earlier calls, return its visible text as markdown"+errors.ToolClause("extract_text", " in the extract_text format")+" (cut at the response budget; read the rest with offset), and close the session; "+
			"use it for a one-off read with no session to manage"+
			wrapClause(", and ", workflowList("and", "session_create", "navigate", "extract_text"), " to interact with a page, stay signed in, or read several pages")+". "+
			"A URL of another scheme than http, https, or data:, or a private network address the server refuses, returns [-32602] before any session is created; "+
			"a page answering HTTP 400 or above, checked after any waitForSelector wait so that a challenge page that clears itself is read as the page it becomes, returns a [-32004] error naming the status and final URL instead of its text, saying when the page looks like a bot challenge, with a hint for the status. "+
			"Without a selector, a document that is not an HTML page, such as a PDF or an XML document with no body, returns [-32004]"+errors.ToolClause("fetch", " pointing to fetch")+transitCapClause+". "+
			sourceBlockDescription()),
		mcp.WithString("url",
			mcp.Required(),
			mcp.Description("URL to navigate to: "+browserURLParamDescription),
		),
		mcp.WithString("waitUntil",
			mcp.Description("Wait condition: load (default), domcontentloaded, networkidle"),
			mcp.Enum("load", "domcontentloaded", "networkidle"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to extract from (default: body); the first match is used. "+selectorSyntaxDescription),
		),
		mcp.WithString("waitForSelector",
			mcp.Description("Element to wait for before reading, for pages that fill in their data after loading, such as search results, quotes, and feeds: "+
				"the call waits until a match is visible (any match counts), and returns [-32003] naming it when the timeout runs out first. "+
				"Wait for text with text=..., such as text=Results. "+selectorSyntaxDescription),
		),
		mcp.WithString("browserType",
			mcp.Description("Browser to use: chromium, firefox, webkit"),
			mcp.Enum("chromium", "firefox", "webkit"),
		),
		mcp.WithNumber("maxChars",
			mcp.Description("Maximum characters to return (default and upper bound: the server's response budget)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Character offset to start from, for reading the next slice of truncated output (default: 0)"),
		),
		challengeWaitParam(),
	)
}

// NavigateAndExtractTextHandler returns the handler function for navigate_and_extract_text.
// policy decides which URLs it may load; nil applies the scheme rules only.
// engines are the browser types a call may ask for and the one it gets without
// asking; nil allows all three, with Chromium the default.
func NavigateAndExtractTextHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig, policy *URLPolicy, engines *BrowserTypes) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "navigate_and_extract_text")

		// Apply timeout with navigation category (includes both navigation and extraction)
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		// Parse and validate url argument
		url := req.GetString("url", "")
		if url == "" {
			slog.Error("missing required url", "tool", "navigate_and_extract_text")
			return requiredParamResult("url"), nil
		}
		// The URL is checked before the temporary session is created, so a
		// refused URL opens no browser context.
		if _, err := policy.checkURL(ctx, url, useBrowser); err != nil {
			slog.Debug("url refused", "tool", "navigate_and_extract_text", "error", err)
			return errorResult(err), nil
		}

		maxChars, offset, err := textPageParams(args, responseConfig.budget())
		if err != nil {
			return errorResult(err), nil
		}
		waitUntil, err := waitUntilArg(args)
		if err != nil {
			return errorResult(err), nil
		}
		waitSelector, given := args["waitForSelector"].(string)
		if raw, present := args["waitForSelector"]; present && raw != nil && (!given || waitSelector == "") {
			return paramErrorResult("waitForSelector", "must be a non-empty selector"), nil
		}
		challengeWait, err := challengeWaitArg(args, responseConfig)
		if err != nil {
			return errorResult(err), nil
		}

		// The server's default engine unless the call names one; an engine
		// the server has not enabled is refused before the manager is called.
		browserType, bad := engines.resolve(req.GetString("browserType", ""))
		if bad != nil {
			return bad, nil
		}

		// Navigation and the wait for content end before the call's deadline,
		// keeping the rest of the timeout for reading the page.
		navCtx, navCancel := withReadReserve(ctx)
		defer navCancel()

		slog.Debug("navigating in a temporary session", "tool", "navigate_and_extract_text", "url", url, "browserType", browserType)
		sess, closeSession, errResult := createTemporarySession(ctx, mgr, "navigate_and_extract_text", browserType, engines)
		if errResult != nil {
			return errResult, nil
		}
		defer closeSession()

		// Get the page from the session
		page := sess.ActivePage()
		if page == nil {
			return internalErrorResult("no active page in temporary session"), nil
		}

		// Mark the new tab's empty document, so a load that times out can tell
		// whether the page's document arrived.
		marked := markShownDocument(navCtx, page)

		// Build navigation options. The navigation gets what is left of its
		// share of the call's timeout after the session was created and the
		// document marked.
		gotoOpts := playwright.PageGotoOptions{Timeout: PlaywrightTimeoutFromContext(navCtx), WaitUntil: waitUntil}

		// Navigate to URL. The session is new, so it has no earlier refused
		// navigation to clear with TakeRefusedNavigation first.
		resp, err := page.Goto(url, gotoOpts)
		loadTimedOut := false
		if err != nil {
			if result, ok := navigationRefusedResult(sess, page, url); ok {
				return result, nil
			}
			if result, ok := downloadStartedResult(err, url); ok {
				return result, nil
			}
			switch {
			case isTimeoutError(err) && marked && documentArrived(ctx, page):
				// The document arrived but its load event did not fire in
				// time: read it as it is, within the time kept for reading.
				slog.Warn("load timed out; reading the page as it is", "tool", "navigate_and_extract_text", "url", url, "error", err)
				loadTimedOut = true
			case isTimeoutError(err):
				slog.Error("navigation timeout", "tool", "navigate_and_extract_text", "url", url, "error", err)
				return mcp.NewToolResultError(errors.FormatErrorForTool(
					errors.WrapTimeoutError(fmt.Sprintf("navigation to %s", url), 0, err))), nil
			default:
				slog.Error("navigation failed", "tool", "navigate_and_extract_text", "url", url, "error", err)
				return mcp.NewToolResultError(errors.FormatErrorForTool(
					errors.WrapNavigationError(url, "", err))), nil
			}
		}

		// A challenge that looks like it clears on its own is waited out
		// within the time for navigation, before the wait for content.
		wait := waitForChallengeToClear(navCtx, "navigate_and_extract_text", sess, page, resp, challengeWait)

		// Wait for the content before the status is checked, so a challenge
		// page that clears itself during the wait is read as the page it
		// becomes.
		if waitSelector != "" {
			if errResult := waitForContent(navCtx, ctx, sess, page, resp, waitSelector); errResult != nil {
				return errResult, nil
			}
		}

		// The status is the shown document's, which a script redirect during
		// the load or the wait may have replaced; a document with no response (data: URLs,
		// about:blank) has none. An HTTP error page is refused rather than
		// returned as content, so a block or error page is never read as the
		// page asked for. The refusal says when the page is a bot challenge,
		// and its hint is the status's, not the default one about the URL.
		// A check after a challenge wait that fails, or reads a document
		// still loading, falls back to the wait's last conclusive check.
		status := shownStatus(sess, page, resp)
		block := wait.block(func() blockCheck { return checkShownPage(ctx, sess, page, status) })
		if status != nil && *status >= 400 {
			finalURL := page.URL()
			reason := fmt.Sprintf("HTTP %d", *status)
			if block.reason != "" {
				reason += "; the page looks like a bot challenge (" + block.reason + ")"
			}
			slog.Error("navigation returned HTTP error", "tool", "navigate_and_extract_text", "url", finalURL, "status", *status, "reason", reason)
			navErr := errors.NewNavigationError(finalURL, reason)
			navErr.Hint = errors.HTTPStatusHint(*status)
			return errorResult(navErr), nil
		}

		if result, ok := nonHTMLBodyResult(ctx, page, args); ok {
			return result, nil
		}

		// Extract from the selector's first match, or from the body
		ext, errResult := extractMarkdown(ctx, page, req, textTransitCap(responseConfig.budget()), "navigate_and_extract_text", sess.ID)
		if errResult != nil {
			return errResult, nil
		}

		// The source block goes last, after any pagination notice.
		src := ext.sourceBlock(page, status, block)
		src.LoadTimedOut = loadTimedOut
		src.ChallengeWaitedMs, src.ChallengeCleared = wait.waitedMs(), wait.clearedWith(block)
		return withSourceBlock(textToolResult(ext, offset, maxChars), src), nil
	}
}
