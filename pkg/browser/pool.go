// Package browser provides browser instance pooling for Chromium, Firefox, and WebKit.
package browser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// Error definitions for browser pool operations.
var (
	// ErrPoolNotRunning indicates an operation was attempted on a stopped pool.
	ErrPoolNotRunning = errors.New("browser pool is not running")
	// ErrPoolAlreadyRunning indicates Start() was called on an already running pool.
	ErrPoolAlreadyRunning = errors.New("browser pool is already running")
	// ErrInvalidBrowserType indicates an unsupported browser type was requested.
	ErrInvalidBrowserType = errors.New("invalid browser type")
	// ErrNilBrowserContext indicates a nil browser context was provided.
	ErrNilBrowserContext = errors.New("browser context is nil")
	// ErrEngineLost indicates the browser engine disconnected, for example
	// because its process crashed, while a context was being created on it or
	// after. The next NewContext for its type launches a new engine.
	ErrEngineLost = errors.New("the browser engine was lost")
	// ErrEngineUnresponsive matches an *EngineUnresponsiveError.
	ErrEngineUnresponsive = errors.New("browser engine is not responding")
)

// EngineUnresponsiveError reports that NewContext refused a context because
// the engine of its browser type failed a probe and has not answered since.
// errors.Is matches it to ErrEngineUnresponsive.
type EngineUnresponsiveError struct {
	// BrowserType is the unresponsive engine's browser type.
	BrowserType BrowserType
}

// Error implements error.
func (e *EngineUnresponsiveError) Error() string {
	return fmt.Sprintf("the %s engine is not responding", e.BrowserType)
}

// Is reports whether target is ErrEngineUnresponsive.
func (e *EngineUnresponsiveError) Is(target error) bool {
	return target == ErrEngineUnresponsive
}

// EngineStatus is the health of one launched engine, as /health reports it.
type EngineStatus string

const (
	// EngineOK is an engine that has not failed a probe since it last answered.
	EngineOK EngineStatus = "ok"
	// EngineUnresponsive is a connected engine that failed a probe.
	EngineUnresponsive EngineStatus = "unresponsive"
)

// Probe timing. A probe creates and closes an empty context on an engine
// after a context creation on it was abandoned at its deadline.
const (
	// probeTimeout is how long a probe waits for the engine's new context.
	probeTimeout = 5 * time.Second
	// reprobeInterval is the least time between two probes of an
	// unresponsive engine, which NewContext starts as it refuses contexts.
	reprobeInterval = 30 * time.Second
)

// ContextsLostHandler is told of the contexts a lost engine took with it, by
// the engine's browser type, and returns those it dropped a session for. The
// pool has already stopped tracking the contexts and does not close them. It
// is called without the pool lock held. A lost context it does not return
// stays reported by CheckContext until checked or closed.
type ContextsLostHandler func(browserType BrowserType, lost []playwright.BrowserContext) (dropped []playwright.BrowserContext)

// BrowserType represents supported browser engines.
type BrowserType string

const (
	// BrowserChromium represents the Chromium browser engine.
	BrowserChromium BrowserType = "chromium"
	// BrowserFirefox represents the Firefox browser engine.
	BrowserFirefox BrowserType = "firefox"
	// BrowserWebKit represents the WebKit browser engine.
	BrowserWebKit BrowserType = "webkit"
)

// defaultUserAgents provides realistic user agent strings per browser type
// so that automated sessions appear as normal browser traffic. For Chromium
// and Firefox they are the fallback when the launched browser's version cannot
// be parsed; buildUserAgent builds the default from that version otherwise.
var defaultUserAgents = map[BrowserType]string{
	BrowserChromium: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
	BrowserFirefox:  "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0",
	BrowserWebKit:   "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7_2) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15",
}

// buildUserAgent returns the default user agent for a browser of the given
// type and version, as browser.Version() reports it. Chromium and Firefox get
// their major version in the user agent, so it agrees with the browser's own
// client hint headers. WebKit keeps its fixed default. When the version cannot
// be parsed, it returns the fixed default and false.
func buildUserAgent(browserType BrowserType, version string) (string, bool) {
	fallback := defaultUserAgents[browserType]
	if browserType != BrowserChromium && browserType != BrowserFirefox {
		return fallback, true
	}
	majorStr, _, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(majorStr)
	if err != nil || major <= 0 {
		return fallback, false
	}
	if browserType == BrowserChromium {
		return fmt.Sprintf("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%d.0.0.0 Safari/537.36", major), true
	}
	return fmt.Sprintf("Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:%d.0) Gecko/20100101 Firefox/%d.0", major, major), true
}

// Viewport defines browser viewport dimensions.
type Viewport struct {
	// Width is the viewport width in pixels.
	Width int
	// Height is the viewport height in pixels.
	Height int
}

// ContextOptions configures a new browser context.
type ContextOptions struct {
	// Headless is reserved for future use. In Playwright, headless mode is a
	// browser-level setting configured via BrowserLaunchOptions, not per-context.
	// This field is currently ignored.
	Headless bool
	// Viewport sets the browser viewport size. If nil, uses browser default.
	Viewport *Viewport
	// UserAgent overrides the default user agent string.
	UserAgent string
	// Locale sets the browser locale (e.g., "en-US").
	Locale string
	// TimezoneID sets the browser timezone (e.g., "America/New_York").
	TimezoneID string
	// Permissions grants browser permissions (e.g., "geolocation").
	Permissions []string
	// ExtraHeaders adds HTTP headers to all requests.
	ExtraHeaders map[string]string
	// StorageStatePath loads cookies, local storage, and IndexedDB from a saved
	// Playwright storage state file once the context is created, before any
	// page opens. Empty starts a clean context.
	StorageStatePath string
}

// BrowserStats holds statistics for a single browser type.
type BrowserStats struct {
	// Running indicates whether the browser is currently launched.
	Running bool
	// ActiveContexts is the number of currently open browser contexts.
	ActiveContexts int
	// TotalCreated is the cumulative count of contexts created.
	TotalCreated int
	// TotalClosed is the cumulative count of contexts closed.
	TotalClosed int
}

// PoolStats aggregates statistics for all browser types.
type PoolStats struct {
	// Browsers maps each browser type to its statistics.
	Browsers map[BrowserType]BrowserStats
}

// BrowserLaunchOptions configures browser launch behavior per browser type.
type BrowserLaunchOptions struct {
	// Args are command-line arguments passed to the browser process.
	Args []string
	// Headless runs the browser in headless mode. If nil, uses pool default.
	Headless *bool
	// SlowMo slows down operations by the specified milliseconds for debugging.
	SlowMo *float64
	// ExecutablePath specifies a custom browser executable path.
	ExecutablePath string
	// Channel specifies the browser distribution channel.
	// Use "chromium" to opt in to new headless mode (uses full Chromium instead of headless_shell).
	Channel string
	// Timeout specifies the maximum time to wait for browser launch in milliseconds.
	Timeout *float64
	// UserAgent overrides the default user agent string for contexts created with this browser.
	UserAgent string
}

// PoolOptions configures the browser pool.
type PoolOptions struct {
	// DefaultHeadless sets the default headless mode for all browsers (default: true).
	DefaultHeadless bool
	// ChromiumOptions are launch options specific to Chromium.
	ChromiumOptions *BrowserLaunchOptions
	// FirefoxOptions are launch options specific to Firefox.
	FirefoxOptions *BrowserLaunchOptions
	// WebKitOptions are launch options specific to WebKit.
	WebKitOptions *BrowserLaunchOptions
}

// DefaultPoolOptions returns sensible default options.
func DefaultPoolOptions() PoolOptions {
	return PoolOptions{
		DefaultHeadless: true,
	}
}

// BrowserPool manages shared browser instances with lazy initialization.
type BrowserPool interface {
	// Start initializes the Playwright runtime. Browsers are started lazily
	// on first NewContext call for each browser type.
	Start(ctx context.Context) error

	// Stop closes all browsers and the Playwright runtime. Should be called
	// during graceful shutdown.
	Stop(ctx context.Context) error

	// NewContext creates an isolated browser context for the specified browser
	// type. If the browser is not running, it will be launched first.
	NewContext(ctx context.Context, browserType BrowserType, opts ContextOptions) (playwright.BrowserContext, error)

	// CloseContext closes a browser context and updates pool statistics.
	CloseContext(ctx context.Context, browserContext playwright.BrowserContext) error

	// Stats returns current pool statistics per browser type.
	Stats() PoolStats

	// SetContextsLostHandler registers the handler told of the contexts an
	// engine takes with it when its browser disconnects. A later call
	// replaces it.
	SetContextsLostHandler(handler ContextsLostHandler)

	// CheckContext returns ErrEngineLost, once, for a context NewContext
	// returned whose engine was lost and that the lost handler did not
	// drop, and nil otherwise. It never waits on a browser launch.
	CheckContext(browserContext playwright.BrowserContext) error

	// Engines reports the status of each launched engine. It is empty
	// before the first context is created. It never waits on a browser
	// launch.
	Engines() map[BrowserType]EngineStatus
}

// browserPool is the concrete implementation of BrowserPool.
type browserPool struct {
	mu            sync.RWMutex
	playwright    *playwright.Playwright
	browsers      map[BrowserType]playwright.Browser
	stats         map[BrowserType]*BrowserStats
	contextTypes  map[playwright.BrowserContext]BrowserType
	launchOptions map[BrowserType]*BrowserLaunchOptions
	// userAgents holds the default user agent built for each launched browser.
	userAgents map[BrowserType]string
	// health holds each launched engine's probe state. An engine with no
	// entry has never been probed and counts as ok.
	health          map[BrowserType]*engineHealth
	defaultHeadless bool
	running         bool
	// lostHandler is told of the contexts a lost engine took with it.
	lostHandler ContextsLostHandler

	// lostMu guards lost, the contexts of lost engines that the lost handler
	// did not drop: creations still in flight in the session manager, which
	// CheckContext reports. It is never held across a Playwright call, so
	// CheckContext does not wait on a launch, which holds mu.
	lostMu sync.Mutex
	lost   map[playwright.BrowserContext]struct{}
	// engines is the snapshot Engines returns, published under mu whenever
	// an engine is launched, lost, marked, or cleared, so Engines does not
	// wait on a launch either.
	engines atomic.Pointer[map[BrowserType]EngineStatus]

	// now, probeTimeout, and reprobeInterval are time.Now and the probe
	// timing constants; tests shorten them.
	now             func() time.Time
	probeTimeout    time.Duration
	reprobeInterval time.Duration
	// background counts the goroutines the pool starts for disconnect events
	// and probes, so tests can wait for them.
	background sync.WaitGroup
}

// engineHealth is one engine's probe state. The pool lock guards it.
type engineHealth struct {
	// unresponsive is set when a probe fails and cleared when a probe or a
	// context creation on the engine succeeds.
	unresponsive bool
	// probing is set while a probe runs.
	probing bool
	// lastProbe is when the latest probe started.
	lastProbe time.Time
}

// NewBrowserPool creates a new browser pool instance with default options.
func NewBrowserPool() BrowserPool {
	return NewBrowserPoolWithOptions(DefaultPoolOptions())
}

// NewBrowserPoolWithOptions creates a new browser pool instance with the given options.
func NewBrowserPoolWithOptions(opts PoolOptions) BrowserPool {
	launchOpts := make(map[BrowserType]*BrowserLaunchOptions)
	if opts.ChromiumOptions != nil {
		launchOpts[BrowserChromium] = opts.ChromiumOptions
	}
	if opts.FirefoxOptions != nil {
		launchOpts[BrowserFirefox] = opts.FirefoxOptions
	}
	if opts.WebKitOptions != nil {
		launchOpts[BrowserWebKit] = opts.WebKitOptions
	}

	return &browserPool{
		browsers:        make(map[BrowserType]playwright.Browser),
		stats:           make(map[BrowserType]*BrowserStats),
		contextTypes:    make(map[playwright.BrowserContext]BrowserType),
		launchOptions:   launchOpts,
		userAgents:      make(map[BrowserType]string),
		health:          make(map[BrowserType]*engineHealth),
		lost:            make(map[playwright.BrowserContext]struct{}),
		defaultHeadless: opts.DefaultHeadless,
		now:             time.Now,
		probeTimeout:    probeTimeout,
		reprobeInterval: reprobeInterval,
	}
}

// Start initializes the Playwright runtime.
func (p *browserPool) Start(ctx context.Context) error {
	slog.Debug("browser pool starting")

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.running {
		slog.Error("browser pool already running")
		return ErrPoolAlreadyRunning
	}

	pw, err := playwright.Run()
	if err != nil {
		slog.Error("failed to start Playwright runtime", "error", err)
		return fmt.Errorf("failed to start Playwright: %w", err)
	}

	p.playwright = pw
	p.running = true
	slog.Info("browser pool started")
	return nil
}

// Stop closes all browsers and the Playwright runtime.
func (p *browserPool) Stop(ctx context.Context) error {
	slog.Debug("browser pool stopping")

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.running {
		slog.Error("browser pool not running")
		return ErrPoolNotRunning
	}

	var errs []error

	// Close all browser contexts first and update statistics
	slog.Debug("closing browser contexts", "count", len(p.contextTypes))
	for browserCtx, browserType := range p.contextTypes {
		if err := browserCtx.Close(); err != nil {
			slog.Error("failed to close browser context", "browserType", browserType, "error", err)
			errs = append(errs, fmt.Errorf("failed to close browser context: %w", err))
		}
		if stats, ok := p.stats[browserType]; ok {
			stats.TotalClosed++
		}
	}
	p.contextTypes = make(map[playwright.BrowserContext]BrowserType)

	// Close all running browsers
	for browserType, browser := range p.browsers {
		if browser != nil {
			slog.Debug("closing browser", "browserType", browserType)
			if err := browser.Close(); err != nil {
				slog.Error("failed to close browser", "browserType", browserType, "error", err)
				errs = append(errs, fmt.Errorf("failed to close %s: %w", browserType, err))
			}
			if stats, ok := p.stats[browserType]; ok {
				stats.Running = false
				stats.ActiveContexts = 0
			}
		}
	}
	p.browsers = make(map[BrowserType]playwright.Browser)
	p.userAgents = make(map[BrowserType]string)
	p.health = make(map[BrowserType]*engineHealth)
	p.publishEnginesLocked()
	p.lostMu.Lock()
	p.lost = make(map[playwright.BrowserContext]struct{})
	p.lostMu.Unlock()

	// Stop Playwright runtime
	if p.playwright != nil {
		if err := p.playwright.Stop(); err != nil {
			slog.Error("failed to stop Playwright runtime", "error", err)
			errs = append(errs, fmt.Errorf("failed to stop Playwright: %w", err))
		}
		p.playwright = nil
	}

	p.running = false
	slog.Info("browser pool stopped")
	return errors.Join(errs...)
}

// NewContext creates an isolated browser context for the specified browser type.
// The pool lock is held to read or launch the browser and to update the
// tracking maps and statistics, but not across browser.NewContext, so one slow
// context creation does not block the pool. Launch stays serialized under the
// lock. If Stop runs while the context is being created, the new context is
// closed and ErrPoolNotRunning is returned.
//
// Playwright's calls take no context, so the creation runs in its own
// goroutine and NewContext returns ctx's error as soon as ctx ends, whichever
// step is waiting: the pool lock, browser.NewContext, or SetStorageState. The
// abandoned creation finishes in the background, and a context it produces
// after the caller gave up is closed there and never tracked.
func (p *browserPool) NewContext(ctx context.Context, browserType BrowserType, opts ContextOptions) (playwright.BrowserContext, error) {
	slog.Debug("creating new browser context", "browserType", browserType)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	type result struct {
		browserContext playwright.BrowserContext
		err            error
	}
	a := &creation{}
	done := make(chan result, 1)
	go func() {
		c, err := p.createContext(browserType, opts, a)
		done <- result{c, err}
	}()

	select {
	case r := <-done:
		return r.browserContext, r.err
	case <-ctx.Done():
	}

	if !a.abandon() {
		// The context was tracked just as ctx ended: the caller owns it.
		r := <-done
		return r.browserContext, r.err
	}
	slog.Warn("abandoned browser context creation: the call's deadline passed before the browser answered; it finishes in the background",
		"browserType", browserType, "error", ctx.Err())
	// Check whether the engine answers at all. The pool lock may be what the
	// creation waited on, so take it in the background.
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.probeAfterAbandon(browserType)
	}()
	return nil, ctx.Err()
}

// creation coordinates one NewContext call with the goroutine doing its work,
// so a context is either handed to the caller or closed, never both or neither.
type creation struct {
	mu        sync.Mutex
	abandoned bool
	tracked   bool
}

// abandon marks the creation abandoned by its caller. It returns false when the
// context was already tracked, in which case the caller takes it after all.
func (c *creation) abandon() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tracked {
		return false
	}
	c.abandoned = true
	return true
}

// track marks the creation's context as tracked, unless the caller has
// abandoned it, and reports whether it did.
func (c *creation) track() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.abandoned {
		return false
	}
	c.tracked = true
	return true
}

// createContext does NewContext's work, waiting on each step: the pool lock and
// any launch, browser.NewContext, and SetStorageState. It tracks the context
// only if a has not been abandoned, and closes it otherwise.
func (p *browserPool) createContext(browserType BrowserType, opts ContextOptions, a *creation) (playwright.BrowserContext, error) {
	browser, contextOpts, err := p.prepareContext(browserType, opts)
	if err != nil {
		return nil, err
	}

	// Create the browser context without holding the pool lock
	browserContext, err := browser.NewContext(contextOpts)
	if err != nil {
		if lostErr := p.lostSince(browserType, browser); lostErr != nil {
			return nil, lostErr
		}
		slog.Error("failed to create browser context", "browserType", browserType, "error", err)
		return nil, fmt.Errorf("failed to create browser context: %w", err)
	}

	// Load saved storage state through SetStorageState rather than the
	// StorageStatePath context option: playwright-go parses that option into a
	// struct with no IndexedDB field and drops it, while SetStorageState sends
	// the file's JSON to the driver as is.
	if opts.StorageStatePath != "" {
		if err := browserContext.SetStorageState(opts.StorageStatePath); err != nil {
			if closeErr := browserContext.Close(); closeErr != nil {
				slog.Error("failed to close browser context after storage state error", "browserType", browserType, "error", closeErr)
			}
			// Stop closing the browser mid-load, or the engine crashing,
			// fails SetStorageState too; report that, not a bad profile.
			if lostErr := p.lostSince(browserType, browser); lostErr != nil {
				return nil, lostErr
			}
			slog.Error("failed to load storage state", "browserType", browserType, "error", err)
			return nil, fmt.Errorf("failed to load storage state: %w", err)
		}
	}

	p.mu.Lock()
	if p.running && p.browsers[browserType] != browser {
		// The engine was lost while the context was being created. The
		// context went with it, so it is not closed.
		p.mu.Unlock()
		slog.Warn("browser engine lost while creating browser context", "browserType", browserType)
		return nil, ErrEngineLost
	}
	if !p.runningWith(browserType, browser) {
		// Stop ran while the context was being created. Stop did not see this
		// context, so close it here.
		p.mu.Unlock()
		slog.Warn("pool stopped while creating browser context; closing it", "browserType", browserType)
		if err := browserContext.Close(); err != nil {
			slog.Error("failed to close browser context created during stop", "browserType", browserType, "error", err)
		}
		return nil, ErrPoolNotRunning
	}
	if !a.track() {
		// The caller gave up before the context arrived. Nobody holds it, so
		// close it rather than track it.
		p.mu.Unlock()
		slog.Debug("closing browser context that arrived after its caller gave up", "browserType", browserType)
		if err := browserContext.Close(); err != nil {
			slog.Error("failed to close abandoned browser context", "browserType", browserType, "error", err)
		}
		// NewContext has stopped reading the result, so this error goes unread.
		return nil, errors.New("browser context creation abandoned by its caller")
	}
	defer p.mu.Unlock()

	// Track context ownership
	p.contextTypes[browserContext] = browserType

	// Update statistics
	if p.stats[browserType] == nil {
		p.stats[browserType] = &BrowserStats{Running: true}
	}
	p.stats[browserType].TotalCreated++
	p.stats[browserType].ActiveContexts++
	p.markRespondingLocked(browserType)

	slog.Debug("browser context created", "browserType", browserType, "activeContexts", p.stats[browserType].ActiveContexts)
	return browserContext, nil
}

// runningWith reports whether the pool is running with browser still serving
// browserType, that is, whether Stop has not run since browser was obtained.
// The caller holds p.mu.
func (p *browserPool) runningWith(browserType BrowserType, browser playwright.Browser) bool {
	return p.running && p.browsers[browserType] == browser
}

// lostSince reports, under the pool lock, whether browser stopped serving
// browserType since it was obtained: ErrPoolNotRunning when Stop has run,
// ErrEngineLost when the engine was lost, and nil otherwise. NewContext uses
// it to tell a failure caused by Stop closing the browser, or by the browser
// disconnecting, from any other failure. A disconnect is reported to the pool
// in the background, so a browser that is no longer connected counts as lost
// before the pool has removed it.
func (p *browserPool) lostSince(browserType BrowserType, browser playwright.Browser) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.running {
		slog.Warn("pool stopped while creating browser context", "browserType", browserType)
		return ErrPoolNotRunning
	}
	if p.browsers[browserType] != browser || !browser.IsConnected() {
		slog.Warn("browser engine lost while creating browser context", "browserType", browserType)
		return ErrEngineLost
	}
	return nil
}

// prepareContext checks the pool is running, launches the browser if needed,
// and builds the context options, all under the pool lock.
func (p *browserPool) prepareContext(browserType BrowserType, opts ContextOptions) (playwright.Browser, playwright.BrowserNewContextOptions, error) {
	contextOpts := playwright.BrowserNewContextOptions{}

	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.running {
		slog.Error("cannot create context: pool not running", "browserType", browserType)
		return nil, contextOpts, ErrPoolNotRunning
	}

	if !isValidBrowserType(browserType) {
		slog.Error("invalid browser type requested", "browserType", browserType)
		return nil, contextOpts, fmt.Errorf("%w: %s", ErrInvalidBrowserType, browserType)
	}

	// Lazy launch browser if not already running
	browser, ok := p.browsers[browserType]
	if !ok {
		slog.Info("lazy-launching browser engine", "browserType", browserType)
		var err error
		browser, err = p.launchBrowser(browserType)
		if err != nil {
			slog.Error("failed to launch browser engine", "browserType", browserType, "error", err)
			return nil, contextOpts, fmt.Errorf("failed to launch %s: %w", browserType, err)
		}
		p.browsers[browserType] = browser
		p.watchDisconnect(browserType, browser)

		version := browser.Version()
		ua, ok := buildUserAgent(browserType, version)
		if !ok {
			slog.Warn("cannot parse browser version; using the fixed default user agent", "browserType", browserType, "version", version)
		}
		p.userAgents[browserType] = ua

		// Initialize stats for this browser type
		if p.stats[browserType] == nil {
			p.stats[browserType] = &BrowserStats{}
		}
		p.stats[browserType].Running = true
		p.publishEnginesLocked()
		slog.Info("browser engine launched", "browserType", browserType)
	}

	// Refuse at once while the engine is unresponsive rather than let the
	// caller wait out its deadline, probing again now and then.
	if h := p.health[browserType]; h != nil && h.unresponsive {
		if p.now().Sub(h.lastProbe) >= p.reprobeInterval {
			p.startProbeLocked(browserType)
		}
		return nil, contextOpts, &EngineUnresponsiveError{BrowserType: browserType}
	}

	// Build context options
	if opts.Viewport != nil {
		contextOpts.Viewport = &playwright.Size{
			Width:  opts.Viewport.Width,
			Height: opts.Viewport.Height,
		}
	}
	// User agent priority: per-session opts > per-browser config > default
	// built from the browser version at launch
	switch {
	case opts.UserAgent != "":
		contextOpts.UserAgent = playwright.String(opts.UserAgent)
	case p.launchOptions[browserType] != nil && p.launchOptions[browserType].UserAgent != "":
		contextOpts.UserAgent = playwright.String(p.launchOptions[browserType].UserAgent)
	default:
		if ua := p.userAgents[browserType]; ua != "" {
			contextOpts.UserAgent = playwright.String(ua)
		}
	}
	if opts.Locale != "" {
		contextOpts.Locale = playwright.String(opts.Locale)
	}
	if opts.TimezoneID != "" {
		contextOpts.TimezoneId = playwright.String(opts.TimezoneID)
	}
	if len(opts.Permissions) > 0 {
		contextOpts.Permissions = opts.Permissions
	}
	if len(opts.ExtraHeaders) > 0 {
		contextOpts.ExtraHttpHeaders = opts.ExtraHeaders
	}

	return browser, contextOpts, nil
}

// CloseContext closes a browser context and updates pool statistics.
func (p *browserPool) CloseContext(ctx context.Context, browserContext playwright.BrowserContext) error {
	slog.Debug("closing browser context")

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	if browserContext == nil {
		slog.Error("cannot close nil browser context")
		return ErrNilBrowserContext
	}
	// Stop tracking the context before closing it, under the lock, so a
	// disconnect handled from here on cannot record it as lost; then forget
	// it in case one already did. A context that fails to close is untracked
	// all the same: nothing would close it later.
	p.mu.Lock()
	if !p.running {
		p.mu.Unlock()
		slog.Error("cannot close context: pool not running")
		return ErrPoolNotRunning
	}
	browserType, tracked := p.contextTypes[browserContext]
	if tracked {
		delete(p.contextTypes, browserContext)
		if stats, ok := p.stats[browserType]; ok {
			stats.ActiveContexts--
			stats.TotalClosed++
		}
	}
	p.mu.Unlock()
	p.forgetLost(browserContext)

	if err := browserContext.Close(); err != nil {
		slog.Error("failed to close browser context", "browserType", browserType, "error", err)
		return fmt.Errorf("failed to close browser context: %w", err)
	}
	if tracked {
		slog.Debug("browser context closed", "browserType", browserType)
	}

	return nil
}

// Stats returns current pool statistics per browser type.
func (p *browserPool) Stats() PoolStats {
	p.mu.RLock()
	defer p.mu.RUnlock()

	result := PoolStats{
		Browsers: make(map[BrowserType]BrowserStats),
	}

	// Return stats for all browser types
	for _, bt := range []BrowserType{BrowserChromium, BrowserFirefox, BrowserWebKit} {
		if stats, ok := p.stats[bt]; ok {
			result.Browsers[bt] = BrowserStats{
				Running:        stats.Running,
				ActiveContexts: stats.ActiveContexts,
				TotalCreated:   stats.TotalCreated,
				TotalClosed:    stats.TotalClosed,
			}
		} else {
			result.Browsers[bt] = BrowserStats{}
		}
	}

	return result
}

// launchBrowser launches the specified browser type with configured options.
func (p *browserPool) launchBrowser(browserType BrowserType) (playwright.Browser, error) {
	launchOpts := playwright.BrowserTypeLaunchOptions{
		Headless: playwright.Bool(p.defaultHeadless),
	}

	// Apply browser-specific options if configured
	if opts, ok := p.launchOptions[browserType]; ok && opts != nil {
		if len(opts.Args) > 0 {
			launchOpts.Args = opts.Args
			slog.Info("applying browser launch args", "browserType", browserType, "args", opts.Args)
		}
		if opts.Headless != nil {
			launchOpts.Headless = opts.Headless
		}
		if opts.SlowMo != nil {
			launchOpts.SlowMo = opts.SlowMo
		}
		if opts.ExecutablePath != "" {
			launchOpts.ExecutablePath = playwright.String(opts.ExecutablePath)
		}
		if opts.Channel != "" {
			launchOpts.Channel = playwright.String(opts.Channel)
			slog.Info("applying browser channel", "browserType", browserType, "channel", opts.Channel)
		}
		if opts.Timeout != nil {
			launchOpts.Timeout = opts.Timeout
		}
	}

	switch browserType {
	case BrowserChromium:
		return p.playwright.Chromium.Launch(launchOpts)
	case BrowserFirefox:
		return p.playwright.Firefox.Launch(launchOpts)
	case BrowserWebKit:
		return p.playwright.WebKit.Launch(launchOpts)
	default:
		return nil, ErrInvalidBrowserType
	}
}

// isValidBrowserType checks if the given browser type is supported.
func isValidBrowserType(bt BrowserType) bool {
	switch bt {
	case BrowserChromium, BrowserFirefox, BrowserWebKit:
		return true
	default:
		return false
	}
}

// SetContextsLostHandler registers the handler told of the contexts a lost
// engine took with it.
func (p *browserPool) SetContextsLostHandler(handler ContextsLostHandler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lostHandler = handler
}

// CheckContext reports, and forgets, a lost context the lost handler did not
// drop.
func (p *browserPool) CheckContext(browserContext playwright.BrowserContext) error {
	p.lostMu.Lock()
	defer p.lostMu.Unlock()
	if _, ok := p.lost[browserContext]; ok {
		delete(p.lost, browserContext)
		return ErrEngineLost
	}
	return nil
}

// forgetLost drops browserContext from the lost set, once it is closed.
func (p *browserPool) forgetLost(browserContext playwright.BrowserContext) {
	p.lostMu.Lock()
	defer p.lostMu.Unlock()
	delete(p.lost, browserContext)
}

// Engines reports the status of each launched engine from the latest
// published snapshot.
func (p *browserPool) Engines() map[BrowserType]EngineStatus {
	engines := make(map[BrowserType]EngineStatus)
	if snapshot := p.engines.Load(); snapshot != nil {
		for browserType, status := range *snapshot {
			engines[browserType] = status
		}
	}
	return engines
}

// publishEnginesLocked publishes the engines' statuses for Engines. The
// caller holds p.mu and calls it after any change to p.browsers or an
// engine's mark.
func (p *browserPool) publishEnginesLocked() {
	engines := make(map[BrowserType]EngineStatus, len(p.browsers))
	for browserType := range p.browsers {
		status := EngineOK
		if h := p.health[browserType]; h != nil && h.unresponsive {
			status = EngineUnresponsive
		}
		engines[browserType] = status
	}
	p.engines.Store(&engines)
}

// watchDisconnect registers the handler that removes browser from the pool
// when it disconnects. The caller holds p.mu.
func (p *browserPool) watchDisconnect(browserType BrowserType, browser playwright.Browser) {
	browser.OnDisconnected(func(playwright.Browser) {
		p.disconnected(browserType, browser)
	})
}

// disconnected handles browser's disconnect event. Playwright delivers events
// and call replies on one dispatch goroutine, and Stop holds the pool lock
// while it waits on browser.Close, so the handling runs in its own goroutine:
// waiting here for the lock would deadlock Stop.
func (p *browserPool) disconnected(browserType BrowserType, browser playwright.Browser) {
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.engineLost(browserType, browser)
	}()
}

// engineLost removes browser's engine from the pool, if it still serves
// browserType, so the next NewContext launches a new one. It drops the
// engine's user agent, probe state, and contexts without closing them, and
// reports the contexts to the lost handler. A late event from a browser the
// pool has already replaced, or one arriving while or after Stop runs,
// changes nothing.
func (p *browserPool) engineLost(browserType BrowserType, browser playwright.Browser) {
	p.mu.Lock()
	if !p.runningWith(browserType, browser) {
		p.mu.Unlock()
		slog.Debug("ignoring disconnect of a browser the pool no longer holds", "browserType", browserType)
		return
	}
	delete(p.browsers, browserType)
	delete(p.userAgents, browserType)
	delete(p.health, browserType)
	var lost []playwright.BrowserContext
	for browserContext, contextType := range p.contextTypes {
		if contextType == browserType {
			lost = append(lost, browserContext)
			delete(p.contextTypes, browserContext)
		}
	}
	if stats, ok := p.stats[browserType]; ok {
		stats.Running = false
		stats.ActiveContexts -= len(lost)
		stats.TotalClosed += len(lost)
	}
	p.publishEnginesLocked()
	handler := p.lostHandler
	// Record the lost contexts before telling the handler, so a session
	// creation that misses the handler finds its context here.
	p.lostMu.Lock()
	for _, browserContext := range lost {
		p.lost[browserContext] = struct{}{}
	}
	p.lostMu.Unlock()
	p.mu.Unlock()

	var dropped []playwright.BrowserContext
	if handler != nil && len(lost) > 0 {
		dropped = handler(browserType, lost)
	}
	p.lostMu.Lock()
	for _, browserContext := range dropped {
		delete(p.lost, browserContext)
	}
	p.lostMu.Unlock()
	slog.Warn("browser engine lost: its browser disconnected; the next session on it relaunches the engine",
		"browserType", browserType, "sessionsDropped", len(dropped))
}

// probeAfterAbandon starts a probe of browserType's engine after a context
// creation on it was abandoned, unless one is running or the engine is
// already unresponsive and was probed within reprobeInterval.
func (p *browserPool) probeAfterAbandon(browserType BrowserType) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.health[browserType]; h != nil && h.unresponsive && p.now().Sub(h.lastProbe) < p.reprobeInterval {
		return
	}
	p.startProbeLocked(browserType)
}

// startProbeLocked starts a probe of browserType's engine unless one is
// running or no engine is launched. The caller holds p.mu.
func (p *browserPool) startProbeLocked(browserType BrowserType) {
	browser, ok := p.browsers[browserType]
	if !p.running || !ok {
		return
	}
	h := p.health[browserType]
	if h == nil {
		h = &engineHealth{}
		p.health[browserType] = h
	}
	if h.probing {
		return
	}
	h.probing = true
	h.lastProbe = p.now()
	slog.Debug("probing browser engine", "browserType", browserType)
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.probe(browserType, browser)
	}()
}

// probe creates and closes an empty context on browser, waiting up to
// p.probeTimeout for the context, and marks the engine unresponsive when it
// does not arrive, or responding when it does. The result is dropped if the
// engine was replaced or the pool stopped meanwhile. A creation still running
// at the timeout finishes in the background and closes its context.
func (p *browserPool) probe(browserType BrowserType, browser playwright.Browser) {
	answered := make(chan error, 1)
	go func() {
		browserContext, err := browser.NewContext()
		answered <- err
		if err == nil {
			if closeErr := browserContext.Close(); closeErr != nil {
				slog.Debug("failed to close probe context", "browserType", browserType, "error", closeErr)
			}
		}
	}()

	timer := time.NewTimer(p.probeTimeout)
	defer timer.Stop()
	var err error
	select {
	case err = <-answered:
	case <-timer.C:
		err = fmt.Errorf("no context within %v", p.probeTimeout)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.runningWith(browserType, browser) {
		return
	}
	if h := p.health[browserType]; h != nil {
		h.probing = false
	}
	if err != nil {
		p.markUnresponsiveLocked(browserType, err)
		return
	}
	p.markRespondingLocked(browserType)
}

// markUnresponsiveLocked marks browserType's engine unresponsive, logging the
// change. The caller holds p.mu.
func (p *browserPool) markUnresponsiveLocked(browserType BrowserType, cause error) {
	h := p.health[browserType]
	if h == nil {
		h = &engineHealth{}
		p.health[browserType] = h
	}
	if h.unresponsive {
		return
	}
	h.unresponsive = true
	p.publishEnginesLocked()
	slog.Error("browser engine is not responding: new sessions on it fail until it answers a probe",
		"browserType", browserType, "error", cause)
}

// markRespondingLocked clears browserType's unresponsive mark, logging the
// change. The caller holds p.mu.
func (p *browserPool) markRespondingLocked(browserType BrowserType) {
	h := p.health[browserType]
	if h == nil || !h.unresponsive {
		return
	}
	h.unresponsive = false
	p.publishEnginesLocked()
	slog.Info("browser engine is responding again", "browserType", browserType)
}
