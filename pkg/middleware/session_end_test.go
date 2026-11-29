package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// recordingCloser records the MCP session IDs it is asked to close.
type recordingCloser struct {
	mu     sync.Mutex
	closed []string
	err    error
}

func (c *recordingCloser) CloseAllForMCP(_ context.Context, mcpSessionID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = append(c.closed, mcpSessionID)
	return c.err
}

func (c *recordingCloser) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.closed...)
}

// closerFunc adapts a function to MCPSessionCloser.
type closerFunc func(ctx context.Context, mcpSessionID string) error

func (f closerFunc) CloseAllForMCP(ctx context.Context, mcpSessionID string) error {
	return f(ctx, mcpSessionID)
}

// statusHandler answers every request with the given status.
func statusHandler(code int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
	})
}

func TestSessionEndMiddleware(t *testing.T) {
	serve := func(closer MCPSessionCloser, next http.Handler, method string, header map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/mcp", nil)
		for k, v := range header {
			req.Header[k] = []string{v}
		}
		rec := httptest.NewRecorder()
		SessionEnd(closer, next).ServeHTTP(rec, req)
		return rec
	}

	t.Run("delete closes the sessions of exactly that id", func(t *testing.T) {
		closer := &recordingCloser{}
		rec := serve(closer, statusHandler(http.StatusOK), http.MethodDelete, map[string]string{"Mcp-Session-Id": "mcp-abc"})
		if rec.Code != http.StatusOK {
			t.Errorf("status = %d, want 200", rec.Code)
		}
		if got := closer.calls(); len(got) != 1 || got[0] != "mcp-abc" {
			t.Errorf("CloseAllForMCP calls = %v, want [mcp-abc]", got)
		}
	})

	t.Run("response is flushed before the sessions are closed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		flushedFirst := false
		closer := closerFunc(func(context.Context, string) error {
			flushedFirst = rec.Flushed
			return nil
		})
		req := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
		req.Header.Set("Mcp-Session-Id", "mcp-abc")
		SessionEnd(closer, statusHandler(http.StatusOK)).ServeHTTP(rec, req)
		if !flushedFirst {
			t.Error("CloseAllForMCP ran before the response was flushed")
		}
	})

	t.Run("empty id", func(t *testing.T) {
		for name, header := range map[string]map[string]string{
			"missing header": nil,
			"empty header":   {"Mcp-Session-Id": ""},
		} {
			t.Run(name, func(t *testing.T) {
				closer := &recordingCloser{}
				serve(closer, statusHandler(http.StatusOK), http.MethodDelete, header)
				if got := closer.calls(); len(got) != 0 {
					t.Errorf("CloseAllForMCP calls = %q, want none: the empty ID owns sessionless tool calls", got)
				}
			})
		}
	})

	t.Run("non-2xx delete closes nothing", func(t *testing.T) {
		for _, code := range []int{http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusInternalServerError} {
			closer := &recordingCloser{}
			serve(closer, statusHandler(code), http.MethodDelete, map[string]string{"Mcp-Session-Id": "mcp-abc"})
			if got := closer.calls(); len(got) != 0 {
				t.Errorf("status %d: CloseAllForMCP calls = %v, want none", code, got)
			}
		}
	})

	t.Run("handler that writes no header counts as 200", func(t *testing.T) {
		closer := &recordingCloser{}
		noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
		serve(closer, noop, http.MethodDelete, map[string]string{"Mcp-Session-Id": "mcp-abc"})
		if got := closer.calls(); len(got) != 1 {
			t.Errorf("CloseAllForMCP calls = %v, want one", got)
		}
	})

	t.Run("other methods pass through", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			closer := &recordingCloser{}
			rec := serve(closer, statusHandler(http.StatusAccepted), method, map[string]string{"Mcp-Session-Id": "mcp-abc"})
			if rec.Code != http.StatusAccepted {
				t.Errorf("%s status = %d, want 202", method, rec.Code)
			}
			if got := closer.calls(); len(got) != 0 {
				t.Errorf("%s: CloseAllForMCP calls = %v, want none", method, got)
			}
		}
	})

	t.Run("close error is logged, not returned", func(t *testing.T) {
		closer := &recordingCloser{err: errors.New("context close failed")}
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		})
		rec := serve(closer, next, http.MethodDelete, map[string]string{"Mcp-Session-Id": "mcp-abc"})
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Errorf("response = %d %q, want 200 \"ok\"", rec.Code, rec.Body.String())
		}
	})
}
