package tools

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// buildTestPDF returns a valid PDF with one page per entry of pages, each
// showing its text in Helvetica; an empty entry makes a page with no text.
// When repeat is above 1, the pages are repeated that many times, sharing
// their content streams, to make a long document cheaply.
func buildTestPDF(pages []string, repeat int) []byte {
	if repeat < 1 {
		repeat = 1
	}
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) int {
		offsets = append(offsets, b.Len())
		n := len(offsets)
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", n, body)
		return n
	}
	escape := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`)

	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	// Object 2, the page tree, is written last, once the page numbers are known.
	offsets = append(offsets, 0)
	font := obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")

	contents := make([]int, len(pages))
	for i, text := range pages {
		var stream string
		if text == "" {
			stream = "0 0 m 100 100 l S"
		} else {
			var lines []string
			for j, line := range strings.Split(text, "\n") {
				lines = append(lines, fmt.Sprintf("BT /F1 18 Tf 72 %d Td (%s) Tj ET", 700-24*j, escape.Replace(line)))
			}
			stream = strings.Join(lines, "\n")
		}
		contents[i] = obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}

	var kids []string
	for range repeat {
		for i := range pages {
			n := obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", font, contents[i]))
			kids = append(kids, fmt.Sprintf("%d 0 R", n))
		}
	}
	offsets[1] = b.Len()
	fmt.Fprintf(&b, "2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n", strings.Join(kids, " "), len(kids))

	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

// buildType0TestPDF returns a one-page PDF that shows codes, 2-byte character
// codes, in a Type0 font with the Identity-H encoding. toUnicode is the
// font's /ToUnicode: a CMap stream's body, or a name such as /Identity-H,
// which maps each code to the UTF-16 code unit of the same value.
func buildType0TestPDF(codes []uint16, toUnicode string) []byte {
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) int {
		offsets = append(offsets, b.Len())
		n := len(offsets)
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", n, body)
		return n
	}
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 6 0 R >>")
	toUnicodeRef := toUnicode
	// A name has no line breaks; a CMap's body, which starts with a name,
	// does.
	if strings.Contains(toUnicode, "\n") {
		toUnicodeRef = "8 0 R"
	}
	obj("<< /Type /Font /Subtype /Type0 /BaseFont /TestFont /Encoding /Identity-H /DescendantFonts [5 0 R] /ToUnicode " + toUnicodeRef + " >>")
	obj("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /TestFont /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor 7 0 R /DW 500 /CIDToGIDMap /Identity >>")
	var hex strings.Builder
	for _, c := range codes {
		fmt.Fprintf(&hex, "%04X", c)
	}
	stream := fmt.Sprintf("BT /F1 18 Tf 72 700 Td <%s> Tj ET", hex.String())
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	obj("<< /Type /FontDescriptor /FontName /TestFont /Flags 4 /FontBBox [0 -200 1000 900] /ItalicAngle 0 /Ascent 900 /Descent -200 /CapHeight 700 /StemV 80 >>")
	if toUnicodeRef == "8 0 R" {
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(toUnicode), toUnicode))
	}

	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes()
}

// unicodeTestPDF returns a one-page PDF whose text is text: each rune gets
// its own character code, which a bfchar CMap maps to the rune's UTF-16.
func unicodeTestPDF(text string) []byte {
	var codes []uint16
	var cmap strings.Builder
	cmap.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CMapName /Test-UTF16 def\n/CMapType 2 def\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	runes := []rune(text)
	for start := 0; start < len(runes); start += 100 {
		chunk := runes[start:min(start+100, len(runes))]
		fmt.Fprintf(&cmap, "%d beginbfchar\n", len(chunk))
		for i, r := range chunk {
			code := uint16(start + i + 1)
			codes = append(codes, code)
			var dst strings.Builder
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&dst, "%04X", u)
			}
			fmt.Fprintf(&cmap, "<%04X> <%s>\n", code, dst.String())
		}
		cmap.WriteString("endbfchar\n")
	}
	cmap.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend")
	return buildType0TestPDF(codes, cmap.String())
}

// twoPageFixturePages is the text of testdata/two-page.pdf.
var twoPageFixturePages = []string{
	"Quarterly Results\nRevenue grew 12% to $4.2 billion.",
	"Outlook\nGuidance for the full year is unchanged.",
}

// TestTwoPageFixture checks that testdata/two-page.pdf is the PDF
// buildTestPDF makes from twoPageFixturePages. Set UPDATE_PDF_FIXTURE=1 to
// rewrite it.
func TestTwoPageFixture(t *testing.T) {
	path := filepath.Join("testdata", "two-page.pdf")
	want := buildTestPDF(twoPageFixturePages, 1)
	if os.Getenv("UPDATE_PDF_FIXTURE") == "1" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is out of date; rerun with UPDATE_PDF_FIXTURE=1", path)
	}
}

func TestFormatPDFText(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages []string
		want  string
	}{
		{"two pages", []string{"First\n", " Second "}, "--- page 1 of 2 ---\nFirst\n\n--- page 2 of 2 ---\nSecond"},
		{"one empty page", []string{"Text", ""}, "--- page 1 of 2 ---\nText\n\n--- page 2 of 2 ---"},
		{"no text layer", []string{"", "  "}, "--- page 1 of 2 ---\n\n--- page 2 of 2 ---\n\n" + noTextLayerNotice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatPDFText(tc.pages, len(tc.pages)); got != tc.want {
				t.Errorf("formatPDFText = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFetchedKindPDF(t *testing.T) {
	for _, tc := range []struct {
		mediaType string
		body      string
	}{
		{"application/pdf", "anything"},
		{"application/x-pdf", "anything"},
		{"application/octet-stream", "%PDF-1.7\n"},
		{"", "%PDF-1.4\n"},
	} {
		if got := fetchedKind(tc.mediaType, "", []byte(tc.body)); got != kindPDF {
			t.Errorf("fetchedKind(%q, %q) = %v, want kindPDF", tc.mediaType, tc.body, got)
		}
	}
}

func TestReadPDFAsset(t *testing.T) {
	for _, path := range []string{"pdf.min.mjs", "pdf.worker.min.mjs", "cmaps/UniJIS-UCS2-H.bcmap"} {
		if readPDFAsset(path) == nil {
			t.Errorf("embedded asset %s is missing", path)
		}
	}
	for _, path := range []string{"../fetch.go", "LICENSE/../../fetch.go", "missing.js"} {
		if readPDFAsset(path) != nil {
			t.Errorf("readPDFAsset(%q) returned content", path)
		}
	}
	if license := readPDFAsset("LICENSE"); !bytes.Contains(license, []byte("Apache License")) {
		t.Error("embedded pdf.js licence is missing")
	}
}
