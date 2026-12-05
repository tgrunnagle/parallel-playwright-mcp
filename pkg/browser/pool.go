// Package browser provides browser instance pooling for Chromium, Firefox, and WebKit.
package browser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	// ErrBrowserTypeDisabled indicates a context was requested for a browser
	// type outside PoolOptions.EnabledTypes. Nothing is launched.
	ErrBrowserTypeDisabled = errors.New("browser type is not enabled")
	// ErrNilBrowserContext indicates a nil browser context was provided.
	ErrNilBrowserContext = errors.New("browser context is nil")
	// ErrEngineLost indicates the browser engine disconnected, for example
	// because its process crashed, while a context was being created on it or
	// after. The next NewContext for its type launches a new engine.
	ErrEngineLost = errors.New("the browser engine was lost")
	// ErrEngineUnresponsive matches an *EngineUnresponsiveError.
	ErrEngineUnresponsive = errors.New("browser engine is not responding")
	// ErrStorageState indicates the saved storage state (profile) a context
	// was to start from could not be loaded, for example because its file is
	// malformed.
	ErrStorageState = errors.New("failed to load storage state")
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

// AbandonedError reports a context creation whose caller's context ended
// before it finished. The creation goes on in the background, and closes any
// context it gets. It wraps the context's error, so errors.Is matches
// context.DeadlineExceeded or context.Canceled.
type AbandonedError struct {
	// Err is the caller's context error.
	Err error
	// Done is closed once the background creation has ended.
	Done <-chan struct{}
}

// Error implements error.
func (e *AbandonedError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the context's error.
func (e *AbandonedError) Unwrap() error {
	return e.Err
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
// after a context creation on it, abandoned by its caller, has gone
// unanswered for probeTimeout.
const (
	// probeTimeout is how long a probe waits for the engine's new context.
	probeTimeout = 5 * time.Second
	// reprobeInterval is how long after a failed probe's result the pool
	// probes an unresponsive engine again, by itself, until a probe answers.
	reprobeInterval = 10 * time.Second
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

// BuiltinUserAgent returns the fixed default user agent for browserType, the
// one a browser gets when its version cannot be parsed, or "" for an unknown
// type.
func BuiltinUserAgent(browserType BrowserType) string {
	return defaultUserAgents[browserType]
}

// launchedUserAgenter is the part of the concrete pool that UserAgentFunc
// reads. It is not on BrowserPool, so the interface and its fakes stay as
// they are.
type launchedUserAgenter interface {
	LaunchedUserAgent(browserType BrowserType) string
}

// UserAgentFunc returns a function that reports the user agent a new
// browserType context gets without a per-session override, without launching
// the engine or waiting on a launch: configured when it is set, then the
// default the pool built when it last launched the engine, then
// BuiltinUserAgent. A pool other than the one NewBrowserPool returns skips
// the second step.
func UserAgentFunc(pool BrowserPool, browserType BrowserType, configured string) func() string {
	launched, _ := pool.(launchedUserAgenter)
	return func() string {
		if configured != "" {
			return configured
		}
		if launched != nil {
			if ua := launched.LaunchedUserAgent(browserType); ua != "" {
				return ua
			}
		}
		return BuiltinUserAgent(browserType)
	}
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
	// Proxy is the proxy server the context sends every connection through,
	// such as the session's egress listener (http://127.0.0.1:<port>), with
	// no bypass. Empty leaves the launch's proxy, if any, in effect.
	Proxy string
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
	// Sandbox launches Chromium with its sandbox; without it, Playwright adds
	// --no-sandbox. Other engines ignore it. A launch that fails with it is
	// not retried without it.
	Sandbox bool
}

// sandboxLaunchHint is added to the log line of a Chromium launch that fails
// with the sandbox on.
const sandboxLaunchHint = "the Chromium sandbox needs unprivileged user namespaces; allow them (for Docker, a seccomp profile) or set browser.chromiumSandbox: false"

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
	// Proxy is the proxy server every browser is launched with, the egress
	// proxy's sink listener, which refuses every request, so a context
	// created without a proxy of its own reaches nothing. Empty launches
	// browsers with no proxy.
	Proxy string
	// EnabledTypes lists the browser types NewContext serves; a context for
	// any other type returns ErrBrowserTypeDisabled without a launch. Empty
	// serves every type.
	EnabledTypes []BrowserType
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

	// ProbeFailures reports, for each unresponsive engine, its failed-probe
	// streak and when the streak's first probe failed. It never waits on a
	// browser launch.
	ProbeFailures() map[BrowserType]ProbeFailure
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
	// launchedUserAgents holds, by BrowserType, the default user agent built
	// at each engine's latest launch. Unlike userAgents it is kept after the
	// engine stops or is lost, and it is read without mu, so
	// LaunchedUserAgent never waits on a launch.
	launchedUserAgents sync.Map
	// health holds each launched browser's probe state. A browser with no
	// entry has never been probed and counts as ok.
	health          map[playwright.Browser]*engineHealth
	defaultHeadless bool
	// proxy is the proxy server every browser is launched with; "" for none.
	proxy string
	// enabledTypes are the browser types NewContext serves; empty serves
	// every type. It never changes, so it is read without mu.
	enabledTypes []BrowserType
	running      bool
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
	// failures is the snapshot ProbeFailures returns, published with engines.
	failures atomic.Pointer[map[BrowserType]ProbeFailure]

	// now, probeTimeout, and reprobeInterval are time.Now and the probe
	// timing constants; tests replace them.
	now             func() time.Time
	probeTimeout    time.Duration
	reprobeInterval time.Duration
	// background counts the goroutines the pool starts for disconnect events
	// and probes, so tests can wait for them. A pending reprobe timer is not
	// counted; the probe it starts is.
	background sync.WaitGroup
}

// LaunchedUserAgent returns the default user agent the pool built for
// browserType when it last launched that engine, or "" when it never has. It
// does not take the pool's lock, so it never waits on a launch.
func (p *browserPool) LaunchedUserAgent(browserType BrowserType) string {
	ua, _ := p.launchedUserAgents.Load(browserType)
	s, _ := ua.(string)
	return s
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
		health:          make(map[playwright.Browser]*engineHealth),
		lost:            make(map[playwright.BrowserContext]struct{}),
		defaultHeadless: opts.DefaultHeadless,
		proxy:           opts.Proxy,
		enabledTypes:    slices.Clone(opts.EnabledTypes),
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
	for _, h := range p.health {
		h.stopReprobe()
	}
	p.health = make(map[playwright.Browser]*engineHealth)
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
// goroutine and NewContext returns an *AbandonedError wrapping ctx's error as
// soon as ctx ends, whichever step is waiting: the pool lock,
// browser.NewContext, or SetStorageState. The abandoned creation finishes in
// the background, and a context it produces after the caller gave up is
// closed there and never tracked.
func (p *browserPool) NewContext(ctx context.Context, browserType BrowserType, opts ContextOptions) (playwright.BrowserContext, error) {
	slog.Debug("creating new browser context", "browserType", browserType)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	// A disabled type is refused before the pool lock, which a launch of
	// another engine may hold.
	if len(p.enabledTypes) > 0 && !slices.Contains(p.enabledTypes, browserType) {
		slog.Debug("browser type not enabled; context refused", "browserType", browserType)
		return nil, fmt.Errorf("%w: %s", ErrBrowserTypeDisabled, browserType)
	}

	type result struct {
		browserContext playwright.BrowserContext
		err            error
	}
	a := &creation{}
	done := make(chan result, 1)
	// ended is closed once the creation's work has ended, after it closed a
	// context its caller abandoned.
	ended := make(chan struct{})
	// The real clock, not p.now: start sets a real timer in
	// probeIfUnanswered.
	start := time.Now()
	go func() {
		defer close(ended)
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
	slog.Debug("abandoned browser context creation: the call's deadline passed before the browser answered; it finishes in the background",
		"browserType", browserType, "error", ctx.Err())
	// Check whether the engine answers at all, but only once the creation
	// has gone unanswered as long as a probe would wait: the caller's
	// deadline, which can be as short as a millisecond, says nothing about
	// the engine.
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		p.probeIfUnanswered(browserType, start, ended)
	}()
	return nil, &AbandonedError{Err: ctx.Err(), Done: ended}
}

// probeIfUnanswered waits until the abandoned creation that began at start
// has run for probeTimeout and then, if it has not ended, starts a probe of
// browserType's engine. A creation that ends sooner starts none.
func (p *browserPool) probeIfUnanswered(browserType BrowserType, start time.Time, ended <-chan struct{}) {
	timer := time.NewTimer(p.probeTimeout - time.Since(start))
	defer timer.Stop()
	select {
	case <-ended:
		return
	case <-timer.C:
		// Both may be ready when the creation ran past probeTimeout before
		// it was abandoned; one that has ended still counts as answered.
		select {
		case <-ended:
			return
		default:
		}
	}
	// The pool lock may be what the creation waits on; this runs in the
	// background, so waiting for it here holds up no caller.
	p.probeAfterAbandon(browserType)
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
			return nil, fmt.Errorf("%w: %w", ErrStorageState, err)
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
	if h := p.health[browser]; h != nil {
		p.markRespondingLocked(browserType, h)
	}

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
// and builds the context options, all under the pool lock. Every context
// refuses downloads: otherwise the driver writes each one, a page's blob
// downloads included, to a temporary directory on the server's disk.
func (p *browserPool) prepareContext(browserType BrowserType, opts ContextOptions) (playwright.Browser, playwright.BrowserNewContextOptions, error) {
	contextOpts := playwright.BrowserNewContextOptions{AcceptDownloads: playwright.Bool(false)}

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
			attrs := []any{"browserType", browserType, "error", err}
			if browserType == BrowserChromium {
				sandbox := p.launchOptions[browserType] != nil && p.launchOptions[browserType].Sandbox
				attrs = append(attrs, "chromiumSandbox", sandbox)
				if sandbox {
					attrs = append(attrs, "hint", sandboxLaunchHint)
				}
			}
			slog.Error("failed to launch browser engine", attrs...)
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
		p.launchedUserAgents.Store(browserType, ua)

		// Initialize stats for this browser type
		if p.stats[browserType] == nil {
			p.stats[browserType] = &BrowserStats{}
		}
		p.stats[browserType].Running = true
		p.publishEnginesLocked()
		slog.Info("browser engine launched", "browserType", browserType)
	}

	// Refuse at once while the engine is unresponsive rather than let the
	// caller wait out its deadline. The pool's reprobes, not callers, find
	// out when it answers again.
	if p.health[browser].unresponsive() {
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
	if opts.Proxy != "" {
		contextOpts.Proxy = &playwright.Proxy{Server: opts.Proxy}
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
	launchOpts := buildLaunchOptions(browserType, p.defaultHeadless, p.launchOptions[browserType], p.proxy)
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

// chromiumProxyOnlyArgs are added after the configured args of a Chromium
// launch while the egress proxy runs: WebRTC sends no UDP except through a
// proxy, which an HTTP proxy cannot carry, so STUN and ICE over UDP never
// leave the browser and TURN over TCP goes through the proxy; and QUIC
// (HTTP/3) is off, so every HTTP request is a TCP connection the proxy
// judges. --webrtc-ip-handling-policy alone does not stop the UDP.
var chromiumProxyOnlyArgs = []string{
	"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
	"--disable-quic",
}

// firefoxProxyOnlyPref is the Firefox pref set while the egress proxy runs:
// WebRTC gathers candidates only through the proxy, so it sends no UDP and
// TURN over TCP goes through the proxy.
const firefoxProxyOnlyPref = "media.peerconnection.ice.proxy_only"

// buildLaunchOptions builds the options a browserType launch gets: the
// pool's headless default, the configured options, and proxy, the egress
// proxy's sink listener, with no bypass. With a proxy, a Chromium launch
// also gets chromiumProxyOnlyArgs after the configured args, and a Firefox
// launch firefoxProxyOnlyPref, so no UDP leaves the browser around the
// proxy; WebKit has no such switch. An empty proxy sets none of these. A
// Chromium launch whose options set Sandbox gets ChromiumSandbox; no other
// launch sets it.
func buildLaunchOptions(browserType BrowserType, defaultHeadless bool, opts *BrowserLaunchOptions, proxy string) playwright.BrowserTypeLaunchOptions {
	launchOpts := playwright.BrowserTypeLaunchOptions{
		Headless: playwright.Bool(defaultHeadless),
	}

	// Apply browser-specific options if configured
	if opts != nil {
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
		if opts.Sandbox && browserType == BrowserChromium {
			launchOpts.ChromiumSandbox = playwright.Bool(true)
		}
	}
	if proxy != "" {
		launchOpts.Proxy = &playwright.Proxy{Server: proxy}
		switch browserType {
		case BrowserChromium:
			// A new slice, so the configured args are never appended to.
			launchOpts.Args = slices.Concat(launchOpts.Args, chromiumProxyOnlyArgs)
		case BrowserFirefox:
			launchOpts.FirefoxUserPrefs = map[string]any{firefoxProxyOnlyPref: true}
		}
	}
	return launchOpts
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
