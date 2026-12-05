package tools

import (
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// The server reads pages from Playwright's isolated world: the JavaScript
// world Playwright runs its own page code in, which shares the DOM with the
// page but has its own globals and prototypes, so a page that replaces a
// built-in cannot change what a server script reads. playwright-go's Evaluate
// always runs in the page's world, so the server reaches the isolated world
// through a content-script selector engine, the read engine: the pool
// registers it at start (ReadEngine), and an isolated read is a locator
// ending in readEngineName=<body>, whose text Go reads with TextContent.
//
// The body is base64url(JSON{script, args}). The engine runs the named script
// on the element the selector reached (the document for a page or frame
// locator) and returns one element it created and never attached, whose text
// is the JSON {"value": <the script's result>}, or {"error": <text>} when the
// script threw or the body names no script. It never evaluates its body as
// code, so a caller who names the engine in a selector parameter runs only
// the scripts below. The scripts must be synchronous: a selector engine
// cannot await.
//
// Only evaluate (whose expression must see the page's globals), the scroll
// scripts and pdfExtractJS (asynchronous), and markDocumentJS and
// documentArrivedJS (which a page can forge only to harm its own read) run in
// the page's world; TestServerScriptsRunIsolated keeps that list.

// readEngineName is the name the read engine is registered under.
const readEngineName = "mcp-isolated-read"

// Read script names, the keys of readScripts.
const (
	scriptMarkdown       = "markdown"
	scriptPageHTML       = "pageHTML"
	scriptElementHTML    = "elementHTML"
	scriptLinks          = "links"
	scriptElementInfo    = "elementInfo"
	scriptDescribe       = "describe"
	scriptIsPassword     = "isPassword"
	scriptPasswordValues = "passwordValues"
	scriptSuspectedBlock = "suspectedBlock"
	scriptDocumentInfo   = "documentInfo"
	scriptUserAgent      = "userAgent"
	scriptPageSize       = "pageSize"
)

// readScripts returns the scripts the read engine holds, by name. Each is a
// JavaScript function of (root, args), where root is the element the
// selector reached, or the document.
func readScripts() map[string]string {
	return map[string]string{
		scriptMarkdown:       extractTextAsMarkdownJS,
		scriptPageHTML:       pageHTMLJS,
		scriptElementHTML:    elementHTMLJS,
		scriptLinks:          collectLinksJS,
		scriptElementInfo:    elementInfoJS,
		scriptDescribe:       describeMatchJS,
		scriptIsPassword:     isPasswordJS,
		scriptPasswordValues: passwordValuesJS,
		scriptSuspectedBlock: detectSuspectedBlockJS,
		scriptDocumentInfo:   documentInfoJS,
		scriptUserAgent:      sessionUserAgentJS,
		scriptPageSize:       fullPageSizeJS,
	}
}

// readEngineJS builds the read engine's source: an expression whose value is
// the selector engine object. An error's text is cut to maxThrownChars
// (written in the script as 1000).
func readEngineJS() string {
	var b strings.Builder
	b.WriteString("(() => {\n\tconst scripts = Object.create(null);\n")
	scripts := readScripts()
	for _, name := range slices.Sorted(maps.Keys(scripts)) {
		fmt.Fprintf(&b, "\tscripts[%q] = %s;\n", name, scripts[name])
	}
	b.WriteString(`	const decode = (body) => {
		let b64 = String(body).replace(/-/g, '+').replace(/_/g, '/');
		while (b64.length % 4) b64 += '=';
		const bin = atob(b64);
		const bytes = new Uint8Array(bin.length);
		for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
		return JSON.parse(new TextDecoder().decode(bytes));
	};
	const run = (root, body) => {
		let out;
		try {
			const req = decode(body);
			const name = req && typeof req.script === 'string' ? req.script : '';
			const script = Object.prototype.hasOwnProperty.call(scripts, name) ? scripts[name] : null;
			out = script ? {value: script(root, req.args)} : {error: 'unknown read script'};
		} catch (e) {
			let m = '';
			try {
				m = e instanceof Error ? e.name + ': ' + e.message : String(e);
			} catch (_) {}
			out = {error: String(m).slice(0, 1000)};
		}
		const el = document.createElement('div');
		el.textContent = JSON.stringify(out);
		return el;
	};
	return {
		query(root, body) { return run(root, body); },
		queryAll(root, body) { return [run(root, body)]; },
	};
})()`)
	return b.String()
}

// ReadEngine returns the read engine the browser pool registers when it
// starts.
func ReadEngine() *browser.SelectorEngine {
	return &browser.SelectorEngine{Name: readEngineName, Script: readEngineJS()}
}

// readSelector returns the read engine selector that runs script with args.
func readSelector(script string, args any) string {
	body, err := json.Marshal(struct {
		Script string `json:"script"`
		Args   any    `json:"args"`
	}{script, args})
	if err != nil {
		// args are built by this package from plain values.
		panic(fmt.Sprintf("read script %s: arguments cannot be written as JSON: %v", script, err))
	}
	return readEngineName + "=" + base64.RawURLEncoding.EncodeToString(body)
}

// readEngineResult is the JSON text of the element the read engine returns.
type readEngineResult struct {
	Value json.RawMessage `json:"value"`
	Error *string         `json:"error"`
}

// readErrorResult is the error result for err, an isolated read's failure:
// the [-32003] timeout as it is, and any other failure as [-32603] prefixed by
// what failed.
func readErrorResult(err error, what string) *mcp.CallToolResult {
	if stderrors.As(err, new(*errors.TimeoutError)) {
		return errorResult(err)
	}
	return internalErrorResult("%s: %v", what, err)
}

// readAt returns the locator for a selector chained after where a read
// starts: onPage, onFrame, or onLocator.
type readAt func(selector string) playwright.Locator

// onPage starts a read at page's main frame document.
func onPage(page playwright.Page) readAt {
	return func(selector string) playwright.Locator { return page.Locator(selector) }
}

// onFrame starts a read at frame's document.
func onFrame(frame playwright.Frame) readAt {
	return func(selector string) playwright.Locator { return frame.Locator(selector) }
}

// onLocator starts a read at loc's target, which must be one element.
func onLocator(loc playwright.Locator) readAt {
	return func(selector string) playwright.Locator { return loc.Locator(selector) }
}

// readIsolated runs script with args in the isolated world, on the element at
// reaches or on the document for a page or frame, waiting at most timeout
// milliseconds (nil for Playwright's default), and decodes its result into out
// with encoding/json. It starts no goroutine: the wait is Playwright's own.
// Running out of time is a [-32003] *errors.TimeoutError naming operation; a
// failed call, a script error, or a result that does not decode is a plain
// error, which errorResult reports as [-32603] and a caller may prefix. A
// locator that matches nothing is waited for, so a caller counts it first to
// fail at once with [-32002].
func readIsolated(at readAt, script string, args any, timeout *float64, operation string, out any) error {
	text, err := at(readSelector(script, args)).TextContent(playwright.LocatorTextContentOptions{Timeout: timeout})
	if err != nil {
		if stderrors.Is(err, playwright.ErrTimeout) {
			ms := 0
			if timeout != nil {
				ms = int(*timeout)
			}
			return errors.WrapTimeoutError(operation, ms, err)
		}
		return err
	}
	var res readEngineResult
	if err := json.Unmarshal([]byte(text), &res); err != nil {
		return fmt.Errorf("the read script's result is not JSON: %w", err)
	}
	if res.Error != nil {
		return fmt.Errorf("the read script failed: %s", *res.Error)
	}
	if res.Value == nil {
		return fmt.Errorf("the read script returned no value")
	}
	if err := json.Unmarshal(res.Value, out); err != nil {
		return fmt.Errorf("unexpected result from the read script: %w", err)
	}
	return nil
}
