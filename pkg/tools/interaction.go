// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// ClickTool returns the click MCP tool definition.
// Click simulates a mouse click on an element identified by selector.
func ClickTool() mcp.Tool {
	return mcp.NewTool("click",
		pageActionHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Click an element and return "+stateSummaryDescription+". "+
			wrapClause("Use ", joinClauses(", and ",
				errors.ToolClause("hover", "hover to reveal a menu without activating anything"),
				errors.ToolClause("select_option", "select_option for <select> dropdowns"),
			), ". ")+
			targetDescription()+
			" "+openedTabDescription()),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to click. Provide exactly one of selector or ref. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description(refParamDescription()),
		),
		mcp.WithString("button",
			mcp.Description("Mouse button to use: left, right, or middle (default: left)"),
			mcp.Enum(clickButtons...),
		),
		mcp.WithNumber("clickCount",
			mcp.Description(fmt.Sprintf("Number of clicks, a whole number from 1 to %d: 2 for a double click, 3 for a triple click (default: 1)", maxClickCount)),
			mcp.Min(1),
			mcp.Max(maxClickCount),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription()),
		),
	)
}

// ClickHandler returns the handler function for click.
func ClickHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "click")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "click")
			return requiredParamResult("sessionId"), nil
		}

		target, errResult := targetFromArgs(args, false, "click", sessionID)
		if errResult != nil {
			return errResult, nil
		}
		label := target.Label

		opts, err := buildClickOptions(args)
		if err != nil {
			slog.Error("invalid click options", "tool", "click", "sessionID", session.LogID(sessionID), "error", err)
			return errorResult(err), nil
		}

		slog.Debug("clicking element", "tool", "click", "sessionID", session.LogID(sessionID), "target", label)

		act, errResult := beginElementAction(ctx, mgr, sessionID, "click", target, args, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		locator, rec := act.locator, act.rec

		// Propagate context deadline to Playwright if no explicit timeout was set
		if opts.Timeout == nil {
			opts.Timeout = PlaywrightTimeoutFromContext(ctx)
		}

		// box is read only without the setting; the humanized approach records
		// the pointer position itself as it moves, so box stays nil there and
		// recordActionPoint does nothing. The approach used part of the
		// deadline, so the action's timeout is taken again after it.
		var box *playwright.Rect
		if responseConfig.humanize() {
			approach, errResult := humanizedApproach(ctx, act.page, locator, "click", sessionID, label)
			if errResult != nil {
				return errResult, nil
			}
			opts.Position = approach.position()
			opts.Timeout = PlaywrightTimeoutFromContext(ctx)
		} else {
			box = boxBeforeAction(ctx, locator)
		}
		if err := locator.Click(opts); err != nil {
			return elementActionError(ctx, err, "click", sessionID, label, locator), nil
		}
		recordActionPoint(act.page, box)

		slog.Debug("element clicked", "tool", "click", "sessionID", session.LogID(sessionID), "target", label)
		return rec.finish(ctx, fmt.Sprintf("Clicked element: %s", label)), nil
	}
}

// TypeTool returns the type MCP tool definition.
// Type simulates typing text into an element with keystroke events.
func TypeTool() mcp.Tool {
	return mcp.NewTool("type",
		pageActionHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Type text into an element one key at a time, firing key and input events for each character, and return "+stateSummaryDescription+". "+
			"Use it only when the page needs keystroke events, such as autocomplete or key handlers"+
			errors.ToolClause("fill", "; fill is faster for ordinary inputs")+". "+
			targetDescription()+
			" "+openedTabDescription()),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Input element. Provide exactly one of selector or ref. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description(refParamDescription()),
		),
		mcp.WithString("text",
			mcp.Required(),
			mcp.Description("Text to type"),
		),
		mcp.WithNumber("delay",
			mcp.Description(fmt.Sprintf("Milliseconds to wait between keystrokes, a whole number from 0 to %d (default: 0)", maxTypeDelayMs)),
			mcp.Min(0),
			mcp.Max(maxTypeDelayMs),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription()),
		),
	)
}

// TypeHandler returns the handler function for type.
func TypeHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "type")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "type")
			return requiredParamResult("sessionId"), nil
		}

		target, errResult := targetFromArgs(args, false, "type", sessionID)
		if errResult != nil {
			return errResult, nil
		}
		label := target.Label

		text := req.GetString("text", "")
		if text == "" {
			slog.Error("missing required text", "tool", "type", "sessionID", session.LogID(sessionID))
			return requiredParamResult("text"), nil
		}

		opts, err := buildTypeOptions(args)
		if err != nil {
			slog.Error("invalid type options", "tool", "type", "sessionID", session.LogID(sessionID), "error", err)
			return errorResult(err), nil
		}

		slog.Debug("typing into element", "tool", "type", "sessionID", session.LogID(sessionID), "target", label)

		act, errResult := beginElementAction(ctx, mgr, sessionID, "type", target, args, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		locator, rec := act.locator, act.rec

		if err := locator.PressSequentially(text, opts); err != nil {
			return elementActionError(ctx, err, "type", sessionID, label, locator), nil
		}

		slog.Debug("typed into element", "tool", "type", "sessionID", session.LogID(sessionID), "target", label)
		return rec.finish(ctx, fmt.Sprintf("Typed text into element: %s", label)), nil
	}
}

// FillTool returns the fill MCP tool definition.
// Fill populates an input field with text without keystroke events.
func FillTool() mcp.Tool {
	return mcp.NewTool("fill",
		pageActionHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Set the value of an input, textarea, or contenteditable element in one step and return "+stateSummaryDescription+". "+
			errors.ToolClause("type", "Prefer it to type for ordinary inputs; use type only when the page reacts to individual keystrokes. ")+
			targetDescription()+
			" "+openedTabDescription()),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Input element. Provide exactly one of selector or ref. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description(refParamDescription()),
		),
		mcp.WithString("value",
			mcp.Required(),
			mcp.Description("Value to fill into the input"),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription()),
		),
	)
}

// FillHandler returns the handler function for fill.
func FillHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "fill")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "fill")
			return requiredParamResult("sessionId"), nil
		}

		target, errResult := targetFromArgs(args, false, "fill", sessionID)
		if errResult != nil {
			return errResult, nil
		}
		label := target.Label

		value := req.GetString("value", "")
		// Note: Allow empty value since user may want to clear input

		slog.Debug("filling element", "tool", "fill", "sessionID", session.LogID(sessionID), "target", label)

		act, errResult := beginElementAction(ctx, mgr, sessionID, "fill", target, args, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		locator, rec := act.locator, act.rec
		opts := buildFillOptions(args)

		typeKeys := false
		if responseConfig.humanize() {
			kind, err := locator.Evaluate(fillKindJS, nil, playwright.LocatorEvaluateOptions{Timeout: PlaywrightTimeoutFromContext(ctx)})
			if err != nil {
				return elementActionError(ctx, err, "fill", sessionID, label, locator), nil
			}
			typeKeys = typesKeys(kind, value)
		}
		if typeKeys {
			// Clear the field, then type the value key by key. The value is
			// never logged.
			if err := locator.Fill("", opts); err != nil {
				return elementActionError(ctx, err, "fill", sessionID, label, locator), nil
			}
			if err := typeHumanly(ctx, locator, typedValue(value), newPathRand()); err != nil {
				return elementActionError(ctx, err, "fill", sessionID, label, locator), nil
			}
		} else if err := locator.Fill(value, opts); err != nil {
			return elementActionError(ctx, err, "fill", sessionID, label, locator), nil
		}

		slog.Debug("element filled", "tool", "fill", "sessionID", session.LogID(sessionID), "target", label)
		return rec.finish(ctx, fmt.Sprintf("Filled element: %s", label)), nil
	}
}

// SelectOptionTool returns the select_option MCP tool definition.
// SelectOption selects an option from a dropdown/select element.
func SelectOptionTool() mcp.Tool {
	return mcp.NewTool("select_option",
		pageActionHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Choose an option in a <select> element by value, label, or index, and return "+stateSummaryDescription+". "+
			errors.ToolClause("click", "Use click instead for custom dropdowns that are not <select> elements. ")+
			targetDescription()+
			" "+openedTabDescription()),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("The <select> element. Provide exactly one of selector or ref. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description(refParamDescription()),
		),
		mcp.WithString("value",
			mcp.Required(),
			mcp.Description("Option value, label, or index to select"),
		),
		mcp.WithString("selectBy",
			mcp.Description("Selection method: value, label, or index (default: value)"),
			mcp.Enum("value", "label", "index"),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription()),
		),
	)
}

// SelectOptionHandler returns the handler function for select_option.
func SelectOptionHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "select_option")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "select_option")
			return requiredParamResult("sessionId"), nil
		}

		target, errResult := targetFromArgs(args, false, "select_option", sessionID)
		if errResult != nil {
			return errResult, nil
		}
		label := target.Label

		value := req.GetString("value", "")
		if value == "" {
			slog.Error("missing required value", "tool", "select_option", "sessionID", session.LogID(sessionID))
			return requiredParamResult("value"), nil
		}

		selectBy := req.GetString("selectBy", "value")

		slog.Debug("selecting option", "tool", "select_option", "sessionID", session.LogID(sessionID), "target", label, "selectBy", selectBy)

		act, errResult := beginElementAction(ctx, mgr, sessionID, "select_option", target, args, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		locator, rec := act.locator, act.rec
		opts := buildSelectOptionOptions(args)

		var selectedValues []string
		var err error

		switch selectBy {
		case "label":
			selectedValues, err = locator.SelectOption(playwright.SelectOptionValues{
				Labels: &[]string{value},
			}, opts)
		case "index":
			idx, parseErr := strconv.Atoi(value)
			if parseErr != nil {
				return paramErrorResult("value", fmt.Sprintf("Invalid index value: %s", value)), nil
			}
			selectedValues, err = locator.SelectOption(playwright.SelectOptionValues{
				Indexes: &[]int{idx},
			}, opts)
		default: // "value"
			selectedValues, err = locator.SelectOption(playwright.SelectOptionValues{
				Values: &[]string{value},
			}, opts)
		}

		if err != nil {
			return elementActionError(ctx, err, "select_option", sessionID, label, locator), nil
		}

		if len(selectedValues) == 0 {
			return rec.finish(ctx, fmt.Sprintf("Selected option by %s in: %s (no value returned)", selectBy, label)), nil
		}
		return rec.finish(ctx, fmt.Sprintf("Selected option '%s' by %s in: %s", selectedValues[0], selectBy, label)), nil
	}
}

// HoverTool returns the hover MCP tool definition.
// Hover simulates a mouse hover over an element.
func HoverTool() mcp.Tool {
	return mcp.NewTool("hover",
		pageChangeHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Move the mouse over an element, for example to open a menu or show a tooltip, and return "+stateSummaryDescription+". "+
			errors.ToolClause("click", "Use click to activate the element instead. ")+
			targetDescription()+
			" "+openedTabDescription()),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to hover over. Provide exactly one of selector or ref. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description(refParamDescription()),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription()),
		),
	)
}

// HoverHandler returns the handler function for hover.
func HoverHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "hover")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "hover")
			return requiredParamResult("sessionId"), nil
		}

		target, errResult := targetFromArgs(args, false, "hover", sessionID)
		if errResult != nil {
			return errResult, nil
		}
		label := target.Label

		slog.Debug("hovering over element", "tool", "hover", "sessionID", session.LogID(sessionID), "target", label)

		act, errResult := beginElementAction(ctx, mgr, sessionID, "hover", target, args, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		locator, rec := act.locator, act.rec
		opts := buildHoverOptions(args)

		// box is read only without the setting; the humanized approach records
		// the pointer position itself as it moves, so box stays nil there and
		// recordActionPoint does nothing. The approach used part of the
		// deadline, so the action's timeout is taken again after it.
		var box *playwright.Rect
		if responseConfig.humanize() {
			approach, errResult := humanizedApproach(ctx, act.page, locator, "hover", sessionID, label)
			if errResult != nil {
				return errResult, nil
			}
			opts.Position = approach.position()
			opts.Timeout = PlaywrightTimeoutFromContext(ctx)
		} else {
			box = boxBeforeAction(ctx, locator)
		}
		if err := locator.Hover(opts); err != nil {
			return elementActionError(ctx, err, "hover", sessionID, label, locator), nil
		}
		recordActionPoint(act.page, box)

		slog.Debug("hovered over element", "tool", "hover", "sessionID", session.LogID(sessionID), "target", label)
		return rec.finish(ctx, fmt.Sprintf("Hovered over element: %s", label)), nil
	}
}

// PressKeyTool returns the press_key MCP tool definition.
// PressKey simulates pressing a keyboard key or key combination.
func PressKeyTool() mcp.Tool {
	return mcp.NewTool("press_key",
		pageActionHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Press a key such as Enter, Tab, Escape, or ArrowDown, optionally holding modifiers, and return "+stateSummaryDescription+". "+
			wrapClause("Use ", joinClauses(" and ",
				errors.ToolClause("type", "type to enter text"),
				errors.ToolClause("fill", "fill to set a field's value"),
			), ". ")+
			"Focus an element first with at most one of selector or ref; with neither, the key goes to the focused element of the page; "+
			interactionOutcomesDescription+"."+
			" "+openedTabDescription()),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("key",
			mcp.Required(),
			mcp.Description("Key to press (e.g., 'Enter', 'Tab', 'a')"),
		),
		mcp.WithString("selector",
			mcp.Description("Optional element to focus before pressing key. Give at most one of selector or ref; with neither, the key goes to the page. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description("Optional element to focus before pressing key; give at most one of selector or ref. "+refParamDescription()),
		),
		mcp.WithArray("modifiers",
			mcp.Description("Modifier keys to hold during press"),
			mcp.Items(map[string]any{
				"type": "string",
				"enum": []string{"Control", "Shift", "Alt", "Meta"},
			}),
		),
		mcp.WithBoolean("includeSnapshot",
			mcp.Description(includeSnapshotDescription()),
		),
	)
}

// PressKeyHandler returns the handler function for press_key.
func PressKeyHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "press_key")

		// Apply timeout with element category
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "press_key")
			return requiredParamResult("sessionId"), nil
		}

		key := req.GetString("key", "")
		if key == "" {
			slog.Error("missing required key", "tool", "press_key", "sessionID", session.LogID(sessionID))
			return requiredParamResult("key"), nil
		}

		target, errResult := targetFromArgs(args, true, "press_key", sessionID)
		if errResult != nil {
			return errResult, nil
		}
		label := target.Label

		// Build key string with modifiers if provided
		keyWithModifiers := buildKeyWithModifiers(key, args)

		slog.Debug("pressing key", "tool", "press_key", "sessionID", session.LogID(sessionID), "key", keyWithModifiers, "target", label)

		act, errResult := beginElementAction(ctx, mgr, sessionID, "press_key", target, args, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		rec := act.rec

		// If a target is provided, use locator.Press, otherwise use page.Keyboard.Press
		if locator := act.locator; locator != nil {
			opts := buildPressOptions(args)

			if err := locator.Press(keyWithModifiers, opts); err != nil {
				return elementActionError(ctx, err, "press_key", sessionID, label, locator), nil
			}

			slog.Debug("key pressed on element", "tool", "press_key", "sessionID", session.LogID(sessionID), "key", keyWithModifiers, "target", label)
			return rec.finish(ctx, fmt.Sprintf("Pressed key '%s' on element: %s", keyWithModifiers, label)), nil
		}

		// Press key without focusing specific element
		if err := act.page.Keyboard().Press(keyWithModifiers); err != nil {
			if ctxErr := HandleContextError(ctx, "press_key"); ctxErr != nil {
				slog.Error("press_key context error", "tool", "press_key", "sessionID", session.LogID(sessionID), "key", keyWithModifiers, "error", ctxErr)
				return errorResult(ctxErr), nil
			}
			return handleInteractionError(err, "press_key", "page", nil), nil
		}

		slog.Debug("key pressed on page", "tool", "press_key", "sessionID", session.LogID(sessionID), "key", keyWithModifiers)
		return rec.finish(ctx, fmt.Sprintf("Pressed key '%s'", keyWithModifiers)), nil
	}
}

// waitForParams names the three condition parameters of wait_for in validation errors.
const waitForParams = "selector, ref, text"

// waitForStates are the element states wait_for accepts, visible first as the default.
var waitForStates = []string{"visible", "hidden", "attached", "detached"}

// waitForSelectorStates maps each wait_for state to its Playwright value.
var waitForSelectorStates = map[string]*playwright.WaitForSelectorState{
	"visible":  playwright.WaitForSelectorStateVisible,
	"hidden":   playwright.WaitForSelectorStateHidden,
	"attached": playwright.WaitForSelectorStateAttached,
	"detached": playwright.WaitForSelectorStateDetached,
}

// WaitForTool returns the wait_for MCP tool definition, which waits until an
// element reaches a state, for pages that fill in content after they load.
func WaitForTool() mcp.Tool {
	return mcp.NewTool("wait_for",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Wait until an element reaches a state, for pages that fill in data after loading, such as quotes, screeners, and feeds. "+
			"Give exactly one of selector, ref, or text; text matches an element whose text contains it, ignoring case and extra whitespace. "+
			"When several elements match, visible waits for any of them to be visible and hidden until none is; attached and detached wait for any or none to be in the DOM. "+
			"Returns how long the wait took and the page URL, not a state summary; running out of time returns [-32003]."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to wait for. Provide exactly one of selector, ref, or text. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description("Element ref"+errors.ToolClause("get_accessibility_tree", " from get_accessibility_tree")+", such as e3 or f1e2. Use instead of selector or text"),
		),
		mcp.WithString("text",
			mcp.Description("Wait for an element whose text contains this string, ignoring case and collapsing whitespace. Use instead of selector or ref"),
		),
		mcp.WithString("state",
			mcp.Description("State to wait for: visible (default), hidden (hidden or removed), attached (in the DOM), or detached (removed from the DOM)"),
			mcp.Enum(waitForStates...),
		),
	)
}

// WaitForHandler returns the handler function for wait_for.
func WaitForHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "wait_for")

		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "wait_for")
			return requiredParamResult("sessionId"), nil
		}

		text, _ := args["text"].(string)
		selector, _ := args["selector"].(string)
		ref, _ := args["ref"].(string)
		given := 0
		for _, v := range []string{text, selector, ref} {
			if v != "" {
				given++
			}
		}
		if given != 1 {
			slog.Error("wait_for needs exactly one condition", "tool", "wait_for", "sessionID", session.LogID(sessionID), "given", given)
			return paramErrorResult(waitForParams, "provide exactly one of selector, ref, or text"), nil
		}

		state := req.GetString("state", "visible")
		selectorState, ok := waitForSelectorStates[state]
		if !ok {
			return paramErrorResult("state", fmt.Sprintf("%q is not one of %s", state, strings.Join(waitForStates, ", "))), nil
		}

		// A selector or ref goes through the same validation as the
		// interaction tools; text needs none.
		var target elementTarget
		if text == "" {
			var errResult *mcp.CallToolResult
			if target, errResult = targetFromArgs(args, false, "wait_for", sessionID); errResult != nil {
				return errResult, nil
			}
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "wait_for", "sessionID", session.LogID(sessionID))
			return newInteractionSessionNotFoundError(sessionID), nil
		}
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "wait_for", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		locator, label, errResult := waitForLocator(page, target, text, state)
		if errResult != nil {
			return errResult, nil
		}
		condition := fmt.Sprintf("%s to be %s", label, state)

		slog.Debug("waiting for condition", "tool", "wait_for", "sessionID", session.LogID(sessionID), "condition", condition)

		// The error reports the timeout Playwright was given, which an earlier
		// deadline on the incoming context can make shorter than configured.
		pwTimeout := PlaywrightTimeoutFromContext(ctx)
		start := time.Now()
		err := locator.WaitFor(playwright.LocatorWaitForOptions{
			State:   selectorState,
			Timeout: pwTimeout,
		})
		if err != nil {
			timeoutMs := 0
			if pwTimeout != nil {
				timeoutMs = int(*pwTimeout)
			}
			if ctx.Err() != nil || stderrors.Is(err, playwright.ErrTimeout) {
				slog.Error("wait_for timed out", "tool", "wait_for", "sessionID", session.LogID(sessionID), "condition", condition, "error", err)
				return errorResult(errors.WrapTimeoutError("waiting for "+condition, timeoutMs, err)), nil
			}
			slog.Error("wait_for failed", "tool", "wait_for", "sessionID", session.LogID(sessionID), "condition", condition, "error", err)
			// A text condition is not a selector, and its text may contain a
			// parse marker, so only a selector or ref wait is checked.
			if text == "" {
				if paramErr := selectorSyntaxError(err, target.Selector); paramErr != nil {
					return errorResult(paramErr), nil
				}
			}
			return errorResult(errors.WrapInteractionError("wait_for", label, err)), nil
		}

		elapsed := time.Since(start).Milliseconds()
		slog.Debug("condition met", "tool", "wait_for", "sessionID", session.LogID(sessionID), "condition", condition, "elapsedMs", elapsed)
		return mcp.NewToolResultText(fmt.Sprintf("Condition met after %dms: %s is %s\nURL: %s", elapsed, label, state, page.URL())), nil
	}
}

// waitForLocator returns the locator wait_for waits on and the label naming
// the condition. A locator over several matches would fail Playwright's strict
// mode, so it is narrowed to its first match, after keeping only visible
// matches for visible and hidden: the first visible match exists while any
// match is visible, so visible waits for any of them and hidden waits until
// none is. attached and detached likewise wait for any or no match in the DOM.
// A ref waiting to appear must still resolve, so a stale one fails at once; a
// ref waiting to disappear does not, since its element being gone is the
// condition.
func waitForLocator(page playwright.Page, target elementTarget, text, state string) (playwright.Locator, string, *mcp.CallToolResult) {
	var locator playwright.Locator
	label := target.Label
	switch {
	case text != "":
		locator, label = page.GetByText(text), fmt.Sprintf("text %q", text)
	case target.Ref != "" && (state == "visible" || state == "attached"):
		var err error
		if locator, err = target.locate(page); err != nil {
			slog.Error("element target did not resolve", "tool", "wait_for", "target", target.Label, "error", err)
			return nil, "", errorResult(err)
		}
	default:
		locator = page.Locator(target.Selector)
	}
	if state == "visible" || state == "hidden" {
		locator = locator.Filter(playwright.LocatorFilterOptions{Visible: playwright.Bool(true)})
	}
	return locator.First(), label, nil
}

// scrollDirections are the page scrolls scroll accepts, down first as the default.
var scrollDirections = []string{"down", "up", "bottom", "top"}

// scrollGrowthWait bounds how long scroll waits for the document to grow, so a
// lazy-loading feed has time to append its next rows.
const scrollGrowthWait = time.Second

// scrollHeightScript reads the document's scroll height.
const scrollHeightScript = `() => (document.scrollingElement || document.documentElement).scrollHeight`

// scrollContainerJS defines scrollContainer(), which returns the element a page
// scroll moves, or null for the document. The document is the scroll container
// unless it cannot scroll: its scrolling element overflows by at most one pixel,
// or the viewport clips its overflow, because html's overflow-y is hidden or
// clip, or html's is visible and body's, which then applies to the viewport, is
// hidden or clip. Then the container is the visible element, other than html
// and the scrolling element, with the largest client area whose overflow-y is
// auto or scroll and whose content overflows it by more than one pixel, or the
// document when there is none. The search does not enter shadow roots or
// frames.
const scrollContainerJS = `const scrollContainer = () => {
	const html = document.documentElement;
	const doc = document.scrollingElement || html;
	const overflowY = (e) => (e ? getComputedStyle(e).overflowY : 'visible');
	const clips = (value) => value === 'hidden' || value === 'clip';
	const viewportClipped = clips(overflowY(html)) || (overflowY(html) === 'visible' && clips(overflowY(document.body)));
	if (doc.scrollHeight - doc.clientHeight > 1 && !viewportClipped) {
		return null;
	}
	let best = null;
	let bestArea = 0;
	for (const e of document.querySelectorAll('*')) {
		if (e === html || e === doc) continue;
		if (e.scrollHeight - e.clientHeight <= 1) continue;
		const own = overflowY(e);
		if (own !== 'auto' && own !== 'scroll') continue;
		if (e.checkVisibility && !e.checkVisibility({visibilityProperty: true})) continue;
		const area = e.clientWidth * e.clientHeight;
		if (area > bestArea) {
			best = e;
			bestArea = area;
		}
	}
	return best;
};
`

// scrollSettleJS defines settle(el, before, wait, rechoose), which waits up to
// wait ms for the scroll height of el, or of the document when el is null, to
// change from before, then measures el's scroll position. When el is detached
// or hidden during the wait, it measures the container rechoose returns instead
// (the document without rechoose), and heightGrew is false: that result names a
// different container, so the stop rule keeps going. A result for an element
// names it in container.
const scrollSettleJS = `const settle = async (el, before, wait, rechoose) => {
	const box = () => el || document.scrollingElement || document.documentElement;
	const gone = () => !!el && (!el.isConnected || el.clientHeight === 0);
	const end = Date.now() + wait;
	while (box().scrollHeight === before && !gone() && Date.now() < end) {
		await new Promise((resolve) => setTimeout(resolve, 50));
	}
	const replaced = gone();
	if (replaced) el = rechoose ? rechoose() : null;
	const scrollHeight = box().scrollHeight;
	const scrollY = Math.round(el ? el.scrollTop : window.scrollY);
	const viewportHeight = el ? el.clientHeight : window.innerHeight;
	const result = {
		scrollY,
		scrollHeight,
		viewportHeight,
		atBottom: scrollY + viewportHeight >= scrollHeight - 1,
		heightGrew: !replaced && scrollHeight > before,
	};
	if (el) result.container = el.tagName.toLowerCase() + (el.id ? '#' + el.id : '');
	return result;
};
`

// scrollPageScript chooses the scroll container once and, with that one
// element, reads its height, scrolls it (to the bottom or top, or one client
// height down or up), waits up to wait ms for it to grow, and measures it.
const scrollPageScript = `async ({to, wait}) => {
` + scrollContainerJS + scrollSettleJS + `	const el = scrollContainer();
	const before = (el || document.scrollingElement || document.documentElement).scrollHeight;
	const target = el || window;
	const step = el ? el.clientHeight : window.innerHeight;
	switch (to) {
	case 'bottom': target.scrollTo(0, before); break;
	case 'top': target.scrollTo(0, 0); break;
	case 'up': target.scrollBy(0, -step); break;
	default: target.scrollBy(0, step);
	}
	return settle(el, before, wait, scrollContainer);
}`

// scrollSettleScript waits up to wait ms for the document's scroll height to
// change from before, then reads the page's scroll position. It follows an
// element scrolled into view, so it measures the document.
const scrollSettleScript = `async ({before, wait}) => {
` + scrollSettleJS + `	return settle(null, before, wait);
}`

// scrollResult is scroll's result: the scroll position of the scroll
// container after the scroll and any growth it triggered. The container is the
// element Container names, or the document when Container is empty, as it
// always is for a selector or ref scroll.
type scrollResult struct {
	// ScrollY is the container's vertical scroll offset in CSS pixels: the
	// window's scrollY, or the element's scrollTop.
	ScrollY int `json:"scrollY"`
	// ScrollHeight is the container's scroll height in CSS pixels.
	ScrollHeight int `json:"scrollHeight"`
	// ViewportHeight is the container's visible height in CSS pixels: the
	// window's innerHeight, or the element's clientHeight.
	ViewportHeight int `json:"viewportHeight"`
	// AtBottom reports whether the visible area reaches the end of the
	// container.
	AtBottom bool `json:"atBottom"`
	// HeightGrew reports whether the scroll height increased, as when a feed
	// loads more rows.
	HeightGrew bool `json:"heightGrew"`
	// Container names the element a page scroll moved, as its tag name and
	// #id when it has one. It is empty when the document scrolled, and the
	// other fields then describe the document; otherwise they describe the
	// element.
	Container string `json:"container,omitempty"`
}

// ScrollTool returns the scroll MCP tool definition, which moves the page, or
// brings an element into view, so lazy content loads.
func ScrollTool() mcp.Tool {
	return mcp.NewTool("scroll",
		pageChangeHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithDescription("Scroll the page, or scroll an element into view, so content that loads on scroll appears. "+
			"Give a selector or ref to bring that element into view, or to: down or up (one viewport height), bottom, or top; with neither, it scrolls down, "+
			"and when the document itself cannot scroll it moves the largest visible scrollable element instead. "+
			"It then waits up to 1 second for the page to grow and returns JSON with scrollY, scrollHeight, viewportHeight, atBottom, and heightGrew, not a state summary, "+
			"plus container (tag#id) when an inner element moved, which the other fields then describe; a selector or ref scroll always measures the document. "+
			"heightGrew covers this call only and content can arrive after the wait, so heightGrew false alone does not mean the feed has ended: "+
			"to load a whole feed, repeat to: bottom until two calls in a row return the same scrollHeight and container."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector",
			mcp.Description("Element to scroll into view; the first match is used, and a selector matching nothing fails at once. Give at most one of selector or ref, and not with to. "+selectorSyntaxDescription),
		),
		mcp.WithString("ref",
			mcp.Description("Element ref"+errors.ToolClause("get_accessibility_tree", " from get_accessibility_tree")+" to scroll into view, such as e3 or f1e2. Use instead of selector"),
		),
		mcp.WithString("to",
			mcp.Description("Where to scroll the page (or, when the document cannot scroll, its largest scrollable inner element) when no element is given: down (default) or up by one viewport or element height, bottom, or top"),
			mcp.Enum(scrollDirections...),
		),
	)
}

// ScrollHandler returns the handler function for scroll.
func ScrollHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "scroll")

		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "scroll")
			return requiredParamResult("sessionId"), nil
		}

		target, errResult := targetFromArgs(args, true, "scroll", sessionID)
		if errResult != nil {
			return errResult, nil
		}
		to := req.GetString("to", "")
		if !target.isZero() && to != "" {
			return paramErrorResult("to", "give either selector or ref, or to, not both"), nil
		}
		if target.isZero() {
			if to == "" {
				to = "down"
			}
			if !slices.Contains(scrollDirections, to) {
				return paramErrorResult("to", fmt.Sprintf("%q is not one of %s", to, strings.Join(scrollDirections, ", "))), nil
			}
		}
		label := target.Label
		if target.isZero() {
			label = "to=" + to
		}

		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "scroll", "sessionID", session.LogID(sessionID))
			return newInteractionSessionNotFoundError(sessionID), nil
		}
		page := sess.ActivePage()
		if page == nil {
			slog.Error("no active page in session", "tool", "scroll", "sessionID", session.LogID(sessionID))
			return noActivePageResult(), nil
		}

		var result scrollResult
		if target.isZero() {
			result, errResult = evaluateScroll(ctx, page, scrollPageScript, map[string]any{"to": to}, sessionID, label, "scroll page")
		} else {
			result, errResult = scrollElementIntoView(ctx, page, target, sessionID)
		}
		if errResult != nil {
			return errResult, nil
		}
		data, err := json.Marshal(result)
		if err != nil {
			slog.Error("failed to serialize scroll result", "tool", "scroll", "sessionID", session.LogID(sessionID), "error", err)
			return internalErrorResult("failed to serialize scroll result: %v", err), nil
		}
		slog.Debug("scrolled", "tool", "scroll", "sessionID", session.LogID(sessionID), "target", label, "container", result.Container, "scrollY", result.ScrollY, "heightGrew", result.HeightGrew)
		return mcp.NewToolResultStructured(result, string(data)), nil
	}
}

// scrollElementIntoView brings target into view, waits for the document to
// grow, and measures the page.
func scrollElementIntoView(ctx context.Context, page playwright.Page, target elementTarget, sessionID string) (scrollResult, *mcp.CallToolResult) {
	before, err := page.Evaluate(scrollHeightScript)
	if err != nil {
		return scrollResult{}, scrollError(ctx, sessionID, target.Label, "read height", err, nil)
	}
	if errResult := scrollToElement(ctx, page, target, sessionID); errResult != nil {
		return scrollResult{}, errResult
	}
	return evaluateScroll(ctx, page, scrollSettleScript, map[string]any{"before": before}, sessionID, target.Label, "read position")
}

// scrollToElement brings target into view. A selector target uses its first
// match, as the text tools do, and fails at once with [-32002] when it matches
// nothing; a ref target resolves as in the other interaction tools.
func scrollToElement(ctx context.Context, page playwright.Page, target elementTarget, sessionID string) *mcp.CallToolResult {
	var locator playwright.Locator
	var err error
	if target.Ref == "" {
		locator, _, err = firstMatchLocator(page, target.Selector)
	} else {
		locator, err = target.locate(page)
	}
	if err != nil {
		slog.Error("element target did not resolve", "tool", "scroll", "sessionID", session.LogID(sessionID), "target", target.Label, "error", err)
		return errorResult(err)
	}
	opts := playwright.LocatorScrollIntoViewIfNeededOptions{Timeout: PlaywrightTimeoutFromContext(ctx)}
	if err := locator.ScrollIntoViewIfNeeded(opts); err != nil {
		return scrollError(ctx, sessionID, target.Label, "scroll into view", err, locator)
	}
	return nil
}

// evaluateScroll runs script, a scroll script that waits for growth and
// measures, with a copy of args that adds wait, the growth wait:
// scrollGrowthWait, cut short by the call's deadline. step names the script in
// logs.
func evaluateScroll(ctx context.Context, page playwright.Page, script string, args map[string]any, sessionID, label, step string) (scrollResult, *mcp.CallToolResult) {
	var result scrollResult
	wait := scrollGrowthWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = max(0, min(wait, time.Until(deadline)-100*time.Millisecond))
	}
	arg := maps.Clone(args)
	arg["wait"] = wait.Milliseconds()
	raw, err := page.Evaluate(script, arg)
	if err != nil {
		return result, scrollError(ctx, sessionID, label, step, err, nil)
	}
	data, err := json.Marshal(raw)
	if err == nil {
		err = json.Unmarshal(data, &result)
	}
	if err != nil {
		slog.Error("failed to read scroll position", "tool", "scroll", "sessionID", session.LogID(sessionID), "result", raw, "error", err)
		return result, internalErrorResult("failed to read scroll position: %v", err)
	}
	return result, nil
}

// scrollError reports a failed scroll step as a timeout when the call ran out
// of time. Otherwise a failure on an element goes through
// handleInteractionError, and a failed page script is an interaction error.
func scrollError(ctx context.Context, sessionID, label, step string, err error, locator playwright.Locator) *mcp.CallToolResult {
	if ctxErr := HandleContextError(ctx, "scroll "+label); ctxErr != nil {
		slog.Error("scroll context error", "tool", "scroll", "sessionID", session.LogID(sessionID), "target", label, "step", step, "error", ctxErr)
		return errorResult(ctxErr)
	}
	if locator != nil {
		return handleInteractionError(err, "scroll", label, locator)
	}
	slog.Error("scroll failed", "tool", "scroll", "sessionID", session.LogID(sessionID), "target", label, "step", step, "error", err)
	return errorResult(errors.WrapInteractionError("scroll", label, err))
}

// clickButtons are the mouse buttons click, mouse_click, and mouse_drag
// accept, left first as the default.
var clickButtons = []string{"left", "right", "middle"}

// maxClickCount is the largest clickCount click and mouse_click accept: a
// triple click.
const maxClickCount = 3

// maxTypeDelayMs is the largest delay between keystrokes type accepts.
const maxTypeDelayMs = 1000

// buildClickOptions constructs Playwright LocatorClickOptions from tool
// arguments. A button other than left, right, or middle, or a clickCount that
// is not a whole number from 1 to maxClickCount, returns an
// InvalidParamsError naming it. An argument left out sets no option, so
// Playwright's default applies.
func buildClickOptions(args map[string]any) (playwright.LocatorClickOptions, error) {
	opts := playwright.LocatorClickOptions{}

	button, err := buttonFromArgs(args)
	if err != nil {
		return opts, err
	}
	opts.Button = button

	clickCount, err := rangeIntParam(args, "clickCount", 1, maxClickCount)
	if err != nil {
		return opts, err
	}
	opts.ClickCount = clickCount

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts, nil
}

// buildTypeOptions constructs Playwright LocatorPressSequentiallyOptions from
// tool arguments. A delay that is not a whole number from 0 to maxTypeDelayMs
// returns an InvalidParamsError naming it.
func buildTypeOptions(args map[string]any) (playwright.LocatorPressSequentiallyOptions, error) {
	opts := playwright.LocatorPressSequentiallyOptions{}

	delay, err := rangeIntParam(args, "delay", 0, maxTypeDelayMs)
	if err != nil {
		return opts, err
	}
	if delay != nil {
		opts.Delay = playwright.Float(float64(*delay))
	}

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts, nil
}

// buildFillOptions constructs Playwright LocatorFillOptions from tool arguments.
func buildFillOptions(args map[string]any) playwright.LocatorFillOptions {
	opts := playwright.LocatorFillOptions{}

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts
}

// buildSelectOptionOptions constructs Playwright LocatorSelectOptionOptions from tool arguments.
func buildSelectOptionOptions(args map[string]any) playwright.LocatorSelectOptionOptions {
	opts := playwright.LocatorSelectOptionOptions{}

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts
}

// buildHoverOptions constructs Playwright LocatorHoverOptions from tool arguments.
func buildHoverOptions(args map[string]any) playwright.LocatorHoverOptions {
	opts := playwright.LocatorHoverOptions{}

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts
}

// buildPressOptions constructs Playwright LocatorPressOptions from tool arguments.
func buildPressOptions(args map[string]any) playwright.LocatorPressOptions {
	opts := playwright.LocatorPressOptions{}

	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		opts.Timeout = playwright.Float(timeout)
	}

	return opts
}

// buildKeyWithModifiers combines the key with any modifiers provided.
// Returns a key string in Playwright format (e.g., "Control+Shift+a").
func buildKeyWithModifiers(key string, args map[string]any) string {
	modifiersArg, ok := args["modifiers"]
	if !ok || modifiersArg == nil {
		return key
	}

	// modifiers comes as []interface{} from JSON
	modifiersSlice, ok := modifiersArg.([]interface{})
	if !ok || len(modifiersSlice) == 0 {
		return key
	}

	// Build modifier prefix
	var modifiers []string
	for _, m := range modifiersSlice {
		if modStr, ok := m.(string); ok && modStr != "" {
			modifiers = append(modifiers, modStr)
		}
	}

	if len(modifiers) == 0 {
		return key
	}

	// Combine modifiers with key (e.g., "Control+Shift+a")
	return strings.Join(append(modifiers, key), "+")
}

// newInteractionSessionNotFoundError creates an error result for invalid session ID.
// Uses error code -32001 (Session Not Found).
func newInteractionSessionNotFoundError(sessionID string) *mcp.CallToolResult {
	return mcp.NewToolResultError(errors.FormatErrorForTool(errors.NewSessionNotFoundError(sessionID)))
}

// handleInteractionError classifies interaction errors and returns appropriate error results.
// Element not found errors get code -32002, with their own message when the selector
// matched several elements; timeout errors get code -32003; unclassified interaction
// errors get code -32005. tool is the tool's name and target the label of its element
// target; locator is the target's locator, or nil for page-level actions.
func handleInteractionError(err error, tool, target string, locator playwright.Locator) *mcp.CallToolResult {
	errMsg := strings.ToLower(err.Error())

	// A selector Playwright cannot parse is an invalid parameter. Only an error
	// from a locator call can say so; without a locator the error came from
	// elsewhere, such as the keyboard.
	if locator != nil {
		if paramErr := selectorSyntaxError(err, target); paramErr != nil {
			slog.Error("malformed selector", "tool", tool, "target", target, "error", err)
			return errorResult(paramErr)
		}
	}

	// A selector that matched several elements gets its own -32002 message,
	// describing the first matches so the caller can narrow the selector.
	if strings.Contains(errMsg, "strict mode violation") {
		slog.Error("selector matched several elements", "tool", tool, "target", target, "error", err)
		return errorResult(multipleMatchError(locator, target, strictModeCount(err, locator), err))
	}

	// Check for element not found or not actionable errors
	if isElementStateError(err) {
		slog.Error("element not found or not actionable", "tool", tool, "target", target, "error", err)
		return mcp.NewToolResultError(errors.FormatErrorForTool(
			errors.WrapElementNotFoundError(target, 0, err)))
	}

	// Check for timeout errors
	if strings.Contains(errMsg, "timeout") || strings.Contains(errMsg, "exceeded") {
		slog.Error("interaction timeout", "tool", tool, "target", target, "error", err)
		return mcp.NewToolResultError(errors.FormatErrorForTool(
			errors.WrapTimeoutError(fmt.Sprintf("%s on %s", tool, target), 0, err)))
	}

	// Return generic interaction error for unclassified errors
	slog.Error("interaction failed", "tool", tool, "target", target, "error", err)
	return errorResult(errors.WrapInteractionError(tool, target, err))
}

// elementStateMarkers are in the lower-cased message, before any call log, of
// an element action that failed because of the element's state: it matched
// nothing it could act on, or an element that is not actionable.
var elementStateMarkers = []string{
	"no element matches",
	"element is not attached",
	"element is not visible",
	"element is outside of the viewport",
	"element is not stable",
	"element is not editable",
	"element is disabled",
}

// isElementStateError reports whether err is an element action failure that
// handleInteractionError classifies as [-32002]: its message names a state
// that blocked the action, or its call log shows the element never became
// actionable (neverActionable). The call log is not searched for the markers,
// since it echoes the selector, element previews, and typed text, and its
// "locator resolved to" entry precedes every action, including one that ran
// and then ran out of time, such as a slow type.
func isElementStateError(err error) bool {
	if neverActionable(err) {
		return true
	}
	head, _, _ := strings.Cut(err.Error(), callLogMarker)
	head = strings.ToLower(head)
	for _, marker := range elementStateMarkers {
		if strings.Contains(head, marker) {
			return true
		}
	}
	return false
}

// callLogMarker separates a Playwright error's message from its call log,
// which playwright-go appends one entry per line.
const callLogMarker = "\nCall log:\n"

// callLogRepeatRe matches the count Playwright puts before an entry it
// collapsed from repeats ("2 × waiting for element to be visible, ...").
var callLogRepeatRe = regexp.MustCompile(`^\d+ × `)

// callLogLines returns the lower-cased entries of err's Playwright call log,
// each without its indent, list dash, or repeat count, or nil when err has no
// call log.
func callLogLines(err error) []string {
	_, log, found := strings.Cut(err.Error(), callLogMarker)
	if !found {
		return nil
	}
	lines := strings.Split(log, "\n")
	for i, line := range lines {
		line = strings.TrimPrefix(strings.TrimSpace(line), "-")
		line = callLogRepeatRe.ReplaceAllString(strings.TrimSpace(line), "")
		lines[i] = strings.ToLower(line)
	}
	return lines
}

// isNotActionableLine reports whether a call log entry is one Playwright writes
// while it retries an action on an element that is not actionable yet: a state
// it lacks ("element is not enabled", "element is not stable", ...), another
// element in the way, or a position it cannot scroll to.
func isNotActionableLine(line string) bool {
	return strings.HasPrefix(line, "element is not ") ||
		strings.HasPrefix(line, "element is outside of the viewport") ||
		strings.HasSuffix(line, " intercepts pointer events")
}

// isActionableLine reports whether a call log entry shows the element passed
// its checks on that attempt: Playwright dispatched a pointer action
// ("performing click action"), or select_option found the element ready but
// lacking a requested option ("did not find some options").
func isActionableLine(line string) bool {
	return (strings.HasPrefix(line, "performing ") && strings.HasSuffix(line, " action")) ||
		line == "did not find some options"
}

// neverActionable reports whether err's call log shows the action never ran
// because its element stayed not actionable: the log has a not-actionable entry
// and no later entry showing the element passed its checks. A retry cycle cut
// short by the timeout, after "element is visible, enabled and stable" but
// before the hit-target check of a covered element, still counts, since the
// action was never dispatched. An entry that only says the locator resolved is
// not enough, since Playwright logs that before every action, including one
// that ran and then ran out of time, such as a slow type. Entries are matched
// whole, so text the log echoes from the request or the page, such as the
// selector, an element preview, or the typed text, never matches.
func neverActionable(err error) bool {
	blocked, passed := -1, -1
	for i, line := range callLogLines(err) {
		switch {
		case isNotActionableLine(line):
			blocked = i
		case isActionableLine(line):
			passed = i
		}
	}
	return blocked > passed
}

// elementActionError returns the error result for an element action that
// failed. An action on an element that matched but never became actionable,
// such as a disabled button, runs until Playwright's timeout, by which time the
// call's deadline has passed too; it is still classified by
// handleInteractionError, as [-32002], so the caller learns what blocked it.
// Any other failure after the deadline, including an action that started and
// ran out of time, is a timeout.
func elementActionError(ctx context.Context, err error, tool, sessionID, label string, locator playwright.Locator) *mcp.CallToolResult {
	if !neverActionable(err) {
		if ctxErr := HandleContextError(ctx, fmt.Sprintf("%s on %s", tool, label)); ctxErr != nil {
			slog.Error("element action context error", "tool", tool, "sessionID", session.LogID(sessionID), "target", label, "error", ctxErr)
			return errorResult(ctxErr)
		}
	}
	return handleInteractionError(err, tool, label, locator)
}

// strictModeCountRe reads the match count from a Playwright strict mode violation.
var strictModeCountRe = regexp.MustCompile(`resolved to (\d+) elements`)

// strictModeCount returns how many elements a selector matched in a strict mode
// violation, from the error message or, failing that, by counting the locator.
func strictModeCount(err error, locator playwright.Locator) int {
	if m := strictModeCountRe.FindStringSubmatch(err.Error()); m != nil {
		if n, convErr := strconv.Atoi(m[1]); convErr == nil {
			return n
		}
	}
	if locator != nil {
		if n, countErr := locator.Count(); countErr == nil {
			return n
		}
	}
	return 0
}

// humanApproach is where a humanized click or hover acts: a point inside the
// element's box, reached along a pointer path.
type humanApproach struct {
	// at is the point in the viewport.
	at point
	// box is the element's box, read after it was scrolled into view.
	box playwright.Rect
}

// position returns the point as Playwright's Position, relative to the
// element's top-left, or nil for a nil approach, so Playwright picks the
// point.
func (a *humanApproach) position() *playwright.Position {
	if a == nil {
		return nil
	}
	return &playwright.Position{X: a.at.X - a.box.X, Y: a.at.Y - a.box.Y}
}

// humanizedApproach moves the mouse to the element locator finds the way a
// person would, for click and hover under tools.humanizeInput: it scrolls the
// element into view, reads its box, picks a random point in the box's central
// half (clamped to the viewport), and follows a pointer path there. The
// action then acts at that point through its Position, so there is no final
// jump. An element with no box returns nil and no error, so the action runs
// as it would without the setting and reports what Playwright finds. A
// failure returns the action's error result.
func humanizedApproach(ctx context.Context, page playwright.Page, locator playwright.Locator, tool, sessionID, label string) (*humanApproach, *mcp.CallToolResult) {
	timeout := PlaywrightTimeoutFromContext(ctx)
	if err := locator.ScrollIntoViewIfNeeded(playwright.LocatorScrollIntoViewIfNeededOptions{Timeout: timeout}); err != nil {
		return nil, elementActionError(ctx, err, tool, sessionID, label, locator)
	}
	box, err := locator.BoundingBox(playwright.LocatorBoundingBoxOptions{Timeout: timeout})
	if err != nil {
		return nil, elementActionError(ctx, err, tool, sessionID, label, locator)
	}
	if box == nil {
		return nil, nil
	}
	viewport, errResult := viewportOrResult(ctx, page, tool, sessionID, fmt.Sprintf("%s on %s", tool, label))
	if errResult != nil {
		return nil, errResult
	}

	rng := newPathRand()
	at := viewport.clamp(point{
		X: box.X + box.Width*(0.25+0.5*rng.Float64()),
		Y: box.Y + box.Height*(0.25+0.5*rng.Float64()),
	})
	moves, err := movePointer(ctx, page, rng, at, viewport, pathBudget(ctx, 1))
	if err != nil {
		if ctxErr := HandleContextError(ctx, fmt.Sprintf("%s on %s", tool, label)); ctxErr != nil {
			slog.Error("humanized approach context error", "tool", tool, "sessionID", session.LogID(sessionID), "target", label, "error", ctxErr)
			return nil, errorResult(ctxErr)
		}
		slog.Error("humanized approach failed", "tool", tool, "sessionID", session.LogID(sessionID), "target", label, "error", err)
		return nil, errorResult(errors.WrapInteractionError(tool, label, err))
	}
	slog.Debug("humanized approach", "tool", tool, "sessionID", session.LogID(sessionID), "target", label, "moves", moves)
	return &humanApproach{at: at, box: *box}, nil
}

const (
	// minKeyPause and maxKeyPause bound the random pause between the keys of
	// a humanized fill.
	minKeyPause = 30 * time.Millisecond
	maxKeyPause = 120 * time.Millisecond
	// keyReserve is the time a humanized fill keeps before the call's
	// deadline for the state summary.
	keyReserve = 500 * time.Millisecond
)

// typeHumanly types value into the element locator finds one character at a
// time with PressSequentially, pausing a random minKeyPause to maxKeyPause
// between keys. When the time left before the call's deadline, less
// keyReserve and the time the remaining keys take to send (measured as the
// keys go), cannot fit the remaining pauses, every remaining pause shrinks by
// the same factor, down to 0, so the value is always typed in full. The factor
// is checked again before each pause and never grows. Contenteditable
// elements take the same keystrokes.
func typeHumanly(ctx context.Context, locator playwright.Locator, value string, rng *rand.Rand) error {
	keys := []rune(value)
	pauses := make([]time.Duration, max(len(keys)-1, 0))
	var pending time.Duration
	for i := range pauses {
		pauses[i] = minKeyPause + time.Duration(rng.Int64N(int64(maxKeyPause-minKeyPause)+1))
		pending += pauses[i]
	}
	deadline, hasDeadline := ctx.Deadline()
	factor := 1.0
	var sent time.Duration
	for i, key := range keys {
		if i > 0 {
			pause := pauses[i-1]
			if hasDeadline && pending > 0 {
				perKey := sent / time.Duration(i)
				room := time.Until(deadline) - keyReserve - perKey*time.Duration(len(keys)-i)
				factor = min(factor, max(0, float64(room)/float64(pending)))
			}
			pending -= pause
			if err := sleepContext(ctx, time.Duration(float64(pause)*factor)); err != nil {
				return err
			}
		}
		start := time.Now()
		if err := locator.PressSequentially(string(key), playwright.LocatorPressSequentiallyOptions{Timeout: PlaywrightTimeoutFromContext(ctx)}); err != nil {
			return err
		}
		sent += time.Since(start)
	}
	return nil
}

// fillKindJS classifies the element a humanized fill targets: "value" for an
// <input> whose value Playwright's fill sets directly rather than typing it
// (color, date, datetime-local, month, range, time, week), "input" for any
// other <input>, and "other" for anything else. It returns only these fixed
// strings, so a page cannot make it return its own text.
const fillKindJS = `(el) => {
	if (!(el instanceof HTMLInputElement)) return 'other';
	return ['color', 'date', 'datetime-local', 'month', 'range', 'time', 'week'].includes(el.type) ? 'value' : 'input';
}`

// typesKeys reports whether a humanized fill types value key by key into an
// element fillKindJS classified as kind. An <input> Playwright sets the value
// of, an <input> given a value with a line break, which typing would turn
// into Enter where Playwright's fill drops it, and any element given a value
// with a tab, which typing would turn into a focus move, are filled as without
// the setting; so is an element whose kind did not read as one of the three.
func typesKeys(kind any, value string) bool {
	if strings.Contains(value, "\t") {
		return false
	}
	k, _ := kind.(string)
	switch k {
	case "other":
		return true
	case "input":
		return !strings.ContainsAny(value, "\r\n")
	default:
		return false
	}
}

// crlfReplacer turns each \r\n or lone \r line break into \n.
var crlfReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// typedValue returns value as a humanized fill types it: every line break as
// one \n, so a \r\n break is one Enter press, as Playwright's fill gives one
// newline for it.
func typedValue(value string) string {
	return crlfReplacer.Replace(value)
}
