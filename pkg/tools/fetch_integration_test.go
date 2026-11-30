//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// startFetchTestServer serves the fixtures fetch reads.
func startFetchTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/data.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"company":"Example Corp","facts":{"revenue":[100,200]}}`)
	})
	mux.HandleFunc("/set-cookie", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "auth", Value: "signed-in", Path: "/"})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body>cookie set</body></html>`)
	})
	mux.HandleFunc("/echo-cookie", func(w http.ResponseWriter, r *http.Request) {
		// A Set-Cookie here must not reach the session.
		http.SetCookie(w, &http.Cookie{Name: "from-fetch", Value: "1", Path: "/"})
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "cookie=%s", r.Header.Get("Cookie"))
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func TestFetchIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startFetchTestServer(t)
	ctx := context.Background()

	fetch := FetchHandler(mgr, DefaultTimeoutConfig(), nil)
	call := func(t *testing.T, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := fetch(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "fetch", Arguments: args}})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		return result
	}

	createResult, err := SessionCreateHandler(mgr, DefaultTimeoutConfig())(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "session_create", Arguments: map[string]any{}},
	})
	if err != nil {
		t.Fatalf("create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, "", sessionID)

	t.Run("json", func(t *testing.T) {
		// No sessionId: the fetch runs in a temporary session.
		result := call(t, map[string]any{"url": ts.URL + "/data.json"})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		texts := resultTexts(result)
		if len(texts) != 2 {
			t.Fatalf("want content and source block, got %q", texts)
		}
		want := "{\n  \"company\": \"Example Corp\",\n  \"facts\": {\n    \"revenue\": [\n      100,\n      200\n    ]\n  }\n}"
		if texts[0] != want {
			t.Errorf("content = %q, want %q", texts[0], want)
		}
		var src sourceBlock
		if err := json.Unmarshal([]byte(texts[1]), &src); err != nil {
			t.Fatalf("source block is not JSON: %v", err)
		}
		if src.ContentType != "application/json" || src.HTTPStatus == nil || *src.HTTPStatus != 200 {
			t.Errorf("unexpected source block: %s", texts[1])
		}
		if sessions := mgr.ListSessions(""); len(sessions) != 1 {
			t.Errorf("temporary session left open: %d sessions", len(sessions))
		}
	})

	t.Run("session cookies", func(t *testing.T) {
		nav, err := NavigateHandler(mgr, DefaultTimeoutConfig(), nil)(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{"sessionId": sessionID, "url": ts.URL + "/set-cookie"}},
		})
		if err != nil || nav.IsError {
			t.Fatalf("navigate failed: %v %s", err, extractTextContent(nav.Content))
		}

		result := call(t, map[string]any{"url": ts.URL + "/echo-cookie", "sessionId": sessionID})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if got := resultTexts(result)[0]; got != "cookie=auth=signed-in" {
			t.Errorf("content = %q, want the session's cookie", got)
		}

		// The response's Set-Cookie was not written back to the session.
		sess, _ := mgr.GetSession("", sessionID)
		cookies, err := sess.Context.Cookies(ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cookies {
			if c.Name == "from-fetch" {
				t.Error("fetch wrote a response cookie back to the session")
			}
		}

		// A temporary session starts without the cookie.
		result = call(t, map[string]any{"url": ts.URL + "/echo-cookie"})
		if got := resultTexts(result)[0]; got != "cookie=" {
			t.Errorf("temporary session content = %q, want no cookie", got)
		}
	})

	t.Run("http error", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/missing", "sessionId": sessionID})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "404") {
			t.Fatalf("want [-32004] naming 404, got %q", text)
		}
	})
}
