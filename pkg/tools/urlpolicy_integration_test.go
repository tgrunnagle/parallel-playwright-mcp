//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// allEngines are the browser types the per-engine subtests run on.
var allEngines = []browser.BrowserType{browser.BrowserChromium, browser.BrowserFirefox, browser.BrowserWebKit}

// egressFor returns the egress proxy the server runs for policy, closed when
// the test ends, or nil when it runs none: a nil policy, or one allowing
// private network addresses.
func egressFor(t *testing.T, policy *URLPolicy) session.EgressProxy {
	t.Helper()
	if !policy.RefusesPrivateNetwork() {
		return nil
	}
	proxy := egress.New(policy)
	t.Cleanup(func() { proxy.Close() })
	return proxy
}

// startSinkPool starts a pool whose browsers are launched with an egress
// sink as their proxy, as the server launches them while it refuses private
// network addresses, and stops it when the test ends. The sink refuses
// everything whatever its proxy's policy, so one serves every session proxy
// the test builds.
func startSinkPool(t *testing.T) browser.BrowserPool {
	t.Helper()
	return startSinkPoolWith(t, nil)
}

// startSinkPoolWith is startSinkPool with chromium as Chromium's launch
// options.
func startSinkPoolWith(t *testing.T, chromium *browser.BrowserLaunchOptions) browser.BrowserPool {
	t.Helper()
	proxy := egress.New(NewURLPolicy(false))
	t.Cleanup(func() { proxy.Close() })
	sink, err := proxy.ListenSink()
	if err != nil {
		t.Fatal(err)
	}
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true, Proxy: sink.URL(), ChromiumOptions: chromium})
	if err := pool.Start(context.Background()); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Failed to start pool: %v", err)
	}
	t.Cleanup(func() { pool.Stop(context.Background()) })
	return pool
}

// hitServer is an httptest server on 127.0.0.1 that counts requests by path.
type hitServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

// newHitServer starts a hitServer that answers with handler.
func newHitServer(t *testing.T, handler http.HandlerFunc) *hitServer {
	t.Helper()
	s := &hitServer{hits: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		s.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// count returns the requests the server got for path, or for every path
// when path is "".
func (s *hitServer) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if path != "" {
		return s.hits[path]
	}
	n := 0
	for _, c := range s.hits {
		n += c
	}
	return n
}

// port returns the server's port.
func (s *hitServer) port(t *testing.T) int {
	t.Helper()
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	fmt.Sscan(u.Port(), &port)
	return port
}

// secretText is the text the private fixture serves, which must never be
// read through a refused session.
const secretText = "PRIVATE-FIXTURE-SECRET"

// newPrivateFixture starts the server the tests treat as private.
func newPrivateFixture(t *testing.T) *hitServer {
	return newHitServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".png") {
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte{0x89, 'P', 'N', 'G'})
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<html><head><title>Private</title></head><body><p>%s</p></body></html>", secretText)
	})
}

// policyByPort returns a policy refusing private addresses whose address
// test treats only privatePort as private, so a second loopback server can
// stand for a public site.
func policyByPort(privatePort int) *URLPolicy {
	p := NewURLPolicy(false)
	p.PrivateAddr = func(_ netip.Addr, port int) bool { return port == privatePort }
	return p
}

// policyHandlers are the handlers TestURLPolicyIntegration drives, built
// with one policy and a manager whose sessions apply it.
type policyHandlers struct {
	mgr         session.BrowserSessionManager
	navigate    func(args map[string]any) *mcp.CallToolResult
	getLinks    func(args map[string]any) *mcp.CallToolResult
	navExtract  func(args map[string]any) *mcp.CallToolResult
	extract     func(args map[string]any) *mcp.CallToolResult
	networkLogs func(args map[string]any) *mcp.CallToolResult
	tabNew      func(args map[string]any) *mcp.CallToolResult
	goBack      func(args map[string]any) *mcp.CallToolResult
	goForward   func(args map[string]any) *mcp.CallToolResult
	reload      func(args map[string]any) *mcp.CallToolResult
}

// newPolicyHandlers builds a manager on pool whose sessions connect through
// the egress proxy for policy, and the handlers that use it.
func newPolicyHandlers(t *testing.T, pool browser.BrowserPool, policy *URLPolicy) *policyHandlers {
	t.Helper()
	return newPolicyHandlersWith(t, pool, policy, egressFor(t, policy))
}

// newPolicyHandlersWith is newPolicyHandlers with the sessions' egress proxy
// given, nil for none.
func newPolicyHandlersWith(t *testing.T, pool browser.BrowserPool, policy *URLPolicy, proxy session.EgressProxy) *policyHandlers {
	t.Helper()
	mgr := session.NewManagerWithOptions(pool, session.ManagerOptions{Egress: proxy})
	t.Cleanup(func() { mgr.CloseAll(context.Background()) })
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), policy)
	getLinks := GetLinksHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), policy)
	navExtract := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), policy, nil)
	extract := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	logs := GetNetworkLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	tabNew := TabNewHandler(mgr, DefaultTimeoutConfig(), policy)
	goBack := GoBackHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	goForward := GoForwardHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	reload := ReloadHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	return &policyHandlers{
		mgr:      mgr,
		navigate: func(args map[string]any) *mcp.CallToolResult { return callTool(t, navigate, "navigate", args) },
		getLinks: func(args map[string]any) *mcp.CallToolResult { return callTool(t, getLinks, "get_links", args) },
		navExtract: func(args map[string]any) *mcp.CallToolResult {
			return callTool(t, navExtract, "navigate_and_extract_text", args)
		},
		extract:     func(args map[string]any) *mcp.CallToolResult { return callTool(t, extract, "extract_text", args) },
		networkLogs: func(args map[string]any) *mcp.CallToolResult { return callTool(t, logs, "get_network_logs", args) },
		tabNew:      func(args map[string]any) *mcp.CallToolResult { return callTool(t, tabNew, "tab_new", args) },
		goBack:      func(args map[string]any) *mcp.CallToolResult { return callTool(t, goBack, "go_back", args) },
		goForward:   func(args map[string]any) *mcp.CallToolResult { return callTool(t, goForward, "go_forward", args) },
		reload:      func(args map[string]any) *mcp.CallToolResult { return callTool(t, reload, "reload", args) },
	}
}

// newSession creates a session of browserType on h's manager.
func (h *policyHandlers) newSession(t *testing.T, browserType browser.BrowserType) string {
	t.Helper()
	sess, err := h.mgr.CreateSession(context.Background(), session.SessionOptions{BrowserType: browserType, Headless: true})
	if err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("CreateSession(%s): %v", browserType, err)
	}
	t.Cleanup(func() { h.mgr.CloseSession(context.Background(), sess.ID) })
	return sess.ID
}

// waitForLogEntry polls the session's network log until it has an entry
// whose URL ends with suffix, and returns it. Failures are logged
// asynchronously, so a refused request's entry can lag the tool call.
func (h *policyHandlers) waitForLogEntry(t *testing.T, id, suffix string) map[string]any {
	t.Helper()
	var seen []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		r := h.networkLogs(map[string]any{"sessionId": id})
		if r.IsError {
			t.Fatalf("get_network_logs failed: %s", extractTextContent(r.Content))
		}
		var entries []map[string]any
		if err := json.Unmarshal([]byte(r.Content[0].(mcp.TextContent).Text), &entries); err != nil {
			t.Fatalf("network log is not a JSON array: %v", err)
		}
		seen = seen[:0]
		for _, e := range entries {
			u, _ := e["url"].(string)
			if strings.HasSuffix(u, suffix) {
				return e
			}
			seen = append(seen, u)
		}
	}
	t.Fatalf("network log has no entry ending %s; last poll saw %q", suffix, seen)
	return nil
}

// sourceTitle returns the title in an extract_text result's source block.
func sourceTitle(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	last, ok := result.Content[len(result.Content)-1].(mcp.TextContent)
	if !ok {
		t.Fatalf("last content block is %T, want text", result.Content[len(result.Content)-1])
	}
	var src struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal([]byte(last.Text), &src); err != nil {
		t.Fatalf("source block %q is not JSON: %v", last.Text, err)
	}
	return src.Title
}

// wantError fails the test unless result is an error starting with code and
// containing reason.
func wantError(t *testing.T, result *mcp.CallToolResult, code, reason string) {
	t.Helper()
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, code) || !strings.Contains(text, reason) {
		t.Errorf("result = %q, want a %s error containing %q", text, code, reason)
	}
}

func TestURLPolicyIntegration(t *testing.T) {
	// Sessions that refuse private addresses run on a pool launched with
	// the sink, as the server runs them; sessions that allow them run on a
	// pool launched with no proxy, as the server runs those.
	pool := startSinkPool(t)
	openPool, _ := setupPoolAndManager(t)
	defer openPool.Stop(context.Background())

	private := newPrivateFixture(t)
	privatePort := private.port(t)

	// The real address test: every loopback address is private.
	strict := newPolicyHandlers(t, pool, NewURLPolicy(false))

	t.Run("javascript scheme refused", func(t *testing.T) {
		id := strict.newSession(t, browser.BrowserChromium)
		if r := strict.navigate(map[string]any{"sessionId": id, "url": "data:text/html,<title>Original</title><p>hello</p>"}); r.IsError {
			t.Fatalf("navigate to a data: URL failed: %s", extractTextContent(r.Content))
		}
		wantError(t, strict.navigate(map[string]any{"sessionId": id, "url": "javascript:document.title='x'"}), "[-32602]", `scheme "javascript"`)
		r := strict.extract(map[string]any{"sessionId": id})
		if r.IsError {
			t.Fatalf("extract_text failed: %s", extractTextContent(r.Content))
		}
		if got := sourceTitle(t, r); got != "Original" {
			t.Errorf("title after the refused javascript: URL = %q, want Original", got)
		}
	})

	t.Run("loopback refused", func(t *testing.T) {
		id := strict.newSession(t, browser.BrowserChromium)
		wantError(t, strict.navigate(map[string]any{"sessionId": id, "url": private.URL + "/"}), "[-32602]", privateNetworkReason)
		if n := private.count(""); n != 0 {
			t.Errorf("fixture received %d requests, want 0", n)
		}
	})

	t.Run("page redirects itself to loopback", func(t *testing.T) {
		before := private.count("")
		id := strict.newSession(t, browser.BrowserChromium)
		page := fmt.Sprintf(`data:text/html,<meta http-equiv="refresh" content="0;url=%s/refreshed"><p>waiting</p>`, private.URL)
		if r := strict.navigate(map[string]any{"sessionId": id, "url": page}); r.IsError {
			t.Fatalf("navigate to the data: page failed: %s", extractTextContent(r.Content))
		}
		// Wait for the refresh to fire and be refused before asserting
		// that it never reached the fixture.
		if entry := strict.waitForLogEntry(t, id, "/refreshed"); entry["blocked"] != true {
			t.Errorf("refresh entry = %v, want blocked: true", entry)
		}
		if n := private.count("") - before; n != 0 {
			t.Errorf("fixture received %d requests, want 0", n)
		}
		r := strict.extract(map[string]any{"sessionId": id})
		if strings.Contains(extractTextContent(r.Content), secretText) {
			t.Errorf("extract_text read the private fixture: %q", extractTextContent(r.Content))
		}
	})

	t.Run("alternate loopback spellings", func(t *testing.T) {
		id := strict.newSession(t, browser.BrowserChromium)
		before := private.count("")
		for _, target := range []string{
			fmt.Sprintf("http://2130706433:%d/", privatePort),
			fmt.Sprintf("http://foo.localhost:%d/", privatePort),
		} {
			r := strict.navigate(map[string]any{"sessionId": id, "url": target})
			if !r.IsError {
				t.Errorf("navigate to %s succeeded, want a refusal", target)
			}
		}
		if n := private.count("") - before; n != 0 {
			t.Errorf("fixture received %d requests, want 0", n)
		}
	})

	t.Run("reserved addresses refused", func(t *testing.T) {
		id := strict.newSession(t, browser.BrowserChromium)
		wantError(t, strict.navigate(map[string]any{"sessionId": id, "url": "http://168.63.129.16/"}), "[-32602]", privateNetworkReason)
		page := `data:text/html,<p>reserved</p><img src="http://168.63.129.16/x.png"><img src="http://[2001::1]/x.png">`
		if r := strict.navigate(map[string]any{"sessionId": id, "url": page}); r.IsError {
			t.Fatalf("navigate to the data: page failed: %s", extractTextContent(r.Content))
		}
		for _, suffix := range []string{"168.63.129.16/x.png", "[2001::1]/x.png"} {
			if entry := strict.waitForLogEntry(t, id, suffix); entry["blocked"] != true {
				t.Errorf("entry for %s = %v, want blocked: true", suffix, entry)
			}
		}
	})

	// A second loopback server stands for a public site; only the private
	// fixture's port is private.
	byPort := newPolicyHandlers(t, pool, policyByPort(privatePort))
	var public *hitServer
	public = newHitServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, private.URL+"/redirected", http.StatusFound)
		case "/redirect-img":
			http.Redirect(w, r, private.URL+"/redirected-img.png", http.StatusFound)
		case "/redirect-fetch":
			w.Header().Set("Access-Control-Allow-Origin", "*")
			http.Redirect(w, r, private.URL+"/redirected-fetch", http.StatusFound)
		case "/redirecting-page":
			// An image and a fetch, each redirected to the private fixture;
			// the page reports how each ended in its title.
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><p>Public page</p><script>
				const done = {};
				const report = () => { if (done.img && done.fetch) document.title = "img:" + done.img + " fetch:" + done.fetch; };
				const img = new Image();
				img.onload = () => { done.img = "loaded"; report(); };
				img.onerror = () => { done.img = "failed"; report(); };
				img.src = "/redirect-img";
				fetch("/redirect-fetch").then(r => r.text()).then(() => { done.fetch = "loaded"; report(); }, () => { done.fetch = "failed"; report(); });
			</script></body></html>`)
		case "/embeds":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<html><body><p>Public page</p><img src="%s/x.png"></body></html>`, private.URL)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body><p>Public page</p></body></html>")
		}
	})

	for _, bt := range allEngines {
		t.Run("redirect to a private address/"+string(bt), func(t *testing.T) {
			// The proxy makes every redirect hop's connection, so it judges
			// the hop where Playwright's route never saw it.
			id := byPort.newSession(t, bt)
			redirected := func() int {
				return private.count("/redirected") + private.count("/redirected-img.png") + private.count("/redirected-fetch")
			}
			before := redirected()
			wantError(t, byPort.navigate(map[string]any{"sessionId": id, "url": public.URL + "/redirect"}), "[-32004]", refusedNavigationReason)

			// A subresource and a page fetch redirected there fail too. The
			// same session loads the page at once: navigate returned only once
			// the browser finished the refused navigation, so it does not
			// interrupt this one (#252).
			if r := byPort.navigate(map[string]any{"sessionId": id, "url": public.URL + "/redirecting-page"}); r.IsError {
				t.Fatalf("navigate to the redirecting page failed: %s", extractTextContent(r.Content))
			}
			sess, ok := byPort.mgr.GetSession(context.Background(), id)
			if !ok {
				t.Fatal("session not found")
			}
			var title string
			waitFor(t, 15*time.Second, "the page to report its image and fetch", func() bool {
				title, _ = sess.ActivePage().Title()
				return strings.HasPrefix(title, "img:")
			})
			if title != "img:failed fetch:failed" {
				t.Errorf("page reported %q, want the redirected image and fetch to fail", title)
			}
			if n := redirected() - before; n != 0 {
				t.Errorf("private routes received %d requests, want 0", n)
			}
		})

		t.Run("navigation right after a refused one/"+string(bt), func(t *testing.T) {
			// Chromium commits its error page, and Firefox the refused hop's,
			// after page.Goto fails; a navigation sent at once must not be
			// interrupted by that commit (#252). Each round sends the refused
			// navigation and then, at once, each of the tools that navigates.
			//
			// Each call must also return well before the 2s bound on the wait
			// for that commit: a call that ran into the bound means the commit
			// was missed, and would pass on success alone.
			const commitBound = 2 * time.Second
			timed := func(round int, tool string, call func(map[string]any) *mcp.CallToolResult, args map[string]any) *mcp.CallToolResult {
				t.Helper()
				began := time.Now()
				r := call(args)
				if took := time.Since(began); took >= commitBound {
					t.Errorf("round %d: %s took %v, want under the %v commit bound", round, tool, took, commitBound)
				}
				return r
			}
			refuse := func(round int, id string) {
				t.Helper()
				r := timed(round, "the refused navigate", byPort.navigate, map[string]any{"sessionId": id, "url": public.URL + "/redirect"})
				wantError(t, r, "[-32004]", refusedNavigationReason)
			}
			// notInterrupted fails when a history call that may fail for its
			// own reasons (the entry it loads is refused again) was
			// interrupted by the refused navigation.
			notInterrupted := func(round int, tool string, r *mcp.CallToolResult) {
				t.Helper()
				if text := extractTextContent(r.Content); strings.Contains(text, "interrupted by another navigation") {
					t.Fatalf("round %d: %s right after the refused navigation was interrupted: %s", round, tool, text)
				}
			}

			id := byPort.newSession(t, bt)
			for round := range 5 {
				refuse(round, id)
				if r := timed(round, "navigate", byPort.navigate, map[string]any{"sessionId": id, "url": public.URL + "/allowed"}); r.IsError {
					t.Fatalf("round %d: navigate right after the refused navigation failed: %s", round, extractTextContent(r.Content))
				}

				refuse(round, id)
				if r := timed(round, "get_links", byPort.getLinks, map[string]any{"sessionId": id, "url": public.URL + "/allowed"}); r.IsError {
					t.Fatalf("round %d: get_links right after the refused navigation failed: %s", round, extractTextContent(r.Content))
				}

				// go_back leaves the refused navigation's error page, or with
				// none, as on WebKit, the page before it.
				refuse(round, id)
				if r := timed(round, "go_back", byPort.goBack, map[string]any{"sessionId": id}); r.IsError {
					t.Fatalf("round %d: go_back right after the refused navigation failed: %s", round, extractTextContent(r.Content))
				}

				// go_forward returns to the error page's entry, whose URL the
				// proxy refuses again, or finds no next page on WebKit; reload
				// loads the refused URL again, or on WebKit the page before.
				// Either may fail for that refusal, but neither is interrupted.
				notInterrupted(round, "go_forward", timed(round, "go_forward", byPort.goForward, map[string]any{"sessionId": id}))
				refuse(round, id)
				notInterrupted(round, "reload", timed(round, "reload", byPort.reload, map[string]any{"sessionId": id}))
			}
		})

		t.Run("the proxy resolves names/"+string(bt), func(t *testing.T) {
			// Only the policy's lookup knows the name, so the page loads
			// only if the proxy, not the browser, resolves it.
			policy := policyByPort(privatePort)
			policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
				if host == "only-the-policy-resolves.test" {
					return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
				}
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			h := newPolicyHandlers(t, pool, policy)
			id := h.newSession(t, bt)
			before := public.count("/named")
			r := h.navigate(map[string]any{"sessionId": id, "url": fmt.Sprintf("http://only-the-policy-resolves.test:%d/named", public.port(t))})
			if r.IsError {
				t.Fatalf("navigate to a name only the policy resolves failed: %s", extractTextContent(r.Content))
			}
			if n := public.count("/named") - before; n != 1 {
				t.Errorf("public fixture received %d requests for /named, want 1", n)
			}
		})

		t.Run("name that does not exist/"+string(bt), func(t *testing.T) {
			policy := policyByPort(privatePort)
			policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			h := newPolicyHandlers(t, pool, policy)
			id := h.newSession(t, bt)
			wantError(t, h.navigate(map[string]any{"sessionId": id, "url": fmt.Sprintf("http://missing.test:%d/", public.port(t))}), "[-32004]", uncheckedNavigationReason)
		})
	}

	t.Run("navigation refused by the proxy", func(t *testing.T) {
		// A host whose lookup fails passes the check before page.Goto, which
		// leaves it to the proxy; the proxy refuses it, and the tool reports
		// that the host could not be checked rather than a bare network
		// error or a private address.
		policy := NewURLPolicy(false)
		policy.Lookup = func(context.Context, string) ([]netip.Addr, error) {
			return nil, &net.DNSError{Err: "server misbehaving", Name: "flaky.test"}
		}
		h := newPolicyHandlers(t, pool, policy)
		id := h.newSession(t, browser.BrowserChromium)
		wantError(t, h.navigate(map[string]any{"sessionId": id, "url": "http://flaky.test/"}), "[-32004]", uncheckedNavigationReason)
		// The refusal is consumed, so a later ordinary failure is not
		// reported as one.
		sess, ok := h.mgr.GetSession(context.Background(), id)
		if !ok {
			t.Fatal("session not found")
		}
		if refusal, _ := sess.TakeRefusedNavigation(sess.ActivePage()); refusal != egress.ReasonNone {
			t.Error("the refusal was still recorded after navigate reported it")
		}

		// get_links with url and navigate_and_extract_text report it the same way.
		wantError(t, h.getLinks(map[string]any{"sessionId": id, "url": "http://flaky.test/"}), "[-32004]", uncheckedNavigationReason)
		wantError(t, h.navExtract(map[string]any{"url": "http://flaky.test/"}), "[-32004]", uncheckedNavigationReason)

		// So does tab_new, whose page connects through the proxy too; the
		// refused tab leaves the session and closes.
		wantError(t, h.tabNew(map[string]any{"sessionId": id, "url": "http://flaky.test/"}), "[-32004]", uncheckedNavigationReason)
		if n := sess.PageCount(); n != 1 {
			t.Errorf("PageCount after the refused tab_new = %d, want 1", n)
		}
		waitFor(t, 5*time.Second, "the refused tab to close", func() bool { return len(sess.Context.Pages()) == 1 })
	})

	t.Run("tab_new navigation the proxy finds private", func(t *testing.T) {
		// Only flip.test's lookups count: full Chromium also connects to
		// hosts of its own (such as www.google.com) through the session's
		// proxy, which this lookup refuses.
		var lookups atomic.Int32
		policy := NewURLPolicy(false)
		policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != "flip.test" || lookups.Add(1) == 1 {
				return nil, &net.DNSError{Err: "server misbehaving", Name: host}
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		h := newPolicyHandlers(t, pool, policy)
		id := h.newSession(t, browser.BrowserChromium)
		before := private.count("")
		wantError(t, h.tabNew(map[string]any{"sessionId": id, "url": fmt.Sprintf("http://flip.test:%d/", privatePort)}), "[-32004]", refusedNavigationReason)
		if n := private.count("") - before; n != 0 {
			t.Errorf("fixture received %d requests, want 0", n)
		}
		sess, ok := h.mgr.GetSession(context.Background(), id)
		if !ok {
			t.Fatal("session not found")
		}
		if n := sess.PageCount(); n != 1 {
			t.Errorf("PageCount after the refused tab_new = %d, want 1", n)
		}
	})

	t.Run("navigation the proxy finds private", func(t *testing.T) {
		// The check before page.Goto cannot judge the host, so the proxy's
		// later lookup, which finds a private address, refuses it.
		// Only flip.test's lookups count: full Chromium also connects to
		// hosts of its own (such as www.google.com) through the session's
		// proxy, which this lookup refuses.
		var lookups atomic.Int32
		policy := NewURLPolicy(false)
		policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != "flip.test" || lookups.Add(1) == 1 {
				return nil, &net.DNSError{Err: "server misbehaving", Name: host}
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		h := newPolicyHandlers(t, pool, policy)
		id := h.newSession(t, browser.BrowserChromium)
		before := private.count("")
		wantError(t, h.navigate(map[string]any{"sessionId": id, "url": fmt.Sprintf("http://flip.test:%d/", privatePort)}), "[-32004]", refusedNavigationReason)
		if n := private.count("") - before; n != 0 {
			t.Errorf("fixture received %d requests, want 0", n)
		}
		if n := lookups.Load(); n < 2 {
			t.Errorf("lookups = %d, want the check and the proxy to look the host up", n)
		}
	})

	t.Run("subresource refused", func(t *testing.T) {
		id := byPort.newSession(t, browser.BrowserChromium)
		nav := byPort.navigate(map[string]any{"sessionId": id, "url": public.URL + "/embeds"})
		if nav.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(nav.Content))
		}
		if n := private.count("/x.png"); n != 0 {
			t.Errorf("private fixture received %d requests for the image, want 0", n)
		}

		t.Run("refusal is logged as blocked", func(t *testing.T) {
			for _, f := range summaryOf(t, nav).FailedRequests {
				if strings.Contains(f, "/x.png") {
					t.Errorf("failedRequests lists the refused image: %v", summaryOf(t, nav).FailedRequests)
				}
			}
			if entry := byPort.waitForLogEntry(t, id, "/x.png"); entry["blocked"] != true {
				t.Errorf("image entry = %v, want blocked: true", entry)
			}
		})
	})

	t.Run("connect failure names the target", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		closed := ln.Addr().String()
		ln.Close()
		id := byPort.newSession(t, browser.BrowserChromium)
		wantError(t, byPort.navigate(map[string]any{"sessionId": id, "url": "http://" + closed + "/"}), "[-32004]", "could not connect to "+closed)
	})

	// newCachedServer serves a page whose image may be cached for an hour.
	newCachedServer := func(t *testing.T) *hitServer {
		return newHitServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/cached.png" {
				w.Header().Set("Content-Type", "image/png")
				w.Header().Set("Cache-Control", "public, max-age=3600")
				w.Write([]byte{0x89, 'P', 'N', 'G'})
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><p>Cached</p><img src="/cached.png"></body></html>`)
		})
	}
	for _, tc := range []struct {
		name   string
		pool   browser.BrowserPool
		policy *URLPolicy
	}{
		{"allowed network keeps the cache", openPool, NewURLPolicy(true)},
		// No route is registered without blockResources, so the proxy
		// leaves the browser's HTTP cache on.
		{"refusing sessions keep the cache", pool, policyByPort(privatePort)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cached := newCachedServer(t)
			h := newPolicyHandlers(t, tc.pool, tc.policy)
			id := h.newSession(t, browser.BrowserChromium)
			for _, path := range []string{"/first", "/second"} {
				if r := h.navigate(map[string]any{"sessionId": id, "url": cached.URL + path}); r.IsError {
					t.Fatalf("navigate to %s failed: %s", path, extractTextContent(r.Content))
				}
			}
			if n := cached.count("/cached.png"); n != 1 {
				t.Errorf("cacheable image requested %d times, want 1: the cache is off", n)
			}
		})
	}
}
