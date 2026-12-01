package middleware

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strconv"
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
// The MCP handler answers an accepted legacy DELETE with 200, whatever the ID,
// so the status does not prove the ID was real. It answers a modern-version
// DELETE, an unsupported version, or (on a loopback connection) a foreign Host
// with a 4xx, which closes nothing. What protects a session is that its ID is
// an unguessable UUID known only to its client.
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
		rec.finish()

		if mcpSessionID == "" || rec.status() < 200 || rec.status() >= 300 {
			return
		}
		// Send the response before closing: the MCP handler does not flush, and
		// net/http would otherwise hold it until the close finishes, past the
		// client's DELETE timeout. finish gave the response a Content-Length, so the
		// flush completes it instead of starting a chunked body whose end would
		// wait for the close. The close stays inside the request, so request
		// draining at shutdown still waits for it. The client may hang up once it
		// has the response; finish closing anyway.
		_ = http.NewResponseController(w).Flush()
		if err := closer.CloseAllForMCP(context.WithoutCancel(r.Context()), mcpSessionID); err != nil {
			slog.Error("failed to close browser sessions for ended MCP session", "mcpSessionID", mcpSessionID, "error", err)
		}
	})
}

// statusRecorder records the status code a handler writes. It holds the
// header and body back until the handler flushes or returns, so that finish
// can send them with an exact Content-Length. A DELETE response is small.
type statusRecorder struct {
	http.ResponseWriter
	code int          // the final status, 0 until one is written
	body bytes.Buffer // body written before the header was sent
	sent bool         // whether the header went to the underlying writer
}

func (r *statusRecorder) WriteHeader(code int) {
	if code < 200 {
		// Informational headers go straight through; the final one follows.
		r.ResponseWriter.WriteHeader(code)
		return
	}
	if r.code == 0 {
		r.code = code
	}
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.sent {
		return r.ResponseWriter.Write(b)
	}
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(b)
}

// Flush sends what is held, then flushes, for handlers that stream. The
// response is then framed by net/http as usual.
func (r *statusRecorder) Flush() {
	r.send()
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

// finish sends what the handler wrote, if it has not been sent yet. Unless the
// handler set one, it sets Content-Length to the body's length, so that a
// later flush ends the response rather than starting a chunked body whose end
// would wait for the handler to return.
func (r *statusRecorder) finish() {
	if r.sent {
		return
	}
	if r.Header().Get("Content-Length") == "" {
		r.Header().Set("Content-Length", strconv.Itoa(r.body.Len()))
	}
	r.send()
}

func (r *statusRecorder) send() {
	if r.sent {
		return
	}
	r.sent = true
	if r.code == 0 {
		r.code = http.StatusOK
	}
	r.ResponseWriter.WriteHeader(r.code)
	if r.body.Len() > 0 {
		_, _ = r.ResponseWriter.Write(r.body.Bytes())
		r.body.Reset()
	}
}

// status returns the written status, or 200 when the handler wrote nothing,
// as net/http does.
func (r *statusRecorder) status() int {
	if r.code == 0 {
		return http.StatusOK
	}
	return r.code
}
