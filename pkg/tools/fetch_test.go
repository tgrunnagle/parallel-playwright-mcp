package tools

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"
)

// fetchMockPage is a page whose only use in fetch is reading the user agent.
type fetchMockPage struct {
	playwright.Page
	userAgent string
	// block, when set, makes Evaluate wait until it is closed.
	block chan struct{}
	// err, when set, is returned by Evaluate.
	err error
	// raw, when set, is returned by Evaluate as is, in place of the user agent.
	raw string
}

func (p *fetchMockPage) Evaluate(expression string, arg ...any) (any, error) {
	if p.block != nil {
		<-p.block
	}
	if p.err != nil {
		return nil, p.err
	}
	if p.raw != "" {
		return p.raw, nil
	}
	return boundedText(p.userAgent), nil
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
		{"page altered", context.Background(), &fetchMockPage{raw: pageAlteredMarker}, "", false},
		{"evaluate error", context.Background(), &fetchMockPage{err: fmt.Errorf("page crashed")}, "", true},
		{"cancelled call", cancelled, &fetchMockPage{block: block}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			sess := &session.BrowserSession{ID: "s", ActiveTabID: "t", Pages: map[string]playwright.Page{"t": tc.page}}
			got, err := sessionUserAgent(tc.ctx, sess)
			if got != tc.want {
				t.Errorf("user agent = %q, want %q", got, tc.want)
			}
			if wantAltered := tc.page.raw == pageAlteredMarker; stderrors.Is(err, errPageAltered) != wantAltered || (!wantAltered && err != nil) {
				t.Errorf("err = %v, want errPageAltered only for the marker", err)
			}
			if warned := strings.Contains(logs.String(), "could not read session user agent"); warned != tc.wantWarn {
				t.Errorf("warning logged = %v, want %v; logs: %q", warned, tc.wantWarn, logs.String())
			}
		})
	}
}

// noPageContext is a browser context that cannot open a page.
type noPageContext struct{ playwright.BrowserContext }

func (noPageContext) NewPage() (playwright.Page, error) {
	return nil, fmt.Errorf("target closed")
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
	handler := FetchHandler(mgr, DefaultTimeoutConfig(), nil, nil, nil, nil)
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
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	mux.HandleFunc("/rate-limited", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	mux.HandleFunc("/rate-limited-long", func(w http.ResponseWriter, r *http.Request) {
		// 200 characters with a quote and a newline; net/http writes the
		// newline as a space, so the handler sees none. "retry after is
		// cleaned" passes one to httpStatusError directly.
		w.Header().Set("Retry-After", `"`+strings.Repeat("a", 20)+"\n"+strings.Repeat("b", 178))
		w.WriteHeader(http.StatusTooManyRequests)
	})
	mux.HandleFunc("/server-error-big", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("<p>" + strings.Repeat("x", 1<<20)))
	})
	mux.HandleFunc("/server-error-cut", func(w http.ResponseWriter, r *http.Request) {
		// "é" straddles byte 2048, the end of what is read for the excerpt.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, strings.Repeat("a", fetchErrorBodyBytes-1)+"é and more")
	})
	mux.HandleFunc("/missing-deflate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "deflate")
		w.WriteHeader(http.StatusNotFound)
		zw := zlib.NewWriter(w)
		fmt.Fprint(zw, "not found")
		zw.Close()
	})
	mux.HandleFunc("/missing-shift-jis", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=shift_jis")
		w.WriteHeader(http.StatusNotFound)
		body, _ := japanese.ShiftJIS.NewEncoder().String("<p>ページが見つかりません</p>")
		fmt.Fprint(w, body)
	})
	mux.HandleFunc("/csv-shift-jis", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/csv; charset=shift_jis")
		body, _ := japanese.ShiftJIS.NewEncoder().String("日付,値\r\n")
		fmt.Fprint(w, body)
	})
	mux.HandleFunc("/forbidden-png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("\x89PNG\r\n\x1a\n"))
	})
	mux.HandleFunc("/missing-br", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "br")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, "compressed bytes")
	})
	mux.HandleFunc("/bad-request", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "  He said \"no\"\r\n\tbye\n")
	})
	mux.HandleFunc("/image.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte("\x89PNG\r\n\x1a\n"))
	})
	mux.HandleFunc("/doc.pdf", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		fmt.Fprint(w, "%PDF-1.4\n")
	})
	mux.HandleFunc("/empty", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
	})
	mux.HandleFunc("/shift-jis", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=shift_jis")
		body, _ := japanese.ShiftJIS.NewEncoder().String("<p>日本語のテキスト</p>")
		fmt.Fprint(w, body)
	})
	mux.HandleFunc("/utf-16", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		body, _ := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().String("Grüße, 世界")
		fmt.Fprint(w, body)
	})
	mux.HandleFunc("/meta-1252", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		// 0x93 and 0x94 are curly quotes in windows-1252 and controls in Latin-1.
		fmt.Fprint(w, "<head><meta charset=\"windows-1252\"></head><p>caf\xe9 \x93na\xefve\x94</p>")
	})
	mux.HandleFunc("/latin-1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "caf\xe9 cr\xe8me br\xfbl\xe9e")
	})
	mux.HandleFunc("/unknown-charset", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=no-such-charset")
		fmt.Fprint(w, "na\xefve")
	})
	mux.HandleFunc("/data.csv", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/csv")
		fmt.Fprint(w, "date,value\r\n2024-01-01,1.5\r\n")
	})
	mux.HandleFunc("/png-octet", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte("\x89PNG\r\n\x1a\n"))
	})
	mux.HandleFunc("/nul-octet", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte("bin\x00ary"))
	})
	mux.HandleFunc("/br", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "br")
		w.Write([]byte("\x8b\x03\x80{}\x03"))
	})
	mux.HandleFunc("/deflate-zlib", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "deflate")
		zw := zlib.NewWriter(w)
		fmt.Fprint(zw, `{"a":1}`)
		zw.Close()
	})
	mux.HandleFunc("/encoding-long", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", `br") next`+strings.Repeat("x", 60))
		fmt.Fprint(w, "compressed bytes")
	})
	mux.HandleFunc("/deflate-empty", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "deflate")
	})
	mux.HandleFunc("/deflate-raw", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "Deflate")
		fw, _ := flate.NewWriter(w, flate.BestCompression)
		fmt.Fprint(fw, `{"a":1}`)
		fw.Close()
	})
	release := make(chan struct{})
	defer close(release)
	mux.HandleFunc("/slow-headers", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/stalled-error", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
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

	// noCreate is a manager whose CreateSession fails the test.
	noCreate := func(t *testing.T) *mockSessionManager {
		return &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			t.Error("CreateSession called")
			return nil, fmt.Errorf("must not be called")
		}}
	}

	t.Run("session-less fetch does not create a session", func(t *testing.T) {
		result := callFetch(t, noCreate(t), map[string]any{"url": ts.URL + "/data.json"})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if got := resultTexts(result)[0]; got != "{\n  \"a\": 1,\n  \"b\": [\n    true,\n    null\n  ]\n}" {
			t.Errorf("content = %q, want the re-indented body", got)
		}
	})

	t.Run("pdf session creation times out", func(t *testing.T) {
		created := 0
		m := &mockSessionManager{createSessionFunc: func(_ context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
			created++
			if !opts.Temporary || opts.BrowserType != browser.BrowserChromium {
				t.Errorf("session options = %+v, want a temporary Chromium session", opts)
			}
			return nil, fmt.Errorf("failed to create browser context: %w", context.DeadlineExceeded)
		}}
		result := callFetch(t, m, map[string]any{"url": ts.URL + "/doc.pdf"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "creating a browser session") {
			t.Fatalf("result = %q (error %v), want a [-32003] error naming creating a browser session", text, result.IsError)
		}
		if created != 1 {
			t.Errorf("CreateSession called %d times, want once, after the download", created)
		}
	})

	t.Run("pdf temporary session closed when extraction fails", func(t *testing.T) {
		var closed []string
		m := &mockSessionManager{
			createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
				return &session.BrowserSession{ID: "sess-tmp", Context: noPageContext{}}, nil
			},
			closeSessionFunc: func(_ context.Context, id string) error {
				closed = append(closed, id)
				return nil
			},
		}
		result := callFetch(t, m, map[string]any{"url": ts.URL + "/doc.pdf"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.Contains(text, "could not open a page for PDF extraction") {
			t.Fatalf("result = %q (error %v), want the extraction error", text, result.IsError)
		}
		if len(closed) != 1 || closed[0] != "sess-tmp" {
			t.Errorf("closed sessions = %q, want the temporary session closed once", closed)
		}
	})

	t.Run("default engine", func(t *testing.T) {
		m := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, &session.LimitError{Limit: session.LimitMaxTotal, Value: 1}
		}}
		engines := &BrowserTypes{Enabled: []browser.BrowserType{browser.BrowserFirefox}, Default: browser.BrowserFirefox}
		handler := FetchHandler(m, DefaultTimeoutConfig(), nil, nil, nil, engines)
		if _, err := handler(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "fetch", Arguments: map[string]any{"url": ts.URL + "/doc.pdf"}},
		}); err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if !m.lastCreateOpts.Temporary || m.lastCreateOpts.BrowserType != browser.BrowserFirefox {
			t.Errorf("session options = %+v, want a temporary session on the server's default firefox", m.lastCreateOpts)
		}
	})

	t.Run("pdf session on a disabled engine", func(t *testing.T) {
		m := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, fmt.Errorf("failed to create browser context: %w: chromium", browser.ErrBrowserTypeDisabled)
		}}
		result := callFetch(t, m, map[string]any{"url": ts.URL + "/doc.pdf"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "browserType chromium is not enabled on this server") {
			t.Errorf("result = %q (error %v), want the [-32602] disabled-engine error", text, result.IsError)
		}
	})

	t.Run("pdf at the session limit", func(t *testing.T) {
		m := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
			return nil, &session.LimitError{Limit: session.LimitMaxTotal, Value: 3}
		}}
		result := callFetch(t, m, map[string]any{"url": ts.URL + "/doc.pdf"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "maxTotal (3)") {
			t.Fatalf("result = %q (error %v), want the session-limit error naming maxTotal (3)", text, result.IsError)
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

	for _, tc := range []struct {
		name, path, want string
	}{
		{"charset from header", "/shift-jis", "<p>日本語のテキスト</p>"},
		{"utf-16 byte order mark", "/utf-16", "Grüße, 世界"},
		{"charset from meta", "/meta-1252", "<head><meta charset=\"windows-1252\"></head><p>café “naïve”</p>"},
		{"undeclared latin-1", "/latin-1", "café crème brûlée"},
		{"unknown charset label ignored", "/unknown-charset", "naïve"},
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
			if err := json.Unmarshal([]byte(texts[len(texts)-1]), &src); err != nil {
				t.Fatalf("source block is not JSON: %v", err)
			}
			if src.TotalChars != utf8.RuneCountInString(tc.want) || src.ContentHash != contentHash(tc.want) {
				t.Errorf("source block totals = %d, %s; want them for the decoded text", src.TotalChars, src.ContentHash)
			}
		})
	}

	t.Run("session user agent and headers", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/echo", "sessionId": "sess-fetch"})
		if got := resultTexts(result)[0]; got != "ua=TestAgent/1.0 x=extra" {
			t.Errorf("content = %q", got)
		}
	})

	t.Run("extra headers on a redirect to another host", func(t *testing.T) {
		second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "host=%s key=%q auth=%q", r.Host, r.Header.Get("X-Api-Key"), r.Header.Get("Authorization"))
		}))
		defer second.Close()
		_, port, err := net.SplitHostPort(second.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://localhost:"+port+"/landing", http.StatusFound)
		}))
		defer first.Close()
		if !strings.HasPrefix(first.URL, "http://127.0.0.1:") {
			t.Fatalf("first server at %s, want 127.0.0.1", first.URL)
		}

		redirectMgr := fetchMockManager("TestAgent/1.0", map[string]string{"Authorization": "Bearer secret", "X-Api-Key": "key-1"})
		result := callFetch(t, redirectMgr, map[string]any{"url": first.URL + "/start", "sessionId": "sess-fetch"})
		if result.IsError {
			t.Fatalf("fetch failed: %v", resultTexts(result))
		}
		if got, want := resultTexts(result)[0], fmt.Sprintf(`host=localhost:%s key="key-1" auth=""`, port); got != want {
			t.Errorf("second host saw %q, want %q", got, want)
		}
	})

	t.Run("session-less user agent", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opts *FetchOptions
			want string
		}{
			{"from the function", &FetchOptions{UserAgent: func() string { return "Mozilla/5.0 Chrome/150.0.0.0" }}, "Mozilla/5.0 Chrome/150.0.0.0"},
			{"no options", nil, browser.BuiltinUserAgent(browser.BrowserChromium)},
			{"no function", &FetchOptions{}, browser.BuiltinUserAgent(browser.BrowserChromium)},
			{"empty from the function", &FetchOptions{UserAgent: func() string { return "" }}, browser.BuiltinUserAgent(browser.BrowserChromium)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				handler := FetchHandler(&mockSessionManager{}, DefaultTimeoutConfig(), nil, nil, tc.opts, nil)
				result, err := handler(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: "fetch", Arguments: map[string]any{"url": ts.URL + "/echo"}},
				})
				if err != nil || result.IsError {
					t.Fatalf("fetch failed: %v %s", err, extractTextContent(result.Content))
				}
				got := resultTexts(result)[0]
				if got != "ua="+tc.want+" x=" {
					t.Errorf("content = %q, want the user agent %q and no extra header", got, tc.want)
				}
				if strings.Contains(got, "Go-http-client") {
					t.Errorf("request sent Go's default user agent: %q", got)
				}
			})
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
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "HTTP 404") || !strings.Contains(text, ts.URL+"/missing") {
			t.Fatalf("want [-32004] naming 404 and the URL, got %q", text)
		}
		if !strings.Contains(text, `response began: "{\"message\":\"Not Found\"}"`) {
			t.Errorf("want the response body's message, got %q", text)
		}
		if !strings.Contains(text, "Check the URL") || strings.Contains(text, "correctly formatted") {
			t.Errorf("want the not-found hint in place of the default suggestion, got %q", text)
		}

		// Without a session, no session is created for it.
		result = callFetch(t, noCreate(t), map[string]any{"url": ts.URL + "/missing"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "404") {
			t.Fatalf("session-less: want [-32004] naming 404, got %q", text)
		}
	})

	t.Run("rate limited", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/rate-limited", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, `HTTP 429, retry after "30"`) {
			t.Fatalf("want [-32004] naming 429 and the Retry-After value, got %q", text)
		}
		if !strings.Contains(text, "The server is rate limiting; wait before retrying") || strings.Contains(text, "response began") {
			t.Errorf("want the rate-limit hint and no excerpt of the empty body, got %q", text)
		}

		result = callFetch(t, mgr, map[string]any{"url": ts.URL + "/rate-limited-long", "sessionId": "sess-fetch"})
		text = extractTextContent(result.Content)
		want := `retry after "\"` + strings.Repeat("a", 20) + " " + strings.Repeat("b", 17) + `"`
		if !strings.Contains(text, want) || strings.ContainsAny(text, "\r\n") {
			t.Errorf("want %s, cut at 40 characters on one line, got %q", want, text)
		}
	})

	t.Run("error body is bounded", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/server-error-big", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		want := `HTTP 500, response began: "<p>` + strings.Repeat("x", fetchErrorExcerptChars-3) + `"`
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, want) {
			t.Fatalf("want [-32004] with a 300-character excerpt, got %q", text)
		}
		if !strings.Contains(text, "The server failed; retrying later may work") {
			t.Errorf("want the server-error hint, got %q", text)
		}

		var read atomic.Int64
		transport := countingTransport{base: (*URLPolicy)(nil).fetchTransport(), read: &read}
		_, err := doFetch(context.Background(), fetchRequest{url: mustParseURL(t, ts.URL+"/server-error-big"), transport: transport})
		if err == nil {
			t.Fatal("doFetch succeeded, want the HTTP error")
		}
		if n := read.Load(); n == 0 || n > fetchErrorBodyBytes {
			t.Errorf("read %d bytes of the error body, want between 1 and %d", n, fetchErrorBodyBytes)
		}
	})

	t.Run("character cut at the end of the error body read", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/server-error-cut", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		want := `HTTP 500, response began: "` + strings.Repeat("a", fetchErrorExcerptChars) + `"`
		if !result.IsError || !strings.Contains(text, want) || strings.Contains(text, "�") {
			t.Errorf("want a 300-character excerpt without U+FFFD, got %q", text)
		}
	})

	t.Run("error body in a declared charset", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/missing-shift-jis", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !strings.Contains(text, `HTTP 404, response began: "<p>ページが見つかりません</p>"`) {
			t.Errorf("want the decoded Shift_JIS excerpt, got %q", text)
		}
	})

	t.Run("stalled error body", func(t *testing.T) {
		start := time.Now()
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/stalled-error", "sessionId": "sess-fetch", "timeout": float64(30000)})
		elapsed := time.Since(start)
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.Contains(text, `HTTP 503, response began: "partial"`) {
			t.Errorf("want [-32004] quoting what arrived, got %q", text)
		}
		if elapsed > fetchErrorBodyWait+5*time.Second {
			t.Errorf("took %v, want about %v", elapsed, fetchErrorBodyWait)
		}
	})

	t.Run("retry after is cleaned", func(t *testing.T) {
		resp := &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{"Retry-After": {"12\r\n34"}},
			Body:       io.NopCloser(strings.NewReader("")),
		}
		if got, want := httpStatusError("https://example.com/", resp).Reason, `HTTP 503, retry after "12 34"`; got != want {
			t.Errorf("reason = %q, want %q", got, want)
		}
	})

	t.Run("error body without an excerpt", func(t *testing.T) {
		for _, tc := range []struct{ path, status string }{
			{"/forbidden-png", "HTTP 403"},
			{"/missing-br", "HTTP 404"},
			{"/missing-deflate", "HTTP 404"},
		} {
			result := callFetch(t, mgr, map[string]any{"url": ts.URL + tc.path, "sessionId": "sess-fetch"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "(reason: "+tc.status+")") {
				t.Errorf("%s: want [-32004] naming %s alone, got %q", tc.path, tc.status, text)
			}
		}
	})

	t.Run("excerpt is escaped", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/bad-request", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !strings.Contains(text, `HTTP 400, response began: "He said \"no\" bye"`) || strings.ContainsAny(text, "\r\n\t") {
			t.Errorf("want the excerpt on one line with the quotes escaped, got %q", text)
		}
		if !strings.Contains(text, "correctly formatted") {
			t.Errorf("want the default suggestion for a status with no hint, got %q", text)
		}
	})

	t.Run("unsupported type", func(t *testing.T) {
		for _, tc := range []struct{ path, contentType string }{
			{"/image.png", "image/png"},
			{"/png-octet", "application/octet-stream"},
			{"/nul-octet", "application/octet-stream"},
		} {
			result := callFetch(t, mgr, map[string]any{"url": ts.URL + tc.path, "sessionId": "sess-fetch"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "unsupported content type "+tc.contentType) {
				t.Errorf("%s: want [-32004] naming %s, got %q", tc.path, tc.contentType, text)
			}
		}
	})

	t.Run("csv", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/data.csv", "sessionId": "sess-fetch"})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		texts := resultTexts(result)
		if texts[0] != "date,value\r\n2024-01-01,1.5\r\n" {
			t.Errorf("content = %q, want the CSV as served", texts[0])
		}
		var src sourceBlock
		if err := json.Unmarshal([]byte(texts[len(texts)-1]), &src); err != nil || src.ContentType != "application/csv" {
			t.Errorf("source block %q: want contentType application/csv (%v)", texts[len(texts)-1], err)
		}
	})

	t.Run("csv in a declared charset", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/csv-shift-jis", "sessionId": "sess-fetch"})
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if got := resultTexts(result)[0]; got != "日付,値\r\n" {
			t.Errorf("content = %q, want the decoded CSV", got)
		}
	})

	t.Run("unsupported content encoding", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/br", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, `unsupported content encoding "br"`) {
			t.Fatalf("want [-32004] naming the encoding br, got %q", text)
		}

		// The value is quoted, escaped, and cut at 40 characters.
		result = callFetch(t, mgr, map[string]any{"url": ts.URL + "/encoding-long", "sessionId": "sess-fetch"})
		text = extractTextContent(result.Content)
		want := `unsupported content encoding "br\") next` + strings.Repeat("x", 30) + `"`
		if !strings.Contains(text, want) {
			t.Errorf("want %s, got %q", want, text)
		}
	})

	t.Run("empty deflate body", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/deflate-empty", "sessionId": "sess-fetch"})
		if result.IsError || resultTexts(result)[0] != emptyBodyNotice {
			t.Errorf("want the empty-body notice, got %q", resultTexts(result))
		}
	})

	t.Run("deflate decoded", func(t *testing.T) {
		for _, path := range []string{"/deflate-zlib", "/deflate-raw"} {
			result := callFetch(t, mgr, map[string]any{"url": ts.URL + path, "sessionId": "sess-fetch"})
			if result.IsError {
				t.Fatalf("%s: unexpected error: %s", path, extractTextContent(result.Content))
			}
			if got := resultTexts(result)[0]; got != "{\n  \"a\": 1\n}" {
				t.Errorf("%s: content = %q, want the decoded, re-indented JSON", path, got)
			}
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

	t.Run("page that altered the built-ins fails before the request", func(t *testing.T) {
		ts, hits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "ok")
		})
		altered := fetchMockManager("", nil)
		sess, _ := altered.GetSession(context.Background(), "sess-fetch")
		sess.Pages["tab-1"] = &fetchMockPage{raw: pageAlteredMarker}
		result := callFetch(t, altered, map[string]any{"url": ts.URL + "/data.txt", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, errPageAltered.Error()) {
			t.Errorf("result = %q, want [-32603] saying the page altered the functions", text)
		}
		if n := hits.Load(); n != 0 {
			t.Errorf("server got %d requests, want none", n)
		}
	})

	t.Run("empty body", func(t *testing.T) {
		result := callFetch(t, mgr, map[string]any{"url": ts.URL + "/empty", "sessionId": "sess-fetch"})
		if got := resultTexts(result)[0]; got != emptyBodyNotice {
			t.Errorf("content = %q, want %q", got, emptyBodyNotice)
		}
	})

	t.Run("invalid pages", func(t *testing.T) {
		for _, pages := range []any{"abc", "0", "5-2", "0-3", "1-", "-1", "1,3", "", float64(2)} {
			t.Run(fmt.Sprint(pages), func(t *testing.T) {
				ts, hits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/pdf")
					fmt.Fprint(w, "%PDF-1.4\n")
				})
				result := callFetch(t, &mockSessionManager{}, map[string]any{"url": ts.URL + "/doc.pdf", "pages": pages})
				text := extractTextContent(result.Content)
				if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "pages") {
					t.Fatalf("result = %q (error %v), want [-32602] naming pages", text, result.IsError)
				}
				if n := hits.Load(); n != 0 {
					t.Errorf("server received %d requests, want none", n)
				}
			})
		}
	})

	t.Run("pages on a non-pdf", func(t *testing.T) {
		ts, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"a":1}`)
		})
		result := callFetch(t, &mockSessionManager{}, map[string]any{"url": ts.URL + "/data.json", "pages": "1"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "pages applies to PDF documents") {
			t.Fatalf("result = %q (error %v), want [-32602] saying pages applies to PDF documents", text, result.IsError)
		}
	})
}

// countingTransport counts the bytes read from the bodies of the responses
// it returns.
type countingTransport struct {
	base http.RoundTripper
	read *atomic.Int64
}

func (t countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = countingBody{ReadCloser: resp.Body, read: t.read}
	return resp, nil
}

type countingBody struct {
	io.ReadCloser
	read *atomic.Int64
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Add(int64(n))
	return n, err
}

// TestFetchConcurrencyLimit checks that fetches over the limit, with a session
// or without, wait for a fetch slot within their timeout, that one principal
// cannot take more than its share, that a slot is freed however a fetch ends,
// and that a limit of 0 is no limit.
func TestFetchConcurrencyLimit(t *testing.T) {
	// /hold answers once a value arrives on release, and reports each
	// request on started.
	started := make(chan struct{}, 20)
	release := make(chan struct{}, 20)
	// /barrier answers once barrierN requests have arrived.
	var barrierMu sync.Mutex
	barrierN := 0
	barrierDone := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/hold", func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "held")
	})
	mux.HandleFunc("/fast", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "fast")
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/barrier", func(w http.ResponseWriter, r *http.Request) {
		barrierMu.Lock()
		barrierN++
		if barrierN == 10 {
			close(barrierDone)
		}
		barrierMu.Unlock()
		select {
		case <-barrierDone:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "together")
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	callCtx := func(ctx context.Context, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]any) *mcp.CallToolResult {
		result, err := handler(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "fetch", Arguments: args},
		})
		if err != nil {
			return mcp.NewToolResultError("handler returned error: " + err.Error())
		}
		return result
	}
	call := func(handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]any) *mcp.CallToolResult {
		return callCtx(context.Background(), handler, args)
	}
	// noneStarted fails when a request reached the fixture that the test did
	// not wait for.
	noneStarted := func(t *testing.T) {
		t.Helper()
		select {
		case <-started:
			t.Fatal("a fetch over the limit reached the server")
		default:
		}
	}
	newHandler := func(limit int) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return FetchHandler(&mockSessionManager{}, DefaultTimeoutConfig(), nil, nil, &FetchOptions{MaxConcurrent: limit}, nil)
	}
	wantSlotTimeout := func(t *testing.T, result *mcp.CallToolResult) {
		t.Helper()
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, fetchSlotOperation) {
			t.Fatalf("result = %q (error %v), want [-32003] naming %q", text, result.IsError, fetchSlotOperation)
		}
	}
	wantOK := func(t *testing.T, result *mcp.CallToolResult, want string) {
		t.Helper()
		if result.IsError {
			t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
		}
		if got := resultTexts(result)[0]; got != want {
			t.Errorf("content = %q, want %q", got, want)
		}
	}

	t.Run("over the limit times out, then a freed slot is used", func(t *testing.T) {
		handler := newHandler(2)
		held := make(chan *mcp.CallToolResult, 2)
		for range 2 {
			go func() { held <- call(handler, map[string]any{"url": ts.URL + "/hold"}) }()
		}
		for range 2 {
			<-started
		}

		wantSlotTimeout(t, call(handler, map[string]any{"url": ts.URL + "/fast", "timeout": float64(500)}))

		t.Run("slot released", func(t *testing.T) {
			waiting := make(chan *mcp.CallToolResult, 1)
			go func() { waiting <- call(handler, map[string]any{"url": ts.URL + "/fast", "timeout": float64(10000)}) }()
			select {
			case r := <-waiting:
				t.Fatalf("third fetch finished while both slots were held: %q", extractTextContent(r.Content))
			case <-time.After(200 * time.Millisecond):
			}
			release <- struct{}{}
			wantOK(t, <-held, "held")
			select {
			case r := <-waiting:
				wantOK(t, r, "fast")
			case <-time.After(5 * time.Second):
				t.Fatal("waiting fetch did not proceed after a slot was released")
			}
		})

		release <- struct{}{}
		wantOK(t, <-held, "held")
	})

	t.Run("released on error", func(t *testing.T) {
		handler := newHandler(1)
		result := call(handler, map[string]any{"url": ts.URL + "/missing"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32004]") {
			t.Fatalf("want [-32004] for the 404, got %q", text)
		}
		result = call(handler, map[string]any{"url": ts.URL + "/hold", "timeout": float64(200)})
		<-started
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32003]") || strings.Contains(text, fetchSlotOperation) {
			t.Fatalf("want [-32003] for the slow fetch itself, got %q", text)
		}
		// Both places were given back, so a call with a short timeout
		// still gets one.
		wantOK(t, call(handler, map[string]any{"url": ts.URL + "/fast", "timeout": float64(1000)}), "fast")
	})

	t.Run("fetches with a session are counted", func(t *testing.T) {
		handler := FetchHandler(fetchMockManager("", nil), DefaultTimeoutConfig(), nil, nil, &FetchOptions{MaxConcurrent: 2}, nil)
		held := make(chan *mcp.CallToolResult, 2)
		for range 2 {
			go func() { held <- call(handler, map[string]any{"url": ts.URL + "/hold", "sessionId": "sess-fetch"}) }()
		}
		for range 2 {
			<-started
		}
		begin := time.Now()
		wantSlotTimeout(t, call(handler, map[string]any{"url": ts.URL + "/hold", "sessionId": "sess-fetch", "timeout": float64(500)}))
		if waited := time.Since(begin); waited < 400*time.Millisecond {
			t.Errorf("third fetch returned after %v, want it to wait for its timeout", waited)
		}
		noneStarted(t)
		release <- struct{}{}
		release <- struct{}{}
		wantOK(t, <-held, "held")
		wantOK(t, <-held, "held")
	})

	t.Run("session closed while waiting", func(t *testing.T) {
		mgr := fetchMockManager("", nil)
		var closed atomic.Bool
		lookup := mgr.getSessionFunc
		mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
			if closed.Load() {
				return nil, false
			}
			return lookup(id)
		}
		handler := FetchHandler(mgr, DefaultTimeoutConfig(), nil, nil, &FetchOptions{MaxConcurrent: 1}, nil)
		held := make(chan *mcp.CallToolResult, 1)
		go func() { held <- call(handler, map[string]any{"url": ts.URL + "/hold"}) }()
		<-started
		waiting := make(chan *mcp.CallToolResult, 1)
		go func() {
			waiting <- call(handler, map[string]any{"url": ts.URL + "/hold", "sessionId": "sess-fetch", "timeout": float64(10000)})
		}()
		time.Sleep(100 * time.Millisecond)
		closed.Store(true)
		release <- struct{}{}
		wantOK(t, <-held, "held")
		select {
		case r := <-waiting:
			if text := extractTextContent(r.Content); !r.IsError || !strings.HasPrefix(text, "[-32001]") {
				t.Fatalf("fetch for a session closed while it waited = %q (error %v), want [-32001] session not found", text, r.IsError)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the waiting fetch did not return")
		}
		noneStarted(t)
	})

	t.Run("one principal cannot take every slot", func(t *testing.T) {
		handler := FetchHandler(&mockSessionManager{}, DefaultTimeoutConfig(), nil, nil, &FetchOptions{MaxConcurrent: 5, MaxConcurrentPerPrincipal: 2}, nil)
		a := auth.WithPrincipal(context.Background(), auth.Principal{Issuer: "https://idp.example", Subject: "alice"})
		b := auth.WithPrincipal(context.Background(), auth.Principal{Issuer: "https://idp.example", Subject: "bob"})
		held := make(chan *mcp.CallToolResult, 3)
		for range 2 {
			go func() { held <- callCtx(a, handler, map[string]any{"url": ts.URL + "/hold"}) }()
		}
		for range 2 {
			<-started
		}
		// alice's third waits on her share.
		go func() {
			held <- callCtx(a, handler, map[string]any{"url": ts.URL + "/hold", "timeout": float64(10000)})
		}()
		select {
		case <-started:
			t.Fatal("alice's third fetch ran while she held her share")
		case <-time.After(200 * time.Millisecond):
		}
		// bob's fetch is not held up by alice's.
		wantOK(t, callCtx(b, handler, map[string]any{"url": ts.URL + "/fast", "timeout": float64(2000)}), "fast")

		// Releasing one of alice's lets her third run.
		release <- struct{}{}
		wantOK(t, <-held, "held")
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("alice's third fetch did not run after one of hers returned")
		}
		release <- struct{}{}
		release <- struct{}{}
		wantOK(t, <-held, "held")
		wantOK(t, <-held, "held")
	})

	t.Run("cancelled while waiting", func(t *testing.T) {
		handler := newHandler(1)
		held := make(chan *mcp.CallToolResult, 1)
		go func() { held <- call(handler, map[string]any{"url": ts.URL + "/hold"}) }()
		<-started
		ctx, cancel := context.WithCancel(context.Background())
		waiting := make(chan *mcp.CallToolResult, 1)
		go func() {
			waiting <- callCtx(ctx, handler, map[string]any{"url": ts.URL + "/fast", "timeout": float64(10000)})
		}()
		time.Sleep(100 * time.Millisecond)
		cancel()
		select {
		case r := <-waiting:
			wantSlotTimeout(t, r)
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled fetch did not return")
		}
		release <- struct{}{}
		wantOK(t, <-held, "held")
		// The cancelled waiter took nothing, so the one slot is free.
		wantOK(t, call(handler, map[string]any{"url": ts.URL + "/fast", "timeout": float64(1000)}), "fast")
	})

	t.Run("no share with auth off", func(t *testing.T) {
		// With auth off there is no principal and no share: one caller may
		// hold every slot of the server-wide limit.
		handler := FetchHandler(&mockSessionManager{}, DefaultTimeoutConfig(), nil, nil, &FetchOptions{MaxConcurrent: 3}, nil)
		held := make(chan *mcp.CallToolResult, 3)
		for range 3 {
			go func() { held <- call(handler, map[string]any{"url": ts.URL + "/hold"}) }()
		}
		for range 3 {
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("a fetch within the server-wide limit did not run")
			}
		}
		wantSlotTimeout(t, call(handler, map[string]any{"url": ts.URL + "/fast", "timeout": float64(300)}))
		for range 3 {
			release <- struct{}{}
		}
		for range 3 {
			wantOK(t, <-held, "held")
		}
	})

	t.Run("unlimited", func(t *testing.T) {
		handler := newHandler(0)
		results := make(chan *mcp.CallToolResult, 10)
		for range 10 {
			go func() {
				results <- call(handler, map[string]any{"url": ts.URL + "/barrier", "timeout": float64(10000)})
			}()
		}
		for range 10 {
			wantOK(t, <-results, "together")
		}
	})
}

// TestFetchSlotWarning checks what a fetch-slot timeout logs: the setting of
// the tier the call waited on and its value, the tool on both lines, and the
// waiting caller's issuer and subject only when it has a principal.
func TestFetchSlotWarning(t *testing.T) {
	alice := auth.Principal{Issuer: "https://idp.example", Subject: "alice"}
	bob := auth.Principal{Issuer: "https://idp.example", Subject: "bob"}
	carol := auth.Principal{Issuer: "https://idp.example", Subject: "carol"}
	for _, tc := range []struct {
		name   string
		holder auth.Principal
		waiter context.Context
		want   string
	}{
		{"share", alice, auth.WithPrincipal(context.Background(), alice),
			"tool=fetch limit=session.maxPerPrincipal value=1 refused=1 ownerIssuer=https://idp.example ownerSubject=alice"},
		{"total", bob, auth.WithPrincipal(context.Background(), carol),
			"tool=fetch limit=session.maxTotal value=1 refused=1 ownerIssuer=https://idp.example ownerSubject=carol"},
		{"no principal", bob, context.Background(),
			"tool=fetch limit=session.maxTotal value=1 refused=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			s := newFetchSlots(&FetchOptions{MaxConcurrent: 1, MaxConcurrentPerPrincipal: 1})
			s.warner.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			s.warner.now = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
			release, tier := s.slots.tryAcquire(tc.holder)
			if tier != tierNone {
				t.Fatalf("holder refused with tier %v", tier)
			}
			defer release()

			ctx, cancel := context.WithTimeout(tc.waiter, 50*time.Millisecond)
			defer cancel()
			if _, err := s.acquire(ctx); err == nil {
				t.Fatal("acquire got a slot, want a timeout")
			}
			var warn, debug string
			for line := range strings.Lines(logs.String()) {
				switch {
				case strings.Contains(line, "level=WARN"):
					warn = line
				case strings.Contains(line, "level=DEBUG"):
					debug = line
				}
			}
			if !strings.HasSuffix(strings.TrimSpace(warn), tc.want) {
				t.Errorf("warning = %q, want it to end with %q", warn, tc.want)
			}
			if !strings.Contains(debug, "tool=fetch") {
				t.Errorf("debug line = %q, want tool=fetch", debug)
			}
		})
	}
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
	// 64 MB of spaces as a zlib-wrapped deflate stream, which the transport
	// does not decode itself.
	var deflateBomb bytes.Buffer
	dw, _ := zlib.NewWriterLevel(&deflateBomb, zlib.BestCompression)
	spaces := bytes.Repeat([]byte(" "), 1<<20)
	for range 64 {
		dw.Write(spaces)
	}
	dw.Close()
	mux.HandleFunc("/deflate-bomb", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "deflate")
		w.Write(deflateBomb.Bytes())
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	mgr := fetchMockManager("", nil)
	for _, tc := range []struct{ name, path string }{
		{"/big", "/big"},
		{"/big-declared", "/big-declared"},
		{"/bomb", "/bomb"},
		{"deflate bomb", "/deflate-bomb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result *mcp.CallToolResult
			growth := peakHeapGrowth(func() {
				result = callFetch(t, mgr, map[string]any{"url": ts.URL + tc.path, "sessionId": "sess-fetch"})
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
		resp, err := doFetch(context.Background(), fetchRequest{url: mustParseURL(t, ts.URL+"/at-limit"), transport: (*URLPolicy)(nil).fetchTransport()})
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
		{"file:///etc/hosts", `scheme "file"`},
		{"example.com/a.pdf", "URL has no scheme"},
		{"http:///path", "no host"},
		{"http://example.com:25/", "port 25"},
		{"http://example.com:6667/", "port 6667"},
		{"https://example.com:10080/", "port 10080"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			_, err := (*URLPolicy)(nil).checkURL(context.Background(), tc.url, useFetch)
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

func TestIsZlibHeader(t *testing.T) {
	for _, tc := range []struct {
		name string
		head []byte
		want bool
	}{
		{"default compression", []byte{0x78, 0x9c}, true},
		{"no compression", []byte{0x78, 0x01}, true},
		{"best compression", []byte{0x78, 0xda}, true},
		{"smallest window", []byte{0x08, 0x1d}, true},
		{"window over 32 KB", []byte{0x88, 0x1c}, false},
		{"check value not a multiple of 31", []byte{0x78, 0x9d}, false},
		{"method other than deflate", []byte{0x77, 0x09}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isZlibHeader(tc.head); got != tc.want {
				t.Errorf("isZlibHeader(% x) = %v, want %v", tc.head, got, tc.want)
			}
		})
	}
}

func TestDeflateReader(t *testing.T) {
	var zlibBody, rawBody bytes.Buffer
	zw := zlib.NewWriter(&zlibBody)
	zw.Write([]byte("hello"))
	zw.Close()
	fw, _ := flate.NewWriter(&rawBody, flate.BestSpeed)
	fw.Write([]byte("hello"))
	fw.Close()

	for _, tc := range []struct {
		name    string
		body    []byte
		want    string
		wantErr bool
	}{
		{"zlib", zlibBody.Bytes(), "hello", false},
		{"raw", rawBody.Bytes(), "hello", false},
		{"empty", nil, "", false},
		{"one byte", []byte{0x78}, "", true},
		{"corrupt", []byte{0x78, 0x9c, 0xff, 0xff, 0xff}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := deflateReader(bytes.NewReader(tc.body))
			var got []byte
			if err == nil {
				got, err = io.ReadAll(r)
				r.Close()
			}
			if (err != nil) != tc.wantErr || (!tc.wantErr && string(got) != tc.want) {
				t.Errorf("read %q, %v; want %q, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestFetchedKind(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mediaType string
		charset   string
		body      string
		want      bodyKind
	}{
		{"json", "application/json", "", "{}", kindJSON},
		{"json suffix", "application/ld+json", "", "{}", kindJSON},
		{"text/csv", "text/csv", "", "a,b", kindText},
		{"text/html", "text/html", "", "<p>", kindText},
		{"application/xml", "application/xml", "", "<a/>", kindText},
		{"xml suffix", "application/atom+xml", "", "<a/>", kindText},
		{"application/csv is text", "application/csv", "", "date,value\n2024-01-01,1.5\r\n", kindText},
		{"ndjson is text", "application/x-ndjson", "", "{\"a\":1}\n{\"a\":2}\n", kindText},
		{"javascript is text", "application/javascript", "", "let a = 1;\f\n", kindText},
		{"yaml is text", "application/x-yaml", "", "a: 1\n\tb: é\n", kindText},
		{"octet-stream ascii", "application/octet-stream", "", "binary", kindText},
		{"octet-stream text", "application/octet-stream", "", "line one\nline two\n", kindText},
		{"octet-stream empty", "application/octet-stream", "", "", kindText},
		{"octet-stream utf-16 byte order mark", "application/octet-stream", "", "\xff\xfeh\x00i\x00", kindText},
		{"octet-stream utf-32 byte order mark", "application/octet-stream", "", "\x00\x00\xfe\xff\x00\x00\x00h", kindText},
		{"octet-stream pdf", "application/octet-stream", "", "%PDF-1.4\n", kindPDF},
		{"no type pdf", "", "", "%PDF-1.4\n", kindPDF},
		{"no type text", "", "", "plain text", kindText},
		{"no type with NUL", "", "", "bin\x00ary", kindUnsupported},
		{"octet-stream png signature", "application/octet-stream", "", "\x89PNG\r\n\x1a\n", kindUnsupported},
		{"octet-stream with NUL", "application/octet-stream", "", "bin\x00ary", kindUnsupported},
		{"octet-stream with escape", "application/octet-stream", "", "a\x1bb", kindUnsupported},
		{"octet-stream with DEL", "application/octet-stream", "", "a\x7fb", kindUnsupported},
		{"octet-stream with C1 control", "application/octet-stream", "", "a\u0085b", kindUnsupported},
		{"octet-stream invalid utf-8", "application/octet-stream", "", "caf\xe9", kindUnsupported},
		{"png", "image/png", "", "\x89PNG\r\n\x1a\n", kindUnsupported},
		{"pdf header with another type is not sniffed", "application/zip", "", "%PDF-1.4\n\x00", kindUnsupported},
		{"control past the sniffed bytes", "application/octet-stream", "", strings.Repeat("a", textSniffBytes) + "\x00", kindText},
		{"character cut at the sniffed bytes", "application/octet-stream", "", strings.Repeat("a", textSniffBytes-1) + "é", kindText},
		{"declared shift_jis", "application/csv", "shift_jis", "\x93\xfa\x96{,1\r\n", kindText},
		{"declared windows-1252", "application/javascript", "windows-1252", "let s = \"caf\xe9\";\n", kindText},
		{"declared charset with NUL", "application/octet-stream", "windows-1252", "bin\x00ary", kindUnsupported},
		{"declared charset with escape", "application/octet-stream", "iso-8859-2", "a\x1bb", kindUnsupported},
		{"declared utf-8 invalid", "application/octet-stream", "utf-8", "caf\xe9", kindUnsupported},
		{"unknown charset invalid utf-8", "application/octet-stream", "no-such-charset", "caf\xe9", kindUnsupported},
		{"shift_jis character cut at the sniffed bytes", "application/octet-stream", "shift_jis", strings.Repeat("a", textSniffBytes-1) + "\x93\xfa", kindText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fetchedKind(tc.mediaType, tc.charset, []byte(tc.body)); got != tc.want {
				t.Errorf("fetchedKind(%q, %q, %q) = %v, want %v", tc.mediaType, tc.charset, tc.body, got, tc.want)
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
				url:       mustParseURL(t, ts.URL+tc.path),
				transport: (*URLPolicy)(nil).fetchTransport(),
				headers:   map[string]string{"accept-encoding": "br"},
				cookies:   bctx,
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

// callFetchWithPolicy calls fetch through a handler built with policy.
func callFetchWithPolicy(t *testing.T, mgr session.BrowserSessionManager, policy *URLPolicy, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := FetchHandler(mgr, DefaultTimeoutConfig(), nil, policy, nil, nil)(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "fetch", Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

// countingServer is an httptest server that counts the requests it gets.
func countingServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts, &hits
}

// serverPort returns the port of an httptest server.
func serverPort(t *testing.T, ts *httptest.Server) int {
	t.Helper()
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// TestFetchPrivateNetworkRefused checks that fetch, with private addresses
// refused, makes no connection to one: asked for directly, reached by a
// redirect, or sent through a proxy.
func TestFetchPrivateNetworkRefused(t *testing.T) {
	mgr := fetchMockManager("TestAgent/1.0", nil)
	noProxy := func(*http.Request) (*url.URL, error) { return nil, nil }

	for _, target := range []string{
		"http://169.254.169.254/",
		"http://10.0.0.1/",
		"http://[::ffff:127.0.0.1]/",
		"http://[64:ff9b::7f00:1]/",
		"http://127.0.0.1:8080/",
		"http://192.0.0.192/",
		"http://168.63.129.16/",
		"http://[2001::1]/",
		"http://240.0.0.1/",
		"http://[ff02::1]/",
	} {
		t.Run(target, func(t *testing.T) {
			policy := NewURLPolicy(false)
			policy.ProxyFunc = noProxy
			start := time.Now()
			result := callFetchWithPolicy(t, mgr, policy, map[string]any{"url": target, "sessionId": "sess-fetch"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, privateNetworkReason) {
				t.Fatalf("want [-32602] with the private network reason, got %q", text)
			}
			// A connection attempt to 10.0.0.1 or 169.254.169.254 would
			// wait for the dial timeout; the refusal comes before it.
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Errorf("refusal took %v; a connection was attempted", elapsed)
			}
		})
	}

	t.Run("redirect to a private address", func(t *testing.T) {
		private, privateHits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "private")
		})
		public, _ := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirect" {
				http.Redirect(w, r, private.URL+"/secret", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "public")
		})
		privatePort := serverPort(t, private)
		policy := NewURLPolicy(false)
		policy.ProxyFunc = noProxy
		policy.PrivateAddr = func(_ netip.Addr, port int) bool { return port == privatePort }

		// The route the test declares public is reachable.
		result := callFetchWithPolicy(t, mgr, policy, map[string]any{"url": public.URL + "/", "sessionId": "sess-fetch"})
		if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, "public") {
			t.Fatalf("fetch of the public route = %q, want its body", text)
		}

		result = callFetchWithPolicy(t, mgr, policy, map[string]any{"url": public.URL + "/redirect", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, privateNetworkReason) {
			t.Fatalf("want [-32602] with the private network reason, got %q", text)
		}
		if n := privateHits.Load(); n != 0 {
			t.Errorf("private route received %d requests, want 0", n)
		}
	})

	t.Run("proxy not allowed", func(t *testing.T) {
		proxy, proxyHits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "proxied %s", r.URL.Host)
		})
		proxyURL, _ := url.Parse(proxy.URL)
		policy := NewURLPolicy(false)
		policy.ProxyFunc = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
		var lookups atomic.Int32
		policy.Lookup = func(context.Context, string) ([]netip.Addr, error) {
			lookups.Add(1)
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}

		// Neither a plain request nor an https CONNECT reaches the proxy,
		// and the host is not looked up.
		for _, target := range []string{"http://public.test/", "https://public.test/"} {
			result := callFetchWithPolicy(t, mgr, policy, map[string]any{"url": target, "sessionId": "sess-fetch"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, upstreamProxyReason) {
				t.Fatalf("fetch of %s through a proxy = %q, want [-32602] naming tools.allowUpstreamProxy", target, text)
			}
		}
		if n := proxyHits.Load(); n != 0 {
			t.Errorf("proxy received %d requests, want 0", n)
		}
		if n := lookups.Load(); n != 0 {
			t.Errorf("policy made %d lookups, want 0", n)
		}
	})

	t.Run("redirect into the proxy", func(t *testing.T) {
		proxy, proxyHits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "proxied %s", r.URL.Host)
		})
		public, publicHits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://proxied.test/next", http.StatusFound)
		})
		proxyURL, _ := url.Parse(proxy.URL)
		policy := NewURLPolicy(false)
		// The loopback server stands for a public site and is reached
		// directly; only proxied.test goes through the proxy.
		policy.PrivateAddr = func(netip.Addr, int) bool { return false }
		policy.ProxyFunc = func(r *http.Request) (*url.URL, error) {
			if r.URL.Hostname() == "proxied.test" {
				return proxyURL, nil
			}
			return nil, nil
		}

		result := callFetchWithPolicy(t, mgr, policy, map[string]any{"url": public.URL + "/", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, upstreamProxyReason) {
			t.Fatalf("fetch redirected into the proxy = %q, want [-32602] naming tools.allowUpstreamProxy", text)
		}
		if n := publicHits.Load(); n != 1 {
			t.Errorf("direct server received %d requests, want 1", n)
		}
		if n := proxyHits.Load(); n != 0 {
			t.Errorf("proxy received %d requests, want 0", n)
		}
	})

	t.Run("through a proxy", func(t *testing.T) {
		proxy, proxyHits := countingServer(t, func(w http.ResponseWriter, r *http.Request) {
			// A forward proxy gets the absolute URL; answer for it.
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "proxied %s", r.URL.Host)
		})
		proxyURL, _ := url.Parse(proxy.URL)
		policy := NewURLPolicy(false)
		policy.AllowUpstreamProxy = true
		policy.ProxyFunc = func(*http.Request) (*url.URL, error) { return proxyURL, nil }
		policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "internal.test":
				return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
			case "public.test":
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			case "broken.test":
				return nil, &net.DNSError{Err: "server misbehaving", Name: host}
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}

		result := callFetchWithPolicy(t, mgr, policy, map[string]any{"url": "http://internal.test/", "sessionId": "sess-fetch"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, privateNetworkReason) {
			t.Fatalf("want [-32602] with the private network reason, got %q", text)
		}
		if n := proxyHits.Load(); n != 0 {
			t.Fatalf("proxy received %d requests for a private host, want 0", n)
		}

		// A public host goes through the proxy, though the proxy itself is
		// on 127.0.0.1: the proxy's own address is not judged.
		result = callFetchWithPolicy(t, mgr, policy, map[string]any{"url": "http://public.test/", "sessionId": "sess-fetch"})
		if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, "proxied public.test") {
			t.Fatalf("fetch of a public host through the proxy = %q, want the proxy's answer", text)
		}
		if n := proxyHits.Load(); n != 1 {
			t.Errorf("proxy received %d requests, want 1", n)
		}

		// A host that cannot be judged is not sent to the proxy.
		result = callFetchWithPolicy(t, mgr, policy, map[string]any{"url": "http://broken.test/", "sessionId": "sess-fetch"})
		text = extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "cannot resolve the host") {
			t.Fatalf("fetch of a host whose lookup fails = %q, want [-32004] naming the lookup", text)
		}
		if n := proxyHits.Load(); n != 1 {
			t.Errorf("proxy received %d requests, want still 1", n)
		}

		// A name the server's resolver does not find is not sent to the
		// proxy either: the proxy's resolver may find it at a private address.
		result = callFetchWithPolicy(t, mgr, policy, map[string]any{"url": "http://unknown.test/", "sessionId": "sess-fetch"})
		text = extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, unresolvedProxyHostReason) {
			t.Fatalf("fetch of an unresolvable name through the proxy = %q, want [-32602] with the unresolved host reason", text)
		}
		if n := proxyHits.Load(); n != 1 {
			t.Errorf("proxy received %d requests, want still 1", n)
		}
	})
}

// TestFetchTransportAllowsProxyWithoutPolicy checks that tools.allowUpstreamProxy
// has no effect while private addresses are allowed or there is no policy:
// fetch uses Go's transport, which honours the environment proxy, rather than
// the policy transport that refuses proxied requests.
func TestFetchTransportAllowsProxyWithoutPolicy(t *testing.T) {
	for name, p := range map[string]*URLPolicy{"nil policy": nil, "private network allowed": NewURLPolicy(true)} {
		t.Run(name, func(t *testing.T) {
			rt := p.fetchTransport()
			tr, ok := rt.(*http.Transport)
			if !ok {
				t.Fatalf("fetchTransport() = %T, want *http.Transport", rt)
			}
			if tr.Proxy == nil {
				t.Error("transport has no Proxy function; the environment proxy would be ignored")
			}
		})
	}
}

func TestPDFPagesParam(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  pdfPageRange
	}{
		{nil, pdfPageRange{}},
		{"57", pdfPageRange{57, 57}},
		{" 57-60 ", pdfPageRange{57, 60}},
		{"57 - 60", pdfPageRange{57, 60}},
		{"3-3", pdfPageRange{3, 3}},
		{"1-999999", pdfPageRange{1, 999999}},
	} {
		args := map[string]any{}
		if tc.value != nil {
			args["pages"] = tc.value
		}
		got, err := pdfPagesParam(args)
		if err != nil || got != tc.want {
			t.Errorf("pdfPagesParam(%q) = %+v, %v; want %+v", tc.value, got, err, tc.want)
		}
	}
	const form = `pages must be one page, such as "57", or one range of pages, such as "57-60"`
	for _, tc := range []struct {
		value any
		// reason is the error's reason.
		reason string
	}{
		{"abc", form},
		{"1.5", form},
		{"99999999999999999999", form},
		{"1-99999999999999999999", form},
		{"0", "pages are counted from 1"},
		{"5-2", "the range 5-2 starts after it ends"},
		{"1-0", "the range 1-0 starts after it ends"},
		// Values that are not strings.
		{true, form},
		{float64(2), form},
		{[]any{"1"}, form},
	} {
		_, err := pdfPagesParam(map[string]any{"pages": tc.value})
		if err == nil {
			t.Errorf("pdfPagesParam(%#v) returned no error", tc.value)
			continue
		}
		text := errorResultText(err)
		if !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "pages") || !strings.Contains(text, tc.reason) {
			t.Errorf("pdfPagesParam(%#v) = %q, want [-32602] naming pages with reason %q", tc.value, text, tc.reason)
		}
	}
}
