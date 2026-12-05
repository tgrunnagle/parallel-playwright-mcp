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
	"time"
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

// alteredJSONPage replaces JSON.stringify and String.prototype.slice with
// functions returning a 50 MB string.
const alteredJSONPage = `<!DOCTYPE html><html><body><p>altered</p><script>
const big = 'x'.repeat(50 * 1024 * 1024);
JSON.stringify = function () { return big; };
String.prototype.slice = function () { return big; };
</script></body></html>`

// bigLinkPage has a link whose data: URL is over the transit cap, then two
// ordinary links.
const bigLinkPage = `<!DOCTYPE html><html><body><a id="big">big</a> <a href="/a">A</a> <a href="/b">B</a><script>
document.getElementById('big').href = 'data:text/plain,' + 'x'.repeat(2 * 1024 * 1024);
</script></body></html>`

// throwingPage makes Element.prototype.outerHTML and getAttribute throw a
// 50 MB string, as a hostile page could.
const throwingPage = `<!DOCTYPE html><html><body><p>throwing</p><a href="/a">A</a><script>
const big = 'x'.repeat(50 * 1024 * 1024);
Object.defineProperty(Element.prototype, 'outerHTML', {get() { throw big; }});
Element.prototype.getAttribute = function () { throw new Error(big); };
</script></body></html>`

// throwingChecksPage makes the getters the suspected-block and document
// checks read (document.title, document.body, and the document mark) throw a
// 50 MB string.
const throwingChecksPage = `<!DOCTYPE html><html><body><p>checks</p><script>
const big = 'x'.repeat(50 * 1024 * 1024);
const thrower = {get() { throw big; }, set() { throw big; }, configurable: true};
Object.defineProperty(Document.prototype, 'title', thrower);
Object.defineProperty(Document.prototype, '__playwrightMcpEarlierDocument', thrower);
</script></body></html>`

// startSizeCapsServer serves the size-cap fixtures; /csp is served with a
// Content-Security-Policy that forbids eval.
func startSizeCapsServer(t *testing.T) *httptest.Server {
	t.Helper()
	pages := map[string]string{
		"/huge-text":    hugeTextPage,
		"/many-links":   manyLinksPage,
		"/altered":      alteredBuiltinsPage,
		"/altered-json": alteredJSONPage,
		"/throwing":     throwingPage,
		"/checks":       throwingChecksPage,
		"/csp":          `<!DOCTYPE html><html><body><p>csp</p><script>window.inlineRan = true;</script></body></html>`,
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/csp" {
			w.Header().Set("Content-Security-Policy", "script-src 'self'")
		}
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
		checkText(t, "get_html", result, true)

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
		blocks = checkText(t, "get_html", callIntegrationTool(t, getHTML, "get_html", map[string]any{"sessionId": sessionID, "offset": offset}), true)
		if len(blocks) != 3 || utf8.RuneCountInString(blocks[0]) != 10 || blocks[1] != cutNotice {
			t.Errorf("get_html last page = %d blocks, notice %q; want 10 characters and %q", len(blocks), blocks[1], cutNotice)
		}
		blocks = checkText(t, "navigate_and_extract_text", callIntegrationTool(t, navExtract, "navigate_and_extract_text", map[string]any{"url": ts.URL + "/huge-text", "offset": offset}), true)
		if len(blocks) != 3 || blocks[1] != cutNotice {
			t.Errorf("navigate_and_extract_text last page notice = %q, want %q", blocks[1], cutNotice)
		}
	})

	evaluate := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

	t.Run("evaluate 200 MB", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, ts.URL+"/csp")
		var result *mcp.CallToolResult
		checkSysGrowth(t, "evaluate", sysGrowth(func() {
			result = callIntegrationTool(t, evaluate, "evaluate", map[string]any{
				"sessionId":  sessionID,
				"expression": "'x'.repeat(200*1024*1024)",
				"timeout":    float64(120000),
			})
		}))
		if result.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(result.Content))
		}
		blocks := integrationTextBlocks(t, result)
		if len(blocks) != 2 || utf8.RuneCountInString(blocks[0]) != budget || blocks[1] != evaluateTruncatedNotice {
			t.Errorf("result = %d blocks of %d characters, want %d characters and %q", len(blocks), utf8.RuneCountInString(blocks[0]), budget, evaluateTruncatedNotice)
		}
	})

	t.Run("result over the string limit", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, ts.URL+"/csp")
		const timeout = 120 * time.Second
		start := time.Now()
		result := callIntegrationTool(t, evaluate, "evaluate", map[string]any{
			"sessionId":  sessionID,
			"expression": `['"'.repeat(280*1024*1024), '"'.repeat(280*1024*1024)]`,
			"timeout":    float64(timeout.Milliseconds()),
		})
		elapsed := time.Since(start)
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "(parameter: expression)") {
			t.Errorf("result = %.300q, want [-32602] on expression", text)
		}
		if elapsed >= timeout {
			t.Errorf("evaluate took %v, want it within the timeout of %v", elapsed, timeout)
		}
		t.Logf("answered in %v: %.200s", elapsed, text)
	})

	t.Run("expression forms under CSP", func(t *testing.T) {
		create := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true)
		navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
		forms := []struct{ expression, want string }{
			{"var a = 1; a + 1", "2"},
			{"() => 5", "5"},
			{"async () => 6", "6"},
			{"function f(){return 3}", "3"},
			{"new Promise(r => r(7))", "7"},
		}
		for _, engine := range []string{"chromium", "firefox", "webkit"} {
			t.Run(engine, func(t *testing.T) {
				created := callIntegrationTool(t, create, "session_create", map[string]any{"browserType": engine})
				if created.IsError {
					skipIfPlaywrightNotInstalled(t, extractErrorFromResult(created))
					t.Fatalf("session_create failed: %s", extractTextContent(created.Content))
				}
				sessionID := strings.TrimPrefix(extractTextContent(created.Content), "Created session: ")
				t.Cleanup(func() { _ = mgr.CloseSession(context.Background(), sessionID) })
				if nav := callIntegrationTool(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + "/csp"}); nav.IsError {
					t.Fatalf("navigate failed: %s", extractTextContent(nav.Content))
				}
				// The CSP is in force: it blocked the page's inline script.
				csp := callIntegrationTool(t, evaluate, "evaluate", map[string]any{"sessionId": sessionID, "expression": "window.inlineRan === undefined"})
				if text := extractTextContent(csp.Content); text != "true" {
					t.Fatalf("inline script ran (%s), so the page's CSP is not in force", text)
				}
				for _, f := range forms {
					result := callIntegrationTool(t, evaluate, "evaluate", map[string]any{"sessionId": sessionID, "expression": f.expression})
					if text := extractTextContent(result.Content); result.IsError || text != f.want {
						t.Errorf("%s = %q, want %s", f.expression, text, f.want)
					}
				}
			})
		}
	})

	t.Run("cut between the halves of a surrogate pair", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, ts.URL+"/csp")
		sess, ok := mgr.GetSession(context.Background(), sessionID)
		if !ok {
			t.Fatal("session not found")
		}
		// The JSON text is a quote and then surrogate pairs, so a cap of 4
		// code units falls inside the second pair, whose high half is dropped,
		// and a cap of 5 ends after it.
		for _, tc := range []struct {
			cap  int
			want string
		}{
			{4, string(boundedCut) + "\"\U0001F600"},
			{5, string(boundedCut) + "\"\U0001F600\U0001F600"},
		} {
			v, err := sess.ActivePage().Evaluate(evaluateJS, map[string]any{"expression": `'\u{1F600}'.repeat(20)`, "cap": tc.cap})
			if err != nil {
				t.Fatalf("evaluateJS failed: %v", err)
			}
			if v != tc.want {
				t.Errorf("cap %d: result = %+q, want %+q", tc.cap, v, tc.want)
			}
		}
	})

	t.Run("thrown values are cut in the page", func(t *testing.T) {
		// isShortError checks result is an error with code, holding the
		// start of the thrown text and cut within maxThrownChars.
		isShortError := func(t *testing.T, tool string, result *mcp.CallToolResult, code, start string) {
			t.Helper()
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, code) || !strings.Contains(text, start) ||
				!strings.Contains(text, "x…") || len(text) > maxThrownChars+200 {
				t.Errorf("%s = %d characters: %.200q; want %s with %q cut to %d characters", tool, len(text), text, code, start, maxThrownChars)
			}
		}

		cspSession := openSessionAt(t, mgr, ts.URL+"/csp")
		for _, tc := range []struct{ expression, start string }{
			{"(() => { throw 'x'.repeat(50*1024*1024) })()", "xxx"},
			{"Promise.reject(new Error('x'.repeat(50*1024*1024)))", "Error: xxx"},
		} {
			var result *mcp.CallToolResult
			checkSysGrowth(t, "evaluate "+tc.expression, sysGrowth(func() {
				result = callIntegrationTool(t, evaluate, "evaluate", map[string]any{"sessionId": cspSession, "expression": tc.expression})
			}))
			isShortError(t, "evaluate", result, "[-32603]", tc.start)
		}
		result := callIntegrationTool(t, evaluate, "evaluate", map[string]any{"sessionId": cspSession, "expression": "1 +"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "SyntaxError") {
			t.Errorf("evaluate of a syntax error = %q, want [-32602] naming the SyntaxError", text)
		}

		// The read scripts run in the isolated world, where the page's
		// throwing getters do not reach, so they read the page as it is.
		sessionID := openSessionAt(t, mgr, ts.URL+"/throwing")
		checkSysGrowth(t, "get_html", sysGrowth(func() {
			result = callIntegrationTool(t, GetHTMLHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig()), "get_html", map[string]any{"sessionId": sessionID, "selector": "p", "outer": true})
		}))
		if text := extractTextContent(result.Content); result.IsError || !strings.HasPrefix(text, "<p>throwing</p>") {
			t.Errorf("get_html = %.200q, want the real HTML", text)
		}
		checkSysGrowth(t, "get_links", sysGrowth(func() {
			result = callIntegrationTool(t, GetLinksHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil), "get_links", map[string]any{"sessionId": sessionID})
		}))
		if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, `"label":"A"`) {
			t.Errorf("get_links = %.200q, want the real link", text)
		}
	})

	t.Run("best-effort checks catch what they throw", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, ts.URL+"/checks")
		sess, ok := mgr.GetSession(context.Background(), sessionID)
		if !ok {
			t.Fatal("session not found")
		}
		page := sess.ActivePage()
		for _, tc := range []struct {
			name, script string
			arg          any
			want         any
		}{
			{"markDocumentJS", markDocumentJS, nil, false},
			{"documentArrivedJS", documentArrivedJS, nil, false},
		} {
			var args []any
			if tc.arg != nil {
				args = append(args, tc.arg)
			}
			v, err := page.Evaluate(tc.script, args...)
			if err != nil {
				t.Errorf("%s threw to Go: %.200v", tc.name, err)
				continue
			}
			if fmt.Sprint(v) != fmt.Sprint(tc.want) {
				t.Errorf("%s = %v, want %v", tc.name, v, tc.want)
			}
		}

		// The block check reads from the isolated world, where the page's
		// throwing title getter does not reach.
		if reason := detectSuspectedBlock(context.Background(), page, nil); reason != "" {
			t.Errorf("detectSuspectedBlock = %q, want no reason", reason)
		}

		result := callIntegrationTool(t, ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig()), "extract_text", map[string]any{"sessionId": sessionID})
		if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, "checks") {
			t.Errorf("extract_text = %.200q, want the page text", text)
		}
	})

	t.Run("altered built-ins", func(t *testing.T) {
		// get_html reads from the isolated world, where the page's
		// outerHTML getter and slice do not reach, so it returns the real
		// HTML.
		sessionID := openSessionAt(t, mgr, ts.URL+"/altered")
		var result *mcp.CallToolResult
		checkSysGrowth(t, "get_html", sysGrowth(func() {
			result = callIntegrationTool(t, GetHTMLHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig()), "get_html", map[string]any{"sessionId": sessionID})
		}))
		text := extractTextContent(result.Content)
		if result.IsError || !strings.Contains(text, "<p>altered</p>") || utf8.RuneCountInString(text) > budget {
			t.Errorf("get_html = %.200q, want the real HTML", text)
		}

		jsonSession := openSessionAt(t, mgr, ts.URL+"/altered-json")
		result = callIntegrationTool(t, evaluate, "evaluate", map[string]any{"sessionId": jsonSession, "expression": "1"})
		text = extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, errPageAltered.Error()) {
			t.Errorf("evaluate = %.200q, want [-32603] saying the page altered the functions", text)
		}

		// What crosses to Go is the one-character marker.
		sess, ok := mgr.GetSession(context.Background(), jsonSession)
		if !ok {
			t.Fatal("session not found")
		}
		v, err := sess.ActivePage().Evaluate(evaluateJS, map[string]any{"expression": "1", "cap": 2 * budget})
		if err != nil {
			t.Fatalf("evaluateJS failed: %v", err)
		}
		if v != pageAlteredMarker {
			s, _ := v.(string)
			t.Errorf("Go received %d characters, want the one-character marker", len(s))
		}
	})
}
