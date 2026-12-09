//go:build integration

package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// Integration tests require Playwright runtime to be installed.
// Run with: go test -tags=integration ./pkg/browser/...

// skipIfPlaywrightNotInstalled checks if Playwright is available and skips the test with
// helpful instructions if not.
func skipIfPlaywrightNotInstalled(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	errStr := err.Error()
	if strings.Contains(errStr, "please install the driver") ||
		strings.Contains(errStr, "executable file not found") ||
		strings.Contains(errStr, "Playwright") {
		t.Skipf("Playwright not installed. Run 'task playwright:install' to install browsers.\nOriginal error: %v", err)
	}
}

func TestStartStopIntegration(t *testing.T) {
	t.Run("Start returns error if already running", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		// First start should succeed
		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("First Start failed: %v", err)
		}

		// Second start should fail with ErrPoolAlreadyRunning
		err := pool.Start(ctx)
		if err != ErrPoolAlreadyRunning {
			t.Errorf("Second Start error = %v, want %v", err, ErrPoolAlreadyRunning)
		}

		// Cleanup
		_ = pool.Stop(ctx)
	})

	t.Run("Start then Stop works correctly", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}

		if err := pool.Stop(ctx); err != nil {
			t.Errorf("Stop failed: %v", err)
		}
	})

	t.Run("concurrent Start calls only one succeeds", func(t *testing.T) {
		// Pre-check: verify Playwright is installed
		preCheckPool := NewBrowserPool()
		ctx := context.Background()
		if err := preCheckPool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Pre-check Start failed: %v", err)
		}
		_ = preCheckPool.Stop(ctx)

		// Actual test
		pool := NewBrowserPool()
		var wg sync.WaitGroup
		var successCount int
		var mu sync.Mutex

		// Try to start the pool from multiple goroutines
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := pool.Start(ctx); err == nil {
					mu.Lock()
					successCount++
					mu.Unlock()
				}
			}()
		}

		wg.Wait()

		if successCount != 1 {
			t.Errorf("Expected exactly 1 successful Start, got %d", successCount)
		}

		// Cleanup
		_ = pool.Stop(ctx)
	})

	t.Run("NewContext returns error after Stop", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}

		if err := pool.Stop(ctx); err != nil {
			t.Fatalf("Stop failed: %v", err)
		}

		_, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
		if err != ErrPoolNotRunning {
			t.Errorf("NewContext after Stop error = %v, want %v", err, ErrPoolNotRunning)
		}
	})

	t.Run("CloseContext returns error after Stop", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}

		// Create a context before stopping
		browserCtx, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
		if err != nil {
			t.Fatalf("NewContext failed: %v", err)
		}

		if err := pool.Stop(ctx); err != nil {
			t.Fatalf("Stop failed: %v", err)
		}

		// Attempting to close the context after Stop should return an error
		err = pool.CloseContext(ctx, browserCtx)
		if err != ErrPoolNotRunning {
			t.Errorf("CloseContext after Stop error = %v, want %v", err, ErrPoolNotRunning)
		}
	})
}

func TestNewContextIntegration(t *testing.T) {
	t.Run("returns error for invalid browser type", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		_, err := pool.NewContext(ctx, BrowserType("safari"), ContextOptions{Headless: true})
		if err == nil {
			t.Error("NewContext should return error for invalid browser type")
		}
	})

	t.Run("creates chromium context with lazy launch", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		// Check that chromium is not running initially
		stats := pool.Stats()
		if stats.Browsers[BrowserChromium].Running {
			t.Error("Chromium should not be running before NewContext")
		}

		// Create a context
		browserCtx, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("NewContext failed: %v", err)
		}

		// Verify stats updated
		stats = pool.Stats()
		if !stats.Browsers[BrowserChromium].Running {
			t.Error("Chromium should be running after NewContext")
		}
		if stats.Browsers[BrowserChromium].TotalCreated != 1 {
			t.Errorf("TotalCreated = %d, want 1", stats.Browsers[BrowserChromium].TotalCreated)
		}
		if stats.Browsers[BrowserChromium].ActiveContexts != 1 {
			t.Errorf("ActiveContexts = %d, want 1", stats.Browsers[BrowserChromium].ActiveContexts)
		}

		// Close the context
		if err := pool.CloseContext(ctx, browserCtx); err != nil {
			t.Fatalf("CloseContext failed: %v", err)
		}

		// Verify stats updated
		stats = pool.Stats()
		if stats.Browsers[BrowserChromium].TotalClosed != 1 {
			t.Errorf("TotalClosed = %d, want 1", stats.Browsers[BrowserChromium].TotalClosed)
		}
		if stats.Browsers[BrowserChromium].ActiveContexts != 0 {
			t.Errorf("ActiveContexts = %d, want 0", stats.Browsers[BrowserChromium].ActiveContexts)
		}
	})

	t.Run("reuses browser on subsequent context creation", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		// Create first context
		ctx1, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("First NewContext failed: %v", err)
		}

		// Create second context
		ctx2, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("Second NewContext failed: %v", err)
		}

		// Verify stats
		stats := pool.Stats()
		if stats.Browsers[BrowserChromium].TotalCreated != 2 {
			t.Errorf("TotalCreated = %d, want 2", stats.Browsers[BrowserChromium].TotalCreated)
		}
		if stats.Browsers[BrowserChromium].ActiveContexts != 2 {
			t.Errorf("ActiveContexts = %d, want 2", stats.Browsers[BrowserChromium].ActiveContexts)
		}

		// Cleanup
		_ = pool.CloseContext(ctx, ctx1)
		_ = pool.CloseContext(ctx, ctx2)
	})

	t.Run("creates contexts with custom options", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		// Create context with custom options
		opts := ContextOptions{
			Headless:   true,
			Viewport:   &Viewport{Width: 800, Height: 600},
			UserAgent:  "Test Agent/1.0",
			Locale:     "en-US",
			TimezoneID: "America/New_York",
		}
		browserCtx, err := pool.NewContext(ctx, BrowserChromium, opts)
		if err != nil {
			t.Fatalf("NewContext with options failed: %v", err)
		}
		defer pool.CloseContext(ctx, browserCtx)

		// Verify context was created (basic sanity check)
		if browserCtx == nil {
			t.Error("BrowserContext should not be nil")
		}
	})
}

func TestMultiBrowserIntegration(t *testing.T) {
	t.Run("can create contexts for different browser types", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		// Create Chromium context
		chromiumCtx, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("Chromium NewContext failed: %v", err)
		}

		// Verify only Chromium is running
		stats := pool.Stats()
		if !stats.Browsers[BrowserChromium].Running {
			t.Error("Chromium should be running")
		}
		if stats.Browsers[BrowserFirefox].Running {
			t.Error("Firefox should not be running yet")
		}
		if stats.Browsers[BrowserWebKit].Running {
			t.Error("WebKit should not be running yet")
		}

		// Create Firefox context
		firefoxCtx, err := pool.NewContext(ctx, BrowserFirefox, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("Firefox NewContext failed: %v", err)
		}

		// Verify Chromium and Firefox are running
		stats = pool.Stats()
		if !stats.Browsers[BrowserChromium].Running {
			t.Error("Chromium should still be running")
		}
		if !stats.Browsers[BrowserFirefox].Running {
			t.Error("Firefox should now be running")
		}
		if stats.Browsers[BrowserWebKit].Running {
			t.Error("WebKit should not be running yet")
		}

		// Create WebKit context
		webkitCtx, err := pool.NewContext(ctx, BrowserWebKit, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("WebKit NewContext failed: %v", err)
		}

		// Verify all three browsers are running
		stats = pool.Stats()
		if !stats.Browsers[BrowserChromium].Running {
			t.Error("Chromium should still be running")
		}
		if !stats.Browsers[BrowserFirefox].Running {
			t.Error("Firefox should still be running")
		}
		if !stats.Browsers[BrowserWebKit].Running {
			t.Error("WebKit should now be running")
		}

		// Cleanup
		_ = pool.CloseContext(ctx, chromiumCtx)
		_ = pool.CloseContext(ctx, firefoxCtx)
		_ = pool.CloseContext(ctx, webkitCtx)
	})
}

func TestContextIsolationIntegration(t *testing.T) {
	t.Run("contexts from same browser are isolated", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		// Create two contexts
		ctx1, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("First NewContext failed: %v", err)
		}
		defer pool.CloseContext(ctx, ctx1)

		ctx2, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("Second NewContext failed: %v", err)
		}
		defer pool.CloseContext(ctx, ctx2)

		// Create pages in each context
		page1, err := ctx1.NewPage()
		if err != nil {
			t.Fatalf("Failed to create page1: %v", err)
		}

		page2, err := ctx2.NewPage()
		if err != nil {
			t.Fatalf("Failed to create page2: %v", err)
		}

		// Set a cookie in context 1
		_, err = page1.Goto("about:blank")
		if err != nil {
			t.Fatalf("Failed to navigate page1: %v", err)
		}

		url := "https://example.com"
		err = ctx1.AddCookies([]playwright.OptionalCookie{
			{
				Name:  "test_cookie",
				Value: "context1_value",
				URL:   &url,
			},
		})
		if err != nil {
			t.Fatalf("Failed to add cookie in context1: %v", err)
		}

		// Check that context 2 doesn't have the cookie
		_, err = page2.Goto("about:blank")
		if err != nil {
			t.Fatalf("Failed to navigate page2: %v", err)
		}

		cookies2, err := ctx2.Cookies()
		if err != nil {
			t.Fatalf("Failed to get cookies from context2: %v", err)
		}

		for _, cookie := range cookies2 {
			if cookie.Name == "test_cookie" {
				t.Error("Context2 should not have context1's cookie - isolation broken")
			}
		}
	})
}

func TestPoolOptionsIntegration(t *testing.T) {
	t.Run("respects custom browser launch options", func(t *testing.T) {
		headless := true
		opts := PoolOptions{
			DefaultHeadless: true,
			ChromiumOptions: &BrowserLaunchOptions{
				Args:     []string{"--disable-gpu"},
				Headless: &headless,
			},
		}
		pool := NewBrowserPoolWithOptions(opts)
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		// Create context - should use custom args
		browserCtx, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
		if err != nil {
			t.Fatalf("NewContext failed: %v", err)
		}
		defer pool.CloseContext(ctx, browserCtx)

		// Basic check that browser works
		if browserCtx == nil {
			t.Error("BrowserContext should not be nil")
		}
	})
}

func TestStopCleansUpAllResources(t *testing.T) {
	t.Run("Stop closes all contexts and browsers", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}

		// Create contexts for multiple browsers
		_, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("Chromium NewContext failed: %v", err)
		}

		_, err = pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != nil {
			t.Fatalf("Second Chromium NewContext failed: %v", err)
		}

		// Verify active contexts
		stats := pool.Stats()
		if stats.Browsers[BrowserChromium].ActiveContexts != 2 {
			t.Errorf("ActiveContexts before Stop = %d, want 2", stats.Browsers[BrowserChromium].ActiveContexts)
		}

		// Stop should clean everything
		if err := pool.Stop(ctx); err != nil {
			t.Errorf("Stop failed: %v", err)
		}

		// Verify all cleaned up
		stats = pool.Stats()
		if stats.Browsers[BrowserChromium].Running {
			t.Error("Chromium should not be running after Stop")
		}
		if stats.Browsers[BrowserChromium].ActiveContexts != 0 {
			t.Errorf("ActiveContexts after Stop = %d, want 0", stats.Browsers[BrowserChromium].ActiveContexts)
		}
	})
}

// TestNewContextConcurrent checks that concurrent NewContext calls on one
// launched browser all succeed and are all counted, now that browser.NewContext
// runs outside the pool lock. Run it under -race where cgo is available.
func TestNewContextConcurrent(t *testing.T) {
	pool := NewBrowserPool()
	ctx := context.Background()

	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Start failed: %v", err)
	}
	defer pool.Stop(ctx)

	// Launch the browser first, so the concurrent calls share it.
	warm, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
	if err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("warm-up NewContext failed: %v", err)
	}
	if err := pool.CloseContext(ctx, warm); err != nil {
		t.Fatalf("CloseContext failed: %v", err)
	}
	before := pool.Stats().Browsers[BrowserChromium].TotalCreated

	const n = 10
	var wg sync.WaitGroup
	contexts := make(chan playwright.BrowserContext, n)
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
			if err != nil {
				errs <- err
				return
			}
			contexts <- c
		}()
	}
	wg.Wait()
	close(contexts)
	close(errs)

	for err := range errs {
		t.Errorf("NewContext failed: %v", err)
	}
	stats := pool.Stats().Browsers[BrowserChromium]
	if got := stats.TotalCreated - before; got != n {
		t.Errorf("TotalCreated grew by %d, want %d", got, n)
	}
	if stats.ActiveContexts != n {
		t.Errorf("ActiveContexts = %d, want %d", stats.ActiveContexts, n)
	}
	for c := range contexts {
		if err := pool.CloseContext(ctx, c); err != nil {
			t.Errorf("CloseContext failed: %v", err)
		}
	}
}

// TestDefaultUserAgentMatchesVersion checks that a Chromium session with no
// user agent configured reports the launched browser's major version, and that
// a configured user agent still wins.
func TestDefaultUserAgentMatchesVersion(t *testing.T) {
	ctx := context.Background()
	userAgent := func(t *testing.T, pool BrowserPool) (ua, version string) {
		t.Helper()
		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		t.Cleanup(func() { pool.Stop(ctx) })
		browserCtx, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
		if err != nil {
			t.Fatalf("NewContext failed: %v", err)
		}
		page, err := browserCtx.NewPage()
		if err != nil {
			t.Fatalf("NewPage failed: %v", err)
		}
		v, err := page.Evaluate("navigator.userAgent")
		if err != nil {
			t.Fatalf("evaluate navigator.userAgent: %v", err)
		}
		return v.(string), browserCtx.Browser().Version()
	}

	t.Run("default", func(t *testing.T) {
		ua, version := userAgent(t, NewBrowserPool())
		major, _, _ := strings.Cut(version, ".")
		if want := "Chrome/" + major + "."; !strings.Contains(ua, want) {
			t.Errorf("navigator.userAgent = %q, want it to contain %q (browser version %s)", ua, want, version)
		}
		if want := "(" + currentPlatform().chromium + ")"; !strings.Contains(ua, want) {
			t.Errorf("navigator.userAgent = %q, want it to name the host platform %q", ua, want)
		}
		if strings.Contains(ua, "HeadlessChrome") {
			t.Errorf("navigator.userAgent = %q, want no HeadlessChrome", ua)
		}
	})

	t.Run("config wins", func(t *testing.T) {
		const configured = "ConfiguredAgent/1.0"
		ua, _ := userAgent(t, NewBrowserPoolWithOptions(PoolOptions{
			DefaultHeadless: true,
			ChromiumOptions: &BrowserLaunchOptions{UserAgent: configured},
		}))
		if ua != configured {
			t.Errorf("navigator.userAgent = %q, want %q", ua, configured)
		}
	})
}

// TestChromiumBrandsIntegration checks that a Chromium session launched with
// no channel configured runs full Chromium, whose Client Hints brands carry
// no HeadlessChrome brand, and that an explicit chromium-headless-shell
// channel still launches the headless shell, whose brands do (#268).
func TestChromiumBrandsIntegration(t *testing.T) {
	ctx := context.Background()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>brands</body></html>")
	}))
	t.Cleanup(ts.Close)

	brands := func(t *testing.T, pool BrowserPool) string {
		t.Helper()
		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		t.Cleanup(func() { pool.Stop(ctx) })
		browserCtx, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
		if err != nil {
			t.Fatalf("NewContext failed: %v", err)
		}
		page, err := browserCtx.NewPage()
		if err != nil {
			t.Fatalf("NewPage failed: %v", err)
		}
		if _, err := page.Goto(ts.URL); err != nil {
			t.Fatalf("Goto failed: %v", err)
		}
		v, err := page.Evaluate("JSON.stringify(navigator.userAgentData.brands)")
		if err != nil {
			t.Fatalf("evaluate navigator.userAgentData.brands: %v", err)
		}
		s, ok := v.(string)
		if !ok {
			t.Fatalf("navigator.userAgentData.brands = %v, want a JSON string", v)
		}
		return s
	}

	t.Run("no channel", func(t *testing.T) {
		got := brands(t, NewBrowserPool())
		if strings.Contains(got, "HeadlessChrome") {
			t.Errorf("navigator.userAgentData.brands = %s, want no HeadlessChrome", got)
		}
		if !strings.Contains(got, `"Chromium"`) {
			t.Errorf("navigator.userAgentData.brands = %s, want the Chromium brand", got)
		}
	})

	t.Run("explicit headless shell", func(t *testing.T) {
		got := brands(t, NewBrowserPoolWithOptions(PoolOptions{
			DefaultHeadless: true,
			ChromiumOptions: &BrowserLaunchOptions{Channel: "chromium-headless-shell"},
		}))
		if !strings.Contains(got, "HeadlessChrome") {
			t.Errorf("navigator.userAgentData.brands = %s, want the headless shell's HeadlessChrome brand", got)
		}
	})
}

// TestLaunchedUserAgentIntegration checks that launching Chromium records the
// default user agent its contexts get, so a session-less fetch can send it,
// and that the record outlives the engine.
func TestLaunchedUserAgentIntegration(t *testing.T) {
	ctx := context.Background()
	pool := NewBrowserPool()
	if got := pool.(*browserPool).LaunchedUserAgent(BrowserChromium); got != "" {
		t.Fatalf("LaunchedUserAgent before launch = %q, want empty", got)
	}
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Start failed: %v", err)
	}
	browserCtx, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
	if err != nil {
		pool.Stop(ctx)
		t.Fatalf("NewContext failed: %v", err)
	}
	page, err := browserCtx.NewPage()
	if err != nil {
		pool.Stop(ctx)
		t.Fatalf("NewPage failed: %v", err)
	}
	v, err := page.Evaluate("navigator.userAgent")
	if err != nil {
		pool.Stop(ctx)
		t.Fatalf("evaluate navigator.userAgent: %v", err)
	}

	launched := pool.(*browserPool).LaunchedUserAgent(BrowserChromium)
	if launched == "" || launched != v.(string) {
		t.Errorf("LaunchedUserAgent = %q, want the context's navigator.userAgent %q", launched, v)
	}
	if got := UserAgentFunc(pool, BrowserChromium, "")(); got != launched {
		t.Errorf("UserAgentFunc = %q, want the launched user agent %q", got, launched)
	}

	if err := pool.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if got := pool.(*browserPool).LaunchedUserAgent(BrowserChromium); got != launched {
		t.Errorf("LaunchedUserAgent after Stop = %q, want it kept as %q", got, launched)
	}
}

// TestEngineRelaunchIntegration checks that after the pool's Chromium browser
// is closed underneath it, as a crash would, the pool drops the engine and
// the next NewContext launches a new one that loads a page.
func TestEngineRelaunchIntegration(t *testing.T) {
	pool := NewBrowserPool()
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Start failed: %v", err)
	}
	defer pool.Stop(ctx)
	p := pool.(*browserPool)

	first, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
	if err != nil {
		t.Fatalf("NewContext failed: %v", err)
	}

	p.mu.RLock()
	lost := p.browsers[zeroKey(BrowserChromium)]
	p.mu.RUnlock()
	if err := lost.Close(); err != nil {
		t.Fatalf("closing the pool's browser: %v", err)
	}

	// The disconnect is handled in the background.
	for start := time.Now(); pool.Engines()[BrowserChromium] != ""; time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the pool did not drop the closed engine")
		}
	}
	if err := pool.CheckContext(first); !errors.Is(err, ErrEngineLost) {
		t.Errorf("CheckContext(lost) = %v, want %v", err, ErrEngineLost)
	}
	if stats := pool.Stats().Browsers[BrowserChromium]; stats.Running || stats.ActiveContexts != 0 {
		t.Errorf("stats after the loss = %+v, want not running with no active contexts", stats)
	}

	second, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
	if err != nil {
		t.Fatalf("NewContext after the loss failed: %v", err)
	}
	defer pool.CloseContext(ctx, second)
	p.mu.RLock()
	relaunched := p.browsers[zeroKey(BrowserChromium)]
	p.mu.RUnlock()
	if relaunched == lost {
		t.Fatal("the pool kept the closed browser")
	}

	page, err := second.NewPage()
	if err != nil {
		t.Fatalf("NewPage on the relaunched engine failed: %v", err)
	}
	if err := page.SetContent("<title>relaunched</title><p>ok</p>"); err != nil {
		t.Fatalf("SetContent failed: %v", err)
	}
	if title, err := page.Title(); err != nil || title != "relaunched" {
		t.Errorf("Title() = %q, %v; want %q", title, err, "relaunched")
	}
	if got := pool.Engines()[BrowserChromium]; got != EngineOK {
		t.Errorf("engine status = %q, want %q", got, EngineOK)
	}
}

// TestProbeIntegration checks that callers with 1 ms deadlines cannot mark a
// healthy engine unresponsive: twenty NewContext calls abandoned at once
// leave Chromium ok, and the next NewContext succeeds.
func TestProbeIntegration(t *testing.T) {
	pool := NewBrowserPool()
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Start failed: %v", err)
	}
	defer pool.Stop(ctx)
	p := pool.(*browserPool)

	// Launch the engine first, so the short deadlines meet context creation
	// rather than the launch.
	first, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
	if err != nil {
		t.Fatalf("NewContext failed: %v", err)
	}
	if err := pool.CloseContext(ctx, first); err != nil {
		t.Fatalf("CloseContext failed: %v", err)
	}

	abandoned := 0
	for range 20 {
		short, cancel := context.WithTimeout(ctx, time.Millisecond)
		c, err := pool.NewContext(short, BrowserChromium, ContextOptions{})
		cancel()
		var ae *AbandonedError
		switch {
		case err == nil:
			// The engine answered within the millisecond.
			_ = pool.CloseContext(ctx, c)
		case errors.As(err, &ae):
			abandoned++
		}
	}
	// A run where no creation was abandoned exercised nothing; say so.
	t.Logf("%d of 20 creations were abandoned", abandoned)
	// Wait out the abandoned creations and any probe they start.
	p.background.Wait()

	if got := pool.Engines()[BrowserChromium]; got != EngineOK {
		t.Fatalf("engine status after 20 abandoned creations = %q, want %q", got, EngineOK)
	}
	next, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
	if err != nil {
		t.Fatalf("NewContext after the abandoned creations failed: %v", err)
	}
	if err := pool.CloseContext(ctx, next); err != nil {
		t.Errorf("CloseContext failed: %v", err)
	}
}

// chromiumCommandLine launches Chromium on pool, if it is not running, and
// returns the arguments of its command line as the browser reports them.
func chromiumCommandLine(t *testing.T, pool BrowserPool) []string {
	t.Helper()
	ctx := context.Background()
	browserContext, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{})
	if err != nil {
		t.Fatalf("NewContext failed: %v", err)
	}
	defer pool.CloseContext(ctx, browserContext)

	p := pool.(*browserPool)
	p.mu.RLock()
	browser := p.browsers[zeroKey(BrowserChromium)]
	p.mu.RUnlock()
	cdp, err := browser.NewBrowserCDPSession()
	if err != nil {
		t.Fatalf("NewBrowserCDPSession failed: %v", err)
	}
	defer cdp.Detach()
	result, err := cdp.Send("Browser.getBrowserCommandLine", nil)
	if err != nil {
		t.Fatalf("Browser.getBrowserCommandLine failed: %v", err)
	}
	raw, _ := result.(map[string]any)["arguments"].([]any)
	if len(raw) == 0 {
		t.Fatalf("Browser.getBrowserCommandLine = %v, want arguments", result)
	}
	args := make([]string, 0, len(raw))
	for _, a := range raw {
		s, _ := a.(string)
		args = append(args, s)
	}
	return args
}

// TestChromiumSandboxIntegration checks that Chromium launched with the
// sandbox on has no --no-sandbox on its command line, and launched with it
// off has one.
func TestChromiumSandboxIntegration(t *testing.T) {
	for _, sandbox := range []bool{true, false} {
		t.Run(fmt.Sprintf("sandbox %v", sandbox), func(t *testing.T) {
			pool := NewBrowserPoolWithOptions(PoolOptions{
				DefaultHeadless: true,
				// Chromium reports its command line only with
				// --enable-automation, which Playwright leaves out.
				ChromiumOptions: &BrowserLaunchOptions{Sandbox: sandbox, Args: []string{"--enable-automation"}},
			})
			ctx := context.Background()
			if err := pool.Start(ctx); err != nil {
				skipIfPlaywrightNotInstalled(t, err)
				t.Fatalf("Start failed: %v", err)
			}
			defer pool.Stop(ctx)

			args := chromiumCommandLine(t, pool)
			if got := slices.Contains(args, "--no-sandbox"); got == sandbox {
				t.Errorf("--no-sandbox on the command line = %v with the sandbox %v, want %v; arguments: %q", got, sandbox, !sandbox, args)
			}
		})
	}
}

// TestLaunchFailureIntegration checks that a Chromium launch that fails with
// the sandbox on fails the call, leaves the pool holding no browser, is tried
// again with the same options on the next call, and logs the sandbox hint
// once per failed launch.
func TestLaunchFailureIntegration(t *testing.T) {
	var buf syncBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(previous)

	missing := filepath.Join(t.TempDir(), "no-such-chromium")
	pool := NewBrowserPoolWithOptions(PoolOptions{
		DefaultHeadless: true,
		ChromiumOptions: &BrowserLaunchOptions{Sandbox: true, ExecutablePath: missing},
	})
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Start failed: %v", err)
	}
	defer pool.Stop(ctx)
	p := pool.(*browserPool)

	for call := 1; call <= 2; call++ {
		if browserContext, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{}); err == nil {
			pool.CloseContext(ctx, browserContext)
			t.Fatalf("call %d: NewContext succeeded with a missing executable", call)
		}
		p.mu.RLock()
		held := len(p.browsers)
		p.mu.RUnlock()
		if held != 0 || len(pool.Engines()) != 0 {
			t.Errorf("call %d: pool holds %d browsers, engines %v; want none", call, held, pool.Engines())
		}
	}

	var failures int
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec["msg"] != "failed to launch browser engine" {
			continue
		}
		failures++
		if rec["chromiumSandbox"] != true || rec["hint"] != sandboxLaunchHint {
			t.Errorf("launch failure record = %v, want chromiumSandbox true and the sandbox hint", rec)
		}
	}
	if failures != 2 {
		t.Errorf("logged %d launch failures, want 2 (one per call):\n%s", failures, buf.String())
	}
}

// syncBuffer is a bytes.Buffer safe for the concurrent writes of a log
// handler.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestEnabledTypesIntegration checks that a pool with EnabledTypes
// [chromium] refuses a Firefox context with ErrBrowserTypeDisabled without
// launching Firefox, and that a pool with no list creates one.
func TestEnabledTypesIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("chromium only", func(t *testing.T) {
		pool := NewBrowserPoolWithOptions(PoolOptions{DefaultHeadless: true, EnabledTypes: []BrowserType{BrowserChromium}})
		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		browserContext, err := pool.NewContext(ctx, BrowserFirefox, ContextOptions{})
		if !errors.Is(err, ErrBrowserTypeDisabled) {
			if browserContext != nil {
				pool.CloseContext(ctx, browserContext)
			}
			t.Fatalf("NewContext(firefox) = %v, want %v", err, ErrBrowserTypeDisabled)
		}
		if engines := pool.Engines(); len(engines) != 0 {
			t.Errorf("Engines() = %v, want none launched", engines)
		}
		if stats := pool.Stats().Browsers[BrowserFirefox]; stats.Running || stats.TotalCreated != 0 {
			t.Errorf("firefox stats = %+v, want not running and nothing created", stats)
		}
	})

	t.Run("no list", func(t *testing.T) {
		pool := NewBrowserPoolWithOptions(PoolOptions{DefaultHeadless: true})
		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		defer pool.Stop(ctx)

		browserContext, err := pool.NewContext(ctx, BrowserFirefox, ContextOptions{})
		if err != nil {
			t.Fatalf("NewContext(firefox) = %v, want a context", err)
		}
		defer pool.CloseContext(ctx, browserContext)
		if got := pool.Engines()[BrowserFirefox]; got != EngineOK {
			t.Errorf("firefox engine = %q, want %q", got, EngineOK)
		}
	})
}

// TestHideAutomationFlagIntegration checks that a Chromium page reads
// navigator.webdriver as false with HideAutomationFlag set and true without
// it, and that Firefox and WebKit pages read true either way. It also checks
// that a configured argument with the feature in lower case, which Chromium
// ignores, hides nothing alone and still lets the setting hide the flag.
func TestHideAutomationFlagIntegration(t *testing.T) {
	for _, bt := range []BrowserType{BrowserChromium, BrowserFirefox, BrowserWebKit} {
		for _, hide := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hide %v", bt, hide), func(t *testing.T) {
				want := !(hide && bt == BrowserChromium)
				if got := readWebdriver(t, bt, &BrowserLaunchOptions{HideAutomationFlag: hide}); got != want {
					t.Errorf("navigator.webdriver = %v, want %v", got, want)
				}
			})
		}
	}
	const lower = "--disable-blink-features=automationcontrolled"
	for _, hide := range []bool{true, false} {
		t.Run(fmt.Sprintf("chromium/%s, hide %v", lower, hide), func(t *testing.T) {
			if got := readWebdriver(t, BrowserChromium, &BrowserLaunchOptions{Args: []string{lower}, HideAutomationFlag: hide}); got != !hide {
				t.Errorf("navigator.webdriver = %v, want %v", got, !hide)
			}
		})
	}
}

// readWebdriver launches browserType with opts in a pool of its own and
// returns navigator.webdriver as a new page reads it.
func readWebdriver(t *testing.T, browserType BrowserType, opts *BrowserLaunchOptions) bool {
	t.Helper()
	poolOpts := PoolOptions{DefaultHeadless: true}
	switch browserType {
	case BrowserChromium:
		poolOpts.ChromiumOptions = opts
	case BrowserFirefox:
		poolOpts.FirefoxOptions = opts
	case BrowserWebKit:
		poolOpts.WebKitOptions = opts
	}
	pool := NewBrowserPoolWithOptions(poolOpts)
	ctx := context.Background()
	if err := pool.Start(ctx); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatalf("Start failed: %v", err)
	}
	defer pool.Stop(ctx)

	browserContext, err := pool.NewContext(ctx, browserType, ContextOptions{})
	if err != nil {
		t.Fatalf("NewContext failed: %v", err)
	}
	defer pool.CloseContext(ctx, browserContext)
	page, err := browserContext.NewPage()
	if err != nil {
		t.Fatalf("NewPage failed: %v", err)
	}
	v, err := page.Evaluate("navigator.webdriver")
	if err != nil {
		t.Fatalf("Evaluate failed: %v", err)
	}
	got, ok := v.(bool)
	if !ok {
		t.Fatalf("navigator.webdriver = %v (%T), want a boolean", v, v)
	}
	return got
}
