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
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// tabListOf decodes a successful tab_list result.
func tabListOf(t *testing.T, result *mcp.CallToolResult) []session.TabInfo {
	t.Helper()
	text := extractTextContent(result.Content)
	if result.IsError {
		t.Fatalf("tab_list failed: %s", text)
	}
	var got []session.TabInfo
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("tab_list result %q: %v", text, err)
	}
	return got
}

// TestTabListToolIntegration lists a session's tabs with tab_list in a real
// browser.
func TestTabListToolIntegration(t *testing.T) {
	ts := tabTestPages(t)

	t.Run("new session lists its blank tab", func(t *testing.T) {
		h := newRefHarness(t)
		tabs := tabListOf(t, h.mustCall("tab_list", map[string]any{}))
		if len(tabs) != 1 {
			t.Fatalf("tab_list = %+v, want one tab", tabs)
		}
		want := session.TabInfo{TabID: h.session().ActiveTabID, URL: "about:blank", IsActive: true}
		if tabs[0] != want {
			t.Errorf("tab = %+v, want %+v", tabs[0], want)
		}
	})

	t.Run("tabs follow navigation, tab_new, the active tab, and a close", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		first := h.session().ActiveTabID
		opened := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/report"}))

		tabs := tabListOf(t, h.mustCall("tab_list", map[string]any{}))
		want := []session.TabInfo{
			{TabID: first, URL: ts.URL + "/opener", Title: "Opener", IsActive: true},
			{TabID: opened.TabID, URL: ts.URL + "/report", Title: "Report"},
		}
		if len(tabs) != 2 || tabs[0] != want[0] || tabs[1] != want[1] {
			t.Errorf("tab_list after tab_new = %+v, want %+v", tabs, want)
		}

		sess := h.session()
		if !sess.SetActiveTab(opened.TabID) {
			t.Fatalf("SetActiveTab(%s) failed", opened.TabID)
		}
		tabs = tabListOf(t, h.mustCall("tab_list", map[string]any{}))
		if len(tabs) != 2 || tabs[0].IsActive || !tabs[1].IsActive {
			t.Errorf("tab_list after switching = %+v, want only %s active", tabs, opened.TabID)
		}

		// A tab closed outside the tab tools leaves the list, and the active
		// tab moves off it.
		page, _ := sess.GetPage(opened.TabID)
		if err := page.Close(); err != nil {
			t.Fatalf("closing the tab: %v", err)
		}
		waitFor(t, 5*time.Second, "the closed tab to leave the list", func() bool {
			return len(tabListOf(t, h.mustCall("tab_list", map[string]any{}))) == 1
		})
		tabs = tabListOf(t, h.mustCall("tab_list", map[string]any{}))
		if len(tabs) != 1 || tabs[0].TabID != first || !tabs[0].IsActive {
			t.Errorf("tab_list after the close = %+v, want only %s, active", tabs, first)
		}
	})

	t.Run("tab_list alongside tab_new", func(t *testing.T) {
		h := newRefHarness(t)
		const n = 5
		var wg sync.WaitGroup
		for range n {
			wg.Add(2)
			go func() {
				defer wg.Done()
				h.handlers["tab_new"](context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: "tab_new", Arguments: map[string]any{"sessionId": h.sessionID}},
				})
			}()
			go func() {
				defer wg.Done()
				result, err := h.handlers["tab_list"](context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: "tab_list", Arguments: map[string]any{"sessionId": h.sessionID}},
				})
				if err != nil || result.IsError {
					t.Errorf("tab_list during tab_new = %v, %v", result, err)
				}
			}()
		}
		wg.Wait()
		tabs := tabListOf(t, h.mustCall("tab_list", map[string]any{}))
		if len(tabs) != n+1 {
			t.Errorf("tab_list listed %d tabs, want %d", len(tabs), n+1)
		}
		active := 0
		for _, tab := range tabs {
			if tab.IsActive {
				active++
			}
		}
		if active != 1 || !tabs[0].IsActive {
			t.Errorf("tab_list = %+v, want only the first tab active", tabs)
		}
	})

	t.Run("unknown session", func(t *testing.T) {
		h := newRefHarness(t)
		result, err := h.handlers["tab_list"](context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "tab_list", Arguments: map[string]any{"sessionId": "sess-unknown"}},
		})
		if err != nil {
			t.Fatalf("tab_list returned error: %v", err)
		}
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32001]") {
			t.Errorf("tab_list on an unknown session = %q, want [-32001]", text)
		}
	})
}
