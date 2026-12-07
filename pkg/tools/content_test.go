package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// textBlocks returns the text of every text content block in a result.
func textBlocks(t *testing.T, result *mcp.CallToolResult) []string {
	t.Helper()
	var out []string
	for _, c := range result.Content {
		tc, ok := mcp.AsTextContent(c)
		if !ok {
			t.Fatalf("content block %T is not text", c)
		}
		out = append(out, tc.Text)
	}
	return out
}

func TestTruncateContent(t *testing.T) {
	tests := []struct {
		name       string
		content    string
		offset     int
		maxChars   int
		wantPage   string
		wantNotice string
	}{
		{
			name:     "within budget is unchanged with no notice",
			content:  "hello world",
			maxChars: 100,
			wantPage: "hello world",
		},
		{
			name:     "exactly at budget is unchanged",
			content:  "hello",
			maxChars: 5,
			wantPage: "hello",
		},
		{
			name:     "empty content is unchanged",
			content:  "",
			maxChars: 5,
			wantPage: "",
		},
		{
			name:       "over budget is cut with continuation notice",
			content:    "abcdefghij",
			maxChars:   4,
			wantPage:   "abcd",
			wantNotice: "[truncated: 6 more characters; call again with offset=4]",
		},
		{
			name:       "middle slice",
			content:    "abcdefghij",
			offset:     4,
			maxChars:   4,
			wantPage:   "efgh",
			wantNotice: "[truncated: 2 more characters; call again with offset=8]",
		},
		{
			name:       "last slice reports end of content",
			content:    "abcdefghij",
			offset:     8,
			maxChars:   4,
			wantPage:   "ij",
			wantNotice: "[end of content: 10 characters]",
		},
		{
			name:       "offset at end returns empty page",
			content:    "abcdefghij",
			offset:     10,
			maxChars:   4,
			wantPage:   "",
			wantNotice: "[end of content: 10 characters]",
		},
		{
			name:       "offset past end returns empty page",
			content:    "abcdefghij",
			offset:     50,
			maxChars:   4,
			wantPage:   "",
			wantNotice: "[end of content: 10 characters]",
		},
		{
			name:       "counts runes, not bytes",
			content:    "héllo wörld ✓",
			maxChars:   5,
			wantPage:   "héllo",
			wantNotice: "[truncated: 8 more characters; call again with offset=5]",
		},
		{
			name:       "rune offset into multibyte text",
			content:    "日本語のテキスト",
			offset:     3,
			maxChars:   2,
			wantPage:   "のテ",
			wantNotice: "[truncated: 3 more characters; call again with offset=5]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, notice := truncateContent(tt.content, tt.offset, tt.maxChars)
			if page != tt.wantPage {
				t.Errorf("page = %q, want %q", page, tt.wantPage)
			}
			if notice != tt.wantNotice {
				t.Errorf("notice = %q, want %q", notice, tt.wantNotice)
			}

			blocks := textBlocks(t, textPageResult(tt.content, tt.offset, tt.maxChars))
			if tt.wantNotice == "" {
				if len(blocks) != 1 {
					t.Fatalf("got %d blocks, want 1", len(blocks))
				}
			} else if len(blocks) != 2 || blocks[1] != tt.wantNotice {
				t.Fatalf("blocks = %q, want page and notice %q", blocks, tt.wantNotice)
			}
		})
	}

	t.Run("successive slices reassemble the content", func(t *testing.T) {
		content := strings.Repeat("áb✓", 37)
		var got strings.Builder
		offset := 0
		for i := 0; i < 100; i++ {
			page, notice := truncateContent(content, offset, 10)
			got.WriteString(page)
			if strings.HasPrefix(notice, "[end of content") {
				break
			}
			offset += utf8.RuneCountInString(page)
		}
		if got.String() != content {
			t.Errorf("reassembled content differs:\n%q\n%q", got.String(), content)
		}
	})
}

type pageItem struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

func makePageItems(n int) []pageItem {
	items := make([]pageItem, n)
	for i := range items {
		items[i] = pageItem{ID: i, Text: "item"}
	}
	return items
}

// decodePage decodes the item array and metadata of a paginateItems result.
func decodePage(t *testing.T, result *mcp.CallToolResult) ([]pageItem, listPageMeta) {
	t.Helper()
	blocks := textBlocks(t, result)
	if len(blocks) != 2 {
		t.Fatalf("got %d blocks, want 2", len(blocks))
	}
	var items []pageItem
	if err := json.Unmarshal([]byte(blocks[0]), &items); err != nil {
		t.Fatalf("first block is not a JSON array: %v\n%s", err, blocks[0])
	}
	var meta listPageMeta
	if err := json.Unmarshal([]byte(blocks[1]), &meta); err != nil {
		t.Fatalf("second block is not metadata: %v\n%s", err, blocks[1])
	}
	return items, meta
}

func TestPaginateItems(t *testing.T) {
	t.Run("first page with more", func(t *testing.T) {
		result, err := paginateItems(makePageItems(120), 0, 50, DefaultMaxResponseChars, false)
		if err != nil {
			t.Fatal(err)
		}
		items, meta := decodePage(t, result)
		if len(items) != 50 || items[0].ID != 0 || items[49].ID != 49 {
			t.Errorf("got %d items from %d", len(items), items[0].ID)
		}
		want := listPageMeta{Total: 120, Offset: 0, Returned: 50, HasMore: true}
		if meta != want {
			t.Errorf("meta = %+v, want %+v", meta, want)
		}
	})

	t.Run("last page", func(t *testing.T) {
		result, err := paginateItems(makePageItems(120), 100, 50, DefaultMaxResponseChars, false)
		if err != nil {
			t.Fatal(err)
		}
		items, meta := decodePage(t, result)
		if len(items) != 20 || items[0].ID != 100 {
			t.Errorf("got %d items", len(items))
		}
		want := listPageMeta{Total: 120, Offset: 100, Returned: 20, HasMore: false}
		if meta != want {
			t.Errorf("meta = %+v, want %+v", meta, want)
		}
	})

	t.Run("offset past end is empty", func(t *testing.T) {
		result, err := paginateItems(makePageItems(3), 10, 50, DefaultMaxResponseChars, false)
		if err != nil {
			t.Fatal(err)
		}
		blocks := textBlocks(t, result)
		if blocks[0] != "[]" {
			t.Errorf("first block = %q, want []", blocks[0])
		}
		_, meta := decodePage(t, result)
		if meta != (listPageMeta{Total: 3, Offset: 10, Returned: 0, HasMore: false}) {
			t.Errorf("meta = %+v", meta)
		}
	})

	t.Run("empty list", func(t *testing.T) {
		result, err := paginateItems([]pageItem{}, 0, 50, DefaultMaxResponseChars, false)
		if err != nil {
			t.Fatal(err)
		}
		if blocks := textBlocks(t, result); blocks[0] != "[]" {
			t.Errorf("first block = %q, want []", blocks[0])
		}
	})

	t.Run("reverse emits page in reverse selection order", func(t *testing.T) {
		result, err := paginateItems(makePageItems(5), 1, 3, DefaultMaxResponseChars, true)
		if err != nil {
			t.Fatal(err)
		}
		items, _ := decodePage(t, result)
		if len(items) != 3 || items[0].ID != 3 || items[2].ID != 1 {
			t.Errorf("items = %+v, want ids 3,2,1", items)
		}
	})

	t.Run("drops trailing whole items over budget", func(t *testing.T) {
		items := makePageItems(10)
		one, _ := json.Marshal(items[0]) // {"id":0,"text":"item"}
		budget := 2 + 3*len(one) + 2     // room for 3 items and 2 commas
		result, err := paginateItems(items, 0, 10, budget, false)
		if err != nil {
			t.Fatal(err)
		}
		got, meta := decodePage(t, result)
		if len(got) != 3 || meta.Returned != 3 || !meta.HasMore {
			t.Errorf("got %d items, meta %+v; want 3 with more", len(got), meta)
		}
		if n := utf8.RuneCountInString(textBlocks(t, result)[0]); n > budget {
			t.Errorf("first block is %d runes, budget %d", n, budget)
		}
	})

	t.Run("reverse keeps the items nearest the offset when dropping", func(t *testing.T) {
		items := makePageItems(10)
		one, _ := json.Marshal(items[0])
		budget := 2 + 2*len(one) + 1
		result, err := paginateItems(items, 0, 10, budget, true)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := decodePage(t, result)
		if len(got) != 2 || got[0].ID != 1 || got[1].ID != 0 {
			t.Errorf("items = %+v, want ids 1,0", got)
		}
	})

	t.Run("oversized item is returned alone with strings cut", func(t *testing.T) {
		items := []pageItem{
			{ID: 0, Text: strings.Repeat("x", 500)},
			{ID: 1, Text: "next"},
		}
		budget := 100
		result, err := paginateItems(items, 0, 50, budget, false)
		if err != nil {
			t.Fatal(err)
		}
		got, meta := decodePage(t, result)
		if meta.Returned != 1 || len(got) != 1 || got[0].ID != 0 {
			t.Fatalf("got %+v meta %+v, want only item 0", got, meta)
		}
		if !meta.HasMore {
			t.Error("hasMore = false, want true")
		}
		if !strings.HasSuffix(got[0].Text, "…") || len(got[0].Text) >= 500 {
			t.Errorf("text was not cut: %d bytes", len(got[0].Text))
		}
		if n := utf8.RuneCountInString(textBlocks(t, result)[0]); n > budget {
			t.Errorf("first block is %d runes, budget %d", n, budget)
		}

		// The next offset reaches the following item.
		next, err := paginateItems(items, meta.Offset+meta.Returned, 50, budget, false)
		if err != nil {
			t.Fatal(err)
		}
		got, meta = decodePage(t, next)
		if len(got) != 1 || got[0].ID != 1 || meta.HasMore {
			t.Errorf("next page = %+v meta %+v, want item 1 and no more", got, meta)
		}
	})

	t.Run("oversized item with escaped and multibyte strings fits", func(t *testing.T) {
		items := []map[string]any{{
			"a": strings.Repeat("<é>", 300),
			"b": strings.Repeat("✓", 300),
			"n": 12345,
		}}
		budget := 120
		result, err := paginateItems(items, 0, 50, budget, false)
		if err != nil {
			t.Fatal(err)
		}
		first := textBlocks(t, result)[0]
		if n := utf8.RuneCountInString(first); n > budget {
			t.Errorf("first block is %d runes, budget %d: %s", n, budget, first)
		}
		var decoded []map[string]any
		if err := json.Unmarshal([]byte(first), &decoded); err != nil {
			t.Fatalf("cut item is not valid JSON: %v", err)
		}
		if decoded[0]["n"] != float64(12345) {
			t.Errorf("non-string field changed: %v", decoded[0]["n"])
		}
	})

	t.Run("escaped string keeps the prefix that fits", func(t *testing.T) {
		// Each "<" serializes as a six-rune escape, so the item is about 6000 runes.
		items := []map[string]string{{"t": strings.Repeat("<", 1000)}}
		budget := 4000
		result, err := paginateItems(items, 0, 50, budget, false)
		if err != nil {
			t.Fatal(err)
		}
		first := textBlocks(t, result)[0]
		if n := utf8.RuneCountInString(first); n > budget {
			t.Errorf("first block is %d runes, budget %d", n, budget)
		}
		var decoded []map[string]string
		if err := json.Unmarshal([]byte(first), &decoded); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		cut := decoded[0]["t"]
		if !strings.HasSuffix(cut, "…") || utf8.RuneCountInString(cut) < 600 {
			t.Errorf("cut field = %d runes, want a prefix of at least 600 ending in …", utf8.RuneCountInString(cut))
		}
	})

	t.Run("item that does not fit with strings emptied becomes a placeholder", func(t *testing.T) {
		attrs := make(map[string]string, 5000)
		for i := 0; i < 5000; i++ {
			attrs[fmt.Sprintf("data-attribute-%04d", i)] = "v"
		}
		items := []map[string]any{{"tag": "div", "attributes": attrs}}
		budget := 500
		start := time.Now()
		result, err := paginateItems(items, 0, 50, budget, false)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("cutting took %v", elapsed)
		}
		first := textBlocks(t, result)[0]
		if n := utf8.RuneCountInString(first); n > budget {
			t.Errorf("first block is %d runes, budget %d", n, budget)
		}
		if first != "["+truncatedItem+"]" {
			t.Errorf("first block = %s, want the truncated placeholder", first)
		}
	})

	t.Run("oversized bare string item is cut", func(t *testing.T) {
		items := []string{strings.Repeat("z", 200)}
		result, err := paginateItems(items, 0, 50, 50, false)
		if err != nil {
			t.Fatal(err)
		}
		first := textBlocks(t, result)[0]
		var decoded []string
		if err := json.Unmarshal([]byte(first), &decoded); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if utf8.RuneCountInString(first) > 50 || len(decoded) != 1 {
			t.Errorf("first block = %q", first)
		}
	})
}

func TestCutItemToBudget(t *testing.T) {
	attrs := make(map[string]string, 200)
	for i := 0; i < 200; i++ {
		attrs[fmt.Sprintf("data-attribute-%03d", i)] = "value"
	}
	raw, err := json.Marshal(map[string]any{"tag": "div", "attributes": attrs})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		budget int
		want   string
	}{
		{budget: 0, want: "null"},
		{budget: 3, want: "null"},
		{budget: 4, want: "null"},
		{budget: 10, want: "null"},
		{budget: 17, want: "null"},
		{budget: 18, want: truncatedItem},
		{budget: 500, want: truncatedItem},
	} {
		t.Run(fmt.Sprintf("budget %d", tc.budget), func(t *testing.T) {
			out, err := cutItemToBudget(raw, tc.budget)
			if err != nil {
				t.Fatal(err)
			}
			if !json.Valid(out) {
				t.Fatalf("output is not valid JSON: %s", out)
			}
			if string(out) != tc.want {
				t.Errorf("output = %s, want %s", out, tc.want)
			}
			// Every budget that can hold null is met.
			if n := utf8.RuneCount(out); tc.budget >= 4 && n > tc.budget {
				t.Errorf("output is %d runes, budget %d", n, tc.budget)
			}
		})
	}
}

// TestRangeIntParam checks that rangeIntParam leaves an absent or null argument
// unset, accepts whole numbers at both ends of the range, and refuses anything
// else with a reason naming the parameter and the range.
func TestRangeIntParam(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		want int // 0 when the argument stays unset
	}{
		{"absent", map[string]any{}, 0},
		{"null", map[string]any{"n": nil}, 0},
		{"minimum", map[string]any{"n": float64(1)}, 1},
		{"maximum", map[string]any{"n": float64(3)}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rangeIntParam(tc.args, "n", 1, 3)
			if err != nil {
				t.Fatalf("rangeIntParam(%v) error = %v", tc.args, err)
			}
			if (got == nil) != (tc.want == 0) || (got != nil && *got != tc.want) {
				t.Errorf("rangeIntParam(%v) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
	for _, raw := range []any{float64(0), float64(4), 1.5, "2", true} {
		t.Run(fmt.Sprintf("refuses %#v", raw), func(t *testing.T) {
			got, err := rangeIntParam(map[string]any{"n": raw}, "n", 1, 3)
			if err == nil {
				t.Fatalf("rangeIntParam(%#v) = %v, want an error", raw, *got)
			}
			if !strings.Contains(err.Error(), "n must be a whole number from 1 to 3") {
				t.Errorf("rangeIntParam(%#v) error = %q, want it to name n and the range", raw, err)
			}
		})
	}
}

func TestPageParams(t *testing.T) {
	t.Run("text defaults to budget and offset 0", func(t *testing.T) {
		maxChars, offset, err := textPageParams(map[string]any{}, 1000)
		if err != nil || maxChars != 1000 || offset != 0 {
			t.Errorf("got %d, %d, %v", maxChars, offset, err)
		}
	})

	t.Run("maxChars above budget is clamped", func(t *testing.T) {
		maxChars, _, err := textPageParams(map[string]any{"maxChars": float64(5000)}, 1000)
		if err != nil || maxChars != 1000 {
			t.Errorf("got %d, %v", maxChars, err)
		}
	})

	t.Run("huge maxChars is clamped", func(t *testing.T) {
		const budget = 1000
		clamp := []struct {
			name     string
			maxChars float64
			want     int
		}{
			{"at the budget", budget, budget},
			{"one above the budget", budget + 1, budget},
			{"above int32", math.MaxInt32 + 1, budget},
			{"huge", 99999999999, budget},
		}
		for _, tc := range clamp {
			t.Run(tc.name, func(t *testing.T) {
				maxChars, _, err := textPageParams(map[string]any{"maxChars": tc.maxChars}, budget)
				if err != nil || maxChars != tc.want {
					t.Errorf("maxChars %v: got %d, %v; want %d", tc.maxChars, maxChars, err, tc.want)
				}
			})
		}

		t.Run("huge non-integer is rejected", func(t *testing.T) {
			if _, _, err := textPageParams(map[string]any{"maxChars": 99999999999.5}, budget); err == nil {
				t.Error("maxChars 99999999999.5: got no error, want an invalid parameter error")
			}
		})
	})

	t.Run("list defaults to 50 and offset 0", func(t *testing.T) {
		limit, offset, err := listPageParams(map[string]any{})
		if err != nil || limit != 50 || offset != 0 {
			t.Errorf("got %d, %d, %v", limit, offset, err)
		}
	})

	invalid := []struct {
		name  string
		args  map[string]any
		param string
		list  bool
	}{
		{"negative maxChars", map[string]any{"maxChars": float64(-1)}, "maxChars", false},
		{"zero maxChars", map[string]any{"maxChars": float64(0)}, "maxChars", false},
		{"fractional maxChars", map[string]any{"maxChars": 1.5}, "maxChars", false},
		{"string maxChars", map[string]any{"maxChars": "10"}, "maxChars", false},
		{"negative offset", map[string]any{"offset": float64(-3)}, "offset", false},
		{"negative list offset", map[string]any{"offset": float64(-3)}, "offset", true},
		{"zero limit", map[string]any{"limit": float64(0)}, "limit", true},
		{"negative limit", map[string]any{"limit": float64(-10)}, "limit", true},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			if tt.list {
				_, _, err = listPageParams(tt.args)
			} else {
				_, _, err = textPageParams(tt.args, 1000)
			}
			if err == nil {
				t.Fatal("expected error")
			}
			text := extractTextContent(errorResult(err).Content)
			if !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "(parameter: "+tt.param+")") {
				t.Errorf("error = %q, want [-32602] naming %s", text, tt.param)
			}
		})
	}
}

// mockContentPage is a playwright.Page whose Evaluate returns canned values. Any
// other method panics through the nil embedded interface, so a test fails loudly
// if a handler touches the page in an unexpected way.
type mockContentPage struct {
	playwright.Page
	evaluateFunc func(expression string, arg ...any) (any, error)
	evaluated    int
	// url and title are what URL and Title return; titleErr makes Title fail.
	url      string
	title    string
	titleErr error
}

func (m *mockContentPage) URL() string { return m.url }

// Frames returns no frames, so the challenge widget scan finds none.
func (m *mockContentPage) Frames() []playwright.Frame { return nil }

func (m *mockContentPage) Title() (string, error) { return m.title, m.titleErr }

func (m *mockContentPage) Evaluate(expression string, arg ...any) (any, error) {
	m.evaluated++
	if m.evaluateFunc == nil {
		panic("mockContentPage.Evaluate called without evaluateFunc")
	}
	return m.evaluateFunc(expression, arg...)
}

// Locator matches one element, whose Evaluate is the page's, so the text tools,
// which evaluate on the element they extract from, see the canned values too.
func (m *mockContentPage) Locator(selector string, options ...playwright.PageLocatorOptions) playwright.Locator {
	return &mockLocator{
		countFunc: one,
		elementHandleFunc: func() (playwright.ElementHandle, error) {
			return &mockContentElement{page: m}, nil
		},
	}
}

// mockContentElement is the element a mockContentPage's locator matches.
type mockContentElement struct {
	playwright.ElementHandle
	page *mockContentPage
}

func (e *mockContentElement) Evaluate(expression string, arg ...any) (any, error) {
	return e.page.Evaluate(expression, arg...)
}

func (e *mockContentElement) Dispose() error { return nil }

// sessionWithPage returns a session manager whose only session has page active.
func sessionWithPage(page playwright.Page) *mockSessionManager {
	return &mockSessionManager{
		getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
			return &session.BrowserSession{
				ID:          "sess-test",
				Pages:       map[string]playwright.Page{"tab-1": page},
				ActiveTabID: "tab-1",
			}, true
		},
	}
}

// callTool invokes a handler with the given arguments and returns its result.
func callTool(t *testing.T, handler server.ToolHandlerFunc, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := handler(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: name, Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if result == nil {
		t.Fatal("handler returned nil result")
	}
	return result
}

// testExtractTextPagination covers maxChars/offset validation, clamping, and
// slicing for extract_text. It runs as a subtest of TestExtractTextHandler.
func testExtractTextPagination(t *testing.T) {
	longText := strings.Repeat("0123456789", 30) // 300 runes

	for _, tc := range []struct {
		name  string
		args  map[string]any
		param string
	}{
		{"negative maxChars", map[string]any{"maxChars": float64(-1)}, "maxChars"},
		{"negative offset", map[string]any{"offset": float64(-5)}, "offset"},
	} {
		t.Run(tc.name+" is rejected before the page is touched", func(t *testing.T) {
			page := &mockContentPage{}
			getSessionCalled := false
			mgr := &mockSessionManager{
				getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
					getSessionCalled = true
					return &session.BrowserSession{
						ID:          "sess-test",
						Pages:       map[string]playwright.Page{"tab-1": page},
						ActiveTabID: "tab-1",
					}, true
				},
			}
			args := map[string]any{"sessionId": "sess-test"}
			for k, v := range tc.args {
				args[k] = v
			}
			result := callTool(t, ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig()), "extract_text", args)
			if !result.IsError {
				t.Fatal("expected error result")
			}
			text := extractTextContent(result.Content)
			if !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, tc.param) {
				t.Errorf("error = %q, want [-32602] naming %s", text, tc.param)
			}
			if page.evaluated != 0 || getSessionCalled {
				t.Error("page or session was touched before validation")
			}
		})
	}

	t.Run("maxChars above the budget is clamped to the budget", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: textEval(longText, false)}
		handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 100})
		result := callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test", "maxChars": float64(5000)})
		blocks := textBlocks(t, result)
		if len(blocks) != 3 {
			t.Fatalf("got %d blocks, want content, notice, and source block", len(blocks))
		}
		if n := utf8.RuneCountInString(blocks[0]); n != 100 {
			t.Errorf("first block is %d runes, want 100 (the budget)", n)
		}
		if blocks[1] != "[truncated: 200 more characters; call again with offset=100]" {
			t.Errorf("notice = %q", blocks[1])
		}
	})

	t.Run("offset returns the next slice", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: textEval(longText, false)}
		handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test", "maxChars": float64(100), "offset": float64(250)})
		blocks := textBlocks(t, result)
		if blocks[0] != longText[250:] || blocks[1] != "[end of content: 300 characters]" {
			t.Errorf("blocks = %q", blocks)
		}
	})

	t.Run("text within budget is one block plus the source block", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return boundedText("short text"), nil }}
		handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), nil)
		result := callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test"})
		blocks := textBlocks(t, result)
		if len(blocks) != 2 || blocks[0] != "short text" {
			t.Fatalf("blocks = %q, want the text and the source block", blocks)
		}
		src := decodeSourceBlock(t, blocks[1])
		if src.TotalChars != len("short text") || src.ContentHash != contentHash("short text") {
			t.Errorf("source block = %+v", src)
		}
	})

	t.Run("empty page still ends with the source block", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return boundedText("  "), nil }, url: "https://example.com/empty"}
		handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		blocks := textBlocks(t, callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test"}))
		if len(blocks) != 2 || blocks[0] != "No visible text found on the page." {
			t.Fatalf("blocks = %q", blocks)
		}
		if src := decodeSourceBlock(t, blocks[1]); src.URL != "https://example.com/empty" || src.TotalChars != 0 {
			t.Errorf("source block = %+v", src)
		}
	})

	t.Run("empty selector match names the element", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return boundedText(""), nil }}
		handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		blocks := textBlocks(t, callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test", "selector": "#x"}))
		if len(blocks) != 2 || blocks[0] != "The element matched by the selector has no visible text." {
			t.Fatalf("blocks = %q", blocks)
		}
		if src := decodeSourceBlock(t, blocks[1]); src.MatchedElements != 0 {
			t.Errorf("matchedElements = %d, want none for a single match", src.MatchedElements)
		}
	})
}

func TestTextToolResultEmpty(t *testing.T) {
	for _, tc := range []struct {
		name string
		ext  extraction
		want string
	}{
		{"no selector", extraction{matched: 1}, "No visible text found on the page."},
		{"selector with one match", extraction{selectorGiven: true, matched: 1}, "The element matched by the selector has no visible text."},
		{"selector with several matches", extraction{selectorGiven: true, matched: 5},
			"The element matched by the selector has no visible text. The selector matched 5 elements; only the first is read."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := textBlocks(t, textToolResult(tc.ext, 0, 100))[0]; got != tc.want {
				t.Errorf("text = %q, want %q", got, tc.want)
			}
		})
	}

	// Past offset 0 an empty extraction is an ordinary page past the end, with
	// or without a selector.
	t.Run("selector at an offset", func(t *testing.T) {
		blocks := textBlocks(t, textToolResult(extraction{selectorGiven: true, matched: 2}, 10, 100))
		if len(blocks) != 2 || blocks[0] != "" || blocks[1] != "[end of content: 0 characters]" {
			t.Errorf("blocks = %q, want an empty page and the end-of-content notice", blocks)
		}
	})
}

// decodeSourceBlock parses a source block, failing the test when it is not one.
func decodeSourceBlock(t *testing.T, block string) sourceBlock {
	t.Helper()
	var src sourceBlock
	dec := json.NewDecoder(strings.NewReader(block))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&src); err != nil {
		t.Fatalf("not a source block: %v\n%s", err, block)
	}
	return src
}

func TestSourceBlock(t *testing.T) {
	t.Run("fields", func(t *testing.T) {
		page := &mockContentPage{url: "https://example.com/final", title: "Quote page"}
		status := 200
		before := time.Now().UTC().Truncate(time.Second)
		src := newSourceBlock(page, "héllo", &status, blockCheck{})
		if src.URL != "https://example.com/final" || src.Title == nil || *src.Title != "Quote page" {
			t.Errorf("url/title = %q/%v", src.URL, src.Title)
		}
		if src.HTTPStatus == nil || *src.HTTPStatus != 200 {
			t.Errorf("httpStatus = %v, want 200", src.HTTPStatus)
		}
		if src.TotalChars != 5 {
			t.Errorf("totalChars = %d, want 5 runes", src.TotalChars)
		}
		fetched, err := time.Parse(time.RFC3339, src.FetchedAt)
		if err != nil || !strings.HasSuffix(src.FetchedAt, "Z") || fetched.Before(before) {
			t.Errorf("fetchedAt = %q, want RFC 3339 UTC at or after %v", src.FetchedAt, before)
		}
	})

	t.Run("content hash", func(t *testing.T) {
		// SHA-256 of "abc" is ba7816bf8f01cfea414140de5dae2223...
		if got := contentHash("abc"); got != "sha256:ba7816bf8f01cfea" {
			t.Errorf("contentHash(abc) = %q", got)
		}
		if contentHash("a") == contentHash("b") {
			t.Error("different content has the same hash")
		}
	})

	t.Run("unreadable title and missing status are omitted", func(t *testing.T) {
		page := &mockContentPage{url: "data:text/html,x", titleErr: fmt.Errorf("page closed")}
		result := withSourceBlock(mcp.NewToolResultText("x"), newSourceBlock(page, "x", nil, blockCheck{}))
		blocks := textBlocks(t, result)
		if len(blocks) != 2 || blocks[0] != "x" {
			t.Fatalf("blocks = %q", blocks)
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(blocks[1]), &fields); err != nil {
			t.Fatalf("source block is not JSON: %v", err)
		}
		for _, absent := range []string{"title", "httpStatus", "suspectedBlock"} {
			if _, ok := fields[absent]; ok {
				t.Errorf("%s present in %s", absent, blocks[1])
			}
		}
		for _, present := range []string{"url", "fetchedAt", "totalChars", "contentHash"} {
			if _, ok := fields[present]; !ok {
				t.Errorf("%s missing from %s", present, blocks[1])
			}
		}
	})

	t.Run("empty title is kept", func(t *testing.T) {
		src := newSourceBlock(&mockContentPage{}, "", nil, blockCheck{})
		if src.Title == nil || *src.Title != "" {
			t.Errorf("title = %v, want an empty title, not an omitted one", src.Title)
		}
	})
}

// testEvaluateTruncation covers maxChars for evaluate. It runs as a subtest of
// TestEvaluateHandler.
func testEvaluateTruncation(t *testing.T) {
	// large is the JSON evaluateJS writes for a 5000-character string.
	large := boundedText(`"` + strings.Repeat("x", 5000) + `"`)

	t.Run("over budget is cut with incomplete-JSON notice", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return large, nil }}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 1000})
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "big()"})
		blocks := textBlocks(t, result)
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want 2", len(blocks))
		}
		if n := utf8.RuneCountInString(blocks[0]); n != 1000 {
			t.Errorf("first block is %d runes, want 1000", n)
		}
		if blocks[1] != "[truncated: result JSON is incomplete; narrow the expression]" {
			t.Errorf("notice = %q", blocks[1])
		}
	})

	t.Run("maxChars narrows the cut", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return large, nil }}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "big()", "maxChars": float64(10)})
		if blocks := textBlocks(t, result); blocks[0] != "\"xxxxxxxxx" {
			t.Errorf("first block = %q", blocks[0])
		}
	})

	t.Run("within budget is unchanged", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return boundedText("2"), nil }}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "1+1"})
		if blocks := textBlocks(t, result); len(blocks) != 1 || blocks[0] != "2" {
			t.Errorf("blocks = %q", blocks)
		}
	})

	t.Run("result cut exactly to maxChars runes", func(t *testing.T) {
		// Multi-byte characters: the cut counts characters, not bytes.
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			return boundedText(`"` + strings.Repeat("é", 300) + `"`), nil
		}}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		blocks := textBlocks(t, callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "s", "maxChars": float64(100)}))
		if len(blocks) != 2 || utf8.RuneCountInString(blocks[0]) != 100 || blocks[0] != `"`+strings.Repeat("é", 99) || blocks[1] != evaluateTruncatedNotice {
			t.Errorf("blocks = %q, want exactly 100 runes and the notice", blocks)
		}
	})

	t.Run("result cut in the page gets the notice", func(t *testing.T) {
		// Twice maxChars code units of astral characters are exactly maxChars
		// runes, so only the page's flag says the result was cut.
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			return string(boundedCut) + strings.Repeat("😀", 10), nil
		}}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		blocks := textBlocks(t, callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "s", "maxChars": float64(10)}))
		if len(blocks) != 2 || blocks[0] != strings.Repeat("😀", 10) || blocks[1] != evaluateTruncatedNotice {
			t.Errorf("blocks = %q, want the text and the notice", blocks)
		}
	})

	t.Run("the script gets the normalized expression and twice maxChars", func(t *testing.T) {
		var gotExpr string
		var gotArg map[string]any
		page := &mockContentPage{evaluateFunc: func(expression string, arg ...any) (any, error) {
			gotExpr = expression
			gotArg, _ = arg[0].(map[string]any)
			return boundedText("3"), nil
		}}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "\n  function f(){return 3}\t", "maxChars": float64(10)})
		if gotExpr != evaluateJS || gotArg["expression"] != "(function f(){return 3})" || gotArg["cap"] != 20 {
			t.Errorf("evaluated %.40q with %v, want evaluateJS with the wrapped expression and cap 20", gotExpr, gotArg)
		}
	})

	t.Run("a value JSON cannot hold is [-32602]", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			return evaluateRejectedPrefix + boundedText("Do not know how to serialize a BigInt"), nil
		}}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "10n"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "(parameter: expression)") ||
			!strings.Contains(text, "Do not know how to serialize a BigInt") {
			t.Errorf("result = %q, want [-32602] on expression with the page's message", text)
		}
	})

	t.Run("the marker is [-32603]", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) { return pageAlteredMarker, nil }}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "1"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, errPageAltered.Error()) {
			t.Errorf("result = %q, want [-32603] saying the page altered the functions", text)
		}
	})

	t.Run("a rejection message the page cut ends with an ellipsis", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			return evaluateRejectedPrefix + string(boundedCut) + "Converting circular", nil
		}}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "x"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "Converting circular…") {
			t.Errorf("result = %q, want [-32602] with the cut message", text)
		}
	})

	for _, tc := range []struct {
		name, thrown, wantCode string
	}{
		{"a syntax error the page caught is [-32602]", "SyntaxError: Unexpected token '}'", "[-32602]"},
		{"a reference error the page caught is [-32602]", "ReferenceError: foo is not defined", "[-32602]"},
		{"any other error the page caught is [-32603]", "Error: boom", "[-32603]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
				return string(boundedThrown) + boundedText(tc.thrown), nil
			}}
			handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
			result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "x"})
			if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, tc.wantCode) || !strings.Contains(text, tc.thrown) {
				t.Errorf("result = %q, want %s with %q", text, tc.wantCode, tc.thrown)
			}
		})
	}

	t.Run("a syntax error is still [-32602]", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			return nil, fmt.Errorf("SyntaxError: Unexpected token '}'")
		}}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "}"})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "expression") {
			t.Errorf("result = %q, want [-32602] on expression", text)
		}
	})

	t.Run("an evaluation past its timeout is [-32003]", func(t *testing.T) {
		// The evaluation never returns while the call runs: callWithContext
		// gives up at the deadline and the handler reports a timeout.
		release := make(chan struct{})
		defer close(release)
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			<-release
			return boundedText("1"), nil
		}}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "spin()", "timeout": float64(50)})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Errorf("result = %q, want [-32003]", text)
		}
	})

	t.Run("negative maxChars is rejected", func(t *testing.T) {
		page := &mockContentPage{}
		handler := EvaluateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "evaluate", map[string]any{"sessionId": "sess-test", "expression": "1", "maxChars": float64(-1)})
		if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32602]") {
			t.Errorf("result = %q, want [-32602]", text)
		}
		if page.evaluated != 0 {
			t.Error("page was evaluated before validation")
		}
	})

	t.Run("evaluate has no offset parameter", func(t *testing.T) {
		props := EvaluateTool().InputSchema.Properties
		if _, ok := props["offset"]; ok {
			t.Error("evaluate should not declare offset")
		}
		if _, ok := props["maxChars"]; !ok {
			t.Error("evaluate should declare maxChars")
		}
	})
}

// pageInfoEvaluate answers the page checks the page readers run: the
// document check (documentInfoJS) with contentType and hasBody, and block
// detection (detectSuspectedBlockJS) with suspected as its reason. Any other
// expression fails.
func pageInfoEvaluate(contentType string, hasBody bool, suspected string) func(string, ...any) (any, error) {
	return func(expression string, _ ...any) (any, error) {
		switch expression {
		case documentInfoJS:
			return documentInfo(contentType, hasBody), nil
		case detectSuspectedBlockJS:
			return blockResult(suspected), nil
		}
		return nil, fmt.Errorf("unexpected expression %q", expression)
	}
}

// pageInfo is the URL, title, content type, and suspected-block reason a mock
// page reports to the page checks. Its document has a body unless noBody.
type pageInfo struct {
	url, title, contentType, suspected string
	noBody                             bool
}

func (p pageInfo) URL() string            { return p.url }
func (p pageInfo) Title() (string, error) { return p.title, nil }
func (p pageInfo) Evaluate(expression string, arg ...any) (any, error) {
	return pageInfoEvaluate(p.contentType, !p.noBody, p.suspected)(expression, arg...)
}

// mockHTMLPage is a playwright.Page whose HTML scripts return canned HTML,
// flagged as cut by the page when cut is set, or result when it is set; its
// page checks answer from pageInfo.
type mockHTMLPage struct {
	playwright.Page
	pageInfo
	html   string
	cut    bool
	result any
	// expression and arg are what the page last evaluated with an HTML script.
	expression string
	arg        any
}

func (m *mockHTMLPage) URL() string            { return m.pageInfo.URL() }
func (m *mockHTMLPage) Title() (string, error) { return m.pageInfo.Title() }
func (m *mockHTMLPage) Evaluate(expression string, arg ...any) (any, error) {
	if expression != pageHTMLJS && expression != elementHTMLJS {
		return m.pageInfo.Evaluate(expression, arg...)
	}
	m.expression = expression
	if len(arg) > 0 {
		m.arg = arg[0]
	}
	if m.result != nil {
		return m.result, nil
	}
	if m.cut {
		return string(boundedCut) + m.html, nil
	}
	return boundedText(m.html), nil
}

// invalidTextParams are maxChars/offset values every text tool must reject with
// [-32602] before it touches a session.
var invalidTextParams = []struct {
	name  string
	args  map[string]any
	param string
}{
	{"zero maxChars", map[string]any{"maxChars": float64(0)}, "maxChars"},
	{"negative maxChars", map[string]any{"maxChars": float64(-1)}, "maxChars"},
	{"negative offset", map[string]any{"offset": float64(-5)}, "offset"},
}

// assertInvalidParams checks that result is a [-32602] error naming param.
func assertInvalidParams(t *testing.T, result *mcp.CallToolResult, param string) {
	t.Helper()
	if !result.IsError {
		t.Fatal("expected error result")
	}
	text := extractTextContent(result.Content)
	if !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, param) {
		t.Errorf("error = %q, want [-32602] naming %s", text, param)
	}
}

// testGetHTMLPagination covers maxChars/offset validation and slicing for
// get_html. It runs as a subtest of TestGetHTMLHandler.
func testGetHTMLPagination(t *testing.T) {
	for _, tc := range invalidTextParams {
		t.Run(tc.name+" is rejected before the session is looked up", func(t *testing.T) {
			mgr := &mockSessionManager{
				getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
					t.Error("session was looked up before validation")
					return nil, false
				},
			}
			args := map[string]any{"sessionId": "sess-test"}
			for k, v := range tc.args {
				args[k] = v
			}
			assertInvalidParams(t, callTool(t, GetHTMLHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig()), "get_html", args), tc.param)
		})
	}

	t.Run("offset reads the next slice", func(t *testing.T) {
		page := &mockHTMLPage{html: strings.Repeat("<p>x</p>", 40)} // 320 runes
		handler := GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 100})
		blocks := textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test", "offset": float64(100)}))
		if len(blocks) != 3 {
			t.Fatalf("got %d blocks, want slice, notice, and source block", len(blocks))
		}
		if blocks[0] != page.html[100:200] {
			t.Errorf("slice = %q, want runes 100-200", blocks[0])
		}
		if want := "[truncated: 120 more characters; call again with offset=200]"; blocks[1] != want {
			t.Errorf("notice = %q, want %q", blocks[1], want)
		}
		if page.expression != pageHTMLJS || page.arg != textTransitCap(100) {
			t.Errorf("evaluated %q with %v, want pageHTMLJS with the transit cap", page.expression, page.arg)
		}
	})

	t.Run("text the page cut ends with the cut notice", func(t *testing.T) {
		page := &mockHTMLPage{html: strings.Repeat("<p>x</p>", 40), cut: true} // 320 runes
		handler := GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 100})
		cutNotice := "[truncated: the server read the first 320 characters of a longer text; narrow with a selector]"
		// checkSource checks the source block describes the text read and
		// says it was cut.
		checkSource := func(t *testing.T, block string) {
			t.Helper()
			if src := decodeSourceBlock(t, block); !src.Truncated || src.TotalChars != 320 || src.ContentHash != contentHash(page.html) {
				t.Errorf("source block = %+v, want truncated with the read text's count and hash", src)
			}
		}

		blocks := textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test"}))
		if len(blocks) != 3 || blocks[1] != "[truncated: 220 more characters; call again with offset=100]" {
			t.Fatalf("first page blocks = %q, want the usual notice before the last page", blocks)
		}
		checkSource(t, blocks[2])
		blocks = textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test", "offset": float64(300)}))
		if len(blocks) != 3 || blocks[0] != page.html[300:] || blocks[1] != cutNotice {
			t.Errorf("last page blocks = %q, want the rest and %q", blocks, cutNotice)
		}
		blocks = textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test", "offset": float64(400)}))
		if len(blocks) != 3 || blocks[0] != "" || blocks[1] != cutNotice {
			t.Errorf("past-the-end blocks = %q, want %q", blocks, cutNotice)
		}

		// Text that fits one call still gets the notice.
		handler = GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		blocks = textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test"}))
		if len(blocks) != 3 || blocks[0] != page.html || blocks[1] != cutNotice {
			t.Errorf("one-call blocks = %q, want the text and %q", blocks, cutNotice)
		}
		checkSource(t, blocks[2])
	})

	t.Run("the marker is [-32603]", func(t *testing.T) {
		page := &mockHTMLPage{result: pageAlteredMarker}
		handler := GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32603]") || !strings.Contains(text, "the page altered the functions the server reads results with") {
			t.Errorf("result = %q, want [-32603] saying the page altered the functions", text)
		}
	})

	t.Run("truncated with source block", func(t *testing.T) {
		page := &mockHTMLPage{
			html:     strings.Repeat("<p>é</p>", 40), // 320 runes, more bytes
			pageInfo: pageInfo{url: "https://example.com/missing", title: "Not Found", suspected: `title "Just a moment..."`},
		}
		handler := GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 100})
		blocks := textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test"}))
		if len(blocks) != 3 {
			t.Fatalf("got %d blocks, want slice, notice, and source block", len(blocks))
		}
		if blocks[0] != runeSlice(page.html, 0, 100) {
			t.Errorf("slice = %q, want the first 100 runes", blocks[0])
		}
		if want := "[truncated: 220 more characters; call again with offset=100]"; blocks[1] != want {
			t.Errorf("notice = %q, want %q", blocks[1], want)
		}
		src := decodeSourceBlock(t, blocks[2])
		if src.TotalChars != 320 || src.ContentHash != contentHash(page.html) {
			t.Errorf("totalChars/contentHash = %d/%s, want the full HTML's 320/%s", src.TotalChars, src.ContentHash, contentHash(page.html))
		}
		if src.URL != "https://example.com/missing" || src.Title == nil || *src.Title != "Not Found" || src.SuspectedBlock != `title "Just a moment..."` {
			t.Errorf("source block = %+v", src)
		}
		if src.MatchedElements != 0 {
			t.Errorf("matchedElements = %d, want none without a selector", src.MatchedElements)
		}
	})

	for _, n := range []int{1, 3} {
		t.Run(fmt.Sprintf("selector matching %d reports matchedElements above one", n), func(t *testing.T) {
			page := &mockQueryPage{pageInfo: pageInfo{url: "https://example.com/list"}}
			for i := 0; i < n; i++ {
				page.elements = append(page.elements, &mockElementHandle{html: fmt.Sprintf("<b>%d</b>", i)})
			}
			handler := GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
			blocks := textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test", "selector": "li"}))
			if len(blocks) != 2 || blocks[0] != "<b>0</b>" {
				t.Fatalf("blocks = %q, want the first match's HTML and the source block", blocks)
			}
			want := n
			if n == 1 {
				want = 0 // omitted for a single match
			}
			if src := decodeSourceBlock(t, blocks[1]); src.MatchedElements != want || src.URL != "https://example.com/list" {
				t.Errorf("source block = %+v, want matchedElements %d", src, want)
			}
		})
	}

	t.Run("within budget is the HTML and the source block", func(t *testing.T) {
		page := &mockHTMLPage{html: "<p>hi</p>"}
		handler := GetHTMLHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		blocks := textBlocks(t, callTool(t, handler, "get_html", map[string]any{"sessionId": "sess-test"}))
		if len(blocks) != 2 || blocks[0] != "<p>hi</p>" {
			t.Fatalf("blocks = %q, want the HTML unchanged and the source block", blocks)
		}
		decodeSourceBlock(t, blocks[1])
	})
}

// mockNavPage is a mockContentPage that also accepts navigation. Goto returns
// response, which is nil unless a test sets it.
type mockNavPage struct {
	mockContentPage
	response playwright.Response
}

func (m *mockNavPage) Goto(url string, options ...playwright.PageGotoOptions) (playwright.Response, error) {
	return m.response, nil
}

// TestNavigateAndExtractTextHTTPStatus checks that navigate_and_extract_text
// refuses HTTP error pages with [-32004] and reports other statuses in the
// source block, closing the temporary session either way.
func TestNavigateAndExtractTextHTTPStatus(t *testing.T) {
	run := func(t *testing.T, status int) (*mcp.CallToolResult, bool) {
		t.Helper()
		page := &mockNavPage{
			mockContentPage: mockContentPage{
				evaluateFunc: func(string, ...any) (any, error) { return boundedText("Access Denied"), nil },
				url:          "https://example.com/final",
			},
			response: &mockResponse{statusFunc: func() int { return status }},
		}
		closed := false
		mgr := &mockSessionManager{
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return &session.BrowserSession{
					ID:          "sess-temp",
					Pages:       map[string]playwright.Page{"tab-1": page},
					ActiveTabID: "tab-1",
				}, nil
			},
			closeSessionFunc: func(ctx context.Context, browserSessionID string) error {
				closed = true
				return nil
			},
		}
		handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
		return callTool(t, handler, "navigate_and_extract_text", map[string]any{"url": "https://example.com/start"}), closed
	}

	for _, status := range []int{400, 403, 404, 500, 503} {
		t.Run(fmt.Sprintf("HTTP %d is refused", status), func(t *testing.T) {
			result, closed := run(t, status)
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32004]") {
				t.Fatalf("result = %q, want a [-32004] error", text)
			}
			if !strings.Contains(text, fmt.Sprintf("HTTP %d", status)) || strings.Count(text, "https://example.com/final") != 1 {
				t.Errorf("error %q does not name the status and final URL", text)
			}
			if strings.Contains(text, "/start") {
				t.Errorf("error %q names the requested URL, not the final one", text)
			}
			if !closed {
				t.Error("temporary session was not closed")
			}
		})
	}

	for _, status := range []int{200, 204, 304, 399} {
		t.Run(fmt.Sprintf("HTTP %d is read", status), func(t *testing.T) {
			result, closed := run(t, status)
			if result.IsError {
				t.Fatalf("unexpected error: %s", extractTextContent(result.Content))
			}
			blocks := textBlocks(t, result)
			src := decodeSourceBlock(t, blocks[len(blocks)-1])
			if src.HTTPStatus == nil || *src.HTTPStatus != status || src.URL != "https://example.com/final" {
				t.Errorf("source block = %+v, want httpStatus %d at the final URL", src, status)
			}
			if !closed {
				t.Error("temporary session was not closed")
			}
		})
	}
}

// testNavigateAndExtractTextPagination checks that navigate_and_extract_text
// rejects bad maxChars/offset before it creates a browser session, so bad input
// cannot leak one, and that it slices its result like extract_text. It runs as a
// subtest of TestNavigateAndExtractTextHandler.
func testNavigateAndExtractTextPagination(t *testing.T) {
	longText := strings.Repeat("0123456789", 30) // 300 runes
	tempSession := func() (*mockSessionManager, *bool) {
		closed := false
		page := &mockNavPage{mockContentPage: mockContentPage{evaluateFunc: textEval(longText, false)}}
		return &mockSessionManager{
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return &session.BrowserSession{
					ID:          "sess-temp",
					Pages:       map[string]playwright.Page{"tab-1": page},
					ActiveTabID: "tab-1",
				}, nil
			},
			closeSessionFunc: func(ctx context.Context, browserSessionID string) error {
				closed = true
				return nil
			},
		}, &closed
	}

	for _, tc := range []struct {
		name       string
		args       map[string]any
		budget     int
		wantSlice  string
		wantNotice string
	}{
		{
			name:       "small budget truncates with a continuation notice",
			budget:     100,
			wantSlice:  longText[:100],
			wantNotice: "[truncated: 200 more characters; call again with offset=100]",
		},
		{
			name:       "maxChars cuts a slice starting at offset",
			args:       map[string]any{"maxChars": float64(50), "offset": float64(100)},
			budget:     DefaultMaxResponseChars,
			wantSlice:  longText[100:150],
			wantNotice: "[truncated: 150 more characters; call again with offset=150]",
		},
		{
			name:       "offset past the end reports the end of content",
			args:       map[string]any{"offset": float64(300)},
			budget:     DefaultMaxResponseChars,
			wantSlice:  "",
			wantNotice: "[end of content: 300 characters]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, closed := tempSession()
			args := map[string]any{"url": "https://example.com"}
			for k, v := range tc.args {
				args[k] = v
			}
			handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: tc.budget}, nil, nil)
			blocks := textBlocks(t, callTool(t, handler, "navigate_and_extract_text", args))
			if blocks[0] != tc.wantSlice {
				t.Errorf("slice = %q, want %q", blocks[0], tc.wantSlice)
			}
			if len(blocks) != 3 || blocks[1] != tc.wantNotice {
				t.Fatalf("blocks = %q, want slice, notice %q, and source block", blocks, tc.wantNotice)
			}
			if src := decodeSourceBlock(t, blocks[2]); src.TotalChars != 300 || src.HTTPStatus != nil {
				t.Errorf("source block = %+v, want totalChars 300 and no httpStatus for a nil response", src)
			}
			if !*closed {
				t.Error("temporary session was not closed")
			}
		})
	}

	for _, tc := range invalidTextParams {
		t.Run(tc.name+" is rejected before a session is created", func(t *testing.T) {
			mgr := &mockSessionManager{
				createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
					t.Error("session was created before validation")
					return nil, fmt.Errorf("unexpected CreateSession")
				},
			}
			args := map[string]any{"url": "https://example.com"}
			for k, v := range tc.args {
				args[k] = v
			}
			assertInvalidParams(t, callTool(t, NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil), "navigate_and_extract_text", args), tc.param)
		})
	}
}

// testConsoleLogsPagination covers newest-first selection and paging for
// get_console_logs. It runs as a subtest of TestGetConsoleLogsHandler.
func testConsoleLogsPagination(t *testing.T) {
	newSession := func(n int, levelOf func(i int) session.ConsoleLogLevel) *mockSessionManager {
		buf := session.NewConsoleLogBuffer(100)
		for i := 1; i <= n; i++ {
			buf.Add(session.ConsoleLogEntry{Level: levelOf(i), Text: fmt.Sprintf("entry %d", i)})
		}
		return &mockSessionManager{
			getSessionFunc: func(browserSessionID string) (*session.BrowserSession, bool) {
				return &session.BrowserSession{ID: "sess-test", ConsoleLogs: buf}, true
			},
		}
	}
	allLog := func(int) session.ConsoleLogLevel { return session.ConsoleLogLevelLog }

	decode := func(t *testing.T, result *mcp.CallToolResult) ([]session.ConsoleLogEntry, listPageMeta) {
		t.Helper()
		blocks := textBlocks(t, result)
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want entries and pagination block: %q", len(blocks), blocks)
		}
		var entries []session.ConsoleLogEntry
		if err := json.Unmarshal([]byte(blocks[0]), &entries); err != nil {
			t.Fatalf("entries: %v", err)
		}
		var meta listPageMeta
		if err := json.Unmarshal([]byte(blocks[1]), &meta); err != nil {
			t.Fatalf("meta: %v", err)
		}
		return entries, meta
	}

	t.Run("no limit returns the newest 50 in chronological order", func(t *testing.T) {
		handler := GetConsoleLogsHandler(newSession(80, allLog), DefaultTimeoutConfig(), DefaultResponseConfig())
		entries, meta := decode(t, callTool(t, handler, "get_console_logs", map[string]any{"sessionId": "sess-test"}))
		if len(entries) != 50 {
			t.Fatalf("got %d entries, want 50", len(entries))
		}
		for i, e := range entries {
			if want := fmt.Sprintf("entry %d", 31+i); e.Text != want {
				t.Fatalf("entries[%d] = %q, want %q", i, e.Text, want)
			}
		}
		if meta != (listPageMeta{Total: 80, Offset: 0, Returned: 50, HasMore: true}) {
			t.Errorf("meta = %+v", meta)
		}
	})

	t.Run("small budget keeps the newest entries", func(t *testing.T) {
		budget := 300
		handler := GetConsoleLogsHandler(newSession(80, allLog), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: budget})
		result := callTool(t, handler, "get_console_logs", map[string]any{"sessionId": "sess-test"})
		if n := utf8.RuneCountInString(textBlocks(t, result)[0]); n > budget {
			t.Errorf("entries block is %d runes, budget %d", n, budget)
		}
		entries, meta := decode(t, result)
		if len(entries) == 0 || len(entries) >= 50 || !meta.HasMore || meta.Returned != len(entries) {
			t.Fatalf("got %d entries, meta %+v; want a budget-limited page with more to come", len(entries), meta)
		}
		first := 80 - len(entries) + 1
		for i, e := range entries {
			if want := fmt.Sprintf("entry %d", first+i); e.Text != want {
				t.Fatalf("entries[%d] = %q, want %q (newest entries, oldest first)", i, e.Text, want)
			}
		}
	})

	t.Run("offset skips the newest entries", func(t *testing.T) {
		handler := GetConsoleLogsHandler(newSession(80, allLog), DefaultTimeoutConfig(), DefaultResponseConfig())
		entries, meta := decode(t, callTool(t, handler, "get_console_logs", map[string]any{
			"sessionId": "sess-test", "limit": float64(10), "offset": float64(5),
		}))
		if len(entries) != 10 || entries[0].Text != "entry 66" || entries[9].Text != "entry 75" {
			t.Errorf("got %d entries %q..%q, want entry 66..75", len(entries), entries[0].Text, entries[len(entries)-1].Text)
		}
		if !meta.HasMore || meta.Offset != 5 {
			t.Errorf("meta = %+v", meta)
		}
	})

	t.Run("total counts entries after the level filter", func(t *testing.T) {
		levelOf := func(i int) session.ConsoleLogLevel {
			if i%4 == 0 {
				return session.ConsoleLogLevelError
			}
			return session.ConsoleLogLevelLog
		}
		handler := GetConsoleLogsHandler(newSession(80, levelOf), DefaultTimeoutConfig(), DefaultResponseConfig())
		entries, meta := decode(t, callTool(t, handler, "get_console_logs", map[string]any{
			"sessionId": "sess-test", "level": "error",
		}))
		if meta.Total != 20 || len(entries) != 20 || meta.HasMore {
			t.Errorf("got %d entries, meta %+v; want all 20 errors", len(entries), meta)
		}
	})

	t.Run("invalid limit is rejected", func(t *testing.T) {
		handler := GetConsoleLogsHandler(newSession(1, allLog), DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callTool(t, handler, "get_console_logs", map[string]any{"sessionId": "sess-test", "limit": float64(-1)})
		if text := extractTextContent(result.Content); !result.IsError || !strings.Contains(text, "[-32602] Invalid parameters (parameter: limit)") {
			t.Errorf("result = %q", text)
		}
	})
}

// mockElementHandle is a playwright.ElementHandle with canned info and inner
// HTML.
type mockElementHandle struct {
	playwright.ElementHandle
	info map[string]any
	html string
}

// Evaluate answers elementHTMLJS with html, as the page returns it, and any
// other script, such as query_selector's, with info.
func (m *mockElementHandle) Evaluate(expression string, arg ...any) (any, error) {
	if expression == elementHTMLJS {
		return boundedText(m.html), nil
	}
	return m.info, nil
}

func (m *mockElementHandle) BoundingBox() (*playwright.Rect, error) {
	return &playwright.Rect{X: 1, Y: 2, Width: 3, Height: 4}, nil
}

func (m *mockElementHandle) Dispose() error { return nil }

// mockQueryPage is a playwright.Page whose locators match its mock elements
// and whose page HTML script returns html.
type mockQueryPage struct {
	playwright.Page
	pageInfo
	elements []playwright.ElementHandle
	html     string
}

func (m *mockQueryPage) URL() string            { return m.pageInfo.URL() }
func (m *mockQueryPage) Title() (string, error) { return m.pageInfo.Title() }
func (m *mockQueryPage) Evaluate(e string, a ...any) (any, error) {
	if e == pageHTMLJS {
		return boundedText(m.html), nil
	}
	return m.pageInfo.Evaluate(e, a...)
}

func (m *mockQueryPage) Locator(selector string, options ...playwright.PageLocatorOptions) playwright.Locator {
	return &mockLocator{
		countFunc: func() (int, error) { return len(m.elements), nil },
		elementHandleFunc: func() (playwright.ElementHandle, error) {
			return m.elements[0], nil
		},
		elementHandlesFunc: func() ([]playwright.ElementHandle, error) { return m.elements, nil },
	}
}

// testQuerySelectorPagination covers query_selector with and without all. It
// runs as a subtest of TestQuerySelectorHandler.
func testQuerySelectorPagination(t *testing.T) {
	page := &mockQueryPage{pageInfo: pageInfo{url: "http://host/list", title: "List", suspected: "element #px-captcha"}}
	for i := 0; i < 70; i++ {
		page.elements = append(page.elements, &mockElementHandle{info: map[string]any{
			"tag":        "li",
			"attributes": map[string]any{"id": fmt.Sprintf("item-%d", i)},
			"text":       fmt.Sprintf("Item %d", i),
		}})
	}
	handler := QuerySelectorHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())

	t.Run("without all returns a single element object", func(t *testing.T) {
		result := callTool(t, handler, "query_selector", map[string]any{"sessionId": "sess-test", "selector": "li"})
		blocks := textBlocks(t, result)
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want the element and the page block", len(blocks))
		}
		// The first block is the element JSON as it was before the page block.
		if want := `{"tag":"li","attributes":{"id":"item-0"},"text":"Item 0","boundingBox":{"x":1,"y":2,"width":3,"height":4}}`; blocks[0] != want {
			t.Errorf("first block = %s, want %s", blocks[0], want)
		}
		var ref map[string]any
		dec := json.NewDecoder(strings.NewReader(blocks[1]))
		if err := dec.Decode(&ref); err != nil {
			t.Fatalf("page block is not JSON: %v\n%s", err, blocks[1])
		}
		want := map[string]any{"url": "http://host/list", "title": "List", "suspectedBlock": "element #px-captcha",
			"challenge": map[string]any{"vendor": "perimeterx", "kind": "interactive"}}
		if fmt.Sprint(ref) != fmt.Sprint(want) {
			t.Errorf("page block = %v, want %v (no httpStatus: the session keeps no record)", ref, want)
		}
	})

	t.Run("without all cuts an element larger than the budget", func(t *testing.T) {
		big := &mockQueryPage{elements: []playwright.ElementHandle{&mockElementHandle{info: map[string]any{
			"tag":        "img",
			"attributes": map[string]any{"data-x": strings.Repeat("a", 10000)},
			"text":       "",
		}}}}
		budget := 2000
		h := QuerySelectorHandler(sessionWithPage(big), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: budget})
		blocks := textBlocks(t, callTool(t, h, "query_selector", map[string]any{"sessionId": "sess-test", "selector": "img"}))
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want the element and the page block", len(blocks))
		}
		if n := utf8.RuneCountInString(blocks[0]); n > budget {
			t.Errorf("result is %d runes, budget %d", n, budget)
		}
		var info ElementInfo
		if err := json.Unmarshal([]byte(blocks[0]), &info); err != nil {
			t.Fatalf("not a single element object: %v\n%s", err, blocks[0])
		}
		if v := info.Attributes["data-x"]; !strings.HasSuffix(v, "…") {
			t.Errorf("data-x was not cut: %d runes", utf8.RuneCountInString(v))
		}
	})

	t.Run("with all pages by item", func(t *testing.T) {
		result := callTool(t, handler, "query_selector", map[string]any{
			"sessionId": "sess-test", "selector": "li", "all": true, "offset": float64(60),
		})
		blocks := textBlocks(t, result)
		if len(blocks) != 2 {
			t.Fatalf("got %d blocks, want 2", len(blocks))
		}
		var infos []ElementInfo
		if err := json.Unmarshal([]byte(blocks[0]), &infos); err != nil {
			t.Fatalf("first block is not a bare array: %v", err)
		}
		if len(infos) != 10 || infos[0].Text != "Item 60" {
			t.Errorf("got %d infos", len(infos))
		}
		want := `{"total":70,"offset":60,"returned":10,"hasMore":false,"url":"http://host/list","title":"List","suspectedBlock":"element #px-captcha","challenge":{"vendor":"perimeterx","kind":"interactive"}}`
		if blocks[1] != want {
			t.Errorf("meta = %s, want %s", blocks[1], want)
		}
	})
}

// testGetLinksPagination covers get_links paging. It runs as a subtest of
// TestGetLinksHandler.
func testGetLinksPagination(t *testing.T) {
	links := make([]any, 120)
	for i := range links {
		links[i] = map[string]any{"href": fmt.Sprintf("http://host/%d", i), "label": fmt.Sprintf("Link %d", i)}
	}
	truncated := false
	page := &mockContentPage{
		url:   "http://host/links",
		title: "Links",
		evaluateFunc: func(expression string, _ ...any) (any, error) {
			if expression == detectSuspectedBlockJS {
				return blockResult("element #px-captcha"), nil
			}
			return boundedLinks(t, links, truncated), nil
		},
	}
	handler := GetLinksHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)

	result := callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test"})
	blocks := textBlocks(t, result)
	var got []LinkInfo
	if err := json.Unmarshal([]byte(blocks[0]), &got); err != nil {
		t.Fatal(err)
	}
	// The session has no shown-document record, so httpStatus is left out.
	want := `{"total":120,"offset":0,"returned":50,"hasMore":true,"url":"http://host/links","title":"Links","suspectedBlock":"element #px-captcha","challenge":{"vendor":"perimeterx","kind":"interactive"}}`
	if len(got) != 50 || blocks[1] != want {
		t.Errorf("got %d links, meta %s, want %s", len(got), blocks[1], want)
	}
	evaluated := page.evaluated

	result = callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test", "limit": float64(0)})
	if !result.IsError || !strings.Contains(extractTextContent(result.Content), "(parameter: limit)") {
		t.Errorf("limit 0 = %q, want invalid params", extractTextContent(result.Content))
	}
	if page.evaluated != evaluated {
		t.Errorf("page evaluated %d more times, want none (invalid call must not touch it)", page.evaluated-evaluated)
	}

	truncated = true
	blocks = textBlocks(t, callTool(t, handler, "get_links", map[string]any{"sessionId": "sess-test"}))
	want = `{"total":120,"offset":0,"returned":50,"hasMore":true,"truncated":true,"url":"http://host/links","title":"Links","suspectedBlock":"element #px-captcha","challenge":{"vendor":"perimeterx","kind":"interactive"}}`
	if blocks[1] != want {
		t.Errorf("meta of a cut listing = %s, want %s", blocks[1], want)
	}
}

// testExtractTextCut covers text the page cut at the transit cap. It runs as
// a subtest of TestExtractTextHandler.
func testExtractTextCut(t *testing.T) {
	text := strings.Repeat("0123456789", 30) // 300 runes
	page := &mockContentPage{evaluateFunc: textEval(text, true)}
	handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), &ResponseConfig{MaxResponseChars: 100})
	cutNotice := "[truncated: the server read the first 300 characters of a longer text; narrow with a selector]"

	first := textBlocks(t, callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test"}))
	last := textBlocks(t, callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test", "offset": float64(200)}))
	if len(first) != 3 || first[1] != "[truncated: 200 more characters; call again with offset=100]" {
		t.Errorf("first page blocks = %q, want the usual notice", first)
	}
	if len(last) != 3 || last[0] != text[200:] || last[1] != cutNotice {
		t.Fatalf("last page blocks = %q, want the rest and %q", last, cutNotice)
	}
	for _, blocks := range [][]string{first, last} {
		src := decodeSourceBlock(t, blocks[2])
		if !src.Truncated || src.TotalChars != 300 || src.ContentHash != contentHash(text) {
			t.Errorf("source block = %+v, want truncated with the read text's count and hash", src)
		}
	}
	if !strings.Contains(last[2], `"truncated":true`) {
		t.Errorf("source block %s does not say truncated", last[2])
	}

	whole := &mockContentPage{evaluateFunc: textEval(text, false)}
	blocks := textBlocks(t, callTool(t, ExtractTextHandler(sessionWithPage(whole), DefaultTimeoutConfig(), DefaultResponseConfig()), "extract_text", map[string]any{"sessionId": "sess-test"}))
	if len(blocks) != 2 || strings.Contains(blocks[1], "truncated") {
		t.Errorf("whole text blocks = %q, want the text and a source block without truncated", blocks)
	}
}

func TestDetectSuspectedBlock(t *testing.T) {
	t.Run("passes every marker and returns the reason", func(t *testing.T) {
		var gotArg map[string]any
		page := &mockContentPage{evaluateFunc: func(expression string, arg ...any) (any, error) {
			if expression != detectSuspectedBlockJS || len(arg) != 1 {
				t.Fatalf("unexpected evaluate call: %q", expression)
			}
			gotArg, _ = arg[0].(map[string]any)
			return map[string]any{"reason": `title "Just a moment..."`, "index": 1, "classIndex": 1}, nil
		}}
		status := http.StatusAccepted
		got := detectSuspectedBlock(context.Background(), page, &status, true)
		if got.reason != `title "Just a moment..."` || got.failed {
			t.Errorf("check = %+v", got)
		}
		if got.challenge == nil || *got.challenge != (challenge{Vendor: vendorCloudflare, Kind: kindManaged}) {
			t.Errorf("challenge = %+v, want cloudflare managed", got.challenge)
		}
		if gotArg["challenged"] != true {
			t.Errorf("evaluate arg challenged = %v, want true", gotArg["challenged"])
		}
		markers, _ := gotArg["markers"].([]any)
		if len(markers) != len(suspectedBlockMarkers) || gotArg["maxBodyChars"] != suspectedBlockMaxBodyChars ||
			gotArg["maxStatusBodyChars"] != suspectedBlockStatusMaxBodyChars {
			t.Errorf("evaluate arg = %v, want all %d markers and the body limits", gotArg, len(suspectedBlockMarkers))
		}
		if got := gotArg["status"]; got != http.StatusAccepted {
			t.Errorf("evaluate arg status = %v, want 202", gotArg["status"])
		}
	})

	t.Run("markers keep their order, the header first and new ones after the existing ones", func(t *testing.T) {
		var got []string
		for _, m := range suspectedBlockMarkers {
			got = append(got, string(m.kind)+" "+m.value)
		}
		want := []string{
			"header cf-mitigated: challenge",
			"title Just a moment...",
			"titlePrefix Attention Required!",
			"selector #challenge-form",
			"selector #cf-challenge-running",
			"selector #px-captcha",
			`shortPageSelector iframe[src*="captcha"]`,
			"shortPageTitle Access Denied",
			"shortPageTitle Client Challenge",
			"shortPageTitle Are you not a robot?",
			"shortPageTitle Access to this page has been denied",
			"shortPageTitle Robot or human?",
			"shortPageTitleContains Undeclared Automated Tool",
			"shortPagePath /showcaptcha",
			"shortPagePath /sorry/",
			"status 202",
		}
		if !slices.Equal(got, want) {
			t.Errorf("markers = %q, want %q", got, want)
		}
	})

	t.Run("no match is no reason and no challenge", func(t *testing.T) {
		eval := func(string, ...any) (any, error) {
			return map[string]any{"reason": "", "index": -1, "classIndex": -1}, nil
		}
		if got := detectSuspectedBlock(context.Background(), &mockContentPage{evaluateFunc: eval}, nil, false); got != (blockCheck{}) {
			t.Errorf("check = %+v, want a clean check", got)
		}
	})

	t.Run("a document still loading is reported as loading", func(t *testing.T) {
		for name, tc := range map[string]struct {
			result map[string]any
			want   blockCheck
		}{
			"clean":        {map[string]any{"reason": "", "index": -1, "classIndex": -1, "ready": false}, blockCheck{loading: true}},
			"loaded clean": {map[string]any{"reason": "", "index": -1, "classIndex": -1, "ready": true}, blockCheck{}},
		} {
			eval := func(string, ...any) (any, error) { return tc.result, nil }
			if got := detectSuspectedBlock(context.Background(), &mockContentPage{evaluateFunc: eval}, nil, false); got != tc.want {
				t.Errorf("%s: check = %+v, want %+v", name, got, tc.want)
			}
		}
		eval := func(string, ...any) (any, error) {
			return map[string]any{"reason": `title "Just a moment..."`, "index": 1, "classIndex": 1, "ready": false}, nil
		}
		if got := detectSuspectedBlock(context.Background(), &mockContentPage{evaluateFunc: eval}, nil, false); !got.loading || got.reason == "" {
			t.Errorf("check = %+v, want the reason with loading set", got)
		}
	})

	t.Run("failure, a page that threw, or an unexpected result is a failed check", func(t *testing.T) {
		for name, eval := range map[string]func(string, ...any) (any, error){
			"failure":    func(string, ...any) (any, error) { return nil, fmt.Errorf("execution context was destroyed") },
			"threw":      func(string, ...any) (any, error) { return map[string]any{"reason": "", "failed": true}, nil },
			"unexpected": func(string, ...any) (any, error) { return "a string", nil },
		} {
			if got := detectSuspectedBlock(context.Background(), &mockContentPage{evaluateFunc: eval}, nil, false); got != (blockCheck{failed: true}) {
				t.Errorf("%s: check = %+v, want a failed check with no reason", name, got)
			}
		}
	})

	t.Run("the header reason classifies by the marker below it", func(t *testing.T) {
		for name, tc := range map[string]struct {
			classIndex any
			want       challenge
		}{
			"no marker below":      {-1, challenge{Vendor: vendorCloudflare, Kind: kindUnknown}},
			"managed marker below": {1, challenge{Vendor: vendorCloudflare, Kind: kindManaged}},
			"unknown marker below": {float64(7), challenge{Vendor: vendorCloudflare, Kind: kindBlock}},
			"index out of range":   {len(suspectedBlockMarkers), challenge{Vendor: vendorCloudflare, Kind: kindUnknown}},
			"index not a number":   {"1", challenge{Vendor: vendorCloudflare, Kind: kindUnknown}},
		} {
			eval := func(string, ...any) (any, error) {
				return map[string]any{"reason": "response header " + cfMitigatedChallenge, "index": 0, "classIndex": tc.classIndex}, nil
			}
			got := detectSuspectedBlock(context.Background(), &mockContentPage{evaluateFunc: eval}, nil, true)
			if got.reason != "response header cf-mitigated: challenge" || got.challenge == nil || *got.challenge != tc.want {
				t.Errorf("%s: check = %+v (challenge %+v), want the header reason and %+v", name, got, got.challenge, tc.want)
			}
		}
	})

	t.Run("an ended context skips the check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			return blockResult("element #px-captcha"), nil
		}}
		if got := detectSuspectedBlock(ctx, page, nil, false); got != (blockCheck{failed: true}) || page.evaluated != 0 {
			t.Errorf("check = %+v after %d evaluations, want a failed check and no evaluation", got, page.evaluated)
		}
	})

	t.Run("a check that outlasts the context is abandoned", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		release := make(chan struct{})
		defer close(release)
		page := &mockContentPage{evaluateFunc: func(string, ...any) (any, error) {
			<-release
			return blockResult("element #px-captcha"), nil
		}}
		if got := detectSuspectedBlock(ctx, page, nil, false); got != (blockCheck{failed: true}) {
			t.Errorf("check = %+v, want a failed check once the context ends", got)
		}
	})

	t.Run("navigate_and_extract_text puts the reason in the source block", func(t *testing.T) {
		page := &mockNavPage{
			mockContentPage: mockContentPage{
				evaluateFunc: func(expression string, arg ...any) (any, error) {
					if expression == detectSuspectedBlockJS {
						return blockResult(`title "Just a moment..."`), nil
					}
					return boundedText("Checking your browser"), nil
				},
				url: "https://example.com/",
			},
			response: &mockResponse{statusFunc: func() int { return 200 }},
		}
		mgr := &mockSessionManager{
			createSessionFunc: func(ctx context.Context, opts session.SessionOptions) (*session.BrowserSession, error) {
				return &session.BrowserSession{
					ID:          "sess-temp",
					Pages:       map[string]playwright.Page{"tab-1": page},
					ActiveTabID: "tab-1",
				}, nil
			},
			closeSessionFunc: func(ctx context.Context, browserSessionID string) error { return nil },
		}
		handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
		// challengeWaitMs 0 reads the challenge page as it is, without the
		// wait for it to clear.
		blocks := textBlocks(t, callTool(t, handler, "navigate_and_extract_text", map[string]any{"url": "https://example.com/", "challengeWaitMs": 0}))
		if len(blocks) != 2 || blocks[0] != "Checking your browser" {
			t.Fatalf("blocks = %q, want the text and the source block", blocks)
		}
		src := decodeSourceBlock(t, blocks[1])
		if src.ChallengeWaitedMs != nil || src.ChallengeCleared {
			t.Errorf("source block = %s, want no challenge wait fields when the wait is off", blocks[1])
		}
		if src.SuspectedBlock != `title "Just a moment..."` {
			t.Errorf("suspectedBlock = %q", src.SuspectedBlock)
		}
		if src.HTTPStatus == nil || *src.HTTPStatus != 200 {
			t.Errorf("httpStatus = %v, want 200", src.HTTPStatus)
		}
	})

	t.Run("extract_text puts the reason in the source block", func(t *testing.T) {
		page := &mockContentPage{evaluateFunc: func(expression string, arg ...any) (any, error) {
			if expression == detectSuspectedBlockJS {
				return blockResult("element #px-captcha"), nil
			}
			return boundedText("Press and hold"), nil
		}}
		handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		blocks := textBlocks(t, callTool(t, handler, "extract_text", map[string]any{"sessionId": "sess-test"}))
		if len(blocks) != 2 || blocks[0] != "Press and hold" {
			t.Fatalf("blocks = %q, want the text and the source block", blocks)
		}
		if src := decodeSourceBlock(t, blocks[1]); src.SuspectedBlock != "element #px-captcha" {
			t.Errorf("suspectedBlock = %q", src.SuspectedBlock)
		}
	})
}

// TestNormalizeExpression covers the forms normalizeExpression wraps and
// leaves alone, as Playwright does.
func TestNormalizeExpression(t *testing.T) {
	tests := []struct{ in, want string }{
		{"1 + 2", "1 + 2"},
		{"  1 + 2\n", "1 + 2"},
		{"function f(){return 1}", "(function f(){return 1})"},
		{"function(){return 1}", "(function(){return 1})"},
		{"async function f(){}", "(async function f(){})"},
		{"async  function f(){}", "(async  function f(){})"},
		{"async\u00a0function f(){}", "(async\u00a0function f(){})"},
		{"\ufeff\u2003function f(){}\u3000", "(function f(){})"},
		{"functionfoo()", "functionfoo()"},
		{"() => 1", "() => 1"},
		{"async () => 1", "async () => 1"},
		{" \t\n", ""},
	}
	for _, tt := range tests {
		if got := normalizeExpression(tt.in); got != tt.want {
			t.Errorf("normalizeExpression(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	space := regexp.MustCompile(`^` + jsSpaceClass + `$`)
	for r := rune(0); r <= 0xffff; r++ {
		if space.MatchString(string(r)) != isJSSpace(r) {
			t.Errorf("jsSpaceClass and isJSSpace disagree on %U", r)
		}
	}
}
