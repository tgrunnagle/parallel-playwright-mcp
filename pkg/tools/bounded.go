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
// text, or the lone marker pageAlteredMarker.
const (
	// boundedWhole flags text the script read whole.
	boundedWhole = '='
	// boundedCut flags text the script cut at the transit cap.
	boundedCut = '+'
	// pageAlteredMarker is what a script returns when its result was not a
	// string within the transit cap, which happens only when the page
	// replaced a built-in the script uses, such as String.prototype.slice.
	pageAlteredMarker = "!"
)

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

// errPageAltered is the [-32603] error for a script that returned
// pageAlteredMarker.
var errPageAltered = stderrors.New("the page altered the functions the server reads results with")

// decodeBounded reads the result of a script that ends with boundedReturnJS.
// It returns the text and whether the page cut it, errPageAltered for the
// marker, and an error for any other value.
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
