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
//   - A value longer than maxLogValueBytes is cut at a rune boundary before
//     the rewrite, cut again if the rewrite left it longer, and ends with
//     logCutMarker.
//   - A value that starts with "data:" is replaced whole by "data:[redacted]".
//   - Each "scheme://" run is rewritten to its scheme, host, port, and path:
//     userinfo and fragment are dropped and a query becomes "?[redacted]". A
//     run that does not parse, or that the cut ended inside its authority,
//     becomes "scheme://[redacted]". Tabs and line breaks in a run are
//     dropped before it is parsed, as the browser drops them from a URL.
//   - Each "data:" run within the value becomes "data:[redacted]". A data URL
//     may hold white space, quotes, and markup, so the run extends to the end
//     of its line.
//
// Where a "scheme://" run ends errs toward over-redacting, since a URL as a
// caller gave it may hold white space, quotes, '<', '>', '\', and line breaks
// (see queryScan.urlRunAt). A value that starts with a URL, as a url
// attribute does, is one run. Within a value, a run ends at white space, a
// quote, '<', '>', or '\', except that its path runs on to a query ahead,
// a URL opened by a quote or '<' runs to its closing quote, and a query
// runs to the next URL that begins a word (see queryScan.stretch), or, in a
// quoted URL, to its closing quote (see quoting.closesAt).
//
// The result is never longer than maxLogValueBytes plus the marker.
func redactLogValue(s string) string {
	s, cut := truncateLogValue(s)
	s = redactURLs(s, cut)
	if t, grown := truncateLogValue(s); cut || grown {
		return t + logCutMarker
	}
	return s
}

// redactURLs rewrites the URLs in s by the log redaction rule
// (redactLogValue), without cutting it. cut reports that s was cut, so a run
// that reaches its end may have lost its tail.
func redactURLs(s string, cut bool) string {
	if hasPrefixFold(s, "data:") {
		return "data:[redacted]"
	}
	if !strings.Contains(s, "://") && !containsFold(s, "data:") {
		return s
	}
	q := newQueryScan()
	return q.redact(s, cut)
}

// redact rewrites the URLs in s, as redactURLs does, with q's scan.
func (q *queryScan) redact(s string, cut bool) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if start, end, ok := q.urlRunAt(s, i); ok {
			b.WriteString(s[i:start])
			b.WriteString(redactURLRun(s[start:end], cut && end == len(s)))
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
	return b.String()
}

// truncateLogValue cuts s to maxLogValueBytes at a rune boundary and reports
// whether it cut; a shorter s is returned unchanged.
func truncateLogValue(s string) (string, bool) {
	if len(s) <= maxLogValueBytes {
		return s, false
	}
	cut := maxLogValueBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// isSchemeByte reports whether c may appear in a URL scheme (RFC 3986 § 3.1).
func isSchemeByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'
}

// isLetter reports whether c is an ASCII letter.
func isLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// queryScan finds where the "scheme://" runs within a value end. It keeps
// what it has found ahead of the scan's position, and the scan only moves
// forward, so each byte is looked at a bounded number of times and
// redaction stays linear in the value's length.
type queryScan struct {
	// clip is the end of the current stretch: the start of the next URL or
	// data URL that ends a query before it (see stretch), or the end of the
	// value. An unquoted query never runs past it.
	clip int
	// last is the index of the last '=' or '&' in the current stretch, or
	// -1.
	last int
	// nextQuery and nextScheme cache the index of the next '?' and the next
	// "://" at or after the position last asked about, or the length of
	// the value when there is none; -1 before the first ask. Read them
	// through nextQueryAt and nextSchemeAt.
	nextQuery, nextScheme int
	// scanned counts the bytes the searches above have read, for tests.
	scanned int
}

// newQueryScan returns a queryScan for a new value.
func newQueryScan() queryScan {
	return queryScan{nextQuery: -1, nextScheme: -1}
}

// stretch makes the current stretch the one that holds s[at], computing it
// when at is past the last one. A stretch ends where a URL or a data URL
// begins a word (clipsAt). A data URL always ends it. A "scheme://" URL
// ends it when its first word holds a '?', or when no '=' or '&' lies
// between it and the next URL that begins a word; otherwise the '=' and
// '&' after it belong to the query it sits in ("?q=see http://x/
// now&token=x"), and the stretch runs on.
func (q *queryScan) stretch(s string, at int) {
	if at < q.clip {
		return
	}
	q.clip = len(s)
	held := -1
	for from := at; ; {
		w, past, data := nextWordURL(s, from, at)
		q.scanned += past - from
		if held >= 0 && !strings.ContainsAny(s[held:w], "=&") {
			q.clip = held
			break
		}
		if w == len(s) {
			break
		}
		if data || q.firstWordHasQuery(s, past) {
			q.clip = w
			break
		}
		held, from = w, past
	}
	q.last = -1
	if n := strings.LastIndexAny(s[at:q.clip], "=&"); n >= 0 {
		q.last = at + n
	}
	q.scanned += q.clip - at
}

// nextWordURL returns where the next URL or data URL that begins a word
// (clipsAt) starts at or after s[from], with its scheme not reaching
// before s[floor], the index past its "://" or "data:", and whether it is
// a data URL. When there is none, all three are len(s), len(s), false.
func nextWordURL(s string, from, floor int) (w, past int, data bool) {
	for {
		n := strings.IndexByte(s[from:], ':')
		if n < 0 {
			return len(s), len(s), false
		}
		n += from
		from = n + 1
		if strings.HasPrefix(s[n:], "://") {
			w := n
			for w > floor && isSchemeByte(s[w-1]) {
				w--
			}
			if w < n && clipsAt(s, w) {
				return w, n + len("://"), false
			}
			continue
		}
		// clipsAt needs white space, a quote, '<', '>', or '\' before w, so
		// "metadata:" and a "data:" at the value's start never clip.
		w := n - len("data")
		if w >= floor && hasPrefixFold(s[w:], "data") &&
			n+1 < len(s) && !startsWithSpace(s[n+1:]) && clipsAt(s, w) {
			return w, n + 1, true
		}
	}
}

// firstWordHasQuery reports whether the text from s[i] to the first white
// space, quote, '<', '>', or '\' holds a '?'.
func (q *queryScan) firstWordHasQuery(s string, i int) bool {
	for j := i; j < len(s); {
		r, size := utf8.DecodeRuneInString(s[j:])
		if r == '?' || isRunEnd(r) {
			q.scanned += j - i
			return r == '?'
		}
		j += size
	}
	q.scanned += len(s) - i
	return false
}

// clipsAt reports whether the scheme that starts at s[w] begins a word, so
// a query before it ends there: it follows white space, a quote, '<', '>',
// or '\'. A URL quoted or bracketed right after '=' (`u="http://x/"`, or
// `u=\"http://x/\"` as Go's %q writes it) is a parameter's value inside a
// query and does not clip it.
func clipsAt(s string, w int) bool {
	r, size := utf8.DecodeLastRuneInString(s[:w])
	if !isRunEnd(r) {
		return false
	}
	if closingQuote(r) == 0 {
		return true
	}
	p := w - size
	if p > 0 && s[p-1] == '\\' {
		p--
	}
	return p == 0 || s[p-1] != '='
}

// nextQueryAt returns the index of the next '?' at or after s[pos], or
// len(s).
func (q *queryScan) nextQueryAt(s string, pos int) int {
	return q.next(s, pos, &q.nextQuery, "?")
}

// nextSchemeAt returns the index of the next "://" at or after s[pos], or
// len(s).
func (q *queryScan) nextSchemeAt(s string, pos int) int {
	return q.next(s, pos, &q.nextScheme, "://")
}

// next returns the index of the next sub at or after s[pos], or len(s),
// through the cache *at, which must be the cache kept for sub; call it
// through nextQueryAt or nextSchemeAt.
func (q *queryScan) next(s string, pos int, at *int, sub string) int {
	if *at < pos {
		*at = len(s)
		if n := strings.Index(s[pos:], sub); n >= 0 {
			*at = pos + n
		}
		q.scanned += *at - pos
	}
	return *at
}

// closingQuote returns the rune that closes a URL opened by r: the same
// quote, or '>' for '<'; 0 when r opens nothing.
func closingQuote(r rune) rune {
	switch r {
	case '"', '\'', '`':
		return r
	case '<':
		return '>'
	}
	return 0
}

// quoting is how a URL within a value was opened: closing is the byte that
// closes it, 0 when no quote or '<' opened it, and escaped reports that the
// opening quote was escaped with '\', as Go's %q writes a quote inside a
// quoted string.
type quoting struct {
	closing byte
	escaped bool
}

// openedBy returns how the URL that starts at s[start] was opened.
func openedBy(s string, start int) quoting {
	r, size := utf8.DecodeLastRuneInString(s[:start])
	c := closingQuote(r)
	if c == 0 {
		return quoting{}
	}
	p := start - size
	return quoting{closing: byte(c), escaped: c != '>' && p > 0 && s[p-1] == '\\'}
}

// quoteAt reports whether a quote of the opening kind begins at s[i]: for
// an escaped opening quote, '\' and the quote, not itself after a '\';
// otherwise the quote not after a '\', which would escape it.
func (o quoting) quoteAt(s string, i int) bool {
	if o.escaped {
		return s[i] == '\\' && i+1 < len(s) && s[i+1] == o.closing && (i == 0 || s[i-1] != '\\')
	}
	return s[i] == o.closing && (i == 0 || s[i-1] != '\\')
}

// closesAt reports whether the URL's closing quote begins at s[i]. An
// escaped opening quote is closed by the next escaped quote. A raw quote
// may be part of a query's value (`"http://h/?f={"a":"x"}"`), so it closes
// the URL only when the end of the value or white space follows it,
// directly or after one of ",;:.)]}".
func (o quoting) closesAt(s string, i int) bool {
	if !o.quoteAt(s, i) {
		return false
	}
	if o.escaped {
		return true
	}
	j := i + 1
	if j < len(s) && strings.IndexByte(",;:.)]}", s[j]) >= 0 {
		j++
	}
	return j == len(s) || startsWithSpace(s[j:])
}

// startsWithSpace reports whether s starts with white space.
func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

// urlRunAt reports whether a "scheme://" run is found at s[i]: s[i] begins a
// word of scheme characters (none before it) that is followed by "://". The
// scheme starts at the word's first letter, since a scheme cannot start with
// a digit or a sign; a word with no letter is taken whole and fails to parse.
// The bytes from i to start are not part of the run.
//
// A run at the start of the value is the whole value: the value is a URL, as
// a url attribute is, and its query may hold anything. Within a value, the
// run ends at white space, a quote, '<', '>', or '\', except where pathEnd
// runs the path on, and a query runs to queryEnd.
func (q *queryScan) urlRunAt(s string, i int) (start, end int, ok bool) {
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
	if start == 0 {
		return 0, len(s), true
	}
	o := openedBy(s, start)
	end = j + len("://")
	for end < len(s) {
		r, size := utf8.DecodeRuneInString(s[end:])
		if r == '?' {
			return start, q.queryEnd(s, end, o), true
		}
		if isRunEnd(r) {
			e, query := q.pathEnd(s, end, o)
			if !query {
				return start, e, true
			}
			end = e
			continue
		}
		end += size
	}
	return start, end, true
}

// pathEnd returns where a path that meets white space, a quote, '<', '>',
// or '\' at s[p] ends, or the index of the '?' it runs on to (query true).
// It never runs past the stretch or another "://". In an unquoted URL it
// runs on to a '?' with a later '=' or '&' in the stretch ("navigation to
// http://h/a b?k=x"), and otherwise ends at p. In a URL opened by a quote
// or '<', a path that meets its own closing quote ends there; at anything
// else it runs on to a '?' or to its closing quote, whichever comes first,
// so white space before a query, a fragment, or an '@' does not end it.
func (q *queryScan) pathEnd(s string, p int, o quoting) (int, bool) {
	q.stretch(s, p)
	at := q.nextQueryAt(s, p)
	bound := min(q.clip, q.nextSchemeAt(s, p))
	if o.closing == 0 {
		if at < bound && q.last > at {
			return at, true
		}
		return p, false
	}
	if o.quoteAt(s, p) {
		return p, false
	}
	c := bound
	for i := p; i < bound; i++ {
		if o.closesAt(s, i) {
			c = i
			break
		}
	}
	q.scanned += c - p
	if at < c {
		return at, true
	}
	if c < bound {
		return c, false
	}
	return p, false
}

// queryEnd returns where a query whose '?' is at s[at] ends. In a URL opened
// by a quote or '<' (Playwright's call log, Go's %q), it ends at the first
// closing quote (quoting.closesAt) after the stretch's last '=' or '&', or,
// when none follows, at the last quote of the opening kind in the rest of
// the value, or at the value's end. Otherwise it runs to the end of the
// stretch. A query that runs to the end of the stretch or the value leaves
// out white space, quotes, '<', '>', and '\' at its end, which belong to
// the next URL or close the line.
func (q *queryScan) queryEnd(s string, at int, o quoting) int {
	q.stretch(s, at)
	e := q.clip
	if o.closing != 0 {
		from := max(at+1, q.last)
		e = len(s)
		quote := -1
		for i := from; i < len(s); i++ {
			if !o.quoteAt(s, i) {
				continue
			}
			if o.closesAt(s, i) {
				q.scanned += i - from
				return i
			}
			quote = i
		}
		q.scanned += len(s) - from
		if quote >= 0 {
			return quote
		}
	}
	for e > at+1 {
		r, size := utf8.DecodeLastRuneInString(s[:e])
		if !isRunEnd(r) {
			break
		}
		e -= size
	}
	return e
}

// isRunEnd reports whether r ends a "scheme://" run within a value: white
// space, a quote, '<', '>', or '\'.
func isRunEnd(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("\"'`<>\\", r)
}

// redactURLRun rewrites one "scheme://" run to its scheme, host, port, and
// path, with "?[redacted]" for a query, or to "scheme://[redacted]" when it
// does not parse. Tabs and line breaks are dropped first, as the browser
// drops them. truncated reports that the value was cut at the run's end, so
// a run whose authority has no '/', '?', or '#' after it may have lost part
// of its userinfo ("user:12" cut from "user:1234@h") and is redacted whole.
func redactURLRun(run string, truncated bool) string {
	if strings.ContainsAny(run, "\t\r\n") {
		run = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(run)
	}
	scheme, rest, _ := strings.Cut(run, "://")
	if truncated && !strings.ContainsAny(rest, "/?#") {
		return scheme + "://[redacted]"
	}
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

// hasPrefixFold reports whether s starts with prefix, without regard to
// letter case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// containsFold reports whether s contains substr, without regard to letter
// case.
func containsFold(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}
