package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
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

// logRecords decodes the JSON log records buf holds, one per line.
func logRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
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
	return records
}

// TestLaunchNotices checks the startup warnings the browser launch settings
// call for: each is logged once, at its level, only in its case.
func TestLaunchNotices(t *testing.T) {
	const (
		unsafeArgs = "launch arguments that weaken isolation"
		noSandbox  = "Chromium runs without its sandbox"
		weaker     = "a browser engine other than Chromium is enabled with auth on"
		hidden     = "navigator.webdriver is hidden from pages in Chromium sessions: sites may treat a hidden automation flag as evasion"
		visible    = "navigator.webdriver stays visible"
	)
	sandboxOff := func(c *config.Config) { c.Browser.ChromiumSandbox = new(false) }
	authOn := func(c *config.Config) { c.Auth.Enabled = true }

	type notice struct {
		level string
		msg   string
		// attrs are attributes the record must carry, compared as JSON
		// decodes them.
		attrs map[string]any
	}
	tests := []struct {
		name string
		set  func(*config.Config)
		want []notice
	}{
		{"defaults", func(*config.Config) {}, nil},
		{"defaults, auth on", authOn, nil},
		{"sandbox on", func(c *config.Config) { c.Browser.ChromiumSandbox = new(true) }, nil},
		{"sandbox off, auth off", sandboxOff, []notice{{"WARN", noSandbox, map[string]any{"setting": "browser.chromiumSandbox"}}}},
		{"sandbox off, auth on", func(c *config.Config) { sandboxOff(c); authOn(c) }, []notice{{"ERROR", noSandbox, map[string]any{"setting": "browser.chromiumSandbox"}}}},
		{"--no-sandbox and no key", func(c *config.Config) {
			c.Browser.Chromium.Args = []string{"--no-sandbox"}
		}, []notice{{"WARN", noSandbox, nil}}},
		{"sandbox off, Chromium not enabled", func(c *config.Config) {
			sandboxOff(c)
			authOn(c)
			c.Browser.EnabledTypes = []string{"firefox"}
		}, []notice{{"WARN", weaker, map[string]any{"browserType": "firefox"}}}},
		{"other engines, auth off", func(c *config.Config) {
			c.Browser.EnabledTypes = []string{"chromium", "firefox", "webkit"}
		}, nil},
		{"other engines, auth on, one warning each", func(c *config.Config) {
			authOn(c)
			c.Browser.EnabledTypes = []string{"firefox", "chromium", "webkit", "firefox"}
		}, []notice{
			{"WARN", weaker, map[string]any{"browserType": "firefox", "setting": "browser.enabledTypes"}},
			{"WARN", weaker, map[string]any{"browserType": "webkit", "setting": "browser.enabledTypes"}},
		}},
		{"unsafe argument refused, no notice", func(c *config.Config) {
			c.Browser.Chromium.Args = []string{"--remote-debugging-port=0"}
		}, nil},
		{"allowUnsafeArgs with none configured", func(c *config.Config) {
			c.Browser.AllowUnsafeArgs = true
			c.Browser.Chromium.Args = []string{"--disable-gpu"}
		}, nil},
		{"hideAutomationFlag false", func(c *config.Config) {
			c.Browser.HideAutomationFlag = new(false)
			c.Browser.EnabledTypes = []string{"chromium", "firefox", "webkit"}
		}, nil},
		{"hideAutomationFlag true, Chromium only", func(c *config.Config) {
			c.Browser.HideAutomationFlag = new(true)
		}, []notice{{"WARN", hidden, map[string]any{"setting": "browser.hideAutomationFlag"}}}},
		{"hideAutomationFlag from the argument", func(c *config.Config) {
			c.Browser.Chromium.Args = []string{"--disable-blink-features=AutomationControlled"}
		}, []notice{{"WARN", hidden, map[string]any{"setting": "browser.hideAutomationFlag"}}}},
		{"hideAutomationFlag true, other engines, one warning each", func(c *config.Config) {
			c.Browser.HideAutomationFlag = new(true)
			c.Browser.EnabledTypes = []string{"firefox", "chromium", "webkit", "firefox"}
		}, []notice{
			{"WARN", hidden, map[string]any{"setting": "browser.hideAutomationFlag"}},
			{"WARN", visible, map[string]any{"browserType": "firefox", "setting": "browser.hideAutomationFlag"}},
			{"WARN", visible, map[string]any{"browserType": "webkit", "setting": "browser.hideAutomationFlag"}},
		}},
		{"hideAutomationFlag true, Chromium not enabled", func(c *config.Config) {
			c.Browser.HideAutomationFlag = new(true)
			c.Browser.EnabledTypes = []string{"firefox"}
			c.Browser.DefaultType = "firefox"
		}, []notice{{"WARN", visible, map[string]any{"browserType": "firefox", "setting": "browser.hideAutomationFlag"}}}},
		{"hideAutomationFlag true with the sandbox off, both notices", func(c *config.Config) {
			sandboxOff(c)
			c.Browser.HideAutomationFlag = new(true)
		}, []notice{
			{"WARN", noSandbox, map[string]any{"setting": "browser.chromiumSandbox"}},
			{"WARN", hidden, map[string]any{"setting": "browser.hideAutomationFlag"}},
		}},
		{"allowUnsafeArgs lists each argument once", func(c *config.Config) {
			c.Browser.AllowUnsafeArgs = true
			c.Browser.Chromium.Args = []string{"--disable-gpu", "--remote-debugging-port=0", "--single-process"}
			c.Browser.Firefox.Args = []string{"-marionette"}
		}, []notice{{"WARN", unsafeArgs, map[string]any{
			"args":    []any{"chromium: --remote-debugging-port=0", "chromium: --single-process", "firefox: -marionette"},
			"setting": "browser.allowUnsafeArgs",
		}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.LoadWithDefaults()
			tt.set(cfg)
			var buf bytes.Buffer
			logLaunchNotices(slog.New(slog.NewJSONHandler(&buf, nil)), cfg)
			records := logRecords(t, &buf)
			if len(records) != len(tt.want) {
				t.Fatalf("logged %d records %v, want %d", len(records), records, len(tt.want))
			}
			for i, want := range tt.want {
				rec := records[i]
				if rec["level"] != want.level || !strings.Contains(rec["msg"].(string), want.msg) {
					t.Errorf("record %d = %v, want %s containing %q", i, rec, want.level, want.msg)
				}
				for key, value := range want.attrs {
					if !reflect.DeepEqual(rec[key], value) {
						t.Errorf("record %d %s = %v, want %v", i, key, rec[key], value)
					}
				}
			}
		})
	}
}

// processNotices returns the records logProcessNotices logs for cfg.
func processNotices(t *testing.T, cfg *config.Config) []map[string]any {
	t.Helper()
	return hostProcessNotices(t, cfg, "windows", "")
}

// hostProcessNotices is processNotices on a host whose operating system is
// goos and whose DISPLAY is display.
func hostProcessNotices(t *testing.T, cfg *config.Config, goos, display string) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	logProcessNotices(slog.New(slog.NewJSONHandler(&buf, nil)), cfg, goos, display)
	return logRecords(t, &buf)
}

// TestHeadedNotice checks that headed browsers sharing a display log one
// warning that its clipboard is shared, on Windows and macOS and on Linux
// with DISPLAY set; that on Linux with DISPLAY empty, where each engine gets
// a virtual display of its own, they log none; and that headless ones never
// do.
func TestHeadedNotice(t *testing.T) {
	const headed = "every browser process shares the display's clipboard"
	count := func(records []map[string]any) int {
		n := 0
		for _, rec := range records {
			if strings.Contains(rec["msg"].(string), headed) {
				n++
				if rec["level"] != "WARN" || rec["setting"] != "browser.headless" {
					t.Errorf("record %v, want a warn naming browser.headless", rec)
				}
			}
		}
		return n
	}
	hosts := []struct {
		goos, display string
		// shared is whether headed engines share a display there.
		shared bool
	}{
		{"windows", "", true},
		{"darwin", "", true},
		{"linux", ":0", true},
		{"linux", "", false},
	}
	for _, host := range hosts {
		for _, authOn := range []bool{false, true} {
			cfg := config.LoadWithDefaults()
			cfg.Auth.Enabled = authOn
			if got := count(hostProcessNotices(t, cfg, host.goos, host.display)); got != 0 {
				t.Errorf("%s, DISPLAY %q, auth %v, headless: logged %d clipboard warnings, want none", host.goos, host.display, authOn, got)
			}
			cfg.Browser.Headless = false
			want := 0
			if host.shared {
				want = 1
			}
			if got := count(hostProcessNotices(t, cfg, host.goos, host.display)); got != want {
				t.Errorf("%s, DISPLAY %q, auth %v, headed: logged %d clipboard warnings, want %d", host.goos, host.display, authOn, got, want)
			}
		}
	}
}

// TestProcessCapNotice checks that with auth off and browser.maxProcesses
// below session.maxTotal one warning names both, and that it is not logged
// with auth on or with the cap at maxTotal or above.
func TestProcessCapNotice(t *testing.T) {
	const capped = "browser.maxProcesses caps the sessions at once below session.maxTotal"
	tests := []struct {
		name         string
		auth         bool
		maxProcesses int
		maxTotal     int
		want         bool
	}{
		{"defaults, auth off", false, 10, 50, true},
		{"defaults, auth on", true, 10, 50, false},
		{"cap equals maxTotal", false, 50, 50, false},
		{"cap above maxTotal", false, 60, 50, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.LoadWithDefaults()
			cfg.Auth.Enabled = tt.auth
			cfg.Browser.MaxProcesses = tt.maxProcesses
			cfg.Session.MaxTotal = tt.maxTotal
			var found []map[string]any
			for _, rec := range processNotices(t, cfg) {
				if strings.Contains(rec["msg"].(string), capped) {
					found = append(found, rec)
				}
			}
			if !tt.want {
				if len(found) != 0 {
					t.Errorf("logged %v, want no cap warning", found)
				}
				return
			}
			if len(found) != 1 {
				t.Fatalf("logged %d cap warnings %v, want one", len(found), found)
			}
			rec := found[0]
			if rec["level"] != "WARN" || rec["maxProcesses"] != float64(tt.maxProcesses) || rec["maxTotal"] != float64(tt.maxTotal) {
				t.Errorf("record %v, want a warn with maxProcesses %d and maxTotal %d", rec, tt.maxProcesses, tt.maxTotal)
			}
		})
	}
}
