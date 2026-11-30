package session

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// mockRoute is a playwright.Route that records whether it was continued or
// aborted.
type mockRoute struct {
	playwright.Route
	request   playwright.Request
	abortErr  error
	aborted   string
	continued bool
	// onAbort runs inside Abort, before it returns, to observe the buffer
	// while the abort is in flight.
	onAbort func()
}

func (r *mockRoute) Request() playwright.Request { return r.request }

func (r *mockRoute) Continue(...playwright.RouteContinueOptions) error {
	r.continued = true
	return nil
}

func (r *mockRoute) Abort(errorCode ...string) error {
	if r.onAbort != nil {
		r.onAbort()
	}
	if len(errorCode) > 0 {
		r.aborted = errorCode[0]
	}
	return r.abortErr
}

func TestBlockResources(t *testing.T) {
	setup := func(t *testing.T) (*mockBrowserContext, *NetworkLogBuffer, *mockNetworkPage) {
		t.Helper()
		bc := &mockBrowserContext{}
		buffer := NewNetworkLogBuffer(10)
		page := &mockNetworkPage{}
		SetupNetworkLogging(page, buffer)
		if err := BlockResources(bc, []string{"image", "font"}, buffer); err != nil {
			t.Fatalf("BlockResources: %v", err)
		}
		if bc.route == nil {
			t.Fatal("BlockResources registered no route")
		}
		return bc, buffer, page
	}

	t.Run("unlisted type continues", func(t *testing.T) {
		bc, buffer, page := setup(t)
		req := &mockRequest{url: "https://example.com/app.js", resourceType: "script", frame: &mockFrame{page: page}}
		route := &mockRoute{request: req}
		bc.route(route)
		if !route.continued || route.aborted != "" {
			t.Errorf("continued=%v aborted=%q, want continued only", route.continued, route.aborted)
		}
		if buffer.takeBlocked(req) {
			t.Error("continued request was marked blocked")
		}
	})

	t.Run("listed type aborts and is marked before the abort", func(t *testing.T) {
		bc, buffer, page := setup(t)
		req := &mockRequest{url: "https://example.com/a.png", resourceType: "image", frame: &mockFrame{page: page}}
		var markedDuringAbort bool
		route := &mockRoute{request: req}
		route.onAbort = func() {
			buffer.mu.RLock()
			_, markedDuringAbort = buffer.blocked[req]
			buffer.mu.RUnlock()
		}
		bc.route(route)
		if route.continued || route.aborted != "blockedbyclient" {
			t.Errorf("continued=%v aborted=%q, want aborted with blockedbyclient", route.continued, route.aborted)
		}
		if !markedDuringAbort {
			t.Error("request was not marked blocked before Abort ran")
		}
		if !buffer.takeBlocked(req) {
			t.Error("aborted request has no blocked mark for its requestfailed event")
		}
	})

	t.Run("failed abort releases the mark", func(t *testing.T) {
		bc, buffer, page := setup(t)
		req := &mockRequest{url: "https://example.com/f.woff2", resourceType: "font", frame: &mockFrame{page: page}}
		bc.route(&mockRoute{request: req, abortErr: errors.New("target closed")})
		if buffer.takeBlocked(req) {
			t.Error("mark kept after Abort failed")
		}
	})

	t.Run("route registration error is returned", func(t *testing.T) {
		want := errors.New("route failed")
		bc := &mockBrowserContext{routeErr: want}
		if err := BlockResources(bc, []string{"image"}, NewNetworkLogBuffer(10)); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
	})
}

// TestUnwatchPageDropsMarks checks that removing a page's network logging
// drops the blocked marks its requestfailed handler would have consumed, so a
// tab closed mid-abort leaks nothing.
func TestUnwatchPageDropsMarks(t *testing.T) {
	buffer := NewNetworkLogBuffer(10)
	closing := &mockNetworkPage{}
	staying := &mockNetworkPage{}
	cleanup := SetupNetworkLogging(closing, buffer)
	SetupNetworkLogging(staying, buffer)

	gone := &mockRequest{url: "https://example.com/a.png", frame: &mockFrame{page: closing}}
	kept := &mockRequest{url: "https://example.com/b.png", frame: &mockFrame{page: staying}}
	buffer.markBlocked(gone)
	buffer.markBlocked(kept)

	cleanup()

	if buffer.takeBlocked(gone) {
		t.Error("mark for the unwatched page's request survived cleanup")
	}
	if !buffer.takeBlocked(kept) {
		t.Error("mark for another page's request was dropped")
	}
}

// TestCreateSessionBlockResources checks that the manager registers the
// blocking route only when asked, and closes the context when registration
// fails.
func TestCreateSessionBlockResources(t *testing.T) {
	t.Run("no route when nothing is blocked", func(t *testing.T) {
		bc := &mockBrowserContext{routeErr: errors.New("Route must not be called")}
		pool := &mockBrowserPool{newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
			return bc, nil
		}}
		if _, err := NewManager(pool).CreateSession(context.Background(), "mcp-1", SessionOptions{}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
	})

	t.Run("route registration failure closes the context", func(t *testing.T) {
		bc := &mockBrowserContext{routeErr: errors.New("route failed")}
		pool := &mockBrowserPool{newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
			return bc, nil
		}}
		_, err := NewManager(pool).CreateSession(context.Background(), "mcp-1", SessionOptions{BlockResources: []string{"image"}})
		if err == nil || !strings.Contains(err.Error(), "failed to block resources") {
			t.Fatalf("err = %v, want a failed to block resources error", err)
		}
		if !bc.closed {
			t.Error("context was not closed after the route failed")
		}
		if len(bc.pages) != 0 {
			t.Error("a page was opened after the route failed")
		}
	})
}
