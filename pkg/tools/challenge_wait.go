package tools

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// DefaultChallengeWait is how long the navigation tools wait, unless
// configured or asked otherwise, for a bot challenge that looks like it clears
// on its own, such as Cloudflare's usual 5 to 10 second interstitial.
const DefaultChallengeWait = 15 * time.Second

// challengePollInterval is how often the challenge wait looks for a new
// document. A variable so unit tests can shorten it.
var challengePollInterval = 200 * time.Millisecond

// challengeWaitParam declares the challengeWaitMs argument of navigate,
// go_back, go_forward, reload, and navigate_and_extract_text.
func challengeWaitParam() mcp.ToolOption {
	return mcp.WithNumber("challengeWaitMs",
		mcp.Description(fmt.Sprintf("How long, in milliseconds from 0 to %d, to wait after the load when the page looks like a bot challenge that clears on its own (challenge kind managed or unknown), "+
			"such as an interstitial that reloads into the page asked for: the wait ends when a new document is no longer a challenge, "+
			"when it becomes one that waits for input or refuses, when the page closes, or when the time runs out, which is not an error; "+
			"it shares the call's timeout, and 0 turns it off (default: the server's configured wait, %d unless configured)",
			MaxTimeoutMs, DefaultChallengeWait.Milliseconds())),
		mcp.Min(0),
		mcp.Max(MaxTimeoutMs),
	)
}

// challengeWaitArg reads the optional challengeWaitMs argument: a whole
// number of milliseconds from 0 to MaxTimeoutMs, or, when absent or null, the
// wait responseConfig sets. Any other value is an InvalidParamsError naming
// challengeWaitMs.
func challengeWaitArg(args map[string]any, responseConfig *ResponseConfig) (time.Duration, error) {
	ms, err := rangeIntParam(args, "challengeWaitMs", 0, MaxTimeoutMs)
	if err != nil {
		return 0, err
	}
	if ms == nil {
		return responseConfig.challengeWait(), nil
	}
	return time.Duration(*ms) * time.Millisecond, nil
}

// challengeWaitResult is what the challenge wait did.
type challengeWaitResult struct {
	// ran says a wait ran: the page was a managed or unknown challenge and
	// the wait had time.
	ran bool
	// waited is how long the wait ran.
	waited time.Duration
	// cleared says a check of a new document that had loaded succeeded and
	// found no suspected block.
	cleared bool
	// last is the last conclusive check, which the result reports when a
	// wait ran and the check after it is not conclusive.
	last blockCheck
}

// waitedMs returns how long the wait ran in whole milliseconds, at least 1,
// for the challengeWaitedMs field, or nil when no wait ran.
func (w challengeWaitResult) waitedMs() *int64 {
	if !w.ran {
		return nil
	}
	ms := max(w.waited.Milliseconds(), 1)
	return &ms
}

// block returns the check a result reports: what check returns, run now, or,
// when a wait ran and that check is not conclusive (it failed, or read a
// document still loading), the wait's last conclusive check. With no wait the
// check stands as it is, since a waitUntil short of load reports the page as
// it is.
func (w challengeWaitResult) block(check func() blockCheck) blockCheck {
	if b := check(); conclusive(b) || !w.ran {
		return b
	}
	return w.last
}

// clearedWith reports whether the result can say the challenge cleared: the
// wait cleared it and reported, the check the result reports, found no
// suspected block either, so challengeCleared never sits beside a challenge
// that committed after the wait.
func (w challengeWaitResult) clearedWith(reported blockCheck) bool {
	return w.cleared && reported.reason == ""
}

// waitable reports whether b is a successful check that found a challenge
// that may clear on its own: kind managed or unknown.
func waitable(b blockCheck) bool {
	return !b.failed && b.challenge != nil && (b.challenge.Kind == kindManaged || b.challenge.Kind == kindUnknown)
}

// challengeProbe is what the challenge wait asks of a page.
type challengeProbe struct {
	// mark marks the document the page shows when it has reached load, so a
	// later one can be told from it; a document still loading is left
	// unmarked, for claim to take once it loads.
	mark func(ctx context.Context)
	// claim reports whether the page shows an unmarked document that has
	// reached load, marking it when it does, so each document is claimed
	// once.
	claim func(ctx context.Context) bool
	// check runs the suspected-block check on the document the page shows.
	check func(ctx context.Context) blockCheck
	// closed reports whether the page has closed.
	closed func() bool
}

// claimDocumentJS marks the document the page shows and returns true when it
// was not marked yet and has reached load (readyState complete). When the page
// makes the check throw it returns false, so the thrown value never leaves the
// page.
const claimDocumentJS = `() => {
	try {
		if (document.__playwrightMcpEarlierDocument || document.readyState !== 'complete') return false;
		document.__playwrightMcpEarlierDocument = true;
		return true;
	} catch (e) {
		return false;
	}
}`

// pageChallengeProbe is the challengeProbe for page, whose checks run check.
// Marking and claiming run the same script: a document is marked only once it
// has loaded.
func pageChallengeProbe(page playwright.Page, check func(ctx context.Context) blockCheck) challengeProbe {
	claim := func(ctx context.Context) bool {
		v, err := evaluateWithContext(ctx, page, claimDocumentJS)
		claimed, _ := v.(bool)
		return err == nil && claimed
	}
	return challengeProbe{
		mark:   func(ctx context.Context) { claim(ctx) },
		claim:  claim,
		check:  check,
		closed: page.IsClosed,
	}
}

// conclusive reports whether b can end or carry the challenge wait: a check
// that succeeded on a document that had loaded.
func conclusive(b blockCheck) bool {
	return !b.failed && !b.loading
}

// awaitChallengeClear waits, within ctx and for at most budget, for a
// challenge that may clear on its own to clear. initial is the check of the
// page after its load; a wait runs only when it found a managed or unknown
// challenge. The wait marks the document once it has loaded, checks it again,
// and then waits for the page to commit a new document and reach load, and
// checks that one. A challenge has cleared when a check succeeds on a document
// that has loaded and finds no suspected block; a check that fails or is
// abandoned, or that reads a document still loading, as when the claimed
// document navigated again before its check, is never read as cleared, and the
// wait goes on to the next document. A new document that is still a managed
// or unknown challenge waits for the next one. The wait ends when the
// challenge clears, becomes interactive or block, the page closes, or the
// time runs out, which is not an error: the result keeps the last successful
// check.
func awaitChallengeClear(ctx context.Context, probe challengeProbe, initial blockCheck, budget time.Duration) challengeWaitResult {
	res := challengeWaitResult{last: initial}
	if budget <= 0 || ctx.Err() != nil || !waitable(initial) {
		return res
	}
	waitCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	res.ran = true
	start := time.Now()
	ticker := time.NewTicker(challengePollInterval)
	defer ticker.Stop()

	// A document the page commits after the mark is unmarked, so it is
	// claimed below even when it arrived before this check ran.
	probe.mark(waitCtx)
	check := probe.check(waitCtx)
	for {
		if conclusive(check) {
			res.last = check
			if check.reason == "" {
				res.cleared = true
				break
			}
			if !waitable(check) {
				break
			}
		}
		if !nextDocument(waitCtx, probe, ticker.C) {
			break
		}
		check = probe.check(waitCtx)
	}
	res.waited = time.Since(start)
	return res
}

// nextDocument waits, polling at each tick, until probe claims a new
// document, and returns true; it returns false when ctx ends or the page
// closes first.
func nextDocument(ctx context.Context, probe challengeProbe, tick <-chan time.Time) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-tick:
		}
		if probe.closed() {
			return false
		}
		if probe.claim(ctx) {
			return true
		}
	}
}

// waitForChallengeToClear runs the challenge wait for tool after a
// navigation on page, whose response was resp, for at most wait and within
// ctx, which the caller has already cut by the read reserve. It checks the
// page and, when the page is a managed or unknown challenge, waits as
// awaitChallengeClear does. A wait that ran logs one Debug line at its end.
func waitForChallengeToClear(ctx context.Context, tool string, sess *session.BrowserSession, page playwright.Page, resp playwright.Response, wait time.Duration) challengeWaitResult {
	// navigate_and_extract_text calls this directly, so a wait that is off
	// skips the page check here; awaitChallengeClear's own budget check
	// guards callers that pass it a check of their own.
	if wait <= 0 {
		return challengeWaitResult{}
	}
	check := func(ctx context.Context) blockCheck {
		return checkShownPage(ctx, sess, page, shownStatus(sess, page, resp))
	}
	res := awaitChallengeClear(ctx, pageChallengeProbe(page, check), check(ctx), wait)
	if res.ran {
		slog.Debug("challenge wait ended", "tool", tool, "waitedMs", res.waited.Milliseconds(), "cleared", res.cleared)
	}
	return res
}

// navigationChallengeWait is waitForChallengeToClear for navigate, go_back,
// go_forward, and reload: the wait ends before ctx does by the read reserve,
// so the summary is read within the call's timeout.
func navigationChallengeWait(ctx context.Context, tool string, sess *session.BrowserSession, page playwright.Page, resp playwright.Response, wait time.Duration) challengeWaitResult {
	// A wait that is off needs no read-reserve context.
	if wait <= 0 {
		return challengeWaitResult{}
	}
	waitCtx, cancel := withReadReserve(ctx)
	defer cancel()
	return waitForChallengeToClear(waitCtx, tool, sess, page, resp, wait)
}
