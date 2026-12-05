//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// tabTestPages serves the pages the new-tab integration tests use.
func tabTestPages(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	statusPage := func(path string, status int, title, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(status)
			fmt.Fprintf(w, "<!DOCTYPE html><html><head><title>%s</title></head><body>%s</body></html>", title, body)
		})
	}
	page := func(path, title, body string) { statusPage(path, http.StatusOK, title, body) }
	statusPage("/missing", http.StatusNotFound, "Not Found", "<h1>No such filing</h1>")
	statusPage("/challenge", http.StatusForbidden, "Just a moment...", "<p>Checking your browser before accessing the site.</p>")
	page("/opener", "Opener", `<h1>Filing index</h1>
		<a id="report" href="/report" target="_blank">Open report</a>
		<a id="selfclose" href="/selfclose" target="_blank">Open closing tab</a>
		<button id="stay" onclick="this.textContent = 'Stayed'">Stay</button>
		<button id="five" onclick="for (let i = 0; i < 5; i++) window.open('/report?i=' + i)">Open five</button>
		<button id="thirty" onclick="for (let i = 0; i < 30; i++) window.open('/report?i=' + i)">Open thirty</button>`)
	page("/report", "Report", `<h1>Annual report body</h1><script>console.log('hello from report tab');</script>`)
	page("/selfclose", "Closing", `<p>Closing soon</p><script>setTimeout(() => window.close(), 500);</script>`)
	page("/timer", "Timer", `<h1>Quote page</h1><script>setTimeout(() => window.open('/report'), 2000);</script>`)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// session returns the harness's browser session.
func (h *refHarness) session() *session.BrowserSession {
	h.t.Helper()
	sess, ok := h.mgr.GetSession(context.Background(), h.sessionID)
	if !ok {
		h.t.Fatal("Expected the session")
	}
	return sess
}

// waitFor polls cond every 50ms until it holds, failing the test with what
// after timeout.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, what)
}

// actionSummary decodes the state summary from an action result's text: the
// one-line message, a newline, then the summary JSON. raw is the JSON itself.
func actionSummary(t *testing.T, result *mcp.CallToolResult) (summary stateSummary, raw string) {
	t.Helper()
	text := extractTextContent(result.Content)
	_, raw, ok := strings.Cut(text, "\n")
	if !ok {
		t.Fatalf("action result %q has no state summary", text)
	}
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatalf("state summary %q is not JSON: %v", raw, err)
	}
	return summary, raw
}

// tabCountOf returns how many tabs the harness's session tracks.
func tabCountOf(t *testing.T, h *refHarness) int {
	t.Helper()
	sess, ok := h.mgr.GetSession(context.Background(), h.sessionID)
	if !ok {
		t.Fatalf("session %s not found", h.sessionID)
	}
	return sess.PageCount()
}

// TestNewTabIntegration checks that tabs a page opens are tracked, that a tab
// an action opens becomes the active tab, and that the session survives tabs
// closing on their own.
func TestNewTabIntegration(t *testing.T) {
	ts := tabTestPages(t)

	t.Run("two-page fixture", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		summary, _ := actionSummary(t, h.mustCall("click", map[string]any{"selector": "#report"}))
		want := ts.URL + "/report"
		if summary.OpenedTab != want || summary.URL != want {
			t.Errorf("click summary openedTab = %q, url = %q, want both %q", summary.OpenedTab, summary.URL, want)
		}
		if summary.Title == nil || *summary.Title != "Report" {
			t.Errorf("click summary title = %v, want the new tab's title", summary.Title)
		}
		text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(text, "Annual report body") {
			t.Errorf("extract_text after the click = %q, want the new tab", text)
		}

		// openedTabId names the tab tab_list reports, and tab_switch with the
		// first tab's ID returns to the opener.
		tabs := tabListResult(t, h.mustCall("tab_list", map[string]any{}))
		if len(tabs) != 2 {
			t.Fatalf("tab_list = %+v, want two tabs", tabs)
		}
		if summary.OpenedTabID == "" || summary.OpenedTabID != tabs[1].TabID || !tabs[1].IsActive {
			t.Errorf("click summary openedTabId = %q, want the new, active tab %+v", summary.OpenedTabID, tabs[1])
		}
		h.mustCall("tab_switch", map[string]any{"tabId": tabs[0].TabID})
		tabs = tabListResult(t, h.mustCall("tab_list", map[string]any{}))
		if !tabs[0].IsActive || tabs[1].IsActive {
			t.Errorf("tab_list after tab_switch = %+v, want the first tab active", tabs)
		}
		text = extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(text, "Filing index") {
			t.Errorf("extract_text after tab_switch = %q, want the opener", text)
		}
	})

	t.Run("logging attached", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		h.mustCall("click", map[string]any{"selector": "#report"})
		waitFor(t, 5*time.Second, "the new tab's console message", func() bool {
			logs := extractTextContent(h.mustCall("get_console_logs", map[string]any{}).Content)
			return strings.Contains(logs, "hello from report tab")
		})
	})

	t.Run("close returns to opener", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		summary, _ := actionSummary(t, h.mustCall("click", map[string]any{"selector": "#selfclose"}))
		if summary.OpenedTab != ts.URL+"/selfclose" {
			t.Fatalf("click summary openedTab = %q, want the closing tab", summary.OpenedTab)
		}
		sess := h.session()
		waitFor(t, 5*time.Second, "the new tab to close itself", func() bool { return sess.PageCount() == 1 })
		text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(text, "Filing index") {
			t.Errorf("extract_text after the tab closed = %q, want the opener", text)
		}
	})

	t.Run("no tab", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		summary, raw := actionSummary(t, h.mustCall("click", map[string]any{"selector": "#stay"}))
		if strings.Contains(raw, "openedTab") {
			t.Errorf("summary of a click that opened no tab has openedTab: %s", raw)
		}
		if summary.URL != ts.URL+"/opener" {
			t.Errorf("summary url = %q, want the opener", summary.URL)
		}
	})

	t.Run("script popup does not take over", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/timer"})
		sess := h.session()
		if sess.PageCount() != 1 {
			t.Fatalf("PageCount right after navigate = %d, want 1", sess.PageCount())
		}
		waitFor(t, 6*time.Second, "the timer to open a tab", func() bool { return sess.PageCount() == 2 })
		text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(text, "Quote page") {
			t.Errorf("extract_text after a script opened a tab = %q, want the original page", text)
		}
		if got := tabCountOf(t, h); got != 2 {
			t.Errorf("tabCount = %d, want 2", got)
		}
	})

	// An action that fails before its summary must still end its tab watch,
	// or every tab a page opens afterwards would take over.
	t.Run("failed action does not leave the watch open", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/timer"})
		failed := h.call("click", map[string]any{"selector": "#missing", "timeout": float64(300)})
		if !failed.IsError {
			t.Fatalf("click on a missing element succeeded: %s", extractTextContent(failed.Content))
		}
		sess := h.session()
		waitFor(t, 6*time.Second, "the timer to open a tab", func() bool { return sess.PageCount() == 2 })
		text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(text, "Quote page") {
			t.Errorf("extract_text after a failed click and a script popup = %q, want the original page", text)
		}
	})

	t.Run("tab cap", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		h.mustCall("click", map[string]any{"selector": "#thirty"})
		sess := h.session()
		waitFor(t, 15*time.Second, "20 tracked tabs and 20 pages in the context", func() bool {
			return sess.PageCount() == session.MaxTabs && len(sess.Context.Pages()) == session.MaxTabs
		})
		// Pages past the cap are closed as they open; none may linger.
		time.Sleep(500 * time.Millisecond)
		if tracked, open := sess.PageCount(), len(sess.Context.Pages()); tracked != session.MaxTabs || open != session.MaxTabs {
			t.Errorf("tracked %d tabs with %d pages open, want %d of each", tracked, open, session.MaxTabs)
		}
	})

	t.Run("tab count", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		if got := tabCountOf(t, h); got != 1 {
			t.Errorf("tabCount before the click = %d, want 1", got)
		}
		h.mustCall("click", map[string]any{"selector": "#report"})
		if got := tabCountOf(t, h); got != 2 {
			t.Errorf("tabCount after the click = %d, want 2", got)
		}
	})

	t.Run("close session with tabs", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		h.mustCall("click", map[string]any{"selector": "#five"})
		sess := h.session()
		waitFor(t, 5*time.Second, "six tabs", func() bool { return sess.PageCount() == 6 })

		// Tools keep reading the session while it closes and its tabs fire
		// close events.
		var wg sync.WaitGroup
		stop := make(chan struct{})
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
						_ = sess.ActivePage()
						_ = sess.PageCount()
						h.mgr.GetSession(context.Background(), h.sessionID)
					}
				}
			}()
		}
		if err := h.mgr.CloseSession(context.Background(), h.sessionID); err != nil {
			t.Errorf("CloseSession: %v", err)
		}
		close(stop)
		wg.Wait()
		waitFor(t, 5*time.Second, "every tab to leave the session", func() bool { return sess.PageCount() == 0 })
	})
}
