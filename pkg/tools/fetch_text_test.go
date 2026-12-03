package tools

import (
	"strings"
	"testing"
)

// TestDecodeText checks the order in which the character set is chosen.
func TestDecodeText(t *testing.T) {
	const meta1252 = `<meta charset="windows-1252">`
	for _, tc := range []struct {
		name, body, mediaType, label, want string
	}{
		{"utf-8 byte order mark stripped", "\xef\xbb\xbfna\xc3\xafve", "text/plain", "", "naïve"},
		{"utf-16 big-endian byte order mark", "\xfe\xff\x00h\x00\xe9", "text/plain", "", "hé"},
		{"utf-32 little-endian byte order mark", "\xff\xfe\x00\x00h\x00\x00\x00\xe9\x00\x00\x00", "text/plain", "", "hé"},
		{"byte order mark beats the header", "\xef\xbb\xbfna\xc3\xafve", "text/plain", "windows-1252", "naïve"},
		{"header beats meta", meta1252 + "na\xc3\xafve", "text/html", "utf-8", meta1252 + "naïve"},
		{"header label is case-insensitive", "\xe9", "text/plain", "ISO-8859-1", "é"},
		{"meta read only for text/html", meta1252 + "na\xc3\xafve", "text/plain", "", meta1252 + "naïve"},
		{"meta http-equiv", `<meta http-equiv="Content-Type" content="text/html; charset=iso-8859-15">` + "\xa4", "text/html", "", `<meta http-equiv="Content-Type" content="text/html; charset=iso-8859-15">` + "€"},
		{"meta past the prescan ignored", strings.Repeat(" ", metaPrescanBytes) + meta1252 + "na\xc3\xafve", "text/html", "", strings.Repeat(" ", metaPrescanBytes) + meta1252 + "naïve"},
		{"meta utf-16 read as utf-8", `<meta charset="utf-16">` + "na\xc3\xafve", "text/html", "", `<meta charset="utf-16">` + "naïve"},
		{"utf-8 after the first kilobyte", strings.Repeat("a", 2000) + "na\xc3\xafve", "text/plain", "", strings.Repeat("a", 2000) + "naïve"},
		{"undeclared non-utf-8 is windows-1252", "\x80 caf\xe9", "", "", "€ café"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(decodeText([]byte(tc.body), tc.mediaType, tc.label)); got != tc.want {
				t.Errorf("decodeText = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCleanRemoteText checks that remote text is put on one line, escaped,
// and cut without splitting an escape.
func TestCleanRemoteText(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		max      int
		want     string
	}{
		{"plain", "Not Found", 40, "Not Found"},
		{"whitespace collapsed and trimmed", "  a\r\n\t b  ", 40, "a b"},
		{"controls removed", "a\x00b\x1bc\u0080d\x7fe", 40, "abcde"},
		{"format characters removed", "a\u202eb\u200bc\u2066d\ufeffe", 40, "abcde"},
		{"line separators are whitespace", "a\u0085b c", 40, "a b c"},
		{"quote escaped", `say "hi"`, 40, `say \"hi\"`},
		{"trailing backslash escaped", `abc\`, 40, `abc\\`},
		{"escaped quote stays inside", `x\", y`, 40, `x\\\", y`},
		{"backslash escape not split", `abc\`, 4, "abc"},
		{"cut at max", "abcdef", 4, "abcd"},
		{"escape not split", `abc"`, 4, "abc"},
		{"no trailing space at the cut", "abc def", 4, "abc"},
		{"counts characters, not bytes", "日本語です", 3, "日本語"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := cleanRemoteText(tc.in, tc.max)
			if got != tc.want {
				t.Errorf("cleanRemoteText(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
		})
	}
}

func TestTrimCutRune(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"ascii", "abc", "abc"},
		{"whole character kept", "abé", "abé"},
		{"cut two-byte character dropped", "ab\xc3", "ab"},
		{"cut three-byte character dropped", "ab\xe6\x97", "ab"},
		{"cut four-byte character dropped", "ab\xf0\x9f\x98", "ab"},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(trimCutRune([]byte(tc.in))); got != tc.want {
				t.Errorf("trimCutRune(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
