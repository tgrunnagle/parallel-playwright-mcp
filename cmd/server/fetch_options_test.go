package main

import (
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
)

// TestNewFetchOptions checks that fetch's session-less options come from the
// configuration: the concurrency limit from session.maxTotal and the user
// agent from browser.chromium.userAgent, falling back to the built-in one.
func TestNewFetchOptions(t *testing.T) {
	cfg := config.LoadWithDefaults()
	cfg.Session.MaxTotal = 3
	cfg.Browser.Chromium.UserAgent = "Configured/1.0"

	opts := newFetchOptions(cfg, nil)
	if opts.MaxConcurrent != 3 {
		t.Errorf("MaxConcurrent = %d, want session.maxTotal (3)", opts.MaxConcurrent)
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
