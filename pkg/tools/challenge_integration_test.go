//go:build integration

package tools

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
