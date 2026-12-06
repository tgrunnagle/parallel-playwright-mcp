//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
)

// listedTab is one entry of tab_list's "tabs" array.
type listedTab struct {
	TabID    string `json:"tabId"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	IsActive bool   `json:"isActive"`
}

// switchedTab is the JSON line of a tab_switch result.
type switchedTab struct {
	TabID string `json:"tabId"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// TestMultiTabWorkflow drives one session through several tabs over the
// server: tab_new leaves the active tab alone, tab_switch directs the tools
// that follow, each tab keeps its own document state while the tabs share
// storage, and session_close ends every tab.
func TestMultiTabWorkflow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	client, sessionID := startTabSession(t, ctx)
	fixtures := helpers.NewFixtureServer(t)
	t.Cleanup(fixtures.Close)
	simpleURL := fixtures.URL("simple.html")
	formURL := fixtures.URL("form.html")
	navURL := fixtures.URL("navigation.html")

	// AC1.1: a new session holds one blank, active tab.
	tabs := listTabs(t, ctx, client, sessionID)
	if len(tabs) != 1 || tabs[0].URL != "about:blank" || !tabs[0].IsActive {
		t.Fatalf("tab_list of a new session = %+v, want one active tab at about:blank", tabs)
	}
	first := tabs[0].TabID

	// AC1.2: tab_new with and without a url.
	if err := client.Navigate(ctx, sessionID, simpleURL); err != nil {
		t.Fatalf("navigate to simple.html failed: %v", err)
	}
	formTab, gotURL := tabNew(t, ctx, client, sessionID, formURL)
	if formTab == "" || gotURL != formURL {
		t.Errorf("tab_new with url: tabId = %q, url = %q, want a tabId and url %q", formTab, gotURL, formURL)
	}
	blankTab, gotURL := tabNew(t, ctx, client, sessionID, "")
	if blankTab == "" || blankTab == formTab || gotURL != "about:blank" {
		t.Errorf("tab_new without url: tabId = %q, url = %q, want a tabId other than %q and url about:blank", blankTab, gotURL, formTab)
	}

	// AC1.3: tab_list holds the three tabs in opening order, the first active.
	tabs = listTabs(t, ctx, client, sessionID)
	wantIDs := []string{first, formTab, blankTab}
	wantURLs := []string{simpleURL, formURL, "about:blank"}
	assertTabs(t, "tab_list after two tab_new calls", tabs, wantIDs, wantURLs, first)
	if len(tabs) == 3 && tabs[1].Title != "Form Test Page" {
		t.Errorf("form.html tab title = %q, want %q", tabs[1].Title, "Form Test Page")
	}

	// AC1.4: tools still act on the first tab.
	if got := extractText(t, ctx, client, sessionID); !strings.Contains(got, "Simple Test Page") {
		t.Errorf("extract_text after tab_new = %.200q, want simple.html's text", got)
	}

	// AC2.1: tab_switch makes the form.html tab the one tools act on.
	sw := tabSwitch(t, ctx, client, sessionID, formTab)
	if sw.TabID != formTab || sw.URL != formURL || sw.Title != "Form Test Page" {
		t.Errorf("tab_switch result = %+v, want tabId %q, url %q, title %q", sw, formTab, formURL, "Form Test Page")
	}
	assertTabs(t, "tab_list after tab_switch", listTabs(t, ctx, client, sessionID), wantIDs, wantURLs, formTab)
	if got := extractText(t, ctx, client, sessionID); !strings.Contains(got, "Form Test Page") || strings.Contains(got, "Simple Test Page") {
		t.Errorf("extract_text after tab_switch = %.200q, want form.html's text", got)
	}

	// AC2.2: navigate acts on the tab switched to and leaves the others.
	tabSwitch(t, ctx, client, sessionID, blankTab)
	if err := client.Navigate(ctx, sessionID, navURL); err != nil {
		t.Fatalf("navigate to navigation.html failed: %v", err)
	}
	wantURLs = []string{simpleURL, formURL, navURL}
	assertTabs(t, "tab_list after navigate in the blank tab", listTabs(t, ctx, client, sessionID), wantIDs, wantURLs, blankTab)

	// AC2.3: each tab's form keeps its own #username value.
	secondFormTab, _ := tabNew(t, ctx, client, sessionID, formURL)
	values := map[string]string{formTab: "alice", secondFormTab: "bob"}
	for _, tab := range []string{formTab, secondFormTab} {
		tabSwitch(t, ctx, client, sessionID, tab)
		callTool(t, ctx, client, "fill", map[string]any{"sessionId": sessionID, "selector": "#username", "value": values[tab]})
	}
	for _, tab := range []string{formTab, secondFormTab} {
		tabSwitch(t, ctx, client, sessionID, tab)
		if got := evaluateString(t, ctx, client, sessionID, "document.getElementById('username').value"); got != values[tab] {
			t.Errorf("#username in tab %s = %q, want %q", tab, got, values[tab])
		}
	}

	// AC2.4: tabs of one session share localStorage on one origin.
	evaluate(t, ctx, client, sessionID, "localStorage.setItem('multitab', 'shared-across-tabs')")
	tabSwitch(t, ctx, client, sessionID, first)
	if got := evaluateString(t, ctx, client, sessionID, "localStorage.getItem('multitab')"); got != "shared-across-tabs" {
		t.Errorf("localStorage item read in another tab = %q, want %q", got, "shared-across-tabs")
	}

	// AC2.5: switching to the active tab changes nothing.
	before := listTabs(t, ctx, client, sessionID)
	tabSwitch(t, ctx, client, sessionID, first)
	if after := listTabs(t, ctx, client, sessionID); !slices.Equal(before, after) {
		t.Errorf("tab_list after tab_switch to the active tab = %+v, want %+v", after, before)
	}

	// AC2.6: another session's tabId is not open in this session.
	otherSession, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create second session: %v", err)
	}
	t.Cleanup(func() { closeSessionQuietly(client, otherSession) })
	otherTabs := listTabs(t, ctx, client, otherSession)
	if len(otherTabs) != 1 {
		t.Fatalf("tab_list of the second session = %+v, want one tab", otherTabs)
	}
	text := callToolError(t, ctx, client, "tab_switch", map[string]any{"sessionId": sessionID, "tabId": otherTabs[0].TabID})
	if !strings.HasPrefix(text, "[-32602]") {
		t.Errorf("tab_switch to another session's tab = %q, want an error starting [-32602]", text)
	}
	if active := activeTab(listTabs(t, ctx, client, sessionID)); active != first {
		t.Errorf("active tab after the refused tab_switch = %q, want %q", active, first)
	}

	// AC4.1: session_close ends a session holding several tabs.
	if n := len(listTabs(t, ctx, client, sessionID)); n < 2 {
		t.Fatalf("session holds %d tabs before session_close, want at least 2", n)
	}
	if err := client.CloseSession(ctx, sessionID); err != nil {
		t.Fatalf("session_close failed: %v", err)
	}
	text = callToolError(t, ctx, client, "tab_list", map[string]any{"sessionId": sessionID})
	if !strings.HasPrefix(text, "[-32001]") {
		t.Errorf("tab_list after session_close = %q, want an error starting [-32001]", text)
	}
	if alive, err := client.SessionAlive(ctx, sessionID); err != nil || alive {
		t.Errorf("SessionAlive after session_close = %v, %v; want not found", alive, err)
	}
}

// TestMultiTabClosing checks tab_close over the server: closing an inactive
// tab leaves the active tab alone, closing the active tab makes its opener
// active when one is open and otherwise the most recently opened tab, and the
// last tab cannot be closed.
func TestMultiTabClosing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	client, sessionID := startTabSession(t, ctx)
	fixtures := helpers.NewMultiPageFixtureServer(map[string]string{
		"/a":      `<!DOCTYPE html><html><head><title>Page A</title></head><body><h1>Alpha page</h1></body></html>`,
		"/b":      `<!DOCTYPE html><html><head><title>Page B</title></head><body><h1>Bravo page</h1></body></html>`,
		"/c":      `<!DOCTYPE html><html><head><title>Page C</title></head><body><h1>Charlie page</h1></body></html>`,
		"/index":  `<!DOCTYPE html><html><head><title>Index</title></head><body><a id="filing" href="/filing" target="_blank">10-K filing</a></body></html>`,
		"/filing": `<!DOCTYPE html><html><head><title>Filing</title></head><body><h1>Annual report on Form 10-K</h1></body></html>`,
	})
	t.Cleanup(fixtures.Close)

	if err := client.Navigate(ctx, sessionID, fixtures.URL("/a")); err != nil {
		t.Fatalf("navigate to /a failed: %v", err)
	}
	tabA := activeTab(listTabs(t, ctx, client, sessionID))
	tabB, _ := tabNew(t, ctx, client, sessionID, fixtures.URL("/b"))
	tabC, _ := tabNew(t, ctx, client, sessionID, fixtures.URL("/c"))
	tabD, _ := tabNew(t, ctx, client, sessionID, "")

	// AC3.1: closing an inactive tab leaves the active tab alone.
	closed := tabClose(t, ctx, client, sessionID, tabD)
	assertClosed(t, closed, tabD, 3, "")
	assertTabs(t, "tab_list after closing an inactive tab", listTabs(t, ctx, client, sessionID),
		[]string{tabA, tabB, tabC}, []string{fixtures.URL("/a"), fixtures.URL("/b"), fixtures.URL("/c")}, tabA)

	// AC3.2: closing an active tab_new tab activates the most recently opened tab.
	tabSwitch(t, ctx, client, sessionID, tabB)
	closed = tabClose(t, ctx, client, sessionID, tabB)
	assertClosed(t, closed, tabB, 2, tabC)
	assertTabs(t, "tab_list after closing the active tab_new tab", listTabs(t, ctx, client, sessionID),
		[]string{tabA, tabC}, []string{fixtures.URL("/a"), fixtures.URL("/c")}, tabC)
	if got := extractText(t, ctx, client, sessionID); !strings.Contains(got, "Charlie page") {
		t.Errorf("extract_text after closing the active tab = %.200q, want tab C's text", got)
	}

	// AC3.4: a closed tab cannot be switched to.
	text := callToolError(t, ctx, client, "tab_switch", map[string]any{"sessionId": sessionID, "tabId": tabB})
	if !strings.HasPrefix(text, "[-32602]") {
		t.Errorf("tab_switch to a closed tab = %q, want an error starting [-32602]", text)
	}

	// AC3.3: closing a click-opened active tab activates its opener, not the
	// more recently opened tab.
	opener := tabC
	if err := client.Navigate(ctx, sessionID, fixtures.URL("/index")); err != nil {
		t.Fatalf("navigate to /index failed: %v", err)
	}
	callTool(t, ctx, client, "click", map[string]any{"sessionId": sessionID, "selector": "#filing"})
	tabs := listTabs(t, ctx, client, sessionID)
	opened := activeTab(tabs)
	if opened == "" || opened == opener || len(tabs) != 3 || tabs[2].TabID != opened || tabs[2].URL != fixtures.URL("/filing") {
		t.Fatalf("tab_list after the click = %+v, want a third, active tab at %s", tabs, fixtures.URL("/filing"))
	}
	newer, _ := tabNew(t, ctx, client, sessionID, fixtures.URL("/b"))
	closed = tabClose(t, ctx, client, sessionID, opened)
	assertClosed(t, closed, opened, 3, opener)
	assertTabs(t, "tab_list after closing the click-opened tab", listTabs(t, ctx, client, sessionID),
		[]string{tabA, opener, newer}, []string{fixtures.URL("/a"), fixtures.URL("/index"), fixtures.URL("/b")}, opener)

	// AC3.5: the last open tab cannot be closed.
	tabClose(t, ctx, client, sessionID, newer)
	tabClose(t, ctx, client, sessionID, tabA)
	text = callToolError(t, ctx, client, "tab_close", map[string]any{"sessionId": sessionID, "tabId": opener})
	if !strings.HasPrefix(text, "[-32602]") {
		t.Errorf("tab_close of the last tab = %q, want an error starting [-32602]", text)
	}
	tabs = listTabs(t, ctx, client, sessionID)
	if len(tabs) != 1 || tabs[0].TabID != opener || !tabs[0].IsActive {
		t.Errorf("tab_list after the refused tab_close = %+v, want only tab %s, active", tabs, opener)
	}
}

// startTabSession starts a server and a Chromium session on it, and registers
// cleanups that close the session, the client, and the server even when a
// step fails.
func startTabSession(t *testing.T, ctx context.Context) (*helpers.MCPClient, string) {
	t.Helper()

	server := helpers.NewTestServer(t)
	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start test server: %v", err)
	}
	t.Cleanup(func() { server.Stop() })

	client := helpers.NewMCPClient(server.MCPURL())
	if _, err := client.Initialize(ctx); err != nil {
		t.Fatalf("failed to initialize MCP client: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		client.Close(closeCtx)
	})

	sessionID, err := client.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("failed to create browser session: %v", err)
	}
	t.Cleanup(func() { closeSessionQuietly(client, sessionID) })
	return client, sessionID
}

// closeSessionQuietly closes a session for cleanup, ignoring the error a
// session the test already closed returns.
func closeSessionQuietly(client *helpers.MCPClient, sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client.CloseSession(ctx, sessionID)
}

// callTool calls a tool, fails the test if the call or the tool fails, and
// returns the result's text.
func callTool(t *testing.T, ctx context.Context, client *helpers.MCPClient, name string, args map[string]any) string {
	t.Helper()
	result, err := client.CallTool(ctx, name, args)
	if err != nil {
		t.Fatalf("%s call failed: %v", name, err)
	}
	text := extractTextContent(result)
	if result.IsError {
		t.Fatalf("%s returned error: %s", name, text)
	}
	return text
}

// callToolError calls a tool that must fail and returns its error text.
func callToolError(t *testing.T, ctx context.Context, client *helpers.MCPClient, name string, args map[string]any) string {
	t.Helper()
	result, err := client.CallTool(ctx, name, args)
	if err != nil {
		t.Fatalf("%s call failed: %v", name, err)
	}
	text := extractTextContent(result)
	if !result.IsError {
		t.Fatalf("%s succeeded with %q, want an error", name, text)
	}
	return text
}

// parseJSONLine parses the JSON second line of a result whose first line is a
// sentence, as tab_new, tab_switch, and tab_close return.
func parseJSONLine(t *testing.T, name, text string, v any) {
	t.Helper()
	_, raw, ok := strings.Cut(text, "\n")
	if !ok {
		t.Fatalf("%s result %q has no JSON line", name, text)
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		t.Fatalf("%s JSON line %q: %v", name, raw, err)
	}
}

// listTabs calls tab_list and returns the tabs of its {"tabs": [...]} result.
func listTabs(t *testing.T, ctx context.Context, client *helpers.MCPClient, sessionID string) []listedTab {
	t.Helper()
	text := callTool(t, ctx, client, "tab_list", map[string]any{"sessionId": sessionID})
	var result struct {
		Tabs []listedTab `json:"tabs"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("tab_list result %q is not a {\"tabs\": [...]} object: %v", text, err)
	}
	if result.Tabs == nil {
		t.Fatalf("tab_list result %q has no tabs array", text)
	}
	return result.Tabs
}

// tabNew calls tab_new, loading url when it is not empty, and returns the new
// tab's ID and URL.
func tabNew(t *testing.T, ctx context.Context, client *helpers.MCPClient, sessionID, url string) (string, string) {
	t.Helper()
	args := map[string]any{"sessionId": sessionID}
	if url != "" {
		args["url"] = url
	}
	var result struct {
		TabID string `json:"tabId"`
		URL   string `json:"url"`
	}
	parseJSONLine(t, "tab_new", callTool(t, ctx, client, "tab_new", args), &result)
	return result.TabID, result.URL
}

// tabSwitch calls tab_switch and returns its result.
func tabSwitch(t *testing.T, ctx context.Context, client *helpers.MCPClient, sessionID, tabID string) switchedTab {
	t.Helper()
	var result switchedTab
	text := callTool(t, ctx, client, "tab_switch", map[string]any{"sessionId": sessionID, "tabId": tabID})
	parseJSONLine(t, "tab_switch", text, &result)
	return result
}

// tabClose calls tab_close and returns its JSON line as a map, so a test can
// tell an omitted newActiveTabId from an empty one.
func tabClose(t *testing.T, ctx context.Context, client *helpers.MCPClient, sessionID, tabID string) map[string]any {
	t.Helper()
	var result map[string]any
	text := callTool(t, ctx, client, "tab_close", map[string]any{"sessionId": sessionID, "tabId": tabID})
	parseJSONLine(t, "tab_close", text, &result)
	return result
}

// assertClosed checks a tab_close result. An empty wantNewActive means the
// result must not carry newActiveTabId.
func assertClosed(t *testing.T, got map[string]any, wantClosed string, wantRemaining int, wantNewActive string) {
	t.Helper()
	if got["closedTabId"] != wantClosed {
		t.Errorf("tab_close closedTabId = %v, want %q", got["closedTabId"], wantClosed)
	}
	if remaining, _ := got["remainingTabs"].(float64); int(remaining) != wantRemaining {
		t.Errorf("tab_close remainingTabs = %v, want %d", got["remainingTabs"], wantRemaining)
	}
	newActive, ok := got["newActiveTabId"]
	switch {
	case wantNewActive == "" && ok:
		t.Errorf("tab_close newActiveTabId = %v, want it omitted", newActive)
	case wantNewActive != "" && newActive != wantNewActive:
		t.Errorf("tab_close newActiveTabId = %v, want %q", newActive, wantNewActive)
	}
}

// assertTabs checks that tabs holds wantIDs at wantURLs, in that order, with
// only active marked active.
func assertTabs(t *testing.T, what string, tabs []listedTab, wantIDs, wantURLs []string, active string) {
	t.Helper()
	if len(tabs) != len(wantIDs) {
		t.Errorf("%s = %+v, want %d tabs %v", what, tabs, len(wantIDs), wantIDs)
		return
	}
	for i, tab := range tabs {
		if tab.TabID != wantIDs[i] || tab.URL != wantURLs[i] || tab.IsActive != (tab.TabID == active) {
			t.Errorf("%s[%d] = %+v, want tabId %q, url %q, isActive %v", what, i, tab, wantIDs[i], wantURLs[i], wantIDs[i] == active)
		}
	}
}

// activeTab returns the ID of the tab marked active, or "" when none is.
func activeTab(tabs []listedTab) string {
	for _, tab := range tabs {
		if tab.IsActive {
			return tab.TabID
		}
	}
	return ""
}

// extractText calls extract_text on the session's active tab.
func extractText(t *testing.T, ctx context.Context, client *helpers.MCPClient, sessionID string) string {
	t.Helper()
	return callTool(t, ctx, client, "extract_text", map[string]any{"sessionId": sessionID})
}

// evaluate runs expression in the session's active tab and returns the raw
// JSON result.
func evaluate(t *testing.T, ctx context.Context, client *helpers.MCPClient, sessionID, expression string) string {
	t.Helper()
	return callTool(t, ctx, client, "evaluate", map[string]any{"sessionId": sessionID, "expression": expression})
}

// evaluateString runs an expression that yields a string and returns it.
func evaluateString(t *testing.T, ctx context.Context, client *helpers.MCPClient, sessionID, expression string) string {
	t.Helper()
	raw := evaluate(t, ctx, client, sessionID, expression)
	var s string
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("evaluate %q = %q, want a JSON string: %v", expression, raw, err)
	}
	return s
}
