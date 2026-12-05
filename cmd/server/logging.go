package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxLogValueBytes is the longest string a log record carries for the message
// or one attribute value. A longer one is cut to this many bytes, at a rune
// boundary, and ends with logCutMarker.
const maxLogValueBytes = 8192

// logCutMarker ends a log value cut to maxLogValueBytes.
const logCutMarker = "…[cut]"

// newLogHandler returns the server's log handler: JSON, or text when format is
// "text", written to w at level ("debug", "info", "warn", or "error"; any
// other value is info). Every record passes through the log redaction rule
// (redactLogValue) before it is written: the message and every string, error,
// and fmt.Stringer attribute value, at every level. The rule sits in the
// handler, so it covers every call site, mcp-go's lines included, and debug
// shows no more of a URL or a value than info does.
func newLogHandler(w io.Writer, format, level string) slog.Handler {
	opts := &slog.HandlerOptions{Level: logLevel(level), ReplaceAttr: redactLogAttr}
	if format == "text" {
		return slog.NewTextHandler(w, opts)
	}
	return slog.NewJSONHandler(w, opts)
}

// logLevel maps a logging.level value to its slog level; an unknown value is
// info.
func logLevel(level string) slog.Level {
	switch level {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// redactLogAttr is the handler's ReplaceAttr: it applies redactLogValue to the
// message and to every string, error, and fmt.Stringer value. Other kinds pass
// unchanged.
func redactLogAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, redactLogValue(a.Value.String()))
	case slog.KindAny:
		switch v := a.Value.Any().(type) {
		case error:
			return slog.String(a.Key, redactLogValue(safeText(v.Error)))
		case fmt.Stringer:
			return slog.String(a.Key, redactLogValue(safeText(v.String)))
		}
	}
	return a
}

// safeText calls text, reporting a panic, as from a nil pointer receiver, in
// its place.
func safeText(text func() string) (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = fmt.Sprintf("!PANIC: %v", r)
		}
	}()
	return text()
}

// redactLogValue applies the log redaction rule to s:
//   - A value longer than maxLogValueBytes is first cut at a rune boundary and
//     ends with logCutMarker.
//   - A value that starts with "data:" is replaced whole by "data:[redacted]".
//   - Each "scheme://" run, up to white space, a quote, '<', '>', or '\', is
//     rewritten to its scheme, host, port, and path: userinfo and fragment are
//     dropped and a query becomes "?[redacted]". A run that does not parse
//     becomes "scheme://[redacted]". A query may hold a literal space, so a
//     value that starts with a run, as a url attribute does, is one run to
//     the end of its line, and within a value a space in a query stays in
//     it while a later word on the line, before a quote, '<', '>', '\', or
//     another URL, holds '='.
//   - Each "data:" run within the value becomes "data:[redacted]". A data URL
//     may hold white space, quotes, and markup, so the run extends to the end
//     of its line.
//
// The result is never longer than maxLogValueBytes plus the marker.
func redactLogValue(s string) string {
	s = cutLogValue(s)
	if hasPrefixFold(s, "data:") {
		return "data:[redacted]"
	}
	if !strings.Contains(s, "://") && !containsFold(s, "data:") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if start, end, ok := urlRunAt(s, i); ok {
			b.WriteString(s[i:start])
			b.WriteString(redactURLRun(s[start:end]))
			i = end
			continue
		}
		if end, ok := dataRunAt(s, i); ok {
			b.WriteString("data:[redacted]")
			i = end
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return cutLogValue(b.String())
}

// cutLogValue cuts s to maxLogValueBytes at a rune boundary and appends
// logCutMarker; a shorter s is returned unchanged.
func cutLogValue(s string) string {
	if len(s) <= maxLogValueBytes {
		return s
	}
	cut := maxLogValueBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + logCutMarker
}

// isSchemeByte reports whether c may appear in a URL scheme (RFC 3986 § 3.1).
func isSchemeByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'
}

func isLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// urlRunAt reports whether a "scheme://" run is found at s[i]: s[i] begins a
// word of scheme characters (none before it) that is followed by "://". The
// scheme starts at the word's first letter, since a scheme cannot start with
// a digit or a sign; a word with no letter is taken whole and fails to parse.
// It returns the run's bounds: from the scheme to the first white space,
// quote, '<', '>', or '\', with two exceptions for a query's literal spaces:
// a run at the start of the value extends to the end of its line, and within
// a query a space does not end the run while a later word on the line holds
// '=' (queryContinues). The bytes from i to start are not part of the run.
func urlRunAt(s string, i int) (start, end int, ok bool) {
	if !isSchemeByte(s[i]) || (i > 0 && isSchemeByte(s[i-1])) {
		return 0, 0, false
	}
	j := i
	for j < len(s) && isSchemeByte(s[j]) {
		j++
	}
	if !strings.HasPrefix(s[j:], "://") {
		return 0, 0, false
	}
	start = i
	for start < j && !isLetter(s[start]) {
		start++
	}
	if start == j {
		start = i
	}
	end = j + len("://")
	if start == 0 {
		// The value is a URL, as a url attribute is: a query may hold a
		// literal space, so the run is the whole line.
		if n := strings.IndexAny(s[end:], "\r\n"); n >= 0 {
			return start, end + n, true
		}
		return start, len(s), true
	}
	inQuery := false
	for end < len(s) {
		r, size := utf8.DecodeRuneInString(s[end:])
		if r == '?' {
			inQuery = true
		}
		// Within a query, a space is still the query ("?q=a b c&token=x")
		// while a later word on the line holds '=', up to a quote, '<',
		// '>', '\', or the next URL. Over-redacting the words between is the
		// safe direction.
		if inQuery && isSoftSpace(r) && queryContinues(s[end+size:]) {
			end += size
			continue
		}
		if isRunEnd(r) {
			break
		}
		end += size
	}
	return start, end, true
}

// isRunEnd reports whether r ends a "scheme://" run within a value: white
// space, a quote, '<', '>', or '\'.
func isRunEnd(r rune) bool {
	return unicode.IsSpace(r) || isHardRunEnd(r)
}

// isHardRunEnd reports whether r ends a run even within a query: a line
// break, a quote, '<', '>', or '\'.
func isHardRunEnd(r rune) bool {
	return r == '\r' || r == '\n' || strings.ContainsRune("\"'`<>\\", r)
}

// isSoftSpace reports whether r is white space other than a line break.
func isSoftSpace(r rune) bool {
	return unicode.IsSpace(r) && r != '\r' && r != '\n'
}

// queryContinues reports whether the text s, which follows a space inside a
// query, still belongs to the query: some word before the next hard run end
// (isHardRunEnd) holds '=', and no word before it starts another URL.
func queryContinues(s string) bool {
	for _, word := range strings.FieldsFunc(s[:hardRunEnd(s)], isSoftSpace) {
		if strings.Contains(word, "://") {
			return false
		}
		if strings.Contains(word, "=") {
			return true
		}
	}
	return false
}

// hardRunEnd returns the index of the first hard run end in s, or len(s).
func hardRunEnd(s string) int {
	if n := strings.IndexFunc(s, isHardRunEnd); n >= 0 {
		return n
	}
	return len(s)
}

// redactURLRun rewrites one "scheme://" run to its scheme, host, port, and
// path, with "?[redacted]" for a query, or to "scheme://[redacted]" when it
// does not parse.
func redactURLRun(run string) string {
	scheme, _, _ := strings.Cut(run, "://")
	u, err := url.Parse(run)
	if err != nil || !strings.EqualFold(u.Scheme, scheme) || u.Opaque != "" {
		return scheme + "://[redacted]"
	}
	out := scheme + "://" + u.Host + u.EscapedPath()
	if u.RawQuery != "" || u.ForceQuery {
		out += "?[redacted]"
	}
	return out
}

// dataRunAt reports whether a "data:" run starts at s[i]: "data:", in any
// letter case, not preceded by a scheme character and followed by something
// other than white space. It returns the end of the run's line.
func dataRunAt(s string, i int) (end int, ok bool) {
	if !hasPrefixFold(s[i:], "data:") || (i > 0 && isSchemeByte(s[i-1])) {
		return 0, false
	}
	rest := s[i+len("data:"):]
	if rest == "" {
		return 0, false
	}
	if r, _ := utf8.DecodeRuneInString(rest); unicode.IsSpace(r) {
		return 0, false
	}
	if n := strings.IndexAny(rest, "\r\n"); n >= 0 {
		return i + len("data:") + n, true
	}
	return len(s), true
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func containsFold(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), substr)
}
