package tools

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rc4"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/mxschmitt/playwright-go"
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

// encryptedFixturePassword is the user password of testdata/encrypted.pdf.
const encryptedFixturePassword = "secret"

// pdfFixtures are the PDFs under testdata, each with the function that
// makes it.
var pdfFixtures = map[string]func() []byte{
	"two-page.pdf": func() []byte { return buildTestPDF(twoPageFixturePages, 1) },
	"encrypted.pdf": func() []byte {
		return buildStreamTestPDF([]string{"BT /F1 18 Tf 72 700 Td (Confidential) Tj ET"}, encryptedFixturePassword)
	},
	"separated-items.pdf": func() []byte { return buildStreamTestPDF(separatedItemsFixturePages(), "") },
}

// separatedItemsFixturePages are the pages of testdata/separated-items.pdf.
// Each draws text runs in a form XObject apart from the page's own, which
// pdf.js joins with no separator: on page 1 two lines ("www.irs.gov" over
// "Future Developments"), on page 2 two runs on one line 30 points apart
// ("price stability." then "Page 1 of 17"; the first run is 72.684 points
// wide), and on page 3 a grid of four by four "x", 30 points apart and 30
// points between lines. Pages 4 to 8 draw runs that need no separator: page
// 4 has the same runs as page 2 with a trailing space on the first, page 5
// with a leading space on the second, page 6 two lines in one text object,
// which pdf.js ends with an end-of-line item, page 7 a 7-point "1" raised 4
// points between two 12-point words, like a footnote marker, and page 8 a
// second run 2 points after the first (under 0.2 of 12) and 5 points lower
// (under half of 12).
func separatedItemsFixturePages() []string {
	var grid strings.Builder
	for row := range 4 {
		for col := range 4 {
			fmt.Fprintf(&grid, "q 1 0 0 1 %d %d cm /X1 Do Q\n", 30*col, -30*row)
		}
	}
	return []string{
		"BT /F1 12 Tf 72 700 Td (www.irs.gov) Tj ET\n/X1 Do" + pdfTestFormSeparator + "BT /F2 18 Tf 72 670 Td (Future Developments) Tj ET",
		"BT /F1 12 Tf 72 700 Td (price stability.) Tj ET\n/X1 Do" + pdfTestFormSeparator + "BT /F1 12 Tf 174.684 700 Td (Page 1 of 17) Tj ET",
		grid.String() + pdfTestFormSeparator + "BT /F1 12 Tf 72 700 Td (x) Tj ET",
		"BT /F1 12 Tf 72 700 Td (price stability. ) Tj ET\n/X1 Do" + pdfTestFormSeparator + "BT /F1 12 Tf 178.02 700 Td (Page 1 of 17) Tj ET",
		"BT /F1 12 Tf 72 700 Td (price stability.) Tj ET\n/X1 Do" + pdfTestFormSeparator + "BT /F1 12 Tf 174.684 700 Td ( Page 1 of 17) Tj ET",
		"BT /F1 12 Tf 72 700 Td (alpha) Tj 0 -20 Td (beta) Tj ET",
		"BT /F1 12 Tf 72 700 Td (price) Tj ET\n/X1 Do\nBT /F1 12 Tf 101.896 700 Td (stability) Tj ET" + pdfTestFormSeparator + "BT /F1 7 Tf 98.004 704 Td (1) Tj ET",
		"BT /F1 12 Tf 72 700 Td (ab) Tj ET\n/X1 Do" + pdfTestFormSeparator + "BT /F1 12 Tf 87.344 695 Td (cd) Tj ET",
	}
}

// TestPDFFixtures checks that each PDF under testdata is the one its
// pdfFixtures entry makes. Set UPDATE_PDF_FIXTURE=1 to rewrite them.
func TestPDFFixtures(t *testing.T) {
	for name, build := range pdfFixtures {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("testdata", name)
			want := build()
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
		})
	}
}

func TestFormatPDFText(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages []string
		// first is the first page's number and total the document's page
		// count; zero means 1 and len(pages).
		first, total int
		// partial is set when not every page was read: some were not
		// selected, or extraction stopped at the text limit.
		partial bool
		want    string
	}{
		{name: "two pages", pages: []string{"First\n", " Second "}, want: "--- page 1 of 2 ---\nFirst\n\n--- page 2 of 2 ---\nSecond"},
		{name: "one empty page", pages: []string{"Text", ""}, want: "--- page 1 of 2 ---\nText\n\n--- page 2 of 2 ---"},
		{name: "no text layer", pages: []string{"", "  ", "\n"}, want: "[no text layer: 3 pages; this PDF may be scanned images]"},
		{name: "no text layer in one page", pages: []string{""}, want: "[no text layer: 1 page; this PDF may be scanned images]"},
		// A truncated read gets the truncation notice instead.
		{name: "no text in the pages read", pages: []string{"", ""}, partial: true, want: "--- page 1 of 2 ---\n\n--- page 2 of 2 ---"},
		{name: "selected pages", pages: []string{"Fifty-seven", "Fifty-eight"}, first: 57, total: 126, partial: true, want: "--- page 57 of 126 ---\nFifty-seven\n\n--- page 58 of 126 ---\nFifty-eight"},
		{name: "selected empty page", pages: []string{""}, first: 2, total: 2, partial: true, want: "--- page 2 of 2 ---"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, total := tc.first, tc.total
			if first == 0 {
				first, total = 1, len(tc.pages)
			}
			if got := formatPDFText(tc.pages, first, total, !tc.partial); got != tc.want {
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

// pdfTestFonts are the fonts buildStreamTestPDF's pages can select: F1 is
// Helvetica and F2 Times-Roman, both standard 14 fonts.
const pdfTestFonts = "<< /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >> /F2 << /Type /Font /Subtype /Type1 /BaseFont /Times-Roman /Encoding /WinAnsiEncoding >> >>"

// pdfTestFormSeparator splits an entry of buildStreamTestPDF's pages into the
// page's content stream and the content of a form XObject, X1, that the page
// can draw with "/X1 Do".
const pdfTestFormSeparator = "\n%form\n"

// buildStreamTestPDF returns a PDF with one page per entry of pages, each
// entry the page's content stream, optionally followed by
// pdfTestFormSeparator and a form XObject's content, so a test controls where
// every text run is drawn. When password is not empty the document is
// encrypted with it as the user password (the standard security handler,
// revision 2, 40-bit RC4), so pdf.js cannot open it without the password.
func buildStreamTestPDF(pages []string, password string) []byte {
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) int {
		offsets = append(offsets, b.Len())
		n := len(offsets)
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", n, body)
		return n
	}
	// The first file identifier, which the encryption key depends on.
	fileID := []byte("parallel-playwrt")
	var key []byte
	var encrypt string
	if password != "" {
		var o, u []byte
		key, o, u = pdfRC4Keys(password, "owner-"+password, fileID, -4)
		encrypt = fmt.Sprintf("<< /Filter /Standard /V 1 /R 2 /O <%x> /U <%x> /P -4 >>", o, u)
	}

	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	offsets = append(offsets, 0)
	// stream writes a stream object; its number is the next one, so it is
	// known before it is written, for the encryption key.
	stream := func(dict, content string) int {
		data := []byte(content)
		if key != nil {
			data = pdfRC4Object(key, len(offsets)+1, data)
		}
		return obj(fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data))
	}
	var kids []string
	for _, page := range pages {
		content, form, hasForm := strings.Cut(page, pdfTestFormSeparator)
		resources := "/Font " + pdfTestFonts
		if hasForm {
			x := stream("/Type /XObject /Subtype /Form /BBox [0 0 612 792] /Resources << /Font "+pdfTestFonts+" >>", form)
			resources += fmt.Sprintf(" /XObject << /X1 %d 0 R >>", x)
		}
		contents := stream("", content)
		n := obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << %s >> /Contents %d 0 R >>", resources, contents))
		kids = append(kids, fmt.Sprintf("%d 0 R", n))
	}
	offsets[1] = b.Len()
	fmt.Fprintf(&b, "2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n", strings.Join(kids, " "), len(kids))
	trailer := fmt.Sprintf("/Size %d /Root 1 0 R /ID [<%x> <%x>]", len(offsets)+2, fileID, fileID)
	if encrypt != "" {
		trailer += fmt.Sprintf(" /Encrypt %d 0 R", obj(encrypt))
	} else {
		trailer = fmt.Sprintf("/Size %d /Root 1 0 R", len(offsets)+1)
	}

	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< %s >>\nstartxref\n%d\n%%%%EOF\n", trailer, xref)
	return b.Bytes()
}

// pdfPasswordPadding pads a password to 32 bytes in the standard security
// handler (ISO 32000-1, 7.6.3.3).
var pdfPasswordPadding = []byte("\x28\xbf\x4e\x5e\x4e\x75\x8a\x41\x64\x00\x4e\x56\xff\xfa\x01\x08\x2e\x2e\x00\xb6\xd0\x68\x3e\x80\x2f\x0c\xa9\xfe\x64\x53\x69\x7a")

func padPDFPassword(password string) []byte {
	return append([]byte(password), pdfPasswordPadding...)[:32]
}

// pdfRC4Keys returns the 40-bit file key and the /O and /U values of the
// standard security handler, revision 2 (algorithms 2, 3, and 4 of ISO
// 32000-1, 7.6.3).
func pdfRC4Keys(user, owner string, fileID []byte, permissions int32) (key, o, u []byte) {
	ownerHash := md5.Sum(padPDFPassword(owner))
	o = rc4Bytes(ownerHash[:5], padPDFPassword(user))
	h := md5.New()
	h.Write(padPDFPassword(user))
	h.Write(o)
	p := uint32(permissions)
	h.Write([]byte{byte(p), byte(p >> 8), byte(p >> 16), byte(p >> 24)})
	h.Write(fileID)
	key = h.Sum(nil)[:5]
	u = rc4Bytes(key, pdfPasswordPadding)
	return key, o, u
}

// pdfRC4Object encrypts data in object number n, generation 0 (algorithm 1).
func pdfRC4Object(key []byte, n int, data []byte) []byte {
	sum := md5.Sum(append(append([]byte{}, key...), byte(n), byte(n>>8), byte(n>>16), 0, 0))
	return rc4Bytes(sum[:len(key)+5], data)
}

func rc4Bytes(key, data []byte) []byte {
	c, err := rc4.NewCipher(key)
	if err != nil {
		panic(err)
	}
	out := make([]byte, len(data))
	c.XORKeyStream(out, data)
	return out
}

// pdfMockPage is an extraction page whose evaluation returns result and err,
// and which records whether it was closed.
type pdfMockPage struct {
	playwright.Page
	result any
	err    error
	closed bool
}

func (p *pdfMockPage) Route(any, func(playwright.Route), ...int) error { return nil }

func (p *pdfMockPage) Goto(string, ...playwright.PageGotoOptions) (playwright.Response, error) {
	return nil, nil
}

func (p *pdfMockPage) Evaluate(string, ...any) (any, error) { return p.result, p.err }

func (p *pdfMockPage) Close(...playwright.PageCloseOptions) error {
	p.closed = true
	return nil
}

// pdfMockContext is a browser context whose one new page is page.
type pdfMockContext struct {
	playwright.BrowserContext
	page *pdfMockPage
}

func (c pdfMockContext) NewPage() (playwright.Page, error) { return c.page, nil }

func TestExtractPDFTextErrors(t *testing.T) {
	const docURL = "https://example.com/doc.pdf"
	for _, tc := range []struct {
		name   string
		result any
		err    error
		// want are substrings of the formatted error; notWant must be absent.
		want    []string
		notWant string
		// sel is the pages to read; zero reads the whole document.
		sel pdfPageRange
	}{
		{
			name:    "password-protected",
			result:  map[string]any{"openError": map[string]any{"name": "PasswordException", "message": "No password given"}},
			want:    []string{"[-32004]", "the PDF is password-protected", "fetch cannot open password-protected PDFs", docURL},
			notWant: "correctly formatted",
		},
		{
			name:    "unreadable",
			result:  map[string]any{"openError": map[string]any{"name": "InvalidPDFException", "message": "Invalid PDF structure."}},
			want:    []string{"[-32004]", "the PDF could not be parsed: Invalid PDF structure.", "The file may be damaged or not a PDF"},
			notWant: "correctly formatted",
		},
		{
			name:   "pages past the last page",
			result: map[string]any{"total": float64(2), "beyond": true},
			sel:    pdfPageRange{first: 3, last: 3},
			want:   []string{"[-32602]", "pages", "page 3 is past the last page: the document has 2 pages"},
		},
		{
			// pdf.js's message is cut to pdfOpenErrorChars, on one line.
			name:    "unreadable with a long message",
			result:  map[string]any{"openError": map[string]any{"name": "UnknownErrorException", "message": strings.Repeat("y", 500)}},
			want:    []string{"[-32004]", "the PDF could not be parsed: " + strings.Repeat("y", pdfOpenErrorChars) + ")"},
			notWant: strings.Repeat("y", pdfOpenErrorChars+1),
		},
		{
			name:    "unreadable with a multi-line message",
			result:  map[string]any{"openError": map[string]any{"name": "UnknownErrorException", "message": "bad xref\n\tat offset 12\x07"}},
			want:    []string{"the PDF could not be parsed: bad xref at offset 12)"},
			notWant: "\x07",
		},
		{
			name:   "unreadable without a message",
			result: map[string]any{"openError": map[string]any{"name": "", "message": ""}},
			want:   []string{"[-32004]", "(reason: the PDF could not be parsed)"},
		},
		{
			// A failure after the document opened, or a crash of the page,
			// arrives as a raw evaluation error.
			name: "raw evaluation error",
			err:  fmt.Errorf("playwright: Target page, context or browser has been closed\n    at evaluate"),
			want: []string{"[-32603]", "PDF text extraction failed: Target page, context or browser has been closed"},
		},
		{
			name: "raw evaluation error in name: message form",
			err:  fmt.Errorf("TypeError: Cannot read properties of undefined (reading 'items')"),
			want: []string{"[-32603]"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := &pdfMockPage{result: tc.result, err: tc.err}
			_, _, err := extractPDFText(context.Background(), pdfMockContext{page: page}, []byte("%PDF-1.4"), docURL, 1<<20, tc.sel)
			if err == nil {
				t.Fatal("extractPDFText returned no error")
			}
			text := errorResultText(err)
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("error %q does not contain %q", text, w)
				}
			}
			if tc.notWant != "" && strings.Contains(text, tc.notWant) {
				t.Errorf("error %q contains %q", text, tc.notWant)
			}
			if !page.closed {
				t.Error("the extraction page was not closed")
			}
		})
	}
}

// TestExtractPDFTextNoPages checks that a document whose page tree counts no
// pages, read whole, gets the no-text notice and not a pages error.
func TestExtractPDFTextNoPages(t *testing.T) {
	page := &pdfMockPage{result: map[string]any{"total": float64(0), "beyond": true}}
	text, total, err := extractPDFText(context.Background(), pdfMockContext{page: page}, []byte("%PDF-1.4"), "https://example.com/doc.pdf", 1<<20, pdfPageRange{})
	if err != nil {
		t.Fatalf("extractPDFText: %v", err)
	}
	if want := noTextLayerNotice(0); text != want || total != 0 {
		t.Errorf("got %q, %d pages; want %q, 0 pages", text, total, want)
	}
}

// separatedGridText is the text of page 3 of testdata/separated-items.pdf.
const separatedGridText = "x x x x\nx x x x\nx x x x\nx x x x"

// Locator answers the read engine's selectors through Evaluate.
func (p *pdfMockPage) Locator(selector string, _ ...playwright.PageLocatorOptions) playwright.Locator {
	if r := readFor(selector, p.Evaluate); r != nil {
		return r
	}
	panic("pdfMockPage: unexpected Locator " + selector)
}
