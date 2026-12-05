package tools

import (
	"context"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// The settings the call limits come from, named in refusals and warnings.
const (
	callLimitTotalSetting = "tools.maxConcurrentCalls"
	callLimitShareSetting = "tools.maxConcurrentCallsPerPrincipal"
)

// CallLimits bounds the tool calls in flight at once. A nil *CallLimits, or a
// tier of zero or less, is no limit.
type CallLimits struct {
	// Total is the most calls in flight server-wide: tools.maxConcurrentCalls.
	Total int
	// PerPrincipal is the most calls one principal has in flight:
	// tools.maxConcurrentCallsPerPrincipal with auth on, 0 with auth off.
	PerPrincipal int
}

// callLimiter admits or refuses tool calls by the call limits. One is shared
// by every handler Registry returns, so the limits count every tool.
type callLimiter struct {
	limits CallLimits
	slots  *principalLimiter
	warner *limitWarner
}

// newCallLimiter returns the limiter for limits; nil limits set none.
func newCallLimiter(limits *CallLimits) *callLimiter {
	var l CallLimits
	if limits != nil {
		l = *limits
	}
	return &callLimiter{
		limits: l,
		slots:  newPrincipalLimiter(l.Total, l.PerPrincipal),
		warner: &limitWarner{},
	}
}

// wrap returns handler with a call slot held from when the call is admitted
// until handler returns, panics included. A call over a limit is refused at
// once with [-32603], and handler does not run.
func (c *callLimiter) wrap(handler server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		release, tier := c.slots.tryAcquire(principalOf(ctx))
		if tier != tierNone {
			return c.refuse(ctx, req.Params.Name, tier), nil
		}
		defer release()
		return handler(ctx, req)
	}
}

// refuse logs a call refused by tier and returns its result. The text names no
// tool, since the limit counts every tool.
func (c *callLimiter) refuse(ctx context.Context, tool string, tier limitTier) *mcp.CallToolResult {
	var text, setting string
	var value int
	switch tier {
	case tierShare:
		setting, value = callLimitShareSetting, c.limits.PerPrincipal
		text = fmt.Sprintf("[%d] Call limit reached: you have your limit of %s (%d) tool calls in flight. Wait for one to finish, then retry.",
			errors.CodeInternalError, setting, value)
	default:
		setting, value = callLimitTotalSetting, c.limits.Total
		text = fmt.Sprintf("[%d] Call limit reached: the server-wide limit of %s (%d) tool calls is in flight. Retry shortly; the calls may belong to other clients.",
			errors.CodeInternalError, setting, value)
	}
	c.warner.refused(ctx, setting, value, "tool call refused by the call limit", "tool calls refused by the call limit", "tool", tool)
	return mcp.NewToolResultError(text)
}
