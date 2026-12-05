package tools

import (
	stderrors "errors"
	"fmt"
	"log/slog"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// minTransitCap is the smallest transit cap: the longest string, in UTF-16
// code units, a server script other than evaluate's returns from the page for
// one call when the response budget is small.
const minTransitCap = 1048576

// textTransitCap returns the transit cap of the text and list scripts for a
// response budget of budget characters: minTransitCap, or twice the budget
// when that is larger.
func textTransitCap(budget int) int {
	return max(minTransitCap, 2*budget)
}

// Every server script that returns text the page controls returns one
// primitive string, built by boundedReturnJS: a flag character followed by the
// text, or the lone marker pageAlteredMarker. A script catches what its body
// throws and returns it through thrownReturnJS instead: boundedThrown
// followed by the bounded return of the error's text, cut to
// maxThrownChars.
const (
	// boundedWhole flags text the script read whole.
	boundedWhole = '='
	// boundedCut flags text the script cut at the transit cap.
	boundedCut = '+'
	// pageAlteredMarker is what a script returns when its result was not a
	// string within the transit cap, which happens only when the page
	// replaced a built-in the script uses, such as String.prototype.slice.
	pageAlteredMarker = "!"
	// boundedThrown flags the text of an error the script threw.
	boundedThrown = '?'
)

// maxThrownChars is the most UTF-16 code units of an error's text a script
// returns in place of its result.
const maxThrownChars = 1000

// boundedReturnJS is the bounded return, a function of (text, cap, cut). It
// cuts text to cap UTF-16 code units, dropping a high surrogate the cut would
// leave alone, and returns the flag, boundedCut when it cut text or cut is
// set and boundedWhole otherwise, followed by the text. Its last step returns
// that string only when typeof says it is a string and its length is within
// cap plus the flag, and pageAlteredMarker otherwise; that step uses only
// typeof, string concatenation, and a primitive string's length, which no
// page can replace. Text that is not a string returns pageAlteredMarker too.
const boundedReturnJS = `(t, cap, cut) => {
	if (typeof t !== 'string') return '` + pageAlteredMarker + `';
	let flag = cut ? '` + string(boundedCut) + `' : '` + string(boundedWhole) + `';
	if (t.length > cap) {
		let end = cap;
		const last = t[end - 1];
		if (last >= '\uD800' && last <= '\uDBFF') end--;
		t = t.slice(0, end);
		flag = '` + string(boundedCut) + `';
	}
	const r = flag + t;
	return typeof r === 'string' && r.length <= cap + 1 ? r : '` + pageAlteredMarker + `';
}`

// errorTextJS returns the text of a thrown value e: a string as it is, an
// Error as its name and message, and anything else through String. It
// returns the empty string when reading the value throws or gives no
// string.
const errorTextJS = `(e) => {
	let m;
	try {
		m = typeof e === 'string' ? e : e instanceof Error ? e.name + ': ' + e.message : String(e);
	} catch (_) {
		m = '';
	}
	return typeof m === 'string' ? m : '';
}`

// errorReturnJS returns flag followed by the bounded return of the text of the
// thrown value e, cut to maxThrownChars (written in the script as 1000), or
// pageAlteredMarker when the bounded return itself throws.
const errorReturnJS = `(e, flag) => {
	try {
		return flag + (` + boundedReturnJS + `)((` + errorTextJS + `)(e), 1000, false);
	} catch (_) {
		return '` + pageAlteredMarker + `';
	}
}`

// thrownReturnJS is what a bounded script's catch returns for the value e its
// body threw: boundedThrown and the error's text.
const thrownReturnJS = `(e) => (` + errorReturnJS + `)(e, '` + string(boundedThrown) + `')`

// boundedScript builds a script of params whose result is the bounded return
// of the JavaScript expression text cut to cap, and whose catch returns a
// thrown error through thrownReturnJS.
func boundedScript(params, text string) string {
	return params + ` => {
	try {
		return (` + boundedReturnJS + `)(` + text + `, cap, false);
	} catch (e) {
		return (` + thrownReturnJS + `)(e);
	}
}`
}

// errPageAltered is the [-32603] error for a script that returned
// pageAlteredMarker.
var errPageAltered = stderrors.New("the page altered the functions the server reads results with")

// pageThrownError is the error a script threw in the page, its text cut in
// the page to maxThrownChars.
type pageThrownError struct {
	// Message is the error's text.
	Message string
	// Cut reports that the page cut Message.
	Cut bool
}

// Error returns the text, ending with … when the page cut it.
func (e *pageThrownError) Error() string {
	if e.Cut {
		return e.Message + "…"
	}
	return e.Message
}

// decodeThrown reads s, the bounded return of an error's text that follows
// boundedThrown or another prefix, as a *pageThrownError, or errPageAltered
// for the marker.
func decodeThrown(s string) error {
	if len(s) > 0 && s[0] != boundedWhole && s[0] != boundedCut && s != pageAlteredMarker {
		return fmt.Errorf("unexpected error result without a flag")
	}
	msg, cut, err := decodeBounded(s)
	if err != nil {
		return err
	}
	return &pageThrownError{Message: msg, Cut: cut}
}

// decodeBounded reads the result of a script that ends with boundedReturnJS.
// It returns the text and whether the page cut it, errPageAltered for the
// marker, a *pageThrownError for an error the script threw, and an error for
// any other value.
func decodeBounded(v any) (text string, cut bool, err error) {
	s, ok := v.(string)
	if !ok {
		return "", false, fmt.Errorf("unexpected result type %T", v)
	}
	if s == pageAlteredMarker {
		return "", false, errPageAltered
	}
	if s == "" {
		return "", false, fmt.Errorf("unexpected empty result")
	}
	switch s[0] {
	case boundedWhole:
		return s[1:], false, nil
	case boundedCut:
		return s[1:], true, nil
	case boundedThrown:
		return "", false, decodeThrown(s[1:])
	}
	return "", false, fmt.Errorf("unexpected result without a flag")
}

// readBounded is decodeBounded that logs, once, a result the page cut or
// replaced with the marker, naming tool and the session.
func readBounded(v any, tool, sessionID string) (text string, cut bool, err error) {
	text, cut, err = decodeBounded(v)
	switch {
	case stderrors.Is(err, errPageAltered):
		slog.Warn("the page altered the functions the server reads results with", "tool", tool, "sessionID", session.LogID(sessionID))
	case cut:
		slog.Warn("page result cut at the transit cap", "tool", tool, "sessionID", session.LogID(sessionID))
	}
	return text, cut, err
}
