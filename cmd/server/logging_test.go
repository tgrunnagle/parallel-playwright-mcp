package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth/authtest"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
)

// logOnce logs one record through newLogHandler at debug, in format, with
// msg and the attributes, and returns the line written.
func logOnce(t *testing.T, format, msg string, attrs ...any) string {
	t.Helper()
	var buf bytes.Buffer
	slog.New(newLogHandler(&buf, format, "debug")).Debug(msg, attrs...)
	line := buf.String()
	if strings.Count(line, "\n") != 1 {
		t.Fatalf("%s handler wrote %q, want one line", format, line)
	}
	return line
}

// TestLogHandlerRedactsURLs checks the log redaction rule on both handlers: a
// URL's userinfo, query, and fragment never reach the line, whether the URL
// is the message, an attribute, an error's text, or a fmt.Stringer, and a URL
// without them is unchanged.
func TestLogHandlerRedactsURLs(t *testing.T) {
	const secretURL = "http://u:p@h:8080/a/b?token=SECRET#f"
	const want = "http://h:8080/a/b?[redacted]"
	stringer, err := url.Parse(secretURL)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		msg   string
		attrs []any
		want  string
	}{
		{name: "attribute", msg: "navigating", attrs: []any{"url", secretURL}, want: want},
		{name: "error text", msg: "navigation failed", attrs: []any{"error", fmt.Errorf(`Get "%s": dial tcp: refused`, secretURL)}, want: `Get \"` + want + `\": dial tcp: refused`},
		{name: "playwright error", msg: "navigation failed", attrs: []any{"error", errors.New("playwright: net::ERR_CONNECTION_REFUSED at " + secretURL + "\nCall log:")}, want: "net::ERR_CONNECTION_REFUSED at " + want},
		{name: "message", msg: "loading " + secretURL, want: "loading " + want},
		{name: "stringer", msg: "parsed", attrs: []any{"url", stringer}, want: want},
		{name: "grouped attribute", msg: "grouped", attrs: []any{slog.Group("req", "url", secretURL)}, want: want},
	}
	for _, format := range []string{"json", "text"} {
		for _, tt := range tests {
			t.Run(format+"/"+tt.name, func(t *testing.T) {
				line := logOnce(t, format, tt.msg, tt.attrs...)
				for _, leaked := range []string{"SECRET", "token", "u:p", "#f"} {
					if strings.Contains(line, leaked) {
						t.Errorf("line carries %q: %s", leaked, line)
					}
				}
				if !strings.Contains(line, tt.want) {
					t.Errorf("line = %s, want it to contain %s", line, tt.want)
				}
			})
		}
		t.Run(format+"/plain URL unchanged", func(t *testing.T) {
			if line := logOnce(t, format, "plain", "url", "https://h/a"); !strings.Contains(line, "https://h/a") || strings.Contains(line, "redacted") {
				t.Errorf("line = %s, want https://h/a unchanged", line)
			}
		})
	}
}

// TestRedactLogValue checks the rule's edge cases on single values.
func TestRedactLogValue(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"no URL", "session created", "session created"},
		{"https with path", "https://h/a", "https://h/a"},
		{"query and fragment", "https://h/p?x=1#y", "https://h/p?[redacted]"},
		{"empty query", "https://h/p?", "https://h/p?[redacted]"},
		{"userinfo only", "ftp://user:pw@h/f", "ftp://h/f"},
		// Cases whose names end "over-redacted" pin text after a query, or
		// after an unparseable URL, redacted with it: the rule errs that way,
		// so a change that redacts less fails them on purpose.
		{"two URLs, text between them over-redacted", "from http://a/?k=1 to http://b/c?k=2", "from http://a/?[redacted] http://b/c?[redacted]"},
		{"quoted", `navigating to "http://h/p?t=1", waiting`, `navigating to "http://h/p?[redacted]", waiting`},
		{"angle brackets", "<http://h/p?t=1>", "<http://h/p?[redacted]>"},
		{"backslash", `{\"u\":\"http://h/p?t=1\"}`, `{\"u\":\"http://h/p?[redacted]\"}`},
		{"unparseable, text after it over-redacted", "see http://h/%zz?t=1 tail", "see http://[redacted]"},
		{"unparseable path, no query", "see http://h/%zz tail", "see http://[redacted] tail"},
		{"value is a URL with a space in its query", "https://h/p?q=a b&token=SECRET", "https://h/p?[redacted]"},
		{"value is a URL, then a line", "https://h/p?q=a b\nnext line", "https://h/p?[redacted]"},
		{"value is a URL with a line break in its query", "http://h/p?a=1\n&token=SECRET", "http://h/p?[redacted]"},
		{"value is a URL with a line break before its query", "http://h/p\r\n?token=SECRET", "http://h/p?[redacted]"},
		{"line break in a query inside text", "navigation to http://h/p?a=1\n&token=SECRET", "navigation to http://h/p?[redacted]"},
		{"line break before a query inside text", "navigation to http://h/p\n?token=SECRET", "navigation to http://h/p?[redacted]"},
		{"space in a path before a query", "navigation to http://nx.invalid/a b?token=SECRET", "navigation to http://nx.invalid/a%20b?[redacted]"},
		{"space in a quoted path before a query", `navigating to "http://h/a b?token=SECRET", waiting until "load"`, `navigating to "http://h/a%20b?[redacted]", waiting until "load"`},
		{"space in the last value inside text", "navigation to http://nx.invalid/s?q=my secret phrase", "navigation to http://nx.invalid/s?[redacted]"},
		{"space in the last value of a quoted query", `Get "http://h/s?q=a secret phrase": EOF`, `Get "http://h/s?[redacted]": EOF`},
		{"quoted URL inside a query", `at http://h/?u="http://x/"&k=SECRET`, "at http://h/?[redacted]"},
		{"Go-quoted URL inside a query", `at http://h/?u=\"http://x/\"&k=SECRET`, "at http://h/?[redacted]"},
		{"bracketed URL inside a query", "at http://h/?u=<http://x/>&k=SECRET", "at http://h/?[redacted]"},
		{"query, then a quoted URL", `see http://a/?k=1 then "http://b/?k=2"`, `see http://a/?[redacted] "http://b/?[redacted]"`},
		{"later URL inside the stretch, text after its query over-redacted", `at "http://a/p" x(http://b/?t=SECRET) end`, `at "http://a/p" x(http://b/?[redacted]`},
		{"space in a query inside text", "Frame.Goto https://h/p?q=a b&token=SECRET playwright: net::ERR_FAILED", "Frame.Goto https://h/p?[redacted]"},
		{"several spaces in a query inside text", "Frame.Goto https://h/p?q=a b c&token=SECRET playwright: net::ERR_FAILED", "Frame.Goto https://h/p?[redacted]"},
		{"double space in a query", "see https://h/p?q=a  b&token=SECRET", "see https://h/p?[redacted]"},
		{"no-break space in a query", "see https://h/p?q=a b&token=SECRET", "see https://h/p?[redacted]"},
		{"quoted call log", `navigating to "https://h/p?q=hello world foo&token=SECRET", waiting until "load"`, `navigating to "https://h/p?[redacted]", waiting until "load"`},
		{"query, then text, then another URL", "Frame.Goto http://h/fail?token=SECRET playwright: net::ERR_EMPTY_RESPONSE at http://h/fail?token=SECRET\nCall log:", "Frame.Goto http://h/fail?[redacted] http://h/fail?[redacted]"},
		{"space after a query inside text, text after it over-redacted", "at https://h/p?x=1 now", "at https://h/p?[redacted]"},
		{"quote in a query inside text", `at http://h/p?f={"a":1}&k=SECRET`, "at http://h/p?[redacted]"},
		{"escaped quote in a quoted query", `Get "http://h/p?f={\"a\":1}&k=SECRET": x`, `Get "http://h/p?[redacted]": x`},
		{"single quotes in a query", "at http://h/p?q='x'&k=SECRET", "at http://h/p?[redacted]"},
		{"angle brackets in a query", "at http://h/p?q=<b>&k=SECRET", "at http://h/p?[redacted]"},
		{"backtick and backslash in a query", "at http://h/p?q=`a\\b`&k=SECRET now", "at http://h/p?[redacted]"},
		{"URL inside a query", "at http://h/p?next=http://x/y a&k=SECRET", "at http://h/p?[redacted]"},
		{"quoted URL with no query, then a query", `see "http://a/p", then http://b/?k=SECRET`, `see "http://a/p", then http://b/?[redacted]`},
		{"space in a path inside text", "at https://h/a b=c", "at https://h/a b=c"},
		{"digit before scheme", "200http://h/?t=1", "200http://h/?[redacted]"},
		{"no letter in scheme", "12://h/?t=1", "12://[redacted]"},
		{"upper-case scheme", "HTTP://h/p?t=1", "HTTP://h/p?[redacted]"},
		{"quote in the last value of a Go-quoted query", `Get "http://h/?f={\"a\":\"SECRET\"}": EOF`, `Get "http://h/?[redacted]": EOF`},
		{"quote in the last value of a quoted query", `navigating to "http://h/?f={"a":"SECRET"}", waiting until "load"`, `navigating to "http://h/?[redacted]", waiting until "load"`},
		{"raw quote with no closing quote after it, over-redacted to the last quote", `{"u":"http://h/?f=1","v":2}`, `{"u":"http://h/?[redacted]":2}`},
		{"unclosed quoted URL with a query", `Get "http://h/s?q=a b`, `Get "http://h/s?[redacted]`},
		{"URL after a space inside a query", "navigation to https://h/s?q=see http://x/ now&token=SECRET", "navigation to https://h/s?[redacted]"},
		{"URL after a space inside a quoted query", `navigating to "https://h/s?q=see http://x/ now&token=SECRET", waiting until "load"`, `navigating to "https://h/s?[redacted]", waiting until "load"`},
		{"space before a bare query in a quoted URL", `navigating to "http://h/a b?SECRET"`, `navigating to "http://h/a%20b?[redacted]"`},
		{"space before a fragment in a quoted URL", `navigating to "http://h/a b#access_token=SECRET"`, `navigating to "http://h/a%20b"`},
		{"space in quoted userinfo", `parse "http://user:pa ss@h/p": net/url: invalid userinfo`, `parse "http://[redacted]": net/url: invalid userinfo`},
		{"path, line break, then a data URL with a query", "at http://h/a\n - navigating to \"data:text/html,<p>SECRET</p><a href=?x=1>\"", "at http://h/a\n - navigating to \"data:[redacted]"},
		{"value is a URL with a tab before its query", "http://h/p\t?k=1", "http://h/p?[redacted]"},
		{"bare host inside text", "see https://h", "see https://h"},
		{"value is a data URL", "data:text/html,<p>SECRET here</p>", "data:[redacted]"},
		{"value is an upper-case data URL", "DATA:text/plain,SECRET", "data:[redacted]"},
		{"data URL inside text", "navigating to \"data:text/html,<p class='a'>SECRET</p>\", waiting\nnext line", "navigating to \"data:[redacted]\nnext line"},
		{"data followed by a space", "invalid data: unexpected EOF", "invalid data: unexpected EOF"},
		{"metadata is not a data URL", "metadata:x", "metadata:x"},
		// nextWordURL's data-URL guards, reached inside a query's stretch:
		// none of these words starts a data URL, so the query runs on.
		{"data followed by a space inside a query", "see http://h/?q=see data: now&token=SECRET", "see http://h/?[redacted]"},
		{"metadata inside a query", "see http://h/?k=1 metadata:x&token=SECRET", "see http://h/?[redacted]"},
		{"data at the end of a query", "see http://h/?k=1 data:", "see http://h/?[redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := redactLogValue(tt.in); got != tt.want {
				t.Errorf("redactLogValue(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestRedactLogValueCut checks that a value over maxLogValueBytes is cut at a
// rune boundary and marked, before and after the URL rewrite.
func TestRedactLogValueCut(t *testing.T) {
	long := strings.Repeat("é", maxLogValueBytes) // two bytes each
	got := redactLogValue(long)
	if !strings.HasSuffix(got, logCutMarker) || len(got) > maxLogValueBytes+len(logCutMarker) || !utf8.ValidString(got) {
		t.Errorf("cut value: %d bytes, valid UTF-8 %v, suffix %q", len(got), utf8.ValidString(got), got[len(got)-10:])
	}
	if got := redactLogValue(strings.Repeat("a", maxLogValueBytes)); got != strings.Repeat("a", maxLogValueBytes) {
		t.Errorf("a value of exactly %d bytes was changed", maxLogValueBytes)
	}

	// A value cut inside a URL keeps its marker after the rewrite.
	inURL := redactLogValue("at https://h/?q=" + strings.Repeat("x", maxLogValueBytes))
	if want := "at https://h/?[redacted]" + logCutMarker; inURL != want {
		t.Errorf("value cut inside a URL = %q, want %q", inURL, want)
	}
	inPath := redactLogValue("at https://h/" + strings.Repeat("x", maxLogValueBytes))
	if !strings.HasSuffix(inPath, "x"+logCutMarker) || len(inPath) > maxLogValueBytes+len(logCutMarker) {
		t.Errorf("value cut inside a path ends %q, want the path cut and marked", inPath[len(inPath)-20:])
	}
	if got := redactLogValue("data:" + strings.Repeat("x", maxLogValueBytes)); got != "data:[redacted]"+logCutMarker {
		t.Errorf("cut data URL = %q, want data:[redacted]%s", got, logCutMarker)
	}

	// A URL that crosses the cut is redacted as one that may go on: a cut
	// inside its userinfo, which would parse as a host and port, redacts its
	// authority, and a cut between two words of a query redacts both.
	for _, tt := range []struct{ name, url, cutAfter, want string }{
		{"userinfo", " https://user:12345@h/p?t=1", "12345", " https://[redacted]"},
		{"spaced query", " https://h/p?q=hello world&token=SECRET", " wor", " https://h/p?[redacted]"},
	} {
		keep := strings.Index(tt.url, tt.cutAfter) + len(tt.cutAfter)
		pad := strings.Repeat("x", maxLogValueBytes-keep)
		if got, want := redactLogValue(pad+tt.url), pad+tt.want+logCutMarker; got != want {
			t.Errorf("cut inside the %s: value ends %q, want %q", tt.name, got[len(pad):], want[len(pad):])
		}
	}

	// Every "a://h?" grows by the rewrite; the result is still bounded.
	grown := redactLogValue(strings.Repeat("a://h? ", maxLogValueBytes/7))
	if len(grown) > maxLogValueBytes+len(logCutMarker) {
		t.Errorf("rewritten value is %d bytes, want at most %d", len(grown), maxLogValueBytes+len(logCutMarker))
	}
}

// spacedQuery is a value whose query holds thousands of spaces before its one
// '=', the worst case for finding where the query ends.
var spacedQuery = "x https://h/?" + strings.Repeat("a ", 4000) + "z=1"

// TestRedactLogValueLinear checks that redacting a query with many spaces
// scans it once: the whole query is redacted, and the rewrite allocates a few
// times rather than once per space.
func TestRedactLogValueLinear(t *testing.T) {
	if got, want := redactLogValue(spacedQuery), "x https://h/?[redacted]"; got != want {
		t.Fatalf("redactLogValue = %.60q, want %q", got, want)
	}
	if allocs := testing.AllocsPerRun(10, func() { redactLogValue(spacedQuery) }); allocs > 20 {
		t.Errorf("redactLogValue allocated %v times, want at most 20", allocs)
	}

	// The scan reads each byte a bounded number of times, however many URLs
	// share a line, and whether a later URL starts a new stretch or falls
	// inside the earlier one (after "(", which does not begin a word). Each
	// stretch is walked, checked for '=' and '&', and searched for its last
	// one, so a byte may be read a few times, but never once per URL.
	for _, tt := range []struct{ name, in string }{
		{"spaced query", spacedQuery},
		{"many URLs that begin words", manyURLs},
		{"many URLs inside one stretch", "x " + strings.Repeat(`"a://h/p" (a://h/?k=1) `, 300)},
		{"many paths that meet a space", "x " + strings.Repeat("(a://h/p q", 800)},
		{"many quoted paths that meet a space", "x " + strings.Repeat(`"a://h/p q `, 800)},
		{"many unclosed quoted queries", "x " + strings.Repeat(`"a://h/?p q=1 `, 800)},
		{"many URLs inside queries", "x " + strings.Repeat("a://h/p &k=1 ", 800)},
	} {
		q := newQueryScan()
		q.redact(tt.in, false)
		if q.scanned > 5*len(tt.in) {
			t.Errorf("%s: the scan read %d bytes of a %d-byte value, want at most five times its length", tt.name, q.scanned, len(tt.in))
		}
	}
}

// manyURLs is a value of short URLs with queries, each beginning a word.
var manyURLs = "x " + strings.Repeat("a://h? ", 1100)

// BenchmarkRedactLogValueSpacedQuery measures the worst case for finding where
// a query ends.
func BenchmarkRedactLogValueSpacedQuery(b *testing.B) {
	for b.Loop() {
		redactLogValue(spacedQuery)
	}
}

// BenchmarkRedactLogValueManyURLs measures a value of many short URLs with
// queries on one line.
func BenchmarkRedactLogValueManyURLs(b *testing.B) {
	for b.Loop() {
		redactLogValue(manyURLs)
	}
}

// TestLogHandlerLevel checks that newLogHandler honors the configured level
// and that an unknown level is info.
func TestLogHandlerLevel(t *testing.T) {
	for _, tt := range []struct {
		level       string
		debug, info bool
	}{
		{"debug", true, true},
		{"info", false, true},
		{"warn", false, false},
		{"bogus", false, true},
	} {
		h := newLogHandler(&bytes.Buffer{}, "json", tt.level)
		if got := h.Enabled(t.Context(), slog.LevelDebug); got != tt.debug {
			t.Errorf("level %q: debug enabled = %v, want %v", tt.level, got, tt.debug)
		}
		if got := h.Enabled(t.Context(), slog.LevelInfo); got != tt.info {
			t.Errorf("level %q: info enabled = %v, want %v", tt.level, got, tt.info)
		}
	}
}

// TestLogHandlerFormat checks that "text" selects the text handler and any
// other format JSON.
func TestLogHandlerFormat(t *testing.T) {
	line := logOnce(t, "json", "hello")
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil || rec["msg"] != "hello" {
		t.Errorf("json handler wrote %q (decode error %v)", line, err)
	}
	if line := logOnce(t, "text", "hello"); !strings.Contains(line, "msg=hello") {
		t.Errorf("text handler wrote %q", line)
	}
}

// TestRejectedTokenLogLineBounded sends a bearer token whose iss is 1 MB and
// holds a newline through the server's handler with auth on and debug logging,
// and checks that the rejection logs one line, on one line, under 9 KiB.
func TestRejectedTokenLogLineBounded(t *testing.T) {
	var buf lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(newLogHandler(&buf, "json", "debug")))
	t.Cleanup(func() { slog.SetDefault(prev) })

	iss := authtest.NewIssuer(t)
	cfg := authConfig(handlerTestResource, iss)
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

	claims := iss.Claims("alice", handlerTestResource)
	claims["iss"] = "https://evil.example/\n" + strings.Repeat("i", 1<<20)
	before := buf.String()
	rec := serve(handler, modernToolCall("session_create", iss.Sign(t, claims)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}

	written := strings.TrimPrefix(buf.String(), before)
	if n := strings.Count(written, "\n"); n != 1 {
		t.Fatalf("the rejection wrote %d lines, want 1: %.300s", n, written)
	}
	if len(written) >= 9<<10 {
		t.Errorf("log line is %d bytes, want under 9 KiB", len(written))
	}
	var line struct {
		Level, Msg, Reason, Iss string
	}
	if err := json.Unmarshal([]byte(written), &line); err != nil {
		t.Fatalf("decoding %.300s: %v", written, err)
	}
	if line.Level != "DEBUG" || line.Msg != "auth: rejected bearer token" || line.Reason != "issuer not configured" {
		t.Errorf("line = %+v, want the debug rejection for an unconfigured issuer", line)
	}
	// The issuer is a URL, so the redaction drops its line break, as the
	// browser would.
	if !strings.HasPrefix(line.Iss, "https://evil.example/iii") || !strings.HasSuffix(line.Iss, logCutMarker) {
		t.Errorf("iss = %.60q...%q, want the claimed issuer cut with %q", line.Iss, line.Iss[max(0, len(line.Iss)-20):], logCutMarker)
	}
}

// lockedBuffer is a bytes.Buffer safe for the concurrent writes of a slog
// handler shared by request goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
