// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// targetParams names both targeting parameters in validation errors.
const targetParams = "selector, ref"

// refParamDescription describes the ref argument of the interaction tools.
func refParamDescription() string {
	return "Element ref from " +
		toolClauseOr("get_accessibility_tree", "get_accessibility_tree (or an action's includeSnapshot)", "an action's includeSnapshot") +
		", such as e3 or f1e2. Use instead of selector"
}

// interactionOutcomesDescription names the error codes an interaction tool
// returns, as handleInteractionError and the target checks classify them. It
// ends targetDescription and press_key's targeting sentence.
const interactionOutcomesDescription = "an invalid argument, a malformed selector, or a wrong combination of selector and ref returns [-32602]; " +
	"a stale ref fails at once with [-32002], as does a selector matching several elements or an element that matched " +
	"but cannot take the action (hidden, disabled, not editable, or covered by another element); " +
	"a selector that matches nothing waits for the timeout and returns [-32003]; " +
	"any other failed action returns [-32005], and an unknown sessionId [-32001]"

// targetDescription ends the description of each interaction tool that needs a
// target element, before openedTabDescription.
func targetDescription() string {
	return "Target the element with exactly one of selector or ref, a ref " +
		errors.ToolClause("get_accessibility_tree", "coming from get_accessibility_tree and ") + "going stale " +
		"once the page changes; " + interactionOutcomesDescription + "."
}

// selectorSyntaxDescription documents the selector syntax. Every selector
// parameter goes through page.Locator, so they all share it.
const selectorSyntaxDescription = `Playwright selector syntax: role=button[name="Save"] (recommended: matches by ARIA role and accessible name), ` +
	`text=Sign in (visible text), CSS such as #email or .item, or XPath such as //h1`

// elementTarget is the element an interaction tool acts on: a selector, or an
// element ref from a snapshot.
type elementTarget struct {
	// Selector is the Playwright selector that locates the element: the caller's
	// selector, or aria-ref=<ref> for a ref.
	Selector string
	// Ref is the element ref, empty for a selector target.
	Ref string
	// Label names the target in messages: the selector, or ref=<ref>.
	Label string
}

// isZero reports whether no target was given.
func (t elementTarget) isZero() bool {
	return t.Selector == ""
}

// resolveTarget reads the selector and ref arguments. Exactly one is required;
// when optional is true, neither is also accepted and yields the zero target. A
// ref must have the e<n> or f<k>e<n> form, so it cannot smuggle in another selector
// engine or a chained selector. Validation happens before any page access.
func resolveTarget(args map[string]any, optional bool) (elementTarget, error) {
	selector, _ := args["selector"].(string)
	ref, _ := args["ref"].(string)

	switch {
	case selector != "" && ref != "":
		return elementTarget{}, errors.NewInvalidParamsError(targetParams, "provide exactly one of selector or ref, not both")
	case selector == "" && ref == "":
		if optional {
			return elementTarget{}, nil
		}
		return elementTarget{}, errors.NewInvalidParamsError(targetParams, "exactly one of selector or ref is required")
	case ref != "":
		if !refPattern.MatchString(ref) {
			return elementTarget{}, errors.NewInvalidParamsError("ref",
				fmt.Sprintf("%q is not an element ref; refs look like e3 or f1e2", ref))
		}
		return elementTarget{Selector: refSelector(ref), Ref: ref, Label: "ref=" + ref}, nil
	default:
		return elementTarget{Selector: selector, Label: selector}, nil
	}
}

// locate returns the locator for the target. A ref that resolves to no element
// fails at once with the stale-ref error, instead of waiting out the timeout, and
// so does one whose frame has detached. Any other failure to count the ref, such
// as a closed page, is an interaction error: a new snapshot would not help.
func (t elementTarget) locate(page playwright.Page) (playwright.Locator, error) {
	loc := page.Locator(t.Selector)
	if t.Ref == "" {
		return loc, nil
	}
	count, err := loc.Count()
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "detached") {
			stale := errors.NewStaleRefError(t.Ref)
			stale.Err = err
			return nil, stale
		}
		return nil, errors.WrapInteractionError("resolve ref", t.Label, err)
	}
	if count == 0 {
		return nil, errors.NewStaleRefError(t.Ref)
	}
	return loc, nil
}

// firstMatch returns a handle to the first element selector matches, using the
// same selector syntax as the interaction tools. A selector that matches nothing
// fails at once with [-32002], instead of waiting out timeout as a locator would;
// timeout bounds only the wait for an element that disappears after it is
// counted, and running out of it returns [-32003]. The caller disposes of the
// handle.
func firstMatch(page playwright.Page, selector string, timeout *float64) (playwright.ElementHandle, error) {
	element, _, err := firstMatchCounted(page, selector, timeout)
	return element, err
}

// firstMatchCounted is firstMatch that also returns how many elements selector
// matched when it was counted.
func firstMatchCounted(page playwright.Page, selector string, timeout *float64) (playwright.ElementHandle, int, error) {
	first, count, err := firstMatchLocator(page, selector)
	if err != nil {
		return nil, 0, err
	}
	element, err := first.ElementHandle(playwright.LocatorElementHandleOptions{Timeout: timeout})
	if err != nil {
		// Match the error types, not the text: the text names the selector,
		// which may itself contain "timeout".
		if stderrors.Is(err, playwright.ErrTimeout) || stderrors.Is(err, context.DeadlineExceeded) {
			ms := 0
			if timeout != nil {
				ms = int(*timeout)
			}
			return nil, 0, errors.WrapTimeoutError("waiting for "+selector, ms, err)
		}
		return nil, 0, errors.WrapElementNotFoundError(selector, 0, err)
	}
	return element, count, nil
}

// firstMatchLocator returns a locator for the first element selector matches,
// and how many elements it matched when counted. A selector that matches
// nothing fails at once with [-32002], and one Playwright cannot parse with
// [-32602].
func firstMatchLocator(page playwright.Page, selector string) (playwright.Locator, int, error) {
	loc := page.Locator(selector)
	count, err := loc.Count()
	if err != nil {
		if paramErr := selectorSyntaxError(err, selector); paramErr != nil {
			return nil, 0, paramErr
		}
		return nil, 0, errors.WrapElementNotFoundError("", 0, err)
	}
	if count == 0 {
		return nil, 0, errors.NewElementNotFoundError(selector, 0)
	}
	return loc.First(), count, nil
}

// targetFromArgs reads the target of an interaction tool call, as resolveTarget
// does, and returns a logged error result when the arguments are invalid.
func targetFromArgs(args map[string]any, optional bool, tool, sessionID string) (elementTarget, *mcp.CallToolResult) {
	target, err := resolveTarget(args, optional)
	if err != nil {
		slog.Error("invalid element target", "tool", tool, "sessionID", session.LogID(sessionID), "error", err)
		return elementTarget{}, errorResult(err)
	}
	return target, nil
}

// elementAction is an interaction tool call that is ready to act on its target.
type elementAction struct {
	// page is the session's active page.
	page playwright.Page
	// locator locates the target; nil for the zero target.
	locator playwright.Locator
	// rec records the action for its state summary.
	rec *actionRecorder
}

// beginElementAction looks up the session's active page, starts recording the
// action, and locates target unless it is the zero target. When a step fails it
// returns a logged error result instead.
func beginElementAction(ctx context.Context, mgr session.BrowserSessionManager, sessionID, tool string, target elementTarget,
	args map[string]any, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) (*elementAction, *mcp.CallToolResult) {
	sess, ok := mgr.GetSession(ctx, sessionID)
	if !ok {
		slog.Error("session not found", "tool", tool, "sessionID", session.LogID(sessionID))
		return nil, newInteractionSessionNotFoundError(sessionID)
	}

	page := sess.ActivePage()
	if page == nil {
		slog.Error("no active page in session", "tool", tool, "sessionID", session.LogID(sessionID))
		return nil, noActivePageResult()
	}

	act := &elementAction{page: page, rec: startAction(ctx, sess, page, tool, target.Label, args, timeoutConfig, responseConfig)}
	if target.isZero() {
		return act, nil
	}
	locator, err := target.locate(page)
	if err != nil {
		slog.Error("element target did not resolve", "tool", tool, "sessionID", session.LogID(sessionID), "target", target.Label, "error", err)
		return nil, errorResult(err)
	}
	act.locator = locator
	return act, nil
}

// selectorParseMarkers are in the message of the error a locator call returns
// when Playwright cannot parse its selector: its selector parser's messages,
// and Chromium's message for an XPath expression that does not compile.
var selectorParseMarkers = []string{
	"while parsing selector",
	"while parsing css selector",
	"Malformed selector",
	"Unknown engine",
	"is not a valid XPath expression",
}

// selectorSyntaxError returns the [-32602] error naming selector, with the
// parser's message as the reason, when err says Playwright could not parse
// selector, and nil otherwise. Pass it only errors returned by locator calls:
// an error from a script evaluated in the page carries the script's message,
// which may mention a selector the script built.
//
// Playwright's messages echo the selector, so a well-formed selector whose text
// contains a marker, such as text=Unknown engine, must not count: only the
// first line is read (the call log follows it), a strict mode violation or a
// timeout is never a parse error, and the selector's own text is removed
// before the markers are matched. The strict mode check reads the message's
// start, after Playwright's "playwright: " and "Error: " prefixes, since the
// echoed selector may be escaped and so survive the removal.
func selectorSyntaxError(err error, selector string) *errors.InvalidParamsError {
	if stderrors.Is(err, playwright.ErrTimeout) {
		return nil
	}
	reason, _, _ := strings.Cut(err.Error(), "\n")
	reason = strings.TrimSpace(strings.TrimPrefix(reason, "playwright: "))
	head := strings.ToLower(strings.TrimPrefix(reason, "Error: "))
	if strings.HasPrefix(head, "strict mode violation") || strings.HasPrefix(head, "timeout") {
		return nil
	}
	scan := reason
	if selector != "" {
		scan = strings.ReplaceAll(scan, selector, "")
	}
	for _, marker := range selectorParseMarkers {
		if strings.Contains(scan, marker) {
			return errors.NewInvalidParamsError("selector", reason)
		}
	}
	return nil
}
