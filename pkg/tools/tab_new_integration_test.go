//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

// tabNewOf decodes a successful tab_new result.
func tabNewOf(t *testing.T, result *mcp.CallToolResult) TabNewResult {
	t.Helper()
	text := extractTextContent(result.Content)
	if result.IsError {
		t.Fatalf("tab_new failed: %s", text)
	}
	_, data, _ := strings.Cut(text, "\n")
	var got TabNewResult
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatalf("tab_new result %q: %v", text, err)
	}
	return got
}

// TestTabNewToolIntegration opens tabs with tab_new in a real browser.
func TestTabNewToolIntegration(t *testing.T) {
	ts := tabTestPages(t)

	t.Run("blank tab is tracked and not active", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		sess := h.session()
		before := sess.ActiveTabID

		got := tabNewOf(t, h.mustCall("tab_new", map[string]any{}))
		if !tabIDPattern.MatchString(got.TabID) || got.URL != "about:blank" {
			t.Errorf("tab_new = %+v, want a tab ID and about:blank", got)
		}
		if n, open := sess.PageCount(), len(sess.Context.Pages()); n != 2 || open != 2 {
			t.Errorf("tracked %d tabs with %d pages open, want 2 of each", n, open)
		}
		if sess.ActiveTabID != before {
			t.Errorf("ActiveTabID = %q, want %q: the new tab must not become active", sess.ActiveTabID, before)
		}
		tabs := sess.ListPages(context.Background(), time.Second)
		if len(tabs) != 2 || tabs[1].TabID != got.TabID || tabs[1].IsActive {
			t.Errorf("ListPages = %+v, want the new tab last, inactive", tabs)
		}
		text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(text, "Filing index") {
			t.Errorf("extract_text after tab_new = %q, want the original tab", text)
		}
	})

	t.Run("url loads in the new tab with logging", func(t *testing.T) {
		h := newRefHarness(t)
		got := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/report"}))
		if got.URL != ts.URL+"/report" {
			t.Errorf("url = %q, want %q", got.URL, ts.URL+"/report")
		}
		page, ok := h.session().GetPage(got.TabID)
		if !ok {
			t.Fatalf("tab %s is not tracked", got.TabID)
		}
		if title, err := page.Title(); err != nil || title != "Report" {
			t.Errorf("new tab title = %q, %v; want Report", title, err)
		}
		waitFor(t, 5*time.Second, "the new tab's console message", func() bool {
			logs := extractTextContent(h.mustCall("get_console_logs", map[string]any{}).Content)
			return strings.Contains(logs, "hello from report tab")
		})
	})

	t.Run("reports http status", func(t *testing.T) {
		h := newRefHarness(t)
		result := h.mustCall("tab_new", map[string]any{"url": ts.URL + "/missing"})
		got := tabNewOf(t, result)
		if got.HTTPStatus == nil || *got.HTTPStatus != 404 {
			t.Errorf("httpStatus = %v, want 404", got.HTTPStatus)
		}
		if text := extractTextContent(result.Content); !strings.Contains(text, `"httpStatus":404`) {
			t.Errorf("text = %q, want it to carry \"httpStatus\":404", text)
		}
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil || !strings.Contains(string(structured), `"httpStatus":404`) {
			t.Errorf("structured content = %s (%v), want it to carry \"httpStatus\":404", structured, err)
		}
		if _, ok := h.session().GetPage(got.TabID); !ok {
			t.Errorf("tab %s is not open: an error page is returned, not refused", got.TabID)
		}
	})

	t.Run("reports suspected block", func(t *testing.T) {
		h := newRefHarness(t)
		got := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/challenge"}))
		if got.SuspectedBlock == "" {
			t.Errorf("tab_new = %+v, want a suspectedBlock reason", got)
		}
		if got.HTTPStatus == nil || *got.HTTPStatus != 403 {
			t.Errorf("httpStatus = %v, want 403", got.HTTPStatus)
		}
	})

	t.Run("several tabs, some at once", func(t *testing.T) {
		h := newRefHarness(t)
		const n = 5
		results := make([]*mcp.CallToolResult, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i], _ = h.handlers["tab_new"](context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: "tab_new", Arguments: map[string]any{"sessionId": h.sessionID}},
				})
			}()
		}
		wg.Wait()
		seen := map[string]bool{}
		for _, result := range results {
			id := tabNewOf(t, result).TabID
			if seen[id] {
				t.Errorf("tab ID %s returned twice", id)
			}
			seen[id] = true
		}
		if got := h.session().PageCount(); got != n+1 {
			t.Errorf("PageCount = %d, want %d", got, n+1)
		}
	})

	t.Run("failed load closes the tab", func(t *testing.T) {
		h := newRefHarness(t)
		result := h.call("tab_new", map[string]any{"url": "http://127.0.0.1:9/"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") {
			t.Fatalf("tab_new to a closed port = %q, want [-32004]", text)
		}
		sess := h.session()
		if n := sess.PageCount(); n != 1 {
			t.Errorf("PageCount = %d, want 1", n)
		}
		waitFor(t, 5*time.Second, "the failed tab to close", func() bool { return len(sess.Context.Pages()) == 1 })
	})

	t.Run("unknown session", func(t *testing.T) {
		h := newRefHarness(t)
		result, err := h.handlers["tab_new"](context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "tab_new", Arguments: map[string]any{"sessionId": "sess-unknown"}},
		})
		if err != nil {
			t.Fatalf("tab_new returned error: %v", err)
		}
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32001]") {
			t.Errorf("tab_new on an unknown session = %q, want [-32001]", text)
		}
	})
}
