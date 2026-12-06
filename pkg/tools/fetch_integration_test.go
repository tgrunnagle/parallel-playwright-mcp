//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// startFetchTestServer serves the fixtures fetch reads.
func startFetchTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/data.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"company":"Example Corp","facts":{"revenue":[100,200]}}`)
	})
	mux.HandleFunc("/set-cookie", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "auth", Value: "signed-in", Path: "/"})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body>cookie set</body></html>`)
	})
	mux.HandleFunc("/echo-cookie", func(w http.ResponseWriter, r *http.Request) {
		// A Set-Cookie here must not reach the session.
		http.SetCookie(w, &http.Cookie{Name: "from-fetch", Value: "1", Path: "/"})
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "cookie=%s", r.Header.Get("Cookie"))
	})
	mux.HandleFunc("/raw/set-cookie", func(w http.ResponseWriter, r *http.Request) {
		// Written by hand: net/http would quote or strip this value.
		w.Header().Set("Set-Cookie", `raw={"a":1}, b; Path=/raw`)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body>cookie set</body></html>`)
	})
	mux.HandleFunc("/raw/echo-cookie", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "cookie=%s", r.Header.Get("Cookie"))
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/notes.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "plain notes")
	})

	twoPage, err := os.ReadFile(filepath.Join("testdata", "two-page.pdf"))
	if err != nil {
		t.Fatalf("reading PDF fixture: %v", err)
	}
	servePDF := func(path, contentType string, body func() []byte) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", contentType)
			w.Write(body())
		})
	}
	servePDF("/report.pdf", "application/pdf", func() []byte { return twoPage })
	servePDF("/download", "application/octet-stream", func() []byte { return twoPage })
	// Cut inside the header, before any object: pdf.js finds no document.
	servePDF("/corrupt.pdf", "application/pdf", func() []byte { return twoPage[:12] })
	encrypted, err := os.ReadFile(filepath.Join("testdata", "encrypted.pdf"))
	if err != nil {
		t.Fatalf("reading encrypted PDF fixture: %v", err)
	}
	servePDF("/encrypted.pdf", "application/pdf", func() []byte { return encrypted })
	separated, err := os.ReadFile(filepath.Join("testdata", "separated-items.pdf"))
	if err != nil {
		t.Fatalf("reading separated-items PDF fixture: %v", err)
	}
	servePDF("/separated.pdf", "application/pdf", func() []byte { return separated })
	servePDF("/scanned.pdf", "application/pdf", func() []byte { return buildTestPDF([]string{"", ""}, 1) })
	servePDF("/no-pages.pdf", "application/pdf", func() []byte { return buildStreamTestPDF(nil, "") })
	// Ten thousand pages, so extraction outlasts a two-second timeout.
	long := sync.OnceValue(func() []byte { return buildTestPDF([]string{"Page text"}, 10000) })
	servePDF("/long.pdf", "application/pdf", long)
	servePDF("/image.png", "image/png", func() []byte { return []byte("\x89PNG\r\n\x1a\n") })

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func TestFetchIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startFetchTestServer(t)
	ctx := context.Background()

	fetch := FetchHandler(mgr, DefaultTimeoutConfig(), nil, nil, nil, nil)
	call := func(t *testing.T, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		result, err := fetch(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "fetch", Arguments: args}})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		return result
	}

	createResult, err := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)(ctx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "session_create", Arguments: map[string]any{}},
	})
	if err != nil {
		t.Fatalf("create handler returned error: %v", err)
	}
	if createResult.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(createResult))
		t.Fatalf("create failed: %s", extractTextContent(createResult.Content))
	}
	sessionID := strings.TrimPrefix(extractTextContent(createResult.Content), "Created session: ")
	defer mgr.CloseSession(ctx, sessionID)

	t.Run("json", func(t *testing.T) {
		// No sessionId: the fetch opens no browser context.
		before := openContexts(pool)
		result := call(t, map[string]any{"url": ts.URL + "/data.json"})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		texts := resultTexts(result)
		if len(texts) != 2 {
			t.Fatalf("want content and source block, got %q", texts)
		}
		want := "{\n  \"company\": \"Example Corp\",\n  \"facts\": {\n    \"revenue\": [\n      100,\n      200\n    ]\n  }\n}"
		if texts[0] != want {
			t.Errorf("content = %q, want %q", texts[0], want)
		}
		var src sourceBlock
		if err := json.Unmarshal([]byte(texts[1]), &src); err != nil {
			t.Fatalf("source block is not JSON: %v", err)
		}
		if src.ContentType != "application/json" || src.HTTPStatus == nil || *src.HTTPStatus != 200 {
			t.Errorf("unexpected source block: %s", texts[1])
		}
		if n := openContexts(pool); n != before {
			t.Errorf("%d browser contexts after a session-less JSON fetch, want %d as before it", n, before)
		}
	})

	t.Run("session limit", func(t *testing.T) {
		// A manager on the same pool, limited to one session and holding it.
		limited := session.NewManagerWithOptions(pool, session.ManagerOptions{MaxTotal: 1})
		held, err := limited.CreateSession(ctx, session.SessionOptions{BrowserType: "chromium", Headless: true})
		if err != nil {
			t.Fatalf("creating the one session: %v", err)
		}
		defer limited.CloseSession(ctx, held.ID)
		limitedFetch := FetchHandler(limited, DefaultTimeoutConfig(), nil, nil, nil, nil)
		callLimited := func(t *testing.T, args map[string]any) *mcp.CallToolResult {
			t.Helper()
			result, err := limitedFetch(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "fetch", Arguments: args}})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			return result
		}

		t.Run("no session at the limit", func(t *testing.T) {
			result := callLimited(t, map[string]any{"url": ts.URL + "/notes.txt"})
			if result.IsError {
				t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
			}
			if got := resultTexts(result)[0]; got != "plain notes" {
				t.Errorf("content = %q, want the text body", got)
			}
		})

		t.Run("pdf at the session limit", func(t *testing.T) {
			result := callLimited(t, map[string]any{"url": ts.URL + "/report.pdf"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "maxTotal (1)") {
				t.Fatalf("want the session-limit error naming maxTotal (1), got %q", text)
			}
		})
	})

	t.Run("cookie values sent as the browser sends them", func(t *testing.T) {
		navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
		read := func(url string) string {
			t.Helper()
			nav, err := navigate(ctx, mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{"sessionId": sessionID, "url": url}},
			})
			if err != nil || nav.IsError {
				t.Fatalf("navigate to %s failed: %v %s", url, err, extractTextContent(nav.Content))
			}
			sess, _ := mgr.GetSession(ctx, sessionID)
			text, err := sess.ActivePage().InnerText("body")
			if err != nil {
				t.Fatal(err)
			}
			return text
		}
		read(ts.URL + "/raw/set-cookie")
		browserSent := read(ts.URL + "/raw/echo-cookie")

		result := call(t, map[string]any{"url": ts.URL + "/raw/echo-cookie", "sessionId": sessionID})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if got := resultTexts(result)[0]; got != browserSent || !strings.Contains(got, `raw={"a":1}, b`) {
			t.Errorf("fetch sent %q, browser sent %q", got, browserSent)
		}
	})

	t.Run("session cookies", func(t *testing.T) {
		nav, err := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "navigate", Arguments: map[string]any{"sessionId": sessionID, "url": ts.URL + "/set-cookie"}},
		})
		if err != nil || nav.IsError {
			t.Fatalf("navigate failed: %v %s", err, extractTextContent(nav.Content))
		}

		result := call(t, map[string]any{"url": ts.URL + "/echo-cookie", "sessionId": sessionID})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if got := resultTexts(result)[0]; got != "cookie=auth=signed-in" {
			t.Errorf("content = %q, want the session's cookie", got)
		}

		// The response's Set-Cookie was not written back to the session.
		sess, _ := mgr.GetSession(ctx, sessionID)
		cookies, err := sess.Context.Cookies(ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cookies {
			if c.Name == "from-fetch" {
				t.Error("fetch wrote a response cookie back to the session")
			}
		}

		// A session-less fetch carries no cookie.
		result = call(t, map[string]any{"url": ts.URL + "/echo-cookie"})
		if got := resultTexts(result)[0]; got != "cookie=" {
			t.Errorf("session-less content = %q, want no cookie", got)
		}
	})

	t.Run("http error", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/missing", "sessionId": sessionID})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "404") {
			t.Fatalf("want [-32004] naming 404, got %q", text)
		}
	})

	t.Run("pdf", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/report.pdf", "sessionId": sessionID})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		texts := resultTexts(result)
		want := "--- page 1 of 2 ---\nQuarterly Results\nRevenue grew 12% to $4.2 billion.\n\n--- page 2 of 2 ---\nOutlook\nGuidance for the full year is unchanged."
		if texts[0] != want {
			t.Errorf("content = %q, want %q", texts[0], want)
		}
		var src sourceBlock
		if err := json.Unmarshal([]byte(texts[len(texts)-1]), &src); err != nil || src.ContentType != "application/pdf" {
			t.Errorf("unexpected source block %q: %v", texts[len(texts)-1], err)
		}
		assertExtractionPageClosed(t, mgr, sessionID)
	})

	// fetchPDF fetches the two-page fixture with args added and returns the
	// content and the source block.
	fetchPDF := func(t *testing.T, args map[string]any) (string, sourceBlock) {
		t.Helper()
		full := map[string]any{"url": ts.URL + "/report.pdf", "sessionId": sessionID}
		for k, v := range args {
			full[k] = v
		}
		result := call(t, full)
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		texts := resultTexts(result)
		var src sourceBlock
		if err := json.Unmarshal([]byte(texts[len(texts)-1]), &src); err != nil {
			t.Fatalf("source block %q is not JSON: %v", texts[len(texts)-1], err)
		}
		return texts[0], src
	}

	t.Run("pdf pages", func(t *testing.T) {
		text, src := fetchPDF(t, map[string]any{"pages": "2"})
		if want := "--- page 2 of 2 ---\nOutlook\nGuidance for the full year is unchanged."; text != want {
			t.Errorf("content = %q, want %q", text, want)
		}
		if src.PageCount != 2 || src.TotalChars != utf8.RuneCountInString(text) || src.ContentHash != contentHash(text) {
			t.Errorf("source block = %+v, want pageCount 2 and totalChars and contentHash of the page", src)
		}

		// The full range is the whole document.
		wholeText, whole := fetchPDF(t, nil)
		rangeText, ranged := fetchPDF(t, map[string]any{"pages": "1-2"})
		if rangeText != wholeText || ranged.ContentHash != whole.ContentHash || ranged.PageCount != 2 || whole.PageCount != 2 {
			t.Errorf("pages 1-2 gave %q (%+v), want the whole document %q (%+v)", rangeText, ranged, wholeText, whole)
		}
		assertExtractionPageClosed(t, mgr, sessionID)
	})

	t.Run("pdf pages out of range", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/report.pdf", "sessionId": sessionID, "pages": "3"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "2 pages") {
			t.Fatalf("want [-32602] naming 2 pages, got %q", text)
		}
		assertExtractionPageClosed(t, mgr, sessionID)

		// A range ending past the last page is cut to it.
		got, src := fetchPDF(t, map[string]any{"pages": "2-9"})
		if want := "--- page 2 of 2 ---\nOutlook\nGuidance for the full year is unchanged."; got != want || src.PageCount != 2 {
			t.Errorf("pages 2-9 = %q (pageCount %d), want %q and pageCount 2", got, src.PageCount, want)
		}
	})

	t.Run("pdf item separation", func(t *testing.T) {
		for _, tc := range []struct{ name, pages, want string }{
			// Runs on two lines with no end-of-line flag from pdf.js.
			{"lines", "1", "--- page 1 of 8 ---\nwww.irs.gov\nFuture Developments"},
			// Runs on one line, 30 points apart.
			{"same line", "2", "--- page 2 of 8 ---\nprice stability. Page 1 of 17"},
			{"single characters", "3", "--- page 3 of 8 ---\n" + separatedGridText},
			// Runs that already carry a separator, or need none.
			{"trailing space", "4", "--- page 4 of 8 ---\nprice stability. Page 1 of 17"},
			{"leading space", "5", "--- page 5 of 8 ---\nprice stability. Page 1 of 17"},
			{"end-of-line item", "6", "--- page 6 of 8 ---\nalpha\nbeta"},
			// The marker stays on its line; pdf.js adds the space after it.
			{"raised small run", "7", "--- page 7 of 8 ---\nprice1 stability"},
			{"small gap and shift", "8", "--- page 8 of 8 ---\nabcd"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				result := call(t, map[string]any{"url": ts.URL + "/separated.pdf", "sessionId": sessionID, "pages": tc.pages})
				if result.IsError {
					t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
				}
				if got := resultTexts(result)[0]; got != tc.want {
					t.Errorf("content = %q, want %q", got, tc.want)
				}
			})
		}
	})

	t.Run("pdf text truncated at the limit", func(t *testing.T) {
		twoPage, err := os.ReadFile(filepath.Join("testdata", "two-page.pdf"))
		if err != nil {
			t.Fatal(err)
		}
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			t.Fatal("session is gone")
		}
		extract := func(t *testing.T, maxBytes int) string {
			t.Helper()
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			text, _, err := extractPDFText(callCtx, sess.Context, twoPage, "", maxBytes, pdfPageRange{})
			if err != nil {
				t.Fatalf("extractPDFText(%d): %v", maxBytes, err)
			}
			return text
		}
		const page1 = "--- page 1 of 2 ---\nQuarterly Results\nRevenue grew 12% to $4.2 billion."
		const full = page1 + "\n\n--- page 2 of 2 ---\nOutlook\nGuidance for the full year is unchanged."

		// The smallest limit that reaches page 2's marker: page 1's text and
		// both markers. One byte less stops between the pages.
		lo, hi := 1, 1<<10
		for lo < hi {
			mid := (lo + hi) / 2
			if strings.Contains(extract(t, mid), "--- page 2 of 2 ---") {
				hi = mid
			} else {
				lo = mid + 1
			}
		}
		page2Marker := lo

		for _, tc := range []struct {
			name     string
			maxBytes int
			want     string
			// prefix, when set, replaces want with a prefix check.
			prefix string
		}{
			{name: "within the limit", maxBytes: 1 << 20, want: full},
			{name: "before page 1", maxBytes: 10, want: "[text truncated before page 1 of 2: the extracted text reached the 10-byte limit, so later pages were not read]"},
			{name: "in page 1", maxBytes: 40, prefix: "--- page 1 of 2 ---\nQuarterly", want: "\n\n[text truncated in page 1 of 2: the extracted text reached the 40-byte limit, so later pages were not read]"},
			{name: "between pages", maxBytes: page2Marker - 1, want: page1 + "\n\n" + pdfTruncatedNotice(2, 2, false, page2Marker-1)},
			{name: "in page 2", maxBytes: page2Marker + 10, prefix: page1 + "\n\n--- page 2 of 2 ---\nOutlook", want: "\n\n" + pdfTruncatedNotice(2, 2, true, page2Marker+10)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				text := extract(t, tc.maxBytes)
				if tc.prefix == "" {
					if text != tc.want {
						t.Errorf("text = %q, want %q", text, tc.want)
					}
					return
				}
				if !strings.HasPrefix(text, tc.prefix) || !strings.HasSuffix(text, tc.want) {
					t.Errorf("text = %q, want prefix %q and suffix %q", text, tc.prefix, tc.want)
				}
				if n := len(text) - len(tc.want); n > tc.maxBytes {
					t.Errorf("%d bytes before the notice, want at most %d", n, tc.maxBytes)
				}
			})
		}
		if !strings.Contains(pdfTruncatedNotice(2, 2, false, page2Marker-1), "before page 2 of 2") {
			t.Error("between-pages notice does not say before page 2")
		}

		// Separators count toward the limit: every limit from 10 bytes to the
		// whole text of a page of single-character items that each gain a
		// space or a newline (which costs 6, its escape's length).
		separated, err := os.ReadFile(filepath.Join("testdata", "separated-items.pdf"))
		if err != nil {
			t.Fatal(err)
		}
		gridPage := pdfPageRange{first: 3, last: 3}
		extractGrid := func(t *testing.T, maxBytes int) string {
			t.Helper()
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			text, _, err := extractPDFText(callCtx, sess.Context, separated, "", maxBytes, gridPage)
			if err != nil {
				t.Fatalf("extractPDFText(%d): %v", maxBytes, err)
			}
			return text
		}
		fullGrid := "--- page 3 of 8 ---\n" + separatedGridText
		if got := extractGrid(t, 1<<20); got != fullGrid {
			t.Fatalf("text = %q, want %q", got, fullGrid)
		}
		for maxBytes := 10; maxBytes < len(fullGrid)+40; maxBytes++ {
			text := extractGrid(t, maxBytes)
			if text == fullGrid {
				continue
			}
			before, inPage := "\n\n"+pdfTruncatedNotice(3, 8, false, maxBytes), "\n\n"+pdfTruncatedNotice(3, 8, true, maxBytes)
			cut, found := strings.CutSuffix(text, inPage)
			if !found {
				// Stopped before the page's marker: the notice alone.
				if text != strings.TrimPrefix(before, "\n\n") {
					t.Errorf("maxBytes %d: text = %q, want it to end with %q", maxBytes, text, inPage)
				}
				continue
			}
			if !strings.HasPrefix(fullGrid, cut) {
				t.Errorf("maxBytes %d: text before the notice %q is not a prefix of %q", maxBytes, cut, fullGrid)
			}
			// What the limit counts: the cut text, with each newline after
			// the marker's at its escape's length, and the blank line before
			// the marker.
			if n := len(cut) + 5*(strings.Count(cut, "\n")-1) + 2; n > maxBytes {
				t.Errorf("maxBytes %d: %d bytes counted before the notice", maxBytes, n)
			}
			if len(cut) > maxBytes {
				t.Errorf("maxBytes %d: %d bytes before the notice", maxBytes, len(cut))
			}
		}
		assertExtractionPageClosed(t, mgr, sessionID)
	})

	t.Run("pdf non-ASCII text truncated at the limit", func(t *testing.T) {
		sess, ok := mgr.GetSession(ctx, sessionID)
		if !ok {
			t.Fatal("session is gone")
		}
		extract := func(t *testing.T, data []byte, maxBytes int) string {
			t.Helper()
			callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			text, _, err := extractPDFText(callCtx, sess.Context, data, "", maxBytes, pdfPageRange{})
			if err != nil {
				t.Fatalf("extractPDFText(%d): %v", maxBytes, err)
			}
			return text
		}
		// Two-, three- and four-byte characters, and a control character,
		// which costs 6, the length of its escape.
		const body = "Café 東京 😀😀 naïve\x07end"
		const marker = "--- page 1 of 1 ---\n"
		data := unicodeTestPDF(body)
		full := extract(t, data, 1<<20)
		if full != marker+body {
			t.Fatalf("text = %q, want %q", full, marker+body)
		}

		// Every limit from just past the marker's budget (22: the marker and
		// the blank line before it) to the whole text, so the cut falls on
		// each character, including inside each surrogate pair.
		for maxBytes := 23; maxBytes < len(marker)+len(body)+5; maxBytes++ {
			text := extract(t, data, maxBytes)
			if text == full {
				continue
			}
			notice := "\n\n" + pdfTruncatedNotice(1, 1, true, maxBytes)
			cut, found := strings.CutSuffix(text, notice)
			if !found {
				t.Errorf("maxBytes %d: text = %q, want it to end with %q", maxBytes, text, notice)
				continue
			}
			if !utf8.ValidString(cut) || !strings.HasPrefix(full, cut) {
				t.Errorf("maxBytes %d: text before the notice %q is not a prefix of %q", maxBytes, cut, full)
			}
			if len(cut) > maxBytes {
				t.Errorf("maxBytes %d: %d bytes before the notice", maxBytes, len(cut))
			}
		}

		// An Identity /ToUnicode turns each code into the code unit of the
		// same value, so this page's text is a run of lone low surrogates.
		lone := make([]uint16, 1000)
		for i := range lone {
			lone[i] = 0xdc00
		}
		const loneMax = 100
		text := extract(t, buildType0TestPDF(lone, "/Identity-H"), loneMax)
		notice := "\n\n" + pdfTruncatedNotice(1, 1, true, loneMax)
		if cut, found := strings.CutSuffix(text, notice); !found || len(cut) > loneMax {
			t.Errorf("lone surrogates: %d bytes, want at most %d before %q", len(text), loneMax, notice)
		}
		assertExtractionPageClosed(t, mgr, sessionID)
	})

	t.Run("pdf in temporary session", func(t *testing.T) {
		before := openContexts(pool)
		result := call(t, map[string]any{"url": ts.URL + "/report.pdf"})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if text := resultTexts(result)[0]; !strings.Contains(text, "--- page 1 of 2 ---") || !strings.Contains(text, "--- page 2 of 2 ---") {
			t.Errorf("content = %q, want both page markers", text)
		}
		if n := openContexts(pool); n != before {
			t.Errorf("%d browser contexts after a session-less PDF fetch, want %d as before it", n, before)
		}
	})

	t.Run("pdf in other engines", func(t *testing.T) {
		for _, browserType := range []string{"firefox", "webkit"} {
			t.Run(browserType, func(t *testing.T) {
				created, err := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)(ctx, mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: "session_create", Arguments: map[string]any{"browserType": browserType}},
				})
				if err != nil {
					t.Fatalf("create handler returned error: %v", err)
				}
				if created.IsError {
					// Only a missing browser is a skip; any other failure fails.
					skipIfPlaywrightNotInstalled(t, extractErrorFromResult(created))
					t.Fatalf("%s session failed: %s", browserType, extractTextContent(created.Content))
				}
				id := strings.TrimPrefix(extractTextContent(created.Content), "Created session: ")
				defer mgr.CloseSession(ctx, id)

				result := call(t, map[string]any{"url": ts.URL + "/report.pdf", "sessionId": id})
				if result.IsError {
					t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
				}
				if text := resultTexts(result)[0]; !strings.Contains(text, "--- page 2 of 2 ---\nOutlook") {
					t.Errorf("content = %q, want both pages' text", text)
				}
			})
		}
	})

	t.Run("pdf sniffed", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/download", "sessionId": sessionID})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if text := resultTexts(result)[0]; !strings.HasPrefix(text, "--- page 1 of 2 ---\nQuarterly Results") {
			t.Errorf("content = %q, want the PDF's text", text)
		}
	})

	t.Run("scanned pdf", func(t *testing.T) {
		// The notice comes whole within a small maxChars.
		result := call(t, map[string]any{"url": ts.URL + "/scanned.pdf", "sessionId": sessionID, "maxChars": float64(100)})
		want := "[no text layer: 2 pages; this PDF may be scanned images]"
		if got := resultTexts(result)[0]; got != want {
			t.Errorf("content = %q, want %q", got, want)
		}

		// A selected page with no text gets its marker, not the notice.
		result = call(t, map[string]any{"url": ts.URL + "/scanned.pdf", "sessionId": sessionID, "pages": "2"})
		if got := resultTexts(result)[0]; got != "--- page 2 of 2 ---" {
			t.Errorf("pages 2 content = %q, want the page marker alone", got)
		}

		// A page tree that counts no pages, read whole, is no pages error.
		result = call(t, map[string]any{"url": ts.URL + "/no-pages.pdf", "sessionId": sessionID})
		if got := resultTexts(result)[0]; result.IsError || got != noTextLayerNotice(0) {
			t.Errorf("no-pages content = %q, want %q", got, noTextLayerNotice(0))
		}
	})

	t.Run("corrupt pdf", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/corrupt.pdf", "sessionId": sessionID})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "could not be parsed") || !strings.Contains(text, "damaged or not a PDF") {
			t.Fatalf("want [-32004] naming the parse error, got %q", text)
		}
		assertExtractionPageClosed(t, mgr, sessionID)

		// The session still serves the next call.
		next := call(t, map[string]any{"url": ts.URL + "/report.pdf", "sessionId": sessionID})
		if next.IsError {
			t.Fatalf("next call failed: %s", extractTextContent(next.Content))
		}
	})

	t.Run("encrypted pdf", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/encrypted.pdf", "sessionId": sessionID})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "password-protected") || strings.Contains(text, "correctly formatted") {
			t.Fatalf("want [-32004] saying the PDF is password-protected, got %q", text)
		}
		assertExtractionPageClosed(t, mgr, sessionID)
	})

	t.Run("pdf timeout", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/long.pdf", "sessionId": sessionID, "timeout": float64(2000)})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Fatalf("want [-32003], got %q", text)
		}
		assertExtractionPageClosed(t, mgr, sessionID)
	})

	t.Run("unsupported type", func(t *testing.T) {
		result := call(t, map[string]any{"url": ts.URL + "/image.png", "sessionId": sessionID})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "image/png") {
			t.Fatalf("want [-32004] naming image/png, got %q", text)
		}
	})
}

// assertExtractionPageClosed checks that the session's context holds only the
// session's own page, so no PDF extraction page was left open.
func assertExtractionPageClosed(t *testing.T, mgr session.BrowserSessionManager, sessionID string) {
	t.Helper()
	sess, ok := mgr.GetSession(context.Background(), sessionID)
	if !ok {
		t.Fatal("session is gone")
	}
	if n := len(sess.Context.Pages()); n != 1 {
		t.Errorf("context has %d pages, want only the session's page", n)
	}
}
