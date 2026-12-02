// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	stderrors "errors"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// errorResult renders any error as a tool error result through FormatErrorForTool,
// so every tool error string starts with its [<code>].
func errorResult(err error) *mcp.CallToolResult {
	return mcp.NewToolResultError(errors.FormatErrorForTool(err))
}

// requiredParamResult is the -32602 error for a missing required parameter.
func requiredParamResult(name string) *mcp.CallToolResult {
	return errorResult(errors.NewInvalidParamsError(name, name+" is required"))
}

// paramErrorResult is the -32602 error for a parameter with a rejected value.
func paramErrorResult(name, reason string) *mcp.CallToolResult {
	return errorResult(errors.NewInvalidParamsError(name, reason))
}

// internalErrorResult is the -32603 error for an unexpected server-side failure.
func internalErrorResult(format string, args ...any) *mcp.CallToolResult {
	return errorResult(fmt.Errorf(format, args...))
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
		text = fmt.Sprintf("[%d] Session limit reached: you hold your limit of %s (%d) browser sessions, temporary ones included. "+
			"Close one of your sessions with session_close; session_list lists them.",
			errors.CodeInternalError, limitErr.Limit, limitErr.Value)
	default:
		text = fmt.Sprintf("[%d] Session limit reached: the server-wide limit of %s (%d) browser sessions is in use. "+
			"Close a session you no longer need with session_close, or retry later; the sessions may belong to other clients.",
			errors.CodeInternalError, limitErr.Limit, limitErr.Value)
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
			"retry later; /health reports the engine as unresponsive until it answers again.",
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
