package session

import "strings"

// sessionIDPrefix starts every browser session ID.
const sessionIDPrefix = "sess-"

// logIDChars is how many characters of a session ID, after its prefix, a log
// line may carry.
const logIDChars = 8

// LogID returns the form of a browser session ID that may appear in a log
// line: the "sess-" prefix and the next 8 characters. Until principal
// ownership (#154) lands, the full ID is the only authority needed to drive a
// session, whether or not auth is on, so logs at every level
// carry this short form instead. Errors returned to the caller keep the full
// ID, since only the caller sees them.
//
// An ID without the prefix, such as an unknown ID a caller sent, is cut to its
// first 8 characters.
func LogID(id string) string {
	rest, hasPrefix := strings.CutPrefix(id, sessionIDPrefix)
	if len(rest) > logIDChars {
		rest = rest[:logIDChars]
	}
	if hasPrefix {
		return sessionIDPrefix + rest
	}
	return rest
}
