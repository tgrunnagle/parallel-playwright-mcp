package tools

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// fetchMockPage is a page whose only use in fetch is reading the user agent.
type fetchMockPage struct {
	playwright.Page
	userAgent string
	// block, when set, makes Evaluate wait until it is closed.
	block chan struct{}
	// err, when set, is returned by Evaluate.
	err error
}

func (p *fetchMockPage) Evaluate(expression string, arg ...any) (any, error) {
	if p.block != nil {
		<-p.block
	}
	if p.err != nil {
		return nil, p.err
	}
	return p.userAgent, nil
}

// TestSessionUserAgent checks each way the user-agent read ends, and that the
// fallback warning is logged only while the call's context is live.
func TestSessionUserAgent(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prev)

	block := make(chan struct{})
	defer close(block)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	for _, tc := range []struct {
		name     string
		ctx      context.Context
		page     *fetchMockPage
		want     string
		wantWarn bool
	}{
		{"read", context.Background(), &fetchMockPage{userAgent: "UA/1"}, "UA/1", false},
		{"evaluate error", context.Background(), &fetchMockPage{err: fmt.Errorf("page crashed")}, "", true},
		{"cancelled call", cancelled, &fetchMockPage{block: block}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			sess := &session.BrowserSession{ID: "s", ActiveTabID: "t", Pages: map[string]playwright.Page{"t": tc.page}}
			if got := sessionUserAgent(tc.ctx, sess); got != tc.want {
				t.Errorf("user agent = %q, want %q", got, tc.want)
			}
			if warned := strings.Contains(logs.String(), "could not read session user agent"); warned != tc.wantWarn {
				t.Errorf("warning logged = %v, want %v; logs: %q", warned, tc.wantWarn, logs.String())
			}
		})
	}
}

// fetchMockManager returns a manager holding one session, sess-fetch, with no
// browser context and a page reporting userAgent.
func fetchMockManager(userAgent string, headers map[string]string) *mockSessionManager {
	sess := &session.BrowserSession{
		ID:           "sess-fetch",
		ActiveTabID:  "tab-1",
		Pages:        map[string]playwright.Page{"tab-1": &fetchMockPage{userAgent: userAgent}},
		ExtraHeaders: headers,
	}
	return &mockSessionManager{
		getSessionFunc: func(id string) (*session.BrowserSession, bool) {
			if id == sess.ID {
				return sess, true
			}
			return nil, false
		},
	}
}

func callFetch(t *testing.T, mgr session.BrowserSessionManager, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	handler := FetchHandler(mgr, DefaultTimeoutConfig(), nil)
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "fetch", Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

func resultTexts(result *mcp.CallToolResult) []string {
	var out []string
	for _, c := range result.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			out = append(out, tc.Text)
		}
	}
	return out
}

func TestFetchHandler(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/data.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		fmt.Fprint(w, `{"a":1,"b":[true,null]}`)
	})
	mux.HandleFunc("/bom.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "\xef\xbb\xbf"+`{"a":1}`)
	})
	mux.HandleFunc("/invalid.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"a":1,`)
	})
	mux.HandleFunc("/bad-param.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset")
		fmt.Fprint(w, `{"a":1}`)
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "ua=%s x=%s", r.UserAgent(), r.Header.Get("X-Test"))
	})
	mux.HandleFunc("/to-6000", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:6000/x", http.StatusFound)
	})
	mux.HandleFunc("/to-file", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/hosts", http.StatusFound)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/image.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte("\x89PNG\r\n\x1a\n"))
	})
	mux.HandleFunc("/empty", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
	})
	release := make(chan struct{})
	defer close(release)
	mux.HandleFunc("/slow-headers", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/slow-body", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	mgr := fetchMockManager("TestAgent/1.0", map[string]string{"X-Test": "extra"})

	t.Run("session creation times out", func(t *testing.T) {
		m := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, fmt.Errorf("failed to create browser context: %w", context.DeadlineExceeded)
		}}
		result := callFetch(t, m, map[string]any{"url": ts.URL + "/data.json"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "creating a browser session") {
			t.Fatalf("result = %q (error %v), want a [-32003] error naming creating a browser session", text, result.IsError)
		}
	})

	t.Run("scheme rejected", func(t *testing.T) {
		// A manager with no sessions and no create function: reaching either
		// would fail the test differently, so [-32602] proves no request.
		created := false
		m := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			created = true
			return nil, fmt.Errorf("must not be called")
		}}
		result := callFetch(t, m, map[string]any{"url": "file:///etc/hosts"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Fatalf("want [-32602] error, got %q", text)
		}
		if !strings.Contains(text, `"file"`) {
			t.Errorf("error does not name the scheme: %q", text)
		}
		if created {
			t.Error("a session was created for a refused URL")
		}
	})

	t.Run("restricted port", func(t *testing.T) {
		result := callFetch(t, &mockSessionManager{}, map[string]any{"url": "http://127.0.0.1:6000/"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "port 6000") {
			t.Fatalf("want [-32602] naming port 6000, got %q", text)
		}
	})

	t.Run("restricted port after redirect", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/to-6000", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "port 6000") {
			t.Fatalf("want [-32602] naming port 6000, got %q", text)
		}
	})

	t.Run("scheme rejected after redirect", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/to-file", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Fatalf("want [-32602], got %q", text)
		}
	})

	t.Run("redirect cap", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/loop", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "10 redirects") {
			t.Fatalf("want [-32004] naming the redirect cap, got %q", text)
		}
	})

	t.Run("missing url", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Fatalf("want [-32602], got %q", text)
		}
	})

	t.Run("unknown session", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/data.json", "sessionId": "sess-other"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32001]") {
			t.Fatalf("want [-32001], got %q", text)
		}
	})

	t.Run("json reindented with source block", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/data.json", "sessionId": "sess-fetch"})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		texts := resultTexts(result)
		if len(texts) != 2 {
			t.Fatalf("want content and source block, got %d blocks: %q", len(texts), texts)
		}
		want := "{\n  \"a\": 1,\n  \"b\": [\n    true,\n    null\n  ]\n}"
		if texts[0] != want {
			t.Errorf("content = %q, want %q", texts[0], want)
		}
		var src map[string]any
		if err := json.Unmarshal([]byte(texts[1]), &src); err != nil {
			t.Fatalf("source block is not JSON: %v", err)
		}
		if src["contentType"] != "application/json" || src["httpStatus"] != float64(200) || src["url"] != ts.URL+"/data.json" {
			t.Errorf("unexpected source block: %v", src)
		}
		if src["totalChars"] != float64(len(want)) || !strings.HasPrefix(src["contentHash"].(string), "sha256:") {
			t.Errorf("unexpected totals in source block: %v", src)
		}
		if _, err := time.Parse(time.RFC3339, src["fetchedAt"].(string)); err != nil {
			t.Errorf("fetchedAt is not RFC 3339: %v", err)
		}
	})

	for _, tc := range []struct {
		name, path, want, contentType string
	}{
		{"json byte order mark stripped", "/bom.json", "{\n  \"a\": 1\n}", "application/json"},
		{"invalid json returned as served", "/invalid.json", `{"a":1,`, "application/json"},
		{"malformed content type parameter keeps the type", "/bad-param.json", "{\n  \"a\": 1\n}", "application/json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := callFetch(t, mgr, map[string]any{"url": ts.URL + tc.path, "sessionId": "sess-fetch"})
			if result.IsError {
				t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
			}
			texts := resultTexts(result)
			if texts[0] != tc.want {
				t.Errorf("content = %q, want %q", texts[0], tc.want)
			}
			var src sourceBlock
			if err := json.Unmarshal([]byte(texts[len(texts)-1]), &src); err != nil || src.ContentType != tc.contentType {
				t.Errorf("source block %q: want contentType %q (%v)", texts[len(texts)-1], tc.contentType, err)
			}
		})
	}

	t.Run("session user agent and headers", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/echo", "sessionId": "sess-fetch"})
		if got := resultTexts(result)[0]; got != "ua=TestAgent/1.0 x=extra" {
			t.Errorf("content = %q", got)
		}
	})

	t.Run("paging", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/echo", "sessionId": "sess-fetch", "maxChars": 3, "offset": 3})
		texts := resultTexts(result)
		if len(texts) != 3 || texts[0] != "TestAgent/1.0"[0:3] || !strings.Contains(texts[1], "offset=6") {
			t.Errorf("unexpected paged result: %q", texts)
		}
	})

	t.Run("http error", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/missing", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "404") || !strings.Contains(text, ts.URL+"/missing") {
			t.Fatalf("want [-32004] naming 404 and the URL, got %q", text)
		}
	})

	t.Run("unsupported type", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/image.png", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "image/png") {
			t.Fatalf("want [-32004] naming image/png, got %q", text)
		}
	})

	for _, path := range []string{"/slow-headers", "/slow-body"} {
		t.Run("timeout "+path, func(t *testing.T) {
			result := callFetch(t, mgr, map[string]any{"url": ts.URL + path, "sessionId": "sess-fetch", "timeout": float64(200)})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32003]") {
				t.Fatalf("want [-32003], got %q", text)
			}
		})
	}

	t.Run("busy page does not use up the timeout", func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		busy := fetchMockManager("", nil)
		sess, _ := busy.GetSession(context.Background(), "sess-fetch")
		sess.Pages["tab-1"] = &fetchMockPage{block: block}
		result := callFetch(t, busy, map[string]any{"url": ts.URL + "/data.json", "sessionId": "sess-fetch", "timeout": float64(5000)})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
	})

	t.Run("empty body", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/empty", "sessionId": "sess-fetch"})
		if got := resultTexts(result)[0]; got != emptyBodyNotice {
			t.Errorf("content = %q, want %q", got, emptyBodyNotice)
		}
	})
}

// TestFetchBodyLimit checks that bodies over the limit fail with [-32004]
// naming it, and that reading them never holds much more than the limit.
func TestFetchBodyLimit(t *testing.T) {
	// 1 GB of zeros compresses to about 1 MB.
	var bomb bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&bomb, gzip.BestCompression)
	chunk := make([]byte, 1<<20)
	for range 1024 {
		zw.Write(chunk)
	}
	zw.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		// Streamed without a Content-Length, so only the read can catch it.
		w.Header().Set("Content-Type", "text/plain")
		line := bytes.Repeat([]byte("x"), 1<<20)
		for range 25 {
			if _, err := w.Write(line); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	})
	mux.HandleFunc("/big-declared", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", fmt.Sprint(25<<20))
		w.Write(bytes.Repeat([]byte("x"), 1<<20))
	})
	mux.HandleFunc("/bomb", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(bomb.Bytes())
	})
	mux.HandleFunc("/at-limit", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(make([]byte, fetchMaxBodyBytes))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	mgr := fetchMockManager("", nil)
	for _, path := range []string{"/big", "/big-declared", "/bomb"} {
		t.Run(path, func(t *testing.T) {
			var result *mcp.CallToolResult
			growth := peakHeapGrowth(func() {
				result = callFetch(t, mgr, map[string]any{"url": ts.URL + path, "sessionId": "sess-fetch"})
			})

			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "20 MB limit") {
				t.Fatalf("want [-32004] naming the limit, got %q", text)
			}
			if growth >= 64<<20 {
				t.Errorf("heap grew by %d MB during the call, want under 64 MB", growth>>20)
			}
		})
	}

	t.Run("body at the limit is read", func(t *testing.T) {
		resp, err := doFetch(context.Background(), fetchRequest{url: mustParseURL(t, ts.URL+"/at-limit")})
		if err != nil {
			t.Fatalf("doFetch: %v", err)
		}
		if len(resp.body) != fetchMaxBodyBytes {
			t.Errorf("body is %d bytes, want %d", len(resp.body), fetchMaxBodyBytes)
		}
	})
}

// peakHeapGrowth runs fn and returns how far the heap grew above its starting
// size while fn ran, sampled every millisecond.
func peakHeapGrowth(fn func()) int64 {
	runtime.GC()
	var start runtime.MemStats
	runtime.ReadMemStats(&start)

	var peak atomic.Uint64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()

	fn()
	close(done)
	wg.Wait()
	return int64(peak.Load()) - int64(start.HeapAlloc)
}

// TestFetchNestedJSON checks that a deeply nested JSON body, whose indented
// form would be around a gigabyte, is returned as served without the heap
// growing past the bound the body limit is held to.
func TestFetchNestedJSON(t *testing.T) {
	const depth = 10000
	body := strings.Repeat("[", depth) + strings.Repeat("0,", 5000) + "0" + strings.Repeat("]", depth)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	defer ts.Close()

	mgr := fetchMockManager("", nil)
	var result *mcp.CallToolResult
	growth := peakHeapGrowth(func() {
		result = callFetch(t, mgr, map[string]any{"url": ts.URL, "sessionId": "sess-fetch", "maxChars": 100})
	})
	if result.IsError {
		t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
	}
	if got := resultTexts(result)[0]; got != body[:100] {
		t.Errorf("content = %q, want the body as served", got)
	}
	if growth >= 64<<20 {
		t.Errorf("heap grew by %d MB during the call, want under 64 MB", growth>>20)
	}
}

// TestIndentedSizeExceeds checks the bound against json.Indent's real output.
func TestIndentedSizeExceeds(t *testing.T) {
	for _, tc := range []struct {
		body string
		// exact is set when the bound equals the real size: no empty
		// containers and no whitespace between tokens.
		exact bool
	}{
		{`{}`, false},
		{`[]`, false},
		{`0`, true},
		{`"a,b:{[\"]"`, true},
		{`{"a":1,"b":[true,null,{"c":"x,y"}]}`, true},
		{` { "a" : [ 1 , 2 ] } `, false},
		{`[[[[[1,2],[3]]]]]`, true},
		// Strings full of structural characters and escaped quotes.
		{`{"k[":"]{,:}\"[,","\\":[":\",{"]}`, true},
	} {
		t.Run(tc.body, func(t *testing.T) {
			var out bytes.Buffer
			if err := json.Indent(&out, []byte(tc.body), "", "  "); err != nil {
				t.Fatal(err)
			}
			// An upper bound: a limit one under the real size is passed.
			if !indentedSizeExceeds([]byte(tc.body), out.Len()-1) {
				t.Errorf("bound is under the real size %d", out.Len())
			}
			if tc.exact && indentedSizeExceeds([]byte(tc.body), out.Len()) {
				t.Errorf("bound is over the real size %d", out.Len())
			}
		})
	}

	nested := strings.Repeat("[", 10000) + "0" + strings.Repeat("]", 10000)
	if !indentedSizeExceeds([]byte(nested), fetchMaxIndentedBytes) {
		t.Error("deeply nested body is not caught")
	}
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestCheckFetchURL(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want string // substring of the error, or "" for accepted
	}{
		{"https://example.com/a.pdf", ""},
		{"http://example.com:8080/", ""},
		{"http://example.com:80/", ""},
		{"ftp://example.com/", `scheme "ftp"`},
		{"javascript:alert(1)", `scheme "javascript"`},
		{"data:text/plain,hi", `scheme "data"`},
		{"http:///path", "no host"},
		{"http://example.com:25/", "port 25"},
		{"http://example.com:6667/", "port 6667"},
		{"https://example.com:10080/", "port 10080"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			_, err := parseFetchURL(tc.url)
			if tc.want == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestFetchedKind(t *testing.T) {
	for _, tc := range []struct {
		mediaType string
		body      string
		want      bodyKind
	}{
		{"application/json", "{}", kindJSON},
		{"application/ld+json", "{}", kindJSON},
		{"text/csv", "a,b", kindText},
		{"text/html", "<p>", kindText},
		{"application/xml", "<a/>", kindText},
		{"application/atom+xml", "<a/>", kindText},
		{"application/octet-stream", "binary", kindUnsupported},
		{"", "plain text", kindText},
		{"", "bin\x00ary", kindUnsupported},
		{"image/png", "\x89PNG", kindUnsupported},
	} {
		t.Run(tc.mediaType+" "+tc.body, func(t *testing.T) {
			if got := fetchedKind(tc.mediaType, []byte(tc.body)); got != tc.want {
				t.Errorf("fetchedKind = %v, want %v", got, tc.want)
			}
		})
	}
}

// fakeCookieContext is a browser context holding cookies. Like Playwright's
// driver, Cookies treats every cookie as a domain cookie and matches the
// encoded path by bare prefix, so the tests see what fetch must filter out
// again. A set err is returned instead.
type fakeCookieContext struct {
	playwright.BrowserContext
	cookies []playwright.Cookie
	err     error
}

func (c *fakeCookieContext) Cookies(urls ...string) ([]playwright.Cookie, error) {
	if c.err != nil {
		return nil, c.err
	}
	u, err := url.Parse(urls[0])
	if err != nil {
		return nil, err
	}
	var out []playwright.Cookie
	for _, ck := range c.cookies {
		domain := "." + strings.ToLower(strings.TrimPrefix(ck.Domain, "."))
		if !strings.HasSuffix("."+strings.ToLower(u.Hostname()), domain) || !strings.HasPrefix(u.EscapedPath(), ck.Path) {
			continue
		}
		out = append(out, ck)
	}
	return out, nil
}

func TestSessionCookieHeader(t *testing.T) {
	bctx := &fakeCookieContext{cookies: []playwright.Cookie{
		{Name: "host", Value: "h", Domain: "a.test", Path: "/"},
		{Name: "dom", Value: "d", Domain: ".a.test", Path: "/"},
		{Name: "app", Value: "p", Domain: "a.test", Path: "/app"},
		{Name: "raw", Value: `{"uid":1, "x":"a;b\c"}`, Domain: "a.test", Path: "/"},
		{Name: "spaced", Value: "s", Domain: "b.test", Path: "/files/a%20b"},
		{Name: "mixed", Value: "m", Domain: "Mixed.Test", Path: "/"},
		{Name: "mixeddom", Value: "md", Domain: ".Mixed.Test", Path: "/"},
	}}
	for _, tc := range []struct {
		url, want string
	}{
		{"http://a.test/", `host=h; dom=d; raw={"uid":1, "x":"a;b\c"}`},
		{"http://A.Test/app/x", `app=p; host=h; dom=d; raw={"uid":1, "x":"a;b\c"}`},
		{"http://a.test/app", `app=p; host=h; dom=d; raw={"uid":1, "x":"a;b\c"}`},
		// Host-only cookies stay off subdomains; the domain cookie goes.
		{"http://sub.a.test/app", "dom=d"},
		// /app does not path-match /apppublic.
		{"http://a.test/apppublic", `host=h; dom=d; raw={"uid":1, "x":"a;b\c"}`},
		{"http://other.test/", ""},
		// Paths compare percent-encoded, as the browser compares them.
		{"http://b.test/files/a%20b/x", "spaced=s"},
		{"http://a.test/app%2Fsecret", `host=h; dom=d; raw={"uid":1, "x":"a;b\c"}`},
		// Cookie domains compare without case.
		{"http://mixed.test/", "mixed=m; mixeddom=md"},
		{"http://sub.mixed.test/", "mixeddom=md"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			if got := sessionCookieHeader(bctx, mustParseURL(t, tc.url)); got != tc.want {
				t.Errorf("Cookie = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("read error sends none", func(t *testing.T) {
		failing := &fakeCookieContext{cookies: bctx.cookies, err: fmt.Errorf("context closed")}
		if got := sessionCookieHeader(failing, mustParseURL(t, "http://a.test/")); got != "" {
			t.Errorf("Cookie = %q, want none", got)
		}
	})
}

// TestFetchSendsSessionCookies checks the Cookie header that reaches the
// server, on the first request and after a redirect to a subdomain, and that
// an Accept-Encoding extra header does not stop decompression.
func TestFetchSendsSessionCookies(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			// localhost resolves like 127.0.0.1 but is a different cookie host.
			http.Redirect(w, r, strings.Replace("http://"+r.Host, "127.0.0.1", "localhost", 1)+"/echo", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "cookie=%s encoding=%s", r.Header.Get("Cookie"), r.Header.Get("Accept-Encoding"))
	}))
	defer ts.Close()

	bctx := &fakeCookieContext{cookies: []playwright.Cookie{
		{Name: "sid", Value: `{"a":1},b c`, Domain: "127.0.0.1", Path: "/"},
		{Name: "lh", Value: "2", Domain: "localhost", Path: "/"},
	}}
	for _, tc := range []struct {
		path, want string
	}{
		{"/echo", `cookie=sid={"a":1},b c encoding=gzip`},
		// The redirected request carries the target host's cookie, and only it.
		{"/redirect", "cookie=lh=2 encoding=gzip"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := doFetch(context.Background(), fetchRequest{
				url:     mustParseURL(t, ts.URL+tc.path),
				headers: map[string]string{"accept-encoding": "br"},
				cookies: bctx,
			})
			if err != nil {
				t.Fatalf("doFetch: %v", err)
			}
			if got := string(resp.body); got != tc.want {
				t.Errorf("body = %q, want %q", got, tc.want)
			}
		})
	}
}
