package errors

import "sync/atomic"

// enabledTools holds the names of the tools the server serves, or nil when
// every tool counts as enabled. It is set once at startup and read whenever an
// error hint is built, possibly on other goroutines.
var enabledTools atomic.Pointer[map[string]struct{}]

// SetEnabledTools records the tools the server serves, so error hints name
// only those. A nil names makes every tool count as enabled, which is the
// default; a non-nil empty names enables none. The server calls it once,
// before it accepts requests.
func SetEnabledTools(names []string) {
	if names == nil {
		enabledTools.Store(nil)
		return
	}
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	enabledTools.Store(&set)
}

// ToolEnabled reports whether error hints may name the tool.
func ToolEnabled(name string) bool {
	set := enabledTools.Load()
	if set == nil {
		return true
	}
	_, ok := (*set)[name]
	return ok
}

// ToolClause returns clause when tool is enabled and "" otherwise. Every hint
// that names a tool is a base sentence that reads on its own, plus a clause
// from ToolClause that names the tool; clause carries its own leading
// punctuation or space.
func ToolClause(tool, clause string) string {
	if ToolEnabled(tool) {
		return clause
	}
	return ""
}

// Base sentences of the hints that name a tool. Each reads on its own when
// the tool is not enabled.
const (
	baseSessionNotFound   = "Verify the session ID"
	baseStaleRef          = "The ref no longer matches the page; refs change when the page changes"
	baseMultipleMatch     = "Use a more specific selector"
	baseInteractionFailed = "Check that the element is in a state that accepts this action"
)

// SessionNotFoundSuggestion returns the suggestion for a session-not-found error.
func SessionNotFoundSuggestion() string {
	return baseSessionNotFound + ToolClause("session_create", " or create a new session with session_create")
}

// StaleRefSuggestion returns the suggestion for an element ref that is no
// longer on the page.
func StaleRefSuggestion() string {
	return baseStaleRef + ToolClause("get_accessibility_tree", ". Take a new snapshot with get_accessibility_tree")
}

// MultipleMatchSuggestion returns the suggestion for a selector that matched
// several elements.
func MultipleMatchSuggestion() string {
	return baseMultipleMatch + ToolClause("get_accessibility_tree", ", or take a snapshot with get_accessibility_tree and target the element by ref")
}

// InteractionFailedSuggestion returns the suggestion for an interaction error.
func InteractionFailedSuggestion() string {
	return baseInteractionFailed + ToolClause("get_accessibility_tree", ", or take a new snapshot with get_accessibility_tree")
}

// LoadTimedOutReadableSuggestion returns the suggestion for a navigation that
// timed out waiting for its load event after the new document arrived, so the
// page can be read as it is.
func LoadTimedOutReadableSuggestion() string {
	return "The page loaded far enough to read" + ToolClause("extract_text", "; extract_text reads it as it is") +
		"; waitUntil domcontentloaded avoids the wait"
}

// SessionLimitSuggestion returns the advice for a session creation a session
// limit refused: the caller's own limit when perPrincipal is true, otherwise
// the server-wide limit, which other clients may hold.
func SessionLimitSuggestion(perPrincipal bool) string {
	if perPrincipal {
		return "Close one of your sessions" + ToolClause("session_close", " with session_close") +
			ToolClause("session_list", "; session_list lists them") + "."
	}
	return "Close a session you no longer need" + ToolClause("session_close", " with session_close") +
		", or retry later; the sessions may belong to other clients."
}
