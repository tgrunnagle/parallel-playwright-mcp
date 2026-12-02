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
