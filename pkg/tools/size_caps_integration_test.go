//go:build integration

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
)

// sizeCapsBudgetMiB is the most Go's Sys may grow over one capped call.
const sizeCapsBudgetMiB = 64

// hugeTextPage is a page whose body holds 50 MB of text, built by script so
// the fixture server sends only a few bytes.
const hugeTextPage = `<!DOCTYPE html><html><body><p id="t"></p><script>document.getElementById('t').textContent = 'abcdefghij'.repeat(5 * 1024 * 1024);</script></body></html>`

// manyLinksPage is a page with 200,000 links, built by script.
const manyLinksPage = `<!DOCTYPE html><html><body><script>
const f = document.createDocumentFragment();
for (let i = 0; i < 200000; i++) {
	const a = document.createElement('a');
	a.href = '/l/' + i;
	a.textContent = 'L' + i;
	f.append(a, ' ');
}
document.body.append(f);
</script></body></html>`

// alteredBuiltinsPage replaces Element.prototype.outerHTML with a getter
// returning 50 MB and String.prototype.slice with a function returning its
// receiver, as a hostile page could.
const alteredBuiltinsPage = `<!DOCTYPE html><html><body><p>altered</p><script>
const big = 'x'.repeat(50 * 1024 * 1024);
Object.defineProperty(Element.prototype, 'outerHTML', {get() { return big; }});
String.prototype.slice = function () { return this; };
</script></body></html>`

// startSizeCapsServer serves the size-cap fixtures.
func startSizeCapsServer(t *testing.T) *httptest.Server {
	t.Helper()
	pages := map[string]string{
		"/huge-text":  hugeTextPage,
		"/many-links": manyLinksPage,
		"/altered":    alteredBuiltinsPage,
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

// sysGrowth runs call and returns how many bytes Go's Sys, the memory the
// runtime obtained from the system, grew while it ran.
func sysGrowth(call func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	call()
	runtime.ReadMemStats(&after)
	if after.Sys < before.Sys {
		return 0
	}
	return after.Sys - before.Sys
}

// checkSysGrowth fails t when growth is over sizeCapsBudgetMiB.
func checkSysGrowth(t *testing.T, what string, growth uint64) {
	t.Helper()
	if growth >= sizeCapsBudgetMiB<<20 {
		t.Errorf("%s grew Go Sys by %d MiB, want under %d MiB", what, growth>>20, sizeCapsBudgetMiB)
	} else {
		t.Logf("%s grew Go Sys by %.1f MiB", what, float64(growth)/(1<<20))
	}
}

// TestSizeCapsIntegration checks that page values are cut in the page, before
// they cross the driver pipe, so a huge page or result does not grow the
// server's memory.
func TestSizeCapsIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startSizeCapsServer(t)
	budget := DefaultMaxResponseChars
	transitCap := textTransitCap(budget)
	cutNotice := fmt.Sprintf("[truncated: the server read the first %d characters of a longer text; narrow with a selector]", transitCap)

	t.Run("50 MB page", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, ts.URL+"/huge-text")

		// checkText checks a text tool's result: within the budget, and, when
		// src is set, a source block saying the text was cut.
		checkText := func(t *testing.T, tool string, result *mcp.CallToolResult, src bool) []string {
			t.Helper()
			if result.IsError {
				t.Fatalf("%s failed: %s", tool, extractTextContent(result.Content))
			}
			blocks := integrationTextBlocks(t, result)
			if n := utf8.RuneCountInString(blocks[0]); n > budget {
				t.Errorf("%s returned %d characters, over the budget of %d", tool, n, budget)
			}
			if src {
				s := decodeSourceBlock(t, blocks[len(blocks)-1])
				if !s.Truncated || s.TotalChars != transitCap {
					t.Errorf("%s source block = %+v, want truncated with totalChars %d", tool, s, transitCap)
				}
			}
			return blocks
		}

		extract := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
		getHTML := GetHTMLHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
		navExtract := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)

		var result *mcp.CallToolResult
		checkSysGrowth(t, "extract_text", sysGrowth(func() {
			result = callIntegrationTool(t, extract, "extract_text", map[string]any{"sessionId": sessionID})
		}))
		checkText(t, "extract_text", result, true)

		checkSysGrowth(t, "get_html", sysGrowth(func() {
			result = callIntegrationTool(t, getHTML, "get_html", map[string]any{"sessionId": sessionID})
		}))
		checkText(t, "get_html", result, false)

		checkSysGrowth(t, "navigate_and_extract_text", sysGrowth(func() {
			result = callIntegrationTool(t, navExtract, "navigate_and_extract_text", map[string]any{"url": ts.URL + "/huge-text"})
		}))
		checkText(t, "navigate_and_extract_text", result, true)

		// Paging reaches the cut notice at the transit cap.
		offset := float64(transitCap - 10)
		blocks := checkText(t, "extract_text", callIntegrationTool(t, extract, "extract_text", map[string]any{"sessionId": sessionID, "offset": offset}), true)
		if len(blocks) != 3 || utf8.RuneCountInString(blocks[0]) != 10 || blocks[1] != cutNotice {
			t.Errorf("extract_text last page = %d blocks, notice %q; want 10 characters and %q", len(blocks), blocks[1], cutNotice)
		}
		blocks = checkText(t, "get_html", callIntegrationTool(t, getHTML, "get_html", map[string]any{"sessionId": sessionID, "offset": offset}), false)
		if len(blocks) != 2 || utf8.RuneCountInString(blocks[0]) != 10 || blocks[1] != cutNotice {
			t.Errorf("get_html last page = %d blocks, notice %q; want 10 characters and %q", len(blocks), blocks[len(blocks)-1], cutNotice)
		}
		blocks = checkText(t, "navigate_and_extract_text", callIntegrationTool(t, navExtract, "navigate_and_extract_text", map[string]any{"url": ts.URL + "/huge-text", "offset": offset}), true)
		if len(blocks) != 3 || blocks[1] != cutNotice {
			t.Errorf("navigate_and_extract_text last page notice = %q, want %q", blocks[1], cutNotice)
		}
	})

	t.Run("altered built-ins", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, ts.URL+"/altered")
		result := callIntegrationTool(t, GetHTMLHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig()), "get_html", map[string]any{"sessionId": sessionID})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, errPageAltered.Error()) {
			t.Errorf("get_html = %.200q, want [-32603] saying the page altered the functions", text)
		}
	})
}
