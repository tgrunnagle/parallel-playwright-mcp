// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	stderrors "errors"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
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

// sessionLimitResult returns the -32603 error for a create refused by a
// session limit, and false when err is not a limit error. The per-connection
// message points the agent at session_close; the total limit may be held by
// other connections, so its message says to retry later instead.
func sessionLimitResult(err error) (*mcp.CallToolResult, bool) {
	var limitErr *session.LimitError
	if !stderrors.As(err, &limitErr) {
		return nil, false
	}
	var text string
	if limitErr.Limit == session.LimitMaxPerConnection {
		text = fmt.Sprintf("[%d] Session limit reached: this connection already holds maxPerConnection (%d) browser sessions. "+
			"Close one of its sessions with session_close, then retry.", errors.CodeInternalError, limitErr.Value)
	} else {
		text = fmt.Sprintf("[%d] Session limit reached: the server-wide limit of maxTotal (%d) browser sessions is in use. "+
			"Retry later; the sessions may belong to other connections.", errors.CodeInternalError, limitErr.Value)
	}
	return mcp.NewToolResultError(text), true
}
