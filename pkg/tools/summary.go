// Package tools contains MCP tool implementations for browser automation.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// settleDelay is how long an action tool waits after the action, and after any
// navigation it caused reaches domcontentloaded, before reading the page state.
// Console messages and requests that arrive later show up in the next summary.
// A variable so unit tests can turn it off.
var settleDelay = 150 * time.Millisecond

// maxSummaryEntries caps each list in a state summary.
const maxSummaryEntries = 5

// maxSummaryEntryChars caps each list entry in a state summary.
const maxSummaryEntryChars = 200

// includeSnapshotDescription describes the includeSnapshot argument of the action tools.
func includeSnapshotDescription() string {
	return "When true, append a second content block with the page's ARIA snapshot " +
		"(" + errors.ToolClause("get_accessibility_tree", "the get_accessibility_tree format, ") +
		"with element refs) taken after the action settles, cut to the response budget"
}

// stateSummaryDescription names the fields every state summary has, as
// buildStateSummary sets them. Each interaction tool's description embeds it in
// its first sentence.
const stateSummaryDescription = "a state summary of the page afterwards (url, title, navigated, newConsoleErrors, and failedRequests)"

// openedTabDescription ends the description of every tool that returns a state
// summary, since a tab the action opens changes what later tools act on.
func openedTabDescription() string {
	return "If the action opens a new tab, that tab becomes the active tab that later tools act on, " +
		"and the summary reports its URL as openedTab and its ID as openedTabId, with url and title describing it; " +
		"the previous tab stays open" + errors.ToolClause("tab_switch", ", and tab_switch returns to it") + "."
}

// stateSummary describes the page after an action tool ran.
type stateSummary struct {
	// Action is the tool name.
	Action string `json:"action"`
	// Target is the selector or ref=<ref> acted on, empty for page-level actions.
	Target string `json:"target,omitempty"`
	// URL is the page URL after the action; for navigate, the final URL after redirects.
	URL string `json:"url"`
	// Title is the page title, omitted when it could not be read.
	Title *string `json:"title,omitempty"`
	// OpenedTab is the URL of the tab the action opened, which is now the
	// active tab that URL and Title describe; omitted when no tab opened. It
	// can be about:blank when the tab did not load in time.
	OpenedTab string `json:"openedTab,omitempty"`
	// OpenedTabID is the ID of the tab the action opened, set exactly when
	// OpenedTab is, so tab_switch can return to it or to the tab before it.
	OpenedTabID string `json:"openedTabId,omitempty"`
	// Navigated reports whether the action moved the page to another document or URL.
	Navigated bool `json:"navigated"`
	// HTTPStatus is the response status of the document the navigated page
	// shows, for navigation tools only; omitted when it had no response. Like
	// SuspectedBlock, it describes the page the navigation ran on, not a tab
	// it opened, which URL and Title then describe.
	HTTPStatus *int `json:"httpStatus,omitempty"`
	// SuspectedBlock is a short reason when the navigated page looks like a
	// bot challenge or block page, for navigation tools only; omitted
	// otherwise.
	SuspectedBlock string `json:"suspectedBlock,omitempty"`
	// Challenge classifies the suspected block, set exactly when
	// SuspectedBlock is.
	Challenge *challenge `json:"challenge,omitempty"`
	// ChallengeWaitedMs is how long the navigation tool waited for a
	// challenge to clear, set only when a wait ran.
	ChallengeWaitedMs *int64 `json:"challengeWaitedMs,omitempty"`
	// ChallengeCleared is set when that wait ended with the challenge
	// cleared.
	ChallengeCleared bool `json:"challengeCleared,omitempty"`
	// NewConsoleErrors lists console errors logged since the action started.
	NewConsoleErrors []string `json:"newConsoleErrors"`
	// FailedRequests lists requests since the action started that got status 400
	// or above or no response, without their query strings. Requests the
	// session's blockResources aborted or the URL policy refused, and the
	// websocket and connection entries, are left out.
	FailedRequests []string `json:"failedRequests"`
	// More counts list entries left out by the cap, keyed by list name.
	More map[string]int `json:"more,omitempty"`
}

// actionRecorder captures the page state before an action so the summary after it
// can report what changed.
type actionRecorder struct {
	sess        *session.BrowserSession
	page        playwright.Page
	action      string
	target      string
	urlBefore   string
	consoleMark int
	networkMark int
	waitTimeout time.Duration

	// includeSnapshot appends a snapshot block to the result, cut to budget.
	includeSnapshot bool
	budget          int

	// navigation marks a navigation tool; response is its main document response.
	navigation bool
	response   playwright.Response
	// challengeWait is what the navigation tool's challenge wait did.
	challengeWait challengeWaitResult

	// watch marks the action as running, so a tab it opens becomes active.
	watch *session.TabWatch
	// opened is the tab the action opened, nil when it opened none.
	opened playwright.Page
	// openedID is the ID of opened, empty when it is nil.
	openedID string
}

// startAction records the page state before an action and starts watching for a
// tab the action opens. Call it after validation and before the action runs.
// args supplies includeSnapshot. The watch ends when the summary is built, or
// when ctx is done, so an action that fails cannot leave it running.
func startAction(ctx context.Context, sess *session.BrowserSession, page playwright.Page, action, target string,
	args map[string]any, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) *actionRecorder {
	if timeoutConfig == nil {
		timeoutConfig = DefaultTimeoutConfig()
	}
	includeSnapshot, _ := args["includeSnapshot"].(bool)
	r := &actionRecorder{
		sess:            sess,
		page:            page,
		action:          action,
		target:          target,
		urlBefore:       page.URL(),
		waitTimeout:     timeoutConfig.Element,
		includeSnapshot: includeSnapshot,
		budget:          responseConfig.budget(),
	}
	if sess.ConsoleLogs != nil {
		r.consoleMark = sess.ConsoleLogs.Total()
	}
	if sess.NetworkLogs != nil {
		r.networkMark = sess.NetworkLogs.Total()
	}
	r.watch = sess.WatchTabs(page)
	context.AfterFunc(ctx, func() { sess.EndTabWatch(r.watch) })
	return r
}

// reportedPage is the page the summary describes: the tab the action opened,
// or else the page it acted on.
func (r *actionRecorder) reportedPage() playwright.Page {
	if r.opened != nil {
		return r.opened
	}
	return r.page
}

// navigated records the response of a navigation tool.
func (r *actionRecorder) navigated(resp playwright.Response) {
	r.navigation = true
	r.response = resp
}

// finish waits for the page to settle and returns the action's result: line, then
// a newline and the state summary JSON, as text, with the summary also as
// structured content. With includeSnapshot, a second block holds the snapshot.
func (r *actionRecorder) finish(ctx context.Context, line string) *mcp.CallToolResult {
	summary := r.summarize(ctx)
	var result *mcp.CallToolResult
	if data, err := json.Marshal(summary); err != nil {
		slog.Error("failed to serialize state summary", "action", r.action, "error", err)
		result = mcp.NewToolResultText(line)
	} else {
		result = mcp.NewToolResultStructured(summary, line+"\n"+string(data))
	}
	if r.includeSnapshot {
		result.Content = append(result.Content, r.snapshotBlocks(ctx)...)
	}
	return result
}

// snapshotBlocks takes the post-action snapshot and returns it as a content block
// cut to the budget, followed by a notice block when it was cut. The action has
// already succeeded, so a snapshot failure is reported in the block, not as an
// error result.
func (r *actionRecorder) snapshotBlocks(ctx context.Context) []mcp.Content {
	snapshot, err := takeSnapshot(r.reportedPage(), "", 0, PlaywrightTimeoutFromContext(ctx))
	if err != nil {
		slog.Warn("snapshot after action failed", "action", r.action, "error", err)
		return []mcp.Content{mcp.NewTextContent("[snapshot unavailable: " + errors.FormatErrorForTool(err) + "]")}
	}
	if strings.TrimSpace(snapshot) == "" {
		return []mcp.Content{mcp.NewTextContent("No accessible elements found.")}
	}
	total := utf8.RuneCountInString(snapshot)
	if total <= r.budget {
		return []mcp.Content{mcp.NewTextContent(snapshot)}
	}
	return []mcp.Content{
		mcp.NewTextContent(runeSlice(snapshot, 0, r.budget)),
		mcp.NewTextContent(fmt.Sprintf("[truncated: %d more characters%s]", total-r.budget,
			errors.ToolClause("get_accessibility_tree", fmt.Sprintf("; call get_accessibility_tree with offset=%d", r.budget)))),
	}
}

// summarize waits for the page to settle and builds the state summary. A URL
// change seen before or after the settle window waits for the new document, so a
// navigation that commits during the window is not summarized half-loaded. The
// tab watch ends after the settle window, so a tab the action opened in it
// counts; the summary then waits for that tab's document and describes it. A
// watch the deadline already ended still reports the tab it saw, so a tab that
// became active is never left out of the summary. A navigation tool's summary
// also checks the page for bot-challenge markers, falling back to the last
// conclusive check of a challenge wait that ran when that check fails or reads
// a document still loading.
func (r *actionRecorder) summarize(ctx context.Context) stateSummary {
	waited := false
	if r.page.URL() != r.urlBefore {
		r.waitForDOMContentLoaded(ctx, r.page)
		waited = true
	}
	r.settle(ctx)
	if !waited && r.page.URL() != r.urlBefore {
		r.waitForDOMContentLoaded(ctx, r.page)
	}
	if openedID, opened := r.sess.EndTabWatch(r.watch); opened != nil {
		r.opened, r.openedID = opened, openedID
		r.waitForDOMContentLoaded(ctx, opened)
	}
	summary := buildStateSummary(r)
	if r.navigation {
		block := r.challengeWait.block(func() blockCheck { return checkShownPage(ctx, r.sess, r.page, summary.HTTPStatus) })
		summary.SuspectedBlock, summary.Challenge = block.reason, block.challenge
		summary.ChallengeWaitedMs, summary.ChallengeCleared = r.challengeWait.waitedMs(), r.challengeWait.clearedWith(block)
	}
	return summary
}

// waitForDOMContentLoaded waits for page's document after a URL change or a new
// tab, bounded by the element timeout and the request deadline. A wait that
// fails leaves the summary to report whatever state the page is in.
func (r *actionRecorder) waitForDOMContentLoaded(ctx context.Context, page playwright.Page) {
	timeout := r.waitTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}
	// Under a millisecond would truncate to a Playwright timeout of 0: no timeout.
	if timeout < time.Millisecond {
		return
	}
	err := page.WaitForLoadState(playwright.PageWaitForLoadStateOptions{
		State:   playwright.LoadStateDomcontentloaded,
		Timeout: playwright.Float(float64(timeout.Milliseconds())),
	})
	if err != nil {
		slog.Debug("page did not reach domcontentloaded after action", "action", r.action, "error", err)
	}
}

// settle waits settleDelay, or until the request is cancelled.
func (r *actionRecorder) settle(ctx context.Context) {
	if settleDelay <= 0 {
		return
	}
	timer := time.NewTimer(settleDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

// buildStateSummary reads the page state and the log entries since the action
// started. A title that cannot be read is omitted; it never fails the action.
// When the action opened a tab, URL and Title describe that tab, and Navigated
// still describes the page the action ran on.
func buildStateSummary(r *actionRecorder) stateSummary {
	reported := r.reportedPage()
	summary := stateSummary{
		Action:           r.action,
		Target:           r.target,
		URL:              reported.URL(),
		NewConsoleErrors: []string{},
		FailedRequests:   []string{},
	}
	if r.opened != nil {
		summary.OpenedTab = summary.URL
		summary.OpenedTabID = r.openedID
	}
	if title, err := reported.Title(); err == nil {
		summary.Title = &title
	} else {
		slog.Debug("could not read page title for state summary", "action", r.action, "error", err)
	}

	summary.Navigated = r.page.URL() != r.urlBefore
	if r.navigation {
		if r.response != nil {
			summary.Navigated = true
		}
		summary.HTTPStatus = shownStatus(r.sess, r.page, r.response)
	}

	var consoleErrors []string
	if r.sess.ConsoleLogs != nil {
		for _, entry := range r.sess.ConsoleLogs.Since(r.consoleMark) {
			if entry.Level == session.ConsoleLogLevelError {
				consoleErrors = append(consoleErrors, entry.Text)
			}
		}
	}
	var failed []string
	if r.sess.NetworkLogs != nil {
		for _, entry := range r.sess.NetworkLogs.Since(r.networkMark) {
			if entry.Blocked || entry.ResourceType == session.ResourceTypeWebSocket || entry.ResourceType == session.ResourceTypeConnection {
				// The session asked for this request to be aborted, the URL
				// policy refused its target, or the entry records a channel
				// opened or refused rather than a request's answer.
				continue
			}
			if entry.Status == 0 {
				failed = append(failed, fmt.Sprintf("%s %s (no response)", entry.Method, stripQuery(entry.URL)))
			} else if entry.Status >= 400 {
				failed = append(failed, fmt.Sprintf("%s %s %d", entry.Method, stripQuery(entry.URL), entry.Status))
			}
		}
	}

	summary.NewConsoleErrors = capEntries(consoleErrors, "newConsoleErrors", &summary.More)
	summary.FailedRequests = capEntries(failed, "failedRequests", &summary.More)
	return summary
}

// capEntries keeps the first maxSummaryEntries entries, each cut to
// maxSummaryEntryChars, and records how many were left out under name in more.
func capEntries(entries []string, name string, more *map[string]int) []string {
	kept := make([]string, 0, min(len(entries), maxSummaryEntries))
	for i, entry := range entries {
		if i == maxSummaryEntries {
			if *more == nil {
				*more = map[string]int{}
			}
			(*more)[name] = len(entries) - maxSummaryEntries
			break
		}
		kept = append(kept, cutRunes(entry, maxSummaryEntryChars))
	}
	return kept
}

// stripQuery removes the query string, fragment, and user info from a request
// URL, since they may carry tokens or credentials.
func stripQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			return raw[:i]
		}
		return raw
	}
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	u.User = nil
	return u.String()
}
