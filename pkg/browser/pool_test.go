package browser

import (
	"context"
	"errors"
	"strings"
	"sync"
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
// and then blocks until released.
type fakeBrowser struct {
	playwright.Browser
	started chan struct{}
	release chan struct{}
	ctx     *fakeBrowserContext
}

func (b *fakeBrowser) NewContext(...playwright.BrowserNewContextOptions) (playwright.BrowserContext, error) {
	close(b.started)
	<-b.release
	return b.ctx, nil
}

func (b *fakeBrowser) Close(...playwright.BrowserCloseOptions) error { return nil }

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
	p.browsers[BrowserChromium] = fb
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
	if len(p.contextTypes) != 0 {
		t.Errorf("contextTypes has %d entries, want 0", len(p.contextTypes))
	}
}

// TestBuildUserAgent checks the default user agent built from a browser version.
func TestBuildUserAgent(t *testing.T) {
	tests := []struct {
		name        string
		browserType BrowserType
		version     string
		want        string
		wantOK      bool
	}{
		{
			name:        "chromium",
			browserType: BrowserChromium,
			version:     "145.0.7632.6",
			want:        "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36",
			wantOK:      true,
		},
		{
			name:        "firefox",
			browserType: BrowserFirefox,
			version:     "146.0.1",
			want:        "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:146.0) Gecko/20100101 Firefox/146.0",
			wantOK:      true,
		},
		{
			name:        "firefox major only",
			browserType: BrowserFirefox,
			version:     "146",
			want:        "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:146.0) Gecko/20100101 Firefox/146.0",
			wantOK:      true,
		},
		{
			name:        "webkit keeps its fixed default",
			browserType: BrowserWebKit,
			version:     "26.0",
			want:        defaultUserAgents[BrowserWebKit],
			wantOK:      true,
		},
		{
			name:        "garbage falls back",
			browserType: BrowserChromium,
			version:     "garbage",
			want:        defaultUserAgents[BrowserChromium],
			wantOK:      false,
		},
		{
			name:        "empty falls back",
			browserType: BrowserFirefox,
			version:     "",
			want:        defaultUserAgents[BrowserFirefox],
			wantOK:      false,
		},
		{
			name:        "zero major falls back",
			browserType: BrowserChromium,
			version:     "0.1",
			want:        defaultUserAgents[BrowserChromium],
			wantOK:      false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := buildUserAgent(tt.browserType, tt.version)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("buildUserAgent(%s, %q) = %q, %v; want %q, %v", tt.browserType, tt.version, got, ok, tt.want, tt.wantOK)
			}
		})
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

// TestNewContextStorageStateFailure checks that a profile that fails to load
// closes the new context, and that a failure caused by Stop closing the
// browser mid-load reports ErrPoolNotRunning.
func TestNewContextStorageStateFailure(t *testing.T) {
	newPool := func(bc playwright.BrowserContext) *browserPool {
		p := NewBrowserPool().(*browserPool)
		p.running = true
		p.browsers[BrowserChromium] = &readyBrowser{ctx: bc}
		p.stats[BrowserChromium] = &BrowserStats{Running: true}
		return p
	}

	t.Run("bad profile", func(t *testing.T) {
		bc := &storageBrowserContext{onLoad: func() error { return errors.New("malformed storage state") }}
		p := newPool(bc)
		c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{StorageStatePath: "profile.json"})
		if err == nil || errors.Is(err, ErrPoolNotRunning) || !strings.Contains(err.Error(), "failed to load storage state") {
			t.Fatalf("NewContext error = %v, want a storage state error", err)
		}
		if c != nil {
			t.Errorf("NewContext returned context %v, want nil", c)
		}
		if !bc.isClosed() {
			t.Error("context was left open after the profile failed to load")
		}
		if len(p.contextTypes) != 0 {
			t.Errorf("contextTypes has %d entries, want 0", len(p.contextTypes))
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
			p.browsers[BrowserChromium] = &readyBrowser{}
			if tt.built != "" {
				p.userAgents[BrowserChromium] = tt.built
			}

			_, contextOpts, err := p.prepareContext(BrowserChromium, ContextOptions{UserAgent: tt.session})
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

// TestStopResetsUserAgents checks that Stop forgets the user agents built for
// the browsers it closes, so a restarted pool builds them from the new launch.
func TestStopResetsUserAgents(t *testing.T) {
	p := NewBrowserPool().(*browserPool)
	p.running = true
	p.browsers[BrowserChromium] = &readyBrowser{}
	p.userAgents[BrowserChromium] = "built-default"

	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if len(p.userAgents) != 0 {
		t.Errorf("userAgents = %v after Stop, want empty", p.userAgents)
	}
}

// TestHasProxyArg checks the launch arguments that send a browser's requests
// through a proxy.
func TestHasProxyArg(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"--disable-gpu"}, false},
		{[]string{"--proxy-server=http://proxy:3128"}, true},
		{[]string{"-proxy-server=socks5://proxy:1080"}, true},
		{[]string{"--disable-gpu", "--proxy-pac-url=http://pac/proxy.pac"}, true},
		{[]string{"--proxy-bypass-list=*.internal"}, false},
		{[]string{"--no-proxy-server"}, false},
	} {
		if got := HasProxyArg(tc.args); got != tc.want {
			t.Errorf("HasProxyArg(%q) = %v, want %v", tc.args, got, tc.want)
		}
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
		p.browsers[BrowserChromium] = b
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
		tracked := len(p.contextTypes)
		p.mu.RUnlock()
		if tracked != 0 {
			t.Errorf("contextTypes has %d entries, want 0", tracked)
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
		// Hold the pool lock as prepareContext does across a launch of
		// another engine that does not answer.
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
