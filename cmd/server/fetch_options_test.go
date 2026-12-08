package main

import (
	"slices"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
)

// TestNewFetchOptions checks that fetch's options come from the
// configuration: the concurrency limit from session.maxTotal, the share from
// session.maxPerPrincipal with auth on and 0 with auth off, and the user agent
// from browser.chromium.userAgent, falling back to the built-in one.
func TestNewFetchOptions(t *testing.T) {
	cfg := config.LoadWithDefaults()
	cfg.Session.MaxTotal = 3
	cfg.Session.MaxPerPrincipal = 2
	cfg.Browser.Chromium.UserAgent = "Configured/1.0"

	opts := newFetchOptions(cfg, nil)
	if opts.MaxConcurrent != 3 {
		t.Errorf("MaxConcurrent = %d, want session.maxTotal (3)", opts.MaxConcurrent)
	}
	if opts.MaxConcurrentPerPrincipal != 0 {
		t.Errorf("MaxConcurrentPerPrincipal with auth off = %d, want 0", opts.MaxConcurrentPerPrincipal)
	}
	authCfg := *cfg
	authCfg.Auth.Enabled = true
	if got := newFetchOptions(&authCfg, nil).MaxConcurrentPerPrincipal; got != 2 {
		t.Errorf("MaxConcurrentPerPrincipal with auth on = %d, want session.maxPerPrincipal (2)", got)
	}
	if opts.UserAgent == nil {
		t.Fatal("UserAgent is nil")
	}
	if got := opts.UserAgent(); got != "Configured/1.0" {
		t.Errorf("user agent = %q, want the configured browser.chromium.userAgent", got)
	}

	cfg.Browser.Chromium.UserAgent = ""
	if got, want := newFetchOptions(cfg, browser.NewBrowserPool()).UserAgent(), browser.BuiltinUserAgent(browser.BrowserChromium); got != want {
		t.Errorf("user agent before Chromium launches = %q, want the built-in %q", got, want)
	}
}

// TestNewCallLimits checks that the call limits come from the configuration:
// the total from tools.maxConcurrentCalls, and the share from
// tools.maxConcurrentCallsPerPrincipal with auth on and 0 with auth off.
func TestNewCallLimits(t *testing.T) {
	cfg := config.LoadWithDefaults()
	cfg.Tools.MaxConcurrentCalls = 7
	cfg.Tools.MaxConcurrentCallsPerPrincipal = 3

	if got := newCallLimits(cfg); got.Total != 7 || got.PerPrincipal != 0 {
		t.Errorf("auth off: %+v, want Total 7 and PerPrincipal 0", *got)
	}
	cfg.Auth.Enabled = true
	if got := newCallLimits(cfg); got.Total != 7 || got.PerPrincipal != 3 {
		t.Errorf("auth on: %+v, want Total 7 and PerPrincipal 3", *got)
	}
}

// TestNewPoolOptions checks that the pool's Chromium options carry the
// sandbox and hideAutomationFlag values in effect, and exist whenever either
// is on, and that the pool gets browser.maxProcesses, browser.locale, and
// browser.timezoneId.
func TestNewPoolOptions(t *testing.T) {
	cfg := config.LoadWithDefaults()
	opts := newPoolOptions(cfg, "http://127.0.0.1:41000")
	if opts.ChromiumOptions == nil || !opts.ChromiumOptions.Sandbox {
		t.Errorf("ChromiumOptions = %+v with no config, want Sandbox true", opts.ChromiumOptions)
	}
	if opts.Proxy != "http://127.0.0.1:41000" || !opts.DefaultHeadless {
		t.Errorf("Proxy, DefaultHeadless = %q, %v; want the sink and true", opts.Proxy, opts.DefaultHeadless)
	}
	if opts.FirefoxOptions != nil || opts.WebKitOptions != nil {
		t.Errorf("Firefox, WebKit options = %+v, %+v; want none", opts.FirefoxOptions, opts.WebKitOptions)
	}
	if want := []browser.BrowserType{browser.BrowserChromium}; !slices.Equal(opts.EnabledTypes, want) {
		t.Errorf("EnabledTypes = %v, want %v", opts.EnabledTypes, want)
	}
	if opts.MaxProcesses != config.DefaultMaxProcesses {
		t.Errorf("MaxProcesses = %d, want %d", opts.MaxProcesses, config.DefaultMaxProcesses)
	}
	if opts.Locale != "" || opts.TimezoneID != "" {
		t.Errorf("Locale, TimezoneID = %q, %q with no config, want empty", opts.Locale, opts.TimezoneID)
	}
	cfg.Browser.Locale, cfg.Browser.TimezoneID = "de-DE", "Europe/Berlin"
	if opts := newPoolOptions(cfg, ""); opts.Locale != "de-DE" || opts.TimezoneID != "Europe/Berlin" {
		t.Errorf("Locale, TimezoneID = %q, %q; want browser.locale and browser.timezoneId", opts.Locale, opts.TimezoneID)
	}
	cfg.Browser.EnabledTypes = []string{"webkit", "chromium"}
	if want := []browser.BrowserType{browser.BrowserWebKit, browser.BrowserChromium}; !slices.Equal(newPoolOptions(cfg, "").EnabledTypes, want) {
		t.Errorf("EnabledTypes = %v, want %v", newPoolOptions(cfg, "").EnabledTypes, want)
	}

	cfg.Browser.ChromiumSandbox = new(false)
	if opts := newPoolOptions(cfg, ""); opts.ChromiumOptions != nil {
		t.Errorf("ChromiumOptions = %+v with the sandbox off and nothing else set, want none", opts.ChromiumOptions)
	}

	cfg.Browser.ChromiumSandbox = nil
	cfg.Browser.Chromium.Args = []string{"--no-sandbox", "--disable-dev-shm-usage"}
	opts = newPoolOptions(cfg, "")
	if opts.ChromiumOptions == nil || opts.ChromiumOptions.Sandbox || len(opts.ChromiumOptions.Args) != 2 {
		t.Errorf("ChromiumOptions = %+v with --no-sandbox, want the args and Sandbox false", opts.ChromiumOptions)
	}
	if opts.ChromiumOptions != nil && opts.ChromiumOptions.HideAutomationFlag {
		t.Errorf("ChromiumOptions.HideAutomationFlag = true with the setting unset and no argument, want false")
	}

	// ChromiumOptions carries the value of browser.hideAutomationFlag in
	// effect, so the setting alone and the argument alone launch the same
	// way, and the setting alone builds Chromium's options.
	for _, tt := range []struct {
		name    string
		setting *bool
		args    []string
		want    bool
	}{
		{name: "unset, no argument", want: false},
		{name: "setting true", setting: new(true), want: true},
		{name: "setting false", setting: new(false), want: false},
		{name: "unset, the argument", args: []string{"--disable-blink-features=AutomationControlled"}, want: true},
	} {
		t.Run("hideAutomationFlag "+tt.name, func(t *testing.T) {
			cfg := config.LoadWithDefaults()
			cfg.Browser.HideAutomationFlag = tt.setting
			cfg.Browser.Chromium.Args = tt.args
			opts := newPoolOptions(cfg, "")
			if opts.ChromiumOptions == nil || opts.ChromiumOptions.HideAutomationFlag != tt.want {
				t.Errorf("ChromiumOptions = %+v, want HideAutomationFlag %v", opts.ChromiumOptions, tt.want)
			}
			if opts.FirefoxOptions != nil || opts.WebKitOptions != nil {
				t.Errorf("Firefox, WebKit options = %+v, %+v; want none", opts.FirefoxOptions, opts.WebKitOptions)
			}
		})
	}

	t.Run("hideAutomationFlag alone builds Chromium's options", func(t *testing.T) {
		cfg := config.LoadWithDefaults()
		cfg.Browser.ChromiumSandbox = new(false)
		cfg.Browser.HideAutomationFlag = new(true)
		opts := newPoolOptions(cfg, "")
		if opts.ChromiumOptions == nil || !opts.ChromiumOptions.HideAutomationFlag || opts.ChromiumOptions.Sandbox {
			t.Errorf("ChromiumOptions = %+v with only hideAutomationFlag set, want HideAutomationFlag true and Sandbox false", opts.ChromiumOptions)
		}
	})
}
