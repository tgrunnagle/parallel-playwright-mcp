package tools

import (
	"context"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// point is a viewport point in CSS pixels.
type point struct {
	X, Y float64
}

// pathStep is one point of a pointer path: where the mouse moves, and how
// long it rests there before the next step.
type pathStep struct {
	point
	// Pause is the rest after the move.
	Pause time.Duration
}

const (
	// maxPathDuration bounds the time a pointer path takes, pauses and
	// moves together.
	maxPathDuration = 1500 * time.Millisecond
	// minPathSteps is the base number of steps of a path with any distance,
	// before one step per pathPixelsPerStep pixels is added; a small time
	// budget can lower the total below it.
	minPathSteps = 5
	// maxPathSteps caps the steps of a long path.
	maxPathSteps = 60
	// pathPixelsPerStep adds one step per this many pixels of distance.
	pathPixelsPerStep = 12
	// minStepPause and maxStepPause bound the random rest after each step.
	minStepPause = 5 * time.Millisecond
	maxStepPause = 15 * time.Millisecond
	// pathStepCost is the time a path budget allows for sending one move,
	// besides its pause.
	pathStepCost = 8 * time.Millisecond
	// maxPathCurve bounds how far, in CSS pixels, a path's control points
	// sit off the straight line.
	maxPathCurve = 120
	// pathReserve is the time a call keeps after its pointer path for the
	// action and the state summary.
	pathReserve = 500 * time.Millisecond
)

// newPathRand returns the random source for one call's pointer paths. A
// variable so tests can fix the seed.
var newPathRand = func() *rand.Rand {
	return rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
}

// pointerPath returns the steps that move the pointer from from to to: points
// on a cubic Bézier curve whose two control points sit off the straight line
// by a bounded random amount, more points for a longer distance, spaced by an
// ease-in-out curve so the pointer speeds up and slows down, each followed by
// a short random pause. The last step is exactly to. The path, at
// pathStepCost per move plus its pauses, fits within budget and
// maxPathDuration: a smaller budget gives fewer, larger steps and shorter
// pauses, down to a single step to the target with no pause. A fixed rng seed
// gives a fixed path.
func pointerPath(rng *rand.Rand, from, to point, budget time.Duration) []pathStep {
	dx, dy := to.X-from.X, to.Y-from.Y
	dist := math.Hypot(dx, dy)
	limit := min(budget, maxPathDuration)
	if dist == 0 || limit <= pathStepCost {
		return []pathStep{{point: to}}
	}

	steps := min(minPathSteps+int(dist/pathPixelsPerStep), maxPathSteps)
	steps = max(1, min(steps, int(limit/(pathStepCost+minStepPause))))

	// The control points sit at a third and two thirds of the way, off the
	// line on the same side by 10 to 30 percent of the distance, at most
	// maxPathCurve pixels.
	nx, ny := -dy/dist, dx/dist
	side := 1.0
	if rng.IntN(2) == 0 {
		side = -1
	}
	offset := func() float64 { return side * min(dist*(0.1+0.2*rng.Float64()), maxPathCurve) }
	off1, off2 := offset(), offset()
	c1 := point{from.X + dx/3 + nx*off1, from.Y + dy/3 + ny*off1}
	c2 := point{from.X + 2*dx/3 + nx*off2, from.Y + 2*dy/3 + ny*off2}

	path := make([]pathStep, steps)
	var paused time.Duration
	for i := range path {
		t := easeInOut(float64(i+1) / float64(steps))
		path[i].point = bezier(from, c1, c2, to, t)
		path[i].Pause = minStepPause + time.Duration(rng.Int64N(int64(maxStepPause-minStepPause)+1))
		paused += path[i].Pause
	}
	path[steps-1].point = to

	// Shrink every pause by the same factor when the path would run past
	// its limit.
	if room := limit - time.Duration(steps)*pathStepCost; paused > room {
		factor := max(0, float64(room)/float64(paused))
		for i := range path {
			path[i].Pause = time.Duration(float64(path[i].Pause) * factor)
		}
	}
	return path
}

// easeInOut maps u in [0, 1] to [0, 1], slow at both ends and fast in the
// middle.
func easeInOut(u float64) float64 {
	if u < 0.5 {
		return 4 * u * u * u
	}
	v := -2*u + 2
	return 1 - v*v*v/2
}

// bezier returns the point at t on the cubic Bézier curve p0, p1, p2, p3.
func bezier(p0, p1, p2, p3 point, t float64) point {
	u := 1 - t
	a, b, c, d := u*u*u, 3*u*u*t, 3*u*t*t, t*t*t
	return point{
		X: a*p0.X + b*p1.X + c*p2.X + d*p3.X,
		Y: a*p0.Y + b*p1.Y + c*p2.Y + d*p3.Y,
	}
}

// pointerTracker keeps each tab's pointer position: the last viewport point
// its mouse is known to be at. Concurrent calls on one tab interleave, and the
// last to record wins.
type pointerTracker struct {
	mu        sync.Mutex
	positions map[playwright.Page]point
	// watched holds the pages that have a close handler registered, so a
	// page gets one however often its position is dropped and set again.
	watched map[playwright.Page]struct{}
}

// pointers holds the pointer positions of every tab the server has moved a
// mouse on.
var pointers = &pointerTracker{positions: make(map[playwright.Page]point), watched: make(map[playwright.Page]struct{})}

// get returns page's pointer position, and false when none is known.
func (t *pointerTracker) get(page playwright.Page) (point, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, ok := t.positions[page]
	return p, ok
}

// set records p as page's pointer position. The first position recorded for
// a page registers a close handler that forgets the page, so a closed tab
// leaves the map. A page that closed before the handler was registered, whose
// close event has already fired, is forgotten at once.
func (t *pointerTracker) set(page playwright.Page, p point) {
	t.mu.Lock()
	t.positions[page] = p
	_, watched := t.watched[page]
	t.watched[page] = struct{}{}
	t.mu.Unlock()
	if watched {
		return
	}
	page.OnClose(func(playwright.Page) { t.forget(page) })
	if page.IsClosed() {
		t.forget(page)
	}
}

// drop forgets page's pointer position; its close handler stays registered.
func (t *pointerTracker) drop(page playwright.Page) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.positions, page)
}

// forget removes every entry for page, once it has closed.
func (t *pointerTracker) forget(page playwright.Page) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.positions, page)
	delete(t.watched, page)
}

// viewportSize is a viewport's size in CSS pixels.
type viewportSize struct {
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// contains reports whether p is inside the viewport: x from 0 up to, not
// including, the width, and y likewise.
func (v viewportSize) contains(p point) bool {
	return p.X >= 0 && p.X < v.Width && p.Y >= 0 && p.Y < v.Height
}

// clamp returns p moved to the nearest point inside the viewport.
func (v viewportSize) clamp(p point) point {
	return point{X: math.Min(math.Max(p.X, 0), v.Width-1), Y: math.Min(math.Max(p.Y, 0), v.Height-1)}
}

// nearestEdge returns the point on the viewport's edge nearest to p, where a
// path starts on a tab with no pointer position.
func (v viewportSize) nearestEdge(p point) point {
	p = v.clamp(p)
	left, right, top, bottom := p.X, v.Width-1-p.X, p.Y, v.Height-1-p.Y
	switch min(left, right, top, bottom) {
	case left:
		return point{0, p.Y}
	case right:
		return point{v.Width - 1, p.Y}
	case top:
		return point{p.X, 0}
	default:
		return point{p.X, v.Height - 1}
	}
}

// pathBudget is the time a pointer path may take: maxPathDuration, or less
// when the call's deadline, less pathReserve and divided among the paths
// still to run, comes sooner.
func pathBudget(ctx context.Context, paths int) time.Duration {
	budget := maxPathDuration
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, (time.Until(deadline)-pathReserve)/time.Duration(max(paths, 1)))
	}
	return budget
}

// movePointer moves page's mouse along a pointer path to to, from the tab's
// pointer position, or from the viewport edge point nearest to when it has
// none, moving there first. Points are clamped to the viewport. budget bounds
// the path's time as pointerPath describes; once budget has passed, as when
// moves take longer than planned, or the call's deadline is less than half of
// pathReserve away, the remaining steps are skipped and the mouse goes
// straight to to. Each move runs through callWithContext, and each that
// succeeds becomes the tab's pointer position, so a path that fails partway
// leaves the position where the mouse last was. It returns the number of
// moves sent.
func movePointer(ctx context.Context, page playwright.Page, rng *rand.Rand, to point, viewport viewportSize, budget time.Duration) (int, error) {
	return movePointerWith(ctx, page, nil, rng, to, viewport, budget)
}

// movePointerWith is movePointer sending its moves through calls, so a caller
// can wait for one the deadline abandoned. A nil calls sends them through
// callWithContext alone.
func movePointerWith(ctx context.Context, page playwright.Page, calls *mouseCalls, rng *rand.Rand, to point, viewport viewportSize, budget time.Duration) (int, error) {
	mouse := page.Mouse()
	moves := 0
	move := func(p point) error {
		if err := calls.send(ctx, func() error { return mouse.Move(p.X, p.Y) }); err != nil {
			return err
		}
		moves++
		pointers.set(page, p)
		return nil
	}

	from, known := pointers.get(page)
	if known {
		from = viewport.clamp(from)
	} else {
		from = viewport.nearestEdge(to)
		if err := move(from); err != nil {
			return moves, err
		}
	}

	path := pointerPath(rng, from, to, budget)
	pathEnd := time.Now().Add(budget)
	deadline, hasDeadline := ctx.Deadline()
	for i, step := range path {
		last := i == len(path)-1
		if !last && (time.Now().After(pathEnd) || hasDeadline && time.Until(deadline) < pathReserve/2) {
			// Out of time for the path, as when moves take longer than
			// planned: go straight to the target.
			step = pathStep{point: to}
			last = true
		}
		if err := move(viewport.clamp(step.point)); err != nil {
			return moves, err
		}
		if last {
			break
		}
		if err := sleepContext(ctx, step.Pause); err != nil {
			return moves, err
		}
	}
	return moves, nil
}

// sleepContext waits for d, or returns ctx's error when ctx ends first.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// boxReadWait bounds the box read before a click or hover, so an element that
// is not there yet costs the action at most this long before Playwright's own
// wait for it begins.
const boxReadWait = 100 * time.Millisecond

// boxBeforeAction reads the box of locator's element just before click or
// hover acts on it, so the point Playwright acts at, the box's centre, can
// become the tab's pointer position. The read waits at most boxReadWait, less
// when the call's deadline is nearer, and a failed read returns nil: the
// action then runs and reports its own errors as before.
func boxBeforeAction(ctx context.Context, locator playwright.Locator) *playwright.Rect {
	wait := boxReadWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline))
	}
	if wait < time.Millisecond {
		return nil
	}
	box, err := locator.BoundingBox(playwright.LocatorBoundingBoxOptions{Timeout: playwright.Float(float64(wait.Milliseconds()))})
	if err != nil {
		return nil
	}
	return box
}

// recordActionPoint records the centre of box, read before a click or hover
// that then succeeded, as page's pointer position. A centre outside the
// viewport means Playwright scrolled the element before acting, so the point
// it used is not known; the position is then dropped, and the next path
// starts at the viewport's edge.
func recordActionPoint(page playwright.Page, box *playwright.Rect) {
	if box == nil {
		return
	}
	centre := point{box.X + box.Width/2, box.Y + box.Height/2}
	if size := page.ViewportSize(); size != nil && !viewportSizeOf(size).contains(centre) {
		pointers.drop(page)
		return
	}
	pointers.set(page, centre)
}

// mouseCalls sends a sequence of mouse calls through callWithContext and
// remembers the last one, so a later call can wait until one the deadline
// abandoned has reached Playwright before it is sent, keeping the calls in
// order.
type mouseCalls struct {
	// last is closed when the last call sent has returned.
	last chan struct{}
}

// send runs call through callWithContext. A nil receiver only runs it.
func (c *mouseCalls) send(ctx context.Context, call func() error) error {
	if c == nil {
		_, err := callWithContext(ctx, func() (any, error) { return nil, call() })
		return err
	}
	done := make(chan struct{})
	c.last = done
	_, err := callWithContext(ctx, func() (any, error) {
		defer close(done)
		return nil, call()
	})
	return err
}

// wait waits until the last call sent has returned, or ctx ends.
func (c *mouseCalls) wait(ctx context.Context) {
	if c == nil || c.last == nil {
		return
	}
	select {
	case <-c.last:
	case <-ctx.Done():
	}
}
