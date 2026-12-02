// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// Timeout Strategy
//
// Tools use two complementary timeout mechanisms:
//  1. Go context deadlines (via ApplyTimeout) - acts as a server-side backstop
//  2. Playwright native timeout options (via opts.Timeout in build*Options) - controls
//     the browser-side operation timeout
//
// Both are set from the same timeout parameter, ensuring alignment. The Playwright
// timeout typically triggers first for browser operations, while the context deadline
// catches cases where Playwright doesn't respect its own timeout (e.g., hung processes).
//
// Configuration is available via YAML (session.timeout section) and environment variables:
//   - MCP_TIMEOUT_DEFAULT: Default timeout for general operations (ms)
//   - MCP_TIMEOUT_NAVIGATION: Navigation timeout for page loads (ms)
//   - MCP_TIMEOUT_ELEMENT: Element wait timeout (ms)
//   - MCP_TIMEOUT_SCRIPT: Script execution timeout (ms)

// MaxTimeoutMs is the largest timeout, in milliseconds, that a tool call's
// timeout argument or the server's session.timeout settings may set.
const MaxTimeoutMs = 600000

// TimeoutCategory represents different categories of timeouts.
type TimeoutCategory string

const (
	TimeoutDefault    TimeoutCategory = "default"
	TimeoutNavigation TimeoutCategory = "navigation"
	TimeoutElement    TimeoutCategory = "element"
	TimeoutScript     TimeoutCategory = "script"
)

// TimeoutConfig holds timeout settings for different operation categories.
type TimeoutConfig struct {
	// Default timeout for general operations
	Default time.Duration

	// Navigation timeout for page loads
	Navigation time.Duration

	// Element timeout for waiting on elements
	Element time.Duration

	// Script timeout for JavaScript execution
	Script time.Duration
}

// DefaultTimeoutConfig returns a TimeoutConfig with sensible defaults.
func DefaultTimeoutConfig() *TimeoutConfig {
	return &TimeoutConfig{
		Default:    30 * time.Second,
		Navigation: 30 * time.Second,
		Element:    5 * time.Second,
		Script:     30 * time.Second,
	}
}

// GetCategoryTimeout returns the timeout for a specific category.
func (c *TimeoutConfig) GetCategoryTimeout(category TimeoutCategory) time.Duration {
	switch category {
	case TimeoutNavigation:
		return c.Navigation
	case TimeoutElement:
		return c.Element
	case TimeoutScript:
		return c.Script
	default:
		return c.Default
	}
}

// WithTimeout creates a context with a timeout, using the earlier of:
// - The existing context deadline (if any)
// - The configured timeout for the category
// - The override value (if provided and > 0)
//
// Always call the returned cancel function to release resources.
func WithTimeout(ctx context.Context, config *TimeoutConfig, category TimeoutCategory, overrideMs *int) (context.Context, context.CancelFunc) {
	if config == nil {
		config = DefaultTimeoutConfig()
	}

	// Determine the timeout to use
	timeout := config.GetCategoryTimeout(category)

	// Apply override if provided
	if overrideMs != nil && *overrideMs > 0 {
		timeout = time.Duration(*overrideMs) * time.Millisecond
	}

	// Check if context already has an earlier deadline
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining < timeout {
			// Existing deadline is earlier, just return a cancel function
			// that doesn't change the deadline
			return context.WithCancel(ctx)
		}
	}

	return context.WithTimeout(ctx, timeout)
}

// GetTimeout extracts a timeout value from tool arguments.
// Returns the argument value if present and valid, otherwise returns default.
func GetTimeout(args map[string]any, defaultMs int) time.Duration {
	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		return time.Duration(timeout) * time.Millisecond
	}
	return time.Duration(defaultMs) * time.Millisecond
}

// GetTimeoutPtr extracts a timeout value from tool arguments as a pointer.
// Returns nil if timeout argument is not present.
// Useful for optional override detection.
func GetTimeoutPtr(args map[string]any) *int {
	if timeout, ok := args["timeout"].(float64); ok && timeout > 0 {
		ms := int(timeout)
		return &ms
	}
	return nil
}

// HandleContextError converts context errors to appropriate MCP errors.
// - context.DeadlineExceeded -> TimeoutError
// - context.Canceled -> TimeoutError (treat cancellation as timeout from client perspective)
// Returns nil if the context error is nil.
func HandleContextError(ctx context.Context, operation string) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}

	switch err {
	case context.DeadlineExceeded:
		return errors.NewTimeoutError(operation, 0)
	case context.Canceled:
		// Client cancellation - report as timeout with context
		return &errors.TimeoutError{
			Operation: operation,
			Err:       err,
		}
	default:
		return err
	}
}

// validateTimeoutArg returns an InvalidParamsError when args carries a
// timeout that is not a number of milliseconds from 1 to MaxTimeoutMs. An
// absent or null timeout is valid: the call uses its category's default.
func validateTimeoutArg(args map[string]any) error {
	raw, ok := args["timeout"]
	if !ok || raw == nil {
		return nil
	}
	reason := fmt.Sprintf("timeout must be a number of milliseconds from 1 to %d", MaxTimeoutMs)
	var ms float64
	switch n := raw.(type) {
	case float64:
		ms = n
	case int:
		ms = float64(n)
	case int64:
		ms = float64(n)
	default:
		return errors.NewInvalidParamsError("timeout", reason)
	}
	if ms < 1 || ms > MaxTimeoutMs {
		return errors.NewInvalidParamsError("timeout", reason)
	}
	return nil
}

// withTimeoutCheck wraps a tool handler so a timeout argument outside the
// accepted range is rejected with [-32602] before the handler runs. Registry
// wraps every handler with it, so the check runs once for every tool.
func withTimeoutCheck(handler server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if err := validateTimeoutArg(req.GetArguments()); err != nil {
			return errorResult(err), nil
		}
		return handler(ctx, req)
	}
}

// timeoutParam declares the timeout argument that ApplyTimeout reads. Every
// tool whose handler calls ApplyTimeout declares it, naming its category's
// built-in default; the server's session.timeout config can change that default.
func timeoutParam(category TimeoutCategory) mcp.ToolOption {
	ms := DefaultTimeoutConfig().GetCategoryTimeout(category).Milliseconds()
	return mcp.WithNumber("timeout",
		mcp.Description(fmt.Sprintf("Maximum time for the call in milliseconds, from 1 to %d (default: %d, or the server's configured %s timeout)", MaxTimeoutMs, ms, category)),
		mcp.Min(1),
		mcp.Max(MaxTimeoutMs),
	)
}

// ApplyTimeout is a convenience function for tools to apply timeout handling.
// It extracts the timeout from args, applies the category default, and returns
// a context with the appropriate deadline.
//
// Usage in tool handler:
//
//	ctx, cancel := ApplyTimeout(ctx, req.Params.Arguments, tools.TimeoutNavigation, config)
//	defer cancel()
func ApplyTimeout(ctx context.Context, args map[string]any, category TimeoutCategory, config *TimeoutConfig) (context.Context, context.CancelFunc) {
	overrideMs := GetTimeoutPtr(args)
	return WithTimeout(ctx, config, category, overrideMs)
}

// PlaywrightTimeoutFromContext returns the remaining time from the context
// deadline as a Playwright-compatible timeout in milliseconds (*float64).
// Returns nil if context has no deadline, allowing Playwright to use its own default.
// This ensures Go context deadlines propagate to Playwright operations.
func PlaywrightTimeoutFromContext(ctx context.Context) *float64 {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := float64(time.Until(deadline).Milliseconds())
		if remaining > 0 {
			return &remaining
		}
		// Deadline already passed, return minimal timeout to trigger immediate failure
		zero := float64(1)
		return &zero
	}
	return nil
}
