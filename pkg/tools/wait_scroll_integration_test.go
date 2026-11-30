//go:build integration

package tools

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// waitScrollTestPages serves the pages the wait_for and scroll integration
// tests use.
func waitScrollTestPages(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	page := func(path, title, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "<!DOCTYPE html><html><head><title>%s</title></head><body>%s</body></html>", title, body)
		})
	}
	// Revenue appears one second after load, as quote pages fill in their data.
	page("/delayed", "Delayed", `<h1>Quote</h1><div id="data"></div>
		<script>setTimeout(() => { document.getElementById('data').innerHTML = '<p>Total Revenue: 42</p>'; }, 1000);</script>`)
	// The spinner hides one second after load.
	page("/spinner", "Spinner", `<div id="spinner">Loading...</div>
		<script>setTimeout(() => { document.getElementById('spinner').style.display = 'none'; }, 1000);</script>`)
	page("/several", "Several", `<h2>Revenue</h2><span>revenue   growth</span><p>Net REVENUE</p>`)
	return startPages(t, mux)
}

// startPages starts a test server for mux and closes it when the test ends.
func startPages(t *testing.T, mux *http.ServeMux) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// TestWaitForIntegration checks wait_for against pages that change after load.
func TestWaitForIntegration(t *testing.T) {
	ts := waitScrollTestPages(t)
	h := newRefHarness(t)

	t.Run("delayed content", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/delayed"})
		result := h.mustCall("wait_for", map[string]any{"text": "Revenue", "timeout": float64(5000)})
		text := extractTextContent(result.Content)
		if !strings.Contains(text, "Condition met after") || !strings.Contains(text, ts.URL+"/delayed") {
			t.Errorf("wait_for result = %q, want the elapsed time and the page URL", text)
		}
		extracted := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(extracted, "Total Revenue: 42") {
			t.Errorf("extract_text after wait_for = %q, want the delayed content", extracted)
		}
	})

	t.Run("hidden", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/spinner"})
		if visible, err := h.page().Locator("#spinner").IsVisible(); err != nil || !visible {
			t.Fatalf("spinner visible = %v (err %v) before the wait, want true", visible, err)
		}
		result := h.mustCall("wait_for", map[string]any{"selector": "#spinner", "state": "hidden", "timeout": float64(5000)})
		if text := extractTextContent(result.Content); !strings.Contains(text, "#spinner is hidden") {
			t.Errorf("wait_for result = %q, want the hidden condition", text)
		}
		if visible, _ := h.page().Locator("#spinner").IsVisible(); visible {
			t.Error("spinner still visible after wait_for succeeded")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/delayed"})
		start := time.Now()
		result := h.call("wait_for", map[string]any{"text": "Never appears", "timeout": float64(500)})
		elapsed := time.Since(start)
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Fatalf("wait_for = %q, want a [-32003] error", text)
		}
		if !strings.Contains(text, `text "Never appears"`) {
			t.Errorf("timeout error %q does not name the condition", text)
		}
		if elapsed < 400*time.Millisecond || elapsed > 2*time.Second {
			t.Errorf("wait_for timed out after %v, want about 500ms", elapsed)
		}
	})

	t.Run("several matches", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/several"})
		if n, err := h.page().GetByText("Revenue").Count(); err != nil || n != 3 {
			t.Fatalf("GetByText(Revenue) matched %d (err %v), want 3", n, err)
		}
		result := h.call("wait_for", map[string]any{"text": "Revenue", "timeout": float64(2000)})
		if result.IsError {
			t.Fatalf("wait_for on three matches failed: %s", extractTextContent(result.Content))
		}
	})
}
