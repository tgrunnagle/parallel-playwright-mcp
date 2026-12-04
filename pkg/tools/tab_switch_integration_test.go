//go:build integration

package tools

import (
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestTabSwitchToolIntegration switches a session's active tab with
// tab_switch in a real browser.
func TestTabSwitchToolIntegration(t *testing.T) {
	ts := tabTestPages(t)

	t.Run("later tools act on the switched-to tab", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		first := h.session().ActiveTabID
		opened := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/report"}))

		got, _ := tabSwitchOf(t, h.mustCall("tab_switch", map[string]any{"tabId": opened.TabID}))
		want := TabSwitchResult{TabID: opened.TabID, URL: ts.URL + "/report", Title: "Report"}
		if got != want {
			t.Errorf("tab_switch = %+v, want %+v", got, want)
		}
		if active := h.session().ActiveTabID; active != opened.TabID {
			t.Errorf("ActiveTabID = %q, want %q", active, opened.TabID)
		}
		if text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content); !strings.Contains(text, "Annual report body") {
			t.Errorf("extract_text after the switch = %q, want the report tab's text", text)
		}
		tabs := tabListResult(t, h.mustCall("tab_list", map[string]any{}))
		wantTabs := []session.TabInfo{
			{TabID: first, URL: ts.URL + "/opener", Title: "Opener"},
			{TabID: opened.TabID, URL: ts.URL + "/report", Title: "Report", IsActive: true},
		}
		if len(tabs) != len(wantTabs) || tabs[0] != wantTabs[0] || tabs[1] != wantTabs[1] {
			t.Errorf("tab_list = %+v, want %+v", tabs, wantTabs)
		}

		// Back to the first tab, then to it again, which changes nothing.
		for range 2 {
			got, _ = tabSwitchOf(t, h.mustCall("tab_switch", map[string]any{"tabId": first}))
			if got.TabID != first || got.Title != "Opener" || h.session().ActiveTabID != first {
				t.Errorf("tab_switch back = %+v, ActiveTabID %q; want %s active", got, h.session().ActiveTabID, first)
			}
		}
		if text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content); !strings.Contains(text, "Filing index") {
			t.Errorf("extract_text after switching back = %q, want the opener tab's text", text)
		}
	})

	t.Run("unknown tab leaves the active tab", func(t *testing.T) {
		h := newRefHarness(t)
		before := h.session().ActiveTabID
		result := h.call("tab_switch", map[string]any{"tabId": "tab-00000000"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "tab-00000000") {
			t.Errorf("tab_switch to an unknown tab = %q, want a [-32602] error naming it", text)
		}
		if after := h.session().ActiveTabID; after != before {
			t.Errorf("ActiveTabID = %q, want %q unchanged", after, before)
		}
	})

	t.Run("tab from another session is not found", func(t *testing.T) {
		h := newRefHarness(t)
		other := newRefHarness(t)
		result := h.call("tab_switch", map[string]any{"tabId": other.session().ActiveTabID})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Errorf("tab_switch to another session's tab = %q, want [-32602]", text)
		}
	})

	t.Run("tab closed outside the tools is not found", func(t *testing.T) {
		h := newRefHarness(t)
		opened := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/report"}))
		page, _ := h.session().GetPage(opened.TabID)
		if err := page.Close(); err != nil {
			t.Fatalf("closing the tab: %v", err)
		}
		waitFor(t, 5*time.Second, "the closed tab to leave the session", func() bool {
			_, open := h.session().GetPage(opened.TabID)
			return !open
		})
		result := h.call("tab_switch", map[string]any{"tabId": opened.TabID})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Errorf("tab_switch to a closed tab = %q, want [-32602]", text)
		}
	})

	t.Run("unknown session", func(t *testing.T) {
		h := newRefHarness(t)
		id := h.sessionID
		h.sessionID = "sess-unknown"
		result := h.call("tab_switch", map[string]any{"tabId": "tab-00000000"})
		h.sessionID = id // the cleanup closes the real session
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32001]") {
			t.Errorf("tab_switch on an unknown session = %q, want [-32001]", text)
		}
	})
}
