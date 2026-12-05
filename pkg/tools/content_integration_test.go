//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// longPageText is the visible text of the /long page: numbered words, so every
// slice of it is distinct.
var longPageText = func() string {
	var b strings.Builder
	for i := 0; b.Len() < 3000; i++ {
		fmt.Fprintf(&b, "w%04d ", i)
	}
	return strings.TrimSpace(b.String())
}()

// startContentTestServer serves pages for the content pagination integration tests.
func startContentTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/long", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<!DOCTYPE html><html><body><p>%s</p></body></html>", longPageText)
	})
	mux.HandleFunc("/huge-text", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, hugeTextPage)
	})
	mux.HandleFunc("/many-links", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, manyLinksPage)
	})
	mux.HandleFunc("/links", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		var b strings.Builder
		b.WriteString("<!DOCTYPE html><html><body>")
		for i := 0; i < 120; i++ {
			fmt.Fprintf(&b, `<a href="/page/%d">Link %d</a> `, i, i)
		}
		b.WriteString("</body></html>")
		fmt.Fprint(w, b.String())
	})
	mux.HandleFunc("/forbidden-links", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Forbidden</title></head><body><a href="/a">A</a> <a href="/b">B</a> <a href="/c">C</a> <a href="/d">D</a></body></html>`)
	})
	mux.HandleFunc("/to-forbidden-links", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/forbidden-links", http.StatusFound)
	})
	mux.HandleFunc("/link-fixture/", func(w http.ResponseWriter, r *http.Request) {
		body, ok := linkFixtures[strings.TrimPrefix(r.URL.Path, "/link-fixture/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<!DOCTYPE html><html><body>%s</body></html>", body)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// linkFixtures are the get_links fixture pages served at /link-fixture/<name>.
var linkFixtures = map[string]string{
	"labels": `<a href="/blocks"><div>speedtest.net</div><div>https://www.speedtest.net</div></a>
<a href="/home"><img alt="Python logo" src="/l.png"></a>
<a href="/text" aria-label="Aria name">Visible   text</a>
<a href="/aria" aria-label="Aria only"></a>
<a href="/title" title="Title only"></a>
<a href="/empty"></a>`,
	// docs has ten links, three of them PDFs, and one labelled "Annual Report"
	// whose address does not contain the word.
	"docs": `<a href="/r/q1.pdf">Q1</a> <a href="/r/q2.pdf">Q2</a> <a href="/r/q3.pdf">Q3</a>
<a href="/r/2024">Annual Report</a> <a href="/about">About</a> <a href="/contact">Contact</a>
<a href="/news">News</a> <a href="/jobs">Jobs</a> <a href="/help">Help</a> <a href="/terms">Terms</a>`,
	// scoped has links outside #results and, inside it, five PDFs among seven links.
	"scoped": `<nav><a href="/nav/home">Home</a> <a href="/nav/guide.pdf">Guide</a></nav>
<div id="results"><a href="/res/1.pdf">R1</a> <a href="/res/2.pdf">R2</a> <a href="/res/page">Page</a>
<a href="/res/3.pdf">R3</a> <a href="/res/4.pdf">R4</a> <a href="/res/other">Other</a> <a href="/res/5.pdf">R5</a></div>
<footer><a href="/foot/terms.pdf">Terms</a></footer>`,
	// hidden's menu holds two links, so the second reuses the first's cached
	// display: none ancestor.
	"hidden": `<nav style="display: none"><ul><li><a href="/menu/item">Menu item</a></li><li><a href="/menu/other">Other item</a></li></ul></nav>
<a href="/invisible" style="visibility: hidden">Invisible</a>
<div style="visibility: collapse"><a href="/collapsed">Collapsed</a></div>
<a href="/shown">Shown</a>`,
	"rendered": `<div style="position: fixed; top: 0"><a href="/fixed">Fixed</a></div>
<a href="/contents" style="display: contents">Contents</a>
<div style="height: 5000px"></div>
<a href="/below">Below</a>`,
	"script":      `<a href="javascript:void(0)">Menu</a> <a href=" JavaScript:open()">Open</a> <a href="">Empty</a> <a href="/real">Real</a>`,
	"unparseable": `<a href="http://[bad">Bad</a> <a href="/good">Good</a>`,
	"long-label":  `<a href="/long">` + strings.Repeat("x", 300) + `</a>`,
	// svg has an SVG link, whose href property is not a string.
	"svg": `<svg width="40" height="40"><a href="/svg-logo"><rect width="40" height="40"/></a></svg> <a href="/plain">Plain</a>
<svg width="80" height="20"><a href="/svg-text"><text x="0" y="15">Home</text></a></svg>`,
	"duplicates": `<a href="/dup">Same</a> <a href="/other">Other</a> <a href="/dup">Same</a>
<a href="/dup">Different label</a> <a href="/dup"> Same </a>`,
}

// openSessionAt creates a browser session and navigates it to url.
func openSessionAt(t *testing.T, mgr session.BrowserSessionManager, url string) string {
	t.Helper()
	ctx := context.Background()
	createResult := callIntegrationTool(t, SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true), "session_create", map[string]any{})
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("Create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	t.Cleanup(func() { _ = mgr.CloseSession(ctx, sessionID) })

	navResult := callIntegrationTool(t, NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil), "navigate", map[string]any{
		"sessionId": sessionID,
		"url":       url,
	})
	if navResult.IsError {
		t.Fatalf("Navigate failed: %s", extractTextContent(navResult.Content))
	}
	return sessionID
}

// callIntegrationTool invokes a handler and fails the test on a handler error.
func callIntegrationTool(t *testing.T, handler server.ToolHandlerFunc, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: name, Arguments: args},
	})
	if err != nil {
		t.Fatalf("%s handler returned error: %v", name, err)
	}
	return result
}

// integrationTextBlocks returns the text of each content block of a result.
func integrationTextBlocks(t *testing.T, result *mcp.CallToolResult) []string {
	t.Helper()
	var blocks []string
	for _, c := range result.Content {
		tc, ok := mcp.AsTextContent(c)
		if !ok {
			t.Fatalf("content block %T is not text", c)
		}
		blocks = append(blocks, tc.Text)
	}
	return blocks
}

func TestExtractTextPaginationIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	ts := startContentTestServer(t)
	sessionID := openSessionAt(t, mgr, ts.URL+"/long")
	handler := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

	full := integrationTextBlocks(t, callIntegrationTool(t, handler, "extract_text", map[string]any{"sessionId": sessionID}))
	if len(full) != 2 || full[0] != longPageText {
		t.Fatalf("unpaged extract = %d blocks, want the page text in one block plus the source block", len(full))
	}
	total := utf8.RuneCountInString(longPageText)
	fullSrc := decodeSourceBlock(t, full[1])
	if fullSrc.TotalChars != total {
		t.Errorf("unpaged totalChars = %d, want %d", fullSrc.TotalChars, total)
	}

	const maxChars = 1000
	first := integrationTextBlocks(t, callIntegrationTool(t, handler, "extract_text", map[string]any{
		"sessionId": sessionID,
		"maxChars":  float64(maxChars),
	}))
	if len(first) != 3 {
		t.Fatalf("got %d blocks, want content, pagination block, and source block", len(first))
	}
	// totalChars is the returned slice plus the remaining count in the notice.
	firstSrc := decodeSourceBlock(t, first[2])
	remaining := regexp.MustCompile(`^\[truncated: (\d+) more characters`).FindStringSubmatch(first[1])
	if remaining == nil {
		t.Fatalf("second block is not a truncation notice: %q", first[1])
	}
	more, _ := strconv.Atoi(remaining[1])
	if want := utf8.RuneCountInString(first[0]) + more; firstSrc.TotalChars != want {
		t.Errorf("totalChars = %d, want slice length plus remaining = %d", firstSrc.TotalChars, want)
	}
	if firstSrc.ContentHash != fullSrc.ContentHash {
		t.Errorf("paged contentHash %s differs from unpaged %s on an unchanged page", firstSrc.ContentHash, fullSrc.ContentHash)
	}
	if n := utf8.RuneCountInString(first[0]); n != maxChars {
		t.Errorf("first block is %d runes, want %d", n, maxChars)
	}
	if first[0] != longPageText[:maxChars] {
		t.Errorf("first block is not the start of the page text")
	}
	wantNotice := fmt.Sprintf("[truncated: %d more characters; call again with offset=%d]", total-maxChars, maxChars)
	if first[1] != wantNotice {
		t.Fatalf("notice = %q, want %q", first[1], wantNotice)
	}

	match := regexp.MustCompile(`offset=(\d+)`).FindStringSubmatch(first[1])
	nextOffset, _ := strconv.Atoi(match[1])
	second := integrationTextBlocks(t, callIntegrationTool(t, handler, "extract_text", map[string]any{
		"sessionId": sessionID,
		"maxChars":  float64(maxChars),
		"offset":    float64(nextOffset),
	}))
	if len(second) != 3 {
		t.Fatalf("second call returned %d blocks, want slice, notice, and source block", len(second))
	}
	if second[0] != longPageText[maxChars:2*maxChars] {
		t.Errorf("second slice is not the next %d characters", maxChars)
	}
	wantSecond := fmt.Sprintf("[truncated: %d more characters; call again with offset=%d]", total-2*maxChars, 2*maxChars)
	if total <= 2*maxChars {
		wantSecond = fmt.Sprintf("[end of content: %d characters]", total)
	}
	if second[1] != wantSecond {
		t.Errorf("second notice = %q, want %q", second[1], wantSecond)
	}

	past := integrationTextBlocks(t, callIntegrationTool(t, handler, "extract_text", map[string]any{
		"sessionId": sessionID,
		"offset":    float64(total),
	}))
	if len(past) != 3 || past[0] != "" || past[1] != fmt.Sprintf("[end of content: %d characters]", total) {
		t.Errorf("offset at end = %q", past)
	}

	t.Run("cut source", func(t *testing.T) {
		cutSession := openSessionAt(t, mgr, ts.URL+"/huge-text")
		srcAt := func(t *testing.T, offset int) sourceBlock {
			t.Helper()
			blocks := integrationTextBlocks(t, callIntegrationTool(t, handler, "extract_text", map[string]any{
				"sessionId": cutSession,
				"offset":    float64(offset),
			}))
			return decodeSourceBlock(t, blocks[len(blocks)-1])
		}
		first, second := srcAt(t, 0), srcAt(t, DefaultMaxResponseChars)
		if !first.Truncated || !second.Truncated {
			t.Errorf("source blocks truncated = %v, %v; want both true", first.Truncated, second.Truncated)
		}
		if first.ContentHash != second.ContentHash || first.TotalChars != second.TotalChars {
			t.Errorf("paging calls report %s/%d then %s/%d, want equal hash and totalChars",
				first.ContentHash, first.TotalChars, second.ContentHash, second.TotalChars)
		}
	})

	t.Run("hash tracks page change", func(t *testing.T) {
		page := map[string]any{"sessionId": sessionID, "maxChars": float64(maxChars)}
		hashAt := func(t *testing.T, offset int) string {
			t.Helper()
			args := map[string]any{"offset": float64(offset)}
			for k, v := range page {
				args[k] = v
			}
			blocks := integrationTextBlocks(t, callIntegrationTool(t, handler, "extract_text", args))
			return decodeSourceBlock(t, blocks[len(blocks)-1]).ContentHash
		}

		before, next := hashAt(t, 0), hashAt(t, maxChars)
		if before != next {
			t.Fatalf("paging calls on an unchanged page report %s then %s", before, next)
		}

		evalResult := callIntegrationTool(t, EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig()), "evaluate", map[string]any{
			"sessionId":  sessionID,
			"expression": "document.querySelector('p').textContent += ' changed'",
		})
		if evalResult.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(evalResult.Content))
		}

		if after := hashAt(t, maxChars); after == before {
			t.Errorf("contentHash %s did not change after the page text changed", after)
		}
	})
}

func TestGetLinksPaginationIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	ts := startContentTestServer(t)
	sessionID := openSessionAt(t, mgr, ts.URL+"/links")
	handler := GetLinksHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)

	decode := func(t *testing.T, result *mcp.CallToolResult) ([]LinkInfo, linksPageMeta) {
		t.Helper()
		if result.IsError {
			t.Fatalf("get_links failed: %s", extractTextContent(result.Content))
		}
		blocks := integrationTextBlocks(t, result)
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want links and pagination block", len(blocks))
		}
		var links []LinkInfo
		if err := json.Unmarshal([]byte(blocks[0]), &links); err != nil {
			t.Fatalf("first block is not a bare JSON array: %v", err)
		}
		var meta linksPageMeta
		if err := json.Unmarshal([]byte(blocks[1]), &meta); err != nil {
			t.Fatalf("second block is not pagination metadata: %v", err)
		}
		return links, meta
	}

	links, meta := decode(t, callIntegrationTool(t, handler, "get_links", map[string]any{"sessionId": sessionID}))
	if len(links) != 50 || meta.Total != 120 || !meta.HasMore {
		t.Errorf("first page: %d links, meta %+v; want 50 of 120 with more", len(links), meta)
	}
	if links[0].Href != ts.URL+"/page/0" || links[0].Label != "Link 0" {
		t.Errorf("links[0] = %+v", links[0])
	}

	links, meta = decode(t, callIntegrationTool(t, handler, "get_links", map[string]any{
		"sessionId": sessionID,
		"offset":    float64(100),
	}))
	if len(links) != 20 || meta.Returned != 20 || meta.HasMore {
		t.Errorf("offset 100: %d links, meta %+v; want 20 and no more", len(links), meta)
	}
	if links[0].Label != "Link 100" || links[19].Label != "Link 119" {
		t.Errorf("offset 100 returned %q..%q", links[0].Label, links[19].Label)
	}
	if meta.URL != ts.URL+"/links" || meta.HTTPStatus == nil || *meta.HTTPStatus != http.StatusOK || meta.SuspectedBlock != "" {
		t.Errorf("meta = %+v, want the page's url and httpStatus 200, and no suspectedBlock", meta)
	}

	// linksAt lists the links of the fixture page name, with args added.
	linksAt := func(t *testing.T, name string, args map[string]any) ([]LinkInfo, linksPageMeta) {
		t.Helper()
		call := map[string]any{"sessionId": sessionID, "url": ts.URL + "/link-fixture/" + name}
		for k, v := range args {
			call[k] = v
		}
		return decode(t, callIntegrationTool(t, handler, "get_links", call))
	}
	// labelOf returns the label of the link to path, failing when it is not listed.
	labelOf := func(t *testing.T, links []LinkInfo, path string) string {
		t.Helper()
		for _, l := range links {
			if l.Href == ts.URL+path {
				return l.Label
			}
		}
		t.Fatalf("no link to %s in %+v", path, links)
		return ""
	}

	// hrefs returns the paths of links, in order.
	hrefs := func(links []LinkInfo) []string {
		paths := make([]string, len(links))
		for i, l := range links {
			paths[i] = strings.TrimPrefix(l.Href, ts.URL)
		}
		return paths
	}

	t.Run("filter", func(t *testing.T) {
		links, meta := linksAt(t, "docs", map[string]any{"filter": ".PDF"})
		if got, want := strings.Join(hrefs(links), " "), "/r/q1.pdf /r/q2.pdf /r/q3.pdf"; got != want {
			t.Errorf("links = %s, want %s", got, want)
		}
		if meta.Total != 3 || meta.HasMore {
			t.Errorf("meta = %+v, want total 3 and no more", meta)
		}
	})

	t.Run("filter matches the label", func(t *testing.T) {
		links, meta := linksAt(t, "docs", map[string]any{"filter": "annual"})
		if len(links) != 1 || links[0].Href != ts.URL+"/r/2024" || links[0].Label != "Annual Report" || meta.Total != 1 {
			t.Errorf("links = %+v, meta %+v; want only the Annual Report link", links, meta)
		}
	})

	t.Run("selector scope", func(t *testing.T) {
		links, meta := linksAt(t, "scoped", map[string]any{"selector": "#results"})
		want := "/res/1.pdf /res/2.pdf /res/page /res/3.pdf /res/4.pdf /res/other /res/5.pdf"
		if got := strings.Join(hrefs(links), " "); got != want || meta.Total != 7 {
			t.Errorf("links = %s (total %d), want %s", got, meta.Total, want)
		}
	})

	t.Run("selector match that is itself a link", func(t *testing.T) {
		links, meta := linksAt(t, "docs", map[string]any{"selector": `a[href="/about"]`})
		if got := strings.Join(hrefs(links), " "); got != "/about" || meta.Total != 1 {
			t.Errorf("links = %s (total %d), want only /about", got, meta.Total)
		}
	})

	t.Run("unparseable href left out", func(t *testing.T) {
		links, meta := linksAt(t, "unparseable", nil)
		if got := strings.Join(hrefs(links), " "); got != "/good" || meta.Total != 1 {
			t.Errorf("links = %s (total %d), want only /good", got, meta.Total)
		}
	})

	t.Run("label cut at 200 characters", func(t *testing.T) {
		links, _ := linksAt(t, "long-label", nil)
		if got := labelOf(t, links, "/long"); got != strings.Repeat("x", 200) {
			t.Errorf("label is %d characters, want 200", len(got))
		}
	})

	t.Run("scope, filter, and paging", func(t *testing.T) {
		links, meta := linksAt(t, "scoped", map[string]any{
			"selector": "#results",
			"filter":   ".pdf",
			"limit":    float64(2),
			"offset":   float64(2),
		})
		if got, want := strings.Join(hrefs(links), " "), "/res/3.pdf /res/4.pdf"; got != want {
			t.Errorf("links = %s, want %s", got, want)
		}
		if meta.Total != 5 || meta.Offset != 2 || meta.Returned != 2 || !meta.HasMore {
			t.Errorf("meta = %+v, want total 5, offset 2, returned 2, more", meta)
		}
	})

	t.Run("hidden links left out", func(t *testing.T) {
		links, meta := linksAt(t, "hidden", nil)
		if got := strings.Join(hrefs(links), " "); got != "/shown" || meta.Total != 1 {
			t.Errorf("links = %s (total %d), want only /shown", got, meta.Total)
		}
	})

	t.Run("rendered links kept", func(t *testing.T) {
		links, meta := linksAt(t, "rendered", nil)
		if got, want := strings.Join(hrefs(links), " "), "/fixed /contents /below"; got != want || meta.Total != 3 {
			t.Errorf("links = %s (total %d), want %s", got, meta.Total, want)
		}
	})

	t.Run("script links left out", func(t *testing.T) {
		links, meta := linksAt(t, "script", nil)
		if got := strings.Join(hrefs(links), " "); got != "/real" || meta.Total != 1 {
			t.Errorf("links = %s (total %d), want only /real", got, meta.Total)
		}
	})

	t.Run("svg links", func(t *testing.T) {
		links, meta := linksAt(t, "svg", nil)
		if got, want := strings.Join(hrefs(links), " "), "/svg-logo /plain /svg-text"; got != want || meta.Total != 3 {
			t.Errorf("links = %s (total %d), want %s", got, meta.Total, want)
		}
		if got := labelOf(t, links, "/svg-text"); got != "Home" {
			t.Errorf("SVG link label = %q, want its text Home", got)
		}
		links, meta = linksAt(t, "svg", map[string]any{"filter": "LOGO"})
		if got := strings.Join(hrefs(links), " "); got != "/svg-logo" || meta.Total != 1 {
			t.Errorf("filtered links = %s (total %d), want only /svg-logo", got, meta.Total)
		}
		links, meta = linksAt(t, "svg", map[string]any{"filter": "home"})
		if got := strings.Join(hrefs(links), " "); got != "/svg-text" || meta.Total != 1 {
			t.Errorf("links filtered by label = %s (total %d), want only /svg-text", got, meta.Total)
		}
	})

	t.Run("duplicates collapsed", func(t *testing.T) {
		links, meta := linksAt(t, "duplicates", nil)
		var got []string
		for _, l := range links {
			got = append(got, strings.TrimPrefix(l.Href, ts.URL)+"="+l.Label)
		}
		want := "/dup=Same /other=Other /dup=Different label"
		if strings.Join(got, " ") != want || meta.Total != 3 {
			t.Errorf("links = %v (total %d), want %s", got, meta.Total, want)
		}
	})

	t.Run("label from blocks", func(t *testing.T) {
		links, _ := linksAt(t, "labels", nil)
		if got, want := labelOf(t, links, "/blocks"), "speedtest.net https://www.speedtest.net"; got != want {
			t.Errorf("label = %q, want %q", got, want)
		}
	})

	t.Run("label from image alt", func(t *testing.T) {
		links, _ := linksAt(t, "labels", nil)
		if got := labelOf(t, links, "/home"); got != "Python logo" {
			t.Errorf("label = %q, want the image's alt text", got)
		}
	})

	t.Run("label prefers text", func(t *testing.T) {
		links, _ := linksAt(t, "labels", nil)
		if got := labelOf(t, links, "/text"); got != "Visible text" {
			t.Errorf("label = %q, want the link's text with whitespace collapsed", got)
		}
		if got := labelOf(t, links, "/aria"); got != "Aria only" {
			t.Errorf("label = %q, want the aria-label of a link with no text", got)
		}
		if got := labelOf(t, links, "/title"); got != "Title only" {
			t.Errorf("label = %q, want the title of a link with no text or aria-label", got)
		}
	})

	t.Run("unlabelled link kept", func(t *testing.T) {
		links, _ := linksAt(t, "labels", nil)
		if got := labelOf(t, links, "/empty"); got != "" {
			t.Errorf("label = %q, want empty", got)
		}
	})

	t.Run("status in the meta block", func(t *testing.T) {
		// The URL redirects, so the block's url must be the final one.
		links, meta := decode(t, callIntegrationTool(t, handler, "get_links", map[string]any{
			"sessionId": sessionID,
			"url":       ts.URL + "/to-forbidden-links",
		}))
		if len(links) != 4 {
			t.Errorf("got %d links, want the 403 page's 4", len(links))
		}
		if meta.HTTPStatus == nil || *meta.HTTPStatus != http.StatusForbidden {
			t.Errorf("httpStatus = %v, want 403", meta.HTTPStatus)
		}
		if meta.URL != ts.URL+"/forbidden-links" {
			t.Errorf("url = %q, want the final URL %s", meta.URL, ts.URL+"/forbidden-links")
		}
		if meta.Title == nil || *meta.Title != "Forbidden" {
			t.Errorf("title = %v, want Forbidden", meta.Title)
		}
	})

	t.Run("over the transit cap", func(t *testing.T) {
		links, meta := decode(t, callIntegrationTool(t, handler, "get_links", map[string]any{
			"sessionId": sessionID,
			"url":       ts.URL + "/many-links",
		}))
		if len(links) == 0 || links[0].Href != ts.URL+"/l/0" {
			t.Fatalf("first page = %d links starting %+v, want links from /l/0", len(links), links)
		}
		if !meta.Truncated || !meta.HasMore || meta.Total >= 200000 {
			t.Errorf("meta = %+v, want truncated, more to read, and a total of the links read", meta)
		}
		t.Logf("listed %d of 200000 links within the transit cap", meta.Total)
	})
}
