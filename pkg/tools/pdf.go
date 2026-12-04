package tools

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// pdfjsAssets is the legacy build of pdf.js (version in assets/pdfjs/VERSION,
// Apache-2.0, licence in assets/pdfjs/LICENSE) with its character maps. The
// legacy build runs in every engine Playwright drives.
//
//go:embed assets/pdfjs
var pdfjsAssets embed.FS

// pdfOrigin is the made-up origin the extraction page is served from. Every
// request to it is answered from pdfjsAssets or with the PDF; requests
// anywhere else are aborted, so a PDF cannot make the page reach the network.
// The .invalid top-level domain never resolves.
const pdfOrigin = "https://pdfjs.invalid"

// pdfDocumentPath is where the extraction page reads the PDF from.
const pdfDocumentPath = "/document.pdf"

// pdfExtractPage is the extraction page's document. It loads nothing itself;
// pdfExtractJS does the work.
const pdfExtractPage = `<!DOCTYPE html><html><head><meta charset="utf-8"><title>pdf</title></head><body></body></html>`

// pdfExtractJS extracts each page's text with pdf.js and returns
// {total, pages, stoppedAt, inPage}, pages holding one string per page read.
// It counts what it collects in bytes, as UTF-8 and with control characters
// at the length of their protocol escape, plus each page marker, and stops
// before passing maxBytes: stoppedAt is then the page it stopped in (inPage
// true, that page's text cut) or before (inPage false), and 0 when every page
// was read. So a PDF never sends more than about maxBytes back. pdf.js runs its parser in
// a module worker built from the worker script's text, because the page's
// routes do not reliably cover worker requests in every engine. Character maps
// are fetched by the main thread (useWorkerFetch false) for the same reason.
// A PDF pdf.js cannot open returns {openError: {name, message}}, pdf.js's
// exception, instead.
const pdfExtractJS = `async ({origin, documentPath, maxBytes}) => {
	const pdfjs = await import(origin + '/pdf.min.mjs');
	const workerSource = await (await fetch(origin + '/pdf.worker.min.mjs')).text();
	const workerURL = URL.createObjectURL(new Blob([workerSource], {type: 'text/javascript'}));
	pdfjs.GlobalWorkerOptions.workerPort = new Worker(workerURL, {type: 'module'});
	const data = new Uint8Array(await (await fetch(origin + documentPath)).arrayBuffer());
	const task = pdfjs.getDocument({
		data,
		cMapUrl: origin + '/cmaps/',
		cMapPacked: true,
		useWorkerFetch: false,
		disableFontFace: true,
		useSystemFonts: false,
		enableXfa: false,
		verbosity: 0,
	});
	let doc;
	try {
		doc = await task.promise;
	} catch (e) {
		await task.destroy();
		// Returned, not thrown, so a document pdf.js cannot open is told
		// apart from a failure of the extraction itself.
		return {openError: {name: String((e && e.name) || ''), message: String((e && e.message) || e)}};
	}
	// The bytes a UTF-16 code unit outside a surrogate pair costs once sent:
	// its UTF-8 length, and 6, the length of its \uXXXX escape in the
	// protocol, for a control character or a lone surrogate. A well-formed
	// pair costs 4, counted by the loop below.
	const unitCost = (c) => c < 0x20 ? 6 : c < 0x80 ? 1 : c < 0x800 ? 2 : c >= 0xd800 && c < 0xe000 ? 6 : 3;
	const isHigh = (c) => c >= 0xd800 && c < 0xdc00;
	const isLow = (c) => c >= 0xdc00 && c < 0xe000;
	try {
		const pages = [];
		let used = 0;
		let stoppedAt = 0;
		let inPage = false;
		for (let n = 1; n <= doc.numPages && !stoppedAt; n++) {
			// The page marker and the blank line before it.
			const marker = 20 + String(n).length + String(doc.numPages).length;
			if (used + marker > maxBytes) {
				stoppedAt = n;
				break;
			}
			used += marker;
			const page = await doc.getPage(n);
			// Streamed, so a page with a huge content stream is not parsed past
			// the limit.
			const reader = page.streamTextContent().getReader();
			let text = '';
			while (!stoppedAt) {
				const {value, done} = await reader.read();
				if (done) break;
				for (const item of value.items) {
					if (typeof item.str !== 'string') continue;
					const s = item.hasEOL ? item.str + '\n' : item.str;
					// A pair is counted and kept whole, so the cut never falls
					// inside one.
					let end = 0;
					while (end < s.length) {
						const c = s.charCodeAt(end);
						const pair = isHigh(c) && end + 1 < s.length && isLow(s.charCodeAt(end + 1));
						const cost = pair ? 4 : unitCost(c);
						if (used + cost > maxBytes) break;
						used += cost;
						end += pair ? 2 : 1;
					}
					text += s.slice(0, end);
					if (end < s.length) {
						stoppedAt = n;
						inPage = true;
						break;
					}
				}
			}
			// Not awaited: the worker may never acknowledge, and task.destroy()
			// ends it below. pdf.js requires a reason to cancel.
			if (stoppedAt) reader.cancel(new Error('text limit reached')).catch(() => {});
			pages.push(text);
			page.cleanup();
		}
		return {total: doc.numPages, pages, stoppedAt, inPage};
	} finally {
		await task.destroy();
	}
}`

// extractPDFText returns the text of the PDF in data, each page's text after a
// "--- page <n> of <total> ---" line. It runs pdf.js in a new page of bctx, so
// a hostile PDF that exhausts memory or loops while parsing takes down a
// sandboxed renderer rather than the server, and ctx's deadline stops it.
// Extraction stops at about maxBytes of text, so what the renderer sends
// back, and the string built from it, is bounded too; cut text ends with a
// truncation notice naming where it stopped, and the page is closed on every
// path. The text of a PDF with no text in any page, read whole, is
// noTextLayerNotice alone. Errors: [-32004] naming
// docURL when pdf.js cannot open the document (see pdfOpenError), [-32003]
// when ctx ends, and [-32603] when the page cannot be set up or extraction
// fails after the document opened.
func extractPDFText(ctx context.Context, bctx playwright.BrowserContext, data []byte, docURL string, maxBytes int) (string, error) {
	if bctx == nil {
		return "", fmt.Errorf("PDF extraction needs a browser session")
	}
	page, err := bctx.NewPage()
	if err != nil {
		return "", fmt.Errorf("could not open a page for PDF extraction: %w", err)
	}
	defer func() {
		if err := page.Close(); err != nil {
			slog.Debug("closing PDF extraction page failed", "tool", "fetch", "error", err)
		}
	}()

	if err := page.Route("**/*", func(route playwright.Route) { servePDFRoute(route, data) }); err != nil {
		return "", fmt.Errorf("could not set up PDF extraction: %w", err)
	}
	if _, err := page.Goto(pdfOrigin+"/", playwright.PageGotoOptions{Timeout: PlaywrightTimeoutFromContext(ctx)}); err != nil {
		if ctx.Err() != nil || isTimeoutError(err) {
			return "", errors.WrapTimeoutError("PDF extraction", 0, err)
		}
		return "", fmt.Errorf("could not load the PDF extraction page: %w", err)
	}

	// When ctx ends first, the deferred Close ends the evaluation.
	result, err := evaluateWithContext(ctx, page, pdfExtractJS, map[string]any{"origin": pdfOrigin, "documentPath": pdfDocumentPath, "maxBytes": maxBytes})
	if err != nil {
		if ctx.Err() != nil {
			slog.Error("PDF extraction timed out", "tool", "fetch", "error", ctx.Err())
			return "", errors.WrapTimeoutError("PDF extraction", 0, ctx.Err())
		}
		slog.Error("PDF text extraction failed", "tool", "fetch", "error", err)
		return "", fmt.Errorf("PDF text extraction failed: %s", pdfErrorMessage(err))
	}

	obj, ok := result.(map[string]any)
	if !ok {
		return "", fmt.Errorf("PDF extraction returned an unexpected result type %T", result)
	}
	if openErr, ok := obj["openError"].(map[string]any); ok {
		name, _ := openErr["name"].(string)
		message, _ := openErr["message"].(string)
		slog.Warn("PDF could not be opened", "tool", "fetch", "url", docURL, "exception", name, "error", message)
		return "", pdfOpenError(docURL, name, message)
	}
	total := jsInt(obj["total"])
	rawPages, _ := obj["pages"].([]any)
	pages := make([]string, 0, len(rawPages))
	for _, p := range rawPages {
		s, _ := p.(string)
		pages = append(pages, s)
	}
	if total == 0 {
		total = len(pages)
	}
	stoppedAt := jsInt(obj["stoppedAt"])
	if stoppedAt == 0 {
		return formatPDFText(pages, total, true), nil
	}
	inPage, _ := obj["inPage"].(bool)
	slog.Warn("PDF text truncated", "tool", "fetch", "stoppedAt", stoppedAt, "inPage", inPage, "totalPages", total)
	notice := pdfTruncatedNotice(stoppedAt, total, inPage, maxBytes)
	if len(pages) == 0 {
		// Nothing was read, which says nothing about a text layer.
		return notice, nil
	}
	return formatPDFText(pages, total, false) + "\n\n" + notice, nil
}

// jsInt returns a number from an evaluation result, or 0.
func jsInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

// pdfTruncatedNotice ends the text of a PDF whose extraction stopped at the
// maxBytes limit, in page n of total when inPage, and before it otherwise.
func pdfTruncatedNotice(n, total int, inPage bool, maxBytes int) string {
	where := "before"
	if inPage {
		where = "in"
	}
	return fmt.Sprintf("[text truncated %s page %d of %d: the extracted text reached the %s limit, so later pages were not read]", where, n, total, byteSizeDescription(maxBytes))
}

// byteSizeDescription names a byte count in messages: whole megabytes as
// "<n> MB", anything else as "<n>-byte".
func byteSizeDescription(n int) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d-byte", n)
}

// formatPDFText joins the pages' text, each after its page marker, empty
// pages included. When wholeDocument is set, meaning every page was read, and
// no page has text, it returns noTextLayerNotice alone instead.
func formatPDFText(pages []string, total int, wholeDocument bool) string {
	var b strings.Builder
	hasText := false
	for i, text := range pages {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "--- page %d of %d ---", i+1, total)
		if text = strings.TrimSpace(text); text != "" {
			hasText = true
			b.WriteString("\n")
			b.WriteString(text)
		}
	}
	if wholeDocument && !hasText {
		return noTextLayerNotice(total)
	}
	return b.String()
}

// noTextLayerNotice is the whole text of a PDF of total pages none of which
// has text, on one line, so a small maxChars still shows all of it.
func noTextLayerNotice(total int) string {
	pages := "pages"
	if total == 1 {
		pages = "page"
	}
	return fmt.Sprintf("[no text layer: %d %s; this PDF may be scanned images]", total, pages)
}

// pdfPasswordException is the name pdf.js gives the exception for a
// document it cannot open without a password.
const pdfPasswordException = "PasswordException"

// pdfOpenErrorChars is the most characters of pdf.js's message that an
// unreadable PDF's error quotes.
const pdfOpenErrorChars = 200

// pdfOpenError returns the [-32004] error for a PDF at docURL that pdf.js
// could not open, from the name and message of the exception it raised: the
// reason "the PDF is password-protected" for pdfPasswordException, and "the
// PDF could not be parsed: <message>" otherwise, each with a hint that
// replaces the default suggestion about the URL's format.
func pdfOpenError(docURL, name, message string) *errors.NavigationError {
	if name == pdfPasswordException {
		navErr := errors.NewNavigationError(docURL, "the PDF is password-protected")
		navErr.Hint = "fetch cannot open password-protected PDFs"
		return navErr
	}
	reason := "the PDF could not be parsed"
	if msg := cleanRemoteText(message, pdfOpenErrorChars); msg != "" {
		reason += ": " + msg
	}
	navErr := errors.NewNavigationError(docURL, reason)
	navErr.Hint = "The file may be damaged or not a PDF"
	return navErr
}

// pdfErrorMessage returns the first line of a failed evaluation's error, which
// holds pdf.js's message without Playwright's stack trace.
func pdfErrorMessage(err error) string {
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return strings.TrimSpace(strings.TrimPrefix(msg, "playwright: "))
}

// servePDFRoute answers the extraction page's requests: pdfOrigin paths from
// pdfjsAssets or with the PDF, and nothing else.
func servePDFRoute(route playwright.Route, data []byte) {
	reqURL := route.Request().URL()
	// WebKit routes the worker's blob: URL too. blob: and data: URLs are read
	// from memory, not the network, so they go through.
	if strings.HasPrefix(reqURL, "blob:") || strings.HasPrefix(reqURL, "data:") {
		if err := route.Continue(); err != nil {
			slog.Debug("continuing PDF page request failed", "tool", "fetch", "url", reqURL, "error", err)
		}
		return
	}
	path, ok := strings.CutPrefix(reqURL, pdfOrigin+"/")
	if !ok {
		if err := route.Abort("blockedbyclient"); err != nil {
			slog.Debug("aborting PDF page request failed", "tool", "fetch", "url", reqURL, "error", err)
		}
		return
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}

	status, contentType := 200, ""
	var body []byte
	switch {
	case path == "":
		contentType, body = "text/html; charset=utf-8", []byte(pdfExtractPage)
	case "/"+path == pdfDocumentPath:
		contentType, body = "application/pdf", data
	case path == "pdf.min.mjs" || path == "pdf.worker.min.mjs":
		contentType, body = "text/javascript; charset=utf-8", readPDFAsset(path)
	case strings.HasPrefix(path, "cmaps/"):
		contentType, body = "application/octet-stream", readPDFAsset(path)
	}
	if body == nil {
		status, contentType, body = 404, "text/plain", []byte("not found")
	}
	if err := route.Fulfill(playwright.RouteFulfillOptions{
		Status:      playwright.Int(status),
		ContentType: playwright.String(contentType),
		Body:        body,
	}); err != nil {
		slog.Debug("answering PDF page request failed", "tool", "fetch", "url", reqURL, "error", err)
	}
}

// readPDFAsset returns an embedded pdf.js file, or nil when there is none.
func readPDFAsset(path string) []byte {
	if strings.Contains(path, "..") {
		return nil
	}
	b, err := fs.ReadFile(pdfjsAssets, "assets/pdfjs/"+path)
	if err != nil {
		return nil
	}
	return b
}
