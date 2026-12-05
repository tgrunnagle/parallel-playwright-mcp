package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// listPage is a page tab_list reads, with a fixed URL and title.
func listPage(url, title string) *mockPage {
	return &mockPage{
		urlFunc:   func() string { return url },
		titleFunc: func() (string, error) { return title, nil },
	}
}

// listSession returns a session holding pages, with active as its active tab,
// and a manager that finds it as sess-123.
func listSession(pages map[string]playwright.Page, active string) (*session.BrowserSession, *mockSessionManager) {
	sess := &session.BrowserSession{ID: "sess-123", ActiveTabID: active, Pages: pages}
	mgr := &mockSessionManager{
		getSessionFunc: func(id string) (*session.BrowserSession, bool) {
			if id != sess.ID {
				return nil, false
			}
			return sess, true
		},
	}
	return sess, mgr
}

// callTabList runs the tab_list handler, wrapped as Registry wraps it.
func callTabList(t *testing.T, mgr session.BrowserSessionManager, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	handler := withTimeoutCheck(TabListHandler(mgr, DefaultTimeoutConfig()))
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "tab_list", Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

// tabListResult decodes a successful result's {"tabs": [...]} text, checking
// that it is the only key, that each tab object carries exactly tabId, url,
// title, and isActive, and that the structured content equals the text.
func tabListResult(t *testing.T, result *mcp.CallToolResult) []session.TabInfo {
	t.Helper()
	text := extractTextContent(result.Content)
	if result.IsError {
		t.Fatalf("tab_list failed: %s", text)
	}
	var wrapper map[string][]map[string]any
	if err := json.Unmarshal([]byte(text), &wrapper); err != nil {
		t.Fatalf(`result %q is not {"tabs": [...]}: %v`, text, err)
	}
	raw, ok := wrapper["tabs"]
	if !ok || len(wrapper) != 1 || raw == nil {
		t.Fatalf(`result %q, want only a "tabs" array`, text)
	}
	structured, err := json.Marshal(result.StructuredContent)
	if err != nil || string(structured) != text {
		t.Errorf("StructuredContent = %s (%v), want it equal to the text %s", structured, err, text)
	}
	for _, obj := range raw {
		if len(obj) != 4 {
			t.Errorf("tab object %v has %d fields, want tabId, url, title, isActive", obj, len(obj))
		}
		for _, key := range []string{"tabId", "url", "title", "isActive"} {
			if _, ok := obj[key]; !ok {
				t.Errorf("tab object %v has no %s field", obj, key)
			}
		}
	}
	var got TabListResult
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("result JSON %q: %v", text, err)
	}
	return got.Tabs
}

func TestTabListTool(t *testing.T) {
	tool := TabListTool()
	if tool.Name != "tab_list" {
		t.Errorf("Name = %q, want tab_list", tool.Name)
	}
	titleWait := fmt.Sprintf("within %d seconds, or before the call's timeout", int(tabTitleWait.Seconds()))
	for _, want := range []string{"List the tabs", `{"tabs": [...]}`, "tabId", "isActive", "[-32001]", titleWait} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("Description = %q, want it to contain %q", tool.Description, want)
		}
	}
	props := tool.InputSchema.Properties
	if len(props) != 2 {
		t.Errorf("input schema has properties %v, want only sessionId and timeout", props)
	}
	for _, name := range []string{"sessionId", "timeout"} {
		prop, ok := props[name].(map[string]any)
		if !ok {
			t.Errorf("no %s property in the input schema", name)
			continue
		}
		if desc, _ := prop["description"].(string); desc == "" {
			t.Errorf("%s has no description", name)
		}
	}
	if typ := props["sessionId"].(map[string]any)["type"]; typ != "string" {
		t.Errorf("sessionId type = %v, want string", typ)
	}
	if len(tool.InputSchema.Required) != 1 || tool.InputSchema.Required[0] != "sessionId" {
		t.Errorf("Required = %v, want only sessionId", tool.InputSchema.Required)
	}
}

func TestTabListHandlerValidation(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing sessionId", map[string]any{}, "[-32602] Invalid parameters (parameter: sessionId) (reason: sessionId is required)"},
		{"empty sessionId", map[string]any{"sessionId": ""}, "sessionId is required"},
		{"non-string sessionId", map[string]any{"sessionId": float64(7)}, "sessionId is required"},
		{"timeout out of range", map[string]any{"sessionId": "sess-123", "timeout": float64(0)}, "[-32602]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, mgr := listSession(map[string]playwright.Page{"tab-1": listPage("about:blank", "")}, "tab-1")
			lookups := 0
			find := mgr.getSessionFunc
			mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
				lookups++
				return find(id)
			}
			result := callTabList(t, mgr, tt.args)
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.Contains(text, tt.want) {
				t.Errorf("result = %q (error %v), want an error containing %q", text, result.IsError, tt.want)
			}
			if lookups != 0 {
				t.Errorf("GetSession called %d times for invalid arguments, want 0", lookups)
			}
		})
	}
}

func TestTabListHandlerSessionNotFound(t *testing.T) {
	_, mgr := listSession(map[string]playwright.Page{"tab-1": listPage("about:blank", "")}, "tab-1")
	var gotID string
	find := mgr.getSessionFunc
	mgr.getSessionFunc = func(id string) (*session.BrowserSession, bool) {
		gotID = id
		return find(id)
	}

	result := callTabList(t, mgr, map[string]any{"sessionId": "sess-unknown"})
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32001] Session not found") {
		t.Errorf("result = %q, want [-32001] Session not found", text)
	}
	if gotID != "sess-unknown" {
		t.Errorf("GetSession called with %q, want sess-unknown", gotID)
	}
}

func TestTabListHandler(t *testing.T) {
	failingTitle := &mockPage{
		urlFunc:   func() string { return "https://example.com/broken" },
		titleFunc: func() (string, error) { return "", errors.New("target closed") },
	}
	longURL := "https://example.com/" + strings.Repeat("a", 4000)
	longTitle := strings.Repeat("Title ", 1000)

	tests := []struct {
		name   string
		pages  map[string]playwright.Page
		active string
		want   []session.TabInfo
	}{
		{
			name:  "no tabs",
			pages: map[string]playwright.Page{},
			want:  []session.TabInfo{},
		},
		{
			name:   "single tab",
			pages:  map[string]playwright.Page{"tab-1": listPage("https://example.com/", "Example Domain")},
			active: "tab-1",
			want:   []session.TabInfo{{TabID: "tab-1", URL: "https://example.com/", Title: "Example Domain", IsActive: true}},
		},
		{
			name: "multiple tabs, the second active",
			pages: map[string]playwright.Page{
				"tab-1": listPage("https://example.com/", "Example Domain"),
				"tab-2": listPage("https://github.com/", "GitHub"),
				"tab-3": listPage("about:blank", ""),
			},
			active: "tab-2",
			want: []session.TabInfo{
				{TabID: "tab-1", URL: "https://example.com/", Title: "Example Domain"},
				{TabID: "tab-2", URL: "https://github.com/", Title: "GitHub", IsActive: true},
				{TabID: "tab-3", URL: "about:blank"},
			},
		},
		{
			name:  "no active tab",
			pages: map[string]playwright.Page{"tab-1": listPage("about:blank", "")},
			want:  []session.TabInfo{{TabID: "tab-1", URL: "about:blank"}},
		},
		{
			name: "title that cannot be read",
			pages: map[string]playwright.Page{
				"tab-1": failingTitle,
				"tab-2": listPage("https://example.com/", "Example Domain"),
			},
			active: "tab-1",
			want: []session.TabInfo{
				{TabID: "tab-1", URL: "https://example.com/broken", IsActive: true},
				{TabID: "tab-2", URL: "https://example.com/", Title: "Example Domain"},
			},
		},
		{
			name:   "long URL and title",
			pages:  map[string]playwright.Page{"tab-1": listPage(longURL, longTitle)},
			active: "tab-1",
			want:   []session.TabInfo{{TabID: "tab-1", URL: longURL, Title: longTitle, IsActive: true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, mgr := listSession(tt.pages, tt.active)
			result := callTabList(t, mgr, map[string]any{"sessionId": "sess-123"})
			got := tabListResult(t, result)
			if len(got) != len(tt.want) {
				t.Fatalf("tabs = %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("tab %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestTabListHandlerEmptyIsArray(t *testing.T) {
	_, mgr := listSession(nil, "")
	result := callTabList(t, mgr, map[string]any{"sessionId": "sess-123"})
	if text := extractTextContent(result.Content); result.IsError || text != `{"tabs":[]}` {
		t.Errorf(`result = %q (error %v), want {"tabs":[]}`, text, result.IsError)
	}
	if got := tabListResult(t, result); got == nil || len(got) != 0 {
		t.Errorf("tabs = %#v, want an empty list", got)
	}
}

func TestTabListHandlerManyTabs(t *testing.T) {
	pages := map[string]playwright.Page{}
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("tab-%02d", i)
		pages[id] = listPage("https://example.com/"+id, "Page "+id)
	}
	_, mgr := listSession(pages, "tab-07")
	got := tabListResult(t, callTabList(t, mgr, map[string]any{"sessionId": "sess-123"}))
	if len(got) != 15 {
		t.Fatalf("listed %d tabs, want 15", len(got))
	}
	for i, tab := range got {
		id := fmt.Sprintf("tab-%02d", i+1)
		want := session.TabInfo{TabID: id, URL: "https://example.com/" + id, Title: "Page " + id, IsActive: id == "tab-07"}
		if tab != want {
			t.Errorf("tab %d = %+v, want %+v", i, tab, want)
		}
	}
}

// TestTabListHandlerTitleTimeout checks that a page that does not answer its
// title read leaves the title empty once the call's time runs out, without
// holding up the other tabs or the URL.
func TestTabListHandlerTitleTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	stuck := &mockPage{
		urlFunc: func() string { return "https://example.com/busy" },
		titleFunc: func() (string, error) {
			<-release
			return "late", nil
		},
	}
	_, mgr := listSession(map[string]playwright.Page{
		"tab-1": listPage("https://example.com/", "Example Domain"),
		"tab-2": stuck,
	}, "tab-2")

	start := time.Now()
	got := tabListResult(t, callTabList(t, mgr, map[string]any{"sessionId": "sess-123", "timeout": float64(100)}))
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("tab_list took %v with a 100ms timeout", elapsed)
	}
	want := []session.TabInfo{
		{TabID: "tab-1", URL: "https://example.com/", Title: "Example Domain"},
		{TabID: "tab-2", URL: "https://example.com/busy", IsActive: true},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("tabs = %+v, want %+v", got, want)
	}
}
