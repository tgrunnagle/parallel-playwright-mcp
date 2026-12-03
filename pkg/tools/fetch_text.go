package tools

import (
	"bytes"
	"mime"
	"strings"
	gounicode "unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/encoding/unicode/utf32"
)

// metaPrescanBytes is how much of an HTML body is searched for a <meta>
// character set declaration, as browsers and golang.org/x/net/html/charset do.
const metaPrescanBytes = 1024

// byteOrderMarks are the byte order marks fetch recognises, longest first so a
// UTF-32 little-endian mark is not read as a UTF-16 one.
var byteOrderMarks = []struct {
	bom []byte
	enc encoding.Encoding
}{
	{[]byte{0x00, 0x00, 0xfe, 0xff}, utf32.UTF32(utf32.BigEndian, utf32.IgnoreBOM)},
	{[]byte{0xff, 0xfe, 0x00, 0x00}, utf32.UTF32(utf32.LittleEndian, utf32.IgnoreBOM)},
	{[]byte{0xef, 0xbb, 0xbf}, nil},
	{[]byte{0xfe, 0xff}, unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM)},
	{[]byte{0xff, 0xfe}, unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)},
}

// decodeText returns body as valid UTF-8, without a byte order mark. The
// character set is chosen in the order golang.org/x/net/html/charset's
// DetermineEncoding uses: a byte order mark; then charsetLabel, the
// Content-Type's charset parameter; then a <meta> declaration in the first
// 1024 bytes; then UTF-8 when body is valid UTF-8; otherwise windows-1252.
// It differs from DetermineEncoding in three ways: UTF-32 byte order marks
// are read (that package reads FF FE 00 00 as UTF-16LE), <meta> is read only
// for a body served as text/html, and the whole body, not its first 1024
// bytes, must be valid UTF-8. An unknown label is ignored. A valid UTF-8 body
// is returned without a copy.
func decodeText(body []byte, mediaType, charsetLabel string) []byte {
	enc, rest := textEncoding(body, mediaType, charsetLabel)
	if enc != nil {
		if out, err := enc.NewDecoder().Bytes(rest); err == nil {
			rest = out
		}
	}
	if utf8.Valid(rest) {
		return rest
	}
	return bytes.ToValidUTF8(rest, []byte("�"))
}

// textEncoding returns the encoding body is in and body without its byte
// order mark. A nil encoding is UTF-8.
func textEncoding(body []byte, mediaType, charsetLabel string) (encoding.Encoding, []byte) {
	for _, m := range byteOrderMarks {
		if bytes.HasPrefix(body, m.bom) {
			return m.enc, body[len(m.bom):]
		}
	}
	if enc, _, ok := lookupCharset(charsetLabel); ok {
		return enc, body
	}
	if mediaType == "text/html" {
		if enc, ok := metaCharset(body[:min(len(body), metaPrescanBytes)]); ok {
			return enc, body
		}
	}
	if utf8.Valid(body) {
		return nil, body
	}
	return charmap.Windows1252, body
}

// lookupCharset returns the encoding a character set label names, by the
// WHATWG labels golang.org/x/net/html/charset knows, and its canonical name;
// nil for UTF-8. ok is false for an empty or unknown label.
func lookupCharset(label string) (enc encoding.Encoding, name string, ok bool) {
	if label == "" {
		return nil, "", false
	}
	enc, name = charset.Lookup(label)
	if enc == nil {
		return nil, "", false
	}
	if name == "utf-8" {
		return nil, name, true
	}
	return enc, name, true
}

// metaCharset returns the encoding a <meta charset> or <meta
// http-equiv="Content-Type"> element in head declares; nil for UTF-8. ok is
// false when head declares none that is known. As in the HTML prescan, a
// declared UTF-16 is read as UTF-8, since a body that reaches this step has no
// UTF-16 byte order mark.
func metaCharset(head []byte) (enc encoding.Encoding, ok bool) {
	z := html.NewTokenizer(bytes.NewReader(head))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return nil, false
		case html.StartTagToken, html.SelfClosingTagToken:
			tag, hasAttr := z.TagName()
			if string(tag) != "meta" {
				continue
			}
			var label, httpEquiv, content string
			for hasAttr {
				var key, val []byte
				key, val, hasAttr = z.TagAttr()
				switch string(key) {
				case "charset":
					label = string(val)
				case "http-equiv":
					httpEquiv = string(val)
				case "content":
					content = string(val)
				}
			}
			if label == "" && strings.EqualFold(httpEquiv, "content-type") {
				label = contentTypeCharset(content)
			}
			enc, name, ok := lookupCharset(label)
			if !ok {
				continue
			}
			if strings.HasPrefix(name, "utf-16") {
				return nil, true
			}
			return enc, true
		}
	}
}

// contentTypeCharset returns the charset parameter of a Content-Type value,
// or "" when it has none or cannot be parsed.
func contentTypeCharset(contentType string) string {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	return params["charset"]
}

// textSniffBytes is how much of a body the text test checks for control
// characters.
const textSniffBytes = 8192

// looksLikeText reports whether a body with no text media type is text: it
// starts with a UTF-8, UTF-16, or UTF-32 byte order mark, or its first
// textSniffBytes bytes hold no control character other than tab, line feed,
// form feed, and carriage return. Those bytes are decoded from charsetLabel
// when it names a known character set other than UTF-8; otherwise the whole
// body must be valid UTF-8 and the bytes are checked as they are.
func looksLikeText(body []byte, charsetLabel string) bool {
	for _, m := range byteOrderMarks {
		if bytes.HasPrefix(body, m.bom) {
			return true
		}
	}
	head := body[:min(len(body), textSniffBytes)]
	if enc, _, ok := lookupCharset(charsetLabel); ok && enc != nil {
		decoded, err := enc.NewDecoder().Bytes(head)
		if err != nil {
			return false
		}
		return !hasControl(decoded)
	}
	return utf8.Valid(body) && !hasControl(head)
}

// hasControl reports whether text, UTF-8 that may end in a cut character,
// holds a control character other than tab, line feed, form feed, and
// carriage return: C0, DEL, or C1.
func hasControl(text []byte) bool {
	for len(text) > 0 {
		r, size := utf8.DecodeRune(text)
		if r == utf8.RuneError && size == 1 {
			// A character cut by the end of text.
			return false
		}
		switch r {
		case '\t', '\n', '\f', '\r':
		default:
			if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
				return true
			}
		}
		text = text[size:]
	}
	return false
}

// fetchMaxHeaderChars is the most characters of a response header value, such
// as Retry-After or Content-Encoding, that an error quotes.
const fetchMaxHeaderChars = 40

// cleanRemoteText returns s, text from a remote server, made safe to quote in
// an error on one line: runs of whitespace collapsed to one space and trimmed
// from the ends, other control characters and format characters (such as
// bidirectional overrides and zero-width characters) removed, and backslashes and double
// quotes escaped as \\ and \", so the text cannot close the quotes it is put
// in. It is cut at maxChars characters, counting the escapes, without
// splitting one.
func cleanRemoteText(s string, maxChars int) string {
	var b strings.Builder
	n := 0
	space := false
	for _, r := range s {
		if gounicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if gounicode.IsControl(r) || gounicode.Is(gounicode.Cf, r) {
			continue
		}
		width := 1
		if r == '"' || r == '\\' {
			width = 2
		}
		if space {
			width++
		}
		if n+width > maxChars {
			break
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		n += width
	}
	return b.String()
}

// trimCutRune returns b without a UTF-8 character cut short at its end, as
// when b is the first bytes of a longer body.
func trimCutRune(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if start := len(b) - i; utf8.RuneStart(b[start]) {
			if !utf8.FullRune(b[start:]) {
				return b[:start]
			}
			return b
		}
	}
	return b
}
