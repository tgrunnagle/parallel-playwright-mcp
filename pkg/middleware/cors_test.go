package middleware

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestCORS(t *testing.T) {
	// serve sends one request through CORS and reports the response and
	// whether the wrapped handler ran.
	serve := func(t *testing.T, allowed []string, method, path, origin string) (*httptest.ResponseRecorder, bool) {
		t.Helper()
		reached := false
		handler := CORS(allowed, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reached = true
			w.WriteHeader(http.StatusOK)
		}))
		req := httptest.NewRequest(method, path, nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec, reached
	}

	assertAllowed := func(t *testing.T, rec *httptest.ResponseRecorder, origin string) {
		t.Helper()
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
			t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, origin)
		}
	}
	// assertNoCORS fails the test if rec carries any Access-Control-* header.
	assertNoCORS := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		for name := range rec.Header() {
			if strings.HasPrefix(name, "Access-Control-") {
				t.Errorf("response carries %s", name)
			}
		}
	}
	assertRefused := func(t *testing.T, rec *httptest.ResponseRecorder, reached bool) {
		t.Helper()
		if rec.Code != http.StatusForbidden {
			t.Errorf("status = %d, want 403", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "server.allowedOrigins") {
			t.Errorf("body = %q, want it to name server.allowedOrigins", rec.Body)
		}
		if reached {
			t.Error("the wrapped handler ran for a refused origin")
		}
		assertNoCORS(t, rec)
	}

	t.Run("preflight lists the MCP headers", func(t *testing.T) {
		rec, reached := serve(t, []string{"http://localhost:6274"}, http.MethodOptions, "/mcp", "http://localhost:6274")
		if rec.Code != http.StatusNoContent {
			t.Errorf("status = %d, want 204", rec.Code)
		}
		if reached {
			t.Error("a preflight reached the wrapped handler")
		}
		assertAllowed(t, rec, "http://localhost:6274")
		allowHeaders := strings.Split(rec.Header().Get("Access-Control-Allow-Headers"), ",")
		for i := range allowHeaders {
			allowHeaders[i] = strings.ToLower(strings.TrimSpace(allowHeaders[i]))
		}
		for _, want := range []string{"MCP-Protocol-Version", "Mcp-Method", "Mcp-Name", "Mcp-Session-Id", "Content-Type"} {
			found := false
			for _, h := range allowHeaders {
				if h == strings.ToLower(want) {
					found = true
				}
			}
			if !found {
				t.Errorf("Access-Control-Allow-Headers = %q, missing %s", rec.Header().Get("Access-Control-Allow-Headers"), want)
			}
		}
		if got := rec.Header().Get("Access-Control-Expose-Headers"); got != "Mcp-Session-Id, WWW-Authenticate" {
			t.Errorf("Access-Control-Expose-Headers = %q, want Mcp-Session-Id, WWW-Authenticate", got)
		}
	})

	t.Run("default allowlist refuses loopback origins", func(t *testing.T) {
		for _, origin := range []string{
			"http://localhost",
			"http://localhost:6274",
			"http://localhost:9999",
			"http://127.0.0.1",
			"http://127.0.0.1:3000",
			"http://[::1]",
			"http://[::1]:8080",
		} {
			rec, reached := serve(t, nil, http.MethodPost, "/mcp", origin)
			assertRefused(t, rec, reached)
			rec, reached = serve(t, nil, http.MethodOptions, "/mcp", origin)
			assertRefused(t, rec, reached)
		}
	})

	t.Run("default allowlist refuses other origins", func(t *testing.T) {
		for _, origin := range []string{
			"https://evil.example",
			"https://localhost:6274", // loopback by name, but not http
			"http://localhost.evil.example",
			"http://127.0.0.2",
			"null",
			"http://localhost/evil",
			"http://user@localhost",
			"http://localhost?x=1",
			"http://localhost#frag",
		} {
			rec, reached := serve(t, nil, http.MethodPost, "/mcp", origin)
			assertRefused(t, rec, reached)
		}
	})

	t.Run("refused origin preflight", func(t *testing.T) {
		rec, reached := serve(t, nil, http.MethodOptions, "/mcp", "https://evil.example")
		assertRefused(t, rec, reached)
	})

	t.Run("refused origin outside /mcp gets no CORS headers", func(t *testing.T) {
		rec, reached := serve(t, nil, http.MethodGet, "/health", "https://evil.example")
		if !reached || rec.Code != http.StatusOK {
			t.Errorf("status = %d, reached = %v; want the handler to serve /health", rec.Code, reached)
		}
		assertNoCORS(t, rec)
	})

	t.Run("no origin gets no CORS headers", func(t *testing.T) {
		for _, allowed := range [][]string{nil, {"https://app.example"}} {
			for _, method := range []string{http.MethodPost, http.MethodOptions} {
				rec, reached := serve(t, allowed, method, "/mcp", "")
				if rec.Code != http.StatusOK || !reached {
					t.Errorf("%s with allowlist %q: status = %d, reached = %v; want 200 from the handler", method, allowed, rec.Code, reached)
				}
				assertNoCORS(t, rec)
			}
		}
	})

	t.Run("vary", func(t *testing.T) {
		allowed := []string{"https://app.example"}
		for _, c := range []struct {
			name, method, path, origin string
		}{
			{"allowed", http.MethodPost, "/mcp", "https://app.example"},
			{"allowed preflight", http.MethodOptions, "/mcp", "https://app.example"},
			{"refused", http.MethodPost, "/mcp", "http://localhost:6274"},
			{"refused outside /mcp", http.MethodGet, "/health", "http://localhost:6274"},
			{"no origin", http.MethodPost, "/mcp", ""},
			{"no origin outside /mcp", http.MethodGet, "/health", ""},
		} {
			rec, _ := serve(t, allowed, c.method, c.path, c.origin)
			if got := rec.Header().Values("Vary"); !slices.Contains(got, "Origin") {
				t.Errorf("%s: Vary = %q, want Origin", c.name, got)
			}
		}
	})

	t.Run("configured allowlist", func(t *testing.T) {
		allowed := []string{"https://app.example"}

		rec, reached := serve(t, allowed, http.MethodPost, "/mcp", "https://app.example")
		if rec.Code != http.StatusOK || !reached {
			t.Errorf("https://app.example: status = %d, reached = %v; want 200", rec.Code, reached)
		}
		assertAllowed(t, rec, "https://app.example")

		rec, reached = serve(t, allowed, http.MethodPost, "/mcp", "http://localhost:6274")
		assertRefused(t, rec, reached)

		rec, reached = serve(t, allowed, http.MethodPost, "/mcp", "https://app.example:8443")
		assertRefused(t, rec, reached)

		rec, reached = serve(t, allowed, http.MethodOptions, "/mcp", "https://app.example")
		if rec.Code != http.StatusNoContent || reached {
			t.Errorf("allowed preflight: status = %d, reached = %v; want 204 without the handler", rec.Code, reached)
		}
		assertAllowed(t, rec, "https://app.example")

		rec, reached = serve(t, allowed, http.MethodOptions, "/mcp", "http://localhost:6274")
		assertRefused(t, rec, reached)
	})
}
