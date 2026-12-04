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
	// The late feed appends 30 rows three seconds after a scroll reaches the
	// bottom, well after scroll's one-second growth wait, up to 90 rows, and
	// counts the batches it has appended in window.landed.
	page("/late", "Late", `<div id="rows"></div>
		<script>
		let n = 0, pending = false;
		window.landed = 0;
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
			setTimeout(() => { add(30); pending = false; window.landed++; }, 3000);
		});
		</script>`)
	// The inner pages scroll main#list, not the document: html and body fill
	// the viewport and hide their overflow. The growing one appends 30 rows to
	// the list, up to 90, whenever its end comes within 200px.
	innerList := func(grows bool) string {
		return fmt.Sprintf(`<style>html, body { margin: 0; height: 100vh; overflow: hidden; }
		main { height: 100vh; overflow-y: auto; } main div { height: 100px; }</style>
		<main id="list"></main>
		<script>
		let n = 0;
		const list = document.getElementById('list');
		function add(k) {
			for (let i = 0; i < k; i++) {
				const row = document.createElement('div');
				row.textContent = 'Row ' + (++n);
				list.appendChild(row);
			}
		}
		add(30);
		if (%t) list.addEventListener('scroll', () => {
			if (n < 90 && list.scrollTop + list.clientHeight >= list.scrollHeight - 200) add(30);
		});
		</script>`, grows)
	}
	page("/inner", "Inner", innerList(false))
	page("/inner-grows", "Inner grows", innerList(true))
	// The body overflows but hides it, so only the pane inside it scrolls.
	page("/hidden-overflow", "Hidden overflow", `<style>body { overflow: hidden; }
		#pane { height: 300px; overflow: auto; } #pane div { height: 100px; }</style>
		<div id="pane"></div><div style="height: 3000px">Spacer</div>
		<script>
		const pane = document.getElementById('pane');
		for (let i = 1; i <= 30; i++) {
			const row = document.createElement('div');
			row.textContent = 'Row ' + i;
			pane.appendChild(row);
		}
		</script>`)
	// Three panes scroll inside a clipped frame: a small sidebar first in
	// document order, the larger main list, and a still larger drawer that is
	// hidden. scroll moves the largest visible one, the list.
	page("/panes", "Panes", `<style>html, body { margin: 0; height: 100vh; overflow: hidden; }
		.pane { overflow-y: auto; } .pane div { height: 100px; }
		#side { height: 200px; width: 100px; } #list { height: 400px; width: 600px; }
		#drawer { height: 100vh; width: 100vw; visibility: hidden; position: fixed; top: 0; left: 0; }</style>
		<nav id="side" class="pane"></nav><main id="list" class="pane"></main><div id="drawer" class="pane"></div>
		<script>
		for (const pane of document.querySelectorAll('.pane')) {
			for (let i = 1; i <= 30; i++) {
				const row = document.createElement('div');
				row.textContent = 'Row ' + i;
				pane.appendChild(row);
			}
		}
		</script>`)
	// An app shell overflows by one pixel around the real list, as subpixel
	// rounding makes it do; scroll moves the list, not the larger shell.
	page("/one-pixel", "One pixel", `<style>html, body { margin: 0; height: 100vh; overflow: hidden; }
		#app { height: 100vh; overflow: auto; } #inner { height: calc(100vh + 1px); }
		main { height: 100vh; overflow-y: auto; } main div { height: 100px; }</style>
		<div id="app"><div id="inner"><main id="list"></main></div></div>
		<script>
		const list = document.getElementById('list');
		for (let i = 1; i <= 30; i++) {
			const row = document.createElement('div');
			row.textContent = 'Row ' + i;
			list.appendChild(row);
		}
		</script>`)
	// A modal scroll lock: html hides only x overflow, so its y overflow computes
	// to auto and the viewport scrolls; body's hidden stays on body. The page
	// also has a small scrollable aside, which must not be chosen.
	page("/scroll-lock", "Scroll lock", `<style>html { overflow-x: hidden; } body { margin: 0; overflow: hidden; }
		#side { height: 200px; overflow: auto; } #side div { height: 100px; }</style>
		<aside id="side"></aside><div style="height: 3000px">Spacer</div>
		<script>
		const side = document.getElementById('side');
		for (let i = 1; i <= 30; i++) {
			const row = document.createElement('div');
			row.textContent = 'Row ' + i;
			side.appendChild(row);
		}
		</script>`)
	// The list swaps itself for a new pane 200ms after it scrolls, as an SPA
	// replaces a pane with its next view.
	page("/swap", "Swap", `<style>html, body { margin: 0; height: 100vh; overflow: hidden; }
		main { height: 100vh; overflow-y: auto; } main div { height: 100px; }</style>
		<main id="list"></main>
		<script>
		function fill(pane) {
			for (let i = 1; i <= 30; i++) {
				const row = document.createElement('div');
				row.textContent = 'Row ' + i;
				pane.appendChild(row);
			}
		}
		const list = document.getElementById('list');
		fill(list);
		list.addEventListener('scroll', () => setTimeout(() => {
			if (!list.isConnected) return;
			const next = document.createElement('main');
			next.id = 'next';
			fill(next);
			list.replaceWith(next);
		}, 200), {once: true});
		</script>`)
	page("/short", "Short", `<p>Nothing more to load.</p>`)
	page("/far", "Far", `<div style="height: 4000px">Spacer</div><button>Far away</button>`)
	page("/footers", "Footers", `<div style="height: 3000px">Spacer</div><footer id="first">First footer</footer>
		<div style="height: 3000px">Spacer</div><footer id="second">Second footer</footer>`)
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

	t.Run("malformed selector", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/delayed"})
		result := h.call("wait_for", map[string]any{"selector": "div[[", "timeout": float64(5000)})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "(parameter: selector)") {
			t.Errorf("wait_for = %q, want a [-32602] error naming selector, not [-32005]", text)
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
	got, _ := scrollCall(t, h, args)
	return got
}

// scrollCall calls scroll and returns its decoded result and its JSON text.
func scrollCall(t *testing.T, h *refHarness, args map[string]any) (scrollResult, string) {
	t.Helper()
	text := extractTextContent(h.mustCall("scroll", args).Content)
	var got scrollResult
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("scroll result %q is not JSON: %v", text, err)
	}
	return got, text
}

// toFloat returns v, a number from evaluate, as a float64.
func toFloat(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float64:
		return n
	}
	return 0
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
		got, text := scrollCall(t, h, map[string]any{"to": "bottom"})
		if !got.HeightGrew {
			t.Errorf("scroll to bottom = %+v, want heightGrew true", got)
		}
		if strings.Contains(text, `"container"`) {
			t.Errorf("scroll of a scrolling document = %s, want no container key", text)
		}
		if got.ScrollY == 0 || got.ScrollY != int(toFloat(h.eval(`Math.round(window.scrollY)`))) {
			t.Errorf("scroll to bottom = %+v, want scrollY to be the window's non-zero scroll offset", got)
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
		deadline := time.Now().Add(10 * time.Second)
		for toFloat(h.eval(`window.landed`)) < 1 {
			if time.Now().After(deadline) {
				t.Fatal("the late rows never landed")
			}
			time.Sleep(100 * time.Millisecond)
		}
		second := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if second.ScrollHeight <= first.ScrollHeight {
			t.Errorf("second scroll height %d, want more than the first call's %d", second.ScrollHeight, first.ScrollHeight)
		}
	})

	t.Run("short page", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/short"})
		first, text := scrollCall(t, h, map[string]any{})
		if !first.AtBottom || first.HeightGrew {
			t.Errorf("scroll on a short page = %+v, want atBottom true and heightGrew false", first)
		}
		if strings.Contains(text, `"container"`) {
			t.Errorf("scroll on a short page = %s, want no container key", text)
		}
		second := scrollResultOf(t, h, map[string]any{})
		if second.ScrollHeight != first.ScrollHeight || !second.AtBottom {
			t.Errorf("second scroll on a short page = %+v, want atBottom true and the first call's scrollHeight %d", second, first.ScrollHeight)
		}
	})

	t.Run("inner container", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/inner"})
		got := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if got.Container != "main#list" || got.ScrollY == 0 || !got.AtBottom {
			t.Errorf("scroll to bottom of an inner list = %+v, want container main#list, a non-zero scrollY, and atBottom true", got)
		}
		if top := toFloat(h.eval(`document.getElementById('list').scrollTop`)); top == 0 {
			t.Error("main#list scrollTop is 0 after scroll to bottom")
		}
		if y := toFloat(h.eval(`window.scrollY`)); y != 0 {
			t.Errorf("window.scrollY = %v after scrolling an inner list, want 0", y)
		}
	})

	t.Run("inner container grows", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/inner-grows"})
		first := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if first.Container != "main#list" || !first.HeightGrew {
			t.Errorf("scroll to bottom of a growing inner list = %+v, want container main#list and heightGrew true", first)
		}
		second := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if second.ScrollHeight <= first.ScrollHeight {
			t.Errorf("second scroll height %d, want more than the first call's %d", second.ScrollHeight, first.ScrollHeight)
		}
	})

	t.Run("hidden document overflow", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/hidden-overflow"})
		got := scrollResultOf(t, h, map[string]any{"to": "down"})
		if got.Container != "div#pane" || got.ScrollY != 300 || got.ViewportHeight != 300 {
			t.Errorf("scroll down with a hidden document overflow = %+v, want container div#pane moved by its 300px height", got)
		}
		if top := toFloat(h.eval(`document.getElementById('pane').scrollTop`)); top == 0 {
			t.Error("div#pane scrollTop is 0 after scroll down")
		}
		if y := toFloat(h.eval(`window.scrollY`)); y != 0 {
			t.Errorf("window.scrollY = %v after scrolling the pane, want 0", y)
		}
	})

	t.Run("largest visible pane", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/panes"})
		got := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if got.Container != "main#list" || got.ViewportHeight != 400 || !got.AtBottom {
			t.Errorf("scroll to bottom with three panes = %+v, want container main#list, the largest visible pane", got)
		}
		for _, id := range []string{"side", "drawer"} {
			if top := toFloat(h.eval(`document.getElementById('` + id + `').scrollTop`)); top != 0 {
				t.Errorf("#%s scrollTop = %v after scroll, want 0", id, top)
			}
		}
	})

	t.Run("one-pixel wrapper", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/one-pixel"})
		got := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if got.Container != "main#list" || got.ScrollY == 0 {
			t.Errorf("scroll to bottom inside a one-pixel-overflowing shell = %+v, want container main#list moved", got)
		}
	})

	t.Run("scroll lock on body only", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/scroll-lock"})
		got, text := scrollCall(t, h, map[string]any{"to": "down"})
		if strings.Contains(text, `"container"`) || got.ScrollY == 0 {
			t.Errorf("scroll down with body overflow hidden under a scrolling html = %s, want the document scrolled and no container", text)
		}
		if top := toFloat(h.eval(`document.getElementById('side').scrollTop`)); top != 0 {
			t.Errorf("#side scrollTop = %v after scroll, want 0", top)
		}
	})

	t.Run("container replaced during the wait", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/swap"})
		got := scrollResultOf(t, h, map[string]any{"to": "bottom"})
		if got.Container != "main#next" || got.HeightGrew || got.AtBottom || got.ScrollHeight == 0 {
			t.Errorf("scroll whose container is replaced = %+v, want the new pane main#next measured, heightGrew false, atBottom false", got)
		}
	})

	t.Run("selector with several matches", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/footers"})
		inView := func(id string) string {
			return `(() => { const r = document.getElementById('` + id + `').getBoundingClientRect(); return r.top >= 0 && r.bottom <= window.innerHeight; })()`
		}
		if h.eval(inView("first")) == true {
			t.Fatal("first footer is in the viewport before scrolling")
		}
		result := h.call("scroll", map[string]any{"selector": "footer"})
		if result.IsError {
			t.Fatalf("scroll to a selector with two matches failed: %s", extractTextContent(result.Content))
		}
		if h.eval(inView("first")) != true {
			t.Error("first footer not in the viewport after scroll {selector: footer}")
		}
		if h.eval(inView("second")) == true {
			t.Error("second footer in the viewport after scroll {selector: footer}, want the first match")
		}
	})

	t.Run("selector matches nothing", func(t *testing.T) {
		h.mustCall("navigate", map[string]any{"url": ts.URL + "/short"})
		start := time.Now()
		result := h.call("scroll", map[string]any{"selector": "#missing", "timeout": float64(5000)})
		elapsed := time.Since(start)
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32002]") {
			t.Fatalf("scroll to a missing selector = %q, want a [-32002] error", text)
		}
		if elapsed >= time.Second {
			t.Errorf("scroll to a missing selector took %v, want under 1s", elapsed)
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
