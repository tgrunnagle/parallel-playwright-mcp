// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// errorResult renders any error as a tool error result through FormatErrorForTool,
// so every tool error string starts with its [<code>]. A multi-match error
// that describes its matches gets them as a second content block, a JSON array
// of {"tag", "text"}: their text is page content, so it stays out of the
// error's sentence.
func errorResult(err error) *mcp.CallToolResult {
	result := mcp.NewToolResultError(errors.FormatErrorForTool(err))
	var notFound *errors.ElementNotFoundError
	if stderrors.As(err, &notFound) && len(notFound.Matches) > 0 {
		if raw, jsonErr := json.Marshal(notFound.Matches); jsonErr == nil {
			result.Content = append(result.Content, mcp.NewTextContent(string(raw)))
		}
	}
	return result
}

// requiredParamResult is the -32602 error for a missing required parameter.
func requiredParamResult(name string) *mcp.CallToolResult {
	return errorResult(errors.NewInvalidParamsError(name, name+" is required"))
}

// paramErrorResult is the -32602 error for a parameter with a rejected value,
// the reason cut by cutErrorText.
func paramErrorResult(name, reason string) *mcp.CallToolResult {
	return errorResult(errors.NewInvalidParamsError(name, cutErrorText(reason)))
}

// internalErrorResult is the -32603 error for an unexpected server-side
// failure, its text cut by cutErrorText.
func internalErrorResult(format string, args ...any) *mcp.CallToolResult {
	err := fmt.Errorf(format, args...)
	if msg := err.Error(); utf8.RuneCountInString(msg) > maxErrorTextChars {
		err = stderrors.New(cutErrorText(msg))
	}
	return errorResult(err)
}

// maxErrorTextChars is the most characters of an error's text a tool result
// or log line carries. An error can hold text the page controls.
const maxErrorTextChars = 4096

// cutErrorText returns s cut to maxErrorTextChars characters, the last one
// … when it cut.
func cutErrorText(s string) string {
	if utf8.RuneCountInString(s) <= maxErrorTextChars {
		return s
	}
	return runeSlice(s, 0, maxErrorTextChars-1) + "…"
}

// noActivePageResult is the -32603 error for a session without an active page.
func noActivePageResult() *mcp.CallToolResult {
	return internalErrorResult("no active page in session")
}

// sessionLimitResult returns the -32603 error for a create refused by the
// session limit, and false when err is not a limit error. The limit is
// server-wide and may be held by other clients, so the message says to close a
// session the agent no longer needs or retry later.
func sessionLimitResult(err error) (*mcp.CallToolResult, bool) {
	var limitErr *session.LimitError
	if !stderrors.As(err, &limitErr) {
		return nil, false
	}
	var text string
	switch limitErr.Limit {
	case session.LimitMaxPerPrincipal:
		text = fmt.Sprintf("[%d] Session limit reached: you hold your limit of %s (%d) browser sessions, temporary ones included. %s",
			errors.CodeInternalError, limitErr.Limit, limitErr.Value, errors.SessionLimitSuggestion(true))
	default:
		text = fmt.Sprintf("[%d] Session limit reached: the server-wide limit of %s (%d) browser sessions is in use. %s",
			errors.CodeInternalError, limitErr.Limit, limitErr.Value, errors.SessionLimitSuggestion(false))
	}
	if note := limitErr.FinishingNote(); note != "" {
		text += " " + note
	}
	return mcp.NewToolResultError(text), true
}

// createSessionOperation names a browser session creation in a timeout error.
const createSessionOperation = "creating a browser session"

// engineErrorResult returns the error for a session creation its browser
// engine refused, and false for any other error: [-32003] when the engine is
// not responding, which the pool reports at once rather than at the call's
// deadline, so the text advises a later retry rather than a longer timeout;
// and [-32603] when the engine was lost during the creation, after which the
// next creation launches a new engine.
func engineErrorResult(err error) (*mcp.CallToolResult, bool) {
	var unresponsive *browser.EngineUnresponsiveError
	if stderrors.As(err, &unresponsive) {
		return mcp.NewToolResultError(fmt.Sprintf("[%d] Failed to create session: %s. A longer timeout will not help: "+
			"retry later; /health answers 503 until the engine answers again.",
			errors.CodeTimeout, unresponsive)), true
	}
	if stderrors.Is(err, browser.ErrEngineLost) {
		return mcp.NewToolResultError(fmt.Sprintf("[%d] Failed to create session: %s. Retry: the next session starts a new browser engine.",
			errors.CodeInternalError, browser.ErrEngineLost)), true
	}
	return nil, false
}

// sessionCreateTimeoutResult returns the [-32003] error for a session creation
// that ended because the call's context did, and false for any other error.
// The browser may not be answering; the creation finishes in the background.
func sessionCreateTimeoutResult(err error) (*mcp.CallToolResult, bool) {
	if !stderrors.Is(err, context.DeadlineExceeded) && !stderrors.Is(err, context.Canceled) {
		return nil, false
	}
	return errorResult(errors.WrapTimeoutError(createSessionOperation, 0, err)), true
}
