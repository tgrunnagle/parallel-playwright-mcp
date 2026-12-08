package tools

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// seededRand returns a random source with a fixed seed.
func seededRand(seed uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, seed+1))
}

// totalPause sums a path's pauses.
func totalPause(path []pathStep) time.Duration {
	var total time.Duration
	for _, step := range path {
		total += step.Pause
	}
	return total
}

// TestPointerPath checks the path generator: a fixed seed gives a fixed path,
// every path ends on its target, a longer path has more points, the pauses fit
// the time limit, and the path curves.
func TestPointerPath(t *testing.T) {
	from, to := point{100, 100}, point{500, 400}

	t.Run("fixed seed gives a fixed path", func(t *testing.T) {
		a := pointerPath(seededRand(7), from, to, maxPathDuration)
		b := pointerPath(seededRand(7), from, to, maxPathDuration)
		if !slices.Equal(a, b) {
			t.Errorf("same seed gave different paths:\n%v\n%v", a, b)
		}
		if c := pointerPath(seededRand(8), from, to, maxPathDuration); slices.Equal(a, c) {
			t.Error("different seeds gave the same path")
		}
	})

	t.Run("ends on the target", func(t *testing.T) {
		for seed := range uint64(50) {
			for _, target := range []point{{500, 400}, {100.5, 100.25}, {0, 0}, {1279, 719}} {
				path := pointerPath(seededRand(seed), from, target, maxPathDuration)
				if last := path[len(path)-1].point; last != target {
					t.Fatalf("seed %d: path to %v ends at %v", seed, target, last)
				}
			}
		}
	})

	t.Run("a longer path has more points", func(t *testing.T) {
		long := pointerPath(seededRand(1), point{0, 0}, point{500, 0}, maxPathDuration)
		short := pointerPath(seededRand(1), point{0, 0}, point{20, 0}, maxPathDuration)
		if len(long) <= len(short) {
			t.Errorf("500-pixel path has %d points, 20-pixel path %d; want more for the longer", len(long), len(short))
		}
		if len(short) < minPathSteps {
			t.Errorf("20-pixel path has %d points, want at least %d", len(short), minPathSteps)
		}
	})

	t.Run("pauses fit the limit", func(t *testing.T) {
		for seed := range uint64(50) {
			path := pointerPath(seededRand(seed), point{0, 0}, point{4000, 3000}, time.Hour)
			if total := totalPause(path); total > maxPathDuration {
				t.Fatalf("seed %d: pauses total %v, over %v", seed, total, maxPathDuration)
			}
			if len(path) > maxPathSteps {
				t.Fatalf("seed %d: %d steps, over %d", seed, len(path), maxPathSteps)
			}
		}
	})

	t.Run("interior points leave the straight line", func(t *testing.T) {
		for seed := range uint64(20) {
			path := pointerPath(seededRand(seed), from, to, maxPathDuration)
			dx, dy := to.X-from.X, to.Y-from.Y
			length := math.Hypot(dx, dy)
			off := 0.0
			for _, step := range path[:len(path)-1] {
				// Distance from the line through from and to.
				d := math.Abs(dy*(step.X-from.X)-dx*(step.Y-from.Y)) / length
				off = max(off, d)
			}
			if off < 1 {
				t.Fatalf("seed %d: every interior point is within %.2f pixels of the straight line", seed, off)
			}
		}
	})

	t.Run("a small budget takes fewer steps and still ends on the target", func(t *testing.T) {
		full := pointerPath(seededRand(3), point{0, 0}, point{2000, 0}, maxPathDuration)
		tight := pointerPath(seededRand(3), point{0, 0}, point{2000, 0}, 50*time.Millisecond)
		if len(tight) >= len(full) {
			t.Errorf("50ms budget gave %d steps, full budget %d; want fewer", len(tight), len(full))
		}
		if cost := time.Duration(len(tight))*pathStepCost + totalPause(tight); cost > 50*time.Millisecond {
			t.Errorf("50ms budget gave a path costing %v", cost)
		}
		if last := tight[len(tight)-1].point; last != (point{2000, 0}) {
			t.Errorf("tight path ends at %v", last)
		}
	})

	t.Run("no budget jumps to the target", func(t *testing.T) {
		for _, budget := range []time.Duration{0, -time.Second} {
			path := pointerPath(seededRand(3), from, to, budget)
			if len(path) != 1 || path[0].point != to || path[0].Pause != 0 {
				t.Errorf("budget %v gave %v, want one step to the target", budget, path)
			}
		}
	})

	t.Run("no distance is one step", func(t *testing.T) {
		path := pointerPath(seededRand(3), from, from, maxPathDuration)
		if len(path) != 1 || path[0].point != from {
			t.Errorf("path to the same point = %v", path)
		}
	})
}

// TestViewportGeometry checks the viewport helpers the paths use.
func TestViewportGeometry(t *testing.T) {
	v := viewportSize{Width: 1280, Height: 720}
	for _, tc := range []struct {
		p    point
		in   bool
		edge point
	}{
		{point{10, 300}, true, point{0, 300}},
		{point{1270, 300}, true, point{1279, 300}},
		{point{600, 5}, true, point{600, 0}},
		{point{600, 700}, true, point{600, 719}},
		{point{-1, 300}, false, point{0, 300}},
		{point{1280, 300}, false, point{1279, 300}},
	} {
		if got := v.contains(tc.p); got != tc.in {
			t.Errorf("contains(%v) = %v, want %v", tc.p, got, tc.in)
		}
		if got := v.nearestEdge(tc.p); got != tc.edge {
			t.Errorf("nearestEdge(%v) = %v, want %v", tc.p, got, tc.edge)
		}
	}
}

// mockMouse is a playwright.Mouse that records its moves, presses, and
// releases, and fails a move when failMove returns an error.
type mockMouse struct {
	playwright.Mouse
	mu       sync.Mutex
	events   []string
	moves    []point
	failMove func(n int) error
	failDown error
	// failMoveAfterDown, when above zero, fails that move after a press
	// and every later one.
	failMoveAfterDown int
	// downDelay, when above zero, makes a press take that long.
	downDelay time.Duration
	sinceDown int
	pressed   bool
}

func (m *mockMouse) Move(x, y float64, _ ...playwright.MouseMoveOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failMove != nil {
		if err := m.failMove(len(m.moves)); err != nil {
			return err
		}
	}
	if m.pressed && m.failMoveAfterDown > 0 {
		m.sinceDown++
		if m.sinceDown >= m.failMoveAfterDown {
			return errors.New("target closed")
		}
	}
	m.moves = append(m.moves, point{x, y})
	m.events = append(m.events, "move")
	return nil
}

func (m *mockMouse) Down(opts ...playwright.MouseDownOptions) error {
	time.Sleep(m.downDelay)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, "down")
	m.pressed = true
	return m.failDown
}

func (m *mockMouse) Up(opts ...playwright.MouseUpOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, "up")
	return nil
}

func (m *mockMouse) Click(x, y float64, opts ...playwright.MouseClickOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, "click")
	return nil
}

// eventList returns a copy of the recorded events.
func (m *mockMouse) eventList() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

// mockMousePage is a playwright.Page with a mock mouse, a fixed or missing
// viewport size, an Evaluate answer for the viewport script, and a recorded
// close handler.
type mockMousePage struct {
	mockInteractionPage
	mouse    *mockMouse
	viewport *playwright.Size
	onClose  []func(playwright.Page)
	closed   bool
}

func (m *mockMousePage) Mouse() playwright.Mouse          { return m.mouse }
func (m *mockMousePage) ViewportSize() *playwright.Size   { return m.viewport }
func (m *mockMousePage) OnClose(fn func(playwright.Page)) { m.onClose = append(m.onClose, fn) }
func (m *mockMousePage) IsClosed() bool                   { return m.closed }
func (m *mockMousePage) close() {
	m.closed = true
	for _, fn := range m.onClose {
		fn(m)
	}
}

// newMockMousePage returns a mock page with a 1280x720 viewport.
func newMockMousePage() *mockMousePage {
	return &mockMousePage{mouse: &mockMouse{}, viewport: &playwright.Size{Width: 1280, Height: 720}}
}

// TestPointerPositionDroppedOnClose checks that a tab's pointer position is
// recorded, registers one close handler, and leaves the map when the tab
// closes.
func TestPointerPositionDroppedOnClose(t *testing.T) {
	page := newMockMousePage()
	pointers.set(page, point{10, 20})
	pointers.set(page, point{30, 40})
	if got, ok := pointers.get(page); !ok || got != (point{30, 40}) {
		t.Fatalf("get = %v, %v; want {30 40}, true", got, ok)
	}
	if len(page.onClose) != 1 {
		t.Errorf("%d close handlers registered, want 1", len(page.onClose))
	}
	page.close()
	if _, ok := pointers.get(page); ok {
		t.Error("closed tab still has a pointer position")
	}
	if _, ok := pointers.watched[page]; ok {
		t.Error("closed tab is still watched")
	}

	t.Run("a dropped position keeps the one close handler", func(t *testing.T) {
		page := newMockMousePage()
		t.Cleanup(page.close)
		pointers.set(page, point{1, 1})
		pointers.drop(page)
		pointers.set(page, point{2, 2})
		pointers.drop(page)
		pointers.set(page, point{3, 3})
		if len(page.onClose) != 1 {
			t.Errorf("%d close handlers registered, want 1", len(page.onClose))
		}
		if got, ok := pointers.get(page); !ok || got != (point{3, 3}) {
			t.Errorf("get = %v, %v; want {3 3}, true", got, ok)
		}
	})

	t.Run("a page closed before set leaves no entry", func(t *testing.T) {
		page := newMockMousePage()
		page.closed = true
		pointers.set(page, point{1, 1})
		if _, ok := pointers.get(page); ok {
			t.Error("a closed page has a pointer position")
		}
		if _, ok := pointers.watched[page]; ok {
			t.Error("a closed page is watched")
		}
	})
}

// TestMovePointer checks where a path starts and how it ends near the
// deadline.
func TestMovePointer(t *testing.T) {
	viewport := viewportSize{Width: 1280, Height: 720}

	t.Run("a tab with no position starts at the nearest edge", func(t *testing.T) {
		page := newMockMousePage()
		t.Cleanup(page.close)
		if _, err := movePointer(context.Background(), page, seededRand(1), point{600, 650}, viewport, maxPathDuration); err != nil {
			t.Fatal(err)
		}
		moves := page.mouse.moves
		if moves[0] != (point{600, 719}) {
			t.Errorf("first move = %v, want the bottom edge point {600 719}", moves[0])
		}
		if last := moves[len(moves)-1]; last != (point{600, 650}) {
			t.Errorf("last move = %v, want the target", last)
		}
		if got, _ := pointers.get(page); got != (point{600, 650}) {
			t.Errorf("pointer position = %v, want the target", got)
		}
	})

	t.Run("a known position starts the path", func(t *testing.T) {
		page := newMockMousePage()
		t.Cleanup(page.close)
		pointers.set(page, point{100, 100})
		if _, err := movePointer(context.Background(), page, seededRand(1), point{400, 300}, viewport, maxPathDuration); err != nil {
			t.Fatal(err)
		}
		first := page.mouse.moves[0]
		if math.Hypot(first.X-100, first.Y-100) > 40 {
			t.Errorf("first move = %v, want one near {100 100}", first)
		}
	})

	t.Run("a failed move leaves the position where the mouse was", func(t *testing.T) {
		page := newMockMousePage()
		t.Cleanup(page.close)
		pointers.set(page, point{100, 100})
		page.mouse.failMove = func(n int) error {
			if n == 3 {
				return errors.New("target closed")
			}
			return nil
		}
		moves, err := movePointer(context.Background(), page, seededRand(1), point{400, 300}, viewport, maxPathDuration)
		if err == nil || moves != 3 {
			t.Fatalf("movePointer = %d, %v; want 3 moves and an error", moves, err)
		}
		if got, _ := pointers.get(page); got != page.mouse.moves[2] {
			t.Errorf("pointer position = %v, want the last move %v", got, page.mouse.moves[2])
		}
	})

	t.Run("near the deadline the mouse goes straight to the target", func(t *testing.T) {
		page := newMockMousePage()
		t.Cleanup(page.close)
		pointers.set(page, point{0, 0})
		ctx, cancel := context.WithTimeout(context.Background(), pathReserve/4)
		defer cancel()
		if _, err := movePointer(ctx, page, seededRand(1), point{1000, 600}, viewport, maxPathDuration); err != nil {
			t.Fatal(err)
		}
		if n := len(page.mouse.moves); n != 1 || page.mouse.moves[0] != (point{1000, 600}) {
			t.Errorf("moves = %v, want one move to the target", page.mouse.moves)
		}
	})
}
