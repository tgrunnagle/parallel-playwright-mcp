package tools

import (
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// readReserveMax caps the part of navigate_and_extract_text's timeout that is
// kept for reading the page.
const readReserveMax = 5 * time.Second

// withReadReserve returns a context that ends before ctx does, by the smaller
// of readReserveMax and a quarter of the time ctx has left.
// navigate_and_extract_text navigates and waits for content under it, so the
// time between its end and ctx's is kept for reading the page, and the call
// never runs past its timeout. A ctx with no deadline keeps no reserve.
func withReadReserve(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	reserve := min(readReserveMax, time.Until(deadline)/4)
	return context.WithDeadline(ctx, deadline.Add(-reserve))
}

// waitForContent waits, within waitCtx, until an element matching selector is
// visible on page; any visible match satisfies it. When waitCtx has already
// ended, as after a load that timed out, it checks once. It returns nil once
// the element is visible. Running out of time returns [-32003] naming the
// selector, which adds that the page looks like a bot challenge when
// detectSuspectedBlock, run within readCtx, says so; a malformed selector
// returns [-32602].
func waitForContent(waitCtx, readCtx context.Context, sess *session.BrowserSession, page playwright.Page, resp playwright.Response, selector string) *mcp.CallToolResult {
	locator := page.Locator(selector).Filter(playwright.LocatorFilterOptions{Visible: playwright.Bool(true)}).First()
	timeoutMs := 0
	waited := waitCtx.Err() == nil
	var err error
	if waited {
		pwTimeout := PlaywrightTimeoutFromContext(waitCtx)
		if pwTimeout != nil {
			timeoutMs = int(*pwTimeout)
		}
		err = locator.WaitFor(playwright.LocatorWaitForOptions{
			State:   playwright.WaitForSelectorStateVisible,
			Timeout: pwTimeout,
		})
	} else {
		var visible bool
		if visible, err = locator.IsVisible(); err == nil && !visible {
			err = playwright.ErrTimeout
		}
	}
	if err == nil {
		return nil
	}

	// A wait that outlived waitCtx timed out whatever Playwright reported.
	timedOut := stderrors.Is(err, playwright.ErrTimeout) || (waited && waitCtx.Err() != nil)
	if !timedOut {
		if paramErr := selectorSyntaxError(err, selector); paramErr != nil {
			paramErr.Param = "waitForSelector"
			return errorResult(paramErr)
		}
		slog.Error("waiting for content failed", "selector", selector, "error", err)
		return internalErrorResult("Failed to wait for selector %s: %v", selector, err)
	}

	operation := fmt.Sprintf("waiting for selector %s to be visible", selector)
	if suspected := detectSuspectedBlock(readCtx, page, shownStatus(sess, page, resp)); suspected != "" {
		operation += "; the page looks like a bot challenge (" + suspected + ")"
	}
	slog.Error("waiting for content timed out", "selector", selector, "error", err)
	return errorResult(errors.WrapTimeoutError(operation, timeoutMs, err))
}

// pdfContentType is the content type of a PDF, which a browser with a PDF
// viewer shows as a page with no text to read.
const pdfContentType = "application/pdf"

// documentInfoJS reads whether the shown document has a body element and its
// content type, and returns them through the bounded return, cut to the
// transit cap it receives as its argument: '1' or '0' for the body, then the
// content type. A document the browser does not render as HTML, such as XML
// in Firefox, has no body. It is a read script (readScripts).
var documentInfoJS = boundedScript("(root, cap)", "(document.body ? '1' : '0') + (document.contentType || '')")

// readDocumentInfo runs documentInfoJS on page from the isolated world within
// ctx and returns the document's content type and whether it has a body.
func readDocumentInfo(ctx context.Context, page playwright.Page) (contentType string, hasBody bool, err error) {
	var v string
	if err := readIsolated(onPage(page), scriptDocumentInfo, minTransitCap, PlaywrightTimeoutFromContext(ctx), "reading the document type", &v); err != nil {
		return "", false, err
	}
	info, _, err := decodeBounded(v)
	if err != nil {
		if stderrors.Is(err, errPageAltered) {
			slog.Warn("the page altered the functions the server reads results with", "check", "document type", "url", page.URL())
		}
		return "", false, err
	}
	if info == "" || (info[0] != '0' && info[0] != '1') {
		return "", false, fmt.Errorf("unexpected document info %.20q", info)
	}
	return info[1:], info[0] == '1', nil
}

// nonHTMLDocumentResult returns the [-32004] error pointing to fetch when page
// shows a document the browser tools cannot read: a PDF, or, when needBody is
// set, any document with no body element. JSON and plain text, which the
// browser wraps in a body, pass. It returns false when the document passes, and
// when the check fails or ctx ends first, so the page is read as before. A page
// that altered the built-ins the check reads its result with gets the
// [-32603] errPageAltered error.
func nonHTMLDocumentResult(ctx context.Context, page playwright.Page, needBody bool) (*mcp.CallToolResult, bool) {
	contentType, hasBody, err := readDocumentInfo(ctx, page)
	if stderrors.Is(err, errPageAltered) {
		return errorResult(err), true
	}
	if err != nil {
		slog.Debug("document type check failed", "error", err)
		return nil, false
	}
	if contentType != pdfContentType && (!needBody || hasBody) {
		return nil, false
	}

	reason := "the document is not an HTML page"
	if contentType != "" {
		reason = fmt.Sprintf("the document is %s, not an HTML page", contentType)
	}
	reason += errors.ToolClause("fetch", "; use fetch to read it")
	url := page.URL()
	slog.Warn("document is not an HTML page", "url", url, "contentType", contentType)
	return errorResult(errors.NewNavigationError(url, reason)), true
}

// nonHTMLBodyResult is nonHTMLDocumentResult for the text tools, which read
// the body when args give no selector: a PDF or a document with no body is
// pointed to fetch. A selector names what to read, so it skips the check.
func nonHTMLBodyResult(ctx context.Context, page playwright.Page, args map[string]any) (*mcp.CallToolResult, bool) {
	if _, selectorGiven := args["selector"].(string); selectorGiven {
		return nil, false
	}
	return nonHTMLDocumentResult(ctx, page, true)
}

// markDocumentJS marks the document the page shows and returns true. A
// document a later navigation brings does not carry the mark. When the page
// makes the mark throw it returns false, so the thrown value never leaves the
// page.
const markDocumentJS = `() => {
	try {
		document.__playwrightMcpEarlierDocument = true;
		return true;
	} catch (e) {
		return false;
	}
}`

// documentArrivedJS reports whether the page shows an unmarked document that
// has a body element. When the page makes the check throw it returns false,
// so the thrown value never leaves the page.
const documentArrivedJS = `() => {
	try {
		return !document.__playwrightMcpEarlierDocument && !!document.body;
	} catch (e) {
		return false;
	}
}`

// documentCheckTimeout bounds each of navigate's document checks: the mark
// before its navigation, so a page that does not answer delays the navigation
// by at most this, and the check after a timeout of whether the new document
// arrived, which navigate keeps no reserve for, so it runs past the call's
// deadline by at most this.
const documentCheckTimeout = time.Second

// markShownDocument marks the document page shows before a navigation, so
// that documentArrived can tell it from the document the navigation brings. It
// reports whether the mark was set; a failure is logged and reported as false.
func markShownDocument(ctx context.Context, page playwright.Page) bool {
	v, err := evaluateWithContext(ctx, page, markDocumentJS)
	if err != nil {
		slog.Debug("could not mark the shown document", "error", err)
		return false
	}
	if v == false {
		slog.Debug("could not mark the shown document: the page threw")
		return false
	}
	return true
}

// documentArrived reports whether a navigation that timed out waiting for its
// load event has brought a document that can be read: page shows a different
// document than the one markShownDocument marked, and that document has a
// body. A tab still on its earlier page, or on an empty new tab, has not. A
// check that fails, or that ctx ends first, reports false.
func documentArrived(ctx context.Context, page playwright.Page) bool {
	v, err := evaluateWithContext(ctx, page, documentArrivedJS)
	if err != nil {
		slog.Debug("document arrival check failed", "error", err)
		return false
	}
	arrived, _ := v.(bool)
	return arrived
}

// markBeforeNavigation marks the document page shows, as markShownDocument
// does, before navigate, go_back, go_forward, or reload navigates, so a
// timeout can tell whether the navigation brought a new document. A page that
// does not answer delays the navigation by at most documentCheckTimeout, and
// is left unmarked.
func markBeforeNavigation(ctx context.Context, page playwright.Page) bool {
	markCtx, cancel := context.WithTimeout(ctx, documentCheckTimeout)
	defer cancel()
	return markShownDocument(markCtx, page)
}

// navigationTimeout returns the Playwright timeout for a navigation that
// follows markBeforeNavigation: what is left of ctx's timeout, or timeout when
// it is set and smaller, so the navigation gets what the mark left even when
// the caller set a timeout.
func navigationTimeout(ctx context.Context, timeout *float64) *float64 {
	if remaining := PlaywrightTimeoutFromContext(ctx); remaining != nil && (timeout == nil || *remaining < *timeout) {
		return remaining
	}
	return timeout
}

// navigationErrorResult returns the result for a navigation by navigate,
// go_back, go_forward, or reload that failed with err. Running out of time,
// by the call's deadline or Playwright's timeout, returns [-32003] naming
// operation, with the readable-page hint when marked is set and the new
// document arrived (addReadableHint). Any other failure, such as a download,
// is classified by logNavigationError, as for the other navigation tools. The
// one log line goes to log, which names the tool and session.
func navigationErrorResult(ctx context.Context, log *slog.Logger, page playwright.Page, marked bool, operation, target string, err error) *mcp.CallToolResult {
	if ctxErr := HandleContextError(ctx, operation); ctxErr != nil {
		log.Error("navigation context error", "operation", operation, "error", ctxErr)
		var timeoutErr *errors.TimeoutError
		if stderrors.As(ctxErr, &timeoutErr) {
			addReadableHint(ctx, page, marked, timeoutErr)
		}
		return errorResult(ctxErr)
	}
	// A download error never reads as a timeout, so checking for a timeout
	// before logNavigationError checks for a download keeps navigate's order.
	if isTimeoutError(err) {
		log.Error("navigation timeout", "operation", operation, "error", err)
		timeoutErr := errors.WrapTimeoutError(operation, 0, err)
		addReadableHint(ctx, page, marked, timeoutErr)
		return errorResult(timeoutErr)
	}
	return logNavigationError(log, err, target)
}

// addReadableHint sets the hint of timeoutErr, a navigation timeout, to say
// the page can be read as it is when marked is set and the new document
// arrived. The check runs for at most documentCheckTimeout, even when ctx has
// ended.
func addReadableHint(ctx context.Context, page playwright.Page, marked bool, timeoutErr *errors.TimeoutError) {
	if !marked {
		return
	}
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), documentCheckTimeout)
	defer cancel()
	if documentArrived(checkCtx, page) {
		timeoutErr.Hint = errors.LoadTimedOutReadableSuggestion()
	}
}
