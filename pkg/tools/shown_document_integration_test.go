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
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// onePixelGIF is a 1x1 transparent GIF, for the image response fixture.
var onePixelGIF = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

// startShownDocumentServer serves the pages for TestShownDocumentStatusIntegration.
func startShownDocumentServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	html := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(status)
			fmt.Fprintf(w, "<!DOCTYPE html><html><head><title>Fixture</title></head><body>%s</body></html>", body)
		}
	}
	mux.HandleFunc("/ok", html(http.StatusOK, "<p>An ordinary page</p>"))
	mux.HandleFunc("/forbidden", html(http.StatusForbidden, "<p>Forbidden page</p>"))
	mux.HandleFunc("/rate-limited", html(http.StatusTooManyRequests, "<p>Too many requests</p>"))
	// The redirect waits so navigate returns on the 200 document first.
	mux.HandleFunc("/script-redirect", html(http.StatusOK, `<p>Redirecting</p><script>setTimeout(() => { location.href = "/rate-limited"; }, 300);</script>`))
	mux.HandleFunc("/blank-redirect", html(http.StatusOK, `<p>Leaving</p><script>setTimeout(() => { location.href = "about:blank"; }, 300);</script>`))
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><p>Checking your browser</p></body></html>")
	})
	mux.HandleFunc("/pixel.gif", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/gif")
		_, _ = w.Write(onePixelGIF)
	})
	mux.HandleFunc("/download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="data.bin"`)
		_, _ = w.Write([]byte("binary data"))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// TestShownDocumentStatusIntegration checks that extract_text reports the
// status of the document the tab shows, which the session records per tab.
func TestShownDocumentStatusIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startShownDocumentServer(t)

	extractText := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)

	// source returns extract_text's source block as decoded fields.
	source := func(t *testing.T, id string) map[string]any {
		t.Helper()
		result := callIntegrationTool(t, extractText, "extract_text", map[string]any{"sessionId": id})
		if result.IsError {
			t.Fatalf("extract_text failed: %s", extractTextContent(result.Content))
		}
		blocks := integrationTextBlocks(t, result)
		var fields map[string]any
		if err := json.Unmarshal([]byte(blocks[len(blocks)-1]), &fields); err != nil {
			t.Fatalf("source block is not JSON: %v\n%s", err, blocks[len(blocks)-1])
		}
		return fields
	}
	// wantStatus checks the source block's httpStatus; 0 means none.
	wantStatus := func(t *testing.T, fields map[string]any, want int) {
		t.Helper()
		got, ok := fields["httpStatus"]
		switch {
		case want == 0 && ok:
			t.Errorf("httpStatus = %v, want none", got)
		case want != 0 && got != float64(want):
			t.Errorf("httpStatus = %v, want %d", got, want)
		}
	}
	activePage := func(t *testing.T, id string) playwright.Page {
		t.Helper()
		sess, ok := mgr.GetSession(context.Background(), id)
		if !ok {
			t.Fatalf("session %s not found", session.LogID(id))
		}
		return sess.ActivePage()
	}

	t.Run("script redirect to 429", func(t *testing.T) {
		id := openSessionAt(t, mgr, ts.URL+"/script-redirect")
		waited := callIntegrationTool(t, WaitForHandler(mgr, DefaultTimeoutConfig()), "wait_for", map[string]any{
			"sessionId": id,
			"text":      "Too many requests",
		})
		if waited.IsError {
			t.Fatalf("wait_for failed: %s", extractTextContent(waited.Content))
		}
		fields := source(t, id)
		wantStatus(t, fields, http.StatusTooManyRequests)
		if fields["url"] != ts.URL+"/rate-limited" {
			t.Errorf("url = %v, want %s", fields["url"], ts.URL+"/rate-limited")
		}
	})

	t.Run("record cleared without a response", func(t *testing.T) {
		id := openSessionAt(t, mgr, ts.URL+"/ok")
		wantStatus(t, source(t, id), http.StatusOK)
		nav := callIntegrationTool(t, navigate, "navigate", map[string]any{
			"sessionId": id,
			"url":       "data:text/html,<p>Inline page</p>",
		})
		if nav.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(nav.Content))
		}
		wantStatus(t, source(t, id), 0)
	})

	t.Run("script redirect to about:blank", func(t *testing.T) {
		id := openSessionAt(t, mgr, ts.URL+"/ok")
		sess, ok := mgr.GetSession(context.Background(), id)
		if !ok {
			t.Fatalf("session %s not found", session.LogID(id))
		}
		page := sess.ActivePage()
		resp, err := page.Goto(ts.URL + "/blank-redirect")
		if err != nil || resp == nil || resp.Status() != http.StatusOK {
			t.Fatalf("Goto = %v, %v; want a 200 response", resp, err)
		}
		if err := page.WaitForURL("about:blank"); err != nil {
			t.Fatalf("page did not redirect to about:blank: %v", err)
		}
		// The Goto response is still 200, but the shown document had none.
		if status := shownStatus(sess, page, resp); status != nil {
			t.Errorf("shownStatus = %d, want none after the redirect to about:blank", *status)
		}
		wantStatus(t, source(t, id), 0)
	})

	t.Run("history tools", func(t *testing.T) {
		// summary returns the state summary a navigation tool returned.
		summary := func(t *testing.T, result *mcp.CallToolResult) map[string]any {
			t.Helper()
			text := extractTextContent(result.Content)
			if result.IsError {
				t.Fatalf("navigation tool failed: %s", text)
			}
			_, raw, ok := strings.Cut(text, "\n")
			if !ok {
				t.Fatalf("no state summary in %q", text)
			}
			var fields map[string]any
			if err := json.Unmarshal([]byte(raw), &fields); err != nil {
				t.Fatalf("state summary is not JSON: %v\n%s", err, raw)
			}
			return fields
		}
		goBack := GoBackHandler(mgr, DefaultTimeoutConfig(), nil)
		goForward := GoForwardHandler(mgr, DefaultTimeoutConfig(), nil)
		reload := ReloadHandler(mgr, DefaultTimeoutConfig(), nil)

		id := openSessionAt(t, mgr, ts.URL+"/challenge")
		summary(t, callIntegrationTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/ok"}))

		back := summary(t, callIntegrationTool(t, goBack, "go_back", map[string]any{"sessionId": id, "challengeWaitMs": 0}))
		wantStatus(t, back, http.StatusForbidden)
		if back["suspectedBlock"] != `title "Just a moment..."` {
			t.Errorf("go_back suspectedBlock = %v, want the challenge title", back["suspectedBlock"])
		}

		forward := summary(t, callIntegrationTool(t, goForward, "go_forward", map[string]any{"sessionId": id}))
		wantStatus(t, forward, http.StatusOK)
		if got, ok := forward["suspectedBlock"]; ok {
			t.Errorf("go_forward suspectedBlock = %v, want none", got)
		}

		reloaded := summary(t, callIntegrationTool(t, reload, "reload", map[string]any{"sessionId": id}))
		wantStatus(t, reloaded, http.StatusOK)

		id = openSessionAt(t, mgr, ts.URL+"/forbidden")
		reloaded = summary(t, callIntegrationTool(t, reload, "reload", map[string]any{"sessionId": id}))
		wantStatus(t, reloaded, http.StatusForbidden)
	})

	t.Run("record unchanged", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			// change acts on the session's page; it returns when the change is done.
			change func(t *testing.T, id string, page playwright.Page)
		}{
			{"fragment change", func(t *testing.T, id string, page playwright.Page) {
				if _, err := page.Evaluate(`() => { location.hash = "part"; }`); err != nil {
					t.Fatalf("fragment change failed: %v", err)
				}
				if !strings.HasSuffix(page.URL(), "#part") {
					t.Fatalf("url = %s, want the fragment", page.URL())
				}
			}},
			{"pushState", func(t *testing.T, id string, page playwright.Page) {
				if _, err := page.Evaluate(`() => history.pushState({}, "", "/pushed")`); err != nil {
					t.Fatalf("pushState failed: %v", err)
				}
				if page.URL() != ts.URL+"/pushed" {
					t.Fatalf("url = %s, want %s", page.URL(), ts.URL+"/pushed")
				}
			}},
			{"iframe response", func(t *testing.T, id string, page playwright.Page) {
				if _, err := page.Evaluate(`() => new Promise((resolve, reject) => {
					const frame = document.createElement("iframe");
					frame.onload = resolve;
					frame.onerror = reject;
					frame.src = "/ok";
					document.body.appendChild(frame);
				})`); err != nil {
					t.Fatalf("iframe load failed: %v", err)
				}
			}},
			{"image response", func(t *testing.T, id string, page playwright.Page) {
				if _, err := page.Evaluate(`() => new Promise((resolve, reject) => {
					const img = new Image();
					img.onload = resolve;
					img.onerror = () => reject(new Error("image failed"));
					img.src = "/pixel.gif";
					document.body.appendChild(img);
				})`); err != nil {
					t.Fatalf("image load failed: %v", err)
				}
			}},
			{"download", func(t *testing.T, id string, page playwright.Page) {
				nav := callIntegrationTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/download"})
				if !nav.IsError || !strings.Contains(extractTextContent(nav.Content), "download") {
					t.Fatalf("navigate to a download = %s, want the download error", extractTextContent(nav.Content))
				}
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				id := openSessionAt(t, mgr, ts.URL+"/forbidden")
				wantStatus(t, source(t, id), http.StatusForbidden)
				tc.change(t, id, activePage(t, id))
				wantStatus(t, source(t, id), http.StatusForbidden)
			})
		}
	})
}
