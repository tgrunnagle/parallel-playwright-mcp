package main

import (
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
)

// TestFetchProxyWarning checks when the server warns at startup that fetch
// will refuse proxied requests, and that the warning names the proxy
// variable without its value.
func TestFetchProxyWarning(t *testing.T) {
	const proxy = "http://user:pw@proxy:3128"
	for _, tc := range []struct {
		name      string
		env       map[string]string
		configure func(*config.Config)
		want      bool
	}{
		{name: "HTTPS_PROXY set, setting off", env: map[string]string{"HTTPS_PROXY": proxy}, want: true},
		{name: "lowercase http_proxy set", env: map[string]string{"http_proxy": proxy}, want: true},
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
			name:      "fetch not enabled",
			env:       map[string]string{"HTTPS_PROXY": proxy},
			configure: func(c *config.Config) { c.EnabledTools = []string{"navigate"} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.LoadWithDefaults()
			if tc.configure != nil {
				tc.configure(cfg)
			}
			warning, ok := fetchProxyWarning(cfg, func(name string) string { return tc.env[name] })
			if ok != tc.want {
				t.Fatalf("fetchProxyWarning = %q, %v; want warning %v", warning, ok, tc.want)
			}
			if !ok {
				return
			}
			for name := range tc.env {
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
		})
	}
}
