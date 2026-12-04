//go:build integration

package tools

import (
	"encoding/json"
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
	// The first match is hidden, as in a collapsed menu; a later one is on screen.
	page("/hidden-first", "Hidden first", `<nav style="display:none">Revenue menu</nav><p>Total Revenue</p>`)
	// The feed starts with 30 rows and appends 30 more, up to 90, whenever the
	// viewport comes within 200px of the bottom.
	page("/feed", "Feed", `<div id="rows"></div>
		<script>
		let n = 0;
		const rows = document.getElementById('rows');
		function add(k) {
			for (let i = 0; i < k; i++) {
				const row = document.createElement('div');
				row.style.height = '100px';
				row.textContent = 'Row ' + (++n);
				rows.appendChild(row);
			}
		}
		add(30);
		window.addEventListener('scroll', () => {
			if (n < 90 && window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 200) add(30);
		});
		</script>`)
	// The late feed appends 30 rows two seconds after a scroll reaches the
	// bottom, after scroll's one-second growth wait, up to 90 rows.
	page("/late", "Late", `<div id="rows"></div>
		<script>
		let n = 0, pending = false;
		const rows = document.getElementById('rows');
		function add(k) {
			for (let i = 0; i < k; i++) {
				const row = document.createElement('div');
				row.style.height = '100px';
				row.textContent = 'Row ' + (++n);
				rows.appendChild(row);
			}
		}
		add(30);
		window.addEventListener('scroll', () => {
			if (pending || n >= 90 || window.scrollY + window.innerHeight < document.documentElement.scrollHeight - 200) return;
			pending = true;
			setTimeout(() => { add(30); pending = false; }, 2000);
		});
		</script>`)
	page("/short", "Short", `<p>Nothing more to load.</p>`)
	page("/far", "Far", `<div style="height: 4000px">Spacer</div><button>Far away</button>`)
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

	t.Run("hidden first match", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/hidden-first"})
		result := h.call("wait_for", map[string]any{"text": "Revenue", "timeout": float64(2000)})
		if result.IsError {
			t.Fatalf("wait_for visible with a hidden first match failed: %s", extractTextContent(result.Content))
		}
		// hidden waits until no match is visible, so the visible one keeps it waiting.
		result = h.call("wait_for", map[string]any{"text": "Revenue", "state": "hidden", "timeout": float64(500)})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Errorf("wait_for hidden while a match is visible = %q, want a [-32003] timeout", text)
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

// scrollResultOf decodes a scroll result.
func scrollResultOf(t *testing.T, h *refHarness, args map[string]any) scrollResult {
	t.Helper()
	text := extractTextContent(h.mustCall("scroll", args).Content)
	var got scrollResult
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("scroll result %q is not JSON: %v", text, err)
	}
	return got
}

// TestScrollIntegration checks scroll against a lazy-loading feed, a short
// page, and an element far down a page.
func TestScrollIntegration(t *testing.T) {
	ts := waitScrollTestPages(t)
	h := newRefHarness(t)

	t.Run("infinite scroll", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/feed"})
		before := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if strings.Contains(before, "Row 31") {
			t.Fatalf("feed already shows Row 31 before scrolling")
		}
		got := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if !got.HeightGrew {
			t.Errorf("scroll to bottom = %+v, want heightGrew true", got)
		}
		after := extractTextContent(h.mustCall("extract_text", map[string]any{}).Content)
		if !strings.Contains(after, "Row 60") {
			t.Errorf("extract_text after scroll does not include the appended rows")
		}
	})

	t.Run("late growth shows in the next call", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/late"})
		first := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if first.HeightGrew {
			t.Fatalf("first scroll to bottom = %+v, want heightGrew false: the rows arrive after the wait", first)
		}
		time.Sleep(3 * time.Second)
		second := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if second.ScrollHeight <= first.ScrollHeight {
			t.Errorf("second scroll height %d, want more than the first call's %d", second.ScrollHeight, first.ScrollHeight)
		}
	})

	t.Run("short page", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/short"})
		first := scrollResultOf(t, h, map[string]any{})
		if !first.AtBottom || first.HeightGrew {
			t.Errorf("scroll on a short page = %+v, want atBottom true and heightGrew false", first)
		}
		second := scrollResultOf(t, h, map[string]any{})
		if second.ScrollHeight != first.ScrollHeight || !second.AtBottom {
			t.Errorf("second scroll on a short page = %+v, want atBottom true and the first call's scrollHeight %d", second, first.ScrollHeight)
		}
	})

	t.Run("ref target", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/far"})
		inView := `(() => { const r = document.querySelector('button').getBoundingClientRect(); return r.top >= 0 && r.bottom <= window.innerHeight; })()`
		if h.eval(inView) == true {
			t.Fatal("button is in the viewport before scrolling")
		}
		ref := h.mustRefs(h.snapshot(), "button", "Far away", 1)[0]
		got := scrollResultOf(t, h, map[string]any{"ref": ref})
		if h.eval(inView) != true {
			t.Errorf("button not in the viewport after scroll with ref %s (result %+v)", ref, got)
		}
		if got.ScrollY == 0 {
			t.Errorf("scroll with ref %s left scrollY at 0", ref)
		}
	})
}
