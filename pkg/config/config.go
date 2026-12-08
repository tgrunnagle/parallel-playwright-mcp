// Package config handles server configuration loading from files and environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	pkgerrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/tools"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/text/language"
	"gopkg.in/yaml.v3"
)

// Default configuration values.
const (
	DefaultHost             = "127.0.0.1"
	DefaultPort             = 3000
	DefaultBrowserType      = "chromium"
	DefaultHeadless         = true
	DefaultSlowMo           = 0
	DefaultMaxTotal         = 50
	DefaultMaxPerPrincipal  = 10
	DefaultTimeout          = 30 * time.Second
	DefaultIdleTimeout      = 15 * time.Minute
	DefaultLogLevel         = "info"
	DefaultLogFormat        = "json"
	DefaultMaxAttempts      = 3
	DefaultInitialBackoff   = 100 * time.Millisecond
	DefaultMaxBackoff       = 5 * time.Second
	DefaultBackoffFactor    = 2.0
	DefaultJitter           = 0.1
	DefaultMaxResponseChars = tools.DefaultMaxResponseChars
	DefaultChallengeWaitMs  = int(tools.DefaultChallengeWait / time.Millisecond)
	DefaultMaxConnections   = 1024

	DefaultMaxConcurrentCalls             = 100
	DefaultMaxConcurrentCallsPerPrincipal = 20
)

// Default profile limits.
const (
	// DefaultMaxProfileBytes caps a saved profile at 5 MiB.
	DefaultMaxProfileBytes = 5 << 20
	// DefaultMaxProfilesPerPrincipal caps the profiles one profile directory
	// holds.
	DefaultMaxProfilesPerPrincipal = 20
)

// DefaultExitWhenUnresponsive leaves the server running when a browser engine
// stops responding.
const DefaultExitWhenUnresponsive = false

// DefaultMaxProcesses caps the browser processes the server runs at once:
// with auth off, where every session has its own process, it is also the
// most sessions at once.
const DefaultMaxProcesses = 10

// Valid values for validation.
var (
	ValidBrowserTypes = []string{"chromium", "firefox", "webkit"}
	ValidLogLevels    = []string{"debug", "info", "warn", "error"}
	ValidLogFormats   = []string{"json", "text"}
)

// Config represents the complete server configuration.
type Config struct {
	Server       ServerConfig  `yaml:"server"`
	Browser      BrowserConfig `yaml:"browser"`
	Session      SessionConfig `yaml:"session"`
	Logging      LoggingConfig `yaml:"logging"`
	Retry        RetrySettings `yaml:"retry"`
	Tools        ToolsConfig   `yaml:"tools"`
	Auth         AuthConfig    `yaml:"auth"`
	EnabledTools []string      `yaml:"enabled_tools"`
}

// AuthConfig controls bearer-token authentication of MCP requests. When
// Enabled, every request to /mcp must carry a JWT issued for Resource by one
// of Issuers.
//
// Example YAML configuration:
//
//	auth:
//	  enabled: true
//	  resource: "https://mcp.example.com/mcp"
//	  issuers:
//	    - issuer: "https://idp.example.com/realms/agents"
//	      audiences: ["https://mcp.example.com/mcp"]  # optional, defaults to [resource]
//	      jwksURI: ""                                 # optional, skips discovery
//	      allowedClients: ["agent-client"]            # optional, default no check
//	      requiredScopes: ["mcp:use"]                 # optional, default no check
//	      requireAccessTokenType: false               # optional, true requires typ at+jwt
type AuthConfig struct {
	Enabled bool `yaml:"enabled"`
	// Resource is the canonical URL of this server's MCP endpoint (RFC 8707,
	// RFC 9728). It names the protected resource metadata URL and is the
	// default token audience.
	Resource string             `yaml:"resource"`
	Issuers  []AuthIssuerConfig `yaml:"issuers"`
}

// AuthIssuerConfig is one OAuth or OIDC issuer whose tokens are accepted.
type AuthIssuerConfig struct {
	// Issuer must equal a token's iss claim exactly.
	Issuer string `yaml:"issuer"`
	// Audiences are the aud values accepted from this issuer; a token must
	// carry at least one. Empty means [Resource]. No entry may be empty or
	// only white space.
	Audiences []string `yaml:"audiences"`
	// JWKSURI, when set, is used for the issuer's keys instead of discovery.
	JWKSURI string `yaml:"jwksURI"`
	// AllowedClients, when set, are the only clients whose tokens are
	// accepted (auth.IssuerConfig.AllowedClients). Empty means no check.
	AllowedClients []string `yaml:"allowedClients"`
	// RequiredScopes, when set, must all be granted to a token
	// (auth.IssuerConfig.RequiredScopes) and are listed in the metadata's
	// scopes_supported. Empty means no check.
	RequiredScopes []string `yaml:"requiredScopes"`
	// RequireAccessTokenType refuses tokens whose typ header is not at+jwt
	// (auth.IssuerConfig.RequireAccessTokenType). Default false.
	RequireAccessTokenType bool `yaml:"requireAccessTokenType"`
}

// ScopesSupported returns the union of every issuer's RequiredScopes, in
// config order, for the protected resource metadata. It is nil when no issuer
// requires a scope.
func (ac *AuthConfig) ScopesSupported() []string {
	var scopes []string
	for _, iss := range ac.Issuers {
		for _, s := range iss.RequiredScopes {
			if !slices.Contains(scopes, s) {
				scopes = append(scopes, s)
			}
		}
	}
	return scopes
}

// EffectiveAudiences returns the audiences accepted from issuer: its own
// list, or [Resource] when it has none.
func (ac *AuthConfig) EffectiveAudiences(issuer AuthIssuerConfig) []string {
	if len(issuer.Audiences) > 0 {
		return issuer.Audiences
	}
	return []string{ac.Resource}
}

// ServerConfig contains HTTP server settings.
type ServerConfig struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	// AllowedOrigins lists the exact browser origins (scheme://host[:port])
	// allowed to call the server. Empty, the default, allows no browser
	// origin, loopback ones included.
	AllowedOrigins []string `yaml:"allowedOrigins"`
	// AllowedHosts lists the Host header values (host or host:port) /mcp
	// accepts besides the loopback names. Empty, the default, checks the Host
	// header only on loopback connections. Non-empty, every /mcp request
	// whose Host is neither a loopback name nor listed gets 403, whatever
	// address it arrived on, which protects a published port against DNS
	// rebinding.
	AllowedHosts []string `yaml:"allowedHosts"`
	// MaxConnections caps the connections the server holds at once. A new
	// connection over the cap waits in the kernel's accept queue until one
	// closes. 0 means no cap; negative is invalid.
	MaxConnections int `yaml:"maxConnections"`
	// AllowUnauthenticated lets the server start with auth off on a
	// non-loopback bind: Host other than localhost, a 127.0.0.0/8 address,
	// or ::1. Set it only when every caller that can reach the address is
	// trusted, as when a container's port is published on 127.0.0.1. It has
	// no effect with auth on or on a loopback bind.
	AllowUnauthenticated bool `yaml:"allowUnauthenticated"`
}

// BindHost returns Host as the address to bind, without one pair of
// surrounding brackets, so an IPv6 host may be written either "::1" or
// "[::1]".
func (sc *ServerConfig) BindHost() string {
	if len(sc.Host) >= 2 && strings.HasPrefix(sc.Host, "[") && strings.HasSuffix(sc.Host, "]") {
		return sc.Host[1 : len(sc.Host)-1]
	}
	return sc.Host
}

// ListenAddr returns the host:port address to listen on, with an IPv6 host
// bracketed, from BindHost and Port.
func (sc *ServerConfig) ListenAddr() string {
	return net.JoinHostPort(sc.BindHost(), strconv.Itoa(sc.Port))
}

// LoopbackBind reports whether Host binds only loopback: localhost, an IP
// address in 127.0.0.0/8, or ::1 (bracketed or not). The empty host, 0.0.0.0,
// ::, and any other name or address bind beyond loopback.
func (sc *ServerConfig) LoopbackBind() bool {
	return auth.IsLoopbackHost(sc.BindHost())
}

// BrowserConfig contains browser-related settings.
type BrowserConfig struct {
	// EnabledTypes lists the browser engines callers may use; any other
	// browserType is refused. It must hold at least one valid type, and
	// DefaultType must be among them.
	EnabledTypes []string `yaml:"enabledTypes"`
	// DefaultType is the engine a call that names no browserType uses,
	// including the temporary session fetch reads a PDF in.
	DefaultType string              `yaml:"defaultType"`
	Headless    bool                `yaml:"headless"`
	SlowMo      int                 `yaml:"slowMo"`
	Chromium    BrowserLaunchConfig `yaml:"chromium"`
	Firefox     BrowserLaunchConfig `yaml:"firefox"`
	WebKit      BrowserLaunchConfig `yaml:"webkit"`
	// ExitWhenUnresponsive makes the server shut down and exit with a
	// non-zero status once a browser engine has been unresponsive for a
	// minute, so a supervisor that restarts it on exit replaces the engine.
	ExitWhenUnresponsive bool `yaml:"exitWhenUnresponsive"`
	// AllowUnsafeArgs lets the server start with launch arguments that weaken
	// isolation between sessions, the unsafe rows of refusedLaunchArgs, in
	// any engine's args; the server then logs a warning listing them. It has
	// no environment variable, and lifts neither the proxy rows nor the
	// Chromium sandbox rule.
	AllowUnsafeArgs bool `yaml:"allowUnsafeArgs"`
	// ChromiumSandbox turns Chromium's sandbox on or off. Nil leaves it to
	// chromium.args: off with a --no-sandbox argument, on otherwise.
	// ChromiumSandboxEnabled gives the value in effect.
	ChromiumSandbox *bool `yaml:"chromiumSandbox"`
	// HideAutomationFlag hides navigator.webdriver from pages in Chromium
	// sessions by launching Chromium with the Blink feature
	// AutomationControlled off; Firefox and WebKit have no switch for it. Nil
	// leaves it to chromium.args: on with a --disable-blink-features argument
	// naming AutomationControlled, off otherwise. HideAutomationFlagEnabled
	// gives the value in effect.
	HideAutomationFlag *bool `yaml:"hideAutomationFlag"`
	// MaxProcesses caps the browser processes the server runs at once. Each
	// principal (auth on) or session (auth off) gets its own process per
	// browser type, which holds one slot from its launch until it exits; a
	// session that needs a launch while every slot is held is refused. It
	// must be at least 1.
	MaxProcesses int `yaml:"maxProcesses"`
	// Locale is the browser locale, such as de-DE, of every session that sets
	// none, temporary sessions included: navigator.language and the
	// Accept-Language header. Empty leaves the host's.
	Locale string `yaml:"locale"`
	// TimezoneID is the IANA time zone, such as Europe/Berlin, of every
	// session that sets none, temporary sessions included. Empty leaves the
	// host's. Validate checks its form only; a zone the browser does not know
	// fails each session that relies on it.
	TimezoneID string `yaml:"timezoneId"`
}

// TypeEnabled reports whether browserType is in EnabledTypes.
func (bc *BrowserConfig) TypeEnabled(browserType string) bool {
	return slices.Contains(bc.EnabledTypes, browserType)
}

// ToBrowserTypes converts the engine settings to the value the tools that
// start sessions share: the enabled engines, in EnabledTypes order without
// repeats, and the default one.
func (bc *BrowserConfig) ToBrowserTypes() *tools.BrowserTypes {
	types := &tools.BrowserTypes{Default: browser.BrowserType(bc.DefaultType)}
	for _, t := range bc.EnabledTypes {
		if bt := browser.BrowserType(t); !slices.Contains(types.Enabled, bt) {
			types.Enabled = append(types.Enabled, bt)
		}
	}
	return types
}

// ChromiumSandboxEnabled reports whether Chromium launches with its sandbox:
// ChromiumSandbox when set; otherwise off when an argument name in
// chromium.args starts "no-sandbox", which keeps a config copied from an
// older shipped file, which passed --no-sandbox, as it was; otherwise on.
func (bc *BrowserConfig) ChromiumSandboxEnabled() bool {
	if bc.ChromiumSandbox != nil {
		return *bc.ChromiumSandbox
	}
	for _, arg := range bc.Chromium.Args {
		if isNoSandboxArg(arg) {
			return false
		}
	}
	return true
}

// HideAutomationFlagEnabled reports whether Chromium launches with
// navigator.webdriver hidden from pages: HideAutomationFlag when set;
// otherwise on when an entry in chromium.args is a --disable-blink-features
// argument naming AutomationControlled, in the forms Chromium honors
// (browser.HidesAutomationFlag), so the argument alone and the setting alone
// launch the same way; otherwise off.
func (bc *BrowserConfig) HideAutomationFlagEnabled() bool {
	if bc.HideAutomationFlag != nil {
		return *bc.HideAutomationFlag
	}
	return slices.ContainsFunc(bc.Chromium.Args, browser.HidesAutomationFlag)
}

// isNoSandboxArg reports whether arg's name starts "no-sandbox".
func isNoSandboxArg(arg string) bool {
	name, ok := launchArgName(arg)
	return ok && strings.HasPrefix(strings.ToLower(name), "no-sandbox")
}

// isDisableSandboxArg reports whether arg's name starts "disable-" and ends
// "-sandbox", such as --disable-setuid-sandbox.
func isDisableSandboxArg(arg string) bool {
	name, ok := launchArgName(arg)
	name = strings.ToLower(name)
	return ok && strings.HasPrefix(name, "disable-") && strings.HasSuffix(name, "-sandbox")
}

// BrowserLaunchConfig contains per-browser launch arguments.
type BrowserLaunchConfig struct {
	Args      []string `yaml:"args"`
	Channel   string   `yaml:"channel"`
	UserAgent string   `yaml:"userAgent"`
}

// SessionConfig contains session management settings.
type SessionConfig struct {
	// MaxTotal caps the browser sessions the server holds at once, across all
	// clients. It is the hard bound on browser resources. It also caps the
	// fetch calls that run at once, with or without a sessionId.
	MaxTotal int `yaml:"maxTotal"`
	// MaxPerPrincipal caps the browser sessions one principal (iss, sub)
	// holds at once, temporary sessions included, and the fetch calls it runs
	// at once. It applies, and is validated, only with auth enabled.
	MaxPerPrincipal int             `yaml:"maxPerPrincipal"`
	DefaultTimeout  time.Duration   `yaml:"defaultTimeout"`
	IdleTimeout     time.Duration   `yaml:"idleTimeout"`
	Timeout         TimeoutSettings `yaml:"timeout"`
	// ProfileDir is the directory saved sign-ins (profiles) are kept in.
	// Empty, the default, disables profiles.
	ProfileDir string `yaml:"profileDir"`
	// MaxProfileBytes caps the size of a saved profile, on save and on load.
	MaxProfileBytes int64 `yaml:"maxProfileBytes"`
	// MaxProfilesPerPrincipal caps the profiles one principal keeps with auth
	// enabled, or the server keeps in total with auth off. Replacing a
	// profile is always allowed.
	MaxProfilesPerPrincipal int `yaml:"maxProfilesPerPrincipal"`
}

// ToProfileConfig converts the session settings to tools.ProfileConfig for the
// profile tools. With auth enabled, each principal's profiles are kept apart.
func (c *Config) ToProfileConfig() *tools.ProfileConfig {
	return &tools.ProfileConfig{
		Dir:          c.Session.ProfileDir,
		PerPrincipal: c.Auth.Enabled,
		MaxBytes:     c.Session.MaxProfileBytes,
		MaxCount:     c.Session.MaxProfilesPerPrincipal,
	}
}

// ToolsConfig contains settings shared by MCP tools.
//
// Example YAML configuration:
//
//	tools:
//	  maxResponseChars: 40000  # Response budget for content tools, in characters
//	  challengeWaitMs: 15000  # Wait for a bot challenge that clears itself, in ms; 0 turns it off
//	  allowPrivateNetwork: false  # Let tools and pages reach private network addresses
//	  allowUpstreamProxy: false  # Let URL-policy requests go through an upstream proxy
//	  maxConcurrentCalls: 100  # Tool calls in flight at once, server-wide
//	  maxConcurrentCallsPerPrincipal: 20  # With auth on only: tool calls one principal has in flight
//	  humanizeInput: false  # click, hover, and fill act like a person: a curved pointer path, key-by-key typing
type ToolsConfig struct {
	MaxResponseChars int `yaml:"maxResponseChars"`
	// ChallengeWaitMs is how long navigate, go_back, go_forward, reload, and
	// navigate_and_extract_text wait, unless a call's challengeWaitMs says
	// otherwise, for a bot challenge that looks like it clears on its own,
	// in milliseconds from 0 to tools.MaxTimeoutMs; 0 turns the wait off.
	ChallengeWaitMs int `yaml:"challengeWaitMs"`
	// MaxConcurrentCalls caps the tool calls in flight at once, across all
	// clients; a call over it is refused at once. It must be at least 1.
	MaxConcurrentCalls int `yaml:"maxConcurrentCalls"`
	// MaxConcurrentCallsPerPrincipal caps the tool calls one principal (iss,
	// sub) has in flight at once. It applies, and is validated, only with auth
	// enabled.
	MaxConcurrentCallsPerPrincipal int `yaml:"maxConcurrentCallsPerPrincipal"`
	// AllowPrivateNetwork lets the tools, and the pages of browser sessions,
	// reach private network addresses: loopback, RFC 1918, link-local,
	// carrier-grade NAT, and unique local addresses. Off by default; while
	// off, every browser connection goes through the egress proxy, which
	// refuses them, the proxy launch arguments in refusedLaunchArgs are
	// refused, and so is starting with an environment variable in
	// refusedLaunchEnv set.
	AllowPrivateNetwork bool `yaml:"allowPrivateNetwork"`
	// AllowUpstreamProxy lets outbound requests the URL policy governs go
	// through an upstream proxy, which resolves host names itself and must
	// deny private destinations. Off by default; while off and
	// AllowPrivateNetwork is off, fetch and the egress proxy refuse a
	// connection the environment (HTTP_PROXY, HTTPS_PROXY, NO_PROXY) would
	// send through a proxy.
	AllowUpstreamProxy bool `yaml:"allowUpstreamProxy"`
	// HumanizeInput makes click and hover move the mouse along a pointer
	// path to a random point in the element's central half before acting
	// there, and fill clear the field and type its value one key at a time
	// with random pauses. Off by default, which leaves the three as
	// Playwright's locator actions; the mouse tools always follow a path.
	HumanizeInput bool `yaml:"humanizeInput"`
}

// ToURLPolicy builds the URL policy the tools and the session manager share.
func (tc *ToolsConfig) ToURLPolicy() *tools.URLPolicy {
	p := tools.NewURLPolicy(tc.AllowPrivateNetwork)
	p.AllowUpstreamProxy = tc.AllowUpstreamProxy
	return p
}

// ToResponseConfig converts ToolsConfig to tools.ResponseConfig for use by content tools.
func (tc *ToolsConfig) ToResponseConfig() *tools.ResponseConfig {
	return &tools.ResponseConfig{
		MaxResponseChars: tc.MaxResponseChars,
		ChallengeWait:    time.Duration(tc.ChallengeWaitMs) * time.Millisecond,
		HumanizeInput:    tc.HumanizeInput,
	}
}

// LoggingConfig contains logging settings.
type LoggingConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// RetrySettings holds retry-related settings for transient failures.
// These settings are loaded from YAML configuration and can be converted
// to errors.RetryConfig using the ToRetryConfig() method.
//
// Example YAML configuration:
//
//	retry:
//	  maxAttempts: 3
//	  initialBackoff: 100ms
//	  maxBackoff: 5s
//	  backoffFactor: 2.0
//	  jitter: 0.1
//	  retryableErrors: [-32002, -32003]  # Optional, defaults to ElementNotFound and Timeout
type RetrySettings struct {
	MaxAttempts     int           `yaml:"maxAttempts"`
	InitialBackoff  time.Duration `yaml:"initialBackoff"`
	MaxBackoff      time.Duration `yaml:"maxBackoff"`
	BackoffFactor   float64       `yaml:"backoffFactor"`
	Jitter          float64       `yaml:"jitter"`
	RetryableErrors []int         `yaml:"retryableErrors,omitempty"`
}

// ToRetryConfig converts RetrySettings to errors.RetryConfig for use with retry operations.
// This method creates a defensive copy of the retryable errors slice to prevent mutations.
//
// Example usage:
//
//	cfg, err := config.Load("config.yaml")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	retryConfig := cfg.Retry.ToRetryConfig()
//	err = errors.WithRetry(ctx, retryConfig, func() error {
//	    return page.Goto(url)
//	})
func (rs *RetrySettings) ToRetryConfig() *pkgerrors.RetryConfig {
	// Create a copy of RetryableErrors to avoid mutations
	retryableErrors := make([]int, len(rs.RetryableErrors))
	copy(retryableErrors, rs.RetryableErrors)

	return &pkgerrors.RetryConfig{
		MaxAttempts:     rs.MaxAttempts,
		InitialBackoff:  rs.InitialBackoff,
		MaxBackoff:      rs.MaxBackoff,
		BackoffFactor:   rs.BackoffFactor,
		Jitter:          rs.Jitter,
		RetryableErrors: retryableErrors,
	}
}

// TimeoutSettings holds timeout-related settings (in milliseconds for YAML convenience).
// These settings are nested under the session configuration section.
//
// Example YAML configuration:
//
//	session:
//	  timeout:
//	    default: 30000      # 30 seconds
//	    navigation: 30000   # 30 seconds
//	    element: 5000       # 5 seconds
//	    script: 30000       # 30 seconds
type TimeoutSettings struct {
	DefaultMs    int `yaml:"default"`    // Default timeout (ms), default: 30000
	NavigationMs int `yaml:"navigation"` // Navigation timeout (ms), default: 30000
	ElementMs    int `yaml:"element"`    // Element wait timeout (ms), default: 5000
	ScriptMs     int `yaml:"script"`     // Script timeout (ms), default: 30000
}

// ToTimeoutConfig converts TimeoutSettings to tools.TimeoutConfig for use with timeout operations.
//
// Example usage:
//
//	cfg, err := config.Load("config.yaml")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	timeoutConfig := cfg.Session.Timeout.ToTimeoutConfig()
func (ts *TimeoutSettings) ToTimeoutConfig() *tools.TimeoutConfig {
	return &tools.TimeoutConfig{
		Default:    time.Duration(ts.DefaultMs) * time.Millisecond,
		Navigation: time.Duration(ts.NavigationMs) * time.Millisecond,
		Element:    time.Duration(ts.ElementMs) * time.Millisecond,
		Script:     time.Duration(ts.ScriptMs) * time.Millisecond,
	}
}

// LoadWithDefaults creates a configuration with all default values set.
func LoadWithDefaults() *Config {
	return &Config{
		Server: ServerConfig{
			Host:           DefaultHost,
			Port:           DefaultPort,
			MaxConnections: DefaultMaxConnections,
		},
		Browser: BrowserConfig{
			EnabledTypes: []string{DefaultBrowserType},
			DefaultType:  DefaultBrowserType,
			Headless:     DefaultHeadless,
			SlowMo:       DefaultSlowMo,
			Chromium:     BrowserLaunchConfig{Args: []string{}},
			Firefox:      BrowserLaunchConfig{Args: []string{}},
			WebKit:       BrowserLaunchConfig{Args: []string{}},

			ExitWhenUnresponsive: DefaultExitWhenUnresponsive,
			MaxProcesses:         DefaultMaxProcesses,
		},
		Session: SessionConfig{
			MaxTotal:        DefaultMaxTotal,
			MaxPerPrincipal: DefaultMaxPerPrincipal,
			DefaultTimeout:  DefaultTimeout,
			IdleTimeout:     DefaultIdleTimeout,

			MaxProfileBytes:         DefaultMaxProfileBytes,
			MaxProfilesPerPrincipal: DefaultMaxProfilesPerPrincipal,
			Timeout: TimeoutSettings{
				DefaultMs:    30000, // 30 seconds
				NavigationMs: 30000, // 30 seconds
				ElementMs:    5000,  // 5 seconds
				ScriptMs:     30000, // 30 seconds
			},
		},
		Logging: LoggingConfig{
			Level:  DefaultLogLevel,
			Format: DefaultLogFormat,
		},
		Retry: RetrySettings{
			MaxAttempts:     DefaultMaxAttempts,
			InitialBackoff:  DefaultInitialBackoff,
			MaxBackoff:      DefaultMaxBackoff,
			BackoffFactor:   DefaultBackoffFactor,
			Jitter:          DefaultJitter,
			RetryableErrors: []int{-32002, -32003}, // CodeElementNotFound, CodeTimeout
		},
		Tools: ToolsConfig{
			MaxResponseChars:               DefaultMaxResponseChars,
			ChallengeWaitMs:                DefaultChallengeWaitMs,
			MaxConcurrentCalls:             DefaultMaxConcurrentCalls,
			MaxConcurrentCallsPerPrincipal: DefaultMaxConcurrentCallsPerPrincipal,
		},
	}
}

// Load reads configuration from the specified path (or default paths) and applies
// environment variable overrides. If path is empty, it checks MCP_CONFIG_PATH env var,
// then falls back to "config.yaml" in the current directory. If the file doesn't exist,
// default values are used.
func Load(path string) (*Config, error) {
	cfg := LoadWithDefaults()

	// Determine config file path
	configPath := path
	if configPath == "" {
		configPath = os.Getenv("MCP_CONFIG_PATH")
	}
	if configPath == "" {
		configPath = "config.yaml"
	}

	// Try to load config file
	data, err := os.ReadFile(configPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("reading config file: %w", err)
		}
		slog.Warn("config file not found, using defaults", "path", configPath)
	} else {
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parsing config file: %w", err)
		}
		warnRemovedKeys(data)
	}

	// Apply environment variable overrides
	if errs := cfg.applyEnvironmentOverrides(); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	// An empty enabled_tools, such as `enabled_tools: []`, serves every tool,
	// as an absent one does, whether or not auth is on.
	if len(cfg.EnabledTools) == 0 {
		cfg.EnabledTools = nil
	}
	if !cfg.Auth.Enabled {
		cfg.skipAuthOnlyTools()
	}

	// Validate configuration
	if errs := cfg.Validate(); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	if err := cfg.CheckLaunchEnvironment(os.LookupEnv); err != nil {
		return nil, err
	}

	return cfg, nil
}

// removedSessionKeys are session settings the server no longer has. A config
// file that still sets one loads, with a warning saying why it is ignored.
var removedSessionKeys = map[string]string{
	"maxPerConnection": "session.maxPerConnection is removed and ignored: with no MCP session to count per, maxTotal is the bound on browser sessions",
}

// authOnlyTools are tool names that are valid in enabled_tools but served only
// with auth enabled. With auth off each is skipped with a warning saying why.
var authOnlyTools = map[string]string{
	"session_list":          "session_list needs auth (auth.enabled): with no owner to scope it to, it would hand out every session handle; skipping it",
	"session_list_profiles": "session_list_profiles needs auth (auth.enabled): with no principal to scope it to, it would list every saved profile name; skipping it",
}

// warnRemovedKeys logs one warning for each removed setting the config file
// still sets. Load runs once per process start, so each warning fires once.
func warnRemovedKeys(data []byte) {
	var raw struct {
		Session map[string]yaml.Node `yaml:"session"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return
	}
	for key, msg := range removedSessionKeys {
		if _, ok := raw.Session[key]; ok {
			slog.Warn(msg, "key", "session."+key, "maxTotal", "session.maxTotal")
		}
	}
}

// skipAuthOnlyTools removes authOnlyTools from EnabledTools, logging one
// warning for each. Load calls it only with auth off. A list left empty by the
// removal enables no tools, rather than every tool as an empty list otherwise
// would.
func (c *Config) skipAuthOnlyTools() {
	if len(c.EnabledTools) == 0 {
		c.EnabledTools = nil
		return
	}
	kept := make([]string, 0, len(c.EnabledTools))
	warned := make(map[string]bool)
	for _, name := range c.EnabledTools {
		if msg, authOnly := authOnlyTools[name]; authOnly {
			if !warned[name] {
				slog.Warn(msg, "tool", name)
				warned[name] = true
			}
			continue
		}
		kept = append(kept, name)
	}
	c.EnabledTools = kept
}

// ToolEnabled reports whether the configuration serves the named tool. A nil
// EnabledTools serves every tool; otherwise only the tools it lists are served.
// An authOnlyTools tool is never served with auth off.
func (c *Config) ToolEnabled(name string) bool {
	if _, authOnly := authOnlyTools[name]; authOnly && !c.Auth.Enabled {
		return false
	}
	return c.EnabledTools == nil || slices.Contains(c.EnabledTools, name)
}

// applyEnvironmentOverrides overlays environment variable values on the configuration.
// Returns a slice of errors for any invalid environment variable values.
func (c *Config) applyEnvironmentOverrides() []error {
	var errs []error

	if host := os.Getenv("MCP_HOST"); host != "" {
		c.Server.Host = host
	}

	if port := os.Getenv("MCP_PORT"); port != "" {
		p, err := strconv.Atoi(port)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid MCP_PORT %q: must be a valid integer", port))
		} else {
			c.Server.Port = p
		}
	}

	if origins := os.Getenv("MCP_ALLOWED_ORIGINS"); origins != "" {
		// Empty entries are kept so Validate refuses them.
		var parsed []string
		for _, origin := range strings.Split(origins, ",") {
			parsed = append(parsed, strings.TrimSpace(origin))
		}
		c.Server.AllowedOrigins = parsed
	}

	if hosts := os.Getenv("MCP_ALLOWED_HOSTS"); hosts != "" {
		// Empty entries are kept so Validate refuses them.
		var parsed []string
		for _, host := range strings.Split(hosts, ",") {
			parsed = append(parsed, strings.TrimSpace(host))
		}
		c.Server.AllowedHosts = parsed
	}

	if headless := os.Getenv("MCP_BROWSER_HEADLESS"); headless != "" {
		val, ok := parseBool(headless)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_BROWSER_HEADLESS %q: must be true/false, 1/0, yes/no, or on/off", headless))
		} else {
			c.Browser.Headless = val
		}
	}

	if types := os.Getenv("MCP_ENABLED_BROWSER_TYPES"); types != "" {
		var parsed []string
		for _, name := range strings.Split(types, ",") {
			if name = strings.TrimSpace(name); name != "" {
				parsed = append(parsed, name)
			}
		}
		c.Browser.EnabledTypes = parsed
	}

	if sandbox := os.Getenv("MCP_CHROMIUM_SANDBOX"); sandbox != "" {
		val, ok := parseBool(sandbox)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_CHROMIUM_SANDBOX %q: must be true/false, 1/0, yes/no, or on/off", sandbox))
		} else {
			c.Browser.ChromiumSandbox = &val
		}
	}

	if hide := os.Getenv("MCP_HIDE_AUTOMATION_FLAG"); hide != "" {
		val, ok := parseBool(hide)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_HIDE_AUTOMATION_FLAG %q: must be true/false, 1/0, yes/no, or on/off", hide))
		} else {
			c.Browser.HideAutomationFlag = &val
		}
	}

	if locale := os.Getenv("MCP_BROWSER_LOCALE"); locale != "" {
		c.Browser.Locale = locale
	}

	if zone := os.Getenv("MCP_BROWSER_TIMEZONE_ID"); zone != "" {
		c.Browser.TimezoneID = zone
	}

	if allow := os.Getenv("MCP_ALLOW_UNAUTHENTICATED"); allow != "" {
		val, ok := parseBool(allow)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_ALLOW_UNAUTHENTICATED %q: must be true/false, 1/0, yes/no, or on/off", allow))
		} else {
			c.Server.AllowUnauthenticated = val
		}
	}

	if exit := os.Getenv("MCP_EXIT_WHEN_UNRESPONSIVE"); exit != "" {
		val, ok := parseBool(exit)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_EXIT_WHEN_UNRESPONSIVE %q: must be true/false, 1/0, yes/no, or on/off", exit))
		} else {
			c.Browser.ExitWhenUnresponsive = val
		}
	}

	if maxProcesses := os.Getenv("MCP_MAX_BROWSER_PROCESSES"); maxProcesses != "" {
		val, err := strconv.Atoi(maxProcesses)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid MCP_MAX_BROWSER_PROCESSES %q: must be a valid integer", maxProcesses))
		} else {
			c.Browser.MaxProcesses = val
		}
	}

	if profileDir := os.Getenv("MCP_PROFILE_DIR"); profileDir != "" {
		c.Session.ProfileDir = profileDir
	}

	if level := os.Getenv("MCP_LOG_LEVEL"); level != "" {
		c.Logging.Level = strings.ToLower(level)
	}

	// Timeout settings
	if defaultTimeout := os.Getenv("MCP_TIMEOUT_DEFAULT"); defaultTimeout != "" {
		val, err := strconv.Atoi(defaultTimeout)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid MCP_TIMEOUT_DEFAULT %q: must be a valid integer", defaultTimeout))
		} else {
			c.Session.Timeout.DefaultMs = val
		}
	}

	if navigationTimeout := os.Getenv("MCP_TIMEOUT_NAVIGATION"); navigationTimeout != "" {
		val, err := strconv.Atoi(navigationTimeout)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid MCP_TIMEOUT_NAVIGATION %q: must be a valid integer", navigationTimeout))
		} else {
			c.Session.Timeout.NavigationMs = val
		}
	}

	if elementTimeout := os.Getenv("MCP_TIMEOUT_ELEMENT"); elementTimeout != "" {
		val, err := strconv.Atoi(elementTimeout)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid MCP_TIMEOUT_ELEMENT %q: must be a valid integer", elementTimeout))
		} else {
			c.Session.Timeout.ElementMs = val
		}
	}

	if scriptTimeout := os.Getenv("MCP_TIMEOUT_SCRIPT"); scriptTimeout != "" {
		val, err := strconv.Atoi(scriptTimeout)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid MCP_TIMEOUT_SCRIPT %q: must be a valid integer", scriptTimeout))
		} else {
			c.Session.Timeout.ScriptMs = val
		}
	}

	if maxChars := os.Getenv("MCP_MAX_RESPONSE_CHARS"); maxChars != "" {
		val, err := strconv.Atoi(maxChars)
		if err != nil || val < 1 {
			errs = append(errs, fmt.Errorf("invalid MCP_MAX_RESPONSE_CHARS %q: must be a positive integer", maxChars))
		} else {
			c.Tools.MaxResponseChars = val
		}
	}

	if wait := os.Getenv("MCP_CHALLENGE_WAIT_MS"); wait != "" {
		val, err := strconv.Atoi(wait)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid MCP_CHALLENGE_WAIT_MS %q: must be a whole number of milliseconds", wait))
		} else {
			c.Tools.ChallengeWaitMs = val
		}
	}

	if allow := os.Getenv("MCP_ALLOW_PRIVATE_NETWORK"); allow != "" {
		val, ok := parseBool(allow)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_ALLOW_PRIVATE_NETWORK %q: must be true/false, 1/0, yes/no, or on/off", allow))
		} else {
			c.Tools.AllowPrivateNetwork = val
		}
	}

	if allow := os.Getenv("MCP_ALLOW_UPSTREAM_PROXY"); allow != "" {
		val, ok := parseBool(allow)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_ALLOW_UPSTREAM_PROXY %q: must be true/false, 1/0, yes/no, or on/off", allow))
		} else {
			c.Tools.AllowUpstreamProxy = val
		}
	}

	if humanize := os.Getenv("MCP_HUMANIZE_INPUT"); humanize != "" {
		val, ok := parseBool(humanize)
		if !ok {
			errs = append(errs, fmt.Errorf("invalid MCP_HUMANIZE_INPUT %q: must be true/false, 1/0, yes/no, or on/off", humanize))
		} else {
			c.Tools.HumanizeInput = val
		}
	}

	if enabledTools := os.Getenv("MCP_ENABLED_TOOLS"); enabledTools != "" {
		var parsed []string
		for _, name := range strings.Split(enabledTools, ",") {
			name = strings.TrimSpace(name)
			if name != "" {
				parsed = append(parsed, name)
			}
		}
		c.EnabledTools = parsed
	}

	return errs
}

// parseBool parses a string as a boolean. Returns the parsed value and true if valid,
// or false and false if the string is not a recognized boolean value.
func parseBool(s string) (bool, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "true", "1", "yes", "on":
		return true, true
	case "false", "0", "no", "off":
		return false, true
	default:
		return false, false
	}
}

// Validate checks configuration values and returns a slice of errors for all invalid values.
// Server.Host is checked only for auth: with auth off, a host that binds
// beyond loopback needs server.allowUnauthenticated. Its form is left to the
// network stack when the server starts.
func (c *Config) Validate() []error {
	var errs []error

	if err := c.validateUnauthenticatedBind(); err != nil {
		errs = append(errs, err)
	}

	// Validate server port
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		errs = append(errs, fmt.Errorf("invalid server port %d: must be between 1 and 65535", c.Server.Port))
	}

	if c.Server.MaxConnections < 0 {
		errs = append(errs, fmt.Errorf("invalid server maxConnections %d: must be 0 (no cap) or more", c.Server.MaxConnections))
	}

	// Validate allowed origins
	for _, origin := range c.Server.AllowedOrigins {
		if err := validateOrigin(origin); err != nil {
			errs = append(errs, err)
		}
	}

	// Validate allowed hosts
	for _, host := range c.Server.AllowedHosts {
		if strings.TrimSpace(host) == "" {
			errs = append(errs, errors.New("invalid allowed host \"\": server.allowedHosts (MCP_ALLOWED_HOSTS) must not have an empty entry"))
		}
	}

	errs = append(errs, c.validateBrowserTypes()...)
	errs = append(errs, c.validateIdentityDefaults()...)

	// Validate slowMo is non-negative
	if c.Browser.SlowMo < 0 {
		errs = append(errs, fmt.Errorf("invalid slowMo %d: must be non-negative", c.Browser.SlowMo))
	}

	// Validate the browser process cap
	if c.Browser.MaxProcesses < 1 {
		errs = append(errs, fmt.Errorf("invalid browser.maxProcesses %d: must be at least 1", c.Browser.MaxProcesses))
	}

	// Validate the session limit
	if c.Session.MaxTotal < 1 {
		errs = append(errs, fmt.Errorf("invalid maxTotal %d: must be at least 1", c.Session.MaxTotal))
	}
	// maxPerPrincipal applies only with auth, so configs without auth that
	// lower maxTotal below its default still load.
	if c.Auth.Enabled && (c.Session.MaxPerPrincipal < 1 || c.Session.MaxPerPrincipal > c.Session.MaxTotal) {
		errs = append(errs, fmt.Errorf("invalid maxPerPrincipal %d: must be at least 1 and at most maxTotal (%d)", c.Session.MaxPerPrincipal, c.Session.MaxTotal))
	}

	// Validate the profile limits
	if c.Session.MaxProfileBytes < 1 {
		errs = append(errs, fmt.Errorf("invalid maxProfileBytes %d: must be at least 1", c.Session.MaxProfileBytes))
	}
	if c.Session.MaxProfilesPerPrincipal < 1 {
		errs = append(errs, fmt.Errorf("invalid maxProfilesPerPrincipal %d: must be at least 1", c.Session.MaxProfilesPerPrincipal))
	}

	// Validate the call limits. The share, like maxPerPrincipal, applies only
	// with auth.
	if c.Tools.MaxConcurrentCalls < 1 {
		errs = append(errs, fmt.Errorf("invalid tools.maxConcurrentCalls %d: must be at least 1", c.Tools.MaxConcurrentCalls))
	}
	if c.Auth.Enabled && (c.Tools.MaxConcurrentCallsPerPrincipal < 1 || c.Tools.MaxConcurrentCallsPerPrincipal > c.Tools.MaxConcurrentCalls) {
		errs = append(errs, fmt.Errorf("invalid tools.maxConcurrentCallsPerPrincipal %d: must be at least 1 and at most tools.maxConcurrentCalls (%d)", c.Tools.MaxConcurrentCallsPerPrincipal, c.Tools.MaxConcurrentCalls))
	}

	// Validate timeout values
	if c.Session.DefaultTimeout <= 0 {
		errs = append(errs, fmt.Errorf("invalid defaultTimeout %v: must be positive", c.Session.DefaultTimeout))
	}
	if c.Session.IdleTimeout <= 0 {
		errs = append(errs, fmt.Errorf("invalid idleTimeout %v: must be positive", c.Session.IdleTimeout))
	}

	// Validate log level
	if !isValidValue(c.Logging.Level, ValidLogLevels) {
		errs = append(errs, fmt.Errorf("invalid log level %q: must be one of %v", c.Logging.Level, ValidLogLevels))
	}

	// Validate log format
	if !isValidValue(c.Logging.Format, ValidLogFormats) {
		errs = append(errs, fmt.Errorf("invalid log format %q: must be one of %v", c.Logging.Format, ValidLogFormats))
	}

	// Validate retry settings
	if c.Retry.MaxAttempts < 1 {
		errs = append(errs, fmt.Errorf("invalid retry maxAttempts %d: must be at least 1 (1 means no retries, just initial attempt)", c.Retry.MaxAttempts))
	}
	if c.Retry.InitialBackoff < 0 {
		errs = append(errs, fmt.Errorf("invalid retry initialBackoff %v: must be non-negative", c.Retry.InitialBackoff))
	}
	if c.Retry.MaxBackoff < 0 {
		errs = append(errs, fmt.Errorf("invalid retry maxBackoff %v: must be non-negative", c.Retry.MaxBackoff))
	}
	if c.Retry.BackoffFactor < 0 {
		errs = append(errs, fmt.Errorf("invalid retry backoffFactor %v: must be non-negative", c.Retry.BackoffFactor))
	}
	if c.Retry.Jitter < 0 || c.Retry.Jitter > 1 {
		errs = append(errs, fmt.Errorf("invalid retry jitter %v: must be between 0.0 and 1.0", c.Retry.Jitter))
	}

	// Validate timeout settings: positive, and no more than a tool call's
	// timeout argument may set
	for _, t := range []struct {
		name string
		ms   int
	}{
		{"default", c.Session.Timeout.DefaultMs},
		{"navigation", c.Session.Timeout.NavigationMs},
		{"element", c.Session.Timeout.ElementMs},
		{"script", c.Session.Timeout.ScriptMs},
	} {
		if t.ms <= 0 {
			errs = append(errs, fmt.Errorf("invalid timeout %s %dms: must be positive", t.name, t.ms))
		} else if t.ms > tools.MaxTimeoutMs {
			errs = append(errs, fmt.Errorf("invalid timeout %s %dms: must be at most %d", t.name, t.ms, tools.MaxTimeoutMs))
		}
	}

	// Validate tools settings
	if c.Tools.MaxResponseChars < 1 {
		errs = append(errs, fmt.Errorf("invalid tools maxResponseChars %d: must be a positive integer", c.Tools.MaxResponseChars))
	}
	if c.Tools.ChallengeWaitMs < 0 || c.Tools.ChallengeWaitMs > tools.MaxTimeoutMs {
		errs = append(errs, fmt.Errorf("invalid tools challengeWaitMs %d: must be from 0 to %d", c.Tools.ChallengeWaitMs, tools.MaxTimeoutMs))
	}

	// Validate enabled_tools
	for _, name := range c.EnabledTools {
		if !isValidValue(name, tools.AllToolNames) {
			errs = append(errs, fmt.Errorf("invalid enabled tool %q: must be one of %v", name, tools.AllToolNames))
		}
	}

	errs = append(errs, c.Auth.validate()...)

	errs = append(errs, c.validateLaunchArgs()...)
	errs = append(errs, c.validateChromiumSandbox()...)
	errs = append(errs, c.validateHideAutomationFlag()...)

	return errs
}

// validateBrowserTypes checks the engine settings: browser.enabledTypes
// holds at least one entry and only valid types, and browser.defaultType is a
// valid type among them. A defaultType that is valid but not enabled names
// both keys.
func (c *Config) validateBrowserTypes() []error {
	var errs []error
	if len(c.Browser.EnabledTypes) == 0 {
		errs = append(errs, fmt.Errorf("invalid browser.enabledTypes: list at least one of %v (MCP_ENABLED_BROWSER_TYPES)", ValidBrowserTypes))
	}
	for _, t := range c.Browser.EnabledTypes {
		if !isValidValue(t, ValidBrowserTypes) {
			errs = append(errs, fmt.Errorf("invalid browser.enabledTypes entry %q: must be one of %v", t, ValidBrowserTypes))
		}
	}
	switch {
	case !isValidValue(c.Browser.DefaultType, ValidBrowserTypes):
		errs = append(errs, fmt.Errorf("invalid browser type %q: browser.defaultType must be one of %v", c.Browser.DefaultType, ValidBrowserTypes))
	case len(c.Browser.EnabledTypes) > 0 && !c.Browser.TypeEnabled(c.Browser.DefaultType):
		errs = append(errs, fmt.Errorf("invalid browser.defaultType %q: it is not in browser.enabledTypes %v; list it there (MCP_ENABLED_BROWSER_TYPES) or choose an enabled type",
			c.Browser.DefaultType, c.Browser.EnabledTypes))
	}
	return errs
}

// validateIdentityDefaults checks browser.locale and browser.timezoneId. A
// locale becomes the Accept-Language header as written, so it must pass the
// header value check, without the error repeating it, and be a BCP 47
// language tag in canonical form naming a language (validLocale). A time zone
// is checked for its form only (validTimezoneID), since the binary embeds no
// zone database.
func (c *Config) validateIdentityDefaults() []error {
	var errs []error
	switch locale := c.Browser.Locale; {
	case locale == "":
	case !httpguts.ValidHeaderFieldValue(locale):
		errs = append(errs, errors.New("invalid browser.locale: it contains a control character (MCP_BROWSER_LOCALE)"))
	case !validLocale(locale):
		errs = append(errs, fmt.Errorf("invalid browser.locale %q: must be a language tag such as en-US or de-DE, written as browsers write it (MCP_BROWSER_LOCALE)", locale))
	}
	switch zone := c.Browser.TimezoneID; {
	case zone == "":
	case !httpguts.ValidHeaderFieldValue(zone):
		errs = append(errs, errors.New("invalid browser.timezoneId: it contains a control character (MCP_BROWSER_TIMEZONE_ID)"))
	case !validTimezoneID(zone):
		errs = append(errs, fmt.Errorf("invalid browser.timezoneId %q: must be UTC or an IANA zone name such as Europe/Berlin or Etc/GMT+5 (MCP_BROWSER_TIMEZONE_ID)", zone))
	}
	return errs
}

// validLocale reports whether locale is a language tag a browser would send:
// it parses, names a language (not und, root, or a private-use tag alone),
// and is already in canonical form, so en_US and EN-us, which
// golang.org/x/text/language accepts, are refused rather than sent as is.
func validLocale(locale string) bool {
	tag, err := language.Parse(locale)
	if err != nil || tag.String() != locale {
		return false
	}
	base, _, _ := tag.Raw()
	return base != language.MustParseBase("und")
}

// validTimezoneID reports whether zone has the form of a time zone Playwright
// may accept: UTC, or an Area/Location name (Etc/GMT+5 among them) of ASCII
// letters, digits, _, -, and +, with / between non-empty parts. Local, which
// names the host's own zone, has no slash and is refused.
func validTimezoneID(zone string) bool {
	if zone == "UTC" {
		return true
	}
	parts := strings.Split(zone, "/")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, r := range part {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '+':
			default:
				return false
			}
		}
	}
	return true
}

// validateChromiumSandbox refuses chromium.args that contradict the sandbox
// setting, naming the argument and browser.chromiumSandbox: a --no-sandbox
// argument while the setting is true, and a --disable-*-sandbox argument
// while the sandbox is on. browser.allowUnsafeArgs lifts neither.
func (c *Config) validateChromiumSandbox() []error {
	var errs []error
	explicit := c.Browser.ChromiumSandbox != nil && *c.Browser.ChromiumSandbox
	on := c.Browser.ChromiumSandboxEnabled()
	for _, arg := range c.Browser.Chromium.Args {
		switch {
		case explicit && isNoSandboxArg(arg):
			errs = append(errs, fmt.Errorf("invalid browser.chromium.args entry %q: it turns off the sandbox browser.chromiumSandbox (MCP_CHROMIUM_SANDBOX) turns on; "+
				"remove it, or set browser.chromiumSandbox: false", arg))
		case on && isDisableSandboxArg(arg):
			errs = append(errs, fmt.Errorf("invalid browser.chromium.args entry %q: it turns off part of the sandbox, which browser.chromiumSandbox (MCP_CHROMIUM_SANDBOX) leaves on; "+
				"remove it, or set browser.chromiumSandbox: false", arg))
		}
	}
	return errs
}

// validateHideAutomationFlag refuses, while browser.hideAutomationFlag is set
// false, a chromium.args entry that hides the automation flag (a
// --disable-blink-features argument naming AutomationControlled), naming the
// argument and browser.hideAutomationFlag; otherwise the argument would
// silently override the setting. browser.allowUnsafeArgs does not lift it.
func (c *Config) validateHideAutomationFlag() []error {
	if c.Browser.HideAutomationFlag == nil || *c.Browser.HideAutomationFlag {
		return nil
	}
	var errs []error
	for _, arg := range c.Browser.Chromium.Args {
		if browser.HidesAutomationFlag(arg) {
			errs = append(errs, fmt.Errorf("invalid browser.chromium.args entry %q: it hides navigator.webdriver from pages, which browser.hideAutomationFlag (MCP_HIDE_AUTOMATION_FLAG) false keeps visible; "+
				"remove AutomationControlled from it, or set browser.hideAutomationFlag: true", arg))
		}
	}
	return errs
}

// refusedLaunchArg is one row of refusedLaunchArgs: the launch arguments it
// matches and why Validate refuses them.
type refusedLaunchArg struct {
	// name is the argument name the row matches, compared ignoring case.
	name string
	// prefix makes the row match every argument name that starts with name.
	prefix bool
	// values, when set, makes the row match only an argument whose value
	// names one of them, compared ignoring case.
	values []string
	// reason says what the argument does, completing "it ...".
	reason string
	// unsafe marks a row that weakens isolation between sessions, refused
	// unless browser.allowUnsafeArgs is set. The other rows send connections
	// around the egress proxy, refused while tools.allowPrivateNetwork is off
	// whatever browser.allowUnsafeArgs says.
	unsafe bool
}

// Reasons for refusing a launch argument.
const (
	reasonAroundProxy    = "would send the browser's connections around the egress proxy that applies the URL policy"
	reasonUDPAroundProxy = "would undo the switches that keep the browser's UDP from leaving around the egress proxy that applies the URL policy"
	reasonControlChannel = "opens a control channel with no authentication"
	reasonIsolation      = "removes isolation between sites or from local files"
	reasonSharedState    = "shares state or code across every session"
)

// refusedLaunchArgs are the browser launch arguments Validate refuses in any
// engine's browser.<engine>.args, with one dash or two (or, as Chromium also
// reads on Windows, "/"), with or without a value. Proxy rows, including the
// WebRTC and QUIC switches that would undo the UDP flags buildLaunchOptions
// adds, apply while tools.allowPrivateNetwork is off; unsafe rows unless
// browser.allowUnsafeArgs is set.
var refusedLaunchArgs = []refusedLaunchArg{
	{name: "proxy-server", reason: reasonAroundProxy},
	{name: "proxy-pac-url", reason: reasonAroundProxy},
	{name: "proxy-bypass-list", reason: reasonAroundProxy},
	{name: "no-proxy-server", reason: reasonAroundProxy},
	{name: "proxy-auto-detect", reason: reasonAroundProxy},
	{name: "force-webrtc-ip-handling-policy", reason: reasonUDPAroundProxy},
	{name: "webrtc-ip-handling-policy", reason: reasonUDPAroundProxy},
	{name: "enable-quic", reason: reasonUDPAroundProxy},

	{name: "remote-debugging-", prefix: true, reason: reasonControlChannel, unsafe: true},
	{name: "remote-allow-origins", prefix: true, reason: reasonControlChannel, unsafe: true},
	{name: "start-debugger-server", prefix: true, reason: reasonControlChannel, unsafe: true},
	{name: "marionette", prefix: true, reason: reasonControlChannel, unsafe: true},

	{name: "disable-web-security", reason: reasonIsolation, unsafe: true},
	{name: "disable-site-isolation-trials", reason: reasonIsolation, unsafe: true},
	{name: "single-process", reason: reasonIsolation, unsafe: true},
	{name: "allow-file-access-from-files", reason: reasonIsolation, unsafe: true},
	{name: "disable-features", values: []string{"IsolateOrigins", "site-per-process", "SitePerProcess"}, reason: reasonIsolation, unsafe: true},

	{name: "user-data-dir", reason: reasonSharedState, unsafe: true},
	{name: "load-extension", reason: reasonSharedState, unsafe: true},
	{name: "disable-extensions-except", reason: reasonSharedState, unsafe: true},
}

// matches reports whether the row matches the launch argument arg.
func (r refusedLaunchArg) matches(arg string) bool {
	name, ok := launchArgName(arg)
	if !ok {
		return false
	}
	name = strings.ToLower(name)
	if r.prefix {
		if !strings.HasPrefix(name, r.name) {
			return false
		}
	} else if name != r.name {
		return false
	}
	if len(r.values) == 0 {
		return true
	}
	_, value, _ := strings.Cut(arg, "=")
	value = strings.ToLower(value)
	for _, v := range r.values {
		if strings.Contains(value, strings.ToLower(v)) {
			return true
		}
	}
	return false
}

// refusedLaunchEnv are the environment variables that would send a
// browser's connections around the egress proxy. While
// tools.allowPrivateNetwork is off, CheckLaunchEnvironment refuses one set
// to any value.
var refusedLaunchEnv = []string{
	// Without it set, Playwright proxies Chromium's loopback connections
	// rather than letting them bypass the proxy.
	"PLAYWRIGHT_DISABLE_FORCED_CHROMIUM_PROXIED_LOOPBACK",
}

// engineArgs pairs each engine's name with its browser.<engine>.args, in a
// fixed order.
func (c *Config) engineArgs() []struct {
	name string
	args []string
} {
	return []struct {
		name string
		args []string
	}{
		{"chromium", c.Browser.Chromium.Args},
		{"firefox", c.Browser.Firefox.Args},
		{"webkit", c.Browser.WebKit.Args},
	}
}

// validateLaunchArgs refuses every browser.<engine>.args entry a row of
// refusedLaunchArgs matches, naming the engine, the argument, the reason, and
// the setting that lifts the row: proxy rows while tools.allowPrivateNetwork
// is off, and unsafe rows unless browser.allowUnsafeArgs is set. An argument
// is refused once, for the first row that matches it.
func (c *Config) validateLaunchArgs() []error {
	var errs []error
	for _, engine := range c.engineArgs() {
		for _, arg := range engine.args {
			if err := c.refusalFor(engine.name, arg); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

// refusalFor returns the error for the first row of refusedLaunchArgs that
// matches arg in browser.<engine>.args and is not lifted by its setting, or
// nil when no row refuses it.
func (c *Config) refusalFor(engine, arg string) error {
	for _, row := range refusedLaunchArgs {
		if !row.matches(arg) {
			continue
		}
		if row.unsafe {
			if c.Browser.AllowUnsafeArgs {
				continue
			}
			return fmt.Errorf("invalid browser.%s.args entry %q: it %s, and every session shares the browser; "+
				"remove it, or set browser.allowUnsafeArgs: true to accept the risk", engine, arg, row.reason)
		}
		if c.Tools.AllowPrivateNetwork {
			continue
		}
		hint := ""
		if row.reason == reasonAroundProxy {
			hint = ". To use an upstream proxy, set HTTP_PROXY or HTTPS_PROXY and tools.allowUpstreamProxy"
		}
		return fmt.Errorf("invalid browser.%s.args entry %q: it %s; "+
			"remove it, or set tools.allowPrivateNetwork (MCP_ALLOW_PRIVATE_NETWORK=true) to run without the proxy%s", engine, arg, row.reason, hint)
	}
	return nil
}

// UnsafeLaunchArgs returns each browser.<engine>.args entry an unsafe row of
// refusedLaunchArgs matches, as "<engine>: <argument>", whether or not
// browser.allowUnsafeArgs lets the server start with them.
func (c *Config) UnsafeLaunchArgs() []string {
	var unsafe []string
	for _, engine := range c.engineArgs() {
		for _, arg := range engine.args {
			for _, row := range refusedLaunchArgs {
				if row.unsafe && row.matches(arg) {
					unsafe = append(unsafe, engine.name+": "+arg)
					break
				}
			}
		}
	}
	return unsafe
}

// launchArgName returns the switch name of a launch argument: the text after
// its "--", "-", or, as Chromium also reads on Windows, "/" prefix, up to any
// "=". It reports false for an argument that is not a switch.
func launchArgName(arg string) (string, bool) {
	name, _, _ := strings.Cut(strings.TrimSpace(arg), "=")
	for _, prefix := range []string{"--", "-", "/"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok && rest != "" {
			return rest, true
		}
	}
	return "", false
}

// CheckLaunchEnvironment refuses, while tools.allowPrivateNetwork is off, an
// environment variable refusedLaunchEnv lists that is set, to any value,
// naming it. lookupEnv reads the environment; Load passes os.LookupEnv.
func (c *Config) CheckLaunchEnvironment(lookupEnv func(string) (string, bool)) error {
	if c.Tools.AllowPrivateNetwork {
		return nil
	}
	var errs []error
	for _, name := range refusedLaunchEnv {
		if _, set := lookupEnv(name); set {
			errs = append(errs, fmt.Errorf("environment variable %s is set: it would let Chromium's loopback connections bypass the egress proxy that applies the URL policy; "+
				"unset it, or set tools.allowPrivateNetwork (MCP_ALLOW_PRIVATE_NETWORK=true) to run without the proxy", name))
		}
	}
	return errors.Join(errs...)
}

// ValidateHeadedDisplay refuses browser.headless false on a host where every
// headed launch would fail: Linux with DISPLAY empty, where the pool gives
// each headed engine its own Xvfb display, and no Xvfb on the PATH. goos is
// the host's operating system (runtime.GOOS), display its DISPLAY, and
// lookPath finds a command as exec.LookPath does. The server calls it at
// startup; Load does not, so a config loads the same on every host.
func (c *Config) ValidateHeadedDisplay(goos, display string, lookPath func(string) (string, error)) error {
	if c.Browser.Headless || !browser.UsesVirtualDisplays(goos, display) {
		return nil
	}
	if _, err := lookPath(browser.XvfbCommand); err == nil {
		return nil
	}
	return fmt.Errorf("invalid browser.headless false: with DISPLAY unset, each headed browser runs on a virtual display of its own, and %s is not on the PATH; "+
		"install Xvfb (the xvfb package), set DISPLAY to a display the browsers may share, or set browser.headless: true (MCP_BROWSER_HEADLESS=true)", browser.XvfbCommand)
}

// validateUnauthenticatedBind refuses auth off on a non-loopback bind unless
// server.allowUnauthenticated says every caller that can reach it is trusted.
// With auth off, any caller that can reach the server can use every tool, and
// with session.profileDir set, every saved profile.
func (c *Config) validateUnauthenticatedBind() error {
	if c.Auth.Enabled || c.Server.AllowUnauthenticated || c.Server.LoopbackBind() {
		return nil
	}
	reach := "use every tool"
	if c.Session.ProfileDir != "" {
		reach = "use every tool and load or overwrite every saved profile"
	}
	return fmt.Errorf("invalid server host %q with auth off: every caller that can reach this address could %s without a token. "+
		"Bind a loopback address (127.0.0.1), turn auth on (auth.enabled), or set server.allowUnauthenticated (MCP_ALLOW_UNAUTHENTICATED=true) "+
		"when only trusted callers can reach it, as when a container's port is published on 127.0.0.1", c.Server.Host, reach)
}

// validate checks the auth section. Nothing is checked while auth is off.
func (ac *AuthConfig) validate() []error {
	if !ac.Enabled {
		return nil
	}
	var errs []error

	if ac.Resource == "" {
		errs = append(errs, errors.New("invalid auth resource: required when auth is enabled"))
	} else if err := validateAuthURL("auth resource", ac.Resource); err != nil {
		errs = append(errs, err)
	}

	if len(ac.Issuers) == 0 {
		errs = append(errs, errors.New("invalid auth issuers: at least one is required when auth is enabled"))
	}
	seen := make(map[string]bool)
	for _, iss := range ac.Issuers {
		if iss.Issuer == "" {
			errs = append(errs, errors.New("invalid auth issuer: issuer is required"))
			continue
		}
		if seen[iss.Issuer] {
			errs = append(errs, fmt.Errorf("invalid auth issuer %q: listed more than once", iss.Issuer))
		}
		seen[iss.Issuer] = true
		if err := validateAuthURL("auth issuer", iss.Issuer); err != nil {
			errs = append(errs, err)
		}
		// An empty audience would let a token whose aud lists an empty
		// string through.
		if slices.ContainsFunc(iss.Audiences, func(a string) bool { return strings.TrimSpace(a) == "" }) {
			errs = append(errs, fmt.Errorf("invalid auth issuer %q: audiences must not contain an empty entry", iss.Issuer))
		}
		errs = append(errs, validateAuthList(iss.Issuer, "allowedClients", iss.AllowedClients, nil)...)
		errs = append(errs, validateAuthList(iss.Issuer, "requiredScopes", iss.RequiredScopes, validateScopeToken)...)
		if iss.JWKSURI != "" {
			if err := validateAuthURL("auth jwksURI", iss.JWKSURI); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

// validateAuthList checks one of an issuer's string lists: no entry may be
// empty or only white space, none may repeat, and each must pass check when
// it is set.
func validateAuthList(issuer, field string, list []string, check func(string) error) []error {
	var errs []error
	seen := make(map[string]bool, len(list))
	for _, entry := range list {
		switch {
		case strings.TrimSpace(entry) == "":
			errs = append(errs, fmt.Errorf("invalid auth issuer %q: %s must not contain an empty entry", issuer, field))
			continue
		case seen[entry]:
			errs = append(errs, fmt.Errorf("invalid auth issuer %q: %s lists %q more than once", issuer, field, entry))
			continue
		}
		seen[entry] = true
		if check != nil {
			if err := check(entry); err != nil {
				errs = append(errs, fmt.Errorf("invalid auth issuer %q: %s entry %q %w", issuer, field, entry, err))
			}
		}
	}
	return errs
}

// validateScopeToken checks that scope is a scope token as RFC 6749 § 3.3
// defines it: one or more of %x21 / %x23-5B / %x5D-7E. The middleware writes
// required scopes into a quoted string in WWW-Authenticate, so the rule also
// keeps out the space, quote, and backslash that would break it.
func validateScopeToken(scope string) error {
	for i := 0; i < len(scope); i++ {
		c := scope[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return errors.New(`is not a scope token (RFC 6749 § 3.3: printable ASCII, no space, " or \)`)
		}
	}
	return nil
}

// validateAuthURL checks that raw is an absolute URL with no query or
// fragment, using https, or http on a loopback host so tests can run locally.
func validateAuthURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return fmt.Errorf("invalid %s %q: must be an absolute URL", field, raw)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return fmt.Errorf("invalid %s %q: must not have a query", field, raw)
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("invalid %s %q: must not have a fragment", field, raw)
	}
	if !auth.SecureTransport(u) {
		return fmt.Errorf("invalid %s %q: must use https (http is allowed only on a loopback host)", field, raw)
	}
	return nil
}

// validateOrigin checks that origin is a browser origin, scheme://host[:port]
// with an http or https scheme and nothing after the host and port, written
// the way a browser sends it in the Origin header: lowercase, an ASCII host
// (punycode for an international name), an IPv6 address in its compressed
// form, and a port in 1-65535 with no leading zeros and no default port. CORS
// compares origins as exact strings, so any other spelling would never match
// and every request from that origin would get 403.
func validateOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid allowed origin %q: must be scheme://host[:port] with an http or https scheme and no path", origin)
	}

	host := u.Hostname()
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return fmt.Errorf("invalid allowed origin %q: write an international host name in its punycode (xn--) form, as a browser sends it", origin)
		}
	}
	host = strings.ToLower(host)
	if strings.HasPrefix(u.Host, "[") {
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return fmt.Errorf("invalid allowed origin %q: %q is not an IP address", origin, host)
		}
		host = "[" + addr.String() + "]"
	}

	// A colon after the host (past any closing bracket) introduces a port.
	if strings.LastIndex(u.Host, ":") > strings.LastIndex(u.Host, "]") {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("invalid allowed origin %q: the port must be a number from 1 to 65535", origin)
		}
		if !(u.Scheme == "http" && port == 80) && !(u.Scheme == "https" && port == 443) {
			host += ":" + strconv.Itoa(port)
		}
	}

	if canonical := u.Scheme + "://" + host; origin != canonical {
		return fmt.Errorf("invalid allowed origin %q: write it as a browser sends it, %q (lowercase, no default port)", origin, canonical)
	}
	return nil
}

// isValidValue checks if a value is in the list of valid values.
func isValidValue(value string, valid []string) bool {
	for _, v := range valid {
		if value == v {
			return true
		}
	}
	return false
}
