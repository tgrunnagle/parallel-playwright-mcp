package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// fakeHostPolicy refuses the hosts in refused and fails the ones in failing,
// counting its calls.
type fakeHostPolicy struct {
	refused map[string]bool
	failing map[string]bool
	calls   int
}

func (p *fakeHostPolicy) RefusesHost(_ context.Context, host string, _ int) (bool, error) {
	p.calls++
	if p.failing[host] {
		return false, errors.New("lookup failed")
	}
	return p.refused[host], nil
}

// navRequest is a mockRequest that says whether it is a navigation.
type navRequest struct {
	*mockRequest
	navigation bool
}

func (r *navRequest) IsNavigationRequest() bool { return r.navigation }

// guardFrame is a mockFrame with a parent frame, nil for a main frame.
type guardFrame struct {
	*mockFrame
	parent playwright.Frame
}

func (f *guardFrame) ParentFrame() playwright.Frame { return f.parent }

// TestRouteRequestsHostPolicy checks the route a session with a host policy
// registers: refused hosts are aborted and logged as blocked, other requests
// continue or meet the resource-type rule, and a refused main-frame
// navigation is remembered for its page.
func TestRouteRequestsHostPolicy(t *testing.T) {
	setup := func(t *testing.T, types []string) (*mockBrowserContext, *NetworkLogBuffer, *mockNetworkPage, *hostGuard, *fakeHostPolicy) {
		t.Helper()
		policy := &fakeHostPolicy{
			refused: map[string]bool{"127.0.0.1": true, "internal.test": true},
			failing: map[string]bool{"broken.test": true},
		}
		guard := newHostGuard(policy, "sess-guard")
		bc := &mockBrowserContext{}
		buffer := NewNetworkLogBuffer(10)
		page := &mockNetworkPage{}
		SetupNetworkLogging(page, buffer)
		if err := routeRequests(bc, types, guard, buffer); err != nil {
			t.Fatalf("routeRequests: %v", err)
		}
		return bc, buffer, page, guard, policy
	}
	request := func(page playwright.Page, url, resourceType string, navigation bool, parent playwright.Frame) *navRequest {
		return &navRequest{
			mockRequest: &mockRequest{url: url, resourceType: resourceType, frame: &guardFrame{mockFrame: &mockFrame{page: page}, parent: parent}},
			navigation:  navigation,
		}
	}

	t.Run("refused host aborts and is logged as blocked", func(t *testing.T) {
		bc, buffer, page, guard, _ := setup(t, nil)
		req := request(page, "http://127.0.0.1:8080/x.png", "image", false, nil)
		route := &mockRoute{request: req}
		bc.route(route)
		if route.continued || route.aborted != "blockedbyclient" {
			t.Errorf("continued=%v aborted=%q, want aborted with blockedbyclient", route.continued, route.aborted)
		}
		if !buffer.takeBlocked(req) {
			t.Error("refused request has no blocked mark")
		}
		if guard.takeRefusedNavigation(page) {
			t.Error("a subresource was remembered as a refused navigation")
		}
	})

	t.Run("allowed host continues", func(t *testing.T) {
		bc, _, page, _, _ := setup(t, nil)
		route := &mockRoute{request: request(page, "https://example.com/", "document", true, nil)}
		bc.route(route)
		if !route.continued || route.aborted != "" {
			t.Errorf("continued=%v aborted=%q, want continued only", route.continued, route.aborted)
		}
	})

	t.Run("non-network schemes are not judged", func(t *testing.T) {
		bc, _, page, _, policy := setup(t, nil)
		route := &mockRoute{request: request(page, "data:text/html,hi", "document", true, nil)}
		bc.route(route)
		if !route.continued || policy.calls != 0 {
			t.Errorf("continued=%v calls=%d, want continued without judging", route.continued, policy.calls)
		}
	})

	t.Run("refused main-frame navigation is remembered once", func(t *testing.T) {
		bc, _, page, guard, _ := setup(t, nil)
		bc.route(&mockRoute{request: request(page, "http://internal.test/", "document", true, nil)})
		if !guard.takeRefusedNavigation(page) {
			t.Fatal("refused navigation was not remembered")
		}
		if guard.takeRefusedNavigation(page) {
			t.Error("refused navigation was remembered after it was taken")
		}
	})

	t.Run("refused child-frame navigation is not a page refusal", func(t *testing.T) {
		bc, _, page, guard, _ := setup(t, nil)
		parent := &guardFrame{mockFrame: &mockFrame{page: page}}
		bc.route(&mockRoute{request: request(page, "http://internal.test/", "document", true, parent)})
		if guard.takeRefusedNavigation(page) {
			t.Error("an iframe's refused navigation was remembered for the page")
		}
	})

	t.Run("lookup failure refuses and is not cached", func(t *testing.T) {
		bc, _, page, _, policy := setup(t, nil)
		for i := 0; i < 2; i++ {
			route := &mockRoute{request: request(page, "http://broken.test/", "document", true, nil)}
			bc.route(route)
			if route.aborted != "blockedbyclient" {
				t.Errorf("request %d: aborted=%q, want blockedbyclient", i, route.aborted)
			}
		}
		if policy.calls != 2 {
			t.Errorf("policy calls = %d, want 2: a failure must not be cached", policy.calls)
		}
	})

	t.Run("decisions are cached per host and port until they expire", func(t *testing.T) {
		bc, _, page, guard, policy := setup(t, nil)
		now := time.Now()
		guard.now = func() time.Time { return now }
		bc.route(&mockRoute{request: request(page, "https://example.com/a", "script", false, nil)})
		bc.route(&mockRoute{request: request(page, "https://example.com/b", "script", false, nil)})
		if policy.calls != 1 {
			t.Errorf("policy calls = %d, want 1 for two requests to one host", policy.calls)
		}
		bc.route(&mockRoute{request: request(page, "https://example.com:8443/c", "script", false, nil)})
		if policy.calls != 2 {
			t.Errorf("policy calls = %d, want 2 after a request to another port", policy.calls)
		}
		now = now.Add(hostDecisionTTL)
		bc.route(&mockRoute{request: request(page, "https://example.com/d", "script", false, nil)})
		if policy.calls != 3 {
			t.Errorf("policy calls = %d, want 3 after the decision expired", policy.calls)
		}
	})

	t.Run("resource types are still blocked", func(t *testing.T) {
		bc, buffer, page, _, _ := setup(t, []string{"image"})
		img := request(page, "https://example.com/a.png", "image", false, nil)
		imgRoute := &mockRoute{request: img}
		bc.route(imgRoute)
		if imgRoute.aborted != "blockedbyclient" || !buffer.takeBlocked(img) {
			t.Errorf("image on an allowed host: aborted=%q, want blocked", imgRoute.aborted)
		}
		script := &mockRoute{request: request(page, "https://example.com/a.js", "script", false, nil)}
		bc.route(script)
		if !script.continued {
			t.Error("script on an allowed host was not continued")
		}
	})
}

// TestCreateSessionHostPolicy checks that a manager with a host policy routes
// every session's requests, even one that blocks no resource types, and that
// the session reports a refused navigation.
func TestCreateSessionHostPolicy(t *testing.T) {
	bc := &mockBrowserContext{}
	pool := &mockBrowserPool{newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
		return bc, nil
	}}
	policy := &fakeHostPolicy{refused: map[string]bool{"127.0.0.1": true}}
	sess, err := NewManagerWithOptions(pool, ManagerOptions{HostPolicy: policy}).CreateSession(context.Background(), SessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if bc.route == nil {
		t.Fatal("no route registered for the host policy")
	}
	page := sess.ActivePage()
	req := &navRequest{
		mockRequest: &mockRequest{url: "http://127.0.0.1/", resourceType: "document", frame: &guardFrame{mockFrame: &mockFrame{page: page}}},
		navigation:  true,
	}
	bc.route(&mockRoute{request: req})
	if !sess.TakeRefusedNavigation(page) {
		t.Error("session did not report the refused navigation")
	}

	t.Run("session without a policy reports none", func(t *testing.T) {
		if (&BrowserSession{}).TakeRefusedNavigation(page) {
			t.Error("TakeRefusedNavigation = true without a host policy")
		}
	})
}
