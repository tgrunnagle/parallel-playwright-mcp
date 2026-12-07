//go:build integration

package tools

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// recaptchaAnchorURL is where the challenge fixtures embed a reCAPTCHA
// widget; a route on the page fulfills it, so no request leaves the machine.
const recaptchaAnchorURL = "https://www.google.com/recaptcha/api2/anchor?k=test"

// widgetFrame is an iframe at a known box: 304 by 78 CSS pixels at (30, 40)
// in the viewport.
const widgetFrame = `<iframe src="` + recaptchaAnchorURL + `" title="reCAPTCHA" ` +
	`style="position:absolute;left:30px;top:40px;width:304px;height:78px;border:0"></iframe>`

// startChallengeServer serves the challenge detection and wait fixtures.
func startChallengeServer(t *testing.T) *httptest.Server {
	t.Helper()
	page := func(w http.ResponseWriter, status int, title, body string) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		fmt.Fprintf(w, "<!DOCTYPE html><html><head><title>%s</title></head><body style=\"margin:0\">%s</body></html>", title, body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/widget", func(w http.ResponseWriter, r *http.Request) {
		page(w, http.StatusOK, "Sign in", "<p>Please confirm.</p>"+widgetFrame)
	})
	mux.HandleFunc("/widget-long", func(w http.ResponseWriter, r *http.Request) {
		page(w, http.StatusOK, "Article", "<p>"+strings.Repeat("Lorem ipsum ", 5000/12+1)[:5000]+"</p>"+widgetFrame)
	})
	mux.HandleFunc("/cf-header", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("cf-mitigated", "challenge")
		page(w, http.StatusForbidden, "Welcome", "<p>Hello.</p>")
	})
	// /clears?run=<id>&n=<count> answers its first count requests for a run
	// with a "Just a moment..." challenge that reloads itself after two
	// seconds, and later ones with a page titled Real. A large count never
	// clears. no-store keeps the challenge out of the back/forward cache, so
	// go_back loads it again.
	var mu sync.Mutex
	served := map[string]int{}
	mux.HandleFunc("/clears", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		mu.Lock()
		served[r.URL.Query().Get("run")]++
		count := served[r.URL.Query().Get("run")]
		mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		if count > n {
			page(w, http.StatusOK, "Real", "<p>Real content</p>")
			return
		}
		page(w, http.StatusOK, "Just a moment...", "<p>Checking your browser</p><script>setTimeout(() => location.reload(), 2000);</script>")
	})
	mux.HandleFunc("/plain", func(w http.ResponseWriter, r *http.Request) {
		page(w, http.StatusOK, "Plain", "<p>Plain page</p>")
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// routeRecaptcha fulfills the reCAPTCHA anchor URL on the session's active
// page with a small document.
func routeRecaptcha(t *testing.T, mgr session.BrowserSessionManager, sessionID string) {
	t.Helper()
	sess, ok := mgr.GetSession(context.Background(), sessionID)
	if !ok {
		t.Fatalf("session %s not found", sessionID)
	}
	err := sess.ActivePage().Route("https://www.google.com/recaptcha/**", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status:      playwright.Int(http.StatusOK),
			ContentType: playwright.String("text/html"),
			Body:        "<!DOCTYPE html><html><body><div>I'm not a robot</div></body></html>",
		})
	})
	if err != nil {
		t.Fatalf("route: %v", err)
	}
}

// TestChallengeDetectionIntegration checks the challenge object a real page
// gives: a widget frame's vendor and box, a long page with a widget that is
// not a suspected block, and Cloudflare's header alone.
func TestChallengeDetectionIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startChallengeServer(t)
	sessionID := openSessionAt(t, mgr, "about:blank")
	routeRecaptcha(t, mgr, sessionID)
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)

	summaryAt := func(t *testing.T, path string) (stateSummary, string) {
		t.Helper()
		result := callIntegrationTool(t, navigate, "navigate", map[string]any{
			"sessionId": sessionID, "url": ts.URL + path, "challengeWaitMs": 0,
		})
		if result.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(result.Content))
		}
		return actionSummary(t, result)
	}

	t.Run("widget box", func(t *testing.T) {
		summary, raw := summaryAt(t, "/widget")
		if summary.SuspectedBlock == "" || summary.Challenge == nil {
			t.Fatalf("summary = %s, want a suspected block with a challenge", raw)
		}
		c := summary.Challenge
		if c.Vendor != vendorRecaptcha || c.Kind != kindInteractive {
			t.Errorf("challenge = %+v, want recaptcha interactive", c)
		}
		if c.Widget == nil {
			t.Fatalf("challenge has no widget: %s", raw)
		}
		want := challengeWidget{X: 30, Y: 40, Width: 304, Height: 78}
		got := *c.Widget
		if math.Abs(got.X-want.X) > 1 || math.Abs(got.Y-want.Y) > 1 || math.Abs(got.Width-want.Width) > 1 || math.Abs(got.Height-want.Height) > 1 {
			t.Errorf("widget = %+v, want %+v within 1 pixel", got, want)
		}
	})

	t.Run("long page with a widget", func(t *testing.T) {
		summary, raw := summaryAt(t, "/widget-long")
		if summary.SuspectedBlock != "" || summary.Challenge != nil || strings.Contains(raw, "challenge") {
			t.Errorf("summary = %s, want neither suspectedBlock nor challenge", raw)
		}
	})

	t.Run("header only", func(t *testing.T) {
		summary, raw := summaryAt(t, "/cf-header")
		if summary.SuspectedBlock != "response header cf-mitigated: challenge" {
			t.Errorf("suspectedBlock = %q, want the header reason", summary.SuspectedBlock)
		}
		if summary.Challenge == nil || *summary.Challenge != (challenge{Vendor: vendorCloudflare, Kind: kindUnknown}) {
			t.Errorf("summary = %s, want challenge cloudflare unknown", raw)
		}
		if summary.HTTPStatus == nil || *summary.HTTPStatus != http.StatusForbidden {
			t.Errorf("httpStatus = %v, want 403", summary.HTTPStatus)
		}
	})
}

// TestChallengeWaitIntegration checks that the navigation tools wait for a
// challenge that clears itself, give up at their budget, and do not wait on
// an interactive one.
func TestChallengeWaitIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startChallengeServer(t)
	timeouts := DefaultTimeoutConfig()
	// A nil response config is the default 15-second challenge wait.
	navigate := NavigateHandler(mgr, timeouts, nil, nil)
	reload := ReloadHandler(mgr, timeouts, nil)
	goBack := GoBackHandler(mgr, timeouts, nil)
	goForward := GoForwardHandler(mgr, timeouts, nil)

	// run calls a navigation tool and returns its summary and how long it took.
	run := func(t *testing.T, handler server.ToolHandlerFunc, name string, args map[string]any) (stateSummary, string, time.Duration) {
		t.Helper()
		start := time.Now()
		result := callIntegrationTool(t, handler, name, args)
		elapsed := time.Since(start)
		if result.IsError {
			t.Fatalf("%s failed: %s", name, extractTextContent(result.Content))
		}
		summary, raw := actionSummary(t, result)
		return summary, raw, elapsed
	}
	wantCleared := func(t *testing.T, name string, summary stateSummary, raw string) {
		t.Helper()
		if summary.Title == nil || *summary.Title != "Real" || summary.SuspectedBlock != "" || summary.Challenge != nil {
			t.Errorf("%s summary = %s, want the page titled Real with no suspected block", name, raw)
		}
		if !summary.ChallengeCleared || summary.ChallengeWaitedMs == nil || *summary.ChallengeWaitedMs <= 0 {
			t.Errorf("%s summary = %s, want challengeCleared true and challengeWaitedMs above 0", name, raw)
		}
	}
	runID := 0
	clearsURL := func(n int) string {
		runID++
		return fmt.Sprintf("%s/clears?run=%d&n=%d", ts.URL, runID, n)
	}

	t.Run("managed challenge clears", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, "about:blank")

		summary, raw, _ := run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": clearsURL(1)})
		wantCleared(t, "navigate", summary, raw)

		// Through a second challenge page before the real one.
		summary, raw, _ = run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": clearsURL(2)})
		wantCleared(t, "navigate through two challenges", summary, raw)

		// reload of a challenge page shown without the wait.
		url := clearsURL(2)
		if s, raw, _ := run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": url, "challengeWaitMs": 0}); s.Challenge == nil || s.ChallengeWaitedMs != nil {
			t.Fatalf("navigate with challengeWaitMs 0 = %s, want the challenge and no wait", raw)
		}
		summary, raw, _ = run(t, reload, "reload", map[string]any{"sessionId": sessionID})
		wantCleared(t, "reload", summary, raw)

		// go_back to a challenge page.
		url = clearsURL(2)
		if s, raw, _ := run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": url, "challengeWaitMs": 0}); s.Challenge == nil {
			t.Fatalf("navigate with challengeWaitMs 0 = %s, want the challenge", raw)
		}
		if _, raw, _ := run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + "/plain"}); strings.Contains(raw, "challenge") {
			t.Fatalf("navigate to the plain page = %s, want no challenge", raw)
		}
		summary, raw, _ = run(t, goBack, "go_back", map[string]any{"sessionId": sessionID})
		wantCleared(t, "go_back", summary, raw)

		// go_forward to a challenge page: go back from it without the wait,
		// then forward with the default wait. no-store makes go_forward load
		// it again, through a second challenge page before the real one.
		sessionID = openSessionAt(t, mgr, ts.URL+"/plain")
		if s, raw, _ := run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": clearsURL(3), "challengeWaitMs": 0}); s.Challenge == nil {
			t.Fatalf("navigate with challengeWaitMs 0 = %s, want the challenge", raw)
		}
		if s, raw, _ := run(t, goBack, "go_back", map[string]any{"sessionId": sessionID, "challengeWaitMs": 0}); s.Title == nil || *s.Title != "Plain" {
			t.Fatalf("go_back = %s, want the plain page", raw)
		}
		summary, raw, _ = run(t, goForward, "go_forward", map[string]any{"sessionId": sessionID})
		wantCleared(t, "go_forward", summary, raw)
	})

	t.Run("wait stays within the call's timeout", func(t *testing.T) {
		// The default 15-second wait on a challenge that never clears ends
		// before the call's 3-second timeout, keeping the read reserve.
		sessionID := openSessionAt(t, mgr, "about:blank")
		for _, tc := range []struct {
			name    string
			handler server.ToolHandlerFunc
			args    map[string]any
		}{
			{"navigate", navigate, map[string]any{"sessionId": sessionID, "url": clearsURL(1000), "timeout": float64(3000)}},
			{"reload", reload, map[string]any{"sessionId": sessionID, "timeout": float64(3000)}},
		} {
			summary, raw, elapsed := run(t, tc.handler, tc.name, tc.args)
			if elapsed >= 3000*time.Millisecond {
				t.Errorf("%s took %v, want it within its 3000ms timeout", tc.name, elapsed)
			}
			if summary.Challenge == nil || summary.ChallengeWaitedMs == nil || summary.ChallengeCleared {
				t.Errorf("%s summary = %s, want the challenge, challengeWaitedMs, and no challengeCleared", tc.name, raw)
			}
		}
	})

	t.Run("wait runs out", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, "about:blank")
		summary, raw, elapsed := run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": clearsURL(1000), "challengeWaitMs": 1500})
		if elapsed < 1500*time.Millisecond || elapsed >= 3000*time.Millisecond {
			t.Errorf("navigate took %v, want at least 1500ms and under 3000ms", elapsed)
		}
		if summary.Challenge == nil || *summary.Challenge != (challenge{Vendor: vendorCloudflare, Kind: kindManaged}) {
			t.Errorf("summary = %s, want the managed challenge", raw)
		}
		if summary.ChallengeCleared || summary.ChallengeWaitedMs == nil || strings.Contains(raw, "challengeCleared") {
			t.Errorf("summary = %s, want challengeWaitedMs and no challengeCleared", raw)
		}
	})

	t.Run("interactive is not waited on", func(t *testing.T) {
		sessionID := openSessionAt(t, mgr, "about:blank")
		routeRecaptcha(t, mgr, sessionID)
		summary, raw, elapsed := run(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + "/widget"})
		if summary.Challenge == nil || summary.Challenge.Kind != kindInteractive {
			t.Errorf("summary = %s, want an interactive challenge", raw)
		}
		if strings.Contains(raw, "challengeWaitedMs") || strings.Contains(raw, "challengeCleared") {
			t.Errorf("summary = %s, want no challenge wait fields", raw)
		}
		if elapsed >= 1500*time.Millisecond {
			t.Errorf("navigate took %v, want it to return at once", elapsed)
		}
	})
}
