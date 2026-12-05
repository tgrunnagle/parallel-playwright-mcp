package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
)

// TestUpstreamProxyWarning checks when the server warns at startup that
// browser sessions and fetch will refuse proxied connections, whether or not
// fetch is enabled, and that the warning names the proxy variable without
// its value.
func TestUpstreamProxyWarning(t *testing.T) {
	const proxy = "http://user:pw@proxy:3128"
	for _, tc := range []struct {
		name      string
		env       map[string]string
		configure func(*config.Config)
		want      bool
		unnamed   []string // variables set that the warning must not name
	}{
		{name: "HTTPS_PROXY set, setting off", env: map[string]string{"HTTPS_PROXY": proxy}, want: true},
		{name: "lowercase http_proxy set", env: map[string]string{"http_proxy": proxy}, want: true},
		{
			// Both spellings read the same value on Windows; the warning
			// names the one Go uses.
			name:    "both spellings set",
			env:     map[string]string{"HTTPS_PROXY": proxy, "https_proxy": proxy},
			want:    true,
			unnamed: []string{"https_proxy"},
		},
		{name: "proxy variable empty", env: map[string]string{"HTTPS_PROXY": ""}},
		{name: "no proxy variable"},
		{
			name:      "tools.allowUpstreamProxy on",
			env:       map[string]string{"HTTPS_PROXY": proxy},
			configure: func(c *config.Config) { c.Tools.AllowUpstreamProxy = true },
		},
		{
			name:      "tools.allowPrivateNetwork on",
			env:       map[string]string{"HTTPS_PROXY": proxy},
			configure: func(c *config.Config) { c.Tools.AllowPrivateNetwork = true },
		},
		{
			// The egress proxy refuses browser sessions' proxied
			// connections too, so the warning does not depend on fetch.
			name:      "fetch not enabled",
			env:       map[string]string{"HTTPS_PROXY": proxy},
			configure: func(c *config.Config) { c.EnabledTools = []string{"navigate"} },
			want:      true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.LoadWithDefaults()
			if tc.configure != nil {
				tc.configure(cfg)
			}
			warning, ok := upstreamProxyWarning(cfg, func(name string) string { return tc.env[name] })
			if ok != tc.want {
				t.Fatalf("upstreamProxyWarning = %q, %v; want warning %v", warning, ok, tc.want)
			}
			if !ok {
				return
			}
			for name := range tc.env {
				if slices.Contains(tc.unnamed, name) {
					if strings.Contains(warning, name) {
						t.Errorf("warning %q names %s, which Go does not read when its uppercase spelling is set", warning, name)
					}
					continue
				}
				if !strings.Contains(warning, name) {
					t.Errorf("warning %q does not name %s", warning, name)
				}
			}
			if strings.Contains(warning, "pw") || strings.Contains(warning, "user:") {
				t.Errorf("warning %q holds the proxy's credentials", warning)
			}
			if !strings.Contains(warning, "tools.allowUpstreamProxy") {
				t.Errorf("warning %q does not name tools.allowUpstreamProxy", warning)
			}
			if !strings.Contains(warning, "browser sessions") {
				t.Errorf("warning %q does not name browser sessions", warning)
			}
		})
	}
}
