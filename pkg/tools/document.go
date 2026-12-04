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
