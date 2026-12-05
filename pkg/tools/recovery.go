package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// panicResultText is the result of a tool call that panicked. It is fixed:
// the panic value can quote page content, so it goes only to the log. mcp-go's
// server.WithRecovery is not used because it sends the panic value.
const panicResultText = "[-32603] Internal server error. An unexpected error occurred. Check server logs for details."

// toolNameKey is the context key withRecovery stores the tool's name under,
// so a panic recovered deeper in the call is logged with it.
type toolNameKey struct{}

// toolFromContext returns the name of the tool whose call ctx belongs to, or
// the empty string outside a tool call.
func toolFromContext(ctx context.Context) string {
	name, _ := ctx.Value(toolNameKey{}).(string)
	return name
}

// logPanic logs one recovered panic, with the tool, the panic value cut to
// maxErrorTextChars, and the stack.
func logPanic(tool string, value any) {
	slog.Error("panic recovered in a tool call",
		"tool", tool,
		"panic", cutErrorText(fmt.Sprint(value)),
		"stack", string(debug.Stack()),
	)
}

// withRecovery returns handler with a panic in it turned into the fixed
// panicResultText error result, logged once. Registry wraps every handler with
// it outermost, so a panic in the timeout check or the call limit is recovered
// too. The call's context carries tool's name for callWithContext's log line.
func withRecovery(tool string, handler server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		defer func() {
			if v := recover(); v != nil {
				logPanic(tool, v)
				result, err = mcp.NewToolResultError(panicResultText), nil
			}
		}()
		return handler(context.WithValue(ctx, toolNameKey{}, tool), req)
	}
}

// wrapHandler returns handler wrapped by wrappers, the first outermost, inside
// withRecovery.
func wrapHandler(tool string, handler server.ToolHandlerFunc, wrappers ...func(server.ToolHandlerFunc) server.ToolHandlerFunc) server.ToolHandlerFunc {
	for i := len(wrappers) - 1; i >= 0; i-- {
		handler = wrappers[i](handler)
	}
	return withRecovery(tool, handler)
}

// errCallPanicked is the error a call that panicked returns; the panic value
// goes only to the log.
var errCallPanicked = errors.New("the call failed unexpectedly; check server logs for details")

// safeCall runs call and returns its result, or errCallPanicked, logged with
// tool, when it panics. Every goroutine in this package that calls Playwright
// runs its call through it, through callWithContext or directly.
func safeCall(tool string, call func() (any, error)) (v any, err error) {
	defer func() {
		if p := recover(); p != nil {
			logPanic(tool, p)
			v, err = nil, errCallPanicked
		}
	}()
	return call()
}
