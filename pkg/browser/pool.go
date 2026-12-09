// Package browser provides browser instance pooling for Chromium, Firefox, and WebKit.
package browser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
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
	// after. The next NewContext for its type and owner launches a new engine.
	ErrEngineLost = errors.New("the browser engine was lost")
	// ErrEngineUnresponsive matches an *EngineUnresponsiveError.
	ErrEngineUnresponsive = errors.New("browser engine is not responding")
	// ErrStorageState indicates the saved storage state (profile) a context
	// was to start from could not be loaded, for example because its file is
	// malformed.
	ErrStorageState = errors.New("failed to load storage state")
	// ErrProcessLimit matches a *ProcessLimitError.
	ErrProcessLimit = errors.New("browser process limit reached")
)

// EngineUnresponsiveError reports that NewContext refused a context because
// the engine it would be created on failed a probe and has not answered
// since. errors.Is matches it to ErrEngineUnresponsive.
type EngineUnresponsiveError struct {
	// BrowserType is the unresponsive engine's browser type.
	BrowserType BrowserType
	// Owned is set when the engine serves an owner rather than the zero
	// owner: closing the owner's sessions on it lets the pool replace it.
	Owned bool
	// Pending is set when the owner has no browser that closing its sessions
	// would replace: the engine's launch has not returned, or the owner's
	// previous browser of this type has not exited since the pool closed it.
	Pending bool
}

// Error implements error.
func (e *EngineUnresponsiveError) Error() string {
	return fmt.Sprintf("the %s engine is not responding", e.BrowserType)
}

// Is reports whether target is ErrEngineUnresponsive.
func (e *EngineUnresponsiveError) Is(target error) bool {
	return target == ErrEngineUnresponsive
}

// ProcessLimitError reports that NewContext refused a context because it
// needed a launch and every process slot (PoolOptions.MaxProcesses) is held.
// errors.Is matches it to ErrProcessLimit.
type ProcessLimitError struct {
	// Max is the pool's MaxProcesses.
	Max int
}

// Error implements error.
func (e *ProcessLimitError) Error() string {
	return fmt.Sprintf("%s: %d browser processes are in use", ErrProcessLimit, e.Max)
}

// Is reports whether target is ErrProcessLimit.
func (e *ProcessLimitError) Is(target error) bool {
	return target == ErrProcessLimit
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

// EngineStatus is the health of the engines of one browser type, as /health
// reports it.
type EngineStatus string

const (
	// EngineOK is a browser type whose engines are not all unresponsive.
	EngineOK EngineStatus = "ok"
	// EngineUnresponsive is a browser type Engines reports unresponsive.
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
	// While any engine is unresponsive, the pool also probes every other
	// launched engine this often.
	reprobeInterval = 10 * time.Second
)

// Engine exit timing.
const (
	// principalIdleWait is how long a principal's engine stays launched
	// after its last context closes, with no creation waiting on it.
	principalIdleWait = 60 * time.Second
	// exitWait is how long after its close the pool waits for a closed
	// engine's browser to disconnect before it logs that it did not.
	exitWait = 10 * time.Second
	// limitWarnInterval is the least time between two warn lines for
	// process-limit refusals.
	limitWarnInterval = 10 * time.Second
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

// EngineOwner is whom an engine serves: a principal with auth on, or one
// session with auth off. Each owner gets its own browser process per browser
// type. The zero owner shares one engine per type among every caller that
// passes it and its engines never exit by themselves; only direct callers of
// the pool use it. It is comparable.
type EngineOwner struct {
	// Principal is the owning principal, with auth on.
	Principal auth.Principal
	// Session is the owning session's ID, with auth off.
	Session string
	// SessionLogID is Session in the form a log line may carry
	// (session.LogID); the pool logs it in place of Session.
	SessionLogID string
}

// PrincipalOwner returns the owner for principal p's engines.
func PrincipalOwner(p auth.Principal) EngineOwner {
	return EngineOwner{Principal: p}
}

// SessionOwner returns the owner for the session with ID id, logged as
// logID.
func SessionOwner(id, logID string) EngineOwner {
	return EngineOwner{Session: id, SessionLogID: logID}
}

// IsZero reports whether o is the zero owner.
func (o EngineOwner) IsZero() bool {
	return o == EngineOwner{}
}

// logAttrs returns the log attributes that name o: ownerIssuer and
// ownerSubject for a principal, sessionID (its log form) for a session, and
// none for the zero owner.
func (o EngineOwner) logAttrs() []any {
	switch {
	case o.Session != "":
		return []any{"sessionID", o.SessionLogID}
	case o.Principal != (auth.Principal{}):
		return []any{"ownerIssuer", o.Principal.Issuer, "ownerSubject", o.Principal.Subject}
	default:
		return nil
	}
}

// engineKey identifies one engine: a browser type and the owner it serves.
type engineKey struct {
	browserType BrowserType
	owner       EngineOwner
}

// logAttrs returns the log attributes that name the engine.
func (k engineKey) logAttrs() []any {
	return append([]any{"browserType", k.browserType}, k.owner.logAttrs()...)
}

// hostPlatform is the host platform, the server's OS and CPU, as each browser
// writes it in a user agent, so a session's default user agent names the
// machine it runs on.
type hostPlatform struct {
	// chromium and firefox are the platform part inside the parentheses of
	// those browsers' user agents, such as "X11; Linux x86_64".
	chromium string
	firefox  string
	// webkit is WebKit's whole default user agent, which carries no browser
	// version of its own.
	webkit string
}

// webkitMacUserAgent is Safari on macOS, WebKit's default on macOS and, since
// no WebKit browser ships for Windows, on Windows too.
const webkitMacUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7_2) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15"

// webkitLinuxUserAgent is WebKitGTK's (GNOME Web's) default desktop user
// agent for the CPU name machine, as uname reports it. It follows
// buildUserAgentString and platformVersionForUAString in WebKit's
// Source/WebCore/platform/glib/UserAgentGLib.cpp (WebKit main at 0dea5ba):
// the platform is "X11", the OS part is uname's sysname and machine (not
// frozen to one CPU), and the version is a fixed Version/60.5, higher than
// any real Safari on purpose.
func webkitLinuxUserAgent(machine string) string {
	return "Mozilla/5.0 (X11; Linux " + machine + ") AppleWebKit/605.1.15 (KHTML, like Gecko) Version/60.5 Safari/605.1.15"
}

// linuxAMD64 is the linux/amd64 host platform, also used for any host not
// listed in platformFor.
var linuxAMD64 = hostPlatform{
	chromium: "X11; Linux x86_64",
	firefox:  "X11; Linux x86_64",
	webkit:   webkitLinuxUserAgent("x86_64"),
}

// unlistedPlatformWarned is set once platformFor has warned about a host it
// does not list, so the warning is logged once per process.
var unlistedPlatformWarned atomic.Bool

// platformFor returns the host platform for the Go OS and architecture goos
// and goarch (runtime.GOOS, runtime.GOARCH). Chrome's reduced user agent
// writes x86_64 on every Linux CPU; Firefox and WebKitGTK write the real one.
// A host not listed gets the linux/amd64 platform, and the first such call
// logs a warning.
func platformFor(goos, goarch string) hostPlatform {
	switch {
	case goos == "linux" && goarch == "amd64":
		return linuxAMD64
	case goos == "linux" && goarch == "arm64":
		return hostPlatform{
			chromium: "X11; Linux x86_64",
			firefox:  "X11; Linux aarch64",
			webkit:   webkitLinuxUserAgent("aarch64"),
		}
	case goos == "windows":
		return hostPlatform{
			chromium: "Windows NT 10.0; Win64; x64",
			firefox:  "Windows NT 10.0; Win64; x64",
			webkit:   webkitMacUserAgent,
		}
	case goos == "darwin":
		return hostPlatform{
			chromium: "Macintosh; Intel Mac OS X 10_15_7",
			firefox:  "Macintosh; Intel Mac OS X 10.15",
			webkit:   webkitMacUserAgent,
		}
	}
	if unlistedPlatformWarned.CompareAndSwap(false, true) {
		slog.Warn("no user agent platform for this host; default user agents name Linux on x86_64", "goos", goos, "goarch", goarch)
	}
	return linuxAMD64
}

// currentPlatform is the platform of the host the server runs on.
var currentPlatform = sync.OnceValue(func() hostPlatform {
	return platformFor(runtime.GOOS, runtime.GOARCH)
})

// Fallback major versions, for a browser whose version cannot be parsed and
// for BuiltinUserAgent.
const (
	fallbackChromiumMajor = 131
	fallbackFirefoxMajor  = 133
)

// chromiumUserAgent is Chrome's reduced user agent for the major version on
// platform.
func chromiumUserAgent(platform hostPlatform, major int) string {
	return fmt.Sprintf("Mozilla/5.0 (%s) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%d.0.0.0 Safari/537.36", platform.chromium, major)
}

// firefoxUserAgent is Firefox's user agent for the major version on platform.
func firefoxUserAgent(platform hostPlatform, major int) string {
	return fmt.Sprintf("Mozilla/5.0 (%s; rv:%d.0) Gecko/20100101 Firefox/%d.0", platform.firefox, major, major)
}

// fixedUserAgent returns the fixed default user agent for browserType on
// platform, with the fallback version for Chromium and Firefox, or "" for an
// unknown type. It is realistic, so automated sessions appear as normal
// browser traffic.
func fixedUserAgent(browserType BrowserType, platform hostPlatform) string {
	switch browserType {
	case BrowserChromium:
		return chromiumUserAgent(platform, fallbackChromiumMajor)
	case BrowserFirefox:
		return firefoxUserAgent(platform, fallbackFirefoxMajor)
	case BrowserWebKit:
		return platform.webkit
	default:
		return ""
	}
}

// BuiltinUserAgent returns the fixed default user agent for browserType on
// the host platform, the one a browser gets when its version cannot be
// parsed, or "" for an unknown type. It needs no launch.
func BuiltinUserAgent(browserType BrowserType) string {
	return fixedUserAgent(browserType, currentPlatform())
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
// default the pool built when it last launched an engine of the type, then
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
// type and version, as browser.Version() reports it, on platform. Chromium and
// Firefox get their major version in the user agent, so it agrees with the
// browser's own Client Hints brands. WebKit keeps its fixed default. When the
// version cannot be parsed, it returns the fixed default and false.
func buildUserAgent(browserType BrowserType, version string, platform hostPlatform) (string, bool) {
	if browserType != BrowserChromium && browserType != BrowserFirefox {
		return fixedUserAgent(browserType, platform), true
	}
	majorStr, _, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(majorStr)
	if err != nil || major <= 0 {
		return fixedUserAgent(browserType, platform), false
	}
	if browserType == BrowserChromium {
		return chromiumUserAgent(platform, major), true
	}
	return firefoxUserAgent(platform, major), true
}

// Viewport defines browser viewport dimensions.
type Viewport struct {
	// Width is the viewport width in pixels.
	Width int
	// Height is the viewport height in pixels.
	Height int
}

// defaultContextViewport is the viewport of a context whose options set none,
// Playwright's own default, which prepareContext sets explicitly since
// Playwright applies a screen size only with a viewport.
var defaultContextViewport = Viewport{Width: 1280, Height: 720}

// screenSizes are common desktop screen sizes, smallest first, that
// screenForViewport picks from.
var screenSizes = []Viewport{
	{Width: 1366, Height: 768},
	{Width: 1536, Height: 864},
	{Width: 1920, Height: 1080},
	{Width: 2560, Height: 1440},
	{Width: 3840, Height: 2160},
}

// screenToolbarHeight is the room a screen leaves above the viewport for the
// browser's toolbars.
const screenToolbarHeight = 80

// screenForViewport returns the screen size a context with viewport v
// reports, so that screen is larger than the viewport, as on any desktop
// browser: the smallest of screenSizes at least as wide as v and at least
// screenToolbarHeight taller, or, when none is, v's width and its height plus
// screenToolbarHeight.
func screenForViewport(v Viewport) Viewport {
	for _, s := range screenSizes {
		if s.Width >= v.Width && s.Height >= v.Height+screenToolbarHeight {
			return s
		}
	}
	return Viewport{Width: v.Width, Height: v.Height + screenToolbarHeight}
}

// ContextOptions configures a new browser context.
type ContextOptions struct {
	// Headless is reserved for future use. In Playwright, headless mode is a
	// browser-level setting configured via BrowserLaunchOptions, not per-context.
	// This field is currently ignored.
	Headless bool
	// Viewport sets the browser viewport size. If nil, the context gets
	// 1280x720. The screen size is set from it (screenForViewport).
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
	// Owner is whom the context's engine serves: the context is created on
	// the engine of its browser type that serves Owner, launched first if
	// there is none. The zero owner shares one engine per type.
	Owner EngineOwner
}

// BrowserStats holds statistics for a single browser type.
type BrowserStats struct {
	// Running indicates whether an engine of the type is launched.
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
	// Channel specifies the browser distribution channel. A Chromium launch
	// that sets neither Channel nor ExecutablePath gets defaultChromiumChannel.
	// "chromium-headless-shell" launches Playwright's headless shell, whose
	// Client Hints brands include HeadlessChrome.
	Channel string
	// Timeout specifies the maximum time to wait for browser launch in milliseconds.
	Timeout *float64
	// UserAgent overrides the default user agent string for contexts created with this browser.
	UserAgent string
	// Sandbox launches Chromium with its sandbox; without it, Playwright adds
	// --no-sandbox. Other engines ignore it. A launch that fails with it is
	// not retried without it.
	Sandbox bool
	// HideAutomationFlag launches Chromium with the Blink feature
	// AutomationControlled off, so pages read navigator.webdriver as false.
	// Other engines ignore it: they have no switch for it.
	HideAutomationFlag bool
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
	// MaxProcesses caps the process slots: each engine holds one from the
	// start of its launch until its browser disconnects. A NewContext that
	// needs a launch while every slot is held returns a *ProcessLimitError
	// at once. Zero means no cap.
	MaxProcesses int
	// Locale is the locale, such as de-DE, of every context whose
	// ContextOptions.Locale is empty. Empty leaves the browser's own.
	Locale string
	// TimezoneID is the time zone, such as Europe/Berlin, of every context
	// whose ContextOptions.TimezoneID is empty. Empty leaves the browser's
	// own. A zone the browser refuses fails those contexts, or their first
	// page, as a zone in ContextOptions would.
	TimezoneID string
}

// DefaultPoolOptions returns sensible default options.
func DefaultPoolOptions() PoolOptions {
	return PoolOptions{
		DefaultHeadless: true,
	}
}

// BrowserPool manages browser engines, one per browser type and owner, with
// lazy initialization.
type BrowserPool interface {
	// Start initializes the Playwright runtime. Browsers are started lazily
	// on the first NewContext call for each browser type and owner.
	Start(ctx context.Context) error

	// Stop closes all browsers and the Playwright runtime. Should be called
	// during graceful shutdown.
	Stop(ctx context.Context) error

	// NewContext creates an isolated browser context for the specified
	// browser type on the engine that serves opts.Owner. If that engine is
	// not running, it is launched first.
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

	// Engines reports the status of each browser type with a launched
	// engine. It is empty before the first context is created. It never
	// waits on a browser launch.
	Engines() map[BrowserType]EngineStatus

	// ProbeFailures reports, for each browser type Engines reports
	// unresponsive, the failed-probe streak and when the streak's first
	// probe failed. It never waits on a browser launch.
	ProbeFailures() map[BrowserType]ProbeFailure
}

// launch is one engine launch in flight. Callers for the same engine wait on
// done rather than launch again.
type launch struct {
	// done is closed once the launch has returned and its result is set.
	done chan struct{}
	// err is the launch's error, set before done closes. A launch that
	// succeeded leaves its browser in the pool's browsers.
	err error
	// health marks the launch unresponsive once a creation waiting on it
	// went unanswered for probeTimeout; it counts as an unresponsive engine
	// until it returns. The pool lock guards it.
	health *engineHealth
}

// idleTimer is a pending close of an idle principal's engine.
type idleTimer struct {
	stop func() bool
	// expired is set when the wait ended while a creation waited on the
	// engine: the engine is closed once that creation leaves it idle,
	// without a new wait. The pool lock guards it.
	expired bool
}

// launchFunc launches a browser of browserType with opts.
type launchFunc func(pw *playwright.Playwright, browserType BrowserType, opts playwright.BrowserTypeLaunchOptions) (playwright.Browser, error)

// afterFunc runs f after d, as time.AfterFunc does, and returns the function
// that stops it.
type afterFunc func(d time.Duration, f func()) (stop func() bool)

// browserPool is the concrete implementation of BrowserPool.
type browserPool struct {
	mu         sync.RWMutex
	playwright *playwright.Playwright
	// browsers holds each launched engine by browser type and owner.
	browsers map[engineKey]playwright.Browser
	// launches holds each launch in flight by browser type and owner.
	launches map[engineKey]*launch
	stats    map[BrowserType]*BrowserStats
	// contextKeys holds the engine of each tracked context.
	contextKeys   map[playwright.BrowserContext]engineKey
	launchOptions map[BrowserType]*BrowserLaunchOptions
	// userAgents holds the default user agent built at the latest launch of
	// each browser type with an engine launched.
	userAgents map[BrowserType]string
	// launchedUserAgents holds, by BrowserType, the default user agent built
	// at each engine's latest launch. Unlike userAgents it is kept after the
	// engine stops or is lost, and it is read without mu, so
	// LaunchedUserAgent never waits on a launch.
	launchedUserAgents sync.Map
	// health holds each launched browser's probe state. A browser with no
	// entry has never been probed and counts as ok.
	health map[playwright.Browser]*engineHealth
	// waiting counts, per engine, the creations whose callers still wait
	// for them. An engine with a waiting creation is never closed as idle.
	waiting map[engineKey]int
	// idle holds the pending close of each idle principal's engine.
	idle map[engineKey]*idleTimer
	// processes counts the process slots held: launches in flight, launched
	// engines, and closed engines whose browser has not disconnected.
	processes int
	// maxProcesses caps processes; zero means no cap.
	maxProcesses int
	// closing holds the engines the pool closed whose browser has not yet
	// disconnected; each holds its process slot until it does.
	closing map[playwright.Browser]engineKey
	// limitWarned is when a process-limit refusal last logged a warn line.
	limitWarned time.Time
	// sweep is the pending probe of every launched engine, scheduled while
	// any engine is unresponsive.
	sweep           *time.Timer
	defaultHeadless bool
	// proxy is the proxy server every browser is launched with; "" for none.
	proxy string
	// enabledTypes are the browser types NewContext serves; empty serves
	// every type. It never changes, so it is read without mu.
	enabledTypes []BrowserType
	// locale and timezoneID are the defaults for contexts that set none
	// (PoolOptions). They never change, so they are read without mu.
	locale     string
	timezoneID string
	running    bool
	// lostHandler is told of the contexts a lost engine took with it.
	lostHandler ContextsLostHandler

	// lostMu guards lost, the contexts of lost engines that the lost handler
	// did not drop: creations still in flight in the session manager, which
	// CheckContext reports. It is never held across a Playwright call.
	lostMu sync.Mutex
	lost   map[playwright.BrowserContext]struct{}
	// engines is the snapshot Engines returns, published under mu whenever
	// an engine is launched, lost, closed, marked, or cleared, so Engines
	// does not wait on the pool lock.
	engines atomic.Pointer[map[BrowserType]EngineStatus]
	// failures is the snapshot ProbeFailures returns, published with engines.
	failures atomic.Pointer[map[BrowserType]ProbeFailure]

	// virtualDisplays is set when each headed engine gets a virtual display
	// of its own (UsesVirtualDisplays); tests set it.
	virtualDisplays bool
	// startDisplay starts a headed engine's virtual display; tests replace
	// it.
	startDisplay displayStarter
	// displays holds the virtual display of each launched engine that has
	// one, from its launch until its process slot is given back, when the
	// display is stopped after p.mu is released.
	displays map[playwright.Browser]*virtualDisplay
	// displayLaunches counts the launches in flight that start a virtual
	// display, until each has handed its display to the pool or stopped it,
	// so Stop can wait for a display that is not yet in displays.
	displayLaunches sync.WaitGroup

	// launchBrowser launches a browser; tests replace it.
	launchBrowser launchFunc
	// now, afterFunc, probeTimeout, and reprobeInterval are time.Now,
	// time.AfterFunc, and the probe timing constants; tests replace them.
	// afterFunc times the idle wait and the exit wait.
	now             func() time.Time
	afterFunc       afterFunc
	probeTimeout    time.Duration
	reprobeInterval time.Duration
	// background counts the goroutines the pool starts for disconnect events,
	// probes, and engine closes, so tests can wait for them. A pending
	// reprobe timer is not counted; the probe it starts is.
	background sync.WaitGroup
}

// LaunchedUserAgent returns the default user agent the pool built for
// browserType when it last launched an engine of that type, or "" when it
// never has. It does not take the pool's lock, so it never waits on a launch.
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
		browsers:        make(map[engineKey]playwright.Browser),
		launches:        make(map[engineKey]*launch),
		stats:           make(map[BrowserType]*BrowserStats),
		contextKeys:     make(map[playwright.BrowserContext]engineKey),
		launchOptions:   launchOpts,
		userAgents:      make(map[BrowserType]string),
		health:          make(map[playwright.Browser]*engineHealth),
		waiting:         make(map[engineKey]int),
		idle:            make(map[engineKey]*idleTimer),
		maxProcesses:    max(opts.MaxProcesses, 0),
		closing:         make(map[playwright.Browser]engineKey),
		lost:            make(map[playwright.BrowserContext]struct{}),
		defaultHeadless: opts.DefaultHeadless,
		proxy:           opts.Proxy,
		enabledTypes:    slices.Clone(opts.EnabledTypes),
		virtualDisplays: UsesVirtualDisplays(runtime.GOOS, os.Getenv("DISPLAY")),
		startDisplay:    startXvfb,
		displays:        make(map[playwright.Browser]*virtualDisplay),
		locale:          opts.Locale,
		timezoneID:      opts.TimezoneID,
		launchBrowser:   playwrightLaunch,
		now:             time.Now,
		afterFunc: func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		},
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

// Stop closes all browsers and the Playwright runtime, then stops every
// engine's virtual display and waits for them. A launch still in flight
// closes its browser, and stops its display, when it returns; Stop waits for
// that too when the launch started a display.
func (p *browserPool) Stop(ctx context.Context) error {
	slog.Debug("browser pool stopping")

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	// Deferred first so it runs last, once the pool lock is released: the
	// lock is never held across a display's stop. A headed launch still in
	// flight needs the lock to finish, and then stops its own display.
	var displays []*virtualDisplay
	defer func() {
		stopDisplays(displays)
		p.displayLaunches.Wait()
	}()

	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.running {
		slog.Error("browser pool not running")
		return ErrPoolNotRunning
	}

	var errs []error

	// Close all browser contexts first and update statistics
	slog.Debug("closing browser contexts", "count", len(p.contextKeys))
	for browserCtx, key := range p.contextKeys {
		if err := browserCtx.Close(); err != nil {
			slog.Error("failed to close browser context", "browserType", key.browserType, "error", err)
			errs = append(errs, fmt.Errorf("failed to close browser context: %w", err))
		}
		if stats, ok := p.stats[key.browserType]; ok {
			stats.TotalClosed++
		}
	}
	p.contextKeys = make(map[playwright.BrowserContext]engineKey)

	// Close all running browsers
	for key, browser := range p.browsers {
		if browser != nil {
			slog.Debug("closing browser", key.logAttrs()...)
			if err := browser.Close(); err != nil {
				slog.Error("failed to close browser", append(key.logAttrs(), "error", err)...)
				errs = append(errs, fmt.Errorf("failed to close %s: %w", key.browserType, err))
			}
		}
	}
	for _, stats := range p.stats {
		stats.Running = false
		stats.ActiveContexts = 0
	}
	p.browsers = make(map[engineKey]playwright.Browser)
	p.launches = make(map[engineKey]*launch)
	p.userAgents = make(map[BrowserType]string)
	for _, h := range p.health {
		h.stopReprobe()
	}
	p.health = make(map[playwright.Browser]*engineHealth)
	for _, t := range p.idle {
		t.stop()
	}
	p.idle = make(map[engineKey]*idleTimer)
	p.waiting = make(map[engineKey]int)
	p.closing = make(map[playwright.Browser]engineKey)
	p.processes = 0
	for _, d := range p.displays {
		displays = append(displays, d)
	}
	p.displays = make(map[playwright.Browser]*virtualDisplay)
	if p.sweep != nil {
		p.sweep.Stop()
		p.sweep = nil
	}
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

// NewContext creates an isolated browser context for the specified browser
// type on the engine that serves opts.Owner. The pool lock is held to read
// the engine and to update the tracking maps and statistics, but not across
// a launch or browser.NewContext, so one slow launch or context creation does
// not block the pool. Callers for one engine share its one launch. If Stop
// runs while the context is being created, the new context is closed and
// ErrPoolNotRunning is returned.
//
// Playwright's calls take no context, so the creation runs in its own
// goroutine and NewContext returns an *AbandonedError wrapping ctx's error as
// soon as ctx ends, whichever step is waiting: the launch, browser.NewContext,
// or SetStorageState. The abandoned creation finishes in the background, and
// a context it produces after the caller gave up is closed there and never
// tracked.
func (p *browserPool) NewContext(ctx context.Context, browserType BrowserType, opts ContextOptions) (playwright.BrowserContext, error) {
	slog.Debug("creating new browser context", "browserType", browserType)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	// A disabled type is refused before the pool lock.
	if len(p.enabledTypes) > 0 && !slices.Contains(p.enabledTypes, browserType) {
		slog.Debug("browser type not enabled; context refused", "browserType", browserType)
		return nil, fmt.Errorf("%w: %s", ErrBrowserTypeDisabled, browserType)
	}

	type result struct {
		browserContext playwright.BrowserContext
		err            error
	}
	key := engineKey{browserType: browserType, owner: opts.Owner}
	a := &creation{key: key}
	done := make(chan result, 1)
	// ended is closed once the creation's work has ended, after it closed a
	// context its caller abandoned.
	ended := make(chan struct{})
	// The real clock, not p.now: start sets a real timer in
	// probeIfUnanswered.
	start := time.Now()
	go func() {
		defer close(ended)
		// The caller counts as waiting on the engine from here; the lock is
		// taken here rather than in the caller, which Stop may hold up.
		p.mu.Lock()
		p.waitLocked(a)
		p.mu.Unlock()
		c, err := p.createContext(key, opts, a)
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
		// The caller no longer waits, so the creation no longer keeps the
		// engine from closing as idle.
		p.mu.Lock()
		a.left = true
		p.leaveLocked(a)
		p.mu.Unlock()
		p.probeIfUnanswered(key, start, ended)
	}()
	return nil, &AbandonedError{Err: ctx.Err(), Done: ended}
}

// probeIfUnanswered waits until the abandoned creation that began at start
// has run for probeTimeout and then, if it has not ended, starts a probe of
// key's engine. A creation that ends sooner starts none.
func (p *browserPool) probeIfUnanswered(key engineKey, start time.Time, ended <-chan struct{}) {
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
	p.probeAfterAbandon(key)
}

// creation coordinates one NewContext call with the goroutine doing its work,
// so a context is either handed to the caller or closed, never both or neither.
type creation struct {
	// key is the engine the context is created on.
	key engineKey
	// waiting is set while the creation counts in the pool's waiting map:
	// from the start of its work until its caller has its result or gave
	// up. left is set once its caller gave up. The pool lock guards both.
	waiting bool
	left    bool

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

// waitLocked counts a's caller as waiting on its engine, unless it already
// gave up. The caller holds p.mu.
func (p *browserPool) waitLocked(a *creation) {
	if a.left {
		return
	}
	a.waiting = true
	p.waiting[a.key]++
}

// leaveLocked stops counting a's caller as waiting, once, and closes the
// engine if that leaves it idle. The caller holds p.mu.
func (p *browserPool) leaveLocked(a *creation) {
	if !a.waiting {
		return
	}
	a.waiting = false
	if p.waiting[a.key] <= 1 {
		delete(p.waiting, a.key)
	} else {
		p.waiting[a.key]--
	}
	p.closeIfIdleLocked(a.key)
}

// leave is leaveLocked for callers that do not hold p.mu.
func (p *browserPool) leave(a *creation) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leaveLocked(a)
}

// createContext does NewContext's work, waiting on each step: the launch,
// browser.NewContext, WebKit's WebRTC init script while a proxy is in use,
// and SetStorageState. It tracks the context only if a has not been
// abandoned, and closes it otherwise.
func (p *browserPool) createContext(key engineKey, opts ContextOptions, a *creation) (playwright.BrowserContext, error) {
	browserType := key.browserType
	browser, contextOpts, err := p.prepareContext(key, opts, a)
	if err != nil {
		p.leave(a)
		return nil, err
	}

	// Create the browser context without holding the pool lock
	browserContext, err := browser.NewContext(contextOpts)
	if err != nil {
		// Check for a loss before leaving, which may close the engine.
		lostErr := p.lostSince(key, browser)
		p.leave(a)
		if lostErr != nil {
			return nil, lostErr
		}
		slog.Error("failed to create browser context", "browserType", browserType, "error", err)
		return nil, fmt.Errorf("failed to create browser context: %w", err)
	}

	// Remove WebKit's WebRTC before any page opens, the profile load's
	// included.
	if err := p.addWebRTCScript(browserType, opts, browserContext); err != nil {
		return nil, p.failContext(key, browser, browserContext, a, "init script", "failed to add the WebRTC init script", err,
			fmt.Errorf("failed to create browser context: %w", err))
	}

	// Load saved storage state through SetStorageState rather than the
	// StorageStatePath context option: playwright-go parses that option into a
	// struct with no IndexedDB field and drops it, while SetStorageState sends
	// the file's JSON to the driver as is.
	if opts.StorageStatePath != "" {
		if err := browserContext.SetStorageState(opts.StorageStatePath); err != nil {
			// Stop closing the browser mid-load, or the engine crashing,
			// fails SetStorageState too; failContext reports that, not a
			// bad profile.
			return nil, p.failContext(key, browser, browserContext, a, "storage state", "failed to load storage state", err,
				fmt.Errorf("%w: %w", ErrStorageState, err))
		}
	}

	p.mu.Lock()
	if p.running && p.browsers[key] != browser {
		// The engine was lost, or closed, while the context was being
		// created. The context went with it, so it is not closed.
		p.leaveLocked(a)
		p.mu.Unlock()
		slog.Warn("browser engine lost while creating browser context", key.logAttrs()...)
		return nil, ErrEngineLost
	}
	if !p.runningWith(key, browser) {
		// Stop ran while the context was being created. Stop did not see this
		// context, so close it here.
		p.leaveLocked(a)
		p.mu.Unlock()
		slog.Warn("pool stopped while creating browser context; closing it", "browserType", browserType)
		if err := browserContext.Close(); err != nil {
			slog.Error("failed to close browser context created during stop", "browserType", browserType, "error", err)
		}
		return nil, ErrPoolNotRunning
	}
	if !a.track() {
		// The caller gave up before the context arrived. Nobody holds it, so
		// close it rather than track it; then the engine may be idle.
		p.mu.Unlock()
		slog.Debug("closing browser context that arrived after its caller gave up", "browserType", browserType)
		if err := browserContext.Close(); err != nil {
			slog.Error("failed to close abandoned browser context", "browserType", browserType, "error", err)
		}
		p.mu.Lock()
		p.closeIfIdleLocked(key)
		p.mu.Unlock()
		// NewContext has stopped reading the result, so this error goes unread.
		return nil, errCreationAbandoned
	}
	defer p.mu.Unlock()

	// Track context ownership, then stop counting the caller as waiting:
	// the context now keeps the engine from closing.
	p.contextKeys[browserContext] = key
	p.cancelIdleLocked(key)
	p.leaveLocked(a)

	// Update statistics
	if p.stats[browserType] == nil {
		p.stats[browserType] = &BrowserStats{Running: true}
	}
	p.stats[browserType].TotalCreated++
	p.stats[browserType].ActiveContexts++
	if h := p.health[browser]; h != nil {
		p.markRespondingLocked(key, h)
	}

	slog.Debug("browser context created", "browserType", browserType, "activeContexts", p.stats[browserType].ActiveContexts)
	return browserContext, nil
}

// runningWith reports whether the pool is running with browser still serving
// key, that is, whether Stop has not run and the engine has been neither lost
// nor closed since browser was obtained. The caller holds p.mu.
func (p *browserPool) runningWith(key engineKey, browser playwright.Browser) bool {
	return p.running && p.browsers[key] == browser
}

// lostSince reports, under the pool lock, whether browser stopped serving
// key since it was obtained: ErrPoolNotRunning when Stop has run,
// ErrEngineLost when the engine was lost or closed, and nil otherwise.
// NewContext uses it to tell a failure caused by Stop closing the browser,
// or by the browser disconnecting, from any other failure. A disconnect is
// reported to the pool in the background, so a browser that is no longer
// connected counts as lost before the pool has removed it.
func (p *browserPool) lostSince(key engineKey, browser playwright.Browser) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.running {
		slog.Warn("pool stopped while creating browser context", "browserType", key.browserType)
		return ErrPoolNotRunning
	}
	if p.browsers[key] != browser || !browser.IsConnected() {
		slog.Warn("browser engine lost while creating browser context", key.logAttrs()...)
		return ErrEngineLost
	}
	return nil
}

// addWebRTCScript gives browserContext webkitNoWebRTCScript when it is a
// WebKit context and the pool or opts has a proxy, and does nothing
// otherwise.
func (p *browserPool) addWebRTCScript(browserType BrowserType, opts ContextOptions, browserContext playwright.BrowserContext) error {
	if browserType != BrowserWebKit || (opts.Proxy == "" && p.proxy == "") {
		return nil
	}
	return browserContext.AddInitScript(playwright.Script{Content: playwright.String(webkitNoWebRTCScript)})
}

// failContext ends a creation whose context was made but whose step (such
// as "storage state") then failed with err: it closes the context and stops
// counting a's caller as waiting. It returns the pool's stop or the engine's
// loss when one happened meanwhile, since that can fail the step too, and
// otherwise logs failMsg and returns result.
func (p *browserPool) failContext(key engineKey, browser playwright.Browser, browserContext playwright.BrowserContext, a *creation, step, failMsg string, err, result error) error {
	if closeErr := browserContext.Close(); closeErr != nil {
		slog.Error("failed to close browser context after "+step+" error", "browserType", key.browserType, "error", closeErr)
	}
	// Check for a loss before leaving, which may close the engine.
	lostErr := p.lostSince(key, browser)
	p.leave(a)
	if lostErr != nil {
		return lostErr
	}
	slog.Error(failMsg, "browserType", key.browserType, "error", err)
	return result
}

// errCreationAbandoned is returned, unread, by a creation whose caller gave up
// before it needed a launch.
var errCreationAbandoned = errors.New("browser context creation abandoned by its caller")

// prepareContext checks the pool is running, launches key's engine if
// needed, and builds the context options. It holds the pool lock throughout
// except while it launches the engine or waits on another caller's launch of
// it. A creation a, when given, whose caller has given up launches nothing:
// an engine closed as idle once its launch returned, as one no caller waits
// on is, must not be launched again for nobody. Nor does an owner whose
// previous engine of the type has not exited since its close: it gets a
// pending *EngineUnresponsiveError. Every context refuses
// downloads: otherwise the driver writes each one, a page's blob downloads
// included, to a temporary directory on the server's disk.
func (p *browserPool) prepareContext(key engineKey, opts ContextOptions, a *creation) (playwright.Browser, playwright.BrowserNewContextOptions, error) {
	browserType := key.browserType
	contextOpts := playwright.BrowserNewContextOptions{AcceptDownloads: playwright.Bool(false)}

	p.mu.Lock()
	defer p.mu.Unlock()

	var browser playwright.Browser
	for browser == nil {
		if !p.running {
			slog.Error("cannot create context: pool not running", "browserType", browserType)
			return nil, contextOpts, ErrPoolNotRunning
		}
		if !isValidBrowserType(browserType) {
			slog.Error("invalid browser type requested", "browserType", browserType)
			return nil, contextOpts, fmt.Errorf("%w: %s", ErrInvalidBrowserType, browserType)
		}
		if b, ok := p.browsers[key]; ok {
			browser = b
			break
		}
		l, ok := p.launches[key]
		if !ok {
			if a != nil && a.left {
				return nil, contextOpts, errCreationAbandoned
			}
			if p.closingLocked(key) {
				// The owner's previous browser of this type has not exited
				// since its close and still holds a process slot. Refuse
				// rather than launch, so a browser that never exits costs
				// its owner one slot per browser type, not one per close.
				slog.Debug("context refused: the owner's previous browser engine has not exited", key.logAttrs()...)
				return nil, contextOpts, &EngineUnresponsiveError{BrowserType: browserType, Owned: true, Pending: true}
			}
			var err error
			if l, err = p.startLaunchLocked(key); err != nil {
				return nil, contextOpts, err
			}
		} else if l.health.unresponsive() {
			// A launch that has gone unanswered counts as an unresponsive
			// engine: refuse at once rather than queue on it. An owner has
			// no sessions on it yet, so closing them replaces nothing.
			owned := !key.owner.IsZero()
			return nil, contextOpts, &EngineUnresponsiveError{BrowserType: browserType, Owned: owned, Pending: owned}
		}
		// Wait for the launch, this caller's or another's, without the
		// lock, so other engines' callers are not held up.
		p.mu.Unlock()
		<-l.done
		p.mu.Lock()
		if l.err != nil {
			return nil, contextOpts, l.err
		}
		// The loop finds the launched browser, or, if it was lost or
		// closed meanwhile, launches again.
	}

	// Refuse at once while the engine is unresponsive rather than let the
	// caller wait out its deadline. The pool's reprobes, not callers, find
	// out when it answers again.
	if p.health[browser].unresponsive() {
		return nil, contextOpts, &EngineUnresponsiveError{BrowserType: browserType, Owned: !key.owner.IsZero()}
	}

	// Build context options. The viewport is always explicit, since
	// Playwright applies Screen only with one.
	viewport := defaultContextViewport
	if opts.Viewport != nil {
		viewport = *opts.Viewport
	}
	screen := screenForViewport(viewport)
	contextOpts.Viewport = &playwright.Size{Width: viewport.Width, Height: viewport.Height}
	contextOpts.Screen = &playwright.Size{Width: screen.Width, Height: screen.Height}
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
	// A context's own locale and time zone win over the pool's defaults.
	if locale := cmp.Or(opts.Locale, p.locale); locale != "" {
		contextOpts.Locale = playwright.String(locale)
	}
	if zone := cmp.Or(opts.TimezoneID, p.timezoneID); zone != "" {
		contextOpts.TimezoneId = playwright.String(zone)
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

// startLaunchLocked takes a process slot for key's engine, or returns a
// *ProcessLimitError when none is free, and starts its launch in the
// background. A headed launch on a pool with virtualDisplays first starts the
// engine's virtual display and passes it to the launch in DISPLAY and
// XAUTHORITY; a display that fails to start fails the launch. The launch's
// done closes once it has returned and the pool has recorded its result. The
// caller holds p.mu.
func (p *browserPool) startLaunchLocked(key engineKey) (*launch, error) {
	if p.maxProcesses > 0 && p.processes >= p.maxProcesses {
		attrs := append(key.logAttrs(), "maxProcesses", p.maxProcesses)
		slog.Debug("browser process limit reached; context refused", attrs...)
		if now := p.now(); p.limitWarned.IsZero() || now.Sub(p.limitWarned) >= limitWarnInterval {
			p.limitWarned = now
			slog.Warn("browser process limit reached: new owners are refused until a browser process exits; raise browser.maxProcesses with the container's limits", attrs...)
		}
		return nil, &ProcessLimitError{Max: p.maxProcesses}
	}
	p.processes++
	l := &launch{done: make(chan struct{}), health: &engineHealth{}}
	p.launches[key] = l
	pw := p.playwright
	launchOpts := buildLaunchOptions(key.browserType, p.defaultHeadless, p.launchOptions[key.browserType], p.proxy)
	headed := launchOpts.Headless != nil && !*launchOpts.Headless
	var startDisplay displayStarter
	if headed && p.virtualDisplays {
		startDisplay = p.startDisplay
		p.displayLaunches.Add(1)
	}
	slog.Info("lazy-launching browser engine", key.logAttrs()...)
	go func() {
		if startDisplay != nil {
			defer p.displayLaunches.Done()
		}
		var display *virtualDisplay
		var browser playwright.Browser
		var err error
		if startDisplay != nil {
			if display, err = startDisplay(); err != nil {
				err = fmt.Errorf("%w: %w", errVirtualDisplay, err)
			} else {
				launchOpts.Env = display.env()
			}
		}
		if err == nil {
			browser, err = p.launchBrowser(pw, key.browserType, launchOpts)
		}
		p.mu.Lock()
		cleanup := p.finishLaunchLocked(key, l, browser, display, err)
		close(l.done)
		p.mu.Unlock()
		if cleanup != nil {
			cleanup()
		}
	}()
	return l, nil
}

// finishLaunchLocked records the result of l, key's launch, which ran on
// display (nil for none): on success the engine joins the pool with its
// display, and on failure its process slot is given back. It returns the
// cleanup the caller runs once p.mu is released, or nil: a failed launch's
// display is stopped, and a launch that returns after Stop closes its browser
// and then stops its display. The caller holds p.mu.
func (p *browserPool) finishLaunchLocked(key engineKey, l *launch, browser playwright.Browser, display *virtualDisplay, err error) (cleanup func()) {
	browserType := key.browserType
	if p.launches[key] != l {
		// Stop ran during the launch and gave back every slot.
		l.err = ErrPoolNotRunning
		if err != nil {
			return display.stop
		}
		slog.Warn("pool stopped while launching browser engine; closing it", key.logAttrs()...)
		return func() {
			_ = browser.Close()
			display.stop()
		}
	}
	delete(p.launches, key)
	defer p.publishEnginesLocked()
	if l.health.unresponsive() {
		slog.Info("browser engine launch returned after it was marked not responding", key.logAttrs()...)
	}
	if err != nil {
		p.processes--
		attrs := append(key.logAttrs(), "error", err)
		if browserType == BrowserChromium && !errors.Is(err, errVirtualDisplay) {
			sandbox := p.launchOptions[browserType] != nil && p.launchOptions[browserType].Sandbox
			attrs = append(attrs, "chromiumSandbox", sandbox)
			if sandbox {
				attrs = append(attrs, "hint", sandboxLaunchHint)
			}
		}
		slog.Error("failed to launch browser engine", attrs...)
		l.err = fmt.Errorf("failed to launch %s: %w", browserType, err)
		return display.stop
	}
	p.browsers[key] = browser
	if display != nil {
		p.displays[browser] = display
	}
	p.watchDisconnect(key, browser)

	version := browser.Version()
	ua, ok := buildUserAgent(browserType, version, currentPlatform())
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
	attrs := key.logAttrs()
	if display != nil {
		attrs = append(attrs, "display", display.name)
	}
	slog.Info("browser engine launched", attrs...)
	// Every caller may have given up during the launch.
	p.closeIfIdleLocked(key)
	return nil
}

// playwrightLaunch launches a browser of browserType through pw.
func playwrightLaunch(pw *playwright.Playwright, browserType BrowserType, opts playwright.BrowserTypeLaunchOptions) (playwright.Browser, error) {
	if pw == nil {
		return nil, ErrPoolNotRunning
	}
	switch browserType {
	case BrowserChromium:
		return pw.Chromium.Launch(opts)
	case BrowserFirefox:
		return pw.Firefox.Launch(opts)
	case BrowserWebKit:
		return pw.WebKit.Launch(opts)
	default:
		return nil, ErrInvalidBrowserType
	}
}

// CloseContext closes a browser context and updates pool statistics. When
// that leaves a session's engine with no context and no waiting creation, it
// closes the engine instead, which closes the context with it, and waits for
// that close until ctx ends.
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
	key, tracked := p.contextKeys[browserContext]
	var exited <-chan struct{}
	if tracked {
		delete(p.contextKeys, browserContext)
		if stats, ok := p.stats[key.browserType]; ok {
			stats.ActiveContexts--
			stats.TotalClosed++
		}
		exited = p.closeIfIdleLocked(key)
	}
	p.mu.Unlock()
	p.forgetLost(browserContext)

	if exited != nil {
		// The engine's close closes the context; closing the context too
		// could fail on the closing browser.
		select {
		case <-exited:
		case <-ctx.Done():
		}
		slog.Debug("browser context closed with its engine", "browserType", key.browserType)
		return nil
	}

	if err := browserContext.Close(); err != nil {
		slog.Error("failed to close browser context", "browserType", key.browserType, "error", err)
		return fmt.Errorf("failed to close browser context: %w", err)
	}
	if tracked {
		slog.Debug("browser context closed", "browserType", key.browserType)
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

// hasContextsLocked reports whether key's engine has a tracked context. The
// caller holds p.mu.
func (p *browserPool) hasContextsLocked(key engineKey) bool {
	for _, k := range p.contextKeys {
		if k == key {
			return true
		}
	}
	return false
}

// typeRunningLocked reports whether an engine of browserType is launched.
// The caller holds p.mu.
func (p *browserPool) typeRunningLocked(browserType BrowserType) bool {
	for key := range p.browsers {
		if key.browserType == browserType {
			return true
		}
	}
	return false
}

// removeEngineLocked removes key's engine, browser, from the pool's engines:
// its probe state and reprobes, its pending idle close, and its browser
// type's user agent and running flag when it was the type's last engine. It
// leaves the engine's contexts and process slot to the caller. The caller
// holds p.mu.
func (p *browserPool) removeEngineLocked(key engineKey, browser playwright.Browser) {
	delete(p.browsers, key)
	p.health[browser].stopReprobe()
	delete(p.health, browser)
	p.cancelIdleLocked(key)
	if !p.typeRunningLocked(key.browserType) {
		delete(p.userAgents, key.browserType)
		if stats, ok := p.stats[key.browserType]; ok {
			stats.Running = false
		}
	}
}

// closeIfIdleLocked closes key's engine if it has no tracked context and no
// waiting creation: at once for a session's engine, principalIdleWait later
// for a principal's (at once if that wait already ended while a creation
// waited), and never for the zero owner's. It returns a channel
// closed once the browser's close has returned when it closed the engine at
// once, and nil otherwise. The caller holds p.mu.
func (p *browserPool) closeIfIdleLocked(key engineKey) <-chan struct{} {
	browser, ok := p.browsers[key]
	if !ok || key.owner.IsZero() || p.waiting[key] > 0 || p.hasContextsLocked(key) {
		return nil
	}
	if key.owner.Session != "" {
		return p.closeEngineLocked(key, browser)
	}
	if t := p.idle[key]; t != nil {
		if !t.expired {
			return nil
		}
		// The wait ended while a creation waited; that creation has left.
		delete(p.idle, key)
		return p.closeEngineLocked(key, browser)
	}
	t := &idleTimer{}
	t.stop = p.afterFunc(principalIdleWait, func() { p.idleExpired(key, browser, t) })
	p.idle[key] = t
	return nil
}

// cancelIdleLocked cancels key's pending idle close. The caller holds p.mu.
func (p *browserPool) cancelIdleLocked(key engineKey) {
	if t := p.idle[key]; t != nil {
		t.stop()
		delete(p.idle, key)
	}
}

// idleExpired runs principalIdleWait after a principal's engine went idle,
// and closes it if it is still the pool's and still idle. An engine that
// gained a context meanwhile had t cancelled. One with a creation waiting
// keeps t, marked expired, and is closed as soon as that creation leaves it
// idle, without a new wait; a context the creation tracks cancels t.
func (p *browserPool) idleExpired(key engineKey, browser playwright.Browser, t *idleTimer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.idle[key] != t {
		return
	}
	if p.runningWith(key, browser) && p.waiting[key] > 0 && !p.hasContextsLocked(key) {
		t.expired = true
		return
	}
	delete(p.idle, key)
	if !p.runningWith(key, browser) || p.hasContextsLocked(key) {
		return
	}
	p.closeEngineLocked(key, browser)
}

// closeEngineLocked removes key's idle engine from the pool and closes its
// browser in the background. The engine keeps its process slot, and its
// virtual display, until its browser disconnects; one that has not exitWait
// after the close is logged once. It returns a channel closed once the close
// has returned. The caller holds p.mu.
func (p *browserPool) closeEngineLocked(key engineKey, browser playwright.Browser) <-chan struct{} {
	p.removeEngineLocked(key, browser)
	p.closing[browser] = key
	p.publishEnginesLocked()
	slog.Debug("closing browser engine: its owner has no context on it", key.logAttrs()...)

	exited := make(chan struct{})
	p.background.Add(1)
	go func() {
		defer p.background.Done()
		defer close(exited)
		if err := browser.Close(); err != nil {
			slog.Debug("closing browser engine failed", append(key.logAttrs(), "error", err)...)
		}
		// The disconnect event may still be on its way; a browser that
		// reports itself disconnected gives its slot back now.
		if !browser.IsConnected() {
			p.mu.Lock()
			_, display := p.exitedLocked(browser)
			p.mu.Unlock()
			display.stop()
		}
	}()
	p.afterFunc(exitWait, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, ok := p.closing[browser]; ok {
			slog.Error("browser engine did not exit after it was closed; its process slot stays held",
				append(key.logAttrs(), "waited", exitWait)...)
		}
	})
	return exited
}

// closingLocked reports whether an engine of key that the pool closed has not
// yet disconnected. The caller holds p.mu.
func (p *browserPool) closingLocked(key engineKey) bool {
	for _, k := range p.closing {
		if k == key {
			return true
		}
	}
	return false
}

// exitedLocked gives back the process slot of browser, an engine the pool
// closed, once it has disconnected, and reports whether browser was one. It
// returns the engine's virtual display, if any, which the caller stops once
// p.mu is released. The caller holds p.mu.
func (p *browserPool) exitedLocked(browser playwright.Browser) (exited bool, display *virtualDisplay) {
	if _, ok := p.closing[browser]; !ok {
		return false, nil
	}
	delete(p.closing, browser)
	return true, p.releaseSlotLocked(browser)
}

// releaseSlotLocked gives back the process slot of browser, an engine whose
// browser has disconnected, and returns its virtual display, if any, which
// the caller stops once p.mu is released. The caller holds p.mu.
func (p *browserPool) releaseSlotLocked(browser playwright.Browser) *virtualDisplay {
	p.processes--
	display := p.displays[browser]
	delete(p.displays, browser)
	return display
}

// chromiumProxyOnlyArgs are added after the configured args of a Chromium
// launch while the egress proxy runs: WebRTC sends no UDP except through a
// proxy, which an HTTP proxy cannot carry, so STUN and ICE over UDP never
// leave the browser and TURN over TCP goes through the proxy; and QUIC
// (HTTP/3) is off, so every HTTP request is a TCP connection the proxy
// judges. Each build honors one of the two WebRTC switches: the headless
// shell only --force-webrtc-ip-handling-policy, full Chromium (headless or
// headed) only --webrtc-ip-handling-policy, so both are passed.
var chromiumProxyOnlyArgs = []string{
	"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
	"--webrtc-ip-handling-policy=disable_non_proxied_udp",
	"--disable-quic",
}

// firefoxProxyOnlyPref is the Firefox pref set while the egress proxy runs:
// WebRTC gathers candidates only through the proxy, so it sends no UDP and
// TURN over TCP goes through the proxy.
const firefoxProxyOnlyPref = "media.peerconnection.ice.proxy_only"

// The Chromium switch that turns Blink runtime features off, and the feature
// that sets navigator.webdriver to true: the automation flag.
const (
	disableBlinkFeaturesSwitch  = "disable-blink-features"
	automationControlledFeature = "AutomationControlled"
)

// disableBlinkFeaturesValue reports whether the launch argument arg is a
// --disable-blink-features switch, with "--" before its name in any case, and
// returns its value, the text after the first "=". It also reports whether
// arg has an "=". Only the "--" form counts: measured, a one-dash
// -disable-blink-features leaves navigator.webdriver true, and Playwright
// refuses a "/" argument at launch. arg is not trimmed: Chromium reads a
// switch only when "--" begins the argument, so one with leading whitespace
// hides nothing.
func disableBlinkFeaturesValue(arg string) (value string, hasValue, ok bool) {
	name, value, hasValue := strings.Cut(arg, "=")
	rest, cut := strings.CutPrefix(name, "--")
	if !cut || !strings.EqualFold(rest, disableBlinkFeaturesSwitch) {
		return "", false, false
	}
	return value, hasValue, true
}

// namesAutomationControlled reports whether the comma-separated feature list
// value names AutomationControlled, in exactly that case: Chromium matches
// Blink feature names case-sensitively, so automationcontrolled hides nothing.
func namesAutomationControlled(value string) bool {
	for _, feature := range strings.Split(value, ",") {
		if strings.TrimSpace(feature) == automationControlledFeature {
			return true
		}
	}
	return false
}

// HidesAutomationFlag reports whether the Chromium launch argument arg is a
// --disable-blink-features switch whose value names AutomationControlled, in
// the forms Chromium honors (see disableBlinkFeaturesValue and
// namesAutomationControlled), which hides navigator.webdriver from pages.
func HidesAutomationFlag(arg string) bool {
	value, _, ok := disableBlinkFeaturesValue(arg)
	return ok && namesAutomationControlled(value)
}

// withAutomationFlagHidden returns a new slice of the Chromium launch
// arguments args in which the one --disable-blink-features switch Chromium
// reads names AutomationControlled. Chromium keeps only the last copy of a
// repeated switch, so a second switch would drop the features the first
// names: with no such switch in args, it appends
// --disable-blink-features=AutomationControlled; otherwise it adds
// AutomationControlled to the last one's comma-separated list in place,
// keeping its position, or leaves it unchanged when it already names the
// feature. args itself is never modified.
func withAutomationFlagHidden(args []string) []string {
	hidden := slices.Clone(args)
	for i := len(hidden) - 1; i >= 0; i-- {
		value, hasValue, ok := disableBlinkFeaturesValue(hidden[i])
		if !ok {
			continue
		}
		if namesAutomationControlled(value) {
			return hidden
		}
		arg := strings.TrimSpace(hidden[i])
		switch {
		case !hasValue:
			arg += "="
		case strings.TrimSpace(value) != "" && !strings.HasSuffix(arg, ","):
			arg += ","
		}
		hidden[i] = arg + automationControlledFeature
		return hidden
	}
	return append(hidden, "--"+disableBlinkFeaturesSwitch+"="+automationControlledFeature)
}

// webkitNoWebRTCScript is the init script every WebKit context gets while it
// sends its connections through a proxy: it deletes RTCPeerConnection from
// each frame's global before the frame's own scripts run, so a page has no
// WebRTC. WebKit has no switch that keeps WebRTC behind a proxy, and on Linux
// it sends STUN over UDP and makes TURN/TCP connections directly, around
// the proxy (#256).
const webkitNoWebRTCScript = `(() => {
	for (const name of ["RTCPeerConnection", "webkitRTCPeerConnection"]) {
		delete globalThis[name];
	}
})();`

// defaultChromiumChannel is the channel a Chromium launch gets when its
// options name neither a channel nor an executable path: full Chromium, in
// new headless mode when headless. Playwright's own default, the headless
// shell, adds a HeadlessChrome brand to the Sec-CH-UA header and
// navigator.userAgentData.brands of every page, popup, and worker, which
// full Chromium does not (#268).
const defaultChromiumChannel = "chromium"

// buildLaunchOptions builds the options a browserType launch gets: the
// pool's headless default, the configured options, and proxy, the egress
// proxy's sink listener, with no bypass. With a proxy, a Chromium launch
// also gets chromiumProxyOnlyArgs after the configured args, and a Firefox
// launch firefoxProxyOnlyPref, so no UDP leaves the browser around the
// proxy. WebKit has no such switch; createContext gives a WebKit context
// webkitNoWebRTCScript while a proxy is in use. An empty proxy sets none of
// these. A Chromium launch whose options set Sandbox gets ChromiumSandbox;
// no other launch sets it. A Chromium launch whose options set
// HideAutomationFlag gets its args from withAutomationFlagHidden, before
// chromiumProxyOnlyArgs; no other launch changes. A Chromium launch whose
// options, nil included, name neither a channel nor an executable path gets
// defaultChromiumChannel.
func buildLaunchOptions(browserType BrowserType, defaultHeadless bool, opts *BrowserLaunchOptions, proxy string) playwright.BrowserTypeLaunchOptions {
	launchOpts := playwright.BrowserTypeLaunchOptions{
		Headless: playwright.Bool(defaultHeadless),
	}

	// Apply browser-specific options if configured
	if opts != nil {
		if len(opts.Args) > 0 {
			launchOpts.Args = opts.Args
		}
		if opts.HideAutomationFlag && browserType == BrowserChromium {
			launchOpts.Args = withAutomationFlagHidden(opts.Args)
		}
		if len(launchOpts.Args) > 0 {
			slog.Info("applying browser launch args", "browserType", browserType, "args", launchOpts.Args)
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
	if browserType == BrowserChromium && launchOpts.Channel == nil && launchOpts.ExecutablePath == nil {
		launchOpts.Channel = playwright.String(defaultChromiumChannel)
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
