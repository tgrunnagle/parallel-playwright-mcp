package session

// Log entries hold text the page controls, so each value is cut when it is
// stored, bounding what one session's buffers hold whatever the page logs or
// requests.
const (
	// MaxConsoleTextChars is the most characters a stored console entry's Text keeps.
	MaxConsoleTextChars = 10000
	// MaxLogURLChars is the most characters a stored console or network entry's URL keeps.
	MaxLogURLChars = 2000
	// MaxNetworkMethodChars is the most characters a stored network entry's Method keeps.
	MaxNetworkMethodChars = 32
)

// cutLogValue returns s when it has at most maxChars characters (Unicode code
// points), and otherwise its first maxChars-1 characters followed by "…", so
// the result has exactly maxChars characters.
func cutLogValue(s string, maxChars int) string {
	if len(s) <= maxChars {
		return s // a string has at least as many bytes as characters
	}
	keep, n := 0, 0
	for i := range s {
		if n == maxChars-1 {
			keep = i
		}
		if n == maxChars {
			return s[:keep] + "…"
		}
		n++
	}
	return s
}
