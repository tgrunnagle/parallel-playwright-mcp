//go:build integration

package tools

import (
	"strings"
	"testing"
)

// TestTabCloseToolIntegration closes a session's tabs with tab_close in a real
// browser.
func TestTabCloseToolIntegration(t *testing.T) {
	ts := tabTestPages(t)

	t.Run("closing an inactive tab keeps the active tab", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		first := h.session().ActiveTabID
		opened := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/report"}))

		got, _ := tabCloseOf(t, h.mustCall("tab_close", map[string]any{"tabId": opened.TabID}))
		if want := (TabCloseResult{ClosedTabID: opened.TabID, RemainingTabs: 1}); got != want {
			t.Errorf("tab_close = %+v, want %+v", got, want)
		}
		tabs := tabListResult(t, h.mustCall("tab_list", map[string]any{}))
		if len(tabs) != 1 || tabs[0].TabID != first || !tabs[0].IsActive {
			t.Errorf("tab_list = %+v, want only %s, active", tabs, first)
		}
		if text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content); !strings.Contains(text, "Filing index") {
			t.Errorf("extract_text after the close = %q, want the opener tab's text", text)
		}
	})

	t.Run("closing the active tab switches to another", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		first := h.session().ActiveTabID
		opened := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/report"}))
		tabSwitchOf(t, h.mustCall("tab_switch", map[string]any{"tabId": opened.TabID}))

		got, _ := tabCloseOf(t, h.mustCall("tab_close", map[string]any{"tabId": opened.TabID}))
		if want := (TabCloseResult{ClosedTabID: opened.TabID, NewActiveTabID: first, RemainingTabs: 1}); got != want {
			t.Errorf("tab_close = %+v, want %+v", got, want)
		}
		if text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content); !strings.Contains(text, "Filing index") {
			t.Errorf("extract_text after the close = %q, want the opener tab's text", text)
		}
	})

	t.Run("closing the original tab leaves the switched-to tab", func(t *testing.T) {
		h := newRefHarness(t)
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/opener"})
		first := h.session().ActiveTabID
		opened := tabNewOf(t, h.mustCall("tab_new", map[string]any{"url": ts.URL + "/report"}))
		tabSwitchOf(t, h.mustCall("tab_switch", map[string]any{"tabId": opened.TabID}))

		got, raw := tabCloseOf(t, h.mustCall("tab_close", map[string]any{"tabId": first}))
		if got.ClosedTabID != first || got.RemainingTabs != 1 {
			t.Errorf("tab_close = %+v, want %s closed and 1 tab left", got, first)
		}
		if _, ok := raw["newActiveTabId"]; ok {
			t.Errorf("result %v has newActiveTabId though the closed tab was not active", raw)
		}
		if text := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content); !strings.Contains(text, "Annual report body") {
			t.Errorf("extract_text after the close = %q, want the report tab's text", text)
		}
	})

	t.Run("closing the middle of three tabs", func(t *testing.T) {
		h := newRefHarness(t)
		first := h.session().ActiveTabID
		second := tabNewOf(t, h.mustCall("tab_new", map[string]any{}))
		third := tabNewOf(t, h.mustCall("tab_new", map[string]any{}))

		tabCloseOf(t, h.mustCall("tab_close", map[string]any{"tabId": second.TabID}))
		tabs := tabListResult(t, h.mustCall("tab_list", map[string]any{}))
		if len(tabs) != 2 || tabs[0].TabID != first || tabs[1].TabID != third.TabID {
			t.Errorf("tab_list = %+v, want %s then %s", tabs, first, third.TabID)
		}
	})

	t.Run("last tab is refused", func(t *testing.T) {
		h := newRefHarness(t)
		only := h.session().ActiveTabID
		result := h.call("tab_close", map[string]any{"tabId": only})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "last open tab") {
			t.Errorf("tab_close on the last tab = %q, want a [-32602] last-tab error", text)
		}
		if page, ok := h.session().GetPage(only); !ok || page.IsClosed() {
			t.Error("the last tab was closed")
		}
	})

	t.Run("unknown tab", func(t *testing.T) {
		h := newRefHarness(t)
		tabNewOf(t, h.mustCall("tab_new", map[string]any{}))
		result := h.call("tab_close", map[string]any{"tabId": "tab-00000000"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "tab-00000000") {
			t.Errorf("tab_close on an unknown tab = %q, want a [-32602] error naming it", text)
		}
		if n := h.session().PageCount(); n != 2 {
			t.Errorf("PageCount = %d, want 2", n)
		}
	})

	t.Run("tab from another session is not found", func(t *testing.T) {
		h := newRefHarness(t)
		other := newRefHarness(t)
		tabNewOf(t, other.mustCall("tab_new", map[string]any{}))
		result := h.call("tab_close", map[string]any{"tabId": other.session().ActiveTabID})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Errorf("tab_close on another session's tab = %q, want [-32602]", text)
		}
		if n := other.session().PageCount(); n != 2 {
			t.Errorf("the other session has %d tabs, want 2", n)
		}
	})

	t.Run("unknown session", func(t *testing.T) {
		h := newRefHarness(t)
		id := h.sessionID
		h.sessionID = "sess-unknown"
		result := h.call("tab_close", map[string]any{"tabId": "tab-00000000"})
		h.sessionID = id // the cleanup closes the real session
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32001]") {
			t.Errorf("tab_close on an unknown session = %q, want [-32001]", text)
		}
	})
}
