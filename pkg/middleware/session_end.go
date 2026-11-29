package middleware

import (
	"context"
	"log/slog"
	"net/http"
)

// mcpSessionIDHeader is the header that carries the MCP session ID.
const mcpSessionIDHeader = "Mcp-Session-Id"

// MCPSessionCloser closes the browser sessions an MCP session owns. The
// session manager implements it.
type MCPSessionCloser interface {
	CloseAllForMCP(ctx context.Context, mcpSessionID string) error
}

// SessionEnd closes the browser sessions of an MCP session when its client
// ends it: a DELETE carrying Mcp-Session-Id that the MCP handler answers with
// a 2xx status. Only sessions owned by exactly that ID are closed. A missing
// or empty ID closes nothing, since tool calls without a client session are
// owned by the empty ID.
//
// The MCP handler answers any DELETE with 200, whatever the ID, so the status
// does not prove the ID was real. What protects a session is that its ID is an
// unguessable UUID known only to its client.
//
// Closing errors are logged and never change the response.
func SessionEnd(closer MCPSessionCloser, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			next.ServeHTTP(w, r)
			return
		}

		mcpSessionID := r.Header.Get(mcpSessionIDHeader)
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)

		if mcpSessionID == "" || rec.status() < 200 || rec.status() >= 300 {
			return
		}
		// Send the response before closing: the MCP handler does not flush, and
		// net/http would otherwise hold it until the close finishes, past the
		// client's DELETE timeout. The close stays inside the request, so request
		// draining at shutdown still waits for it. The client may hang up once it
		// has the response; finish closing anyway.
		_ = http.NewResponseController(w).Flush()
		if err := closer.CloseAllForMCP(context.WithoutCancel(r.Context()), mcpSessionID); err != nil {
			slog.Error("failed to close browser sessions for ended MCP session", "mcpSessionID", mcpSessionID, "error", err)
		}
	})
}

// statusRecorder records the status code a handler writes.
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// status returns the written status, or 200 when the handler wrote nothing,
// as net/http does.
func (r *statusRecorder) status() int {
	if r.code == 0 {
		return http.StatusOK
	}
	return r.code
}
