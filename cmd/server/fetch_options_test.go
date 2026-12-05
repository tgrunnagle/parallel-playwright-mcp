package main

import (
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
