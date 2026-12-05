package main

import (
	"log/slog"
	"net/url"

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
