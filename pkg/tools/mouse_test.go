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
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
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
		for _, x := range []any{float64(1280), "10", true} {
			text, _ := callMouseTool(t, MouseClickHandler, newMockMousePage(), map[string]any{"x": x, "y": float64(10)})
			if !strings.Contains(text, "1280x720") {
				t.Errorf("x %v: result = %q, want the viewport size", x, text)
			}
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

	t.Run("viewport read past the deadline", func(t *testing.T) {
		page := newMockMousePage()
		page.viewport = nil
		page.evaluateFunc = func(string, ...any) (any, error) {
			time.Sleep(300 * time.Millisecond)
			return map[string]any{"width": float64(800), "height": float64(600)}, nil
		}
		text, isErr := callMouseTool(t, MouseClickHandler, page, map[string]any{"x": float64(10), "y": float64(10), "timeout": float64(50)})
		if !isErr || !strings.HasPrefix(text, "[-32003]") {
			t.Errorf("result = %q, want a [-32003] timeout", text)
		}
		if events := page.mouse.eventList(); len(events) != 0 {
			t.Errorf("mouse events sent: %v", events)
		}
	})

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

// TestMouseMoveHandler checks mouse_move's argument checks, its line, and
// that it presses nothing.
func TestMouseMoveHandler(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  map[string]any
		param string
	}{
		{"x of -1", map[string]any{"x": float64(-1), "y": float64(10)}, "x"},
		{"x at the viewport width", map[string]any{"x": float64(1280), "y": float64(10)}, "x"},
		{"y not a number", map[string]any{"x": float64(10), "y": "10"}, "y"},
		{"x missing", map[string]any{"y": float64(10)}, "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := newMockMousePage()
			text, isErr := callMouseTool(t, MouseMoveHandler, page, tc.args)
			if !isErr || !strings.HasPrefix(text, "[-32602] Invalid parameters (parameter: "+tc.param+")") {
				t.Errorf("result = %q, want [-32602] naming %s", text, tc.param)
			}
			if events := page.mouse.eventList(); len(events) != 0 {
				t.Errorf("mouse events sent: %v", events)
			}
		})
	}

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

	t.Run("no release after a failed press", func(t *testing.T) {
		page := newMockMousePage()
		page.mouse.failDown = errors.New("target closed")
		text, isErr := callMouseTool(t, MouseDragHandler, page, valid)
		if !isErr || !strings.HasPrefix(text, "[-32005]") {
			t.Errorf("result = %q, want [-32005]", text)
		}
		events := page.mouse.eventList()
		if events[len(events)-1] != "down" || slices.Contains(events, "up") {
			t.Errorf("events = %v, want the failed press last and no release", events)
		}
	})

	t.Run("release waits for a press the deadline abandoned", func(t *testing.T) {
		page := newMockMousePage()
		t.Cleanup(page.close)
		page.mouse.downDelay = 300 * time.Millisecond
		sess := createInteractionSessionWithMockPage(&page.mockInteractionPage)
		sess.Pages["tab-1"] = page
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) { return sess, true }}
		args := map[string]any{"sessionId": "sess-123", "timeout": float64(150)}
		for k, v := range valid {
			args[k] = v
		}
		result, err := MouseDragHandler(mgr, DefaultTimeoutConfig(), nil)(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: args},
		})
		if err != nil || !result.IsError || !strings.HasPrefix(extractTextContent(result.Content), "[-32003]") {
			t.Fatalf("result = %v %v, want a [-32003] timeout", extractTextContent(result.Content), err)
		}
		events := page.mouse.eventList()
		if len(events) < 2 || events[len(events)-2] != "down" || events[len(events)-1] != "up" {
			t.Errorf("events = %v, want the abandoned press, then the release", events)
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

// boxLocator is a mockLocator with a bounding box.
type boxLocator struct {
	*mockLocator
	box *playwright.Rect
}

func (b *boxLocator) BoundingBox(...playwright.LocatorBoundingBoxOptions) (*playwright.Rect, error) {
	return b.box, nil
}

// TestHumanizedClickAndHover checks that, with HumanizeInput on, click and
// hover follow a pointer path to a point in the element's central half and
// act there, and that the point becomes the tab's pointer position.
func TestHumanizedClickAndHover(t *testing.T) {
	box := &playwright.Rect{X: 100, Y: 200, Width: 80, Height: 40}
	for _, tc := range []struct {
		tool  string
		build func(session.BrowserSessionManager, *TimeoutConfig, *ResponseConfig) server.ToolHandlerFunc
	}{
		{"click", ClickHandler},
		{"hover", HoverHandler},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			var position *playwright.Position
			loc := &boxLocator{box: box, mockLocator: &mockLocator{
				clickFunc: func(opts playwright.LocatorClickOptions) error { position = opts.Position; return nil },
				hoverFunc: func(opts playwright.LocatorHoverOptions) error { position = opts.Position; return nil },
			}}
			page := newMockMousePage()
			t.Cleanup(page.close)
			page.locatorFunc = func(string, ...playwright.PageLocatorOptions) playwright.Locator { return loc }
			sess := createInteractionSessionWithMockPage(&page.mockInteractionPage)
			sess.Pages["tab-1"] = page
			mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) { return sess, true }}
			result, err := tc.build(mgr, DefaultTimeoutConfig(), &ResponseConfig{HumanizeInput: true})(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Arguments: map[string]any{"sessionId": "sess-123", "selector": "#b"}},
			})
			if err != nil || result.IsError {
				t.Fatalf("%s failed: %v %s", tc.tool, err, extractTextContent(result.Content))
			}
			if position == nil {
				t.Fatal("the action got no Position")
			}
			if position.X < box.Width/4 || position.X > box.Width*3/4 || position.Y < box.Height/4 || position.Y > box.Height*3/4 {
				t.Errorf("Position = %+v, want inside the central half of %vx%v", *position, box.Width, box.Height)
			}
			at := point{box.X + position.X, box.Y + position.Y}
			moves := page.mouse.moves
			if len(moves) < minPathSteps || moves[len(moves)-1] != at {
				t.Errorf("moves = %v, want a path ending at %v", moves, at)
			}
			if got, _ := pointers.get(page); got != at {
				t.Errorf("pointer position = %v, want %v", got, at)
			}
		})
	}

	t.Run("a failed move fails the click", func(t *testing.T) {
		clicked := false
		loc := &boxLocator{box: box, mockLocator: &mockLocator{
			clickFunc: func(playwright.LocatorClickOptions) error { clicked = true; return nil },
		}}
		page := newMockMousePage()
		t.Cleanup(page.close)
		page.mouse.failMove = func(n int) error {
			if n == 2 {
				return errors.New("target closed")
			}
			return nil
		}
		page.locatorFunc = func(string, ...playwright.PageLocatorOptions) playwright.Locator { return loc }
		sess := createInteractionSessionWithMockPage(&page.mockInteractionPage)
		sess.Pages["tab-1"] = page
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) { return sess, true }}
		result, err := ClickHandler(mgr, DefaultTimeoutConfig(), &ResponseConfig{HumanizeInput: true})(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]any{"sessionId": "sess-123", "selector": "#b"}},
		})
		if err != nil || !result.IsError || !strings.HasPrefix(extractTextContent(result.Content), "[-32005]") {
			t.Errorf("result = %v %v, want [-32005]", extractTextContent(result.Content), err)
		}
		if clicked {
			t.Error("the element was clicked after the approach failed")
		}
	})

	t.Run("off records the box centre and sends no path", func(t *testing.T) {
		loc := &boxLocator{box: box, mockLocator: &mockLocator{}}
		page := newMockMousePage()
		t.Cleanup(page.close)
		page.locatorFunc = func(string, ...playwright.PageLocatorOptions) playwright.Locator { return loc }
		sess := createInteractionSessionWithMockPage(&page.mockInteractionPage)
		sess.Pages["tab-1"] = page
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) { return sess, true }}
		result, err := ClickHandler(mgr, DefaultTimeoutConfig(), nil)(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]any{"sessionId": "sess-123", "selector": "#b"}},
		})
		if err != nil || result.IsError {
			t.Fatalf("click failed: %v %s", err, extractTextContent(result.Content))
		}
		if len(page.mouse.moves) != 0 {
			t.Errorf("moves = %v, want none", page.mouse.moves)
		}
		if got, _ := pointers.get(page); got != (point{140, 220}) {
			t.Errorf("pointer position = %v, want the box centre {140 220}", got)
		}
	})
}

// TestTypeHumanly checks that a humanized fill types every key with pauses
// of at least minKeyPause, and shrinks them to fit a near deadline.
func TestTypeHumanly(t *testing.T) {
	type key struct {
		text string
		at   time.Time
	}
	record := func(keys *[]key) *mockLocator {
		return &mockLocator{pressSequentiallyFunc: func(text string, _ playwright.LocatorPressSequentiallyOptions) error {
			*keys = append(*keys, key{text, time.Now()})
			return nil
		}}
	}

	t.Run("pauses between keys", func(t *testing.T) {
		var keys []key
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := typeHumanly(ctx, record(&keys), "héllo", seededRand(1)); err != nil {
			t.Fatal(err)
		}
		var typed string
		for i, k := range keys {
			typed += k.text
			if i > 0 && k.at.Sub(keys[i-1].at) < minKeyPause {
				t.Errorf("key %d came %v after the previous one, want at least %v", i, k.at.Sub(keys[i-1].at), minKeyPause)
			}
		}
		if typed != "héllo" || len(keys) != 5 {
			t.Errorf("typed %q in %d keys, want héllo in 5", typed, len(keys))
		}
	})

	t.Run("pauses shrink to the deadline", func(t *testing.T) {
		var keys []key
		ctx, cancel := context.WithTimeout(context.Background(), keyReserve+300*time.Millisecond)
		defer cancel()
		value := strings.Repeat("a", 40)
		start := time.Now()
		if err := typeHumanly(ctx, record(&keys), value, seededRand(1)); err != nil {
			t.Fatal(err)
		}
		if len(keys) != len(value) {
			t.Errorf("typed %d keys, want %d", len(keys), len(value))
		}
		if elapsed := time.Since(start); elapsed >= keyReserve+300*time.Millisecond {
			t.Errorf("typing took %v, want it done before the deadline", elapsed)
		}
	})

	t.Run("a failed key stops typing", func(t *testing.T) {
		calls := 0
		loc := &mockLocator{pressSequentiallyFunc: func(string, playwright.LocatorPressSequentiallyOptions) error {
			calls++
			if calls == 2 {
				return errors.New("element is not attached")
			}
			return nil
		}}
		if err := typeHumanly(context.Background(), loc, "abc", seededRand(1)); err == nil || calls != 2 {
			t.Errorf("typeHumanly = %v after %d keys, want an error after 2", err, calls)
		}
	})
}

// TestTypesKeys checks which elements a humanized fill types into.
func TestTypesKeys(t *testing.T) {
	for _, tc := range []struct {
		kind  any
		value string
		want  bool
	}{
		{"input", "hello", true},
		{"other", "hello", true},
		{"other", "two\nlines", true},
		{"other", "a\r\nb", true},
		{"other", "a\tb", false},
		{"input", "a\tb", false},
		{"input", "two\nlines", false},
		{"input", "a\rb", false},
		{"value", "2024-01-15", false},
		{"unexpected", "hello", false},
		{nil, "hello", false},
		{42.0, "hello", false},
	} {
		if got := typesKeys(tc.kind, tc.value); got != tc.want {
			t.Errorf("typesKeys(%v, %q) = %v, want %v", tc.kind, tc.value, got, tc.want)
		}
	}
}

// TestTypedValue checks that a humanized fill types each line break once.
func TestTypedValue(t *testing.T) {
	for in, want := range map[string]string{
		"a\r\nb":     "a\nb",
		"a\rb":       "a\nb",
		"a\nb":       "a\nb",
		"a\r\n\r\nb": "a\n\nb",
		"plain":      "plain",
	} {
		if got := typedValue(in); got != want {
			t.Errorf("typedValue(%q) = %q, want %q", in, got, want)
		}
	}
}
