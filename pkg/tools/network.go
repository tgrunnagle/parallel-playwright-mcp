// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"regexp"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// networkLogOutput represents a network log entry formatted for JSON output.
// Duration is converted to milliseconds for easier consumption by clients.
type networkLogOutput struct {
	Timestamp    string `json:"timestamp"`
	Method       string `json:"method"`
	URL          string `json:"url"`
	Status       int    `json:"status"`
	DurationMs   int64  `json:"durationMs"`
	RequestSize  int64  `json:"requestSize"`
	ResponseSize int64  `json:"responseSize"`
	ResourceType string `json:"resourceType"`
	Blocked      bool   `json:"blocked,omitempty"`
}

// GetNetworkLogsTool returns the get_network_logs MCP tool definition.
func GetNetworkLogsTool() mcp.Tool {
	return mcp.NewTool("get_network_logs",
		readOnlyLocalHints.option(),
		timeoutParam(TimeoutDefault),
		mcp.WithDescription("Return the session's captured network requests and responses as a JSON array with method, URL, status, and resource type, optionally filtered by URL or status; a request the session's blockResources aborted has status 0 and blocked: true, "+
			"a WebSocket the page opens adds a resourceType websocket entry (method GET, its ws: or wss: URL, status 0) when it is created, "+
			"and while private network addresses are refused, a connection the server refuses adds a resourceType connection entry (url host:port, method CONNECT or the request's, status 0, blocked: true), "+
			"at most one per target every 10 seconds, which shows refusals no page reports, such as a service worker's. "+
			"Use it to debug failed or unexpected requests"+
			errors.ToolClause("get_console_logs", "; get_console_logs covers script errors and log output")+". "+
			"Only the most recent 100 requests are kept, each URL cut to 2000 characters and each method to 32 when stored, a cut value ending with …; the URL filter matches the stored URL. "+
			"An unknown session returns [-32001], and a bad limit, offset, or filter, including a urlPattern that is not a valid regular expression or a status that is not a whole number, returns [-32602]."),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID to retrieve logs from"),
		),
		mcp.WithNumber("limit",
			mcp.Description("Maximum number of entries to return (default: 50). It has no upper bound; output stops at the response budget"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Number of newest matching entries to skip (default: 0). Entries are selected newest first and returned oldest first; the buffer is live, so offsets and total shift as new entries arrive. Continue with offset + returned from the second content block while hasMore is true; fewer than limit items may be returned when the response budget is reached"),
		),
		mcp.WithObject("filter",
			mcp.Description("Filter criteria for network logs"),
			mcp.Properties(map[string]any{
				"urlPattern": map[string]any{
					"type":        "string",
					"description": "Regex pattern to match request URLs",
				},
				"status": map[string]any{
					"type":        "integer",
					"description": "Filter by exact HTTP status code",
				},
				"statusMin": map[string]any{
					"type":        "integer",
					"description": "Minimum HTTP status code (inclusive)",
				},
				"statusMax": map[string]any{
					"type":        "integer",
					"description": "Maximum HTTP status code (inclusive)",
				},
			}),
		),
	)
}

// GetNetworkLogsHandler returns the handler function for get_network_logs.
func GetNetworkLogsHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "get_network_logs")

		// Apply timeout with default category (log retrieval is a quick operation)
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutDefault, timeoutConfig)
		defer cancel()

		// Parse and validate sessionId argument
		sessionID := req.GetString("sessionId", "")
		if sessionID == "" {
			slog.Error("missing required sessionId", "tool", "get_network_logs")
			return requiredParamResult("sessionId"), nil
		}

		limit, offset, err := listPageParams(args)
		if err != nil {
			return errorResult(err), nil
		}

		// Get session by its handle
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "get_network_logs", "sessionID", session.LogID(sessionID))
			return errorResult(errors.NewSessionNotFoundError(sessionID)), nil
		}

		// Retrieve all entries; Entries() returns chronological order (oldest first)
		entries := []session.NetworkLogEntry{}
		if sess.NetworkLogs != nil {
			entries = sess.NetworkLogs.Entries(0)
		}

		// Select newest first: offset k skips the k newest matching entries
		entries = reverseNetworkEntries(entries)

		// Parse and apply filter if provided
		if filterVal, ok := args["filter"].(map[string]any); ok && len(filterVal) > 0 {
			filtered, err := applyNetworkFilters(entries, filterVal)
			if err != nil {
				slog.Error("invalid network log filter", "tool", "get_network_logs", "sessionID", session.LogID(sessionID), "error", err)
				return paramErrorResult("filter", fmt.Sprintf("Invalid filter: %v", err)), nil
			}
			entries = filtered
		}

		// Convert to output format
		output := make([]networkLogOutput, len(entries))
		for i, entry := range entries {
			output[i] = networkLogOutput{
				Timestamp:    entry.Timestamp.Format("2006-01-02T15:04:05.000Z07:00"),
				Method:       entry.Method,
				URL:          entry.URL,
				Status:       entry.Status,
				DurationMs:   entry.Duration.Milliseconds(),
				RequestSize:  entry.RequestSize,
				ResponseSize: entry.ResponseSize,
				ResourceType: entry.ResourceType,
				Blocked:      entry.Blocked,
			}
		}

		// Page newest first, returned oldest first
		result, err := paginateItems(output, offset, limit, responseConfig.budget(), true)
		if err != nil {
			slog.Error("failed to format network logs", "tool", "get_network_logs", "sessionID", session.LogID(sessionID), "error", err)
			return internalErrorResult("Failed to format logs: %v", err), nil
		}

		slog.Debug("network logs retrieved", "tool", "get_network_logs", "sessionID", session.LogID(sessionID), "matchingEntries", len(output))
		return result, nil
	}
}

// reverseNetworkEntries returns a new slice with entries in reverse order.
func reverseNetworkEntries(entries []session.NetworkLogEntry) []session.NetworkLogEntry {
	n := len(entries)
	if n == 0 {
		return entries
	}
	reversed := make([]session.NetworkLogEntry, n)
	for i, entry := range entries {
		reversed[n-1-i] = entry
	}
	return reversed
}

// filterStatus reads the status filter field name: nil when it is absent or
// null, and an error when it is not a whole number.
func filterStatus(filter map[string]any, name string) (*int, error) {
	raw, ok := filter[name]
	if !ok || raw == nil {
		return nil, nil
	}
	var n int
	switch v := raw.(type) {
	case float64:
		if v != math.Trunc(v) || v > math.MaxInt32 || v < math.MinInt32 {
			return nil, fmt.Errorf("%s must be a whole number", name)
		}
		n = int(v)
	case int:
		n = v
	case int64:
		n = int(v)
	default:
		return nil, fmt.Errorf("%s must be a whole number", name)
	}
	return &n, nil
}

// applyNetworkFilters filters entries based on the provided filter criteria.
// Returns an error if the urlPattern is an invalid regex or a status field is
// not a whole number.
func applyNetworkFilters(entries []session.NetworkLogEntry, filter map[string]any) ([]session.NetworkLogEntry, error) {
	// Compile URL pattern regex if provided
	var urlRegex *regexp.Regexp
	if pattern, ok := filter["urlPattern"].(string); ok && pattern != "" {
		var err error
		urlRegex, err = regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid urlPattern regex: %w", err)
		}
	}

	// Parse status filters
	var exactStatus *int
	var statusMin *int
	var statusMax *int

	for _, field := range []struct {
		name string
		dst  **int
	}{{"status", &exactStatus}, {"statusMin", &statusMin}, {"statusMax", &statusMax}} {
		v, err := filterStatus(filter, field.name)
		if err != nil {
			return nil, err
		}
		*field.dst = v
	}

	// Filter entries
	var filtered []session.NetworkLogEntry
	for _, entry := range entries {
		// Apply URL pattern filter
		if urlRegex != nil && !urlRegex.MatchString(entry.URL) {
			continue
		}

		// Apply exact status filter
		if exactStatus != nil && entry.Status != *exactStatus {
			continue
		}

		// Apply status range filters
		if statusMin != nil && entry.Status < *statusMin {
			continue
		}
		if statusMax != nil && entry.Status > *statusMax {
			continue
		}

		filtered = append(filtered, entry)
	}

	// Return empty slice instead of nil for consistent JSON output
	if filtered == nil {
		filtered = []session.NetworkLogEntry{}
	}

	return filtered, nil
}
