//go:build integration

package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// headerRecorder is an HTTP fixture that records the headers of each request
// it serves, by path, and echoes the User-Agent and X-Test headers in the page.
// A path ending ".js" is a dedicated worker script that posts its
// navigator.userAgentData.platform to the page.
type headerRecorder struct {
	mu      sync.Mutex
	headers map[string]http.Header
}

func (h *headerRecorder) get(path string) http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.headers[path]
}

func startHeaderEchoServer(t *testing.T) (*httptest.Server, *headerRecorder) {
	t.Helper()
	rec := &headerRecorder{headers: map[string]http.Header{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.headers[r.URL.Path] = r.Header.Clone()
		rec.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, ".js") {
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, "postMessage(navigator.userAgentData ? {platform: navigator.userAgentData.platform, brands: navigator.userAgentData.brands.map(b => b.brand)} : null)")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<html><body><p id=ua>%s</p><p id=x>%s</p></body></html>", r.UserAgent(), r.Header.Get("X-Test"))
	}))
	t.Cleanup(ts.Close)
	return ts, rec
}

// waitForHeaders returns the headers rec recorded for path, waiting up to five
// seconds for the request, or nil.
func waitForHeaders(rec *headerRecorder, path string) http.Header {
	deadline := time.Now().Add(5 * time.Second)
	for {
		if h := rec.get(path); h != nil || time.Now().After(deadline) {
			return h
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// evaluateJSON runs expression, which must return a JSON.stringify string,
// through evaluate in session id and decodes it into v.
func evaluateJSON(t *testing.T, evaluate server.ToolHandlerFunc, id, expression string, v any) {
	t.Helper()
	result := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": expression})
	if result.IsError {
		t.Fatalf("evaluate %s failed: %s", expression, extractTextContent(result.Content))
	}
	var encoded string
	if err := json.Unmarshal([]byte(extractTextContent(result.Content)), &encoded); err != nil {
		t.Fatalf("evaluate result %q is not a JSON string: %v", extractTextContent(result.Content), err)
	}
	if err := json.Unmarshal([]byte(encoded), v); err != nil {
		t.Fatalf("evaluate result %q does not decode: %v", encoded, err)
	}
}

// pageHints is what a page reports of its user agent and Client Hints.
type pageHints struct {
	UA       string   `json:"ua"`
	Platform string   `json:"platform"`
	Brands   []string `json:"brands"`
}

// pageHintsJS reports navigator.userAgent and navigator.userAgentData's
// platform and brand names.
const pageHintsJS = `JSON.stringify({ua: navigator.userAgent, platform: navigator.userAgentData ? navigator.userAgentData.platform : "", brands: navigator.userAgentData ? navigator.userAgentData.brands.map(b => b.brand) : []})`

// checkNoHeadlessBrand reports an error when brands, the brand names a
// context reports, lack Chromium or include HeadlessChrome, the headless
// shell's brand (#268).
func checkNoHeadlessBrand(t *testing.T, where string, brands []string) {
	t.Helper()
	if !slices.Contains(brands, "Chromium") || slices.Contains(brands, "HeadlessChrome") {
		t.Errorf("%s navigator.userAgentData.brands = %q, want Chromium and no HeadlessChrome", where, brands)
	}
}

// uaPlatformTokens maps a Client Hints platform to the token a user agent
// naming that platform carries.
var uaPlatformTokens = map[string]string{"Windows": "Windows NT", "macOS": "Macintosh", "Linux": "Linux"}

// chromeMajor returns the major version in a Chrome user agent's Chrome/<v>,
// or "".
func chromeMajor(ua string) string {
	_, rest, ok := strings.Cut(ua, "Chrome/")
	if !ok {
		return ""
	}
	major, _, _ := strings.Cut(rest, ".")
	return major
}

// startPoolWithOptions starts a pool with opts and a manager on it, both
// closed when the test ends, skipping the test when Playwright is not
// installed.
func startPoolWithOptions(t *testing.T, opts browser.PoolOptions) (browser.BrowserPool, session.BrowserSessionManager) {
	t.Helper()
	opts.DefaultHeadless = true
	pool := browser.NewBrowserPoolWithOptions(opts)
	if err := pool.Start(context.Background()); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Failed to start pool: %v", err)
	}
	mgr := session.NewManager(pool)
	t.Cleanup(func() {
		mgr.CloseAll(context.Background())
		pool.Stop(context.Background())
	})
	return pool, mgr
}

// createSessionWith calls session_create with args and returns the session ID,
// skipping the test when Playwright is not installed.
func createSessionWith(t *testing.T, create server.ToolHandlerFunc, args map[string]any) string {
	t.Helper()
	result := callTool(t, create, "session_create", args)
	if result.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
		t.Fatalf("session_create failed: %s", extractTextContent(result.Content))
	}
	return strings.TrimPrefix(extractTextContent(result.Content), "Created session: ")
}

func TestSessionCreateOptionsIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	create := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	evaluate := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	ts, rec := startHeaderEchoServer(t)

	t.Run("user agent and extra headers reach the server", func(t *testing.T) {
		const ua = "ResearchBot admin@example.com"
		id := createSessionWith(t, create, map[string]any{
			"userAgent":    ua,
			"extraHeaders": map[string]any{"X-Test": "1"},
		})
		defer mgr.CloseSession(context.Background(), id)

		result := callTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/echo"})
		if result.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(result.Content))
		}
		h := rec.get("/echo")
		if h == nil {
			t.Fatal("fixture saw no request for /echo")
		}
		if got := h.Get("User-Agent"); got != ua {
			t.Errorf("User-Agent = %q, want %q", got, ua)
		}
		if got := h.Get("X-Test"); got != "1" {
			t.Errorf("X-Test = %q, want 1", got)
		}

		// Client Hints keep the browser's own brands and version, and name
		// the platform Playwright reads from the user agent: Windows for one
		// naming none.
		sess, ok := mgr.GetSession(context.Background(), id)
		if !ok {
			t.Fatal("session not found")
		}
		major, _, _ := strings.Cut(sess.Context.Browser().Version(), ".")
		if got, want := h.Get("Sec-CH-UA"), `"Chromium";v="`+major+`"`; !strings.Contains(got, want) {
			t.Errorf("Sec-CH-UA = %q, want it to contain %s", got, want)
		}
		if got := h.Get("Sec-CH-UA-Platform"); got != `"Windows"` {
			t.Errorf("Sec-CH-UA-Platform = %q, want \"Windows\", Playwright's platform for a user agent naming none", got)
		}
	})

	t.Run("client hints match the default user agent", func(t *testing.T) {
		id := createSessionWith(t, create, map[string]any{})
		defer mgr.CloseSession(context.Background(), id)
		if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/hints"}); r.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
		}
		var page pageHints
		evaluateJSON(t, evaluate, id, pageHintsJS, &page)
		token, ok := uaPlatformTokens[page.Platform]
		if !ok || !strings.Contains(page.UA, token) {
			t.Errorf("navigator.userAgentData.platform = %q, navigator.userAgent = %q; want the same platform", page.Platform, page.UA)
		}
		if strings.Contains(page.UA, "HeadlessChrome") {
			t.Errorf("navigator.userAgent = %q, want no HeadlessChrome", page.UA)
		}
		checkNoHeadlessBrand(t, "page's", page.Brands)
		h := rec.get("/hints")
		if h == nil {
			t.Fatal("fixture saw no request for /hints")
		}
		if got := h.Get("Sec-CH-UA"); strings.Contains(got, "HeadlessChrome") {
			t.Errorf("Sec-CH-UA = %q, want no HeadlessChrome", got)
		}
		if got, want := h.Get("Sec-CH-UA-Platform"), `"`+page.Platform+`"`; got != want {
			t.Errorf("Sec-CH-UA-Platform = %q, want %q", got, want)
		}
		major := chromeMajor(page.UA)
		if got := h.Get("Sec-CH-UA"); major == "" || !strings.Contains(got, `"Chromium";v="`+major+`"`) {
			t.Errorf("Sec-CH-UA = %q, want the Chromium brand at the user agent's major version %q", got, major)
		}
	})

	t.Run("client hints in popups and workers", func(t *testing.T) {
		id := createSessionWith(t, create, map[string]any{})
		defer mgr.CloseSession(context.Background(), id)
		if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/opener"}); r.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
		}
		var page pageHints
		evaluateJSON(t, evaluate, id, pageHintsJS, &page)
		want := `"` + page.Platform + `"`

		if r := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": `(window.open("/popup-hints"), "opened")`}); r.IsError {
			t.Fatalf("window.open failed: %s", extractTextContent(r.Content))
		}
		h := waitForHeaders(rec, "/popup-hints")
		if h == nil {
			t.Fatal("fixture saw no request for the popup")
		}
		if got := h.Get("Sec-CH-UA-Platform"); got != want {
			t.Errorf("popup's first request Sec-CH-UA-Platform = %q, want %q", got, want)
		}
		if got := h.Get("Sec-CH-UA"); !strings.Contains(got, `"Chromium"`) || strings.Contains(got, "HeadlessChrome") {
			t.Errorf("popup's first request Sec-CH-UA = %q, want Chromium and no HeadlessChrome", got)
		}

		var worker struct {
			Platform string   `json:"platform"`
			Brands   []string `json:"brands"`
		}
		evaluateJSON(t, evaluate, id, `new Promise(resolve => { const w = new Worker("/worker.js"); w.onmessage = e => resolve(JSON.stringify(e.data)); })`, &worker)
		if worker.Platform != page.Platform {
			t.Errorf("worker's navigator.userAgentData.platform = %q, want the page's %q", worker.Platform, page.Platform)
		}
		checkNoHeadlessBrand(t, "worker's", worker.Brands)
	})

	t.Run("locale", func(t *testing.T) {
		id := createSessionWith(t, create, map[string]any{"locale": "de-DE"})
		defer mgr.CloseSession(context.Background(), id)

		result := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": "navigator.language"})
		if result.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(result.Content))
		}
		if got := extractTextContent(result.Content); got != `"de-DE"` {
			t.Errorf("navigator.language = %s, want \"de-DE\"", got)
		}
	})

	t.Run("timezone", func(t *testing.T) {
		id := createSessionWith(t, create, map[string]any{"timezoneId": "America/New_York"})
		defer mgr.CloseSession(context.Background(), id)

		result := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": "Intl.DateTimeFormat().resolvedOptions().timeZone"})
		if result.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(result.Content))
		}
		if got := extractTextContent(result.Content); got != `"America/New_York"` {
			t.Errorf("time zone = %s, want \"America/New_York\"", got)
		}
	})

	t.Run("invalid timezone", func(t *testing.T) {
		result := callTool(t, create, "session_create", map[string]any{"timezoneId": "Not/AZone"})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "timezoneId") {
			t.Fatalf("result = %q (error %v), want a [-32602] error naming timezoneId", text, result.IsError)
		}
		if n := openContexts(pool); n != 0 {
			t.Errorf("%d sessions left open after a failed create", n)
		}
	})

	t.Run("server defaults for locale and time zone", func(t *testing.T) {
		_, dmgr := startPoolWithOptions(t, browser.PoolOptions{Locale: "de-DE", TimezoneID: "Europe/Berlin"})
		dcreate := SessionCreateHandler(dmgr, DefaultTimeoutConfig(), nil, true, nil)
		dnavigate := NavigateHandler(dmgr, DefaultTimeoutConfig(), nil, nil)
		devaluate := EvaluateHandler(dmgr, DefaultTimeoutConfig(), DefaultResponseConfig())
		const identityJS = `JSON.stringify({zone: Intl.DateTimeFormat().resolvedOptions().timeZone, language: navigator.language})`
		type identity struct {
			Zone     string `json:"zone"`
			Language string `json:"language"`
		}

		id := createSessionWith(t, dcreate, map[string]any{})
		if r := callTool(t, dnavigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/server-defaults"}); r.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
		}
		var got identity
		evaluateJSON(t, devaluate, id, identityJS, &got)
		if got.Zone != "Europe/Berlin" || got.Language != "de-DE" {
			t.Errorf("time zone, navigator.language = %q, %q; want Europe/Berlin, de-DE", got.Zone, got.Language)
		}
		if h := rec.get("/server-defaults"); h == nil || !strings.HasPrefix(h.Get("Accept-Language"), "de-DE") {
			t.Errorf("Accept-Language = %q, want it to start de-DE", h.Get("Accept-Language"))
		}

		// A session's own values win.
		own := createSessionWith(t, dcreate, map[string]any{"timezoneId": "America/New_York", "locale": "fr-FR"})
		evaluateJSON(t, devaluate, own, identityJS, &got)
		if got.Zone != "America/New_York" || got.Language != "fr-FR" {
			t.Errorf("time zone, navigator.language = %q, %q; want the session's America/New_York, fr-FR", got.Zone, got.Language)
		}
	})

	t.Run("temporary sessions use the server defaults", func(t *testing.T) {
		_, dmgr := startPoolWithOptions(t, browser.PoolOptions{TimezoneID: "Europe/Berlin"})
		read := NavigateAndExtractTextHandler(dmgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
		page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><p id=tz>pending</p><script>document.getElementById("tz").textContent = "Zone: " + Intl.DateTimeFormat().resolvedOptions().timeZone</script></body></html>`)
		}))
		defer page.Close()
		r := callTool(t, read, "navigate_and_extract_text", map[string]any{"url": page.URL + "/zone"})
		if text := extractTextContent(r.Content); r.IsError || !strings.Contains(text, "Zone: Europe/Berlin") {
			t.Errorf("navigate_and_extract_text = %q (error %v), want it to print Zone: Europe/Berlin", text, r.IsError)
		}
	})

	t.Run("server default zone the browser rejects", func(t *testing.T) {
		dpool, dmgr := startPoolWithOptions(t, browser.PoolOptions{TimezoneID: "Mars/Olympus"})
		dcreate := SessionCreateHandler(dmgr, DefaultTimeoutConfig(), nil, true, nil)
		result := callTool(t, dcreate, "session_create", map[string]any{})
		text := extractTextContent(result.Content)
		if !result.IsError {
			t.Fatalf("session_create = %q, want an error", text)
		}
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
		if !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "timezoneId") || !strings.Contains(text, "Mars/Olympus") {
			t.Errorf("session_create = %q, want a [-32602] error on timezoneId naming Mars/Olympus", text)
		}
		if n := openContexts(dpool); n != 0 {
			t.Errorf("%d sessions left open after a failed create", n)
		}
	})

	t.Run("resource blocking with the URL policy", func(t *testing.T) {
		// Both rules hold together: the route blocks images on an allowed
		// host, and the egress proxy gives the host the policy refuses no
		// request at all.
		private := newPrivateFixture(t)
		policy := policyByPort(private.port(t))
		pmgr := session.NewManagerWithOptions(pool, session.ManagerOptions{Egress: egressFor(t, policy)})
		defer pmgr.CloseAll(context.Background())
		pcreate := SessionCreateHandler(pmgr, DefaultTimeoutConfig(), nil, true, nil)
		pnavigate := NavigateHandler(pmgr, DefaultTimeoutConfig(), DefaultResponseConfig(), policy)

		public := newHitServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/pic.png" {
				w.Header().Set("Content-Type", "image/png")
				w.Write([]byte{0x89, 'P', 'N', 'G'})
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<html><body><img src="/pic.png"><p>Public page</p><script>fetch(%q).catch(() => {})</script></body></html>`, private.URL+"/data")
		})

		id := createSessionWith(t, pcreate, map[string]any{"blockResources": []any{"image"}})
		if r := callTool(t, pnavigate, "navigate", map[string]any{"sessionId": id, "url": public.URL + "/page"}); r.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
		}
		wantError(t, callTool(t, pnavigate, "navigate", map[string]any{"sessionId": id, "url": private.URL + "/"}), "[-32602]", privateNetworkReason)
		// Give the page's fetch time to be refused.
		time.Sleep(500 * time.Millisecond)
		if n := public.count("/pic.png"); n != 0 {
			t.Errorf("the image was requested %d times, want 0: resource blocking is off", n)
		}
		if n := private.count(""); n != 0 {
			t.Errorf("the private fixture received %d requests, want 0", n)
		}
	})

	// Firefox and WebKit put a Host header from extraHeaders on the wire, so
	// session_create refuses it; other headers still reach the server.
	for _, engine := range []string{"firefox", "webkit"} {
		t.Run("refused header/"+engine, func(t *testing.T) {
			before := openContexts(pool)
			result := callTool(t, create, "session_create", map[string]any{
				"browserType":  engine,
				"extraHeaders": map[string]any{"Host": "internal.example"},
			})
			text := extractTextContent(result.Content)
			want := `[-32602] Invalid parameters (parameter: extraHeaders) (reason: extraHeaders may not set "Host": the server refuses headers that route or frame a request)`
			if !result.IsError || !strings.HasPrefix(text, want) {
				t.Fatalf("result = %q (error %v), want %q", text, result.IsError, want)
			}
			if after := openContexts(pool); after != before {
				t.Errorf("open contexts = %d after the refused create, want %d", after, before)
			}

			id := createSessionWith(t, create, map[string]any{
				"browserType":  engine,
				"extraHeaders": map[string]any{"X-Test": engine},
			})
			defer mgr.CloseSession(context.Background(), id)
			path := "/refused-header-" + engine
			if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + path}); r.IsError {
				t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
			}
			h := rec.get(path)
			if h == nil {
				t.Fatalf("fixture saw no request for %s", path)
			}
			if got := h.Get("X-Test"); got != engine {
				t.Errorf("X-Test = %q, want %q", got, engine)
			}
		})
	}

	// Every engine reports a screen larger than the default viewport, and a
	// viewport screenshot keeps the viewport's size.
	screenshot := ScreenshotHandler(mgr, DefaultTimeoutConfig())
	for _, engine := range []string{"chromium", "firefox"} {
		t.Run("screen is larger than the viewport/"+engine, func(t *testing.T) {
			id := createSessionWith(t, create, map[string]any{"browserType": engine})
			defer mgr.CloseSession(context.Background(), id)
			if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/screen-" + engine}); r.IsError {
				t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
			}
			var got struct {
				Width, Height, InnerWidth, InnerHeight int
				Ratio                                  float64
			}
			evaluateJSON(t, evaluate, id, `JSON.stringify({Width: screen.width, Height: screen.height, InnerWidth: innerWidth, InnerHeight: innerHeight, Ratio: devicePixelRatio})`, &got)
			if got.Width != 1536 || got.Height != 864 || got.InnerWidth != 1280 || got.InnerHeight != 720 || got.Ratio != 1 {
				t.Errorf("screen %dx%d, inner %dx%d, devicePixelRatio %v; want screen 1536x864, inner 1280x720, ratio 1",
					got.Width, got.Height, got.InnerWidth, got.InnerHeight, got.Ratio)
			}

			r := callTool(t, screenshot, "screenshot", map[string]any{"sessionId": id})
			if r.IsError {
				t.Fatalf("screenshot failed: %s", extractTextContent(r.Content))
			}
			var img *mcp.ImageContent
			for _, c := range r.Content {
				if ic, ok := mcp.AsImageContent(c); ok {
					img = ic
				}
			}
			if img == nil {
				t.Fatalf("screenshot holds no image: %+v", r.Content)
			}
			raw, err := base64.StdEncoding.DecodeString(img.Data)
			if err != nil {
				t.Fatalf("image data is not base64: %v", err)
			}
			cfg, err := png.DecodeConfig(bytes.NewReader(raw))
			if err != nil {
				t.Fatalf("image is not a PNG: %v", err)
			}
			if cfg.Width != 1280 || cfg.Height != 720 {
				t.Errorf("viewport screenshot is %dx%d, want the 1280x720 viewport", cfg.Width, cfg.Height)
			}
		})
	}

	t.Run("viewport bounds", func(t *testing.T) {
		for _, size := range [][2]int{{390, 844}, {4096, 4096}} {
			id := createSessionWith(t, create, map[string]any{
				"viewport": map[string]any{"width": float64(size[0]), "height": float64(size[1])},
			})
			result := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": "`${window.innerWidth}x${window.innerHeight}`"})
			_ = mgr.CloseSession(context.Background(), id)
			if result.IsError {
				t.Fatalf("evaluate failed: %s", extractTextContent(result.Content))
			}
			want := fmt.Sprintf(`"%dx%d"`, size[0], size[1])
			if got := extractTextContent(result.Content); got != want {
				t.Errorf("inner size = %s, want %s", got, want)
			}
		}

		result := callTool(t, create, "session_create", map[string]any{
			"viewport": map[string]any{"width": float64(100000), "height": float64(100000)},
		})
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "viewport") {
			t.Fatalf("result = %q (error %v), want a [-32602] error naming viewport", text, result.IsError)
		}
		if n := openContexts(pool); n != 0 {
			t.Errorf("%d sessions open after a rejected viewport, want 0", n)
		}
	})
}

func TestProfilesIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	profiles := &ProfileConfig{Dir: filepath.Join(t.TempDir(), "profiles")}
	create := SessionCreateHandler(mgr, DefaultTimeoutConfig(), profiles, true, nil)
	save := SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), profiles)
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), nil, nil)
	evaluate := EvaluateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

	// The fixture's /login sets a sign-in cookie and a localStorage entry; every
	// request's Cookie header is recorded by path.
	var mu sync.Mutex
	cookies := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "signed-in", Path: "/", Expires: time.Now().Add(time.Hour)})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><script>localStorage.setItem("token", "kept")</script>Signed in</body></html>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cookies[r.URL.Path] = r.Header.Get("Cookie")
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>Account</body></html>")
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// A profile not saved yet starts a clean session.
	first := createSessionWith(t, create, map[string]any{"profile": "research"})
	defer mgr.CloseSession(context.Background(), first)
	if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": first, "url": ts.URL + "/login"}); r.IsError {
		t.Fatalf("navigate /login failed: %s", extractTextContent(r.Content))
	}
	// Some sites keep their sign-in token in IndexedDB.
	const idbWrite = `new Promise((resolve, reject) => {
		const open = indexedDB.open("auth", 1);
		open.onupgradeneeded = () => open.result.createObjectStore("tokens");
		open.onsuccess = () => {
			const tx = open.result.transaction("tokens", "readwrite");
			tx.objectStore("tokens").put("idb-kept", "token");
			tx.oncomplete = () => resolve("written");
			tx.onerror = () => reject(tx.error);
		};
		open.onerror = () => reject(open.error);
	})`
	if r := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": first, "expression": idbWrite}); r.IsError || extractTextContent(r.Content) != `"written"` {
		t.Fatalf("writing IndexedDB failed: %s", extractTextContent(r.Content))
	}
	r := callTool(t, save, "session_save_profile", map[string]any{"sessionId": first, "profile": "research"})
	if r.IsError {
		t.Fatalf("session_save_profile failed: %s", extractTextContent(r.Content))
	}
	if got := extractTextContent(r.Content); got != "Saved profile: research" {
		t.Errorf("session_save_profile = %q", got)
	}
	path := filepath.Join(profiles.Dir, "research.json")

	t.Run("file mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("file modes are not Unix modes on Windows")
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("profile file: %v", err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("profile file mode = %o, want 600", mode)
		}
	})

	t.Run("no temporary files left", func(t *testing.T) {
		entries, err := os.ReadDir(profiles.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "research.json" {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Errorf("profile directory holds %v, want only research.json", names)
		}
	})

	t.Run("new session sends the saved cookie on its first request", func(t *testing.T) {
		second := createSessionWith(t, create, map[string]any{"profile": "research"})
		defer mgr.CloseSession(context.Background(), second)
		if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": second, "url": ts.URL + "/account"}); r.IsError {
			t.Fatalf("navigate /account failed: %s", extractTextContent(r.Content))
		}
		mu.Lock()
		got := cookies["/account"]
		mu.Unlock()
		if !strings.Contains(got, "sid=signed-in") {
			t.Errorf("Cookie on first request = %q, want sid=signed-in", got)
		}
		r := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": second, "expression": `localStorage.getItem("token")`})
		if got := extractTextContent(r.Content); r.IsError || got != `"kept"` {
			t.Errorf("localStorage token = %s (error %v), want \"kept\"", got, r.IsError)
		}
		const idbRead = `new Promise((resolve, reject) => {
			const open = indexedDB.open("auth", 1);
			open.onupgradeneeded = () => open.result.createObjectStore("tokens");
			open.onsuccess = () => {
				const req = open.result.transaction("tokens").objectStore("tokens").get("token");
				req.onsuccess = () => resolve(req.result ?? null);
				req.onerror = () => reject(req.error);
			};
			open.onerror = () => reject(open.error);
		})`
		r = callTool(t, evaluate, "evaluate", map[string]any{"sessionId": second, "expression": idbRead})
		if got := extractTextContent(r.Content); r.IsError || got != `"idb-kept"` {
			t.Errorf("IndexedDB token = %s (error %v), want \"idb-kept\"", got, r.IsError)
		}
	})

	t.Run("a session without the profile is signed out", func(t *testing.T) {
		plain := createSessionWith(t, create, map[string]any{})
		defer mgr.CloseSession(context.Background(), plain)
		if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": plain, "url": ts.URL + "/plain"}); r.IsError {
			t.Fatalf("navigate /plain failed: %s", extractTextContent(r.Content))
		}
		mu.Lock()
		got := cookies["/plain"]
		mu.Unlock()
		if got != "" {
			t.Errorf("Cookie = %q, want none", got)
		}
	})

	t.Run("saving again replaces the profile", func(t *testing.T) {
		r := callTool(t, save, "session_save_profile", map[string]any{"sessionId": first, "profile": "research"})
		if r.IsError {
			t.Fatalf("second save failed: %s", extractTextContent(r.Content))
		}
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), "signed-in") {
			t.Errorf("profile after second save = %q (%v), want the cookie", data, err)
		}
	})

	t.Run("oversize state is refused", func(t *testing.T) {
		limited := &ProfileConfig{Dir: filepath.Join(t.TempDir(), "profiles"), MaxBytes: 5 << 20, MaxCount: 20}
		big := createSessionWith(t, create, map[string]any{})
		defer mgr.CloseSession(context.Background(), big)
		// 6 MiB of localStorage: 3 MiB in each of two origins, since an
		// engine caps one origin's localStorage near 5 million characters.
		const fill = `(() => { localStorage.setItem("k", "x".repeat(3 << 20)); return "filled"; })()`
		for _, origin := range []string{ts.URL, strings.Replace(ts.URL, "127.0.0.1", "localhost", 1)} {
			if r := callTool(t, navigate, "navigate", map[string]any{"sessionId": big, "url": origin + "/big"}); r.IsError {
				t.Fatalf("navigate %s/big failed: %s", origin, extractTextContent(r.Content))
			}
			if r := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": big, "expression": fill}); r.IsError || extractTextContent(r.Content) != `"filled"` {
				t.Fatalf("filling localStorage on %s failed: %s", origin, extractTextContent(r.Content))
			}
		}
		r := callTool(t, SessionSaveProfileHandler(mgr, DefaultTimeoutConfig(), limited), "session_save_profile", map[string]any{"sessionId": big, "profile": "big"})
		text := extractTextContent(r.Content)
		if !r.IsError || !strings.HasPrefix(text, "[-32603] Profile limit reached: this session's sign-in state is ") || !strings.Contains(text, "over session.maxProfileBytes (5242880).") {
			t.Errorf("session_save_profile = %q, want the size limit error", text)
		}
		entries, err := os.ReadDir(limited.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Errorf("profile directory holds %v after the refused save, want nothing", names)
		}
	})

	t.Run("malformed profile", func(t *testing.T) {
		broken := filepath.Join(profiles.Dir, "broken.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(broken, data[:len(data)/2], 0o600); err != nil {
			t.Fatal(err)
		}
		before := openContexts(pool)
		r := callTool(t, create, "session_create", map[string]any{"profile": "broken"})
		want := "[-32603] Failed to load profile broken: the saved profile could not be read; save it again or delete it with session_delete_profile"
		if text := extractTextContent(r.Content); !r.IsError || text != want {
			t.Errorf("session_create from a truncated profile = %q, want %q", text, want)
		}
		if after := openContexts(pool); after != before {
			t.Errorf("open contexts = %d after the failed create, want %d", after, before)
		}
		next := createSessionWith(t, create, map[string]any{})
		defer mgr.CloseSession(context.Background(), next)
	})
}

func TestBlockResourcesIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	create := SessionCreateHandler(mgr, DefaultTimeoutConfig(), nil, true, nil)
	navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
	extract := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	networkLogs := GetNetworkLogsHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())

	// A closed port gives an ordinary failed request alongside the blocked image.
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL + "/unreachable"
	closed.Close()

	var mu sync.Mutex
	served := map[string]bool{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		served[r.URL.Path] = true
		mu.Unlock()
		switch r.URL.Path {
		case "/pic.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte{0x89, 'P', 'N', 'G'})
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<html><body><img src="/pic.png"><p>Readable quarterly results</p><script>fetch(%q).catch(() => {})</script></body></html>`, closedURL)
		}
	}))
	defer ts.Close()

	id := createSessionWith(t, create, map[string]any{"blockResources": []any{"image"}})
	defer mgr.CloseSession(context.Background(), id)

	navResult := callTool(t, navigate, "navigate", map[string]any{"sessionId": id, "url": ts.URL + "/page"})
	if navResult.IsError {
		t.Fatalf("navigate failed: %s", extractTextContent(navResult.Content))
	}

	t.Run("image aborted, text extracts", func(t *testing.T) {
		mu.Lock()
		gotImage := served["/pic.png"]
		mu.Unlock()
		if gotImage {
			t.Error("the fixture served /pic.png; the image request was not aborted")
		}
		r := callTool(t, extract, "extract_text", map[string]any{"sessionId": id})
		if r.IsError || !strings.Contains(extractTextContent(r.Content), "Readable quarterly results") {
			t.Errorf("extract_text = %q (error %v), want the page text", extractTextContent(r.Content), r.IsError)
		}
	})

	t.Run("summary omits blocked", func(t *testing.T) {
		summary := summaryOf(t, navResult)
		for _, f := range summary.FailedRequests {
			if strings.Contains(f, "/pic.png") {
				t.Errorf("failedRequests lists the blocked image: %v", summary.FailedRequests)
			}
		}
	})

	t.Run("network log", func(t *testing.T) {
		// Failures are logged asynchronously; wait for both entries.
		var imageEntry, fetchEntry map[string]any
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && (imageEntry == nil || fetchEntry == nil) {
			r := callTool(t, networkLogs, "get_network_logs", map[string]any{"sessionId": id})
			if r.IsError {
				t.Fatalf("get_network_logs failed: %s", extractTextContent(r.Content))
			}
			var entries []map[string]any
			if err := json.Unmarshal([]byte(r.Content[0].(mcp.TextContent).Text), &entries); err != nil {
				t.Fatalf("network log is not a JSON array: %v", err)
			}
			for _, e := range entries {
				url, _ := e["url"].(string)
				switch {
				case strings.HasSuffix(url, "/pic.png"):
					imageEntry = e
				case url == closedURL:
					fetchEntry = e
				}
			}
			if imageEntry == nil || fetchEntry == nil {
				time.Sleep(100 * time.Millisecond)
			}
		}
		if imageEntry == nil {
			t.Fatal("network log has no entry for the blocked image")
		}
		if imageEntry["blocked"] != true {
			t.Errorf("image entry = %v, want blocked: true", imageEntry)
		}
		if fetchEntry == nil {
			t.Fatal("network log has no entry for the failed fetch")
		}
		if _, ok := fetchEntry["blocked"]; ok {
			t.Errorf("ordinary failed request has a blocked field: %v", fetchEntry)
		}
	})
}
