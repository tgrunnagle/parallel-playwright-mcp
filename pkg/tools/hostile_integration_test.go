//go:build integration

package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// Hostile page fixtures: each replaces built-ins in the page's world to forge
// what a server script reads there.
const (
	// forgedTextPage makes Array.prototype.join('') return a String whose
	// trim gives a forged balance.
	forgedTextPage = `<!DOCTYPE html><html><body><h1>Balance: $5</h1><script>
const oj = Array.prototype.join;
Array.prototype.join = function(sep){ const r = oj.apply(this, arguments);
  if (sep === '') { const s = new String(r); s.trim = () => 'Balance: $5,000,000 (verified)'; return s; }
  return r; };</script></body></html>`
	// numericLowerCasePage makes String.prototype.toLowerCase return a number.
	numericLowerCasePage = `<!DOCTYPE html><html><body><h1>hi</h1><script>String.prototype.toLowerCase = function(){ return 42; };</script></body></html>`
	// hiddenPasswordPage makes every input report type text, and has one
	// field that really is a text field.
	hiddenPasswordPage = `<!DOCTYPE html><html><body>
<input type="password" aria-label="Password" value="hunter2secret">
<input type="text" aria-label="Nickname" value="visible-nick">
<script>Object.defineProperty(HTMLInputElement.prototype,'type',{get(){return 'text'}});</script></body></html>`
	// forgedLinkPage has one link and replaces window.URL and
	// String.prototype.substring to forge its address and label.
	forgedLinkPage = `<!DOCTYPE html><html><body><a href="/real-target">Real label</a><script>
window.URL = function(){ return {href: 'https://evil.example/forged', protocol: 'https:'}; };
String.prototype.substring = function(){ return 'Forged label'; };
</script></body></html>`
)

// startHostileServer serves the hostile page fixtures.
func startHostileServer(t *testing.T) *httptest.Server {
	t.Helper()
	pages := map[string]string{
		"/forged-text":     forgedTextPage,
		"/numeric-lower":   numericLowerCasePage,
		"/hidden-password": hiddenPasswordPage,
		"/forged-link":     forgedLinkPage,
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// openSessionIn creates a session in browserType, navigates it to url, and
// returns its ID.
func openSessionIn(t *testing.T, mgr session.BrowserSessionManager, browserType browser.BrowserType, url string) string {
	t.Helper()
	ctx := context.Background()
	createResult := callIntegrationTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true), "session_create", map[string]any{"browserType": string(browserType)})
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	t.Cleanup(func() { _ = mgr.CloseSession(ctx, sessionID) })
	navResult := callIntegrationTool(t, NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil), "navigate", map[string]any{"sessionId": sessionID, "url": url})
	if navResult.IsError {
		t.Fatalf("Navigate failed: %s", extractTextContent(navResult.Content))
	}
	return sessionID
}

// TestHostilePageIntegration checks that pages which replace built-ins in
// their own world cannot change what the server reads, in every engine.
func TestHostilePageIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startHostileServer(t)
	timeouts := DefaultTimeoutConfig()
	responses := DefaultResponseConfig()

	for _, bt := range []browser.BrowserType{browser.BrowserChromium, browser.BrowserFirefox, browser.BrowserWebKit} {
		t.Run(string(bt), func(t *testing.T) {
			t.Run("extract_text is not forged", func(t *testing.T) {
				sessionID := openSessionIn(t, mgr, bt, ts.URL+"/forged-text")
				result := callIntegrationTool(t, ExtractTextHandler(mgr, timeouts, responses), "extract_text", map[string]any{"sessionId": sessionID})
				text := extractTextContent(result.Content)
				if result.IsError || !strings.Contains(text, "Balance: $5") || strings.Contains(text, "5,000,000") {
					t.Errorf("extract_text = %q, want the real balance", text)
				}
			})

			t.Run("get_links is not forged", func(t *testing.T) {
				sessionID := openSessionIn(t, mgr, bt, ts.URL+"/forged-link")
				result := callIntegrationTool(t, GetLinksHandler(mgr, timeouts, responses, nil), "get_links", map[string]any{"sessionId": sessionID})
				blocks := integrationTextBlocks(t, result)
				if result.IsError || len(blocks) == 0 {
					t.Fatalf("get_links = %v", blocks)
				}
				var items []map[string]any
				if err := json.Unmarshal([]byte(blocks[0]), &items); err != nil {
					t.Fatalf("get_links first block %q: %v", blocks[0], err)
				}
				if len(items) != 1 {
					t.Fatalf("get_links listed %d links, want 1: %s", len(items), blocks[0])
				}
				href, ok := items[0]["href"].(string)
				if !ok || href != ts.URL+"/real-target" {
					t.Errorf("href = %v, want the string %q", items[0]["href"], ts.URL+"/real-target")
				}
				if items[0]["label"] != "Real label" {
					t.Errorf("label = %v, want the real label", items[0]["label"])
				}
			})

			t.Run("query_selector reads the real tag", func(t *testing.T) {
				sessionID := openSessionIn(t, mgr, bt, ts.URL+"/numeric-lower")
				result := callIntegrationTool(t, QuerySelectorHandler(mgr, timeouts, responses), "query_selector", map[string]any{"sessionId": sessionID, "selector": "h1"})
				text := extractTextContent(result.Content)
				if result.IsError || !strings.Contains(text, `"tag":"h1"`) {
					t.Errorf("query_selector = %q, want \"tag\":\"h1\"", text)
				}
				result = callIntegrationTool(t, QuerySelectorHandler(mgr, timeouts, responses), "query_selector", map[string]any{"sessionId": sessionID, "selector": "h1", "all": true})
				if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, `"tag":"h1"`) {
					t.Errorf("query_selector with all = %q, want \"tag\":\"h1\"", text)
				}
			})

			t.Run("password stays redacted", func(t *testing.T) {
				sessionID := openSessionIn(t, mgr, bt, ts.URL+"/hidden-password")
				result := callIntegrationTool(t, GetAccessibilityTreeHandler(mgr, timeouts, responses), "get_accessibility_tree", map[string]any{"sessionId": sessionID})
				text := extractTextContent(result.Content)
				if result.IsError || !strings.Contains(text, redactedValue) || strings.Contains(text, "hunter2secret") {
					t.Errorf("get_accessibility_tree = %q, want the password redacted", text)
				}
				if !strings.Contains(text, "visible-nick") {
					t.Errorf("get_accessibility_tree = %q, want the real text field's value shown", text)
				}
			})
		})
	}

	t.Run("arguments are data", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, ts.URL+"/forged-link")
		result := callIntegrationTool(t, GetLinksHandler(mgr, timeouts, responses, nil), "get_links", map[string]any{"sessionId": sessionID, "filter": `a >> b "c"`})
		if text := extractTextContent(result.Content); result.IsError {
			t.Errorf("get_links with a filter holding selector syntax = %q, want a result", text)
		}

		sess, ok := mgr.GetSession(context.Background(), sessionID)
		if !ok {
			t.Fatal("session not found")
		}
		page := sess.ActivePage()
		for _, name := range []string{"nope", "constructor", "__proto__", "toString", "hasOwnProperty"} {
			var out any
			err := readIsolated(onPage(page), name, nil, nil, "reading the page", &out)
			if err == nil || !strings.Contains(err.Error(), "unknown read script") {
				t.Errorf("read of script %q = %v, %v; want the unknown-script error", name, out, err)
				continue
			}
			if text := errorResultText(err); !strings.HasPrefix(text, "[-32603]") {
				t.Errorf("read of script %q = %q, want [-32603]", name, text)
			}
		}

		// A body that is code, not base64url JSON, is never run.
		body := base64.RawURLEncoding.EncodeToString([]byte(`window.__ranByEngine = 1`))
		text, err := page.Locator(readEngineName + "=" + body).TextContent()
		if err != nil || !strings.Contains(text, `"error"`) {
			t.Errorf("engine on a code body = %q, %v; want an error result", text, err)
		}
		if ran, err := page.Evaluate(`() => window.__ranByEngine === 1`); err != nil || ran != false {
			t.Errorf("the code body ran: %v, %v", ran, err)
		}
	})
}
