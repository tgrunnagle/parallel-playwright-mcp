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
// {total, pages, truncated}, pages holding one string per page read. It stops
// once the text plus an allowance for each page marker reaches maxChars,
// cutting the last page's text there and setting truncated, so a PDF never
// sends more than about maxChars characters back. pdf.js runs its parser in
// a module worker built from the worker script's text, because the page's
// routes do not reliably cover worker requests in every engine. Character maps
// are fetched by the main thread (useWorkerFetch false) for the same reason.
// A PDF pdf.js cannot open rejects with its error.
const pdfExtractJS = `async ({origin, documentPath, maxChars}) => {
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
		// Rethrow with the message: Playwright reports some pdf.js exceptions
		// by name only.
		throw new Error([e && e.name, e && e.message].filter(Boolean).join(': ') || String(e));
	}
	try {
		const pages = [];
		let used = 0;
		let truncated = false;
		for (let n = 1; n <= doc.numPages && !truncated; n++) {
			// The page marker and the blank line before it.
			const marker = 20 + String(n).length + String(doc.numPages).length;
			if (used + marker > maxChars) {
				truncated = true;
				break;
			}
			used += marker;
			const page = await doc.getPage(n);
			const content = await page.getTextContent();
			let text = '';
			for (const item of content.items) {
				if (typeof item.str !== 'string') continue;
				let s = item.hasEOL ? item.str + '\n' : item.str;
				if (used + s.length > maxChars) {
					s = s.slice(0, maxChars - used);
					truncated = true;
				}
				text += s;
				used += s.length;
				if (truncated) break;
			}
			pages.push(text);
			page.cleanup();
		}
		return {total: doc.numPages, pages, truncated};
	} finally {
		await task.destroy();
	}
}`

// extractPDFText returns the text of the PDF in data, each page's text after a
// "--- page <n> of <total> ---" line. It runs pdf.js in a new page of bctx, so
// a hostile PDF that exhausts memory or loops while parsing takes down a
// sandboxed renderer rather than the server, and ctx's deadline stops it.
// Extraction stops at about maxChars characters, so the text the renderer
// sends back is bounded too; cut text ends with a truncation notice naming
// the page it stopped in. The page is closed on every path. A PDF with no text
// gets the page markers and noTextLayerNotice. Errors: [-32003] when ctx
// ends, [-32603] when the PDF cannot be parsed or the page cannot be set up.
func extractPDFText(ctx context.Context, bctx playwright.BrowserContext, data []byte, maxChars int) (string, error) {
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

	// page.Evaluate takes no timeout, so it runs in a goroutine bounded by ctx.
	// On cancellation the deferred Close ends the evaluation.
	type evalResult struct {
		value any
		err   error
	}
	ch := make(chan evalResult, 1)
	go func() {
		v, err := page.Evaluate(pdfExtractJS, map[string]any{"origin": pdfOrigin, "documentPath": pdfDocumentPath, "maxChars": maxChars})
		ch <- evalResult{v, err}
	}()

	var result any
	select {
	case r := <-ch:
		if r.err != nil {
			if ctx.Err() != nil {
				return "", errors.WrapTimeoutError("PDF extraction", 0, ctx.Err())
			}
			slog.Error("PDF could not be parsed", "tool", "fetch", "error", r.err)
			return "", fmt.Errorf("PDF could not be parsed: %s", pdfErrorMessage(r.err))
		}
		result = r.value
	case <-ctx.Done():
		slog.Error("PDF extraction timed out", "tool", "fetch", "error", ctx.Err())
		return "", errors.WrapTimeoutError("PDF extraction", 0, ctx.Err())
	}

	obj, ok := result.(map[string]any)
	if !ok {
		return "", fmt.Errorf("PDF extraction returned an unexpected result type %T", result)
	}
	var total int
	switch n := obj["total"].(type) {
	case int:
		total = n
	case float64:
		total = int(n)
	}
	rawPages, _ := obj["pages"].([]any)
	pages := make([]string, 0, len(rawPages))
	for _, p := range rawPages {
		s, _ := p.(string)
		pages = append(pages, s)
	}
	if total == 0 {
		total = len(pages)
	}
	text := formatPDFText(pages, total)
	if truncated, _ := obj["truncated"].(bool); truncated {
		slog.Warn("PDF text truncated", "tool", "fetch", "pagesRead", len(pages), "totalPages", total)
		text += "\n\n" + pdfTruncatedNotice(len(pages), total)
	}
	return text, nil
}

// pdfTruncatedNotice ends the text of a PDF whose extraction stopped at the
// character limit in page n of total.
func pdfTruncatedNotice(n, total int) string {
	return fmt.Sprintf("[text truncated in page %d of %d: the extracted text reached the %s limit, so later pages were not read]", n, total, fetchMaxTextDescription)
}

// formatPDFText joins the pages' text, each after its page marker. When no
// page has text it adds noTextLayerNotice after the markers.
func formatPDFText(pages []string, total int) string {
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
	if !hasText {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(noTextLayerNotice)
	}
	return b.String()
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
