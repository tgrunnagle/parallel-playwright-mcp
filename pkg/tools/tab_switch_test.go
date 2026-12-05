package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// switchPage is a page tab_switch brings to the front. bringToFront, when
// set, runs in place of the browser call; calls counts the calls.
type switchPage struct {
	*mockPage
	bringToFront func() error
	calls        atomic.Int32
}

func (p *switchPage) BringToFront() error {
	p.calls.Add(1)
	if p.bringToFront != nil {
		return p.bringToFront()
	}
	return nil
}

// newSwitchPage returns a switchPage with a fixed URL and title.
func newSwitchPage(url, title string) *switchPage {
	return &switchPage{mockPage: listPage(url, title)}
}

// switchSession returns a session holding tab-1 (active) and tab-2, and a
// manager that finds it as sess-123.
func switchSession() (*session.BrowserSession, *mockSessionManager, *switchPage, *switchPage) {
	first := newSwitchPage("https://example.com/", "Example Domain")
	second := newSwitchPage("https://example.com/report", "Annual Report")
	sess, mgr := listSession(map[string]playwright.Page{"tab-1": first, "tab-2": second}, "tab-1")
	return sess, mgr, first, second
}

// callTabSwitch runs the tab_switch handler, wrapped as Registry wraps it.
func callTabSwitch(t *testing.T, mgr session.BrowserSessionManager, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	handler := withTimeoutCheck(TabSwitchHandler(mgr, DefaultTimeoutConfig()))
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "tab_switch", Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

// tabSwitchOf decodes a successful result: the confirmation line, then the
// result JSON. raw holds the JSON's fields, to check which are present.
func tabSwitchOf(t *testing.T, result *mcp.CallToolResult) (got TabSwitchResult, raw map[string]any) {
	t.Helper()
	text := extractTextContent(result.Content)
	if result.IsError {
		t.Fatalf("tab_switch failed: %s", text)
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
	if want := "Switched to tab " + got.TabID; line != want {
		t.Errorf("confirmation = %q, want %q", line, want)
	}
	if structured, ok := result.StructuredContent.(TabSwitchResult); !ok || structured != got {
		t.Errorf("StructuredContent = %#v, want %#v", result.StructuredContent, got)
	}
	return got, raw
}

func TestTabSwitchTool(t *testing.T) {
	tool := TabSwitchTool()
	if tool.Name != "tab_switch" {
		t.Errorf("Name = %q, want tab_switch", tool.Name)
	}
	for _, want := range []string{"active tab", "bring it to the front", "tabId", "[-32001]", "[-32602]", "[-32003]", "[-32603]", "leaving the active tab unchanged", "get_accessibility_tree", "ref"} {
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
	required := strings.Join(tool.InputSchema.Required, ",")
	if required != "sessionId,tabId" {
		t.Errorf("Required = %v, want sessionId and tabId", tool.InputSchema.Required)
	}
}

func TestTabSwitchHandlerValidation(t *testing.T) {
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
			sess, mgr, _, second := switchSession()
			lookups := 0
			find := mgr.getSessionFunc
			mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
				lookups++
				return find(id)
			}
			result := callTabSwitch(t, mgr, tt.args)
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.Contains(text, tt.want) {
				t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, tt.want)
			}
			if lookups != 0 {
				t.Errorf("GetSession called %d times for invalid arguments, want 0", lookups)
			}
			if sess.ActiveTabID != "tab-1" || second.calls.Load() != 0 {
				t.Errorf("active tab = %q, BringToFront calls = %d; want tab-1 and 0", sess.ActiveTabID, second.calls.Load())
			}
		})
	}
}

func TestTabSwitchHandlerSessionNotFound(t *testing.T) {
	_, mgr, _, _ := switchSession()
	var gotID string
	find := mgr.getSessionFunc
	mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
		gotID = id
		return find(id)
	}

	result := callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-unknown", "tabId": "tab-2"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32001] Session not found") {
		t.Errorf("result = %q, want [-32001] Session not found", text)
	}
	if gotID != "sess-unknown" {
		t.Errorf("GetSession called with %q, want sess-unknown", gotID)
	}
}

func TestTabSwitchHandlerTabNotFound(t *testing.T) {
	sess, mgr, first, second := switchSession()
	result := callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-9"})
	text := extractTextContent(result.Content)
	for _, want := range []string{"[-32602]", "(parameter: tabId)", `tab "tab-9" is not open in this session`, "tab_list"} {
		if !result.IsError || !strings.Contains(text, want) {
			t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, want)
		}
	}
	if sess.ActiveTabID != "tab-1" {
		t.Errorf("active tab = %q, want tab-1 unchanged", sess.ActiveTabID)
	}
	if n := first.calls.Load() + second.calls.Load(); n != 0 {
		t.Errorf("BringToFront called %d times, want 0", n)
	}
}

func TestTabSwitchHandler(t *testing.T) {
	t.Run("switches to another tab", func(t *testing.T) {
		sess, mgr, first, second := switchSession()
		got, raw := tabSwitchOf(t, callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2"}))
		want := TabSwitchResult{TabID: "tab-2", URL: "https://example.com/report", Title: "Annual Report"}
		if got != want {
			t.Errorf("result = %+v, want %+v", got, want)
		}
		if len(raw) != 3 {
			t.Errorf("result JSON %v, want exactly tabId, url, and title", raw)
		}
		if sess.ActiveTabID != "tab-2" {
			t.Errorf("active tab = %q, want tab-2", sess.ActiveTabID)
		}
		if sess.ActivePage() != playwright.Page(second) {
			t.Error("ActivePage is not tab-2's page")
		}
		if second.calls.Load() != 1 || first.calls.Load() != 0 {
			t.Errorf("BringToFront calls: tab-1 %d, tab-2 %d; want 0 and 1", first.calls.Load(), second.calls.Load())
		}
	})

	t.Run("switches back and forth", func(t *testing.T) {
		sess, mgr, _, _ := switchSession()
		for _, id := range []string{"tab-2", "tab-1", "tab-2"} {
			got, _ := tabSwitchOf(t, callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": id}))
			if got.TabID != id || sess.ActiveTabID != id {
				t.Errorf("after switching to %s: result tab %q, active tab %q", id, got.TabID, sess.ActiveTabID)
			}
		}
	})

	t.Run("switching to the active tab succeeds", func(t *testing.T) {
		sess, mgr, first, _ := switchSession()
		got, _ := tabSwitchOf(t, callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-1"}))
		if got.TabID != "tab-1" || sess.ActiveTabID != "tab-1" {
			t.Errorf("result tab %q, active tab %q; want tab-1", got.TabID, sess.ActiveTabID)
		}
		if first.calls.Load() != 1 {
			t.Errorf("BringToFront called %d times, want 1", first.calls.Load())
		}
	})

	t.Run("title that cannot be read is omitted", func(t *testing.T) {
		broken := &switchPage{mockPage: &mockPage{
			urlFunc:   func() string { return "https://example.com/broken" },
			titleFunc: func() (string, error) { return "", errors.New("target closed") },
		}}
		sess, mgr := listSession(map[string]playwright.Page{"tab-1": newSwitchPage("about:blank", ""), "tab-2": broken}, "tab-1")
		got, raw := tabSwitchOf(t, callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2"}))
		if got != (TabSwitchResult{TabID: "tab-2", URL: "https://example.com/broken"}) {
			t.Errorf("result = %+v", got)
		}
		if _, ok := raw["title"]; ok {
			t.Errorf("result JSON %v has a title, want it omitted", raw)
		}
		if sess.ActiveTabID != "tab-2" {
			t.Errorf("active tab = %q, want tab-2", sess.ActiveTabID)
		}
	})

	t.Run("title the page does not give in time is omitted", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		stuck := &switchPage{mockPage: &mockPage{
			urlFunc: func() string { return "https://example.com/busy" },
			titleFunc: func() (string, error) {
				<-release
				return "late", nil
			},
		}}
		sess, mgr := listSession(map[string]playwright.Page{"tab-1": newSwitchPage("about:blank", ""), "tab-2": stuck}, "tab-1")
		start := time.Now()
		got, _ := tabSwitchOf(t, callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2", "timeout": float64(100)}))
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("tab_switch took %v with a 100ms timeout", elapsed)
		}
		if got != (TabSwitchResult{TabID: "tab-2", URL: "https://example.com/busy"}) {
			t.Errorf("result = %+v", got)
		}
		if sess.ActiveTabID != "tab-2" {
			t.Errorf("active tab = %q, want tab-2", sess.ActiveTabID)
		}
	})
}

func TestTabSwitchHandlerBringToFrontFails(t *testing.T) {
	t.Run("browser error", func(t *testing.T) {
		sess, mgr, _, second := switchSession()
		second.bringToFront = func() error { return errors.New("protocol error: target crashed") }
		result := callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2"})
		text := extractTextContent(result.Content)
		for _, want := range []string{"[-32603]", "tab-2", "target crashed"} {
			if !result.IsError || !strings.Contains(text, want) {
				t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, want)
			}
		}
		if sess.ActiveTabID != "tab-1" {
			t.Errorf("active tab = %q, want tab-1 unchanged", sess.ActiveTabID)
		}
	})

	t.Run("runs out of time", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		sess, mgr, _, second := switchSession()
		second.bringToFront = func() error {
			<-release
			return nil
		}
		start := time.Now()
		result := callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2", "timeout": float64(100)})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("tab_switch took %v with a 100ms timeout", elapsed)
		}
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, switchTabOperation) {
			t.Errorf("result = %q (error %v), want a [-32003] timeout naming %q", text, result.IsError, switchTabOperation)
		}
		if sess.ActiveTabID != "tab-1" {
			t.Errorf("active tab = %q, want tab-1 unchanged", sess.ActiveTabID)
		}
	})

	t.Run("tab closes while switching", func(t *testing.T) {
		sess, mgr, _, second := switchSession()
		second.bringToFront = func() error {
			sess.RemoveTab("tab-2")
			return errors.New("target page, context or browser has been closed")
		}
		result := callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, `tab "tab-2" is not open`) {
			t.Errorf("result = %q (error %v), want a [-32602] tab-not-found error", text, result.IsError)
		}
		if sess.ActiveTabID != "tab-1" {
			t.Errorf("active tab = %q, want tab-1 unchanged", sess.ActiveTabID)
		}
	})

	// The tab closes after it comes to the front, before its info is read.
	t.Run("tab closes after it comes to the front", func(t *testing.T) {
		sess, mgr, _, second := switchSession()
		second.bringToFront = func() error {
			sess.RemoveTab("tab-2")
			return nil
		}
		result := callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Errorf("result = %q (error %v), want a [-32602] tab-not-found error", text, result.IsError)
		}
		if sess.ActiveTabID != "tab-1" {
			t.Errorf("active tab = %q, want tab-1 unchanged", sess.ActiveTabID)
		}
	})
}

// TestTabSwitchHandlerTabClosesDuringInfoRead closes the tab while its title
// is read, after its page was found for the read: SetActiveTab then fails, and
// the call returns tab-not-found with the active tab never moved.
func TestTabSwitchHandlerTabClosesDuringInfoRead(t *testing.T) {
	var sess *session.BrowserSession
	closing := &switchPage{mockPage: &mockPage{
		urlFunc: func() string { return "https://example.com/closing" },
		titleFunc: func() (string, error) {
			sess.RemoveTab("tab-2")
			return "Closing", nil
		},
	}}
	sess, mgr := listSession(map[string]playwright.Page{"tab-1": newSwitchPage("about:blank", ""), "tab-2": closing}, "tab-1")

	result := callTabSwitch(t, mgr, map[string]any{"sessionId": "sess-123", "tabId": "tab-2"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, `tab "tab-2" is not open`) {
		t.Errorf("result = %q (error %v), want a [-32602] tab-not-found error", text, result.IsError)
	}
	if sess.ActiveTabID != "tab-1" {
		t.Errorf("active tab = %q, want tab-1 unchanged", sess.ActiveTabID)
	}
}

// TestTabSwitchHandlerConcurrent switches the same session's tab from many
// calls at once; each succeeds and the session ends on one of the tabs.
func TestTabSwitchHandlerConcurrent(t *testing.T) {
	sess, mgr, _, _ := switchSession()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		id := []string{"tab-1", "tab-2"}[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			handler := withTimeoutCheck(TabSwitchHandler(mgr, DefaultTimeoutConfig()))
			result, err := handler(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: "tab_switch", Arguments: map[string]any{"sessionId": "sess-123", "tabId": id}},
			})
			if err != nil || result.IsError {
				t.Errorf("switch to %s failed: %v %s", id, err, extractTextContent(result.Content))
			}
		}()
	}
	wg.Wait()
	if page := sess.ActivePage(); page == nil {
		t.Errorf("active tab %q has no page", sess.ActiveTabID)
	}
}
