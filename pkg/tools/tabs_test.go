package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	pkgerrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// tabIDPattern is the form of every generated tab ID.
var tabIDPattern = regexp.MustCompile(`^tab-[0-9a-f]{8}$`)

// tabMockPage is a page tab_new opens. Its URL is about:blank until Goto
// loads one.
type tabMockPage struct {
	mockPage
	mu       sync.Mutex
	current  string
	closed   bool
	closeCh  chan struct{}
	gotoURLs []string
	gotoOpts []playwright.PageGotoOptions
	gotoErr  error
	// gotoResp is the response a successful Goto returns.
	gotoResp playwright.Response
	// gotoHook, when set, runs as Goto starts.
	gotoHook func()
	// gotoDelay makes Goto take that long before it returns.
	gotoDelay time.Duration
	// evaluate, when set, answers Evaluate; otherwise mockPage's does.
	evaluate func(expression string) (any, error)
}

func (p *tabMockPage) Evaluate(expression string, arg ...any) (any, error) {
	if p.evaluate != nil {
		return p.evaluate(expression)
	}
	return p.mockPage.Evaluate(expression, arg...)
}

func newTabMockPage() *tabMockPage {
	return &tabMockPage{current: "about:blank", closeCh: make(chan struct{}, 1)}
}

func (p *tabMockPage) URL() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current
}

func (p *tabMockPage) Goto(url string, opts ...playwright.PageGotoOptions) (playwright.Response, error) {
	if p.gotoHook != nil {
		p.gotoHook()
	}
	time.Sleep(p.gotoDelay)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gotoURLs = append(p.gotoURLs, url)
	if len(opts) > 0 {
		p.gotoOpts = append(p.gotoOpts, opts[0])
	}
	if p.gotoErr != nil {
		return nil, p.gotoErr
	}
	p.current = url + "#loaded"
	return p.gotoResp, nil
}

func (p *tabMockPage) OnClose(func(playwright.Page)) {}

func (p *tabMockPage) IsClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *tabMockPage) Close(...playwright.PageCloseOptions) error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.closeCh <- struct{}{}
	return nil
}

// tabMockContext opens page, or fails with err.
type tabMockContext struct {
	playwright.BrowserContext
	page  playwright.Page
	err   error
	calls int
}

func (c *tabMockContext) NewPage() (playwright.Page, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	return c.page, nil
}

// tabSession returns a session with one active tab on a context that opens
// page, and a manager that finds it as sess-123.
func tabSession(page playwright.Page, newPageErr error) (*session.BrowserSession, *tabMockContext, *mockSessionManager) {
	first := &mockPage{}
	bctx := &tabMockContext{page: page, err: newPageErr}
	sess := &session.BrowserSession{
		ID:          "sess-123",
		Context:     bctx,
		ActiveTabID: "tab-1",
		Pages:       map[string]playwright.Page{"tab-1": first},
	}
	mgr := &mockSessionManager{
		getSessionFunc: func(id string) (*session.BrowserSession, bool) {
			if id != sess.ID {
				return nil, false
			}
			return sess, true
		},
	}
	return sess, bctx, mgr
}

// callTabNew runs the tab_new handler, wrapped as Registry wraps it.
func callTabNew(t *testing.T, mgr session.BrowserSessionManager, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	handler := withTimeoutCheck(TabNewHandler(mgr, DefaultTimeoutConfig(), nil))
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "tab_new", Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

func TestTabNewTool(t *testing.T) {
	tool := TabNewTool()
	if tool.Name != "tab_new" {
		t.Errorf("Name = %q, want tab_new", tool.Name)
	}
	for _, want := range []string{"new tab", "tabId", "[-32001]", "[-32602]", "[-32004]", "[-32003]", "[-32603]", "httpStatus", "suspectedBlock", "tab_switch", "fetch"} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("Description = %q, want it to contain %q", tool.Description, want)
		}
	}
	if n := countSentences(tool.Description); n < 2 || n > 4 {
		t.Errorf("Description is %d sentences, want two to four", n)
	}
	props := tool.InputSchema.Properties
	waitUntil, ok := props["waitUntil"].(map[string]any)
	if !ok {
		t.Fatal("no waitUntil property in the input schema")
	}
	navWaitUntil := NavigateTool().InputSchema.Properties["waitUntil"].(map[string]any)
	if !reflect.DeepEqual(waitUntil, navWaitUntil) {
		t.Errorf("waitUntil = %v, want navigate's %v", waitUntil, navWaitUntil)
	}
	for _, name := range []string{"sessionId", "url", "timeout"} {
		prop, ok := props[name].(map[string]any)
		if !ok {
			t.Errorf("no %s property in the input schema", name)
			continue
		}
		if desc, _ := prop["description"].(string); desc == "" {
			t.Errorf("%s has no description", name)
		}
	}
	if typ := props["url"].(map[string]any)["type"]; typ != "string" {
		t.Errorf("url type = %v, want string", typ)
	}
	if len(tool.InputSchema.Required) != 1 || tool.InputSchema.Required[0] != "sessionId" {
		t.Errorf("Required = %v, want only sessionId", tool.InputSchema.Required)
	}
}

func TestTabNewHandlerValidation(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing sessionId", map[string]any{}, "[-32602] Invalid parameters (parameter: sessionId) (reason: sessionId is required)"},
		{"empty sessionId", map[string]any{"sessionId": ""}, "sessionId is required"},
		{"non-string sessionId", map[string]any{"sessionId": float64(7)}, "sessionId is required"},
		{"non-string url", map[string]any{"sessionId": "sess-123", "url": true}, "[-32602] Invalid parameters (parameter: url) (reason: url must be a string)"},
		{"refused scheme", map[string]any{"sessionId": "sess-123", "url": "file:///etc/passwd"}, "[-32602]"},
		{"timeout out of range", map[string]any{"sessionId": "sess-123", "timeout": float64(0)}, "[-32602]"},
		{"bad waitUntil", map[string]any{"sessionId": "sess-123", "url": "https://example.com/", "waitUntil": "commit"},
			`[-32602] Invalid parameters (parameter: waitUntil) (reason: invalid waitUntil "commit": must be one of load, domcontentloaded, networkidle)`},
		{"bad waitUntil without url", map[string]any{"sessionId": "sess-123", "waitUntil": "commit"}, "[-32602] Invalid parameters (parameter: waitUntil)"},
		{"non-string waitUntil", map[string]any{"sessionId": "sess-123", "waitUntil": float64(1)}, "[-32602] Invalid parameters (parameter: waitUntil)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := newTabMockPage()
			_, bctx, mgr := tabSession(page, nil)
			result := callTabNew(t, mgr, tt.args)
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.Contains(text, tt.want) {
				t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, tt.want)
			}
			if bctx.calls != 0 {
				t.Errorf("NewPage called %d times for invalid arguments, want 0", bctx.calls)
			}
		})
	}
}

func TestTabNewHandlerSessionNotFound(t *testing.T) {
	page := newTabMockPage()
	_, bctx, mgr := tabSession(page, nil)

	var gotID string
	find := mgr.getSessionFunc
	mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
		gotID = id
		return find(id)
	}

	result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-unknown"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32001] Session not found") {
		t.Errorf("result = %q, want [-32001] Session not found", text)
	}
	if gotID != "sess-unknown" {
		t.Errorf("GetSession called with %q, want sess-unknown", gotID)
	}
	if bctx.calls != 0 {
		t.Errorf("NewPage called %d times, want 0", bctx.calls)
	}
}

// tabNewResult decodes a successful result's JSON line, checks it matches the
// structured content, and returns it decoded and as a raw map.
func tabNewResult(t *testing.T, result *mcp.CallToolResult) (TabNewResult, map[string]any) {
	t.Helper()
	text := extractTextContent(result.Content)
	if result.IsError {
		t.Fatalf("tab_new failed: %s", text)
	}
	line, data, ok := strings.Cut(text, "\n")
	if !ok {
		t.Fatalf("result %q has no JSON line", text)
	}
	var got TabNewResult
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatalf("result JSON %q: %v", data, err)
	}
	if line != "Opened tab "+got.TabID {
		t.Errorf("first line = %q, want %q", line, "Opened tab "+got.TabID)
	}
	if structured, ok := result.StructuredContent.(TabNewResult); !ok || !reflect.DeepEqual(structured, got) {
		t.Errorf("StructuredContent = %#v, want %#v", result.StructuredContent, got)
	}
	var raw map[string]any
	_ = json.Unmarshal([]byte(data), &raw)
	if _, ok := raw["tabId"]; !ok {
		t.Errorf("result JSON %s has no tabId field", data)
	}
	return got, raw
}

func TestTabNewHandlerWithoutURL(t *testing.T) {
	page := newTabMockPage()
	sess, bctx, mgr := tabSession(page, nil)

	got, raw := tabNewResult(t, callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": ""}))
	if !tabIDPattern.MatchString(got.TabID) {
		t.Errorf("tabId = %q, want it to match %s", got.TabID, tabIDPattern)
	}
	if got.URL != "about:blank" {
		t.Errorf("url = %q, want about:blank", got.URL)
	}
	for _, key := range []string{"httpStatus", "suspectedBlock"} {
		if _, ok := raw[key]; ok {
			t.Errorf("result %v has %s, want it omitted without a url", raw, key)
		}
	}
	if bctx.calls != 1 {
		t.Errorf("NewPage called %d times, want 1", bctx.calls)
	}
	if len(page.gotoURLs) != 0 {
		t.Errorf("Goto called with %v, want no navigation", page.gotoURLs)
	}
	if tracked, ok := sess.GetPage(got.TabID); !ok || tracked != page {
		t.Errorf("GetPage(%q) = %v, %v; want the new page", got.TabID, tracked, ok)
	}
	if sess.ActiveTabID != "tab-1" {
		t.Errorf("ActiveTabID = %q, want tab-1: the new tab must not become active", sess.ActiveTabID)
	}
}

func TestTabNewHandlerWithURL(t *testing.T) {
	page := newTabMockPage()
	page.gotoResp = &mockResponse{statusFunc: func() int { return 200 }}
	sess, _, mgr := tabSession(page, nil)

	got, raw := tabNewResult(t, callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": "https://example.com/report", "waitUntil": "domcontentloaded"}))
	if len(page.gotoURLs) != 1 || page.gotoURLs[0] != "https://example.com/report" {
		t.Fatalf("Goto calls = %v, want one to https://example.com/report", page.gotoURLs)
	}
	if page.gotoOpts[0].Timeout == nil || *page.gotoOpts[0].Timeout <= 0 {
		t.Errorf("Goto timeout = %v, want the call's remaining time", page.gotoOpts[0].Timeout)
	}
	if ws := page.gotoOpts[0].WaitUntil; ws == nil || *ws != *playwright.WaitUntilStateDomcontentloaded {
		t.Errorf("Goto WaitUntil = %v, want domcontentloaded", ws)
	}
	if got.URL != "https://example.com/report#loaded" {
		t.Errorf("url = %q, want the page's URL after loading", got.URL)
	}
	if got.HTTPStatus == nil || *got.HTTPStatus != 200 {
		t.Errorf("httpStatus = %v, want 200", got.HTTPStatus)
	}
	if _, ok := raw["suspectedBlock"]; ok {
		t.Errorf("result %v has suspectedBlock, want it omitted for an ordinary page", raw)
	}
	if _, ok := sess.GetPage(got.TabID); !ok {
		t.Errorf("tab %q is not tracked", got.TabID)
	}
	if sess.ActiveTabID != "tab-1" {
		t.Errorf("ActiveTabID = %q, want tab-1", sess.ActiveTabID)
	}
}

func TestTabNewHandlerNavigationFailure(t *testing.T) {
	tests := []struct {
		name    string
		gotoErr error
		want    string
	}{
		{"load error", errors.New("net::ERR_NAME_NOT_RESOLVED at https://nowhere.invalid/"), "[-32004]"},
		{"download", errors.New("Download is starting"), "[-32004] Navigation failed"},
		{"timeout", errors.New("Timeout 30000ms exceeded"), "[-32003]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := newTabMockPage()
			page.gotoErr = tt.gotoErr
			sess, _, mgr := tabSession(page, nil)

			result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": "https://nowhere.invalid/"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, tt.want) {
				t.Errorf("result = %q, want an error starting %q", text, tt.want)
			}
			if n := sess.PageCount(); n != 1 {
				t.Errorf("PageCount = %d, want 1: the failed tab must leave the session", n)
			}
			select {
			case <-page.closeCh:
			case <-time.After(2 * time.Second):
				t.Error("the tab whose navigation failed was not closed")
			}
		})
	}
}

// closePanicPage is a tab whose Close panics.
type closePanicPage struct {
	*tabMockPage
}

func (p closePanicPage) Close(...playwright.PageCloseOptions) error {
	panic("close panicked")
}

// TestDiscardNewTabRecoversClosePanic checks discardNewTab's background close
// runs through safeCall: a Close that panics is logged and the goroutine ends
// without taking the process with it.
func TestDiscardNewTabRecoversClosePanic(t *testing.T) {
	var logs syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	page := closePanicPage{newTabMockPage()}
	sess, _, _ := tabSession(page, nil)
	sess.AddPage("tab-2", page)

	discardNewTab(sess, "tab-2", page)
	if n := sess.PageCount(); n != 1 {
		t.Errorf("PageCount = %d, want 1: the tab must leave the session", n)
	}
	// The goroutine's last act is to log the failed close.
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs.String(), "failed to close tab after its load failed") {
		if time.Now().After(deadline) {
			t.Fatalf("the background close did not finish; logs: %s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := logs.String(); !strings.Contains(got, errCallPanicked.Error()) {
		t.Errorf("logs = %s, want the close to fail with errCallPanicked", got)
	}
}

// TestTabNewHandlerNonHTMLDocument loads a page the browser shows as a PDF in
// its viewer: [-32004] naming application/pdf and fetch, and the tab leaves
// the session and closes, as on any other failed load.
func TestTabNewHandlerNonHTMLDocument(t *testing.T) {
	page := newTabMockPage()
	page.evaluate = func(expression string) (any, error) {
		if expression == documentInfoJS {
			return documentInfo(pdfContentType, true), nil
		}
		return map[string]any{"reason": ""}, nil
	}
	sess, _, mgr := tabSession(page, nil)
	before := sess.PageCount()

	result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": "https://example.com/report.pdf"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "application/pdf") || !strings.Contains(text, "fetch") {
		t.Errorf("result = %q, want a [-32004] error naming application/pdf and fetch", text)
	}
	if n := sess.PageCount(); n != before {
		t.Errorf("PageCount = %d, want %d: the PDF tab must leave the session", n, before)
	}
	select {
	case <-page.closeCh:
	case <-time.After(2 * time.Second):
		t.Error("the tab showing a PDF was not closed")
	}
}

// TestTabNewHandlerSuspectedBlock loads a page the block check flags: the
// result carries the reason with the status, and the tab stays open.
func TestTabNewHandlerSuspectedBlock(t *testing.T) {
	page := newTabMockPage()
	page.gotoResp = &mockResponse{statusFunc: func() int { return 403 }}
	page.evaluate = func(expression string) (any, error) {
		if expression == detectSuspectedBlockJS {
			return map[string]any{"reason": "challenge title"}, nil
		}
		return map[string]any{}, nil
	}
	sess, _, mgr := tabSession(page, nil)

	got, _ := tabNewResult(t, callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": "https://example.com/"}))
	if got.SuspectedBlock != "challenge title" {
		t.Errorf("suspectedBlock = %q, want the check's reason", got.SuspectedBlock)
	}
	if got.HTTPStatus == nil || *got.HTTPStatus != 403 {
		t.Errorf("httpStatus = %v, want 403", got.HTTPStatus)
	}
	if _, ok := sess.GetPage(got.TabID); !ok {
		t.Errorf("tab %q is not tracked: a flagged page is returned, not refused", got.TabID)
	}
}

// TestTabNewHandlerDocumentChecksTimeOut stalls each check after the load:
// the call succeeds within about documentCheckTimeout, well before its own
// timeout, a stalled PDF check leaves the tab open, and a stalled block check
// leaves suspectedBlock out while httpStatus is still reported.
func TestTabNewHandlerDocumentChecksTimeOut(t *testing.T) {
	tests := []struct {
		name  string
		stall string
	}{
		{"pdf check", documentInfoJS},
		{"block check", detectSuspectedBlockJS},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			page := newTabMockPage()
			page.gotoResp = &mockResponse{statusFunc: func() int { return 200 }}
			page.evaluate = func(expression string) (any, error) {
				if expression == tt.stall {
					<-release
					return nil, errors.New("page closed")
				}
				if expression == documentInfoJS {
					return documentInfo("text/html", true), nil
				}
				return map[string]any{"reason": ""}, nil
			}
			sess, _, mgr := tabSession(page, nil)

			start := time.Now()
			got, raw := tabNewResult(t, callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": "https://example.com/", "timeout": float64(20000)}))
			if elapsed := time.Since(start); elapsed > 5*documentCheckTimeout {
				t.Errorf("tab_new took %v, want about documentCheckTimeout (%v): the stalled check must be bounded", elapsed, documentCheckTimeout)
			}
			if _, ok := sess.GetPage(got.TabID); !ok {
				t.Errorf("tab %q is not tracked: a check that does not answer leaves the tab open", got.TabID)
			}
			if got.HTTPStatus == nil || *got.HTTPStatus != 200 {
				t.Errorf("httpStatus = %v, want 200", got.HTTPStatus)
			}
			if _, ok := raw["suspectedBlock"]; ok {
				t.Errorf("result %v has suspectedBlock, want it omitted", raw)
			}
		})
	}
}

// TestTabNewHandlerNavigationTimeout runs the call out of time while the tab
// loads: [-32003] naming the navigation, and the tab leaves the session.
func TestTabNewHandlerNavigationTimeout(t *testing.T) {
	page := newTabMockPage()
	page.gotoDelay = 200 * time.Millisecond
	page.gotoErr = errors.New("Timeout 50ms exceeded")
	sess, _, mgr := tabSession(page, nil)

	result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": "https://slow.example/", "timeout": float64(50)})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "navigation to https://slow.example/") {
		t.Errorf("result = %q, want a [-32003] error naming the navigation", text)
	}
	if n := sess.PageCount(); n != 1 {
		t.Errorf("PageCount = %d, want 1: the timed-out tab must leave the session", n)
	}
	select {
	case <-page.closeCh:
	case <-time.After(2 * time.Second):
		t.Error("the tab whose navigation timed out was not closed")
	}
}

// TestTabNewHandlerActiveTabClosesDuringLoad closes the active tab while the
// new tab loads, which makes the new tab active, then fails the load: the
// session must not be left with the removed tab as its active tab.
func TestTabNewHandlerActiveTabClosesDuringLoad(t *testing.T) {
	page := newTabMockPage()
	page.gotoErr = errors.New("net::ERR_CONNECTION_REFUSED at https://nowhere.invalid/")
	sess, _, mgr := tabSession(page, nil)
	var newTabID string
	page.gotoHook = func() {
		sess.RemoveTab("tab-1")
		newTabID = sess.ActiveTabID
	}

	result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "url": "https://nowhere.invalid/"})
	if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32004]") {
		t.Fatalf("result = %q, want [-32004]", text)
	}
	if !tabIDPattern.MatchString(newTabID) {
		t.Fatalf("active tab while loading = %q, want the new tab", newTabID)
	}
	if sess.ActiveTabID == newTabID || sess.ActiveTabID != "" {
		t.Errorf("ActiveTabID = %q after the failed load, want none: no tabs remain", sess.ActiveTabID)
	}
}

func TestTabNewHandlerPageCreationFailure(t *testing.T) {
	sess, _, mgr := tabSession(nil, errors.New("Target page, context or browser has been closed"))

	result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-123"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "has been closed") {
		t.Errorf("result = %q, want a [-32603] error with the browser's reason", text)
	}
	if n := sess.PageCount(); n != 1 {
		t.Errorf("PageCount = %d, want 1", n)
	}
}

func TestTabNewHandlerTabLimit(t *testing.T) {
	page := newTabMockPage()
	sess, bctx, mgr := tabSession(page, nil)
	for i := sess.PageCount(); i < session.MaxTabs; i++ {
		sess.AddPage(fmt.Sprintf("tab-x%d", i), &mockPage{})
	}

	result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-123"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "Tab limit reached") {
		t.Errorf("result = %q, want a [-32603] tab limit error", text)
	}
	if bctx.calls != 0 {
		t.Errorf("NewPage called %d times at the limit, want 0", bctx.calls)
	}
	if !strings.Contains(text, "session_create") {
		t.Errorf("result = %q, want it to suggest session_create", text)
	}

	// A server that does not serve session_create does not name it.
	pkgerrors.SetEnabledTools([]string{"tab_new"})
	t.Cleanup(func() { pkgerrors.SetEnabledTools(nil) })
	result = callTabNew(t, mgr, map[string]any{"sessionId": "sess-123"})
	text = extractTextContent(result.Content)
	if !strings.HasPrefix(text, "[-32603]") || strings.Contains(text, "session_create") {
		t.Errorf("result = %q, want a [-32603] tab limit error that does not name session_create", text)
	}
}

// blockingTabContext never opens its page until release is closed.
type blockingTabContext struct {
	playwright.BrowserContext
	release chan struct{}
	page    playwright.Page
}

func (c *blockingTabContext) NewPage() (playwright.Page, error) {
	<-c.release
	return c.page, nil
}

// TestTabNewHandlerOpenTimeout checks that a browser that does not open the
// page within the call's timeout gets [-32003], and the late page is closed.
func TestTabNewHandlerOpenTimeout(t *testing.T) {
	page := newTabMockPage()
	sess, _, mgr := tabSession(page, nil)
	bctx := &blockingTabContext{release: make(chan struct{}), page: page}
	sess.Context = bctx

	result := callTabNew(t, mgr, map[string]any{"sessionId": "sess-123", "timeout": float64(50)})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, openTabOperation) {
		t.Errorf("result = %q, want a [-32003] error naming %q", text, openTabOperation)
	}

	close(bctx.release)
	select {
	case <-page.closeCh:
	case <-time.After(2 * time.Second):
		t.Error("the page that opened after the timeout was not closed")
	}
	if n := sess.PageCount(); n != 1 {
		t.Errorf("PageCount = %d, want 1", n)
	}
}
