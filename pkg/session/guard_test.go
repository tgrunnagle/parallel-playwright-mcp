package session

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// fakeHostPolicy refuses the hosts in refused, fails the ones in failing,
// answers that the ones in missing do not exist, and for the ones in hanging
// waits until the context ends. It counts its calls and records the last
// port it was asked about.
type fakeHostPolicy struct {
	refused  map[string]bool
	failing  map[string]bool
	missing  map[string]bool
	hanging  map[string]bool
	calls    int
	lastPort int
}

func (p *fakeHostPolicy) RefusesHost(ctx context.Context, host string, port int) (bool, error) {
	p.calls++
	p.lastPort = port
	if p.hanging[host] {
		<-ctx.Done()
		return false, ctx.Err()
	}
	if p.failing[host] {
		return false, errors.New("lookup failed")
	}
	if p.missing[host] {
		return false, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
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
			missing: map[string]bool{"missing.test": true},
			hanging: map[string]bool{"slow.test": true},
		}
		guard := newHostGuard(policy, "sess-guard", false)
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
		if got := guard.takeRefusedNavigation(page); got != NotRefused {
			t.Errorf("a subresource was remembered as a refused navigation (%v)", got)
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
		if got := guard.takeRefusedNavigation(page); got != RefusedPrivate {
			t.Fatalf("takeRefusedNavigation = %v, want RefusedPrivate", got)
		}
		if got := guard.takeRefusedNavigation(page); got != NotRefused {
			t.Errorf("refused navigation was remembered after it was taken (%v)", got)
		}
	})

	t.Run("refused child-frame navigation is not a page refusal", func(t *testing.T) {
		bc, _, page, guard, _ := setup(t, nil)
		parent := &guardFrame{mockFrame: &mockFrame{page: page}}
		bc.route(&mockRoute{request: request(page, "http://internal.test/", "document", true, parent)})
		if got := guard.takeRefusedNavigation(page); got != NotRefused {
			t.Errorf("an iframe's refused navigation was remembered for the page (%v)", got)
		}
	})

	t.Run("lookup failure refuses as unchecked and is not cached", func(t *testing.T) {
		bc, _, page, guard, policy := setup(t, nil)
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
		if got := guard.takeRefusedNavigation(page); got != RefusedUnchecked {
			t.Errorf("takeRefusedNavigation = %v, want RefusedUnchecked", got)
		}
	})

	t.Run("name that does not exist continues unless the browser is proxied", func(t *testing.T) {
		bc, _, page, guard, policy := setup(t, nil)
		for i := 0; i < 2; i++ {
			route := &mockRoute{request: request(page, "http://missing.test/", "document", true, nil)}
			bc.route(route)
			if !route.continued || route.aborted != "" {
				t.Errorf("request %d: continued=%v aborted=%q, want continued", i, route.continued, route.aborted)
			}
		}
		if policy.calls != 1 {
			t.Errorf("policy calls = %d, want 1: the answer is cached", policy.calls)
		}

		bc, _, page, guard, _ = setup(t, nil)
		guard.refuseNotFound = true
		route := &mockRoute{request: request(page, "http://missing.test/", "document", true, nil)}
		bc.route(route)
		if route.aborted != "blockedbyclient" {
			t.Errorf("proxied: aborted=%q, want blockedbyclient", route.aborted)
		}
		if got := guard.takeRefusedNavigation(page); got != RefusedUnchecked {
			t.Errorf("proxied: takeRefusedNavigation = %v, want RefusedUnchecked", got)
		}
	})

	t.Run("slow lookup refuses as unchecked when the check times out", func(t *testing.T) {
		bc, _, page, guard, _ := setup(t, nil)
		guard.timeout = 10 * time.Millisecond
		route := &mockRoute{request: request(page, "http://slow.test/", "document", true, nil)}
		bc.route(route)
		if route.aborted != "blockedbyclient" {
			t.Errorf("aborted=%q, want blockedbyclient", route.aborted)
		}
		if got := guard.takeRefusedNavigation(page); got != RefusedUnchecked {
			t.Errorf("takeRefusedNavigation = %v, want RefusedUnchecked", got)
		}
	})

	t.Run("path Go cannot parse is judged by its host", func(t *testing.T) {
		bc, _, page, _, policy := setup(t, nil)
		public := &mockRoute{request: request(page, "https://example.com/a/50%off.png", "image", false, nil)}
		bc.route(public)
		if !public.continued || public.aborted != "" {
			t.Errorf("public host: continued=%v aborted=%q, want continued", public.continued, public.aborted)
		}
		private := &mockRoute{request: request(page, "http://internal.test/a%zz#50%", "image", false, nil)}
		bc.route(private)
		if private.aborted != "blockedbyclient" {
			t.Errorf("private host: aborted=%q, want blockedbyclient", private.aborted)
		}
		if policy.calls != 2 {
			t.Errorf("policy calls = %d, want 2", policy.calls)
		}
	})

	t.Run("URL whose host cannot be read refuses as unchecked", func(t *testing.T) {
		bc, _, page, guard, policy := setup(t, nil)
		route := &mockRoute{request: request(page, "http://[::1/", "document", true, nil)}
		bc.route(route)
		if route.aborted != "blockedbyclient" || policy.calls != 0 {
			t.Errorf("aborted=%q calls=%d, want blockedbyclient without judging", route.aborted, policy.calls)
		}
		if got := guard.takeRefusedNavigation(page); got != RefusedUnchecked {
			t.Errorf("takeRefusedNavigation = %v, want RefusedUnchecked", got)
		}
	})

	t.Run("port too large for an int is judged as -1", func(t *testing.T) {
		bc, _, page, _, policy := setup(t, nil)
		bc.route(&mockRoute{request: request(page, "http://example.com:999999999999999999999/", "script", false, nil)})
		if policy.calls != 1 || policy.lastPort != -1 {
			t.Errorf("calls=%d lastPort=%d, want one call with port -1", policy.calls, policy.lastPort)
		}
	})

	t.Run("expired decisions are pruned past the cache size", func(t *testing.T) {
		bc, _, page, guard, _ := setup(t, nil)
		now := time.Now()
		guard.now = func() time.Time { return now }
		for i := 0; i < hostDecisionPruneSize; i++ {
			bc.route(&mockRoute{request: request(page, fmt.Sprintf("https://h%d.example/", i), "script", false, nil)})
		}
		if n := len(guard.decisions); n != hostDecisionPruneSize {
			t.Fatalf("cache holds %d decisions, want %d", n, hostDecisionPruneSize)
		}
		now = now.Add(hostDecisionTTL)
		bc.route(&mockRoute{request: request(page, "https://fresh.example/", "script", false, nil)})
		if n := len(guard.decisions); n != 1 {
			t.Errorf("cache holds %d decisions after pruning, want 1", n)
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
	if got := sess.TakeRefusedNavigation(page); got != RefusedPrivate {
		t.Errorf("TakeRefusedNavigation = %v, want RefusedPrivate", got)
	}

	t.Run("proxied browser type refuses names that do not exist", func(t *testing.T) {
		mgr := NewManagerWithOptions(pool, ManagerOptions{
			HostPolicy:      policy,
			ProxiedBrowsers: map[browser.BrowserType]bool{browser.BrowserFirefox: true},
		})
		for _, tc := range []struct {
			bt   browser.BrowserType
			want bool
		}{{"", false}, {browser.BrowserFirefox, true}} {
			s, err := mgr.CreateSession(context.Background(), SessionOptions{BrowserType: tc.bt})
			if err != nil {
				t.Fatalf("CreateSession(%q): %v", tc.bt, err)
			}
			if s.guard.refuseNotFound != tc.want {
				t.Errorf("CreateSession(%q): refuseNotFound = %v, want %v", tc.bt, s.guard.refuseNotFound, tc.want)
			}
		}
	})

	t.Run("session without a policy reports none", func(t *testing.T) {
		if got := (&BrowserSession{}).TakeRefusedNavigation(page); got != NotRefused {
			t.Errorf("TakeRefusedNavigation = %v without a host policy, want NotRefused", got)
		}
	})
}
