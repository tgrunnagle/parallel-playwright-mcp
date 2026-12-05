package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
)

// TestStartupNotices checks that each startup warning is logged exactly once
// for its case, and that neither is logged on a loopback bind.
func TestStartupNotices(t *testing.T) {
	const (
		unauthenticated = "serving without auth beyond loopback"
		httpResource    = "bearer tokens cross this network unencrypted"
	)
	withAuth := func(cfg *config.Config, resource string) *config.Config {
		cfg.Auth = config.AuthConfig{
			Enabled:  true,
			Resource: resource,
			Issuers:  []config.AuthIssuerConfig{{Issuer: "https://idp.example.com"}},
		}
		return cfg
	}
	cfg := func(host string, allow bool, profileDir string) *config.Config {
		c := config.LoadWithDefaults()
		c.Server.Host = host
		c.Server.AllowUnauthenticated = allow
		c.Session.ProfileDir = profileDir
		return c
	}

	tests := []struct {
		name         string
		cfg          *config.Config
		want         string // the one warning expected, or "" for none
		wantProfiles bool
	}{
		{"loopback, auth off", cfg("127.0.0.1", false, ""), "", false},
		{"loopback, auth off, key set", cfg("localhost", true, "/srv/profiles"), "", false},
		{"IPv6 loopback, auth off, key set", cfg("::1", true, ""), "", false},
		{"bracketed IPv6 loopback, auth off, key set", cfg("[::1]", true, ""), "", false},
		{"loopback, auth on, http resource", withAuth(cfg("127.0.0.1", false, ""), "http://127.0.0.1:3000/mcp"), "", false},
		{"all interfaces, auth off, key set", cfg("0.0.0.0", true, ""), unauthenticated, false},
		{"all interfaces, auth off, key set, profiles", cfg("", true, "/srv/profiles"), unauthenticated, true},
		{"all interfaces, auth on, http resource", withAuth(cfg("0.0.0.0", false, ""), "http://localhost:3000/mcp"), httpResource, false},
		{"all interfaces, auth on, https resource", withAuth(cfg("0.0.0.0", false, ""), "https://mcp.example.com/mcp"), "", false},
		{"all interfaces, auth on, key set, https resource", withAuth(cfg("::", true, ""), "https://mcp.example.com/mcp"), "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buf, nil))
			logStartupNotices(logger, tt.cfg, "addr:3000")

			var records []map[string]any
			for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				if line == "" {
					continue
				}
				var rec map[string]any
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatalf("decode %q: %v", line, err)
				}
				records = append(records, rec)
			}

			if tt.want == "" {
				if len(records) != 0 {
					t.Errorf("logged %v, want nothing", records)
				}
				return
			}
			if len(records) != 1 {
				t.Fatalf("logged %d records %v, want one", len(records), records)
			}
			rec := records[0]
			if rec["level"] != "WARN" || !strings.Contains(rec["msg"].(string), tt.want) {
				t.Errorf("logged %v, want one WARN containing %q", rec, tt.want)
			}
			if rec["addr"] != "addr:3000" {
				t.Errorf("addr = %v, want addr:3000", rec["addr"])
			}
			if tt.want == unauthenticated && rec["profiles"] != tt.wantProfiles {
				t.Errorf("profiles = %v, want %v", rec["profiles"], tt.wantProfiles)
			}
		})
	}
}
