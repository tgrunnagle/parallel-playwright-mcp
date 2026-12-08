package tools

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// mouseUseDescription is the second sentence of each mouse tool's
// description: when to use it, and how the pointer moves.
const mouseUseDescription = "Use it for a widget that selectors and refs do not reach, such as a canvas, a slider, " +
	"or content in a closed shadow root or in a frame from another site; " +
	"the pointer travels a curved, human-paced path from where it last was."

// mouseTargetDescription states the coordinate contract of the mouse tools
// and the error codes they return. It ends each description before
// openedTabDescription.
func mouseTargetDescription() string {
	return "Without selector or ref, coordinates are CSS pixels from the viewport's top-left" +
		errors.ToolClause("screenshot", ", the pixels of a viewport screenshot") +
		", and with one of them, offsets from the element's top-left once it is scrolled into view; " +
		"a point outside the viewport, an offset outside the element's box, an invalid argument, or both selector and ref returns [-32602]; " +
		"a stale ref fails at once with [-32002], as does a selector matching several elements or an element with no box; " +
		"a selector that matches nothing waits for the timeout and returns [-32003], as does a call that runs out of time; " +
		"a viewport size that cannot be read returns [-32603], any other failed action [-32005], and an unknown sessionId [-32001]."
}

// mouseSelectorDescription and mouseRefDescription describe the optional
// element the coordinates of a mouse tool are relative to.
const mouseSelectorDescription = "Optional element the coordinates are offsets into; it is scrolled into view first. " +
	"Give at most one of selector or ref. " + selectorSyntaxDescription

func mouseRefDescription() string {
	return "Optional element the coordinates are offsets into; give at most one of selector or ref. " + refParamDescription()
}

// coordinateDescription describes a coordinate parameter of a mouse tool.
func coordinateDescription(axis, edge, which string) string {
	return fmt.Sprintf("%s coordinate of the %s in CSS pixels: from the viewport's %s edge, or with selector or ref, from the element's %s edge",
		axis, which, edge, edge)
}

// mouseToolOptions are the parameters every mouse tool shares.
func mouseToolOptions() []mcp.ToolOption {
	return []mcp.ToolOption{
		pageActionHints.option(),
		timeoutParam(TimeoutElement),
		mcp.WithString("sessionId",
			mcp.Required(),
			mcp.Description("Browser session ID"),
		),
		mcp.WithString("selector", mcp.Description(mouseSelectorDescription)),
		mcp.WithString("ref", mcp.Description(mouseRefDescription())),
		mcp.WithBoolean("includeSnapshot", mcp.Description(includeSnapshotDescription())),
	}
}

// buttonParam is the button parameter of mouse_click and mouse_drag.
func buttonParam() mcp.ToolOption {
	return mcp.WithString("button",
		mcp.Description("Mouse button to use: left, right, or middle (default: left)"),
		mcp.Enum(clickButtons...),
	)
}

// MouseClickTool returns the mouse_click MCP tool definition.
func MouseClickTool() mcp.Tool {
	opts := append(mouseToolOptions(),
		mcp.WithDescription("Move the mouse to a point and click there, and return "+stateSummaryDescription+". "+
			mouseUseDescription+" "+
			mouseTargetDescription()+
			" "+openedTabDescription()),
		mcp.WithNumber("x", mcp.Required(), mcp.Description(coordinateDescription("X", "left", "point"))),
		mcp.WithNumber("y", mcp.Required(), mcp.Description(coordinateDescription("Y", "top", "point"))),
		buttonParam(),
		mcp.WithNumber("clickCount",
			mcp.Description(fmt.Sprintf("Number of clicks, a whole number from 1 to %d: 2 for a double click, 3 for a triple click (default: 1)", maxClickCount)),
			mcp.Min(1),
			mcp.Max(maxClickCount),
		),
	)
	return mcp.NewTool("mouse_click", opts...)
}

// MouseMoveTool returns the mouse_move MCP tool definition.
func MouseMoveTool() mcp.Tool {
	opts := append(mouseToolOptions(),
		mcp.WithDescription("Move the mouse to a point without clicking, for example to show a hover state, and return "+stateSummaryDescription+". "+
			mouseUseDescription+" "+
			mouseTargetDescription()+
			" "+openedTabDescription()),
		mcp.WithNumber("x", mcp.Required(), mcp.Description(coordinateDescription("X", "left", "point"))),
		mcp.WithNumber("y", mcp.Required(), mcp.Description(coordinateDescription("Y", "top", "point"))),
	)
	return mcp.NewTool("mouse_move", opts...)
}

// MouseDragTool returns the mouse_drag MCP tool definition.
func MouseDragTool() mcp.Tool {
	opts := append(mouseToolOptions(),
		mcp.WithDescription("Press a mouse button at one point, move to another, and release it there, as on a slider or for drag and drop, and return "+stateSummaryDescription+". "+
			mouseUseDescription+" "+
			mouseTargetDescription()+
			" "+openedTabDescription()),
		mcp.WithNumber("fromX", mcp.Required(), mcp.Description(coordinateDescription("X", "left", "start point"))),
		mcp.WithNumber("fromY", mcp.Required(), mcp.Description(coordinateDescription("Y", "top", "start point"))),
		mcp.WithNumber("toX", mcp.Required(), mcp.Description(coordinateDescription("X", "left", "end point"))),
		mcp.WithNumber("toY", mcp.Required(), mcp.Description(coordinateDescription("Y", "top", "end point"))),
		buttonParam(),
	)
	return mcp.NewTool("mouse_drag", opts...)
}

// coordinate is one point argument of a mouse tool, with the names of its
// parameters for error messages.
type coordinate struct {
	xName, yName string
	x, y         float64
}

// label returns the coordinate as x=<x>,y=<y>, in the units it was given.
func (c coordinate) label() string {
	return "x=" + strconv.FormatFloat(c.x, 'f', -1, 64) + ",y=" + strconv.FormatFloat(c.y, 'f', -1, 64)
}

// coordinateParam reads a required coordinate argument. A missing one is an
// error at once; a value that is not a finite number reads as NaN, which
// mouseCall.points refuses once it knows the viewport size, so the error can
// name it.
func coordinateParam(args map[string]any, name string) (float64, error) {
	raw, ok := args[name]
	if !ok || raw == nil {
		return 0, errors.NewInvalidParamsError(name, name+" is required")
	}
	v, ok := raw.(float64)
	if !ok || math.IsInf(v, 0) {
		return math.NaN(), nil
	}
	return v, nil
}

// coordinatesFromArgs reads the coordinates named by pairs, each an x and a
// y parameter name.
func coordinatesFromArgs(args map[string]any, pairs ...[2]string) ([]coordinate, error) {
	coords := make([]coordinate, 0, len(pairs))
	for _, pair := range pairs {
		x, err := coordinateParam(args, pair[0])
		if err != nil {
			return nil, err
		}
		y, err := coordinateParam(args, pair[1])
		if err != nil {
			return nil, err
		}
		coords = append(coords, coordinate{xName: pair[0], yName: pair[1], x: x, y: y})
	}
	return coords, nil
}

// buttonFromArgs reads the button argument shared by click and the mouse
// tools: nil when it is left out, so Playwright's default (left) applies.
func buttonFromArgs(args map[string]any) (*playwright.MouseButton, error) {
	raw, ok := args["button"]
	if !ok || raw == nil {
		return nil, nil
	}
	button, _ := raw.(string)
	if !slices.Contains(clickButtons, button) {
		return nil, errors.NewInvalidParamsError("button", "button must be one of "+strings.Join(clickButtons, ", "))
	}
	btn := playwright.MouseButton(button)
	return &btn, nil
}

// viewportSizeJS reads the viewport's size as two numbers; anything else a
// page defines innerWidth or innerHeight as is forced to a number, so the
// result is never a long string.
const viewportSizeJS = `() => ({width: +window.innerWidth, height: +window.innerHeight})`

// readViewportSize returns the active page's viewport size in CSS pixels:
// Playwright's, or when Playwright has none, the one the page reports, read
// through callWithContext and accepted only when both values are finite and
// from 1 to maxViewportSize.
func readViewportSize(ctx context.Context, page playwright.Page) (viewportSize, error) {
	if size := page.ViewportSize(); size != nil {
		return viewportSizeOf(size), nil
	}
	raw, err := evaluateWithContext(ctx, page, viewportSizeJS)
	if err != nil {
		return viewportSize{}, err
	}
	var size viewportSize
	data, err := json.Marshal(raw)
	if err == nil {
		err = json.Unmarshal(data, &size)
	}
	if err != nil {
		return viewportSize{}, fmt.Errorf("the page reported an unreadable viewport size: %w", err)
	}
	for _, v := range []float64{size.Width, size.Height} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 1 || v > maxViewportSize {
			return viewportSize{}, fmt.Errorf("the page reported a viewport size outside 1 to %d pixels", maxViewportSize)
		}
	}
	return size, nil
}

// viewportSizeOf converts Playwright's viewport size.
func viewportSizeOf(size *playwright.Size) viewportSize {
	return viewportSize{Width: float64(size.Width), Height: float64(size.Height)}
}

// viewportOrResult is readViewportSize returning, in place of its error, the
// logged error result: a timeout when the call ran out of time, described as
// operation, and otherwise [-32603].
func viewportOrResult(ctx context.Context, page playwright.Page, tool, sessionID, operation string) (viewportSize, *mcp.CallToolResult) {
	viewport, err := readViewportSize(ctx, page)
	if err == nil {
		return viewport, nil
	}
	if ctxErr := HandleContextError(ctx, operation); ctxErr != nil {
		return viewportSize{}, errorResult(ctxErr)
	}
	slog.Error("failed to read the viewport size", "tool", tool, "sessionID", session.LogID(sessionID), "error", err)
	return viewportSize{}, internalErrorResult("failed to read the viewport size: %v", err)
}

// mouseCall is a mouse tool call that has found its page and recorder.
type mouseCall struct {
	tool      string
	sessionID string
	// target is the element the coordinates are offsets into, the zero
	// target for viewport coordinates.
	target elementTarget
	// label names the call in its result: its coordinates, after the
	// target's label when there is one.
	label string
	act   *elementAction
}

// mouseLabel returns the summary target of a mouse tool call: the
// coordinates, joined by " to " for a drag, after the element target's label
// when there is one.
func mouseLabel(target elementTarget, coords []coordinate) string {
	label := ""
	for i, c := range coords {
		if i > 0 {
			label += " to "
		}
		label += c.label()
	}
	if !target.isZero() {
		label = target.Label + " " + label
	}
	return label
}

// beginMouseCall validates the arguments a mouse tool shares, looks up the
// session's active page, and starts recording the action. It returns a logged
// error result when a step fails.
func beginMouseCall(ctx context.Context, mgr session.BrowserSessionManager, tool string, args map[string]any, coords []coordinate,
	timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) (*mouseCall, *mcp.CallToolResult) {
	sessionID, _ := args["sessionId"].(string)
	target, errResult := targetFromArgs(args, true, tool, sessionID)
	if errResult != nil {
		return nil, errResult
	}
	call := &mouseCall{tool: tool, sessionID: sessionID, target: target, label: mouseLabel(target, coords)}
	recTarget := target
	recTarget.Label = call.label
	act, errResult := beginElementAction(ctx, mgr, sessionID, tool, recTarget, args, timeoutConfig, responseConfig)
	if errResult != nil {
		return nil, errResult
	}
	call.act = act
	return call, nil
}

// points resolves coords to viewport points. It reads the viewport size
// first, and a coordinate that is not a finite number returns [-32602] naming
// its parameter and the viewport size. With an element target, it then
// scrolls the element into view, reads its box, and treats each coordinate as
// an offset from the box's top-left, refusing one outside the box with
// [-32602]. Every resulting point must lie in the viewport, or it returns
// [-32602] naming the coordinate's parameter and the viewport size. No mouse
// event is sent.
func (c *mouseCall) points(ctx context.Context, coords []coordinate) ([]point, viewportSize, *mcp.CallToolResult) {
	viewport, errResult := viewportOrResult(ctx, c.act.page, c.tool, c.sessionID, c.tool+" reading the viewport size")
	if errResult != nil {
		return nil, viewportSize{}, errResult
	}
	for _, coord := range coords {
		for _, axis := range []struct {
			name  string
			value float64
		}{{coord.xName, coord.x}, {coord.yName, coord.y}} {
			if math.IsNaN(axis.value) {
				return nil, viewportSize{}, paramErrorResult(axis.name, fmt.Sprintf(
					"%s must be a finite number of CSS pixels; the viewport is %sx%s CSS pixels",
					axis.name, formatPixels(viewport.Width), formatPixels(viewport.Height)))
			}
		}
	}

	var origin point
	if locator := c.act.locator; locator != nil {
		timeout := PlaywrightTimeoutFromContext(ctx)
		if err := locator.ScrollIntoViewIfNeeded(playwright.LocatorScrollIntoViewIfNeededOptions{Timeout: timeout}); err != nil {
			return nil, viewportSize{}, elementActionError(ctx, err, c.tool, c.sessionID, c.target.Label, locator)
		}
		box, err := locator.BoundingBox(playwright.LocatorBoundingBoxOptions{Timeout: timeout})
		if err != nil {
			return nil, viewportSize{}, elementActionError(ctx, err, c.tool, c.sessionID, c.target.Label, locator)
		}
		if box == nil {
			slog.Error("mouse target has no box", "tool", c.tool, "sessionID", session.LogID(c.sessionID), "target", c.target.Label)
			return nil, viewportSize{}, errorResult(errors.WrapElementNotFoundError(c.target.Label, 0, stderrors.New("the element has no box, so it is not visible")))
		}
		for _, coord := range coords {
			for _, axis := range []struct {
				name        string
				value, size float64
			}{{coord.xName, coord.x, box.Width}, {coord.yName, coord.y, box.Height}} {
				if axis.value < 0 || axis.value > axis.size {
					return nil, viewportSize{}, paramErrorResult(axis.name, fmt.Sprintf(
						"%s is an offset from the element's top-left and must be from 0 to the element's box size, which is %sx%s CSS pixels",
						axis.name, formatPixels(box.Width), formatPixels(box.Height)))
				}
			}
		}
		origin = point{box.X, box.Y}
	}

	points := make([]point, len(coords))
	for i, coord := range coords {
		p := point{origin.X + coord.x, origin.Y + coord.y}
		if !viewport.contains(p) {
			name := coord.xName
			if p.X >= 0 && p.X < viewport.Width {
				name = coord.yName
			}
			return nil, viewportSize{}, paramErrorResult(name, fmt.Sprintf(
				"the point (%s, %s) is outside the viewport, which is %sx%s CSS pixels: x must be from 0 to below the width and y from 0 to below the height",
				formatPixels(p.X), formatPixels(p.Y), formatPixels(viewport.Width), formatPixels(viewport.Height)))
		}
		points[i] = p
	}
	return points, viewport, nil
}

// failed returns the error result for a mouse event that failed: a timeout
// when the call ran out of time, and otherwise an interaction error.
func (c *mouseCall) failed(ctx context.Context, step string, err error) *mcp.CallToolResult {
	if ctxErr := HandleContextError(ctx, fmt.Sprintf("%s at %s", c.tool, c.label)); ctxErr != nil {
		slog.Error("mouse action context error", "tool", c.tool, "sessionID", session.LogID(c.sessionID), "target", c.label, "step", step, "error", ctxErr)
		return errorResult(ctxErr)
	}
	slog.Error("mouse action failed", "tool", c.tool, "sessionID", session.LogID(c.sessionID), "target", c.label, "step", step, "error", err)
	return errorResult(errors.WrapInteractionError(c.tool, c.label, err))
}

// pressDelay returns a random time to hold a button down, as a person does.
func pressDelay(rng *rand.Rand) float64 {
	return float64(40 + rng.IntN(71))
}

// releaseTimeout bounds the release mouse_drag attempts after a failure, which
// may come after the call's deadline.
const releaseTimeout = 2 * time.Second

// MouseClickHandler returns the handler function for mouse_click.
func MouseClickHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "mouse_click")
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		if req.GetString("sessionId", "") == "" {
			slog.Error("missing required sessionId", "tool", "mouse_click")
			return requiredParamResult("sessionId"), nil
		}
		coords, err := coordinatesFromArgs(args, [2]string{"x", "y"})
		if err != nil {
			return errorResult(err), nil
		}
		button, err := buttonFromArgs(args)
		if err != nil {
			return errorResult(err), nil
		}
		clickCount, err := rangeIntParam(args, "clickCount", 1, maxClickCount)
		if err != nil {
			return errorResult(err), nil
		}

		call, errResult := beginMouseCall(ctx, mgr, "mouse_click", args, coords, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		points, viewport, errResult := call.points(ctx, coords)
		if errResult != nil {
			return errResult, nil
		}

		page, rng, at := call.act.page, newPathRand(), points[0]
		moves, err := movePointer(ctx, page, rng, at, viewport, pathBudget(ctx, 1))
		if err != nil {
			return call.failed(ctx, "move", err), nil
		}
		opts := playwright.MouseClickOptions{Button: button, ClickCount: clickCount, Delay: playwright.Float(pressDelay(rng))}
		if _, err := callWithContext(ctx, func() (any, error) { return nil, page.Mouse().Click(at.X, at.Y, opts) }); err != nil {
			return call.failed(ctx, "click", err), nil
		}

		slog.Debug("mouse clicked", "tool", "mouse_click", "sessionID", session.LogID(call.sessionID), "target", call.label, "moves", moves)
		return call.act.rec.finish(ctx, "Clicked at "+call.label), nil
	}
}

// MouseMoveHandler returns the handler function for mouse_move.
func MouseMoveHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "mouse_move")
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		if req.GetString("sessionId", "") == "" {
			slog.Error("missing required sessionId", "tool", "mouse_move")
			return requiredParamResult("sessionId"), nil
		}
		coords, err := coordinatesFromArgs(args, [2]string{"x", "y"})
		if err != nil {
			return errorResult(err), nil
		}

		call, errResult := beginMouseCall(ctx, mgr, "mouse_move", args, coords, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		points, viewport, errResult := call.points(ctx, coords)
		if errResult != nil {
			return errResult, nil
		}

		moves, err := movePointer(ctx, call.act.page, newPathRand(), points[0], viewport, pathBudget(ctx, 1))
		if err != nil {
			return call.failed(ctx, "move", err), nil
		}

		slog.Debug("mouse moved", "tool", "mouse_move", "sessionID", session.LogID(call.sessionID), "target", call.label, "moves", moves)
		return call.act.rec.finish(ctx, "Moved the mouse to "+call.label), nil
	}
}

// MouseDragHandler returns the handler function for mouse_drag.
func MouseDragHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "mouse_drag")
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutElement, timeoutConfig)
		defer cancel()

		if req.GetString("sessionId", "") == "" {
			slog.Error("missing required sessionId", "tool", "mouse_drag")
			return requiredParamResult("sessionId"), nil
		}
		coords, err := coordinatesFromArgs(args, [2]string{"fromX", "fromY"}, [2]string{"toX", "toY"})
		if err != nil {
			return errorResult(err), nil
		}
		button, err := buttonFromArgs(args)
		if err != nil {
			return errorResult(err), nil
		}

		call, errResult := beginMouseCall(ctx, mgr, "mouse_drag", args, coords, timeoutConfig, responseConfig)
		if errResult != nil {
			return errResult, nil
		}
		points, viewport, errResult := call.points(ctx, coords)
		if errResult != nil {
			return errResult, nil
		}

		page, rng := call.act.page, newPathRand()
		mouse := page.Mouse()
		calls := &mouseCalls{}
		toStart, err := movePointerWith(ctx, page, calls, rng, points[0], viewport, pathBudget(ctx, 2))
		if err != nil {
			return call.failed(ctx, "move to the start", err), nil
		}
		downErr := calls.send(ctx, func() error { return mouse.Down(playwright.MouseDownOptions{Button: button}) })
		var toEnd int
		var moveErr, upErr error
		if downErr == nil {
			toEnd, moveErr = movePointerWith(ctx, page, calls, rng, points[1], viewport, pathBudget(ctx, 1))
		}
		// Release after a move failed, or after the deadline abandoned the
		// press or a move, so the button is not left down. A press that
		// failed on its own pressed nothing, so there is nothing to release.
		// The deadline may have passed, so the release gets its own, and it
		// first waits for an abandoned call to reach Playwright, so the
		// release cannot overtake it.
		if downErr == nil || ctx.Err() != nil {
			releaseCtx, cancelRelease := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
			calls.wait(releaseCtx)
			upErr = calls.send(releaseCtx, func() error { return mouse.Up(playwright.MouseUpOptions{Button: button}) })
			cancelRelease()
		}
		switch {
		case downErr != nil:
			return call.failed(ctx, "press", downErr), nil
		case moveErr != nil:
			return call.failed(ctx, "move to the end", moveErr), nil
		case upErr != nil:
			return call.failed(ctx, "release", upErr), nil
		}

		slog.Debug("mouse dragged", "tool", "mouse_drag", "sessionID", session.LogID(call.sessionID), "target", call.label, "moves", toStart+toEnd)
		return call.act.rec.finish(ctx, "Dragged from "+call.label), nil
	}
}
