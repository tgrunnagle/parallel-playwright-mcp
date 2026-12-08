package main

import (
	"context"
	"log/slog"
	"net/url"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
)

// logStartupNotices logs, once at startup, the warnings a bind beyond
// loopback calls for. On a loopback bind it logs nothing.
//   - With auth off, which Validate allows beyond loopback only with
//     server.allowUnauthenticated, every caller that can reach addr can use
//     every tool.
//   - With auth on and an http auth.resource, bearer tokens cross the network
//     to addr unencrypted.
func logStartupNotices(logger *slog.Logger, cfg *config.Config, addr string) {
	if cfg.Server.LoopbackBind() {
		return
	}
	if !cfg.Auth.Enabled {
		if cfg.Server.AllowUnauthenticated {
			logger.Warn("serving without auth beyond loopback: every caller that can reach this address can use every tool",
				"addr", addr, "profiles", cfg.Session.ProfileDir != "")
		}
		return
	}
	if u, err := url.Parse(cfg.Auth.Resource); err == nil && u.Scheme == "http" {
		logger.Warn("serving auth beyond loopback with an http auth.resource: bearer tokens cross this network unencrypted; put TLS in front and use an https resource",
			"addr", addr, "resource", cfg.Auth.Resource)
	}
}

// logLaunchNotices logs, once at startup, the warnings the browser launch
// settings call for. Startup goes on in every case.
//   - With Chromium an enabled engine and its sandbox off, a page that
//     exploits the renderer runs as the server's user and can reach every
//     session: error with auth on, where sessions belong to different
//     principals, and warn with auth off.
//   - With auth on, one warn per enabled engine other than Chromium: its
//     isolation between contexts is weaker, and each principal's sessions
//     share its process.
//   - With browser.allowUnsafeArgs on and a launch argument that weakens
//     isolation configured, one warn lists every such argument.
//   - With browser.hideAutomationFlag in effect, one warn, with Chromium an
//     enabled engine, that Chromium sessions hide navigator.webdriver, which
//     sites may treat as evasion, and one warn per enabled engine other than
//     Chromium, where it stays visible.
func logLaunchNotices(logger *slog.Logger, cfg *config.Config) {
	if cfg.Browser.TypeEnabled(string(browser.BrowserChromium)) && !cfg.Browser.ChromiumSandboxEnabled() {
		level := slog.LevelWarn
		if cfg.Auth.Enabled {
			level = slog.LevelError
		}
		logger.Log(context.Background(), level, "Chromium runs without its sandbox: a page that exploits the renderer runs as the server's user and can reach every session; "+
			"set browser.chromiumSandbox: true where unprivileged user namespaces are allowed",
			"setting", "browser.chromiumSandbox", "auth", cfg.Auth.Enabled)
	}

	if cfg.Auth.Enabled {
		for _, engine := range cfg.Browser.ToBrowserTypes().Enabled {
			if engine != browser.BrowserChromium {
				logger.Warn("a browser engine other than Chromium is enabled with auth on: its isolation between contexts is weaker, and each principal's sessions share its process",
					"browserType", engine, "setting", "browser.enabledTypes")
			}
		}
	}

	if unsafe := cfg.UnsafeLaunchArgs(); cfg.Browser.AllowUnsafeArgs && len(unsafe) > 0 {
		logger.Warn("starting with browser launch arguments that weaken isolation between sessions, as browser.allowUnsafeArgs allows",
			"args", unsafe, "setting", "browser.allowUnsafeArgs")
	}

	if cfg.Browser.HideAutomationFlagEnabled() {
		if cfg.Browser.TypeEnabled(string(browser.BrowserChromium)) {
			logger.Warn("navigator.webdriver is hidden from pages in Chromium sessions: sites may treat a hidden automation flag as evasion, and the browser's other automation traits stay visible",
				"setting", "browser.hideAutomationFlag")
		}
		for _, engine := range cfg.Browser.ToBrowserTypes().Enabled {
			if engine != browser.BrowserChromium {
				logger.Warn("navigator.webdriver stays visible to pages in sessions of this engine: browser.hideAutomationFlag reaches only Chromium",
					"browserType", engine, "setting", "browser.hideAutomationFlag")
			}
		}
	}
}

// logProcessNotices logs, once at startup, the warnings the browser process
// settings call for on a host whose operating system is goos (runtime.GOOS)
// and whose DISPLAY is display. Startup goes on in every case.
//   - With browser.headless false and a display the browser processes share,
//     whose clipboard they all share: text one session copies can be pasted
//     in another. That is every host but Linux with DISPLAY unset, where each
//     engine gets a virtual display of its own.
//   - With auth off, every session has its own browser process, so
//     browser.maxProcesses below session.maxTotal caps the sessions at once
//     below maxTotal.
func logProcessNotices(logger *slog.Logger, cfg *config.Config, goos, display string) {
	if !cfg.Browser.Headless && !browser.UsesVirtualDisplays(goos, display) {
		logger.Warn("browsers run headed: every browser process shares the display's clipboard, so text one session copies can be pasted in another; run headless to keep it per process",
			"setting", "browser.headless")
	}
	if !cfg.Auth.Enabled && cfg.Browser.MaxProcesses < cfg.Session.MaxTotal {
		logger.Warn("with auth off every session has its own browser process, so browser.maxProcesses caps the sessions at once below session.maxTotal",
			"maxProcesses", cfg.Browser.MaxProcesses, "maxTotal", cfg.Session.MaxTotal)
	}
}
