package browser

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

func TestBrowserTypeConstants(t *testing.T) {
	tests := []struct {
		name     string
		bt       BrowserType
		expected string
	}{
		{
			name:     "chromium has correct string value",
			bt:       BrowserChromium,
			expected: "chromium",
		},
		{
			name:     "firefox has correct string value",
			bt:       BrowserFirefox,
			expected: "firefox",
		},
		{
			name:     "webkit has correct string value",
			bt:       BrowserWebKit,
			expected: "webkit",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if string(tt.bt) != tt.expected {
				t.Errorf("BrowserType = %q, want %q", tt.bt, tt.expected)
			}
		})
	}
}

func TestViewport(t *testing.T) {
	tests := []struct {
		name   string
		width  int
		height int
	}{
		{
			name:   "standard desktop viewport",
			width:  1920,
			height: 1080,
		},
		{
			name:   "mobile viewport",
			width:  375,
			height: 812,
		},
		{
			name:   "zero viewport",
			width:  0,
			height: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := Viewport{Width: tt.width, Height: tt.height}
			if v.Width != tt.width {
				t.Errorf("Viewport.Width = %d, want %d", v.Width, tt.width)
			}
			if v.Height != tt.height {
				t.Errorf("Viewport.Height = %d, want %d", v.Height, tt.height)
			}
		})
	}
}

func TestContextOptions(t *testing.T) {
	t.Run("can instantiate with all field types", func(t *testing.T) {
		viewport := &Viewport{Width: 1280, Height: 720}
		opts := ContextOptions{
			Headless:     true,
			Viewport:     viewport,
			UserAgent:    "Test Agent/1.0",
			Locale:       "en-US",
			TimezoneID:   "America/New_York",
			Permissions:  []string{"geolocation", "notifications"},
			ExtraHeaders: map[string]string{"X-Custom-Header": "value"},
		}

		if !opts.Headless {
			t.Error("Headless should be true")
		}
		if opts.Viewport != viewport {
			t.Error("Viewport not set correctly")
		}
		if opts.UserAgent != "Test Agent/1.0" {
			t.Errorf("UserAgent = %q, want %q", opts.UserAgent, "Test Agent/1.0")
		}
		if opts.Locale != "en-US" {
			t.Errorf("Locale = %q, want %q", opts.Locale, "en-US")
		}
		if opts.TimezoneID != "America/New_York" {
			t.Errorf("TimezoneID = %q, want %q", opts.TimezoneID, "America/New_York")
		}
		if len(opts.Permissions) != 2 {
			t.Errorf("Permissions length = %d, want %d", len(opts.Permissions), 2)
		}
		if opts.ExtraHeaders["X-Custom-Header"] != "value" {
			t.Error("ExtraHeaders not set correctly")
		}
	})

	t.Run("can instantiate with zero values", func(t *testing.T) {
		opts := ContextOptions{}

		if opts.Headless {
			t.Error("Headless should be false by default")
		}
		if opts.Viewport != nil {
			t.Error("Viewport should be nil by default")
		}
		if opts.UserAgent != "" {
			t.Error("UserAgent should be empty by default")
		}
		if opts.Permissions != nil {
			t.Error("Permissions should be nil by default")
		}
		if opts.ExtraHeaders != nil {
			t.Error("ExtraHeaders should be nil by default")
		}
	})
}

func TestBrowserStats(t *testing.T) {
	t.Run("can instantiate with all fields", func(t *testing.T) {
		stats := BrowserStats{
			Running:        true,
			ActiveContexts: 5,
			TotalCreated:   100,
			TotalClosed:    95,
		}

		if !stats.Running {
			t.Error("Running should be true")
		}
		if stats.ActiveContexts != 5 {
			t.Errorf("ActiveContexts = %d, want %d", stats.ActiveContexts, 5)
		}
		if stats.TotalCreated != 100 {
			t.Errorf("TotalCreated = %d, want %d", stats.TotalCreated, 100)
		}
		if stats.TotalClosed != 95 {
			t.Errorf("TotalClosed = %d, want %d", stats.TotalClosed, 95)
		}
	})

	t.Run("can instantiate with zero values", func(t *testing.T) {
		stats := BrowserStats{}

		if stats.Running {
			t.Error("Running should be false by default")
		}
		if stats.ActiveContexts != 0 {
			t.Error("ActiveContexts should be 0 by default")
		}
		if stats.TotalCreated != 0 {
			t.Error("TotalCreated should be 0 by default")
		}
		if stats.TotalClosed != 0 {
			t.Error("TotalClosed should be 0 by default")
		}
	})
}

func TestPoolStats(t *testing.T) {
	t.Run("can hold BrowserStats for all browser types", func(t *testing.T) {
		poolStats := PoolStats{
			Browsers: map[BrowserType]BrowserStats{
				BrowserChromium: {Running: true, ActiveContexts: 3},
				BrowserFirefox:  {Running: true, ActiveContexts: 2},
				BrowserWebKit:   {Running: false, ActiveContexts: 0},
			},
		}

		if len(poolStats.Browsers) != 3 {
			t.Errorf("Browsers map length = %d, want %d", len(poolStats.Browsers), 3)
		}

		chromiumStats := poolStats.Browsers[BrowserChromium]
		if !chromiumStats.Running {
			t.Error("Chromium should be running")
		}
		if chromiumStats.ActiveContexts != 3 {
			t.Errorf("Chromium ActiveContexts = %d, want %d", chromiumStats.ActiveContexts, 3)
		}

		firefoxStats := poolStats.Browsers[BrowserFirefox]
		if !firefoxStats.Running {
			t.Error("Firefox should be running")
		}
		if firefoxStats.ActiveContexts != 2 {
			t.Errorf("Firefox ActiveContexts = %d, want %d", firefoxStats.ActiveContexts, 2)
		}

		webkitStats := poolStats.Browsers[BrowserWebKit]
		if webkitStats.Running {
			t.Error("WebKit should not be running")
		}
		if webkitStats.ActiveContexts != 0 {
			t.Errorf("WebKit ActiveContexts = %d, want %d", webkitStats.ActiveContexts, 0)
		}
	})

	t.Run("can instantiate with empty Browsers map", func(t *testing.T) {
		poolStats := PoolStats{Browsers: make(map[BrowserType]BrowserStats)}

		if poolStats.Browsers == nil {
			t.Error("Browsers map should not be nil")
		}
		if len(poolStats.Browsers) != 0 {
			t.Errorf("Browsers map length = %d, want %d", len(poolStats.Browsers), 0)
		}
	})
}

func TestNewBrowserPool(t *testing.T) {
	t.Run("returns non-nil pool instance", func(t *testing.T) {
		pool := NewBrowserPool()
		if pool == nil {
			t.Error("NewBrowserPool should return non-nil instance")
		}
	})

	t.Run("pool is in stopped state initially", func(t *testing.T) {
		pool := NewBrowserPool()
		stats := pool.Stats()

		// All browser types should have zero stats and not be running
		for _, bt := range []BrowserType{BrowserChromium, BrowserFirefox, BrowserWebKit} {
			browserStats := stats.Browsers[bt]
			if browserStats.Running {
				t.Errorf("%s should not be running initially", bt)
			}
			if browserStats.ActiveContexts != 0 {
				t.Errorf("%s ActiveContexts should be 0 initially", bt)
			}
			if browserStats.TotalCreated != 0 {
				t.Errorf("%s TotalCreated should be 0 initially", bt)
			}
			if browserStats.TotalClosed != 0 {
				t.Errorf("%s TotalClosed should be 0 initially", bt)
			}
		}
	})
}

func TestNewBrowserPoolWithOptions(t *testing.T) {
	t.Run("accepts custom options", func(t *testing.T) {
		headless := true
		opts := PoolOptions{
			DefaultHeadless: true,
			ChromiumOptions: &BrowserLaunchOptions{
				Args:     []string{"--disable-gpu"},
				Headless: &headless,
			},
		}
		pool := NewBrowserPoolWithOptions(opts)
		if pool == nil {
			t.Error("NewBrowserPoolWithOptions should return non-nil instance")
		}
	})

	t.Run("accepts empty options", func(t *testing.T) {
		pool := NewBrowserPoolWithOptions(PoolOptions{})
		if pool == nil {
			t.Error("NewBrowserPoolWithOptions with empty options should return non-nil instance")
		}
	})
}

func TestDefaultPoolOptions(t *testing.T) {
	opts := DefaultPoolOptions()

	if !opts.DefaultHeadless {
		t.Error("DefaultHeadless should be true")
	}
	if opts.ChromiumOptions != nil {
		t.Error("ChromiumOptions should be nil by default")
	}
	if opts.FirefoxOptions != nil {
		t.Error("FirefoxOptions should be nil by default")
	}
	if opts.WebKitOptions != nil {
		t.Error("WebKitOptions should be nil by default")
	}
}

func TestBrowserLaunchOptions(t *testing.T) {
	t.Run("can instantiate with all fields", func(t *testing.T) {
		headless := false
		slowMo := 100.0
		timeout := 30000.0
		opts := BrowserLaunchOptions{
			Args:           []string{"--disable-gpu", "--no-sandbox"},
			Headless:       &headless,
			SlowMo:         &slowMo,
			ExecutablePath: "/usr/bin/chromium",
			Timeout:        &timeout,
		}

		if len(opts.Args) != 2 {
			t.Errorf("Args length = %d, want %d", len(opts.Args), 2)
		}
		if *opts.Headless != false {
			t.Error("Headless should be false")
		}
		if *opts.SlowMo != 100.0 {
			t.Errorf("SlowMo = %f, want %f", *opts.SlowMo, 100.0)
		}
		if opts.ExecutablePath != "/usr/bin/chromium" {
			t.Errorf("ExecutablePath = %q, want %q", opts.ExecutablePath, "/usr/bin/chromium")
		}
		if *opts.Timeout != 30000.0 {
			t.Errorf("Timeout = %f, want %f", *opts.Timeout, 30000.0)
		}
	})

	t.Run("can instantiate with zero values", func(t *testing.T) {
		opts := BrowserLaunchOptions{}

		if opts.Args != nil {
			t.Error("Args should be nil by default")
		}
		if opts.Headless != nil {
			t.Error("Headless should be nil by default")
		}
		if opts.SlowMo != nil {
			t.Error("SlowMo should be nil by default")
		}
		if opts.ExecutablePath != "" {
			t.Error("ExecutablePath should be empty by default")
		}
		if opts.Timeout != nil {
			t.Error("Timeout should be nil by default")
		}
	})
}

func TestStartStop(t *testing.T) {
	t.Run("Stop returns error if not running", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		// Stop without Start should fail
		err := pool.Stop(ctx)
		if err != ErrPoolNotRunning {
			t.Errorf("Stop error = %v, want %v", err, ErrPoolNotRunning)
		}
	})
}

func TestNewContext(t *testing.T) {
	t.Run("returns error if pool not running", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		_, err := pool.NewContext(ctx, BrowserChromium, ContextOptions{Headless: true})
		if err != ErrPoolNotRunning {
			t.Errorf("NewContext error = %v, want %v", err, ErrPoolNotRunning)
		}
	})
}

func TestCloseContext(t *testing.T) {
	t.Run("returns error for nil context", func(t *testing.T) {
		pool := NewBrowserPool()
		ctx := context.Background()

		err := pool.CloseContext(ctx, nil)
		if err != ErrNilBrowserContext {
			t.Errorf("CloseContext error = %v, want %v", err, ErrNilBrowserContext)
		}
	})
}

func TestStats(t *testing.T) {
	t.Run("returns all browser types in map", func(t *testing.T) {
		pool := NewBrowserPool()
		stats := pool.Stats()

		if len(stats.Browsers) != 3 {
			t.Errorf("Browsers map length = %d, want %d", len(stats.Browsers), 3)
		}

		for _, bt := range []BrowserType{BrowserChromium, BrowserFirefox, BrowserWebKit} {
			if _, ok := stats.Browsers[bt]; !ok {
				t.Errorf("Browsers map missing key %q", bt)
			}
		}
	})

	t.Run("returns copy of stats (immutable)", func(t *testing.T) {
		pool := NewBrowserPool()
		stats1 := pool.Stats()
		stats2 := pool.Stats()

		// Modify the first stats
		stats1.Browsers[BrowserChromium] = BrowserStats{Running: true, TotalCreated: 999}

		// Second stats should not be affected
		if stats2.Browsers[BrowserChromium].Running {
			t.Error("Stats should return a copy, not a reference")
		}
		if stats2.Browsers[BrowserChromium].TotalCreated != 0 {
			t.Error("Stats should return a copy, not a reference")
		}
	})

	t.Run("is thread-safe", func(t *testing.T) {
		pool := NewBrowserPool()
		var wg sync.WaitGroup

		// Call Stats concurrently
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = pool.Stats()
			}()
		}

		wg.Wait()
	})
}

func TestIsValidBrowserType(t *testing.T) {
	tests := []struct {
		name     string
		bt       BrowserType
		expected bool
	}{
		{"chromium is valid", BrowserChromium, true},
		{"firefox is valid", BrowserFirefox, true},
		{"webkit is valid", BrowserWebKit, true},
		{"safari is invalid", BrowserType("safari"), false},
		{"empty is invalid", BrowserType(""), false},
		{"unknown is invalid", BrowserType("unknown"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isValidBrowserType(tt.bt); got != tt.expected {
				t.Errorf("isValidBrowserType(%q) = %v, want %v", tt.bt, got, tt.expected)
			}
		})
	}
}

// fakeBrowserContext is a playwright.BrowserContext that records Close.
type fakeBrowserContext struct {
	playwright.BrowserContext
	mu     sync.Mutex
	closed bool
}

func (c *fakeBrowserContext) Close(...playwright.BrowserContextCloseOptions) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}

func (c *fakeBrowserContext) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// fakeBrowser is a playwright.Browser whose NewContext signals that it started
// and then blocks until released. A probe calls NewContext too, so started is
// closed only on the first call.
type fakeBrowser struct {
	playwright.Browser
	started     chan struct{}
	startedOnce sync.Once
	release     chan struct{}
	ctx         *fakeBrowserContext
}

func (b *fakeBrowser) NewContext(...playwright.BrowserNewContextOptions) (playwright.BrowserContext, error) {
	b.startedOnce.Do(func() { close(b.started) })
	<-b.release
	return b.ctx, nil
}

func (b *fakeBrowser) Close(...playwright.BrowserCloseOptions) error { return nil }

func (b *fakeBrowser) IsConnected() bool { return true }

// TestNewContextRacingStop checks that a NewContext whose browser.NewContext
// is in flight when Stop runs returns ErrPoolNotRunning and closes the context
// it created, which Stop could not see.
func TestNewContextRacingStop(t *testing.T) {
	fb := &fakeBrowser{
		started: make(chan struct{}),
		release: make(chan struct{}),
		ctx:     &fakeBrowserContext{},
	}
	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = fb
	p.stats[BrowserChromium] = &BrowserStats{Running: true}

	type result struct {
		ctx playwright.BrowserContext
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{})
		done <- result{c, err}
	}()

	select {
	case <-fb.started:
	case <-time.After(5 * time.Second):
		t.Fatal("browser.NewContext was not called")
	}

	// Stop must not wait on the context being created: it takes the pool lock
	// while browser.NewContext is still blocked.
	stopped := make(chan error, 1)
	go func() { stopped <- p.Stop(context.Background()) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop blocked behind an in-flight browser.NewContext")
	}

	close(fb.release)
	var r result
	select {
	case r = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("NewContext did not return")
	}

	if !errors.Is(r.err, ErrPoolNotRunning) {
		t.Errorf("NewContext error = %v, want %v", r.err, ErrPoolNotRunning)
	}
	if r.ctx != nil {
		t.Errorf("NewContext returned context %v, want nil", r.ctx)
	}
	if !fb.ctx.isClosed() {
		t.Error("context created during Stop was left open")
	}
	if got := p.Stats().Browsers[BrowserChromium].ActiveContexts; got != 0 {
		t.Errorf("ActiveContexts = %d, want 0", got)
	}
	if len(p.contextKeys) != 0 {
		t.Errorf("contextKeys has %d entries, want 0", len(p.contextKeys))
	}
}

// TestBuildUserAgent checks the default user agent built from a browser
// version on a given host platform.
func TestBuildUserAgent(t *testing.T) {
	linuxARM64 := platformFor("linux", "arm64")
	windows := platformFor("windows", "amd64")
	tests := []struct {
		name        string
		browserType BrowserType
		version     string
		platform    hostPlatform
		want        string
		wantOK      bool
	}{
		{
			name:        "chromium on linux/arm64",
			browserType: BrowserChromium,
			version:     "145.0.7632.6",
			platform:    linuxARM64,
			want:        "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36",
			wantOK:      true,
		},
		{
			name:        "firefox on linux/arm64",
			browserType: BrowserFirefox,
			version:     "146.0.1",
			platform:    linuxARM64,
			want:        "Mozilla/5.0 (X11; Linux aarch64; rv:146.0) Gecko/20100101 Firefox/146.0",
			wantOK:      true,
		},
		{
			name:        "chromium on windows",
			browserType: BrowserChromium,
			version:     "145.0.7632.6",
			platform:    windows,
			want:        "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36",
			wantOK:      true,
		},
		{
			name:        "firefox major only",
			browserType: BrowserFirefox,
			version:     "146",
			platform:    windows,
			want:        "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:146.0) Gecko/20100101 Firefox/146.0",
			wantOK:      true,
		},
		{
			name:        "webkit keeps its fixed default",
			browserType: BrowserWebKit,
			version:     "26.0",
			platform:    linuxARM64,
			want:        "Mozilla/5.0 (X11; Linux aarch64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/60.5 Safari/605.1.15",
			wantOK:      true,
		},
		{
			name:        "garbage falls back",
			browserType: BrowserChromium,
			version:     "garbage",
			platform:    linuxARM64,
			want:        "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
			wantOK:      false,
		},
		{
			name:        "empty falls back",
			browserType: BrowserFirefox,
			version:     "",
			platform:    linuxARM64,
			want:        "Mozilla/5.0 (X11; Linux aarch64; rv:133.0) Gecko/20100101 Firefox/133.0",
			wantOK:      false,
		},
		{
			name:        "zero major falls back",
			browserType: BrowserChromium,
			version:     "0.1",
			platform:    windows,
			want:        "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
			wantOK:      false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := buildUserAgent(tt.browserType, tt.version, tt.platform)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("buildUserAgent(%s, %q) = %q, %v; want %q, %v", tt.browserType, tt.version, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

// TestHostPlatform checks the platform each browser's default user agent
// names for every listed host, and that a host not listed gets linux/amd64's
// with one warning per process.
func TestHostPlatform(t *testing.T) {
	const (
		linux    = "X11; Linux x86_64"
		linuxARM = "X11; Linux aarch64"
		win      = "Windows NT 10.0; Win64; x64"
		webkitX  = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/60.5 Safari/605.1.15"
		webkitA  = "Mozilla/5.0 (X11; Linux aarch64) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/60.5 Safari/605.1.15"
		safari   = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7_2) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15"
	)
	for _, tt := range []struct {
		goos, goarch              string
		chromium, firefox, webkit string
	}{
		{"linux", "amd64", linux, linux, webkitX},
		{"linux", "arm64", linux, linuxARM, webkitA},
		{"windows", "amd64", win, win, safari},
		{"windows", "arm64", win, win, safari},
		{"darwin", "amd64", "Macintosh; Intel Mac OS X 10_15_7", "Macintosh; Intel Mac OS X 10.15", safari},
		{"darwin", "arm64", "Macintosh; Intel Mac OS X 10_15_7", "Macintosh; Intel Mac OS X 10.15", safari},
	} {
		t.Run(tt.goos+"/"+tt.goarch, func(t *testing.T) {
			p := platformFor(tt.goos, tt.goarch)
			if p.chromium != tt.chromium || p.firefox != tt.firefox || p.webkit != tt.webkit {
				t.Errorf("platformFor = %+v, want chromium %q, firefox %q, webkit %q", p, tt.chromium, tt.firefox, tt.webkit)
			}
			if got := fixedUserAgent(BrowserChromium, p); !strings.Contains(got, "("+tt.chromium+")") {
				t.Errorf("Chromium user agent = %q, want the platform %q", got, tt.chromium)
			}
			if got := fixedUserAgent(BrowserFirefox, p); !strings.Contains(got, "("+tt.firefox+"; rv:") {
				t.Errorf("Firefox user agent = %q, want the platform %q", got, tt.firefox)
			}
			if got := fixedUserAgent(BrowserWebKit, p); got != tt.webkit {
				t.Errorf("WebKit user agent = %q, want %q", got, tt.webkit)
			}
		})
	}

	t.Run("unlisted hosts use linux/amd64 and warn once", func(t *testing.T) {
		logs := captureLogs(t)
		unlistedPlatformWarned.Store(false)
		t.Cleanup(func() { unlistedPlatformWarned.Store(false) })
		want := platformFor("linux", "amd64")
		for _, host := range [][2]string{{"freebsd", "amd64"}, {"linux", "riscv64"}} {
			if got := platformFor(host[0], host[1]); got != want {
				t.Errorf("platformFor(%s/%s) = %+v, want linux/amd64's %+v", host[0], host[1], got, want)
			}
		}
		if n := len(logs.records(t, "no user agent platform for this host")); n != 1 {
			t.Errorf("logged the unlisted-host warning %d times, want once", n)
		}
	})
}

// otherPool is a BrowserPool that is not the concrete pool.
type otherPool struct{ BrowserPool }

// TestUserAgentFunc checks the order UserAgentFunc reads user agents in, and
// that it does not wait on the pool's lock.
func TestUserAgentFunc(t *testing.T) {
	const launchedUA = "Mozilla/5.0 Chrome/140.0.0.0"
	launched := NewBrowserPool().(*browserPool)
	launched.launchedUserAgents.Store(BrowserChromium, launchedUA)
	never := NewBrowserPool()

	for _, tc := range []struct {
		name       string
		pool       BrowserPool
		configured string
		want       string
	}{
		{"configured wins", launched, "Configured/1", "Configured/1"},
		{"launched engine's default", launched, "", launchedUA},
		{"never launched uses the built-in entry", never, "", BuiltinUserAgent(BrowserChromium)},
		{"other pool uses the built-in entry", otherPool{}, "", BuiltinUserAgent(BrowserChromium)},
		{"nil pool uses the built-in entry", nil, "", BuiltinUserAgent(BrowserChromium)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UserAgentFunc(tc.pool, BrowserChromium, tc.configured)(); got != tc.want {
				t.Errorf("user agent = %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("does not wait on a launch", func(t *testing.T) {
		launched.mu.Lock()
		defer launched.mu.Unlock()
		done := make(chan string, 1)
		go func() { done <- UserAgentFunc(launched, BrowserChromium, "")() }()
		select {
		case got := <-done:
			if got != launchedUA {
				t.Errorf("user agent = %q, want %q", got, launchedUA)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("UserAgentFunc waited on the pool lock")
		}
	})

	if got := BuiltinUserAgent(BrowserChromium); !strings.Contains(got, "Chrome/") {
		t.Errorf("built-in Chromium user agent = %q, want a Chrome user agent", got)
	}
}

// storageBrowserContext is a playwright.BrowserContext whose SetStorageState
// runs onLoad and returns its error.
type storageBrowserContext struct {
	fakeBrowserContext
	onLoad func() error
}

func (c *storageBrowserContext) SetStorageState(string) error {
	return c.onLoad()
}

// readyBrowser is a playwright.Browser whose NewContext returns ctx at once.
type readyBrowser struct {
	playwright.Browser
	ctx playwright.BrowserContext
}

func (b *readyBrowser) NewContext(...playwright.BrowserNewContextOptions) (playwright.BrowserContext, error) {
	return b.ctx, nil
}

func (b *readyBrowser) Close(...playwright.BrowserCloseOptions) error { return nil }

func (b *readyBrowser) IsConnected() bool { return true }

// TestNewContextStorageStateFailure checks that a profile that fails to load
// closes the new context, and that a failure caused by Stop closing the
// browser mid-load reports ErrPoolNotRunning.
func TestNewContextStorageStateFailure(t *testing.T) {
	newPool := func(bc playwright.BrowserContext) *browserPool {
		p := NewBrowserPool().(*browserPool)
		p.running = true
		p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{ctx: bc}
		p.stats[BrowserChromium] = &BrowserStats{Running: true}
		return p
	}

	t.Run("bad profile", func(t *testing.T) {
		bc := &storageBrowserContext{onLoad: func() error { return errors.New("malformed storage state") }}
		p := newPool(bc)
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{StorageStatePath: "profile.json"})
		if !errors.Is(err, ErrStorageState) || errors.Is(err, ErrPoolNotRunning) || !strings.Contains(err.Error(), "malformed storage state") {
			t.Fatalf("NewContext error = %v, want a storage state error", err)
		}
		if c != nil {
			t.Errorf("NewContext returned context %v, want nil", c)
		}
		if !bc.isClosed() {
			t.Error("context was left open after the profile failed to load")
		}
		if len(p.contextKeys) != 0 {
			t.Errorf("contextKeys has %d entries, want 0", len(p.contextKeys))
		}
	})

	t.Run("stop during load", func(t *testing.T) {
		bc := &storageBrowserContext{}
		p := newPool(bc)
		bc.onLoad = func() error {
			if err := p.Stop(context.Background()); err != nil {
				t.Errorf("Stop() error = %v", err)
			}
			return errors.New("target closed")
		}
		_, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{StorageStatePath: "profile.json"})
		if !errors.Is(err, ErrPoolNotRunning) {
			t.Errorf("NewContext error = %v, want %v", err, ErrPoolNotRunning)
		}
		if !bc.isClosed() {
			t.Error("context was left open after Stop interrupted the load")
		}
	})
}

// initScriptContext is a playwright.BrowserContext that records the init
// scripts added to it, failing with what onAdd returns when set, and whether
// any was added before SetStorageState.
type initScriptContext struct {
	fakeBrowserContext
	onAdd         func() error
	scripts       []string
	scriptsAtLoad int
}

func (c *initScriptContext) AddInitScript(script playwright.Script) error {
	if c.onAdd != nil {
		if err := c.onAdd(); err != nil {
			return err
		}
	}
	c.scripts = append(c.scripts, *script.Content)
	return nil
}

func (c *initScriptContext) SetStorageState(string) error {
	c.scriptsAtLoad = len(c.scripts)
	return nil
}

// TestNewContextWebKitWebRTCScript checks that a WebKit context gets
// webkitNoWebRTCScript, before its profile loads, when the pool or the
// context has a proxy, and that no other context gets it.
func TestNewContextWebKitWebRTCScript(t *testing.T) {
	newPool := func(bt BrowserType, poolProxy string, bc playwright.BrowserContext) *browserPool {
		p := NewBrowserPoolWithOptions(PoolOptions{DefaultHeadless: true, Proxy: poolProxy}).(*browserPool)
		p.running = true
		p.browsers[zeroKey(bt)] = &readyBrowser{ctx: bc}
		p.stats[bt] = &BrowserStats{Running: true}
		return p
	}
	const proxy = "http://127.0.0.1:1"
	tests := []struct {
		name         string
		bt           BrowserType
		poolProxy    string
		contextProxy string
		want         bool
	}{
		{name: "webkit with pool proxy", bt: BrowserWebKit, poolProxy: proxy, want: true},
		{name: "webkit with context proxy", bt: BrowserWebKit, contextProxy: proxy, want: true},
		{name: "webkit with both", bt: BrowserWebKit, poolProxy: proxy, contextProxy: proxy, want: true},
		{name: "webkit without proxy", bt: BrowserWebKit},
		{name: "chromium with proxy", bt: BrowserChromium, poolProxy: proxy, contextProxy: proxy},
		{name: "firefox with proxy", bt: BrowserFirefox, poolProxy: proxy, contextProxy: proxy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bc := &initScriptContext{}
			p := newPool(tt.bt, tt.poolProxy, bc)
			c, err := p.NewContext(context.Background(), tt.bt, ContextOptions{Proxy: tt.contextProxy, StorageStatePath: "profile.json"})
			if err != nil {
				t.Fatalf("NewContext error = %v", err)
			}
			if c != bc {
				t.Fatalf("NewContext returned %v, want the browser's context", c)
			}
			var want []string
			if tt.want {
				want = []string{webkitNoWebRTCScript}
			}
			if !slices.Equal(bc.scripts, want) {
				t.Errorf("init scripts = %q, want %q", bc.scripts, want)
			}
			if bc.scriptsAtLoad != len(want) {
				t.Errorf("%d init scripts added before the profile loaded, want %d", bc.scriptsAtLoad, len(want))
			}
		})
	}

	t.Run("failure closes the context", func(t *testing.T) {
		bc := &initScriptContext{onAdd: func() error { return errors.New("target closed") }}
		p := newPool(BrowserWebKit, proxy, bc)
		c, err := p.NewContext(context.Background(), BrowserWebKit, ContextOptions{Proxy: proxy})
		if err == nil || !strings.Contains(err.Error(), "target closed") {
			t.Fatalf("NewContext error = %v, want the init script error", err)
		}
		if c != nil {
			t.Errorf("NewContext returned context %v, want nil", c)
		}
		if !bc.isClosed() {
			t.Error("context was left open after its init script failed")
		}
		if len(p.contextKeys) != 0 {
			t.Errorf("contextKeys has %d entries, want 0", len(p.contextKeys))
		}
		if len(p.waiting) != 0 {
			t.Errorf("waiting has %d entries, want 0: the creation still holds its slot", len(p.waiting))
		}
	})

	t.Run("stop during init script", func(t *testing.T) {
		bc := &initScriptContext{}
		p := newPool(BrowserWebKit, proxy, bc)
		bc.onAdd = func() error {
			if err := p.Stop(context.Background()); err != nil {
				t.Errorf("Stop() error = %v", err)
			}
			return errors.New("target closed")
		}
		_, err := p.NewContext(context.Background(), BrowserWebKit, ContextOptions{Proxy: proxy})
		if !errors.Is(err, ErrPoolNotRunning) {
			t.Errorf("NewContext error = %v, want %v", err, ErrPoolNotRunning)
		}
		if !bc.isClosed() {
			t.Error("context was left open after Stop interrupted the init script")
		}
		if len(p.waiting) != 0 {
			t.Errorf("waiting has %d entries, want 0: the creation still holds its slot", len(p.waiting))
		}
	})
}

// TestPrepareContextUserAgent checks the user agent priority: per-session,
// then per-browser config, then the default built at launch.
func TestPrepareContextUserAgent(t *testing.T) {
	const built = "built-default"
	tests := []struct {
		name    string
		session string
		config  string
		built   string
		want    string
	}{
		{name: "session wins", session: "session-ua", config: "config-ua", built: built, want: "session-ua"},
		{name: "config over built", config: "config-ua", built: built, want: "config-ua"},
		{name: "built default", built: built, want: built},
		{name: "nothing set", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := DefaultPoolOptions()
			if tt.config != "" {
				opts.ChromiumOptions = &BrowserLaunchOptions{UserAgent: tt.config}
			}
			p := NewBrowserPoolWithOptions(opts).(*browserPool)
			p.running = true
			p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
			if tt.built != "" {
				p.userAgents[BrowserChromium] = tt.built
			}

			_, contextOpts, err := p.prepareContext(zeroKey(BrowserChromium), ContextOptions{UserAgent: tt.session}, nil)
			if err != nil {
				t.Fatalf("prepareContext: %v", err)
			}
			got := ""
			if contextOpts.UserAgent != nil {
				got = *contextOpts.UserAgent
			}
			if got != tt.want {
				t.Errorf("UserAgent = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestPrepareContextRefusesDownloads checks that every context is created with
// downloads refused, whatever the session's options.
func TestPrepareContextRefusesDownloads(t *testing.T) {
	for _, opts := range []ContextOptions{
		{},
		{UserAgent: "ua", Locale: "en-US", TimezoneID: "UTC", Viewport: &Viewport{Width: 800, Height: 600}, ExtraHeaders: map[string]string{"X-Test": "1"}},
	} {
		p := NewBrowserPool().(*browserPool)
		p.running = true
		p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
		_, contextOpts, err := p.prepareContext(zeroKey(BrowserChromium), opts, nil)
		if err != nil {
			t.Fatalf("prepareContext: %v", err)
		}
		if contextOpts.AcceptDownloads == nil || *contextOpts.AcceptDownloads {
			t.Errorf("AcceptDownloads = %v, want false", contextOpts.AcceptDownloads)
		}
	}
}

// TestStopResetsUserAgents checks that Stop forgets the user agents built for
// the browsers it closes, so a restarted pool builds them from the new launch.
func TestStopResetsUserAgents(t *testing.T) {
	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
	p.userAgents[BrowserChromium] = "built-default"

	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if len(p.userAgents) != 0 {
		t.Errorf("userAgents = %v after Stop, want empty", p.userAgents)
	}
}

// TestBuildLaunchOptions checks the options a launch gets: the egress
// proxy's sink listener as its proxy, with no bypass, when the pool has one,
// with the WebRTC and QUIC flags after the configured args for Chromium and
// the WebRTC proxy-only pref for Firefox; no proxy, flags, or pref when it
// has none, as with a nil URL policy or one allowing private network
// addresses; and the configured options either way, never appended to.
func TestBuildLaunchOptions(t *testing.T) {
	slowMo := 25.0
	configured := &BrowserLaunchOptions{
		Args:           []string{"--disable-gpu"},
		Headless:       playwright.Bool(false),
		SlowMo:         &slowMo,
		ExecutablePath: "/opt/chromium",
		Channel:        "chromium",
	}
	for _, bt := range []BrowserType{BrowserChromium, BrowserFirefox, BrowserWebKit} {
		for _, tc := range []struct {
			name  string
			opts  *BrowserLaunchOptions
			proxy string
		}{
			{name: "sink, configured options", opts: configured, proxy: "http://127.0.0.1:41000"},
			{name: "sink, no options", proxy: "http://127.0.0.1:41000"},
			{name: "no proxy", opts: configured},
			{name: "no proxy, no options"},
		} {
			t.Run(string(bt)+"/"+tc.name, func(t *testing.T) {
				got := buildLaunchOptions(bt, true, tc.opts, tc.proxy)
				switch {
				case tc.proxy == "" && got.Proxy != nil:
					t.Errorf("Proxy = %+v, want none", got.Proxy)
				case tc.proxy != "" && (got.Proxy == nil || got.Proxy.Server != tc.proxy):
					t.Errorf("Proxy = %+v, want server %s", got.Proxy, tc.proxy)
				case tc.proxy != "" && (got.Proxy.Bypass != nil || got.Proxy.Username != nil || got.Proxy.Password != nil):
					t.Errorf("Proxy = %+v, want no bypass and no credentials", got.Proxy)
				}

				// With the proxy, a Chromium launch gets the UDP flags after
				// the configured args and a Firefox launch the pref; with
				// none, neither.
				var wantArgs []string
				if tc.opts != nil {
					wantArgs = append(wantArgs, tc.opts.Args...)
				}
				if tc.proxy != "" && bt == BrowserChromium {
					wantArgs = append(wantArgs, "--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--webrtc-ip-handling-policy=disable_non_proxied_udp", "--disable-quic")
				}
				if !slices.Equal(got.Args, wantArgs) {
					t.Errorf("Args = %q, want %q", got.Args, wantArgs)
				}
				if tc.proxy != "" && bt == BrowserFirefox {
					if len(got.FirefoxUserPrefs) != 1 || got.FirefoxUserPrefs["media.peerconnection.ice.proxy_only"] != true {
						t.Errorf("FirefoxUserPrefs = %v, want media.peerconnection.ice.proxy_only: true", got.FirefoxUserPrefs)
					}
				} else if got.FirefoxUserPrefs != nil {
					t.Errorf("FirefoxUserPrefs = %v, want none", got.FirefoxUserPrefs)
				}
				if len(configured.Args) != 1 || configured.Args[0] != "--disable-gpu" {
					t.Fatalf("configured Args = %q, want them unchanged", configured.Args)
				}

				if tc.opts == nil {
					if got.Headless == nil || !*got.Headless {
						t.Errorf("Headless = %v, want the pool default true", got.Headless)
					}
					if got.SlowMo != nil || got.ExecutablePath != nil {
						t.Errorf("options = %+v, want only the defaults", got)
					}
					// Chromium defaults to full Chromium; the others keep
					// Playwright's default.
					if bt == BrowserChromium {
						if got.Channel == nil || *got.Channel != "chromium" {
							t.Errorf("Channel = %v, want chromium", got.Channel)
						}
					} else if got.Channel != nil {
						t.Errorf("Channel = %q, want none", *got.Channel)
					}
					return
				}
				if got.Headless == nil || *got.Headless {
					t.Errorf("Headless = %v, want the configured false", got.Headless)
				}
				if got.SlowMo == nil || *got.SlowMo != slowMo || got.ExecutablePath == nil || *got.ExecutablePath != "/opt/chromium" || got.Channel == nil || *got.Channel != "chromium" {
					t.Errorf("options = %+v, want the configured slowMo, executable path, and channel", got)
				}
			})
		}
	}

	t.Run("chromium channel", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opts *BrowserLaunchOptions
			want string // "" for no channel
		}{
			{name: "no options", want: "chromium"},
			{name: "options without a channel", opts: &BrowserLaunchOptions{Args: []string{"--disable-gpu"}}, want: "chromium"},
			{name: "headless shell", opts: &BrowserLaunchOptions{Channel: "chromium-headless-shell"}, want: "chromium-headless-shell"},
			{name: "another channel", opts: &BrowserLaunchOptions{Channel: "chrome"}, want: "chrome"},
			{name: "executable path", opts: &BrowserLaunchOptions{ExecutablePath: "/opt/chromium"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := buildLaunchOptions(BrowserChromium, true, tc.opts, "")
				switch {
				case tc.want == "" && got.Channel != nil:
					t.Errorf("Channel = %q, want none", *got.Channel)
				case tc.want != "" && (got.Channel == nil || *got.Channel != tc.want):
					t.Errorf("Channel = %v, want %q", got.Channel, tc.want)
				}
			})
		}
	})

	t.Run("configured args with spare capacity are not appended to", func(t *testing.T) {
		args := make([]string, 1, 8)
		args[0] = "--disable-gpu"
		buildLaunchOptions(BrowserChromium, true, &BrowserLaunchOptions{Args: args}, "http://127.0.0.1:41000")
		if spare := args[:2]; spare[1] != "" {
			t.Errorf("the configured args' backing array was written: %q", spare)
		}
	})

	const (
		sink         = "http://127.0.0.1:41000"
		hideArg      = "--disable-blink-features=AutomationControlled"
		webrtcSwitch = "--force-webrtc-ip-handling-policy=disable_non_proxied_udp"
		webrtcPolicy = "--webrtc-ip-handling-policy=disable_non_proxied_udp"
	)
	for _, tc := range []struct {
		name  string
		proxy string
		want  []string
	}{
		{name: "no proxy", want: []string{"--disable-gpu", hideArg}},
		{name: "sink", proxy: sink, want: []string{"--disable-gpu", hideArg, webrtcSwitch, webrtcPolicy, "--disable-quic"}},
	} {
		t.Run("chromium/hide automation flag, "+tc.name, func(t *testing.T) {
			args := make([]string, 1, 8)
			args[0] = "--disable-gpu"
			got := buildLaunchOptions(BrowserChromium, true, &BrowserLaunchOptions{Args: args, HideAutomationFlag: true}, tc.proxy)
			if !slices.Equal(got.Args, tc.want) {
				t.Errorf("Args = %q, want %q", got.Args, tc.want)
			}
			if spare := args[:2]; spare[0] != "--disable-gpu" || spare[1] != "" {
				t.Errorf("the configured args or their backing array were written: %q", spare)
			}
		})
	}

	t.Run("chromium/hide automation flag, no configured args", func(t *testing.T) {
		got := buildLaunchOptions(BrowserChromium, true, &BrowserLaunchOptions{HideAutomationFlag: true}, "")
		if want := []string{hideArg}; !slices.Equal(got.Args, want) {
			t.Errorf("Args = %q, want %q", got.Args, want)
		}
	})

	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "adds the feature in place",
			args: []string{"--disable-gpu", "--disable-blink-features=Foo", "--mute-audio"},
			want: []string{"--disable-gpu", "--disable-blink-features=Foo,AutomationControlled", "--mute-audio"},
		},
		{
			name: "keeps the name's case",
			args: []string{"--Disable-Blink-Features=Foo,Bar"},
			want: []string{"--Disable-Blink-Features=Foo,Bar,AutomationControlled"},
		},
		{
			name: "already names the feature",
			args: []string{"--disable-blink-features=Foo,AutomationControlled", "--disable-gpu"},
			want: []string{"--disable-blink-features=Foo,AutomationControlled", "--disable-gpu"},
		},
		{
			name: "feature in another case, which Chromium ignores",
			args: []string{"--disable-blink-features=Foo,automationcontrolled"},
			want: []string{"--disable-blink-features=Foo,automationcontrolled,AutomationControlled"},
		},
		{
			name: "one-dash switch, which Chromium ignores",
			args: []string{"-disable-blink-features=Foo"},
			want: []string{"-disable-blink-features=Foo", hideArg},
		},
		{
			name: "switch with no value",
			args: []string{"--disable-blink-features"},
			want: []string{hideArg},
		},
		{
			name: "switch with an empty value",
			args: []string{"--disable-blink-features="},
			want: []string{hideArg},
		},
		{
			name: "only the last of repeated switches, the one Chromium reads",
			args: []string{"--disable-blink-features=Foo", "--disable-blink-features=Bar"},
			want: []string{"--disable-blink-features=Foo", "--disable-blink-features=Bar,AutomationControlled"},
		},
		{
			name: "another switch naming blink features",
			args: []string{"--enable-blink-features=Foo"},
			want: []string{"--enable-blink-features=Foo", hideArg},
		},
	} {
		t.Run("chromium/hide automation flag merges into an existing disable-blink-features switch, "+tc.name, func(t *testing.T) {
			configured := slices.Clone(tc.args)
			got := buildLaunchOptions(BrowserChromium, true, &BrowserLaunchOptions{Args: configured, HideAutomationFlag: true}, sink)
			want := slices.Concat(tc.want, chromiumProxyOnlyArgs)
			if !slices.Equal(got.Args, want) {
				t.Errorf("Args = %q, want %q", got.Args, want)
			}
			if !slices.Equal(configured, tc.args) {
				t.Errorf("configured Args = %q, want them unchanged %q", configured, tc.args)
			}
		})
	}

	// Firefox and WebKit have no switch for the automation flag: the setting
	// leaves their launch as it is without it.
	for _, bt := range []BrowserType{BrowserFirefox, BrowserWebKit} {
		for _, proxy := range []string{"", sink} {
			t.Run(string(bt)+"/hide automation flag changes nothing, proxy "+proxy, func(t *testing.T) {
				hidden := *configured
				hidden.HideAutomationFlag = true
				got := buildLaunchOptions(bt, true, &hidden, proxy)
				want := buildLaunchOptions(bt, true, configured, proxy)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("options = %+v, want the same as without the setting, %+v", got, want)
				}
			})
		}
	}
}

// TestHidesAutomationFlag checks which launch arguments hide the automation
// flag: a --disable-blink-features switch with two dashes, its name in any
// case, whose value names AutomationControlled in exactly that case, alone or
// among other features. Measured, Chromium ignores the other forms.
func TestHidesAutomationFlag(t *testing.T) {
	for _, tc := range []struct {
		arg  string
		want bool
	}{
		{"--disable-blink-features=AutomationControlled", true},
		{"--DISABLE-BLINK-FEATURES=AutomationControlled", true},
		{"-disable-blink-features=AutomationControlled", false},
		{"/disable-blink-features=AutomationControlled", false},
		{"--disable-blink-features=automationcontrolled", false},
		{"--disable-blink-features=Foo, AutomationControlled ,Bar", true},
		{" --disable-blink-features=AutomationControlled", false},
		{"--disable-blink-features=Foo", false},
		{"--disable-blink-features=AutomationControlledX", false},
		{"--disable-blink-features", false},
		{"--disable-features=AutomationControlled", false},
		{"--enable-blink-features=AutomationControlled", false},
		{"disable-blink-features=AutomationControlled", false},
		{"AutomationControlled", false},
	} {
		if got := HidesAutomationFlag(tc.arg); got != tc.want {
			t.Errorf("HidesAutomationFlag(%q) = %v, want %v", tc.arg, got, tc.want)
		}
	}
}

// TestContextOptionsProxy checks that a context's proxy reaches its
// Playwright options, with no bypass.
func TestContextOptionsProxy(t *testing.T) {
	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
	_, opts, err := p.prepareContext(zeroKey(BrowserChromium), ContextOptions{Proxy: "http://127.0.0.1:42000"}, nil)
	if err != nil {
		t.Fatalf("prepareContext: %v", err)
	}
	if opts.Proxy == nil || opts.Proxy.Server != "http://127.0.0.1:42000" || opts.Proxy.Bypass != nil {
		t.Errorf("Proxy = %+v, want server http://127.0.0.1:42000 and no bypass", opts.Proxy)
	}
	_, opts, err = p.prepareContext(zeroKey(BrowserChromium), ContextOptions{}, nil)
	if err != nil {
		t.Fatalf("prepareContext: %v", err)
	}
	if opts.Proxy != nil {
		t.Errorf("Proxy = %+v with no context proxy, want none", opts.Proxy)
	}
}

// TestNewContextAbandoned checks that NewContext returns ctx's error once ctx
// ends, whichever step is waiting, and that a context arriving after the
// caller gave up is closed and never tracked.
func TestNewContextAbandoned(t *testing.T) {
	const deadline = 500 * time.Millisecond

	newPool := func(b playwright.Browser) *browserPool {
		p := NewBrowserPool().(*browserPool)
		p.running = true
		p.browsers[zeroKey(BrowserChromium)] = b
		p.stats[BrowserChromium] = &BrowserStats{Running: true}
		return p
	}

	// callWithDeadline calls NewContext with a deadline and checks that it
	// returns the deadline error within one second.
	callWithDeadline := func(t *testing.T, p *browserPool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		start := time.Now()
		c, err := p.NewContext(ctx, BrowserChromium, ContextOptions{})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("NewContext returned after %v, want within one second", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("NewContext error = %v, want %v", err, context.DeadlineExceeded)
		}
		if c != nil {
			t.Errorf("NewContext returned context %v, want nil", c)
		}
	}

	// waitClosed waits for the abandoned creation to close bc in the background.
	waitClosed := func(t *testing.T, bc *fakeBrowserContext) {
		t.Helper()
		for start := time.Now(); !bc.isClosed(); time.Sleep(10 * time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatal("context that arrived after the deadline was left open")
			}
		}
	}

	// assertUntracked checks that the pool tracks no context and counts none.
	assertUntracked := func(t *testing.T, p *browserPool) {
		t.Helper()
		p.mu.RLock()
		tracked := len(p.contextKeys)
		p.mu.RUnlock()
		if tracked != 0 {
			t.Errorf("contextKeys has %d entries, want 0", tracked)
		}
		stats := p.Stats().Browsers[BrowserChromium]
		if stats.ActiveContexts != 0 || stats.TotalCreated != 0 {
			t.Errorf("stats = %+v, want no contexts counted", stats)
		}
	}

	t.Run("creation blocks", func(t *testing.T) {
		fb := &fakeBrowser{started: make(chan struct{}), release: make(chan struct{}), ctx: &fakeBrowserContext{}}
		p := newPool(fb)
		defer close(fb.release)
		callWithDeadline(t, p)
	})

	t.Run("lock held", func(t *testing.T) {
		bc := &fakeBrowserContext{}
		p := newPool(&readyBrowser{ctx: bc})
		// Hold the pool lock, as Stop does while it closes a browser that
		// does not answer.
		p.mu.Lock()
		callWithDeadline(t, p)
		p.mu.Unlock()

		// Once the lock frees, the abandoned creation gets its context and
		// closes it.
		waitClosed(t, bc)
		assertUntracked(t, p)
	})

	t.Run("late context is closed", func(t *testing.T) {
		fb := &fakeBrowser{started: make(chan struct{}), release: make(chan struct{}), ctx: &fakeBrowserContext{}}
		p := newPool(fb)
		callWithDeadline(t, p)

		close(fb.release)
		waitClosed(t, fb.ctx)
		assertUntracked(t, p)
	})

	t.Run("done closes after the late context", func(t *testing.T) {
		// The session manager holds the creation's slot until Done closes,
		// so Done must stay open while the creation runs and close only
		// once the late context is closed.
		fb := &fakeBrowser{started: make(chan struct{}), release: make(chan struct{}), ctx: &fakeBrowserContext{}}
		p := newPool(fb)
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		_, err := p.NewContext(ctx, BrowserChromium, ContextOptions{})
		var abandoned *AbandonedError
		if !errors.As(err, &abandoned) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("NewContext error = %v, want an *AbandonedError wrapping %v", err, context.DeadlineExceeded)
		}
		select {
		case <-abandoned.Done:
			t.Fatal("Done closed while the creation still waits on the browser")
		case <-time.After(50 * time.Millisecond):
		}

		close(fb.release)
		select {
		case <-abandoned.Done:
		case <-time.After(5 * time.Second):
			t.Fatal("Done did not close after the creation ended")
		}
		if !fb.ctx.isClosed() {
			t.Error("Done closed before the late context was closed")
		}
		assertUntracked(t, p)
	})

	t.Run("expired on entry", func(t *testing.T) {
		// A ctx that ended before the call starts no creation, so there is
		// nothing to wait for.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		p := newPool(&readyBrowser{ctx: &fakeBrowserContext{}})
		_, err := p.NewContext(ctx, BrowserChromium, ContextOptions{})
		var abandoned *AbandonedError
		if !errors.Is(err, context.Canceled) || errors.As(err, &abandoned) {
			t.Errorf("NewContext error = %v, want %v and no *AbandonedError", err, context.Canceled)
		}
	})

	t.Run("storage state blocks", func(t *testing.T) {
		release := make(chan struct{})
		bc := &storageBrowserContext{onLoad: func() error {
			<-release
			return nil
		}}
		p := newPool(&readyBrowser{ctx: bc})
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		start := time.Now()
		c, err := p.NewContext(ctx, BrowserChromium, ContextOptions{StorageStatePath: "profile.json"})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("NewContext returned after %v, want within one second", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) || c != nil {
			t.Errorf("NewContext = %v, %v; want nil, %v", c, err, context.DeadlineExceeded)
		}

		// Once the profile loads, the abandoned creation closes the context.
		close(release)
		waitClosed(t, &bc.fakeBrowserContext)
		assertUntracked(t, p)
	})
}

// TestCreationHandshake checks that a creation's context goes to exactly one
// owner: once tracked, the caller can no longer abandon it, and once
// abandoned, the worker can no longer track it.
func TestCreationHandshake(t *testing.T) {
	t.Run("tracked first", func(t *testing.T) {
		c := &creation{}
		if !c.track() {
			t.Fatal("track() = false on a fresh creation, want true")
		}
		if c.abandon() {
			t.Error("abandon() = true after track(), want false: the caller must take the tracked context")
		}
	})

	t.Run("abandoned first", func(t *testing.T) {
		c := &creation{}
		if !c.abandon() {
			t.Fatal("abandon() = false on a fresh creation, want true")
		}
		if c.track() {
			t.Error("track() = true after abandon(), want false: the worker must close the context")
		}
	})
}

// lostRecorder is a ContextsLostHandler that records each call and reports
// the contexts in drop as dropped.
type lostRecorder struct {
	mu    sync.Mutex
	calls map[BrowserType][]playwright.BrowserContext
	drop  map[playwright.BrowserContext]bool
}

func (r *lostRecorder) handle(browserType BrowserType, lost []playwright.BrowserContext) []playwright.BrowserContext {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.calls == nil {
		r.calls = make(map[BrowserType][]playwright.BrowserContext)
	}
	r.calls[browserType] = append(r.calls[browserType], lost...)
	var dropped []playwright.BrowserContext
	for _, c := range lost {
		if r.drop[c] {
			dropped = append(dropped, c)
		}
	}
	return dropped
}

func (r *lostRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// TestLateDisconnectIgnored checks that a disconnect from a browser the pool
// has already replaced changes nothing, and that the current browser's
// disconnect removes its engine and only its contexts.
func TestLateDisconnectIgnored(t *testing.T) {
	old := &readyBrowser{}
	current := &readyBrowser{}
	firefox := &readyBrowser{}
	chromiumCtx := &fakeBrowserContext{}
	inFlightCtx := &fakeBrowserContext{}
	firefoxCtx := &fakeBrowserContext{}

	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = current
	p.browsers[zeroKey(BrowserFirefox)] = firefox
	p.userAgents[BrowserChromium] = "built-default"
	p.contextKeys[chromiumCtx] = zeroKey(BrowserChromium)
	p.contextKeys[inFlightCtx] = zeroKey(BrowserChromium)
	p.contextKeys[firefoxCtx] = zeroKey(BrowserFirefox)
	p.stats[BrowserChromium] = &BrowserStats{Running: true, ActiveContexts: 2, TotalCreated: 2}
	p.stats[BrowserFirefox] = &BrowserStats{Running: true, ActiveContexts: 1, TotalCreated: 1}
	p.publishEnginesLocked()
	// The handler drops a session for chromiumCtx; inFlightCtx stands for a
	// creation not yet in the manager's map.
	rec := &lostRecorder{drop: map[playwright.BrowserContext]bool{chromiumCtx: true}}
	p.SetContextsLostHandler(rec.handle)

	t.Run("replaced browser", func(t *testing.T) {
		p.disconnected(zeroKey(BrowserChromium), old)
		p.background.Wait()

		if p.browsers[zeroKey(BrowserChromium)] != current {
			t.Error("a late disconnect removed the current Chromium browser")
		}
		if len(p.contextKeys) != 3 {
			t.Errorf("contextKeys has %d entries, want 3", len(p.contextKeys))
		}
		if rec.count() != 0 {
			t.Errorf("lost handler called %d times, want none", rec.count())
		}
	})

	t.Run("tracking is cleared", func(t *testing.T) {
		p.disconnected(zeroKey(BrowserChromium), current)
		p.background.Wait()

		if _, ok := p.browsers[zeroKey(BrowserChromium)]; ok {
			t.Error("lost Chromium engine is still in the pool")
		}
		if _, ok := p.userAgents[BrowserChromium]; ok {
			t.Error("lost engine's user agent is still cached")
		}
		if p.browsers[zeroKey(BrowserFirefox)] != firefox {
			t.Error("Firefox engine was removed with Chromium")
		}
		if _, ok := p.contextKeys[chromiumCtx]; ok {
			t.Error("lost context is still tracked")
		}
		if _, ok := p.contextKeys[firefoxCtx]; !ok {
			t.Error("Firefox context is no longer tracked")
		}
		if chromiumCtx.isClosed() {
			t.Error("lost context was closed; it went with its engine")
		}
		stats := p.Stats().Browsers
		if got := stats[BrowserChromium]; got.Running || got.ActiveContexts != 0 {
			t.Errorf("Chromium stats = %+v, want not running with no active contexts", got)
		}
		if got := stats[BrowserFirefox].ActiveContexts; got != 1 {
			t.Errorf("Firefox ActiveContexts = %d, want 1", got)
		}
		if got := rec.calls[BrowserChromium]; len(got) != 2 {
			t.Errorf("lost handler got %v for Chromium, want its two contexts", got)
		}
		if _, ok := p.contextKeys[inFlightCtx]; ok {
			t.Error("lost in-flight context is still tracked")
		}
		// A context the handler dropped a session for is forgotten; one it
		// did not is reported once, to the creation that holds it.
		if err := p.CheckContext(chromiumCtx); err != nil {
			t.Errorf("CheckContext(dropped) = %v, want nil", err)
		}
		if err := p.CheckContext(inFlightCtx); !errors.Is(err, ErrEngineLost) {
			t.Errorf("CheckContext(in flight) = %v, want %v", err, ErrEngineLost)
		}
		if err := p.CheckContext(inFlightCtx); err != nil {
			t.Errorf("second CheckContext(in flight) = %v, want nil: the loss is reported once", err)
		}
		if err := p.CheckContext(firefoxCtx); err != nil {
			t.Errorf("CheckContext(firefox) = %v, want nil", err)
		}
		if _, ok := p.Engines()[BrowserChromium]; ok {
			t.Error("Engines() still reports the lost engine")
		}
	})
}

// closeHookBrowser is a playwright.Browser whose Close runs onClose first, as
// Playwright delivers the disconnect event during Close.
type closeHookBrowser struct {
	readyBrowser
	onClose func()
}

func (b *closeHookBrowser) Close(...playwright.BrowserCloseOptions) error {
	b.onClose()
	return nil
}

// TestStopWithDisconnect checks that Stop completes when the browser it closes
// fires its disconnect event while Stop holds the pool lock, and that the
// event reports no lost engine.
func TestStopWithDisconnect(t *testing.T) {
	p := NewBrowserPool().(*browserPool)
	b := &closeHookBrowser{}
	b.onClose = func() { p.disconnected(zeroKey(BrowserChromium), b) }
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = b
	bc := &fakeBrowserContext{}
	p.contextKeys[bc] = zeroKey(BrowserChromium)
	p.stats[BrowserChromium] = &BrowserStats{Running: true, ActiveContexts: 1, TotalCreated: 1}
	rec := &lostRecorder{}
	p.SetContextsLostHandler(rec.handle)

	stopped := make(chan error, 1)
	go func() { stopped <- p.Stop(context.Background()) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop deadlocked on a disconnect event")
	}

	done := make(chan struct{})
	go func() { p.background.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("disconnect handling did not finish")
	}
	if rec.count() != 0 {
		t.Errorf("lost handler called %d times during Stop, want none", rec.count())
	}
}

// controlBrowser is a playwright.Browser whose NewContext answers through
// answer, told whether the call is a probe: the pool's probe passes no
// options, while createContext always passes them.
type controlBrowser struct {
	playwright.Browser
	answer func(probe bool) (playwright.BrowserContext, error)

	mu     sync.Mutex
	probes int
}

func (b *controlBrowser) NewContext(opts ...playwright.BrowserNewContextOptions) (playwright.BrowserContext, error) {
	probe := len(opts) == 0
	if probe {
		b.mu.Lock()
		b.probes++
		b.mu.Unlock()
	}
	return b.answer(probe)
}

func (b *controlBrowser) Close(...playwright.BrowserCloseOptions) error { return nil }

func (b *controlBrowser) IsConnected() bool { return true }

func (b *controlBrowser) probeCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.probes
}

// fakeClock is a settable clock for the pool's now and afterFunc.
type fakeClock struct {
	mu     sync.Mutex
	t      time.Time
	timers []*fakeTimer
}

// fakeTimer is a function afterFunc scheduled on a fakeClock.
type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// afterFunc schedules f to run once advance reaches d from now.
func (c *fakeClock) afterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &fakeTimer{at: c.t.Add(d), f: f}
	c.timers = append(c.timers, timer)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		wasPending := !timer.stopped
		timer.stopped = true
		return wasPending
	}
}

// advance moves the clock forward by d and runs, in order and without the
// clock's lock, every timer that has come due.
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	var due []*fakeTimer
	pending := c.timers[:0]
	for _, timer := range c.timers {
		switch {
		case timer.stopped:
		case !timer.at.After(c.t):
			timer.stopped = true
			due = append(due, timer)
		default:
			pending = append(pending, timer)
		}
	}
	c.timers = pending
	c.mu.Unlock()
	for _, timer := range due {
		timer.f()
	}
}

// TestUnresponsiveEngine checks the probe that follows an abandoned context
// creation that went unanswered for probeTimeout: a failed probe marks the
// engine and NewContext then fails at once without probing, a probe that
// answers leaves it unmarked, concurrent abandoned creations share one
// probe, and while the engine is marked the pool reprobes it on a timer, with
// one probe creation outstanding at most, until a probe answers, the engine
// is lost, or the pool stops.
func TestUnresponsiveEngine(t *testing.T) {
	const deadline = 50 * time.Millisecond

	// hang returns a channel that never answers until the test ends.
	hang := func(t *testing.T) chan struct{} {
		ch := make(chan struct{})
		t.Cleanup(func() { close(ch) })
		return ch
	}

	newPool := func(t *testing.T, b playwright.Browser) (*browserPool, *fakeClock) {
		p := NewBrowserPool().(*browserPool)
		// Stopping the pool ends its reprobes; a test that stopped it
		// already gets ErrPoolNotRunning.
		t.Cleanup(func() { _ = p.Stop(context.Background()) })
		p.running = true
		p.browsers[zeroKey(BrowserChromium)] = b
		p.stats[BrowserChromium] = &BrowserStats{Running: true}
		p.publishEnginesLocked()
		p.probeTimeout = 100 * time.Millisecond
		clock := &fakeClock{t: time.Unix(1_000_000, 0)}
		p.now = clock.now
		return p, clock
	}

	// abandon calls NewContext with a short deadline, expects the deadline
	// error, and waits for the probe it starts to finish.
	abandon := func(t *testing.T, p *browserPool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("NewContext error = %v, want %v", err, context.DeadlineExceeded)
		}
		p.background.Wait()
	}

	// abandonUntilMarked abandons a creation as abandon does, but waits for
	// the mark rather than for the pool's goroutines: with a short
	// reprobeInterval a reprobe can start while it waits, and a WaitGroup
	// must not gain work during a Wait that may be returning.
	abandonUntilMarked := func(t *testing.T, p *browserPool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("NewContext error = %v, want %v", err, context.DeadlineExceeded)
		}
		for start := time.Now(); p.Engines()[BrowserChromium] != EngineUnresponsive; time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatal("the engine was not marked unresponsive")
			}
		}
	}

	t.Run("short deadline starts no probe", func(t *testing.T) {
		// The creation outlives its caller's 1 ms deadline but answers well
		// within probeTimeout.
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			time.Sleep(20 * time.Millisecond)
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)

		for range 20 {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{}); !errors.Is(err, context.DeadlineExceeded) {
				cancel()
				t.Fatalf("NewContext error = %v, want %v", err, context.DeadlineExceeded)
			}
			cancel()
		}
		p.background.Wait()
		if got := b.probeCount(); got != 0 {
			t.Errorf("probes = %d, want 0 for creations that answered within probeTimeout", got)
		}
		if got := p.Engines()[BrowserChromium]; got != EngineOK {
			t.Errorf("engine status = %q, want %q", got, EngineOK)
		}
	})

	t.Run("marks engine", func(t *testing.T) {
		release := hang(t)
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			<-release
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)

		abandon(t, p)
		if got := p.Engines()[BrowserChromium]; got != EngineUnresponsive {
			t.Fatalf("engine status = %q, want %q", got, EngineUnresponsive)
		}
		if got := b.probeCount(); got != 1 {
			t.Errorf("probes = %d, want 1", got)
		}

		// The fake never answers, so a NewContext that waited on it would hit
		// the bound; it is loose so a loaded runner under -race does not flake.
		start := time.Now()
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{})
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("NewContext on an unresponsive engine took %v, want it refused at once", elapsed)
		}
		var ue *EngineUnresponsiveError
		if !errors.As(err, &ue) || !errors.Is(err, ErrEngineUnresponsive) || c != nil {
			t.Fatalf("NewContext = %v, %v; want nil, an EngineUnresponsiveError", c, err)
		}
		if want := "the chromium engine is not responding"; err.Error() != want {
			t.Errorf("error = %q, want %q", err.Error(), want)
		}
	})

	t.Run("deadline past probeTimeout marks engine", func(t *testing.T) {
		// A caller that waited longer than probeTimeout has already seen
		// the creation go unanswered that long, so the probe starts at once.
		release := hang(t)
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			<-release
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)

		ctx, cancel := context.WithTimeout(context.Background(), p.probeTimeout+50*time.Millisecond)
		defer cancel()
		if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("NewContext error = %v, want %v", err, context.DeadlineExceeded)
		}
		p.background.Wait()
		if got := p.Engines()[BrowserChromium]; got != EngineUnresponsive {
			t.Errorf("engine status = %q, want %q", got, EngineUnresponsive)
		}
		if got := b.probeCount(); got != 1 {
			t.Errorf("probes = %d, want 1", got)
		}
	})

	// failFast answers every probe at once with an error and every other
	// creation by hanging until the test ends.
	failFast := func(t *testing.T) *controlBrowser {
		release := hang(t)
		return &controlBrowser{answer: func(probe bool) (playwright.BrowserContext, error) {
			if probe {
				return nil, errors.New("probe refused")
			}
			<-release
			return &fakeBrowserContext{}, nil
		}}
	}

	// waitFor polls cond until it holds, failing the test after five seconds.
	waitFor := func(t *testing.T, what string, cond func() bool) {
		t.Helper()
		for start := time.Now(); !cond(); time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}

	t.Run("refusal starts no probe", func(t *testing.T) {
		b := failFast(t)
		p, _ := newPool(t, b)

		abandon(t, p)
		if got := p.Engines()[BrowserChromium]; got != EngineUnresponsive {
			t.Fatalf("engine status = %q, want %q", got, EngineUnresponsive)
		}
		for range 5 {
			start := time.Now()
			if _, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{}); !errors.Is(err, ErrEngineUnresponsive) {
				t.Fatalf("NewContext error = %v, want %v", err, ErrEngineUnresponsive)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("NewContext on an unresponsive engine took %v, want it refused at once", elapsed)
			}
		}
		// A creation abandoned on the marked engine starts none either.
		p.probeAfterAbandon(zeroKey(BrowserChromium))
		p.background.Wait()
		if got := b.probeCount(); got != 1 {
			t.Errorf("probes = %d after refused creations, want 1: only the first probe", got)
		}
	})

	t.Run("timed reprobe clears the mark", func(t *testing.T) {
		// Every call hangs until the engine starts answering; after that each
		// answers at once.
		var mu sync.Mutex
		answering := make(chan struct{})
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			<-answering
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)
		p.reprobeInterval = 50 * time.Millisecond
		started := false
		t.Cleanup(func() {
			mu.Lock()
			defer mu.Unlock()
			if !started {
				close(answering)
			}
		})

		abandonUntilMarked(t, p)
		if got := p.Engines()[BrowserChromium]; got != EngineUnresponsive {
			t.Fatalf("engine status = %q, want %q", got, EngineUnresponsive)
		}
		mu.Lock()
		started = true
		close(answering)
		mu.Unlock()

		// No NewContext call from here on: only the pool's reprobe can
		// clear the mark.
		waitFor(t, "the reprobe to clear the mark", func() bool { return p.Engines()[BrowserChromium] == EngineOK })
		if got := p.ProbeFailures(); len(got) != 0 {
			t.Errorf("ProbeFailures() = %v after recovery, want none", got)
		}
		if got := b.probeCount(); got < 2 {
			t.Errorf("probes = %d, want the first probe and at least one reprobe", got)
		}
	})

	t.Run("one outstanding probe", func(t *testing.T) {
		release := hang(t)
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			<-release
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)
		p.reprobeInterval = 10 * time.Millisecond

		abandonUntilMarked(t, p)
		// The first probe and five reprobes.
		waitFor(t, "a streak of six", func() bool { return p.ProbeFailures()[BrowserChromium].Streak >= 6 })
		if err := p.Stop(context.Background()); err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
		if got := b.probeCount(); got != 1 {
			t.Errorf("probe creations = %d, want 1: a reprobe that finds one outstanding makes no call", got)
		}
	})

	t.Run("streak is reported", func(t *testing.T) {
		b := failFast(t)
		p, clock := newPool(t, b)
		p.reprobeInterval = time.Hour
		firstFailure := clock.now()

		abandon(t, p)
		clock.advance(time.Minute)
		want := map[BrowserType]ProbeFailure{BrowserChromium: {Streak: 1, Since: firstFailure}}
		if got := p.ProbeFailures(); !reflect.DeepEqual(got, want) {
			t.Fatalf("ProbeFailures() = %v, want %v", got, want)
		}

		// A reprobe that fails extends the streak and keeps its start.
		p.mu.Lock()
		h := p.health[b]
		p.mu.Unlock()
		p.reprobe(zeroKey(BrowserChromium), b, h)
		p.background.Wait()
		want[BrowserChromium] = ProbeFailure{Streak: 2, Since: firstFailure}
		if got := p.ProbeFailures(); !reflect.DeepEqual(got, want) {
			t.Errorf("ProbeFailures() after a failed reprobe = %v, want %v", got, want)
		}
	})

	t.Run("stop and loss end the reprobes", func(t *testing.T) {
		for _, end := range []struct {
			name string
			do   func(p *browserPool, b playwright.Browser)
		}{
			{"stop", func(p *browserPool, _ playwright.Browser) { _ = p.Stop(context.Background()) }},
			{"engine lost", func(p *browserPool, b playwright.Browser) { p.engineLost(zeroKey(BrowserChromium), b) }},
		} {
			t.Run(end.name, func(t *testing.T) {
				b := failFast(t)
				p, _ := newPool(t, b)
				p.reprobeInterval = 10 * time.Millisecond

				abandonUntilMarked(t, p)
				waitFor(t, "a reprobe", func() bool { return b.probeCount() >= 2 })
				end.do(p, b)
				// A probe already running may still finish its call. Once
				// the engine is gone no probe can start, so this Wait gains
				// no work while it runs.
				p.background.Wait()
				before := b.probeCount()
				time.Sleep(10 * p.reprobeInterval)
				if got := b.probeCount(); got != before {
					t.Errorf("probes = %d after %s, want %d: no probe runs afterwards", got, end.name, before)
				}
				if got := p.ProbeFailures(); len(got) != 0 {
					t.Errorf("ProbeFailures() = %v after %s, want none", got, end.name)
				}
				p.mu.Lock()
				_, kept := p.health[b]
				p.mu.Unlock()
				if kept {
					t.Errorf("the engine's probe state is kept after %s", end.name)
				}
			})
		}
	})

	t.Run("answer does not wait on the pool lock", func(t *testing.T) {
		// Stop holds the pool lock while it closes browsers; a probe of
		// this engine that answers meanwhile still passes.
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)
		p.mu.Lock()
		h := p.healthLocked(b)
		probed := make(chan error, 1)
		go func() { probed <- p.probeContext(zeroKey(BrowserChromium), b, h) }()
		var err error
		select {
		case err = <-probed:
		case <-time.After(5 * time.Second):
			p.mu.Unlock()
			t.Fatal("the probe waited on the pool lock")
		}
		p.mu.Unlock()
		if err != nil {
			t.Errorf("probeContext with the pool lock held = %v, want nil: the engine answered", err)
		}
	})

	t.Run("probe succeeds", func(t *testing.T) {
		release := hang(t)
		var mu sync.Mutex
		slow := true
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			mu.Lock()
			first := slow
			slow = false
			mu.Unlock()
			if first {
				<-release
			}
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)

		abandon(t, p)
		if got := b.probeCount(); got != 1 {
			t.Errorf("probes = %d, want 1", got)
		}
		if got := p.Engines()[BrowserChromium]; got != EngineOK {
			t.Errorf("engine status = %q, want %q", got, EngineOK)
		}
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{})
		if err != nil || c == nil {
			t.Errorf("NewContext after the probe answered = %v, %v; want a context", c, err)
		}
	})

	t.Run("single probe", func(t *testing.T) {
		release := hang(t)
		b := &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			<-release
			return &fakeBrowserContext{}, nil
		}}
		p, _ := newPool(t, b)

		var wg sync.WaitGroup
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), deadline)
				defer cancel()
				if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{}); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("NewContext error = %v, want %v", err, context.DeadlineExceeded)
				}
			}()
		}
		wg.Wait()
		p.background.Wait()
		if got := b.probeCount(); got != 1 {
			t.Errorf("probes = %d, want 1 for ten abandoned creations", got)
		}
	})

	t.Run("success clears mark", func(t *testing.T) {
		// The engine is marked while a creation on it is already past the
		// check; that creation succeeding clears the mark.
		var p *browserPool
		var b *controlBrowser
		b = &controlBrowser{answer: func(bool) (playwright.BrowserContext, error) {
			p.mu.Lock()
			p.probeFailedLocked(zeroKey(BrowserChromium), b, p.healthLocked(b), errors.New("probe failed"))
			p.mu.Unlock()
			return &fakeBrowserContext{}, nil
		}}
		p, _ = newPool(t, b)
		if c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{}); err != nil || c == nil {
			t.Fatalf("NewContext = %v, %v; want a context", c, err)
		}
		if got := p.Engines()[BrowserChromium]; got != EngineOK {
			t.Errorf("engine status after a successful creation = %q, want %q", got, EngineOK)
		}
		p.mu.Lock()
		pending := p.health[b].reprobe
		p.mu.Unlock()
		if pending != nil {
			t.Error("a reprobe is still scheduled after the mark cleared")
		}
	})

	// markOwner starts a probe of owner's Chromium engine, b, whose probes
	// fail, and waits until it is marked unresponsive.
	markOwner := func(t *testing.T, p *browserPool, owner EngineOwner, browserType BrowserType, b *ownerBrowser) {
		t.Helper()
		ownerProbeFails(b)
		p.probeAfterAbandon(engineKey{browserType: browserType, owner: owner})
		waitFor(t, "the engine to be marked", func() bool {
			p.mu.RLock()
			defer p.mu.RUnlock()
			return p.health[b].unresponsive()
		})
	}

	t.Run("per owner", func(t *testing.T) {
		p, _, _ := newOwnerPool(t)
		p.reprobeInterval = 20 * time.Millisecond
		a := mustContext(t, p, BrowserChromium, alice)
		bb := mustContext(t, p, BrowserChromium, bob)
		aliceBrowser, bobBrowser := browserOf(t, a), browserOf(t, bb)

		markOwner(t, p, alice, BrowserChromium, aliceBrowser)
		start := time.Now()
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{Owner: alice})
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("alice's NewContext took %v, want it refused at once", elapsed)
		}
		var ue *EngineUnresponsiveError
		if !errors.As(err, &ue) || !ue.Owned || ue.Pending || c != nil {
			t.Fatalf("alice's NewContext = %v, %v; want an owned EngineUnresponsiveError, not pending", c, err)
		}

		// While alice's engine is unresponsive, the pool probes bob's too,
		// and it answers.
		waitFor(t, "bob's engine to be probed", func() bool { return bobBrowser.probeCount() >= 1 })
		if c := mustContext(t, p, BrowserChromium, bob); browserOf(t, c) != bobBrowser {
			t.Error("bob's context did not come from his engine")
		}
		if got := p.Engines()[BrowserChromium]; got != EngineOK {
			t.Errorf("Engines()[chromium] = %q, want %q: one owner's engine is unresponsive", got, EngineOK)
		}
		if got := p.ProbeFailures(); len(got) != 0 {
			t.Errorf("ProbeFailures() = %v, want none", got)
		}
	})

	t.Run("every engine", func(t *testing.T) {
		t.Run("two owners, one a launch that never returned", func(t *testing.T) {
			p, l, clock := newOwnerPool(t)
			p.probeTimeout = 50 * time.Millisecond
			p.reprobeInterval = time.Hour
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			// Bob's launch, the second, never returns until the test ends.
			l.gate = func(n int) error {
				if n == 2 {
					<-release
				}
				return nil
			}
			aliceKey := engineKey{browserType: BrowserChromium, owner: alice}
			aliceBrowser := browserOf(t, mustContext(t, p, BrowserChromium, alice))
			markOwner(t, p, alice, BrowserChromium, aliceBrowser)
			// Two failed reprobes make alice's streak 3.
			for streak := 2; streak <= 3; streak++ {
				p.mu.Lock()
				h := p.health[aliceBrowser]
				p.mu.Unlock()
				p.reprobe(aliceKey, aliceBrowser, h)
				waitFor(t, "a failed reprobe", func() bool {
					p.mu.RLock()
					defer p.mu.RUnlock()
					return h.streak == streak
				})
			}
			if got := p.Engines()[BrowserChromium]; got != EngineOK {
				t.Fatalf("Engines()[chromium] = %q with one owner's engine unresponsive, want %q", got, EngineOK)
			}

			clock.advance(time.Minute)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()
			if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: bob}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("bob's NewContext = %v, want %v", err, context.DeadlineExceeded)
			}
			waitFor(t, "the type to be unresponsive", func() bool { return p.Engines()[BrowserChromium] == EngineUnresponsive })
			want := ProbeFailure{Streak: 1, Since: clock.now()}
			if got := p.ProbeFailures()[BrowserChromium]; got != want {
				t.Errorf("ProbeFailures()[chromium] = %+v, want %+v: the smallest streak and the latest first failure", got, want)
			}
			// Bob has no browser yet, so closing his sessions replaces
			// nothing: the refusal is pending.
			var ue *EngineUnresponsiveError
			if _, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{Owner: bob}); !errors.As(err, &ue) || !ue.Pending {
				t.Errorf("bob's next NewContext = %v, want a pending %v at once", err, ErrEngineUnresponsive)
			}
		})

		t.Run("one owner's two engines", func(t *testing.T) {
			p, _, _ := newOwnerPool(t)
			p.reprobeInterval = time.Hour
			markOwner(t, p, alice, BrowserChromium, browserOf(t, mustContext(t, p, BrowserChromium, alice)))
			markOwner(t, p, alice, BrowserFirefox, browserOf(t, mustContext(t, p, BrowserFirefox, alice)))
			want := map[BrowserType]EngineStatus{BrowserChromium: EngineOK, BrowserFirefox: EngineOK}
			if got := p.Engines(); !reflect.DeepEqual(got, want) {
				t.Errorf("Engines() = %v, want %v", got, want)
			}
			if got := p.ProbeFailures(); len(got) != 0 {
				t.Errorf("ProbeFailures() = %v, want none", got)
			}
		})
	})
}

// TestStatusDuringLaunch checks that CheckContext and Engines answer while the
// pool lock is held, as Stop holds it while it closes browsers, so neither the
// session manager's lock nor /health waits on the pool.
func TestStatusDuringLaunch(t *testing.T) {
	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
	p.publishEnginesLocked()

	// Hold the pool lock as Stop does while it closes browsers.
	p.mu.Lock()
	defer p.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = p.CheckContext(&fakeBrowserContext{})
		if got := p.Engines()[BrowserChromium]; got != EngineOK {
			t.Errorf("Engines()[chromium] = %q, want %q", got, EngineOK)
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("CheckContext or Engines waited on the pool lock")
	}
}

// TestCloseRacingDisconnect checks that a context closed around its engine's
// disconnect leaves no lost entry behind, whichever runs first.
func TestCloseRacingDisconnect(t *testing.T) {
	setup := func() (*browserPool, *readyBrowser, *fakeBrowserContext) {
		b := &readyBrowser{}
		bc := &fakeBrowserContext{}
		p := NewBrowserPool().(*browserPool)
		p.running = true
		p.browsers[zeroKey(BrowserChromium)] = b
		p.contextKeys[bc] = zeroKey(BrowserChromium)
		p.stats[BrowserChromium] = &BrowserStats{Running: true, ActiveContexts: 1, TotalCreated: 1}
		// The manager has already removed the session, so it drops nothing.
		p.SetContextsLostHandler((&lostRecorder{}).handle)
		return p, b, bc
	}
	assertClean := func(t *testing.T, p *browserPool) {
		t.Helper()
		p.lostMu.Lock()
		n := len(p.lost)
		p.lostMu.Unlock()
		if n != 0 {
			t.Errorf("lost set has %d entries, want 0", n)
		}
		if got := p.Stats().Browsers[BrowserChromium].ActiveContexts; got != 0 {
			t.Errorf("ActiveContexts = %d, want 0", got)
		}
	}

	t.Run("close first", func(t *testing.T) {
		p, b, bc := setup()
		if err := p.CloseContext(context.Background(), bc); err != nil {
			t.Fatalf("CloseContext: %v", err)
		}
		p.engineLost(zeroKey(BrowserChromium), b)
		assertClean(t, p)
	})

	t.Run("disconnect first", func(t *testing.T) {
		p, b, bc := setup()
		p.engineLost(zeroKey(BrowserChromium), b)
		if err := p.CloseContext(context.Background(), bc); err != nil {
			t.Fatalf("CloseContext: %v", err)
		}
		assertClean(t, p)
	})

	t.Run("disconnect during close", func(t *testing.T) {
		p, b, _ := setup()
		// The engine is lost while Close is waiting on the browser.
		bc := &closeHookContext{onClose: func() { p.engineLost(zeroKey(BrowserChromium), b) }}
		p.mu.Lock()
		p.contextKeys = map[playwright.BrowserContext]engineKey{bc: zeroKey(BrowserChromium)}
		p.mu.Unlock()
		if err := p.CloseContext(context.Background(), bc); err != nil {
			t.Fatalf("CloseContext: %v", err)
		}
		assertClean(t, p)
	})
}

// closeHookContext is a playwright.BrowserContext whose Close runs onClose.
type closeHookContext struct {
	fakeBrowserContext
	onClose func()
}

func (c *closeHookContext) Close(opts ...playwright.BrowserContextCloseOptions) error {
	c.onClose()
	return c.fakeBrowserContext.Close(opts...)
}

// lossBrowser is a playwright.Browser whose NewContext answers through
// newContext and whose IsConnected reports connected.
type lossBrowser struct {
	playwright.Browser
	newContext func() (playwright.BrowserContext, error)
	connected  atomic.Bool
}

func (b *lossBrowser) NewContext(...playwright.BrowserNewContextOptions) (playwright.BrowserContext, error) {
	return b.newContext()
}

func (b *lossBrowser) Close(...playwright.BrowserCloseOptions) error { return nil }

func (b *lossBrowser) IsConnected() bool { return b.connected.Load() }

// TestNewContextEngineLost checks that a creation whose engine is lost
// mid-call returns ErrEngineLost, tracks nothing, and leaves the stats alone,
// whether the engine was removed from the pool or has only disconnected.
func TestNewContextEngineLost(t *testing.T) {
	setup := func() (*browserPool, *lossBrowser) {
		b := &lossBrowser{}
		b.connected.Store(true)
		p := NewBrowserPool().(*browserPool)
		p.running = true
		p.browsers[zeroKey(BrowserChromium)] = b
		p.stats[BrowserChromium] = &BrowserStats{Running: true}
		return p, b
	}
	assertUntouched := func(t *testing.T, p *browserPool, c playwright.BrowserContext, err error) {
		t.Helper()
		if !errors.Is(err, ErrEngineLost) || c != nil {
			t.Fatalf("NewContext = %v, %v; want nil, %v", c, err, ErrEngineLost)
		}
		if len(p.contextKeys) != 0 {
			t.Errorf("contextKeys has %d entries, want 0", len(p.contextKeys))
		}
		if got := p.Stats().Browsers[BrowserChromium]; got.TotalCreated != 0 || got.ActiveContexts != 0 {
			t.Errorf("stats = %+v, want no context counted", got)
		}
	}

	t.Run("removed while creating", func(t *testing.T) {
		p, b := setup()
		bc := &fakeBrowserContext{}
		b.newContext = func() (playwright.BrowserContext, error) {
			// The disconnect is handled while browser.NewContext runs.
			p.engineLost(zeroKey(BrowserChromium), b)
			return bc, nil
		}
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{})
		assertUntouched(t, p, c, err)
		if bc.isClosed() {
			t.Error("context of a lost engine was closed; it went with the engine")
		}
	})

	t.Run("disconnected creation fails", func(t *testing.T) {
		p, b := setup()
		b.newContext = func() (playwright.BrowserContext, error) {
			// The pool has not handled the disconnect yet.
			b.connected.Store(false)
			return nil, errors.New("target closed")
		}
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{})
		assertUntouched(t, p, c, err)
	})

	t.Run("disconnected during load", func(t *testing.T) {
		p, b := setup()
		bc := &storageBrowserContext{onLoad: func() error {
			b.connected.Store(false)
			return errors.New("target closed")
		}}
		b.newContext = func() (playwright.BrowserContext, error) { return bc, nil }
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{StorageStatePath: "profile.json"})
		assertUntouched(t, p, c, err)
	})

	t.Run("connected creation fails", func(t *testing.T) {
		p, b := setup()
		b.newContext = func() (playwright.BrowserContext, error) { return nil, errors.New("bad options") }
		_, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{})
		if err == nil || errors.Is(err, ErrEngineLost) {
			t.Errorf("NewContext error = %v, want a creation error that is not %v", err, ErrEngineLost)
		}
	})
}

// failingCloseContext is a playwright.BrowserContext whose Close fails.
type failingCloseContext struct {
	playwright.BrowserContext
}

func (c *failingCloseContext) Close(...playwright.BrowserContextCloseOptions) error {
	return errors.New("target closed")
}

// TestCloseContextFailure checks that a context whose Close fails is still
// untracked and counted closed, since nothing would close it later.
func TestCloseContextFailure(t *testing.T) {
	bc := &failingCloseContext{}
	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
	p.contextKeys[bc] = zeroKey(BrowserChromium)
	p.stats[BrowserChromium] = &BrowserStats{Running: true, ActiveContexts: 1, TotalCreated: 1}

	if err := p.CloseContext(context.Background(), bc); err == nil {
		t.Fatal("CloseContext error = nil, want the close failure")
	}
	if len(p.contextKeys) != 0 {
		t.Errorf("contextKeys has %d entries, want 0", len(p.contextKeys))
	}
	if got := p.Stats().Browsers[BrowserChromium]; got.ActiveContexts != 0 || got.TotalClosed != 1 {
		t.Errorf("stats = %+v, want ActiveContexts 0 and TotalClosed 1", got)
	}
}

// TestBuildLaunchOptionsSandbox checks that a Chromium launch with Sandbox
// set asks for the sandbox, and that a Chromium launch without it, and every
// Firefox and WebKit launch, leaves the option unset.
func TestBuildLaunchOptionsSandbox(t *testing.T) {
	for _, tc := range []struct {
		browserType BrowserType
		opts        *BrowserLaunchOptions
		want        bool
	}{
		{BrowserChromium, &BrowserLaunchOptions{Sandbox: true}, true},
		{BrowserChromium, &BrowserLaunchOptions{Sandbox: true, Args: []string{"--disable-dev-shm-usage"}}, true},
		{BrowserChromium, &BrowserLaunchOptions{Sandbox: false}, false},
		{BrowserChromium, nil, false},
		{BrowserFirefox, &BrowserLaunchOptions{Sandbox: true}, false},
		{BrowserWebKit, &BrowserLaunchOptions{Sandbox: true}, false},
		{BrowserFirefox, &BrowserLaunchOptions{}, false},
	} {
		got := buildLaunchOptions(tc.browserType, true, tc.opts, "")
		switch {
		case tc.want && (got.ChromiumSandbox == nil || !*got.ChromiumSandbox):
			t.Errorf("%s with %+v: ChromiumSandbox = %v, want true", tc.browserType, tc.opts, got.ChromiumSandbox)
		case !tc.want && got.ChromiumSandbox != nil:
			t.Errorf("%s with %+v: ChromiumSandbox = %v, want unset", tc.browserType, tc.opts, *got.ChromiumSandbox)
		}
	}
}

// zeroKey is the key of the zero owner's engine of browserType.
func zeroKey(browserType BrowserType) engineKey {
	return engineKey{browserType: browserType}
}

// fakeDisplays is a display starter for a pool's tests: it hands out displays
// named :1, :2, and so on, or fails while fail is set, and counts the starts
// and the stops of each display.
type fakeDisplays struct {
	mu      sync.Mutex
	fail    error
	starts  int
	stopped map[string]int
}

func (f *fakeDisplays) start() (*virtualDisplay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	if f.fail != nil {
		return nil, f.fail
	}
	name := ":" + strconv.Itoa(f.starts)
	return &virtualDisplay{
		name:     name,
		authFile: "/tmp/" + displayDirPrefix + name[1:] + "/" + displayAuthFile,
		stopFunc: func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.stopped == nil {
				f.stopped = make(map[string]int)
			}
			f.stopped[name]++
		},
	}, nil
}

func (f *fakeDisplays) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts
}

func (f *fakeDisplays) stops(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped[name]
}

// launchRecorder wraps a fakeLauncher's launch and keeps the options of each
// launch.
type launchRecorder struct {
	mu   sync.Mutex
	opts []playwright.BrowserTypeLaunchOptions
}

func (r *launchRecorder) wrap(launch launchFunc) launchFunc {
	return func(pw *playwright.Playwright, browserType BrowserType, opts playwright.BrowserTypeLaunchOptions) (playwright.Browser, error) {
		r.mu.Lock()
		r.opts = append(r.opts, opts)
		r.mu.Unlock()
		return launch(pw, browserType, opts)
	}
}

func (r *launchRecorder) launches() []playwright.BrowserTypeLaunchOptions {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.opts)
}

// newDisplayPool returns a newOwnerPool with the given headless default and
// virtualDisplays, starting displays through a fakeDisplays and recording
// each launch's options.
func newDisplayPool(t *testing.T, headless, virtualDisplays bool) (*browserPool, *fakeLauncher, *fakeDisplays, *launchRecorder) {
	t.Helper()
	p, l, _ := newOwnerPool(t)
	d := &fakeDisplays{}
	r := &launchRecorder{}
	p.defaultHeadless = headless
	p.virtualDisplays = virtualDisplays
	p.startDisplay = d.start
	p.launchBrowser = r.wrap(l.launch)
	return p, l, d, r
}

// TestBuildLaunchOptionsVirtualDisplay checks that a headed Chromium launch
// on a pool with virtual displays (Linux with DISPLAY empty) starts one
// display and passes a DISPLAY and an XAUTHORITY naming it to the launch,
// with the server's own environment, and that with DISPLAY set or headless
// on no display is started and the launch environment is left unset, so the
// browser inherits the server's.
func TestBuildLaunchOptionsVirtualDisplay(t *testing.T) {
	t.Setenv("PPMCP_DISPLAY_TEST", "kept")
	for _, tc := range []struct {
		name            string
		headless        bool
		virtualDisplays bool
		wantDisplay     bool
	}{
		{"headed, DISPLAY empty", false, true, true},
		{"display set", false, false, false},
		{"headless", true, true, false},
		{"headless, display set", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, d, r := newDisplayPool(t, tc.headless, tc.virtualDisplays)
			mustContext(t, p, BrowserChromium, sessionOwner(tc.name))
			launches := r.launches()
			if len(launches) != 1 {
				t.Fatalf("%d launches, want 1", len(launches))
			}
			env := launches[0].Env
			if !tc.wantDisplay {
				if n := d.startCount(); n != 0 {
					t.Errorf("%d displays started, want none", n)
				}
				if env != nil {
					t.Errorf("launch Env = %v, want unset", env)
				}
				return
			}
			if n := d.startCount(); n != 1 {
				t.Fatalf("%d displays started, want 1", n)
			}
			if env["DISPLAY"] != ":1" {
				t.Errorf("launch DISPLAY = %q, want :1", env["DISPLAY"])
			}
			if want := "/tmp/" + displayDirPrefix + "1/" + displayAuthFile; env["XAUTHORITY"] != want {
				t.Errorf("launch XAUTHORITY = %q, want %q", env["XAUTHORITY"], want)
			}
			if env["PPMCP_DISPLAY_TEST"] != "kept" {
				t.Errorf("launch Env lacks the server's own environment: PPMCP_DISPLAY_TEST = %q", env["PPMCP_DISPLAY_TEST"])
			}
		})
	}

	t.Run("every headed engine gets its own", func(t *testing.T) {
		p, _, d, r := newDisplayPool(t, false, true)
		mustContext(t, p, BrowserChromium, alice)
		mustContext(t, p, BrowserChromium, alice)
		mustContext(t, p, BrowserChromium, bob)
		mustContext(t, p, BrowserFirefox, bob)
		if n := d.startCount(); n != 3 {
			t.Errorf("%d displays started for three engines, want 3", n)
		}
		var displays []string
		for _, opts := range r.launches() {
			displays = append(displays, opts.Env["DISPLAY"])
		}
		slices.Sort(displays)
		if want := []string{":1", ":2", ":3"}; !slices.Equal(displays, want) {
			t.Errorf("launch displays = %q, want %q", displays, want)
		}
	})
}

// TestVirtualDisplayLifetime checks that an engine's virtual display is
// stopped, once, wherever the engine's process slot is given back: when a
// closed engine exits, when a lost engine disconnects, when its launch
// fails, and when the pool stops.
func TestVirtualDisplayLifetime(t *testing.T) {
	ctx := context.Background()

	t.Run("closed engine exits", func(t *testing.T) {
		p, _, d, _ := newDisplayPool(t, false, true)
		c := mustContext(t, p, BrowserChromium, sessionOwner("closed"))
		if err := p.CloseContext(ctx, c); err != nil {
			t.Fatalf("CloseContext = %v", err)
		}
		p.background.Wait()
		if n := d.stops(":1"); n != 1 {
			t.Errorf("display stopped %d times after its engine exited, want 1", n)
		}
		p.mu.Lock()
		held, displays := p.processes, len(p.displays)
		p.mu.Unlock()
		if held != 0 || displays != 0 {
			t.Errorf("processes = %d, displays = %d after the exit, want 0 and 0", held, displays)
		}
	})

	t.Run("closed engine that has not exited keeps its display", func(t *testing.T) {
		p, _, d, _ := newDisplayPool(t, false, true)
		c := mustContext(t, p, BrowserChromium, sessionOwner("stuck"))
		browserOf(t, c).keepConnected = true
		if err := p.CloseContext(ctx, c); err != nil {
			t.Fatalf("CloseContext = %v", err)
		}
		p.background.Wait()
		if n := d.stops(":1"); n != 0 {
			t.Fatalf("display stopped %d times before its engine exited, want 0", n)
		}
		browserOf(t, c).disconnect()
		p.background.Wait()
		if n := d.stops(":1"); n != 1 {
			t.Errorf("display stopped %d times once its engine exited, want 1", n)
		}
	})

	t.Run("lost engine", func(t *testing.T) {
		p, _, d, _ := newDisplayPool(t, false, true)
		c := mustContext(t, p, BrowserChromium, alice)
		mustContext(t, p, BrowserChromium, bob)
		browserOf(t, c).disconnect()
		p.background.Wait()
		if n := d.stops(":1"); n != 1 {
			t.Errorf("lost engine's display stopped %d times, want 1", n)
		}
		if n := d.stops(":2"); n != 0 {
			t.Errorf("the other owner's display stopped %d times, want 0", n)
		}
		p.mu.Lock()
		held := p.processes
		p.mu.Unlock()
		if held != 1 {
			t.Errorf("processes = %d after the loss, want 1", held)
		}
	})

	t.Run("launch fails", func(t *testing.T) {
		p, l, d, _ := newDisplayPool(t, false, true)
		l.gate = func(n int) error {
			if n == 1 {
				return errors.New("browser failed to start")
			}
			return nil
		}
		if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice}); err == nil {
			t.Fatal("NewContext succeeded with a failing launch")
		}
		if n := d.stops(":1"); n != 1 {
			t.Errorf("display stopped %d times after its launch failed, want 1", n)
		}
		mustContext(t, p, BrowserChromium, alice)
		if n := d.startCount(); n != 2 {
			t.Errorf("%d displays started, want 2: the next launch starts a new one", n)
		}
	})

	t.Run("stop waits for a launch in flight", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			failing bool
		}{
			{"launch returns a browser", false},
			{"launch fails", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p, l, d, _ := newDisplayPool(t, false, true)
				l.started = make(chan int, 1)
				release := make(chan struct{})
				l.gate = func(int) error {
					<-release
					if tc.failing {
						return errors.New("playwright stopped")
					}
					return nil
				}
				go func() {
					_, _ = p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice})
				}()
				<-l.started

				stopped := make(chan error, 1)
				go func() { stopped <- p.Stop(ctx) }()
				select {
				case err := <-stopped:
					t.Fatalf("Stop returned (%v) while a headed launch was in flight, before its display was stopped", err)
				case <-time.After(100 * time.Millisecond):
				}
				close(release)
				select {
				case err := <-stopped:
					if err != nil {
						t.Fatalf("Stop = %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("Stop did not return after the launch did")
				}
				if n := d.stops(":1"); n != 1 {
					t.Errorf("the in-flight launch's display stopped %d times by the time Stop returned, want 1", n)
				}
				if !tc.failing && !l.browser(1).isClosed() {
					t.Error("the browser launched after Stop was not closed")
				}
			})
		}
	})

	t.Run("stop", func(t *testing.T) {
		p, _, d, _ := newDisplayPool(t, false, true)
		mustContext(t, p, BrowserChromium, alice)
		mustContext(t, p, BrowserChromium, bob)
		if err := p.Stop(ctx); err != nil {
			t.Fatalf("Stop = %v", err)
		}
		for _, name := range []string{":1", ":2"} {
			if n := d.stops(name); n != 1 {
				t.Errorf("display %s stopped %d times by Stop, want 1", name, n)
			}
		}
		p.mu.Lock()
		displays := len(p.displays)
		p.mu.Unlock()
		if displays != 0 {
			t.Errorf("%d displays tracked after Stop, want 0", displays)
		}
	})
}

// TestVirtualDisplayStartFailure checks that a display starter that fails
// fails the launch without launching a browser, gives the process slot back,
// and that the next launch tries again.
func TestVirtualDisplayStartFailure(t *testing.T) {
	logs := captureLogs(t)
	p, l, d, _ := newDisplayPool(t, false, true)
	p.maxProcesses = 1
	d.fail = errors.New("Xvfb did not report its display within 5s")

	_, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{Owner: alice})
	if err == nil || !errors.Is(err, errVirtualDisplay) || !strings.Contains(err.Error(), "within 5s") {
		t.Fatalf("NewContext = %v, want the display's start failure", err)
	}
	if n := l.count(); n != 0 {
		t.Errorf("%d browsers launched without a display, want none", n)
	}
	p.mu.Lock()
	held, launches := p.processes, len(p.launches)
	p.mu.Unlock()
	if held != 0 || launches != 0 {
		t.Errorf("processes = %d, launches = %d after the failure, want 0 and 0", held, launches)
	}
	for _, rec := range logs.records(t, "failed to launch browser engine") {
		if _, ok := rec["chromiumSandbox"]; ok {
			t.Errorf("display failure logged %v, want no chromiumSandbox: the browser never launched", rec)
		}
	}

	d.mu.Lock()
	d.fail = nil
	d.mu.Unlock()
	mustContext(t, p, BrowserChromium, alice)
	if n := d.startCount(); n != 2 {
		t.Errorf("%d display starts, want 2: the next launch tries again", n)
	}
	if n := l.count(); n != 1 {
		t.Errorf("%d browsers launched, want 1", n)
	}
}

// TestXauthorityEntry checks the cookie file's one entry: FamilyWild, an
// empty address and display number, so it matches whichever display Xvfb
// picks, and the cookie under MIT-MAGIC-COOKIE-1.
func TestXauthorityEntry(t *testing.T) {
	cookie := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	got := xauthorityEntry(cookie)
	want := []byte{0xff, 0xff, 0, 0, 0, 0, 0, 18}
	want = append(want, "MIT-MAGIC-COOKIE-1"...)
	want = append(want, 0, 16)
	want = append(want, cookie...)
	if !slices.Equal(got, want) {
		t.Errorf("xauthorityEntry = %x, want %x", got, want)
	}
}

// TestUsesVirtualDisplays checks that only Linux with DISPLAY empty gives
// headed engines displays of their own.
func TestUsesVirtualDisplays(t *testing.T) {
	for _, tc := range []struct {
		goos, display string
		want          bool
	}{
		{"linux", "", true},
		{"linux", ":0", false},
		{"windows", "", false},
		{"darwin", "", false},
	} {
		if got := UsesVirtualDisplays(tc.goos, tc.display); got != tc.want {
			t.Errorf("UsesVirtualDisplays(%q, %q) = %v, want %v", tc.goos, tc.display, got, tc.want)
		}
	}
}

// TestContextIdentityDefaults checks that a context with no locale or time
// zone of its own gets PoolOptions.Locale and TimezoneID, and that its own
// values win.
func TestContextIdentityDefaults(t *testing.T) {
	newPool := func(opts PoolOptions) *browserPool {
		p := NewBrowserPoolWithOptions(opts).(*browserPool)
		p.running = true
		p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
		return p
	}
	str := func(s *string) string {
		if s == nil {
			return "<unset>"
		}
		return *s
	}
	for _, tt := range []struct {
		name               string
		pool               PoolOptions
		ctx                ContextOptions
		wantLocale, wantTZ string
	}{
		{name: "no defaults", wantLocale: "<unset>", wantTZ: "<unset>"},
		{name: "defaults", pool: PoolOptions{Locale: "de-DE", TimezoneID: "Europe/Berlin"}, wantLocale: "de-DE", wantTZ: "Europe/Berlin"},
		{name: "the context's own win", pool: PoolOptions{Locale: "de-DE", TimezoneID: "Europe/Berlin"},
			ctx: ContextOptions{Locale: "fr-FR", TimezoneID: "America/New_York"}, wantLocale: "fr-FR", wantTZ: "America/New_York"},
		{name: "context's own with no defaults", ctx: ContextOptions{Locale: "fr-FR", TimezoneID: "UTC"}, wantLocale: "fr-FR", wantTZ: "UTC"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newPool(tt.pool)
			_, opts, err := p.prepareContext(zeroKey(BrowserChromium), tt.ctx, nil)
			if err != nil {
				t.Fatalf("prepareContext error = %v", err)
			}
			if got := str(opts.Locale); got != tt.wantLocale {
				t.Errorf("Locale = %s, want %s", got, tt.wantLocale)
			}
			if got := str(opts.TimezoneId); got != tt.wantTZ {
				t.Errorf("TimezoneId = %s, want %s", got, tt.wantTZ)
			}
		})
	}
}

// TestScreenForViewport checks the screen size a viewport gets: the smallest
// listed screen at least as wide and at least 80 pixels taller, or, past every
// listed screen, the viewport's width and its height plus 80.
func TestScreenForViewport(t *testing.T) {
	for _, tt := range []struct {
		viewport, want Viewport
	}{
		{Viewport{1280, 720}, Viewport{1536, 864}},
		{Viewport{1600, 900}, Viewport{1920, 1080}},
		{Viewport{4096, 4096}, Viewport{4096, 4176}},
		{Viewport{390, 844}, Viewport{1920, 1080}},
		{Viewport{1366, 688}, Viewport{1366, 768}},
		{Viewport{1366, 689}, Viewport{1536, 864}},
		{Viewport{1920, 1080}, Viewport{2560, 1440}},
		{Viewport{3840, 2080}, Viewport{3840, 2160}},
		{Viewport{3841, 100}, Viewport{3841, 180}},
	} {
		if got := screenForViewport(tt.viewport); got != tt.want {
			t.Errorf("screenForViewport(%v) = %v, want %v", tt.viewport, got, tt.want)
		}
	}
}

// TestContextScreen checks that every context gets an explicit viewport, the
// default 1280x720 when its options set none, and the screen for it.
func TestContextScreen(t *testing.T) {
	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[zeroKey(BrowserChromium)] = &readyBrowser{}
	for _, tt := range []struct {
		name                     string
		viewport                 *Viewport
		wantViewport, wantScreen playwright.Size
	}{
		{"no viewport", nil, playwright.Size{Width: 1280, Height: 720}, playwright.Size{Width: 1536, Height: 864}},
		{"1600x900", &Viewport{1600, 900}, playwright.Size{Width: 1600, Height: 900}, playwright.Size{Width: 1920, Height: 1080}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, opts, err := p.prepareContext(zeroKey(BrowserChromium), ContextOptions{Viewport: tt.viewport}, nil)
			if err != nil {
				t.Fatalf("prepareContext error = %v", err)
			}
			if opts.Viewport == nil || *opts.Viewport != tt.wantViewport {
				t.Errorf("Viewport = %v, want %v", opts.Viewport, tt.wantViewport)
			}
			if opts.Screen == nil || *opts.Screen != tt.wantScreen {
				t.Errorf("Screen = %v, want %v", opts.Screen, tt.wantScreen)
			}
		})
	}
}
