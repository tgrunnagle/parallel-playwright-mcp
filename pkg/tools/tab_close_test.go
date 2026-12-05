package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// closeTabPage is a page tab_close closes. close, when set, runs in place of
// the browser call; a page whose close fails stays open.
type closeTabPage struct {
	*switchPage
	close  func() error
	mu     sync.Mutex
	closed bool
}

func (p *closeTabPage) Close(...playwright.PageCloseOptions) error {
	var err error
	if p.close != nil {
		err = p.close()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		p.closed = true
	}
	return err
}

func (p *closeTabPage) IsClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// closeSession returns a session holding tab-1 (active), tab-2, and tab-3,
// opened in that order, and a manager that finds it as sess-123.
func closeSession(t *testing.T) (*session.BrowserSession, *mockSessionManager, map[string]*closeTabPage) {
	t.Helper()
	sess, mgr := listSession(nil, "")
	pages := map[string]*closeTabPage{}
	for _, id := range []string{"tab-1", "tab-2", "tab-3"} {
		pages[id] = &closeTabPage{switchPage: newSwitchPage("https://example.com/"+id, id)}
		sess.AddPage(id, pages[id])
	}
	sess.ActiveTabID = "tab-1"
	return sess, mgr, pages
}

// callTabClose runs the tab_close handler, wrapped as Registry wraps it.
func callTabClose(t *testing.T, mgr session.BrowserSessionManager, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	handler := withTimeoutCheck(TabCloseHandler(mgr, DefaultTimeoutConfig()))
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "tab_close", Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

// tabCloseOf decodes a successful result: the confirmation line, then the
// result JSON. raw holds the JSON's fields, to check which are present.
func tabCloseOf(t *testing.T, result *mcp.CallToolResult) (got TabCloseResult, raw map[string]any) {
	t.Helper()
	text := extractTextContent(result.Content)
	if result.IsError {
		t.Fatalf("tab_close failed: %s", text)
	}
	line, data, ok := strings.Cut(text, "\n")
	if !ok {
		t.Fatalf("result %q has no JSON after the confirmation line", text)
	}
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatalf("result JSON %q: %v", data, err)
	}
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		t.Fatalf("result JSON %q: %v", data, err)
	}
	if want := "Closed tab " + got.ClosedTabID; line != want {
		t.Errorf("confirmation = %q, want %q", line, want)
	}
	if structured, ok := result.StructuredContent.(TabCloseResult); !ok || structured != got {
		t.Errorf("StructuredContent = %#v, want %#v", result.StructuredContent, got)
	}
	return got, raw
}

func TestTabCloseTool(t *testing.T) {
	tool := TabCloseTool()
	if tool.Name != "tab_close" {
		t.Errorf("Name = %q, want tab_close", tool.Name)
	}
	for _, want := range []string{"Close a tab", "closedTabId", "remainingTabs", "newActiveTabId", "last open tab", "[-32001]", "[-32602]", "[-32003]", "[-32603]", "get_accessibility_tree", "ref"} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("Description = %q, want it to contain %q", tool.Description, want)
		}
	}
	props := tool.InputSchema.Properties
	if len(props) != 3 {
		t.Errorf("input schema has properties %v, want sessionId, tabId, and timeout", props)
	}
	for _, name := range []string{"sessionId", "tabId", "timeout"} {
		prop, ok := props[name].(map[string]any)
		if !ok {
			t.Errorf("no %s property in the input schema", name)
			continue
		}
		if desc, _ := prop["description"].(string); desc == "" {
			t.Errorf("%s has no description", name)
		}
	}
	for _, name := range []string{"sessionId", "tabId"} {
		if typ := props[name].(map[string]any)["type"]; typ != "string" {
			t.Errorf("%s type = %v, want string", name, typ)
		}
	}
	if required := strings.Join(tool.InputSchema.Required, ","); required != "sessionId,tabId" {
		t.Errorf("Required = %v, want sessionId and tabId", tool.InputSchema.Required)
	}
}

func TestTabCloseHandlerValidation(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing sessionId", map[string]any{"tabId": "tab-2"}, "[-32602] Invalid parameters (parameter: sessionId) (reason: sessionId is required)"},
		{"empty sessionId", map[string]any{"sessionId": "", "tabId": "tab-2"}, "sessionId is required"},
		{"non-string sessionId", map[string]any{"sessionId": float64(7), "tabId": "tab-2"}, "sessionId is required"},
		{"missing tabId", map[string]any{"sessionId": "sess-123"}, "[-32602] Invalid parameters (parameter: tabId) (reason: tabId is required)"},
		{"empty tabId", map[string]any{"sessionId": "sess-123", "tabId": ""}, "tabId is required"},
		{"non-string tabId", map[string]any{"sessionId": "sess-123", "tabId": float64(2)}, "tabId is required"},
		{"timeout out of range", map[string]any{"sessionId": "sess-123", "tabId": "tab-2", "timeout": float64(0)}, "[-32602]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess, mgr, pages := closeSession(t)
			lookups := 0
			find := mgr.getSessionFunc
			mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
				lookups++
				return find(id)
			}
			result := callTabClose(t, mgr, tt.args)
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.Contains(text, tt.want) {
				t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, tt.want)
			}
			if lookups != 0 {
				t.Errorf("GetSession called %d times for invalid arguments, want 0", lookups)
			}
			if sess.PageCount() != 3 || pages["tab-2"].IsClosed() {
				t.Error("an invalid call closed a tab")
			}
		})
	}
}

func TestTabCloseHandlerSessionNotFound(t *testing.T) {
	_, mgr, _ := closeSession(t)
	var gotID string
	find := mgr.getSessionFunc
	mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
		gotID = id
		return find(id)
	}
	result := callTabClose(t, mgr, map[string]any{"sessionId": "sess-unknown", "tabId": "tab-2"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32001] Session not found") {
		t.Errorf("result = %q, want [-32001] Session not found", text)
	}
	if gotID != "sess-unknown" {
		t.Errorf("GetSession called with %q, want sess-unknown", gotID)
	}
}

func TestTabCloseHandlerTabNotFound(t *testing.T) {
	sess, mgr, _ := closeSession(t)
	result := callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-9"})
	text := extractTextContent(result.Content)
	for _, want := range []string{"[-32602]", "(parameter: tabId)", `tab "tab-9" is not open in this session`, "tab_list"} {
		if !result.IsError || !strings.Contains(text, want) {
			t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, want)
		}
	}
	if sess.PageCount() != 3 || sess.ActiveTabID != "tab-1" {
		t.Errorf("PageCount = %d, active tab %q; want 3 and tab-1", sess.PageCount(), sess.ActiveTabID)
	}
}

func TestTabCloseHandlerLastTab(t *testing.T) {
	sess, mgr := listSession(nil, "")
	page := &closeTabPage{switchPage: newSwitchPage("https://example.com/", "Example")}
	sess.AddPage("tab-1", page)
	sess.ActiveTabID = "tab-1"

	result := callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-1"})
	text := extractTextContent(result.Content)
	for _, want := range []string{"[-32602]", "(parameter: tabId)", `tab "tab-1" is the session's last open tab`, "session_close"} {
		if !result.IsError || !strings.Contains(text, want) {
			t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, want)
		}
	}
	if page.IsClosed() || sess.PageCount() != 1 || sess.ActiveTabID != "tab-1" {
		t.Error("refusing to close the last tab changed the session")
	}
}

func TestTabCloseHandler(t *testing.T) {
	t.Run("inactive tab", func(t *testing.T) {
		sess, mgr, pages := closeSession(t)
		got, raw := tabCloseOf(t, callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2"}))
		if want := (TabCloseResult{ClosedTabID: "tab-2", RemainingTabs: 2}); got != want {
			t.Errorf("result = %+v, want %+v", got, want)
		}
		if _, ok := raw["newActiveTabId"]; ok {
			t.Errorf("result JSON %v has newActiveTabId for an inactive tab", raw)
		}
		if !pages["tab-2"].IsClosed() {
			t.Error("the page was not closed")
		}
		if _, ok := sess.GetPage("tab-2"); ok {
			t.Error("the closed tab is still tracked")
		}
		if sess.ActiveTabID != "tab-1" {
			t.Errorf("active tab = %q, want tab-1 unchanged", sess.ActiveTabID)
		}
		var fronted int32
		for _, p := range pages {
			fronted += p.calls.Load()
		}
		if fronted != 0 {
			t.Errorf("BringToFront called %d times, want 0", fronted)
		}
	})

	t.Run("active tab", func(t *testing.T) {
		sess, mgr, pages := closeSession(t)
		got, _ := tabCloseOf(t, callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-1"}))
		if want := (TabCloseResult{ClosedTabID: "tab-1", NewActiveTabID: "tab-3", RemainingTabs: 2}); got != want {
			t.Errorf("result = %+v, want %+v", got, want)
		}
		if sess.ActiveTabID != "tab-3" {
			t.Errorf("active tab = %q, want tab-3, the most recently opened", sess.ActiveTabID)
		}
		if n := pages["tab-3"].calls.Load(); n != 1 {
			t.Errorf("BringToFront on the new active tab called %d times, want 1", n)
		}
		tabs := sess.ListPages(context.Background(), time.Second)
		if len(tabs) != 2 || tabs[0].TabID != "tab-2" || tabs[1].TabID != "tab-3" || !tabs[1].IsActive {
			t.Errorf("ListPages = %+v, want tab-2 then tab-3, active", tabs)
		}
	})

	t.Run("bring to front fails", func(t *testing.T) {
		sess, mgr, pages := closeSession(t)
		pages["tab-3"].bringToFront = func() error { return errors.New("protocol error") }
		got, _ := tabCloseOf(t, callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-1"}))
		if got.NewActiveTabID != "tab-3" || sess.ActiveTabID != "tab-3" {
			t.Errorf("result = %+v, active tab %q; want tab-3 active despite the failure", got, sess.ActiveTabID)
		}
	})

	t.Run("bring to front runs out of time", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		sess, mgr, pages := closeSession(t)
		pages["tab-3"].bringToFront = func() error {
			<-release
			return nil
		}
		start := time.Now()
		got, _ := tabCloseOf(t, callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-1", "timeout": float64(100)}))
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("tab_close took %v with a 100ms timeout", elapsed)
		}
		if got.NewActiveTabID != "tab-3" || sess.ActiveTabID != "tab-3" {
			t.Errorf("result = %+v, active tab %q; want tab-3", got, sess.ActiveTabID)
		}
	})
}

func TestTabCloseHandlerCloseFails(t *testing.T) {
	t.Run("browser error", func(t *testing.T) {
		sess, mgr, pages := closeSession(t)
		pages["tab-1"].close = func() error { return errors.New("protocol error: target crashed") }
		result := callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-1"})
		text := extractTextContent(result.Content)
		for _, want := range []string{"[-32603]", "tab-1", "target crashed"} {
			if !result.IsError || !strings.Contains(text, want) {
				t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, want)
			}
		}
		if _, ok := sess.GetPage("tab-1"); !ok || sess.ActiveTabID != "tab-1" {
			t.Error("a tab that failed to close left the session or stopped being active")
		}
	})

	t.Run("runs out of time", func(t *testing.T) {
		release := make(chan struct{})
		sess, mgr, pages := closeSession(t)
		pages["tab-2"].close = func() error {
			<-release
			return nil
		}
		start := time.Now()
		result := callTabClose(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2", "timeout": float64(100)})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("tab_close took %v with a 100ms timeout", elapsed)
		}
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, closeTabOperation) {
			t.Errorf("result = %q (error %v), want a [-32003] timeout naming %q", text, result.IsError, closeTabOperation)
		}
		if _, ok := sess.GetPage("tab-2"); !ok {
			t.Error("the tab left the session before its close finished")
		}

		// The close finishes in the background and the tab leaves then.
		close(release)
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, ok := sess.GetPage("tab-2"); !ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the tab is still tracked after its close finished")
			}
			time.Sleep(time.Millisecond)
		}
	})
}

// TestBringActiveTabToFrontTabGone covers a new active tab that closes before
// tab_close brings it to the front: nothing is called and nothing fails.
func TestBringActiveTabToFrontTabGone(t *testing.T) {
	sess, _, pages := closeSession(t)
	sess.RemoveTab("tab-3")
	bringActiveTabToFront(context.Background(), sess, "tab-3")
	if n := pages["tab-3"].calls.Load(); n != 0 {
		t.Errorf("BringToFront called %d times on a tab that left the session, want 0", n)
	}
}
