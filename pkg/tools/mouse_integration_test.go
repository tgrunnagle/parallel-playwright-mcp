//go:build integration

package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// mouseEventRecorderJS records the mouse events the document sees, with
// their viewport coordinates and times, in window.__ev.
const mouseEventRecorderJS = `<script>
window.__ev = [];
for (const type of ['mousemove', 'mousedown', 'mouseup', 'click']) {
	document.addEventListener(type, (e) => window.__ev.push({type, x: e.clientX, y: e.clientY, t: performance.now()}), true);
}
</script>`

// recordedMouseEvent is one entry of window.__ev.
type recordedMouseEvent struct {
	Type string  `json:"type"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	T    float64 `json:"t"`
}

// mouseEvents returns the events the active page recorded.
func (h *refHarness) mouseEvents() []recordedMouseEvent {
	h.t.Helper()
	raw, err := json.Marshal(h.eval("window.__ev"))
	if err != nil {
		h.t.Fatal(err)
	}
	var events []recordedMouseEvent
	if err := json.Unmarshal(raw, &events); err != nil {
		h.t.Fatal(err)
	}
	return events
}

// resetMouseEvents empties window.__ev.
func (h *refHarness) resetMouseEvents() {
	h.t.Helper()
	h.eval("window.__ev = []")
}

// movesBeforeDown returns the mousemove events before the first mousedown,
// and the mousedown, failing the test when there is none.
func movesBeforeDown(t *testing.T, events []recordedMouseEvent) ([]recordedMouseEvent, recordedMouseEvent) {
	t.Helper()
	var moves []recordedMouseEvent
	for _, e := range events {
		switch e.Type {
		case "mousemove":
			moves = append(moves, e)
		case "mousedown":
			return moves, e
		}
	}
	t.Fatalf("no mousedown in %v", events)
	return nil, recordedMouseEvent{}
}

// rect is an element's client rectangle.
type rect struct {
	X, Y, Width, Height float64
}

// centre returns the rectangle's centre.
func (r rect) centre() point { return point{r.X + r.Width/2, r.Y + r.Height/2} }

// rectOf reads the client rectangle of the element selector matches on the
// active page.
func (h *refHarness) rectOf(selector string) rect {
	h.t.Helper()
	raw, err := h.page().Evaluate(`(s) => { const r = document.querySelector(s).getBoundingClientRect(); return {x: r.x, y: r.y, width: r.width, height: r.height}; }`, selector)
	if err != nil {
		h.t.Fatal(err)
	}
	m, _ := raw.(map[string]any)
	return rect{X: toFloat(m["x"]), Y: toFloat(m["y"]), Width: toFloat(m["width"]), Height: toFloat(m["height"])}
}

// mouseTestPages serves the mouse tool fixtures. frameOrigin is the origin of
// the second server, whose /shadow page the /frame-host page embeds.
func mouseTestPages(t *testing.T, frameOrigin string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	page := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, "<!DOCTYPE html><html><head><title>%s</title></head><body style=\"margin:0\">%s%s</body></html>", path, body, mouseEventRecorderJS)
		})
	}
	page("/frame-host", `<a id="blank" href="/opened" target="_blank" style="position:absolute;left:20px;top:20px;font-size:20px">Open</a>`+
		`<iframe id="f" src="`+frameOrigin+`/shadow" style="position:absolute;left:100px;top:100px;width:300px;height:200px;border:0"></iframe>`)
	page("/opened", `<h1>Opened</h1>`)
	page("/slider", `<div id="track" role="slider" aria-label="Volume" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0"
		style="position:absolute;left:100px;top:200px;width:400px;height:20px;background:#ccc"></div>
		<script>
		window.__value = 0;
		let dragging = false;
		const track = document.getElementById('track');
		const set = (e) => {
			const r = track.getBoundingClientRect();
			window.__value = Math.max(0, Math.min(100, (e.clientX - r.left) / r.width * 100));
		};
		track.addEventListener('mousedown', (e) => { dragging = true; set(e); });
		document.addEventListener('mousemove', (e) => { if (dragging) set(e); });
		document.addEventListener('mouseup', () => { dragging = false; });
		</script>`)
	page("/hover", `<style>#h { position:absolute; left:300px; top:300px; width:100px; height:100px; background: rgb(0, 0, 255); }
		#h:hover { background: rgb(255, 0, 0); }</style><div id="h"></div>`)
	page("/far", `<div style="height:2000px"></div>
		<div id="far" style="width:100px;height:50px;background:#eee" onclick="window.__off = [event.offsetX, event.offsetY]"></div>`)
	page("/button", `<button id="b" style="position:absolute;left:200px;top:150px;width:120px;height:40px">B</button>`)
	page("/wide", `<div id="right" style="position:absolute;left:2100px;top:250px;width:100px;height:100px;background:#eee" onclick="window.__clicked = true"></div>`)
	page("/square", `<div id="sq" style="position:absolute;left:300px;top:200px;width:40px;height:40px;background:rgb(255,0,0)" onclick="window.__sq = true"></div>`)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// framePages serves the cross-origin frame: a checkbox in a closed shadow
// root, which window.__cb points at so the test can read it.
func framePages(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/shadow", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><body style="margin:0"><div id="host"></div><script>
		const root = document.getElementById('host').attachShadow({mode: 'closed'});
		root.innerHTML = '<input type="checkbox" id="cb" style="width:30px;height:30px;margin:40px">';
		window.__cb = root.querySelector('#cb');
		</script>`+mouseEventRecorderJS+`</body></html>`)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// TestMouseToolsIntegration checks mouse_click, mouse_move, and mouse_drag in
// a real browser.
func TestMouseToolsIntegration(t *testing.T) {
	frames := framePages(t)
	// The frame is served from localhost and the host page from 127.0.0.1,
	// two origins.
	frameURL, err := url.Parse(frames.URL)
	if err != nil {
		t.Fatal(err)
	}
	frameOrigin := "http://localhost:" + frameURL.Port()
	ts := mouseTestPages(t, frameOrigin)
	h := newRefHarness(t)
	navigate := func(path string) {
		t.Helper()
		h.mustCall("navigate", map[string]any{"url": ts.URL + path})
	}

	t.Run("click reaches a closed shadow root in a cross-origin frame", func(t *testing.T) {
		navigate("/frame-host")
		var frame playwright.Frame
		for _, f := range h.page().Frames() {
			if strings.HasPrefix(f.URL(), frameOrigin) {
				frame = f
			}
		}
		if frame == nil {
			t.Fatal("cross-origin frame not found")
		}
		raw, err := frame.Evaluate(`() => { const r = window.__cb.getBoundingClientRect(); return {x: r.x + r.width / 2, y: r.y + r.height / 2}; }`)
		if err != nil {
			t.Fatal(err)
		}
		inner, _ := raw.(map[string]any)
		frameBox := h.rectOf("#f")
		x, y := math.Round(frameBox.X+toFloat(inner["x"])), math.Round(frameBox.Y+toFloat(inner["y"]))

		h.resetMouseEvents()
		result := h.mustCall("mouse_click", map[string]any{"x": x, "y": y})
		if checked, err := frame.Evaluate(`() => window.__cb.checked`); err != nil || checked != true {
			t.Errorf("checkbox checked = %v, %v; want true", checked, err)
		}
		summary := summaryOf(t, result)
		wantTarget := fmt.Sprintf("x=%v,y=%v", x, y)
		if summary.Action != "mouse_click" || summary.Target != wantTarget {
			t.Errorf("summary action %q target %q, want mouse_click and %q", summary.Action, summary.Target, wantTarget)
		}
		if !strings.Contains(extractTextContent(result.Content), `"action":"mouse_click"`) {
			t.Errorf("result text lacks the action: %s", extractTextContent(result.Content))
		}
		// The pointer crossed the host page and then the frame: count the
		// mousemove events both saw before the press, which the frame saw.
		moves := 0
		for _, e := range h.mouseEvents() {
			if e.Type == "mousemove" {
				moves++
			}
		}
		frameEvents, err := frame.Evaluate("window.__ev")
		if err != nil {
			t.Fatal(err)
		}
		frameJSON, _ := json.Marshal(frameEvents)
		var inFrame []recordedMouseEvent
		if err := json.Unmarshal(frameJSON, &inFrame); err != nil {
			t.Fatal(err)
		}
		framed, _ := movesBeforeDown(t, inFrame)
		if moves+len(framed) < minPathSteps {
			t.Errorf("%d mousemove events before the press (%d on the host page, %d in the frame), want at least %d", moves+len(framed), moves, len(framed), minPathSteps)
		}

		// A target="_blank" link opens a tab, which the summary reports.
		link := h.rectOf("#blank").centre()
		opened := summaryOf(t, h.mustCall("mouse_click", map[string]any{"x": math.Round(link.X), "y": math.Round(link.Y)}))
		if opened.OpenedTabID == "" || !strings.HasSuffix(opened.OpenedTab, "/opened") {
			t.Errorf("summary openedTab %q openedTabId %q, want the opened tab", opened.OpenedTab, opened.OpenedTabID)
		}
	})

	t.Run("drag moves a slider", func(t *testing.T) {
		navigate("/slider")
		h.resetMouseEvents()
		h.mustCall("mouse_drag", map[string]any{"fromX": float64(101), "fromY": float64(210), "toX": float64(495), "toY": float64(210)})
		if v := toFloat(h.eval("window.__value")); v <= 90 {
			t.Errorf("slider value = %v, want above 90", v)
		}
		var order []string
		for _, e := range h.mouseEvents() {
			if e.Type == "click" || (e.Type == "mousemove" && len(order) == 0) {
				continue
			}
			if n := len(order); n > 0 && order[n-1] == e.Type {
				continue
			}
			order = append(order, e.Type)
		}
		if strings.Join(order, ",") != "mousedown,mousemove,mouseup" {
			t.Errorf("event order after the first press = %v, want mousedown, mousemove, mouseup", order)
		}
	})

	t.Run("move hovers", func(t *testing.T) {
		navigate("/hover")
		h.mustCall("mouse_move", map[string]any{"x": float64(350), "y": float64(350)})
		if bg := h.eval(`getComputedStyle(document.getElementById('h')).backgroundColor`); bg != "rgb(255, 0, 0)" {
			t.Errorf("background = %v, want the :hover style rgb(255, 0, 0)", bg)
		}
	})

	t.Run("element-relative offsets", func(t *testing.T) {
		navigate("/slider")
		ref := h.mustRefs(h.snapshot(), "slider", "Volume", 1)[0]
		result := h.mustCall("mouse_drag", map[string]any{"ref": ref, "fromX": float64(0), "fromY": float64(10), "toX": float64(400), "toY": float64(10)})
		if v := toFloat(h.eval("window.__value")); v != 100 {
			t.Errorf("slider value = %v, want the maximum 100", v)
		}
		if target := summaryOf(t, result).Target; target != "ref="+ref+" x=0,y=10 to x=400,y=10" {
			t.Errorf("summary target = %q", target)
		}

		navigate("/far")
		h.mustCall("mouse_click", map[string]any{"selector": "#far", "x": float64(30), "y": float64(20)})
		off, _ := h.eval("window.__off").([]any)
		if len(off) != 2 || math.Abs(toFloat(off[0])-30) > 1 || math.Abs(toFloat(off[1])-20) > 1 {
			t.Errorf("click offset = %v, want about [30 20]", off)
		}
	})

	t.Run("target failures", func(t *testing.T) {
		navigate("/slider")
		h.resetMouseEvents()

		text := extractTextContent(h.call("mouse_click", map[string]any{"selector": "#track", "x": float64(401), "y": float64(10)}).Content)
		if !strings.HasPrefix(text, "[-32602] Invalid parameters (parameter: x)") || !strings.Contains(text, "400x20") {
			t.Errorf("offset outside the box = %q, want [-32602] naming x and the box size", text)
		}
		text = extractTextContent(h.call("mouse_drag", map[string]any{"selector": "#track", "fromX": float64(0), "fromY": float64(10), "toX": float64(10), "toY": float64(21)}).Content)
		if !strings.HasPrefix(text, "[-32602] Invalid parameters (parameter: toY)") {
			t.Errorf("drag offset outside the box = %q, want [-32602] naming toY", text)
		}

		start := time.Now()
		text = extractTextContent(h.call("mouse_click", map[string]any{"ref": "e9999", "x": float64(1), "y": float64(1)}).Content)
		if !strings.HasPrefix(text, "[-32002]") || time.Since(start) > 2*time.Second {
			t.Errorf("stale ref = %q after %v, want [-32002] at once", text, time.Since(start))
		}

		text = extractTextContent(h.call("mouse_move", map[string]any{"selector": "#track", "ref": "e1", "x": float64(1), "y": float64(1)}).Content)
		if !strings.HasPrefix(text, "[-32602] Invalid parameters (parameter: selector, ref)") {
			t.Errorf("selector and ref = %q, want [-32602]", text)
		}

		if events := h.mouseEvents(); len(events) != 0 {
			t.Errorf("mouse events sent: %v", events)
		}
	})

	t.Run("path starts at the pointer position", func(t *testing.T) {
		navigate("/button")
		h.mustCall("mouse_move", map[string]any{"x": float64(100), "y": float64(100)})
		h.resetMouseEvents()
		h.mustCall("mouse_click", map[string]any{"x": float64(400), "y": float64(300)})
		moves, down := movesBeforeDown(t, h.mouseEvents())
		if len(moves) < 5 {
			t.Fatalf("%d mousemove events before mousedown, want at least 5", len(moves))
		}
		if first := moves[0]; math.Hypot(first.X-100, first.Y-100) > 30 {
			t.Errorf("first mousemove at (%v, %v), want near (100, 100)", first.X, first.Y)
		}
		if last := moves[len(moves)-1]; math.Abs(last.X-400) > 0.5 || math.Abs(last.Y-300) > 0.5 || down.X != last.X || down.Y != last.Y {
			t.Errorf("last mousemove at (%v, %v), mousedown at (%v, %v); want both at (400, 300)", last.X, last.Y, down.X, down.Y)
		}
	})

	t.Run("path starts where click left the pointer", func(t *testing.T) {
		navigate("/button")
		h.mustCall("click", map[string]any{"selector": "#b"})
		centre := h.rectOf("#b").centre()
		h.resetMouseEvents()
		h.mustCall("mouse_move", map[string]any{"x": float64(700), "y": float64(500)})
		events := h.mouseEvents()
		if len(events) == 0 {
			t.Fatal("no mousemove recorded")
		}
		if first := events[0]; math.Hypot(first.X-centre.X, first.Y-centre.Y) > 30 {
			t.Errorf("first mousemove at (%v, %v), want near the button's centre %v", first.X, first.Y, centre)
		}
	})

	t.Run("path shortened by the deadline", func(t *testing.T) {
		wide := *h
		wide.t = t
		wide.sessionID = ""
		created := wide.call("session_create", map[string]any{"viewport": map[string]any{"width": float64(2200), "height": float64(600)}})
		if created.IsError {
			t.Fatalf("session_create failed: %s", extractTextContent(created.Content))
		}
		wide.sessionID = strings.TrimPrefix(extractTextContent(created.Content), "Created session: ")
		t.Cleanup(func() { h.mgr.CloseSession(context.Background(), wide.sessionID) })

		wide.mustCall("navigate", map[string]any{"url": ts.URL + "/wide"})
		wide.mustCall("mouse_move", map[string]any{"x": float64(50), "y": float64(300)})
		start := time.Now()
		result := wide.call("mouse_click", map[string]any{"x": float64(2150), "y": float64(300), "timeout": float64(1000)})
		elapsed := time.Since(start)
		if result.IsError {
			t.Fatalf("mouse_click failed: %s", extractTextContent(result.Content))
		}
		t.Logf("mouse_click took %v", elapsed)
		if elapsed >= time.Second {
			t.Errorf("mouse_click took %v, over its 1000ms timeout", elapsed)
		}
		if clicked := wide.eval("window.__clicked === true"); clicked != true {
			t.Error("the target was not clicked")
		}
	})

	t.Run("screenshot is in CSS pixels", func(t *testing.T) {
		pw, err := playwright.Run()
		if err != nil {
			t.Fatalf("starting a second Playwright driver failed: %v", err)
		}
		t.Cleanup(func() { pw.Stop() })
		b, err := pw.Chromium.Launch(playwright.BrowserTypeLaunchOptions{Headless: playwright.Bool(true)})
		if err != nil {
			t.Fatalf("launching Chromium failed: %v", err)
		}
		t.Cleanup(func() { b.Close() })
		bctx, err := b.NewContext(playwright.BrowserNewContextOptions{
			DeviceScaleFactor: playwright.Float(2),
			Viewport:          &playwright.Size{Width: 800, Height: 600},
		})
		if err != nil {
			t.Fatal(err)
		}
		page, err := bctx.NewPage()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := page.Goto(ts.URL + "/square"); err != nil {
			t.Fatal(err)
		}
		sess := &session.BrowserSession{ID: "sess-dsf", ActiveTabID: "tab-1", Pages: map[string]playwright.Page{"tab-1": page}}
		mgr := &mockSessionManager{getSessionFunc: func(string) (*session.BrowserSession, bool) { return sess, true }}
		ctx := context.Background()

		shot, err := ScreenshotHandler(mgr, DefaultTimeoutConfig())(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "screenshot", Arguments: map[string]any{"sessionId": "sess-dsf"}},
		})
		if err != nil || shot.IsError {
			t.Fatalf("screenshot failed: %v %s", err, extractTextContent(shot.Content))
		}
		var imageContent mcp.ImageContent
		for _, block := range shot.Content {
			if img, ok := block.(mcp.ImageContent); ok {
				imageContent = img
			}
		}
		if imageContent.Data == "" {
			t.Fatalf("no image block in %v", shot.Content)
		}
		data, err := base64.StdEncoding.DecodeString(imageContent.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if w := img.Bounds().Dx(); w != 800 {
			t.Fatalf("screenshot is %d pixels wide, want the viewport's CSS width 800", w)
		}

		// Find the red square in the image and click its centre.
		minX, minY, maxX, maxY := math.MaxInt, math.MaxInt, -1, -1
		for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
			for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
				r, g, bl, _ := img.At(x, y).RGBA()
				if r>>8 > 200 && g>>8 < 60 && bl>>8 < 60 {
					minX, minY, maxX, maxY = min(minX, x), min(minY, y), max(maxX, x), max(maxY, y)
				}
			}
		}
		if maxX < 0 {
			t.Fatal("red square not found in the screenshot")
		}
		cx, cy := float64(minX+maxX)/2, float64(minY+maxY)/2
		click, err := MouseClickHandler(mgr, DefaultTimeoutConfig(), nil)(ctx, mcp.CallToolRequest{
			Params: mcp.CallToolParams{Name: "mouse_click", Arguments: map[string]any{"sessionId": "sess-dsf", "x": cx, "y": cy}},
		})
		if err != nil || click.IsError {
			t.Fatalf("mouse_click failed: %v %s", err, extractTextContent(click.Content))
		}
		if hit, err := page.Evaluate("window.__sq === true"); err != nil || hit != true {
			t.Errorf("square clicked = %v, %v; want true (clicked at %v, %v)", hit, err, cx, cy)
		}
	})
}
