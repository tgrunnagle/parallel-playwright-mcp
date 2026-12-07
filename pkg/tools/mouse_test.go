package tools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// callMouseTool runs handler, built against page in a session, with args
// plus the session's ID, and returns the result's text and whether it is an
// error.
func callMouseTool(t *testing.T, build func(session.BrowserSessionManager, *TimeoutConfig, *ResponseConfig) server.ToolHandlerFunc,
	page *mockMousePage, args map[string]any) (string, bool) {
	t.Helper()
	t.Cleanup(page.close)
	sess := createInteractionSessionWithMockPage(&page.mockInteractionPage)
	sess.Pages["tab-1"] = page
	mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) { return sess, true }}
	full := map[string]any{"sessionId": "sess-123"}
	for k, v := range args {
		full[k] = v
	}
	result, err := build(mgr, DefaultTimeoutConfig(), nil)(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: full},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return extractTextContent(result.Content), result.IsError
}

// TestMouseClickHandler covers mouse_click's argument checks, its viewport
// size checks, and a click.
func TestMouseClickHandler(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  map[string]any
		param string
	}{
		{"x of -1", map[string]any{"x": float64(-1), "y": float64(10)}, "x"},
		{"x at the viewport width", map[string]any{"x": float64(1280), "y": float64(10)}, "x"},
		{"y at the viewport height", map[string]any{"x": float64(10), "y": float64(720)}, "y"},
		{"x not a number", map[string]any{"x": "10", "y": float64(10)}, "x"},
		{"y missing", map[string]any{"x": float64(10)}, "y"},
		{"bad button", map[string]any{"x": float64(10), "y": float64(10), "button": "thumb"}, "button"},
		{"bad clickCount", map[string]any{"x": float64(10), "y": float64(10), "clickCount": float64(4)}, "clickCount"},
		{"both selector and ref", map[string]any{"x": float64(10), "y": float64(10), "selector": "#a", "ref": "e1"}, "selector, ref"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newMockMousePage()
			text, isErr := callMouseTool(t, MouseClickHandler, page, tc.args)
			if !isErr || !strings.HasPrefix(text, "[-32602] Invalid parameters (parameter: "+tc.param+")") {
				t.Errorf("result = %q, want [-32602] naming %s", text, tc.param)
			}
			if events := page.mouse.eventList(); len(events) != 0 {
				t.Errorf("mouse events sent: %v", events)
			}
		})
	}

	t.Run("viewport reported in the error", func(t *testing.T) {
		text, _ := callMouseTool(t, MouseClickHandler, newMockMousePage(), map[string]any{"x": float64(1280), "y": float64(10)})
		if !strings.Contains(text, "1280x720") {
			t.Errorf("result = %q, want the viewport size", text)
		}
	})

	// With no viewport size from Playwright, the page's own report is read
	// and anything but two finite numbers from 1 to 4096 is refused.
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"untrusted viewport size 1e12", map[string]any{"width": 1e12, "height": float64(720)}},
		{"untrusted viewport size NaN", map[string]any{"width": math.NaN(), "height": float64(720)}},
		{"untrusted viewport size string", map[string]any{"width": "wide", "height": float64(720)}},
		{"untrusted viewport size zero", map[string]any{"width": float64(0), "height": float64(720)}},
		{"untrusted viewport size not an object", "1280x720"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newMockMousePage()
			page.viewport = nil
			page.evaluateFunc = func(expression string, arg ...any) (any, error) {
				if expression != viewportSizeJS {
					return nil, errors.New("unexpected script")
				}
				return tc.value, nil
			}
			text, isErr := callMouseTool(t, MouseClickHandler, page, map[string]any{"x": float64(10), "y": float64(10)})
			if !isErr || !strings.HasPrefix(text, "[-32603]") {
				t.Errorf("result = %q, want [-32603]", text)
			}
			if events := page.mouse.eventList(); len(events) != 0 {
				t.Errorf("mouse events sent: %v", events)
			}
		})
	}

	t.Run("viewport size from the page", func(t *testing.T) {
		page := newMockMousePage()
		page.viewport = nil
		page.evaluateFunc = func(string, ...any) (any, error) {
			return map[string]any{"width": float64(800), "height": float64(600)}, nil
		}
		text, isErr := callMouseTool(t, MouseClickHandler, page, map[string]any{"x": float64(799), "y": float64(10)})
		if isErr {
			t.Fatalf("click failed: %s", text)
		}
		text, _ = callMouseTool(t, MouseClickHandler, newMockMouseViewportPage(page), map[string]any{"x": float64(800), "y": float64(10)})
		if !strings.Contains(text, "800x600") {
			t.Errorf("result = %q, want the page's viewport size", text)
		}
	})

	t.Run("clicks at the point and reports the target", func(t *testing.T) {
		page := newMockMousePage()
		text, isErr := callMouseTool(t, MouseClickHandler, page, map[string]any{"x": float64(400), "y": 300.5})
		if isErr {
			t.Fatalf("click failed: %s", text)
		}
		line, summaryJSON, _ := strings.Cut(text, "\n")
		if line != "Clicked at x=400,y=300.5" {
			t.Errorf("line = %q", line)
		}
		var summary stateSummary
		if err := json.Unmarshal([]byte(summaryJSON), &summary); err != nil {
			t.Fatal(err)
		}
		if summary.Action != "mouse_click" || summary.Target != "x=400,y=300.5" {
			t.Errorf("summary = %+v", summary)
		}
		events := page.mouse.eventList()
		if len(events) < minPathSteps+1 || events[len(events)-1] != "click" {
			t.Errorf("events = %v, want a path of moves then a click", events)
		}
		if last := page.mouse.moves[len(page.mouse.moves)-1]; last != (point{400, 300.5}) {
			t.Errorf("last move = %v, want the click point", last)
		}
	})
}

// newMockMouseViewportPage returns a fresh mock page with page's viewport
// settings.
func newMockMouseViewportPage(page *mockMousePage) *mockMousePage {
	fresh := newMockMousePage()
	fresh.viewport = page.viewport
	fresh.evaluateFunc = page.evaluateFunc
	return fresh
}

// TestMouseMoveHandler checks mouse_move's line and that it presses nothing.
func TestMouseMoveHandler(t *testing.T) {
	page := newMockMousePage()
	text, isErr := callMouseTool(t, MouseMoveHandler, page, map[string]any{"x": float64(10), "y": float64(20)})
	if isErr {
		t.Fatalf("move failed: %s", text)
	}
	if line, _, _ := strings.Cut(text, "\n"); line != "Moved the mouse to x=10,y=20" {
		t.Errorf("line = %q", line)
	}
	for _, e := range page.mouse.eventList() {
		if e != "move" {
			t.Errorf("mouse_move sent %q", e)
		}
	}
}

// TestMouseDragHandler covers mouse_drag's argument checks, the order of its
// events, and the release after a failure.
func TestMouseDragHandler(t *testing.T) {
	valid := map[string]any{"fromX": float64(10), "fromY": float64(10), "toX": float64(300), "toY": float64(10)}
	with := func(key string, value any) map[string]any {
		args := map[string]any{}
		for k, v := range valid {
			args[k] = v
		}
		if value == nil {
			delete(args, key)
		} else {
			args[key] = value
		}
		return args
	}
	for _, tc := range []struct {
		name  string
		args  map[string]any
		param string
	}{
		{"fromX of -1", with("fromX", float64(-1)), "fromX"},
		{"toX at the viewport width", with("toX", float64(1280)), "toX"},
		{"toY at the viewport height", with("toY", float64(720)), "toY"},
		{"fromY not a number", with("fromY", true), "fromY"},
		{"toY missing", with("toY", nil), "toY"},
		{"bad button", with("button", "thumb"), "button"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newMockMousePage()
			text, isErr := callMouseTool(t, MouseDragHandler, page, tc.args)
			if !isErr || !strings.HasPrefix(text, "[-32602] Invalid parameters (parameter: "+tc.param+")") {
				t.Errorf("result = %q, want [-32602] naming %s", text, tc.param)
			}
			if events := page.mouse.eventList(); len(events) != 0 {
				t.Errorf("mouse events sent: %v", events)
			}
		})
	}

	t.Run("presses, moves, and releases in order", func(t *testing.T) {
		page := newMockMousePage()
		text, isErr := callMouseTool(t, MouseDragHandler, page, valid)
		if isErr {
			t.Fatalf("drag failed: %s", text)
		}
		if line, _, _ := strings.Cut(text, "\n"); line != "Dragged from x=10,y=10 to x=300,y=10" {
			t.Errorf("line = %q", line)
		}
		events := page.mouse.eventList()
		down := slices.Index(events, "down")
		if down < 1 || events[len(events)-1] != "up" || slices.Index(events[down+1:], "move") != 0 {
			t.Errorf("events = %v, want moves, down, moves, up", events)
		}
	})

	t.Run("release after a failed move", func(t *testing.T) {
		page := newMockMousePage()
		page.mouse.failMoveAfterDown = 3
		text, isErr := callMouseTool(t, MouseDragHandler, page, valid)
		if !isErr || !strings.HasPrefix(text, "[-32005]") {
			t.Errorf("result = %q, want [-32005]", text)
		}
		events := page.mouse.eventList()
		if events[len(events)-1] != "up" {
			t.Errorf("events = %v, want a release last", events)
		}
	})

	t.Run("release after a failed press", func(t *testing.T) {
		page := newMockMousePage()
		page.mouse.failDown = errors.New("target closed")
		text, isErr := callMouseTool(t, MouseDragHandler, page, valid)
		if !isErr || !strings.HasPrefix(text, "[-32005]") {
			t.Errorf("result = %q, want [-32005]", text)
		}
		events := page.mouse.eventList()
		if events[len(events)-1] != "up" || slices.Index(events, "down") != len(events)-2 {
			t.Errorf("events = %v, want down then up last", events)
		}
	})
}

// TestMouseToolDescriptions checks that each mouse tool's description names
// every error code it returns and the state summary's fields, in two to four
// sentences, ends with openedTabDescription, and does not mention challenges;
// and that with mouse_click disabled no served description names it.
func TestMouseToolDescriptions(t *testing.T) {
	t.Cleanup(func() { mcperrors.SetEnabledTools(nil) })
	mcperrors.SetEnabledTools(nil)
	challengeWords := regexp.MustCompile(`(?i)challenge|captcha`)
	for _, tool := range []mcp.Tool{MouseClickTool(), MouseMoveTool(), MouseDragTool()} {
		t.Run(tool.Name, func(t *testing.T) {
			desc := tool.Description
			for _, want := range []string{"[-32001]", "[-32602]", "[-32002]", "[-32003]", "[-32005]", "newConsoleErrors", "failedRequests", "screenshot"} {
				if !strings.Contains(desc, want) {
					t.Errorf("description does not contain %q: %q", want, desc)
				}
			}
			if n := countSentences(desc); n < 2 || n > 4 {
				t.Errorf("description is %d sentences, want two to four: %q", n, desc)
			}
			if first, _, _ := strings.Cut(desc, ". "); !strings.Contains(first, stateSummaryDescription) {
				t.Errorf("first sentence %q does not list the state summary fields", first)
			}
			if !strings.HasSuffix(desc, openedTabDescription()) {
				t.Errorf("description does not end with openedTabDescription: %q", desc)
			}
			for key, text := range descriptionTexts([]server.ServerTool{{Tool: tool}}) {
				if challengeWords.MatchString(text) {
					t.Errorf("%s mentions challenges: %q", key, text)
				}
			}
		})
	}

	t.Run("mouse_click disabled", func(t *testing.T) {
		var enabled []string
		for _, name := range AllToolNames {
			if name != "mouse_click" {
				enabled = append(enabled, name)
			}
		}
		for key, text := range descriptionTexts(servedTools(enabled)) {
			if namesTool(text, "mouse_click") {
				t.Errorf("%s names mouse_click, which is disabled: %q", key, text)
			}
		}
	})
}
