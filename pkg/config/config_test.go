package config

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

func TestLoadWithDefaults(t *testing.T) {
	cfg := LoadWithDefaults()

	// Server defaults
	if cfg.Server.Host != DefaultHost {
		t.Errorf("Server.Host = %q, want %q", cfg.Server.Host, DefaultHost)
	}
	if cfg.Server.Port != DefaultPort {
		t.Errorf("Server.Port = %d, want %d", cfg.Server.Port, DefaultPort)
	}
	if len(cfg.Server.AllowedHosts) != 0 {
		t.Errorf("Server.AllowedHosts = %q, want empty", cfg.Server.AllowedHosts)
	}

	// Private network addresses are refused unless configured
	if cfg.Tools.AllowPrivateNetwork {
		t.Error("Tools.AllowPrivateNetwork = true, want false")
	}
	if p := cfg.Tools.ToURLPolicy(); p == nil || p.AllowPrivateNetwork {
		t.Errorf("ToURLPolicy() = %+v, want a policy refusing private addresses", p)
	}

	// Navigation waits up to 15 seconds for a challenge that clears itself
	if cfg.Tools.ChallengeWaitMs != 15000 {
		t.Errorf("Tools.ChallengeWaitMs = %d, want 15000", cfg.Tools.ChallengeWaitMs)
	}
	if got := cfg.Tools.ToResponseConfig().ChallengeWait; got != 15*time.Second {
		t.Errorf("ToResponseConfig().ChallengeWait = %v, want 15s", got)
	}

	// Input is not humanized unless configured
	if cfg.Tools.HumanizeInput {
		t.Error("Tools.HumanizeInput = true, want false")
	}
	if cfg.Tools.ToResponseConfig().HumanizeInput {
		t.Error("ToResponseConfig().HumanizeInput = true, want false")
	}

	// An upstream proxy is not used unless configured
	if cfg.Tools.AllowUpstreamProxy {
		t.Error("Tools.AllowUpstreamProxy = true, want false")
	}
	if p := cfg.Tools.ToURLPolicy(); p.AllowUpstreamProxy {
		t.Error("ToURLPolicy().AllowUpstreamProxy = true, want false")
	}

	// Profiles are off unless configured
	if cfg.Session.ProfileDir != "" {
		t.Errorf("Session.ProfileDir = %q, want empty", cfg.Session.ProfileDir)
	}

	// Browser defaults
	if !reflect.DeepEqual(cfg.Browser.EnabledTypes, []string{"chromium"}) {
		t.Errorf("Browser.EnabledTypes = %q, want [chromium]", cfg.Browser.EnabledTypes)
	}
	if !cfg.Browser.ChromiumSandboxEnabled() || cfg.Browser.AllowUnsafeArgs {
		t.Errorf("ChromiumSandboxEnabled, AllowUnsafeArgs = %v, %v; want true, false", cfg.Browser.ChromiumSandboxEnabled(), cfg.Browser.AllowUnsafeArgs)
	}
	if cfg.Browser.DefaultType != DefaultBrowserType {
		t.Errorf("Browser.DefaultType = %q, want %q", cfg.Browser.DefaultType, DefaultBrowserType)
	}
	if cfg.Browser.Headless != DefaultHeadless {
		t.Errorf("Browser.Headless = %v, want %v", cfg.Browser.Headless, DefaultHeadless)
	}
	if cfg.Browser.SlowMo != DefaultSlowMo {
		t.Errorf("Browser.SlowMo = %d, want %d", cfg.Browser.SlowMo, DefaultSlowMo)
	}
	if cfg.Browser.ExitWhenUnresponsive {
		t.Error("Browser.ExitWhenUnresponsive = true, want false by default")
	}
	if cfg.Browser.MaxProcesses != 10 {
		t.Errorf("Browser.MaxProcesses = %d, want 10", cfg.Browser.MaxProcesses)
	}

	// Session defaults
	if cfg.Session.MaxTotal != DefaultMaxTotal {
		t.Errorf("Session.MaxTotal = %d, want %d", cfg.Session.MaxTotal, DefaultMaxTotal)
	}
	if cfg.Session.MaxPerPrincipal != DefaultMaxPerPrincipal {
		t.Errorf("Session.MaxPerPrincipal = %d, want %d", cfg.Session.MaxPerPrincipal, DefaultMaxPerPrincipal)
	}

	// Call limits
	if cfg.Tools.MaxConcurrentCalls != 100 {
		t.Errorf("Tools.MaxConcurrentCalls = %d, want 100", cfg.Tools.MaxConcurrentCalls)
	}
	if cfg.Tools.MaxConcurrentCallsPerPrincipal != 20 {
		t.Errorf("Tools.MaxConcurrentCallsPerPrincipal = %d, want 20", cfg.Tools.MaxConcurrentCallsPerPrincipal)
	}
	if cfg.Session.DefaultTimeout != DefaultTimeout {
		t.Errorf("Session.DefaultTimeout = %v, want %v", cfg.Session.DefaultTimeout, DefaultTimeout)
	}
	if cfg.Session.IdleTimeout != DefaultIdleTimeout {
		t.Errorf("Session.IdleTimeout = %v, want %v", cfg.Session.IdleTimeout, DefaultIdleTimeout)
	}

	// Logging defaults
	if cfg.Logging.Level != DefaultLogLevel {
		t.Errorf("Logging.Level = %q, want %q", cfg.Logging.Level, DefaultLogLevel)
	}
	if cfg.Logging.Format != DefaultLogFormat {
		t.Errorf("Logging.Format = %q, want %q", cfg.Logging.Format, DefaultLogFormat)
	}

	// Retry defaults
	if cfg.Retry.MaxAttempts != DefaultMaxAttempts {
		t.Errorf("Retry.MaxAttempts = %d, want %d", cfg.Retry.MaxAttempts, DefaultMaxAttempts)
	}
	if cfg.Retry.InitialBackoff != DefaultInitialBackoff {
		t.Errorf("Retry.InitialBackoff = %v, want %v", cfg.Retry.InitialBackoff, DefaultInitialBackoff)
	}
	if cfg.Retry.MaxBackoff != DefaultMaxBackoff {
		t.Errorf("Retry.MaxBackoff = %v, want %v", cfg.Retry.MaxBackoff, DefaultMaxBackoff)
	}
	if cfg.Retry.BackoffFactor != DefaultBackoffFactor {
		t.Errorf("Retry.BackoffFactor = %v, want %v", cfg.Retry.BackoffFactor, DefaultBackoffFactor)
	}
	if cfg.Retry.Jitter != DefaultJitter {
		t.Errorf("Retry.Jitter = %v, want %v", cfg.Retry.Jitter, DefaultJitter)
	}
}

func TestLoadValidYAMLFile(t *testing.T) {
	yamlContent := `
server:
  host: "0.0.0.0"
  port: 8080
  allowUnauthenticated: true
browser:
  enabledTypes: ["chromium", "firefox"]
  defaultType: "firefox"
  headless: false
  slowMo: 100
session:
  maxTotal: 25
  defaultTimeout: 60s
  idleTimeout: 10m
  profileDir: "/srv/profiles"
logging:
  level: "debug"
  format: "text"
tools:
  maxConcurrentCalls: 40
  maxConcurrentCallsPerPrincipal: 8
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	cfg, err := Load(configPath)
	if err == nil && cfg.Session.ProfileDir != "/srv/profiles" {
		t.Errorf("Session.ProfileDir = %q, want /srv/profiles", cfg.Session.ProfileDir)
	}
	if err == nil && cfg.ToProfileConfig().Dir != "/srv/profiles" {
		t.Errorf("ToProfileConfig().Dir = %q, want /srv/profiles", cfg.ToProfileConfig().Dir)
	}
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Server.Host != "0.0.0.0" {
		t.Errorf("Server.Host = %q, want %q", cfg.Server.Host, "0.0.0.0")
	}
	if !cfg.Server.AllowUnauthenticated {
		t.Error("Server.AllowUnauthenticated = false, want true")
	}
	if cfg.Server.Port != 8080 {
		t.Errorf("Server.Port = %d, want %d", cfg.Server.Port, 8080)
	}
	if cfg.Browser.DefaultType != "firefox" {
		t.Errorf("Browser.DefaultType = %q, want %q", cfg.Browser.DefaultType, "firefox")
	}
	if cfg.Browser.Headless != false {
		t.Errorf("Browser.Headless = %v, want %v", cfg.Browser.Headless, false)
	}
	if cfg.Browser.SlowMo != 100 {
		t.Errorf("Browser.SlowMo = %d, want %d", cfg.Browser.SlowMo, 100)
	}
	if cfg.Session.MaxTotal != 25 {
		t.Errorf("Session.MaxTotal = %d, want %d", cfg.Session.MaxTotal, 25)
	}
	if cfg.Session.DefaultTimeout != 60*time.Second {
		t.Errorf("Session.DefaultTimeout = %v, want %v", cfg.Session.DefaultTimeout, 60*time.Second)
	}
	if cfg.Session.IdleTimeout != 10*time.Minute {
		t.Errorf("Session.IdleTimeout = %v, want %v", cfg.Session.IdleTimeout, 10*time.Minute)
	}
	if cfg.Logging.Level != "debug" {
		t.Errorf("Logging.Level = %q, want %q", cfg.Logging.Level, "debug")
	}
	if cfg.Logging.Format != "text" {
		t.Errorf("Logging.Format = %q, want %q", cfg.Logging.Format, "text")
	}
	if cfg.Tools.MaxConcurrentCalls != 40 {
		t.Errorf("Tools.MaxConcurrentCalls = %d, want 40", cfg.Tools.MaxConcurrentCalls)
	}
	if cfg.Tools.MaxConcurrentCallsPerPrincipal != 8 {
		t.Errorf("Tools.MaxConcurrentCallsPerPrincipal = %d, want 8", cfg.Tools.MaxConcurrentCallsPerPrincipal)
	}
}

func TestLoadMissingFileUsesDefaults(t *testing.T) {
	cfg, err := Load("/nonexistent/path/config.yaml")
	if err != nil {
		t.Fatalf("Load() error = %v, expected nil (should use defaults)", err)
	}

	if cfg.Server.Port != DefaultPort {
		t.Errorf("Server.Port = %d, want %d (default)", cfg.Server.Port, DefaultPort)
	}
}

func TestLoadMalformedYAML(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("invalid: [yaml: content"), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	_, err := Load(configPath)
	if err == nil {
		t.Error("Load() expected error for malformed YAML, got nil")
	}
}

func TestLoadPartialYAMLMergesWithDefaults(t *testing.T) {
	yamlContent := `
server:
  port: 9000
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	// Specified value
	if cfg.Server.Port != 9000 {
		t.Errorf("Server.Port = %d, want %d", cfg.Server.Port, 9000)
	}
	// Default value (not specified in YAML)
	if cfg.Server.Host != DefaultHost {
		t.Errorf("Server.Host = %q, want %q (default)", cfg.Server.Host, DefaultHost)
	}
	if cfg.Browser.DefaultType != DefaultBrowserType {
		t.Errorf("Browser.DefaultType = %q, want %q (default)", cfg.Browser.DefaultType, DefaultBrowserType)
	}
	// A config file without server.maxConnections gets the default cap.
	if cfg.Server.MaxConnections != DefaultMaxConnections {
		t.Errorf("Server.MaxConnections = %d, want %d (default)", cfg.Server.MaxConnections, DefaultMaxConnections)
	}
}

func TestLoadEmptyYAMLUsesDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(""), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Server.Port != DefaultPort {
		t.Errorf("Server.Port = %d, want %d (default)", cfg.Server.Port, DefaultPort)
	}
}

func TestLoadConfigPathFromEnv(t *testing.T) {
	yamlContent := `
server:
  port: 7777
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "custom-config.yaml")
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	t.Setenv("MCP_CONFIG_PATH", configPath)

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Server.Port != 7777 {
		t.Errorf("Server.Port = %d, want %d", cfg.Server.Port, 7777)
	}
}

func TestLoadConfigPathFromEnvNonExistentFileUsesDefaults(t *testing.T) {
	// When MCP_CONFIG_PATH points to a non-existent file, defaults are used.
	// This is intentional to allow configuration paths to be set in deployment
	// environments where the config file might not always exist.
	t.Setenv("MCP_CONFIG_PATH", "/nonexistent/path/config.yaml")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v, expected nil (should use defaults)", err)
	}

	if cfg.Server.Port != DefaultPort {
		t.Errorf("Server.Port = %d, want %d (default)", cfg.Server.Port, DefaultPort)
	}
	if cfg.Server.Host != DefaultHost {
		t.Errorf("Server.Host = %q, want %q (default)", cfg.Server.Host, DefaultHost)
	}
}

func TestEnvironmentVariableOverrides(t *testing.T) {
	tests := []struct {
		name     string
		envVars  map[string]string
		checkFn  func(*Config) bool
		wantDesc string
	}{
		{
			name:     "MCP_HOST override",
			envVars:  map[string]string{"MCP_HOST": "192.168.1.100", "MCP_ALLOW_UNAUTHENTICATED": "true"},
			checkFn:  func(c *Config) bool { return c.Server.Host == "192.168.1.100" },
			wantDesc: "Server.Host = 192.168.1.100",
		},
		{
			name:     "MCP_ALLOW_UNAUTHENTICATED=true lets auth off bind 0.0.0.0",
			envVars:  map[string]string{"MCP_HOST": "0.0.0.0", "MCP_ALLOW_UNAUTHENTICATED": "true"},
			checkFn:  func(c *Config) bool { return c.Server.AllowUnauthenticated },
			wantDesc: "Server.AllowUnauthenticated = true",
		},
		{
			name:     "MCP_ALLOW_UNAUTHENTICATED=0",
			envVars:  map[string]string{"MCP_ALLOW_UNAUTHENTICATED": "0"},
			checkFn:  func(c *Config) bool { return !c.Server.AllowUnauthenticated },
			wantDesc: "Server.AllowUnauthenticated = false",
		},
		{
			name:    "MCP_ENABLED_BROWSER_TYPES override",
			envVars: map[string]string{"MCP_ENABLED_BROWSER_TYPES": " chromium , firefox,,webkit "},
			checkFn: func(c *Config) bool {
				return reflect.DeepEqual(c.Browser.EnabledTypes, []string{"chromium", "firefox", "webkit"})
			},
			wantDesc: "Browser.EnabledTypes = [chromium firefox webkit]",
		},
		{
			name:     "MCP_PORT override",
			envVars:  map[string]string{"MCP_PORT": "9999"},
			checkFn:  func(c *Config) bool { return c.Server.Port == 9999 },
			wantDesc: "Server.Port = 9999",
		},
		{
			name:    "MCP_ALLOWED_ORIGINS override",
			envVars: map[string]string{"MCP_ALLOWED_ORIGINS": " http://localhost:6274 , https://app.example "},
			checkFn: func(c *Config) bool {
				return reflect.DeepEqual(c.Server.AllowedOrigins, []string{"http://localhost:6274", "https://app.example"})
			},
			wantDesc: "Server.AllowedOrigins = [http://localhost:6274 https://app.example]",
		},
		{
			name:    "MCP_ALLOWED_HOSTS override",
			envVars: map[string]string{"MCP_ALLOWED_HOSTS": " localhost , mcp.internal "},
			checkFn: func(c *Config) bool {
				return reflect.DeepEqual(c.Server.AllowedHosts, []string{"localhost", "mcp.internal"})
			},
			wantDesc: "Server.AllowedHosts = [localhost mcp.internal]",
		},
		{
			name:     "MCP_BROWSER_HEADLESS=false",
			envVars:  map[string]string{"MCP_BROWSER_HEADLESS": "false"},
			checkFn:  func(c *Config) bool { return c.Browser.Headless == false },
			wantDesc: "Browser.Headless = false",
		},
		{
			name:     "MCP_BROWSER_HEADLESS=true",
			envVars:  map[string]string{"MCP_BROWSER_HEADLESS": "true"},
			checkFn:  func(c *Config) bool { return c.Browser.Headless == true },
			wantDesc: "Browser.Headless = true",
		},
		{
			name:     "MCP_BROWSER_HEADLESS=0",
			envVars:  map[string]string{"MCP_BROWSER_HEADLESS": "0"},
			checkFn:  func(c *Config) bool { return c.Browser.Headless == false },
			wantDesc: "Browser.Headless = false (from 0)",
		},
		{
			name:     "MCP_BROWSER_HEADLESS=1",
			envVars:  map[string]string{"MCP_BROWSER_HEADLESS": "1"},
			checkFn:  func(c *Config) bool { return c.Browser.Headless == true },
			wantDesc: "Browser.Headless = true (from 1)",
		},
		{
			name:     "MCP_EXIT_WHEN_UNRESPONSIVE=true",
			envVars:  map[string]string{"MCP_EXIT_WHEN_UNRESPONSIVE": "true"},
			checkFn:  func(c *Config) bool { return c.Browser.ExitWhenUnresponsive },
			wantDesc: "Browser.ExitWhenUnresponsive = true",
		},
		{
			name:     "MCP_HIDE_AUTOMATION_FLAG=true",
			envVars:  map[string]string{"MCP_HIDE_AUTOMATION_FLAG": "true"},
			checkFn:  func(c *Config) bool { return c.Browser.HideAutomationFlagEnabled() },
			wantDesc: "Browser.HideAutomationFlagEnabled() = true",
		},
		{
			name:    "MCP_HIDE_AUTOMATION_FLAG=off",
			envVars: map[string]string{"MCP_HIDE_AUTOMATION_FLAG": "off"},
			checkFn: func(c *Config) bool {
				return c.Browser.HideAutomationFlag != nil && !c.Browser.HideAutomationFlagEnabled()
			},
			wantDesc: "Browser.HideAutomationFlag set false (from off)",
		},
		{
			name:     "MCP_MAX_BROWSER_PROCESSES override",
			envVars:  map[string]string{"MCP_MAX_BROWSER_PROCESSES": "25"},
			checkFn:  func(c *Config) bool { return c.Browser.MaxProcesses == 25 },
			wantDesc: "Browser.MaxProcesses = 25",
		},
		{
			name:     "MCP_LOG_LEVEL override",
			envVars:  map[string]string{"MCP_LOG_LEVEL": "DEBUG"},
			checkFn:  func(c *Config) bool { return c.Logging.Level == "debug" },
			wantDesc: "Logging.Level = debug (lowercased)",
		},
		{
			name:     "MCP_PROFILE_DIR override",
			envVars:  map[string]string{"MCP_PROFILE_DIR": "/var/lib/mcp/profiles"},
			checkFn:  func(c *Config) bool { return c.Session.ProfileDir == "/var/lib/mcp/profiles" },
			wantDesc: "Session.ProfileDir = /var/lib/mcp/profiles",
		},
		{
			name:     "MCP_ALLOW_PRIVATE_NETWORK=true",
			envVars:  map[string]string{"MCP_ALLOW_PRIVATE_NETWORK": "true"},
			checkFn:  func(c *Config) bool { return c.Tools.AllowPrivateNetwork },
			wantDesc: "Tools.AllowPrivateNetwork = true",
		},
		{
			name:     "MCP_ALLOW_PRIVATE_NETWORK=0",
			envVars:  map[string]string{"MCP_ALLOW_PRIVATE_NETWORK": "0"},
			checkFn:  func(c *Config) bool { return !c.Tools.AllowPrivateNetwork },
			wantDesc: "Tools.AllowPrivateNetwork = false (from 0)",
		},
		{
			name:     "MCP_ALLOW_UPSTREAM_PROXY=true",
			envVars:  map[string]string{"MCP_ALLOW_UPSTREAM_PROXY": "true"},
			checkFn:  func(c *Config) bool { return c.Tools.AllowUpstreamProxy && c.Tools.ToURLPolicy().AllowUpstreamProxy },
			wantDesc: "Tools.AllowUpstreamProxy = true",
		},
		{
			name:     "MCP_HUMANIZE_INPUT=true",
			envVars:  map[string]string{"MCP_HUMANIZE_INPUT": "true"},
			checkFn:  func(c *Config) bool { return c.Tools.HumanizeInput && c.Tools.ToResponseConfig().HumanizeInput },
			wantDesc: "Tools.HumanizeInput = true",
		},
		{
			name:     "MCP_HUMANIZE_INPUT=off",
			envVars:  map[string]string{"MCP_HUMANIZE_INPUT": "off"},
			checkFn:  func(c *Config) bool { return !c.Tools.HumanizeInput },
			wantDesc: "Tools.HumanizeInput = false (from off)",
		},
		{
			name:     "MCP_ALLOW_UPSTREAM_PROXY=off",
			envVars:  map[string]string{"MCP_ALLOW_UPSTREAM_PROXY": "off"},
			checkFn:  func(c *Config) bool { return !c.Tools.AllowUpstreamProxy },
			wantDesc: "Tools.AllowUpstreamProxy = false (from off)",
		},
		{
			name:    "MCP_CHALLENGE_WAIT_MS=0 turns the challenge wait off",
			envVars: map[string]string{"MCP_CHALLENGE_WAIT_MS": "0"},
			checkFn: func(c *Config) bool {
				return c.Tools.ChallengeWaitMs == 0 && c.Tools.ToResponseConfig().ChallengeWait == 0
			},
			wantDesc: "Tools.ChallengeWaitMs = 0",
		},
		{
			name:     "MCP_BROWSER_LOCALE override",
			envVars:  map[string]string{"MCP_BROWSER_LOCALE": "de-DE"},
			checkFn:  func(c *Config) bool { return c.Browser.Locale == "de-DE" },
			wantDesc: "Browser.Locale = de-DE",
		},
		{
			name:     "MCP_BROWSER_TIMEZONE_ID override",
			envVars:  map[string]string{"MCP_BROWSER_TIMEZONE_ID": "Europe/Berlin"},
			checkFn:  func(c *Config) bool { return c.Browser.TimezoneID == "Europe/Berlin" },
			wantDesc: "Browser.TimezoneID = Europe/Berlin",
		},
		{
			name:     "MCP_CHALLENGE_WAIT_MS override",
			envVars:  map[string]string{"MCP_CHALLENGE_WAIT_MS": "2500"},
			checkFn:  func(c *Config) bool { return c.Tools.ToResponseConfig().ChallengeWait == 2500*time.Millisecond },
			wantDesc: "Tools.ChallengeWaitMs = 2500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.envVars {
				t.Setenv(k, v)
			}

			cfg, err := Load("/nonexistent/path/config.yaml")
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}

			if !tt.checkFn(cfg) {
				t.Errorf("Expected %s", tt.wantDesc)
			}
		})
	}
}

func TestEnvironmentVariableOverridesYAML(t *testing.T) {
	yamlContent := `
server:
  host: "10.0.0.1"
  port: 5000
browser:
  enabledTypes: ["chromium", "firefox"]
  defaultType: "webkit"
  headless: false
  timezoneId: "America/New_York"
logging:
  level: "warn"
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	// Set env vars to override YAML values
	t.Setenv("MCP_ENABLED_BROWSER_TYPES", "webkit")
	t.Setenv("MCP_HOST", "envhost")
	t.Setenv("MCP_ALLOW_UNAUTHENTICATED", "true")
	t.Setenv("MCP_PORT", "6000")
	t.Setenv("MCP_BROWSER_HEADLESS", "true")
	t.Setenv("MCP_LOG_LEVEL", "error")
	t.Setenv("MCP_BROWSER_TIMEZONE_ID", "Europe/Berlin")

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	// Env vars should take precedence
	if cfg.Server.Host != "envhost" {
		t.Errorf("Server.Host = %q, want %q (env override)", cfg.Server.Host, "envhost")
	}
	if cfg.Server.Port != 6000 {
		t.Errorf("Server.Port = %d, want %d (env override)", cfg.Server.Port, 6000)
	}
	if cfg.Browser.Headless != true {
		t.Errorf("Browser.Headless = %v, want %v (env override)", cfg.Browser.Headless, true)
	}
	if cfg.Logging.Level != "error" {
		t.Errorf("Logging.Level = %q, want %q (env override)", cfg.Logging.Level, "error")
	}
	if cfg.Browser.TimezoneID != "Europe/Berlin" {
		t.Errorf("Browser.TimezoneID = %q, want %q (env override)", cfg.Browser.TimezoneID, "Europe/Berlin")
	}
	// The override replaces the file's list rather than adding to it.
	if !reflect.DeepEqual(cfg.Browser.EnabledTypes, []string{"webkit"}) {
		t.Errorf("Browser.EnabledTypes = %q, want [webkit] (env override)", cfg.Browser.EnabledTypes)
	}
}

// TestValidateBrowserIdentityDefaults checks browser.locale and
// browser.timezoneId: a locale must parse as a language tag and hold no
// control character, which the error never repeats; a time zone must be UTC
// or an Area/Location name, and Local is refused. Each error names its key.
func TestValidateBrowserIdentityDefaults(t *testing.T) {
	for _, tt := range []struct {
		name    string
		locale  string
		zone    string
		wantKey string // "" for valid
	}{
		{name: "neither set"},
		{name: "de-DE and Europe/Berlin", locale: "de-DE", zone: "Europe/Berlin"},
		{name: "UTC", zone: "UTC"},
		{name: "Etc/GMT+5", zone: "Etc/GMT+5"},
		{name: "three-part zone", zone: "America/Argentina/Buenos_Aires"},
		{name: "well-formed unknown zone", zone: "Mars/Olympus"},
		{name: "Local", zone: "Local", wantKey: "browser.timezoneId"},
		{name: "zone with a semicolon", zone: "Europe/Berlin; x", wantKey: "browser.timezoneId"},
		{name: "zone with no location", zone: "Europe/", wantKey: "browser.timezoneId"},
		{name: "zone with a line break", zone: "Europe/Berlin\nX", wantKey: "browser.timezoneId"},
		{name: "locale with a space", locale: "en US", wantKey: "browser.locale"},
		{name: "locale with an underscore", locale: "en_US", wantKey: "browser.locale"},
		{name: "locale not in canonical case", locale: "EN-us", wantKey: "browser.locale"},
		{name: "undetermined locale", locale: "und", wantKey: "browser.locale"},
		{name: "root locale", locale: "root", wantKey: "browser.locale"},
		{name: "private-use locale", locale: "x-foo", wantKey: "browser.locale"},
		{name: "locale with a script", locale: "zh-Hant-TW"},
		{name: "language-only locale", locale: "fr"},
		{name: "locale with a line break", locale: "en-US\r\nX-Evil: 1", wantKey: "browser.locale"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Browser.Locale = tt.locale
			cfg.Browser.TimezoneID = tt.zone
			errs := cfg.Validate()
			if tt.wantKey == "" {
				if len(errs) != 0 {
					t.Errorf("Validate() = %v, want no errors", errs)
				}
				return
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.wantKey) {
				t.Fatalf("Validate() = %v, want one error naming %s", errs, tt.wantKey)
			}
			if strings.ContainsAny(errs[0].Error(), "\r\n") {
				t.Errorf("Validate() error %q repeats a control character", errs[0])
			}
		})
	}
}

// TestInvalidEnvVarIdentityDefaultsReturnError checks that Load validates
// MCP_BROWSER_LOCALE and MCP_BROWSER_TIMEZONE_ID after applying them, with an
// error naming the key and the variable.
func TestInvalidEnvVarIdentityDefaultsReturnError(t *testing.T) {
	for _, tt := range []struct {
		env, value, key string
	}{
		{"MCP_BROWSER_LOCALE", "en_US", "browser.locale"},
		{"MCP_BROWSER_TIMEZONE_ID", "Local", "browser.timezoneId"},
	} {
		t.Run(tt.env, func(t *testing.T) {
			t.Setenv(tt.env, tt.value)
			_, err := Load("/nonexistent/path/config.yaml")
			if err == nil || !strings.Contains(err.Error(), tt.key) || !strings.Contains(err.Error(), tt.env) {
				t.Errorf("Load() error = %v, want one naming %s and %s", err, tt.key, tt.env)
			}
		})
	}
}

func TestInvalidEnvVarPortReturnsError(t *testing.T) {
	t.Setenv("MCP_PORT", "not-a-number")

	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil {
		t.Error("Load() expected error for invalid MCP_PORT, got nil")
	}
}

func TestInvalidEnvVarHeadlessReturnsError(t *testing.T) {
	t.Setenv("MCP_BROWSER_HEADLESS", "not-a-bool")

	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil {
		t.Error("Load() expected error for invalid MCP_BROWSER_HEADLESS, got nil")
	}
}

func TestInvalidEnvVarAllowUpstreamProxyReturnsError(t *testing.T) {
	t.Setenv("MCP_ALLOW_UPSTREAM_PROXY", "sometimes")

	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil || !strings.Contains(err.Error(), "MCP_ALLOW_UPSTREAM_PROXY") {
		t.Errorf("Load() error = %v, want one naming MCP_ALLOW_UPSTREAM_PROXY", err)
	}
}

func TestInvalidEnvVarHumanizeInputReturnsError(t *testing.T) {
	t.Setenv("MCP_HUMANIZE_INPUT", "maybe")
	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil || !strings.Contains(err.Error(), "MCP_HUMANIZE_INPUT") {
		t.Errorf("Load() error = %v, want one naming MCP_HUMANIZE_INPUT", err)
	}
}

func TestInvalidEnvVarAllowPrivateNetworkReturnsError(t *testing.T) {
	t.Setenv("MCP_ALLOW_PRIVATE_NETWORK", "sometimes")

	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil || !strings.Contains(err.Error(), "MCP_ALLOW_PRIVATE_NETWORK") {
		t.Errorf("Load() error = %v, want one naming MCP_ALLOW_PRIVATE_NETWORK", err)
	}
}

// TestValidate checks the server.allowedHosts rules: any non-empty entry is
// accepted, and an empty entry, from the file or MCP_ALLOWED_HOSTS, is not.
func TestValidate(t *testing.T) {
	for _, hosts := range [][]string{nil, {"localhost"}, {"localhost", "mcp.internal:8443", "[::1]"}} {
		cfg := LoadWithDefaults()
		cfg.Server.AllowedHosts = hosts
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("allowedHosts %q: Validate() = %v, want no errors", hosts, errs)
		}
	}

	for _, hosts := range [][]string{{""}, {"localhost", " "}} {
		cfg := LoadWithDefaults()
		cfg.Server.AllowedHosts = hosts
		errs := cfg.Validate()
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), "allowedHosts") {
			t.Errorf("allowedHosts %q: Validate() = %v, want one error naming allowedHosts", hosts, errs)
		}
	}

	t.Run("challengeWaitMs range", func(t *testing.T) {
		for _, ms := range []int{0, 1, 15000, 600000} {
			cfg := LoadWithDefaults()
			cfg.Tools.ChallengeWaitMs = ms
			if errs := cfg.Validate(); len(errs) != 0 {
				t.Errorf("challengeWaitMs %d: Validate() = %v, want no errors", ms, errs)
			}
		}
		for _, ms := range []int{-1, 600001} {
			cfg := LoadWithDefaults()
			cfg.Tools.ChallengeWaitMs = ms
			errs := cfg.Validate()
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "challengeWaitMs") {
				t.Errorf("challengeWaitMs %d: Validate() = %v, want one error naming challengeWaitMs", ms, errs)
			}
		}
	})

	t.Run("a non-numeric MCP_CHALLENGE_WAIT_MS fails Load", func(t *testing.T) {
		t.Setenv("MCP_CHALLENGE_WAIT_MS", "soon")
		_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
		if err == nil || !strings.Contains(err.Error(), "MCP_CHALLENGE_WAIT_MS") {
			t.Errorf("Load() error = %v, want one naming MCP_CHALLENGE_WAIT_MS", err)
		}
	})

	t.Run("yaml sets challengeWaitMs", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("tools:\n  challengeWaitMs: 0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Tools.ChallengeWaitMs != 0 {
			t.Errorf("Tools.ChallengeWaitMs = %d, want 0 from yaml", cfg.Tools.ChallengeWaitMs)
		}
	})

	t.Run("yaml sets allowedHosts", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		yaml := "server:\n  allowedHosts: [\"localhost\", \"mcp.internal:8443\"]\n"
		if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if want := []string{"localhost", "mcp.internal:8443"}; !reflect.DeepEqual(cfg.Server.AllowedHosts, want) {
			t.Errorf("Server.AllowedHosts = %v, want %v", cfg.Server.AllowedHosts, want)
		}
	})

	t.Run("an empty or misspelled entry in MCP_ALLOWED_ORIGINS fails Load", func(t *testing.T) {
		for _, origins := range []string{"http://localhost:6274,,https://app.example", "HTTP://localhost:6274"} {
			t.Setenv("MCP_ALLOWED_ORIGINS", origins)
			_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
			if err == nil || !strings.Contains(err.Error(), "invalid allowed origin") {
				t.Errorf("MCP_ALLOWED_ORIGINS=%q: Load() error = %v, want an invalid allowed origin", origins, err)
			}
		}
	})

	t.Run("an empty entry in MCP_ALLOWED_HOSTS fails Load", func(t *testing.T) {
		t.Setenv("MCP_ALLOWED_HOSTS", "localhost,,mcp.internal")
		_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
		if err == nil || !strings.Contains(err.Error(), "MCP_ALLOWED_HOSTS") {
			t.Errorf("Load() error = %v, want one naming MCP_ALLOWED_HOSTS", err)
		}
	})
}

func TestValidateValidConfig(t *testing.T) {
	cfg := LoadWithDefaults()
	errs := cfg.Validate()
	if len(errs) > 0 {
		t.Errorf("Validate() returned errors for valid config: %v", errs)
	}
}

func TestValidatePortRange(t *testing.T) {
	tests := []struct {
		port    int
		wantErr bool
	}{
		{port: 0, wantErr: true},
		{port: -1, wantErr: true},
		{port: 1, wantErr: false},
		{port: 3000, wantErr: false},
		{port: 65535, wantErr: false},
		{port: 65536, wantErr: true},
		{port: 100000, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("port_%d", tt.port), func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Server.Port = tt.port
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate() for port %d: hasErr = %v, wantErr = %v, errs = %v", tt.port, hasErr, tt.wantErr, errs)
			}
		})
	}
}

// TestValidateTimeoutBounds checks that each session.timeout setting must be
// positive and at most tools.MaxTimeoutMs.
func TestValidateTimeoutBounds(t *testing.T) {
	setters := map[string]func(*Config, int){
		"defaultMs":    func(c *Config, ms int) { c.Session.Timeout.DefaultMs = ms },
		"navigationMs": func(c *Config, ms int) { c.Session.Timeout.NavigationMs = ms },
		"elementMs":    func(c *Config, ms int) { c.Session.Timeout.ElementMs = ms },
		"scriptMs":     func(c *Config, ms int) { c.Session.Timeout.ScriptMs = ms },
	}
	tests := []struct {
		ms      int
		wantErr string
	}{
		{ms: 700000, wantErr: "must be at most 600000"},
		{ms: 600001, wantErr: "must be at most 600000"},
		{ms: 600000},
		{ms: 1},
		{ms: 0, wantErr: "must be positive"},
	}
	for key, set := range setters {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%s_%d", key, tt.ms), func(t *testing.T) {
				cfg := LoadWithDefaults()
				set(cfg, tt.ms)
				errs := cfg.Validate()
				if tt.wantErr == "" {
					if len(errs) != 0 {
						t.Errorf("Validate() = %v, want no errors", errs)
					}
					return
				}
				if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.wantErr) {
					t.Errorf("Validate() = %v, want one error containing %q", errs, tt.wantErr)
				}
			})
		}
	}

	t.Run("session.timeout.navigation 700000 in YAML fails to load", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("session:\n  timeout:\n    navigation: 700000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "invalid timeout navigation 700000ms: must be at most 600000") {
			t.Errorf("Load() error = %v, want the navigation timeout rejected", err)
		}
	})
}

func TestValidateBrowserType(t *testing.T) {
	tests := []struct {
		browserType string
		wantErr     bool
	}{
		{browserType: "chromium", wantErr: false},
		{browserType: "firefox", wantErr: false},
		{browserType: "webkit", wantErr: false},
		{browserType: "chrome", wantErr: true},
		{browserType: "safari", wantErr: true},
		{browserType: "", wantErr: true},
		{browserType: "invalid", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.browserType, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Browser.EnabledTypes = ValidBrowserTypes
			cfg.Browser.DefaultType = tt.browserType
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate() for browserType %q: hasErr = %v, wantErr = %v", tt.browserType, hasErr, tt.wantErr)
			}
		})
	}
}

func TestValidateTimeouts(t *testing.T) {
	tests := []struct {
		name           string
		defaultTimeout time.Duration
		idleTimeout    time.Duration
		wantErr        bool
	}{
		{name: "valid timeouts", defaultTimeout: 30 * time.Second, idleTimeout: 5 * time.Minute, wantErr: false},
		{name: "zero defaultTimeout", defaultTimeout: 0, idleTimeout: 5 * time.Minute, wantErr: true},
		{name: "negative defaultTimeout", defaultTimeout: -1 * time.Second, idleTimeout: 5 * time.Minute, wantErr: true},
		{name: "zero idleTimeout", defaultTimeout: 30 * time.Second, idleTimeout: 0, wantErr: true},
		{name: "negative idleTimeout", defaultTimeout: 30 * time.Second, idleTimeout: -1 * time.Minute, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Session.DefaultTimeout = tt.defaultTimeout
			cfg.Session.IdleTimeout = tt.idleTimeout
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate(): hasErr = %v, wantErr = %v, errs = %v", hasErr, tt.wantErr, errs)
			}
		})
	}
}

func TestValidateLogLevel(t *testing.T) {
	tests := []struct {
		level   string
		wantErr bool
	}{
		{level: "debug", wantErr: false},
		{level: "info", wantErr: false},
		{level: "warn", wantErr: false},
		{level: "error", wantErr: false},
		{level: "trace", wantErr: true},
		{level: "fatal", wantErr: true},
		{level: "", wantErr: true},
		{level: "DEBUG", wantErr: true}, // case-sensitive
	}

	for _, tt := range tests {
		t.Run(tt.level, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Logging.Level = tt.level
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate() for level %q: hasErr = %v, wantErr = %v", tt.level, hasErr, tt.wantErr)
			}
		})
	}
}

func TestValidateLogFormat(t *testing.T) {
	tests := []struct {
		format  string
		wantErr bool
	}{
		{format: "json", wantErr: false},
		{format: "text", wantErr: false},
		{format: "xml", wantErr: true},
		{format: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Logging.Format = tt.format
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate() for format %q: hasErr = %v, wantErr = %v", tt.format, hasErr, tt.wantErr)
			}
		})
	}
}

func TestValidateSessionLimits(t *testing.T) {
	tests := []struct {
		name     string
		maxTotal int
		wantErr  bool
	}{
		{name: "valid limit", maxTotal: 50, wantErr: false},
		{name: "one session", maxTotal: 1, wantErr: false},
		{name: "zero maxTotal", maxTotal: 0, wantErr: true},
		{name: "negative maxTotal", maxTotal: -1, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Session.MaxTotal = tt.maxTotal
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate(): hasErr = %v, wantErr = %v, errs = %v", hasErr, tt.wantErr, errs)
			}
		})
	}
}

// TestValidateMaxConnections checks that server.maxConnections defaults to
// 1024, that 0 (no cap) and a positive cap validate, and that a negative one
// does not.
func TestValidateMaxConnections(t *testing.T) {
	if got := LoadWithDefaults().Server.MaxConnections; got != 1024 {
		t.Errorf("default maxConnections = %d, want 1024", got)
	}
	for _, tt := range []struct {
		maxConnections int
		wantErr        bool
	}{
		{1024, false},
		{1, false},
		{0, false},
		{-1, true},
	} {
		cfg := LoadWithDefaults()
		cfg.Server.MaxConnections = tt.maxConnections
		errs := cfg.Validate()
		if tt.wantErr {
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "maxConnections") {
				t.Errorf("maxConnections %d: Validate() = %v, want one error naming maxConnections", tt.maxConnections, errs)
			}
		} else if len(errs) != 0 {
			t.Errorf("maxConnections %d: Validate() = %v, want none", tt.maxConnections, errs)
		}
	}
}

// TestBindHost checks that one pair of brackets around an IPv6 host is
// dropped, so "[::1]" and "::1" bind the same address.
func TestBindHost(t *testing.T) {
	for host, want := range map[string]string{
		"127.0.0.1": "127.0.0.1",
		"::1":       "::1",
		"[::1]":     "::1",
		"[::]":      "::",
		"":          "",
		"[":         "[",
		"[]":        "",
		"[::1":      "[::1",
		"::1]":      "::1]",
		"localhost": "localhost",
	} {
		sc := ServerConfig{Host: host}
		if got := sc.BindHost(); got != want {
			t.Errorf("BindHost(%q) = %q, want %q", host, got, want)
		}
	}
}

// TestListenAddr checks the address the server listens on: an IPv6 host,
// bracketed in the config or not, is bracketed once, and the empty host
// listens on every address.
func TestListenAddr(t *testing.T) {
	for host, want := range map[string]string{
		"127.0.0.1": "127.0.0.1:3000",
		"::1":       "[::1]:3000",
		"[::1]":     "[::1]:3000",
		"":          ":3000",
		"localhost": "localhost:3000",
	} {
		sc := ServerConfig{Host: host, Port: 3000}
		if got := sc.ListenAddr(); got != want {
			t.Errorf("ListenAddr() with host %q = %q, want %q", host, got, want)
		}
	}
}

// TestValidateUnauthenticatedBind checks that, with auth off, a host that
// binds beyond loopback fails Validate unless server.allowUnauthenticated is
// set, that the error names saved profiles when session.profileDir is set,
// and that with auth on any host validates without the key.
func TestValidateUnauthenticatedBind(t *testing.T) {
	nonLoopback := []string{"0.0.0.0", "", "::", "192.168.1.5", "myhost"}
	loopback := []string{"127.0.0.1", "127.0.0.2", "localhost", "::1", "[::1]"}

	for _, host := range nonLoopback {
		cfg := LoadWithDefaults()
		cfg.Server.Host = host
		errs := cfg.Validate()
		if len(errs) != 1 {
			t.Errorf("host %q with auth off: Validate() = %v, want one error", host, errs)
			continue
		}
		msg := errs[0].Error()
		for _, want := range []string{fmt.Sprintf("invalid server host %q with auth off", host), "MCP_ALLOW_UNAUTHENTICATED=true", "server.allowUnauthenticated", "auth.enabled"} {
			if !strings.Contains(msg, want) {
				t.Errorf("host %q: error %q does not contain %q", host, msg, want)
			}
		}
		if strings.Contains(msg, "saved profile") {
			t.Errorf("host %q without profileDir: error %q names saved profiles", host, msg)
		}

		cfg.Session.ProfileDir = "/srv/profiles"
		errs = cfg.Validate()
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), "use every tool and load or overwrite every saved profile") {
			t.Errorf("host %q with profileDir: Validate() = %v, want one error naming saved profiles", host, errs)
		}

		cfg.Server.AllowUnauthenticated = true
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("host %q with allowUnauthenticated: Validate() = %v, want none", host, errs)
		}
	}

	for _, host := range loopback {
		cfg := LoadWithDefaults()
		cfg.Server.Host = host
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("loopback host %q with auth off: Validate() = %v, want none", host, errs)
		}
	}

	t.Run("auth on", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Server.Host = "0.0.0.0"
		cfg.Auth = AuthConfig{
			Enabled:  true,
			Resource: "https://mcp.example.com/mcp",
			Issuers:  []AuthIssuerConfig{{Issuer: "https://idp.example.com"}},
		}
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("0.0.0.0 with auth on: Validate() = %v, want none", errs)
		}
	})

	t.Run("the file key", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("server:\n  host: \"0.0.0.0\"\n  allowUnauthenticated: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err != nil {
			t.Errorf("Load() with allowUnauthenticated: %v", err)
		}
		if err := os.WriteFile(path, []byte("server:\n  host: \"0.0.0.0\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "MCP_ALLOW_UNAUTHENTICATED") {
			t.Errorf("Load() without allowUnauthenticated = %v, want an error naming MCP_ALLOW_UNAUTHENTICATED", err)
		}
	})

	t.Run("an invalid MCP_ALLOW_UNAUTHENTICATED fails Load", func(t *testing.T) {
		t.Setenv("MCP_ALLOW_UNAUTHENTICATED", "sometimes")
		if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil || !strings.Contains(err.Error(), "invalid MCP_ALLOW_UNAUTHENTICATED") {
			t.Errorf("Load() error = %v, want one naming MCP_ALLOW_UNAUTHENTICATED", err)
		}
	})
}

// TestValidateConcurrencyLimits checks the call limits: maxConcurrentCalls
// must be at least 1, and maxConcurrentCallsPerPrincipal from 1 to it, but
// only with auth on; with auth off the share is neither checked nor used.
func TestValidateConcurrencyLimits(t *testing.T) {
	tests := []struct {
		name    string
		auth    bool
		total   int
		share   int
		wantErr string
	}{
		{name: "defaults without auth", total: 100, share: 20},
		{name: "defaults with auth", auth: true, total: 100, share: 20},
		{name: "share equal to total with auth", auth: true, total: 5, share: 5},
		{name: "zero total", total: 0, share: 0, wantErr: "maxConcurrentCalls 0"},
		{name: "negative total", total: -1, share: 0, wantErr: "maxConcurrentCalls -1"},
		{name: "zero share with auth", auth: true, total: 100, share: 0, wantErr: "maxConcurrentCallsPerPrincipal 0"},
		{name: "share above total with auth", auth: true, total: 10, share: 11, wantErr: "maxConcurrentCallsPerPrincipal 11"},
		{name: "zero share without auth", total: 100, share: 0},
		{name: "share above total without auth", total: 10, share: 11},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			if tt.auth {
				cfg.Auth = AuthConfig{
					Enabled:  true,
					Resource: "https://mcp.example.com/mcp",
					Issuers:  []AuthIssuerConfig{{Issuer: "https://idp.example.com"}},
				}
			}
			cfg.Tools.MaxConcurrentCalls = tt.total
			cfg.Tools.MaxConcurrentCallsPerPrincipal = tt.share
			errs := cfg.Validate()
			if tt.wantErr == "" {
				if len(errs) != 0 {
					t.Errorf("Validate() = %v, want no errors", errs)
				}
				return
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.wantErr) {
				t.Errorf("Validate() = %v, want one error naming %q", errs, tt.wantErr)
			}
		})
	}
}

func TestValidateNegativeSlowMo(t *testing.T) {
	cfg := LoadWithDefaults()
	cfg.Browser.SlowMo = -100
	errs := cfg.Validate()

	if len(errs) == 0 {
		t.Error("Validate() expected error for negative slowMo, got nil")
	}
}

func TestValidateReturnsAllErrors(t *testing.T) {
	cfg := &Config{
		Server: ServerConfig{
			Host: "",
			Port: 0, // invalid
		},
		Browser: BrowserConfig{
			DefaultType: "invalid", // invalid
			Headless:    true,
			SlowMo:      -1, // invalid
		},
		Session: SessionConfig{
			MaxTotal:       0, // invalid
			DefaultTimeout: 0, // invalid
			IdleTimeout:    0, // invalid
		},
		Logging: LoggingConfig{
			Level:  "invalid", // invalid
			Format: "invalid", // invalid
		},
	}

	errs := cfg.Validate()

	// Should have multiple errors
	if len(errs) < 5 {
		t.Errorf("Validate() returned %d errors, expected at least 5 for multiple invalid fields", len(errs))
	}
}

func TestParseBool(t *testing.T) {
	tests := []struct {
		input    string
		expected bool
		valid    bool
	}{
		{"true", true, true},
		{"TRUE", true, true},
		{"True", true, true},
		{"1", true, true},
		{"yes", true, true},
		{"YES", true, true},
		{"on", true, true},
		{"ON", true, true},
		{"false", false, true},
		{"FALSE", false, true},
		{"False", false, true},
		{"0", false, true},
		{"no", false, true},
		{"NO", false, true},
		{"off", false, true},
		{"OFF", false, true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result, ok := parseBool(tt.input)
			if ok != tt.valid {
				t.Errorf("parseBool(%q) ok = %v, want %v", tt.input, ok, tt.valid)
			}
			if result != tt.expected {
				t.Errorf("parseBool(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestParseBoolInvalidReturnsFalse(t *testing.T) {
	_, ok := parseBool("invalid")
	if ok {
		t.Error("parseBool with invalid input should return ok=false")
	}
	_, ok = parseBool("maybe")
	if ok {
		t.Error("parseBool with 'maybe' should return ok=false")
	}
}

func TestValidateRetrySettings(t *testing.T) {
	tests := []struct {
		name    string
		retry   RetrySettings
		wantErr bool
	}{
		{
			name: "valid default settings",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         0.1,
			},
			wantErr: false,
		},
		{
			name: "zero max attempts invalid",
			retry: RetrySettings{
				MaxAttempts:    0,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         0.1,
			},
			wantErr: true,
		},
		{
			name: "negative max attempts invalid",
			retry: RetrySettings{
				MaxAttempts:    -1,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         0.1,
			},
			wantErr: true,
		},
		{
			name: "negative initial backoff invalid",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: -100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         0.1,
			},
			wantErr: true,
		},
		{
			name: "negative max backoff invalid",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     -5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         0.1,
			},
			wantErr: true,
		},
		{
			name: "negative backoff factor invalid",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  -2.0,
				Jitter:         0.1,
			},
			wantErr: true,
		},
		{
			name: "jitter below 0 invalid",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         -0.1,
			},
			wantErr: true,
		},
		{
			name: "jitter above 1 invalid",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         1.5,
			},
			wantErr: true,
		},
		{
			name: "jitter at 0 valid",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         0.0,
			},
			wantErr: false,
		},
		{
			name: "jitter at 1 valid",
			retry: RetrySettings{
				MaxAttempts:    3,
				InitialBackoff: 100 * time.Millisecond,
				MaxBackoff:     5 * time.Second,
				BackoffFactor:  2.0,
				Jitter:         1.0,
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Retry = tt.retry
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate(): hasErr = %v, wantErr = %v, errs = %v", hasErr, tt.wantErr, errs)
			}
		})
	}
}

func TestLoadValidYAMLWithRetrySettings(t *testing.T) {
	yamlContent := `
retry:
  maxAttempts: 5
  initialBackoff: 200ms
  maxBackoff: 10s
  backoffFactor: 3.0
  jitter: 0.2
  retryableErrors: [-32002, -32004]
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Retry.MaxAttempts != 5 {
		t.Errorf("Retry.MaxAttempts = %d, want %d", cfg.Retry.MaxAttempts, 5)
	}
	if cfg.Retry.InitialBackoff != 200*time.Millisecond {
		t.Errorf("Retry.InitialBackoff = %v, want %v", cfg.Retry.InitialBackoff, 200*time.Millisecond)
	}
	if cfg.Retry.MaxBackoff != 10*time.Second {
		t.Errorf("Retry.MaxBackoff = %v, want %v", cfg.Retry.MaxBackoff, 10*time.Second)
	}
	if cfg.Retry.BackoffFactor != 3.0 {
		t.Errorf("Retry.BackoffFactor = %v, want %v", cfg.Retry.BackoffFactor, 3.0)
	}
	if cfg.Retry.Jitter != 0.2 {
		t.Errorf("Retry.Jitter = %v, want %v", cfg.Retry.Jitter, 0.2)
	}
	if len(cfg.Retry.RetryableErrors) != 2 {
		t.Errorf("Retry.RetryableErrors length = %d, want %d", len(cfg.Retry.RetryableErrors), 2)
	}
	if len(cfg.Retry.RetryableErrors) >= 1 && cfg.Retry.RetryableErrors[0] != -32002 {
		t.Errorf("Retry.RetryableErrors[0] = %d, want %d", cfg.Retry.RetryableErrors[0], -32002)
	}
	if len(cfg.Retry.RetryableErrors) >= 2 && cfg.Retry.RetryableErrors[1] != -32004 {
		t.Errorf("Retry.RetryableErrors[1] = %d, want %d", cfg.Retry.RetryableErrors[1], -32004)
	}
}

func TestRetrySettings_ToRetryConfig(t *testing.T) {
	settings := &RetrySettings{
		MaxAttempts:     5,
		InitialBackoff:  200 * time.Millisecond,
		MaxBackoff:      10 * time.Second,
		BackoffFactor:   3.0,
		Jitter:          0.2,
		RetryableErrors: []int{-32002, -32003, -32004},
	}

	retryConfig := settings.ToRetryConfig()

	if retryConfig.MaxAttempts != settings.MaxAttempts {
		t.Errorf("MaxAttempts = %d, want %d", retryConfig.MaxAttempts, settings.MaxAttempts)
	}
	if retryConfig.InitialBackoff != settings.InitialBackoff {
		t.Errorf("InitialBackoff = %v, want %v", retryConfig.InitialBackoff, settings.InitialBackoff)
	}
	if retryConfig.MaxBackoff != settings.MaxBackoff {
		t.Errorf("MaxBackoff = %v, want %v", retryConfig.MaxBackoff, settings.MaxBackoff)
	}
	if retryConfig.BackoffFactor != settings.BackoffFactor {
		t.Errorf("BackoffFactor = %v, want %v", retryConfig.BackoffFactor, settings.BackoffFactor)
	}
	if retryConfig.Jitter != settings.Jitter {
		t.Errorf("Jitter = %v, want %v", retryConfig.Jitter, settings.Jitter)
	}
	if len(retryConfig.RetryableErrors) != len(settings.RetryableErrors) {
		t.Errorf("RetryableErrors length = %d, want %d", len(retryConfig.RetryableErrors), len(settings.RetryableErrors))
	}

	// Verify that modifying the original doesn't affect the converted config (defensive copy)
	settings.RetryableErrors[0] = -99999
	if retryConfig.RetryableErrors[0] == -99999 {
		t.Error("ToRetryConfig should create a defensive copy of RetryableErrors")
	}
}

func TestLoadWithDefaults_EnabledToolsEmpty(t *testing.T) {
	cfg := LoadWithDefaults()
	if len(cfg.EnabledTools) != 0 {
		t.Errorf("default EnabledTools length = %d, want 0 (all tools enabled)", len(cfg.EnabledTools))
	}
}

func TestValidateEnabledTools(t *testing.T) {
	tests := []struct {
		name         string
		enabledTools []string
		wantErr      bool
	}{
		{
			name:         "empty list valid (all enabled)",
			enabledTools: nil,
			wantErr:      false,
		},
		{
			name:         "single valid tool",
			enabledTools: []string{"navigate"},
			wantErr:      false,
		},
		{
			name:         "multiple valid tools",
			enabledTools: []string{"session_create", "navigate", "click", "screenshot"},
			wantErr:      false,
		},
		{
			name:         "invalid tool name",
			enabledTools: []string{"nonexistent_tool"},
			wantErr:      true,
		},
		{
			name:         "mix of valid and invalid",
			enabledTools: []string{"navigate", "invalid_tool"},
			wantErr:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.EnabledTools = tt.enabledTools
			errs := cfg.Validate()

			hasErr := len(errs) > 0
			if hasErr != tt.wantErr {
				t.Errorf("Validate(): hasErr = %v, wantErr = %v, errs = %v", hasErr, tt.wantErr, errs)
			}
		})
	}
}

func TestLoadValidYAMLWithEnabledTools(t *testing.T) {
	yamlContent := `
enabled_tools:
  - navigate
  - click
  - session_create
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if len(cfg.EnabledTools) != 3 {
		t.Fatalf("EnabledTools length = %d, want 3", len(cfg.EnabledTools))
	}
	expected := []string{"navigate", "click", "session_create"}
	for i, name := range expected {
		if cfg.EnabledTools[i] != name {
			t.Errorf("EnabledTools[%d] = %q, want %q", i, cfg.EnabledTools[i], name)
		}
	}
}

func TestEnabledToolsEnvOverridesYAML(t *testing.T) {
	yamlContent := `
enabled_tools:
  - navigate
  - click
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("Failed to write temp config: %v", err)
	}

	t.Setenv("MCP_ENABLED_TOOLS", "session_create,screenshot")

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	// Env var should take precedence over YAML
	if len(cfg.EnabledTools) != 2 {
		t.Fatalf("EnabledTools length = %d, want 2", len(cfg.EnabledTools))
	}
	expected := []string{"session_create", "screenshot"}
	for i, name := range expected {
		if cfg.EnabledTools[i] != name {
			t.Errorf("EnabledTools[%d] = %q, want %q", i, cfg.EnabledTools[i], name)
		}
	}
}

func TestEnabledToolsEnvWithSpaces(t *testing.T) {
	t.Setenv("MCP_ENABLED_TOOLS", " navigate , click , screenshot ")

	cfg, err := Load("/nonexistent/path/config.yaml")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if len(cfg.EnabledTools) != 3 {
		t.Fatalf("EnabledTools length = %d, want 3", len(cfg.EnabledTools))
	}
	expected := []string{"navigate", "click", "screenshot"}
	for i, name := range expected {
		if cfg.EnabledTools[i] != name {
			t.Errorf("EnabledTools[%d] = %q, want %q", i, cfg.EnabledTools[i], name)
		}
	}
}

func TestEnabledToolsEnvInvalidToolReturnsError(t *testing.T) {
	t.Setenv("MCP_ENABLED_TOOLS", "navigate,invalid_tool")

	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil {
		t.Error("Load() expected error for invalid tool name in MCP_ENABLED_TOOLS, got nil")
	}
}

func TestLoadWithDefaults_RetryableErrors(t *testing.T) {
	cfg := LoadWithDefaults()

	if len(cfg.Retry.RetryableErrors) != 2 {
		t.Errorf("default RetryableErrors length = %d, want 2", len(cfg.Retry.RetryableErrors))
	}

	// Check for CodeElementNotFound (-32002) and CodeTimeout (-32003)
	hasElementNotFound := false
	hasTimeout := false
	for _, code := range cfg.Retry.RetryableErrors {
		if code == -32002 {
			hasElementNotFound = true
		}
		if code == -32003 {
			hasTimeout = true
		}
	}

	if !hasElementNotFound {
		t.Error("default RetryableErrors should include CodeElementNotFound (-32002)")
	}
	if !hasTimeout {
		t.Error("default RetryableErrors should include CodeTimeout (-32003)")
	}
}

func TestLoadConfig(t *testing.T) {
	t.Run("defaults: idle timeout is 15m", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("session:\n  maxTotal: 3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Session.IdleTimeout != 15*time.Minute {
			t.Errorf("Session.IdleTimeout = %v, want 15m", cfg.Session.IdleTimeout)
		}
	})

	t.Run("default response budget is 40000", func(t *testing.T) {
		cfg, err := Load("/nonexistent/path/config.yaml")
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Tools.MaxResponseChars != 40000 {
			t.Errorf("Tools.MaxResponseChars = %d, want 40000", cfg.Tools.MaxResponseChars)
		}
		if got := cfg.Tools.ToResponseConfig().MaxResponseChars; got != 40000 {
			t.Errorf("ToResponseConfig().MaxResponseChars = %d, want 40000", got)
		}
	})

	t.Run("yaml sets response budget", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("tools:\n  maxResponseChars: 1234\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Tools.MaxResponseChars != 1234 {
			t.Errorf("Tools.MaxResponseChars = %d, want 1234", cfg.Tools.MaxResponseChars)
		}
	})

	t.Run("yaml allows private network", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("tools:\n  allowPrivateNetwork: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if !cfg.Tools.AllowPrivateNetwork || !cfg.Tools.ToURLPolicy().AllowPrivateNetwork {
			t.Errorf("Tools.AllowPrivateNetwork = %v, want true", cfg.Tools.AllowPrivateNetwork)
		}
		// A file without the allowUpstreamProxy key loads with it off.
		if cfg.Tools.AllowUpstreamProxy {
			t.Error("Tools.AllowUpstreamProxy = true, want false when the file leaves it out")
		}
	})

	t.Run("yaml humanizes input", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("tools:\n  humanizeInput: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if !cfg.Tools.HumanizeInput || !cfg.Tools.ToResponseConfig().HumanizeInput {
			t.Errorf("Tools.HumanizeInput = %v, want true and copied to ResponseConfig", cfg.Tools.HumanizeInput)
		}
	})

	t.Run("yaml allows upstream proxy", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("tools:\n  allowUpstreamProxy: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if !cfg.Tools.AllowUpstreamProxy || !cfg.Tools.ToURLPolicy().AllowUpstreamProxy {
			t.Errorf("Tools.AllowUpstreamProxy = %v, want true", cfg.Tools.AllowUpstreamProxy)
		}
		if cfg.Tools.AllowPrivateNetwork {
			t.Error("Tools.AllowPrivateNetwork = true, want false: the settings are independent")
		}
	})

	t.Run("env overrides response budget", func(t *testing.T) {
		t.Setenv("MCP_MAX_RESPONSE_CHARS", "500")
		cfg, err := Load("/nonexistent/path/config.yaml")
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Tools.MaxResponseChars != 500 {
			t.Errorf("Tools.MaxResponseChars = %d, want 500", cfg.Tools.MaxResponseChars)
		}
	})

	t.Run("yaml enables get_links", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("enabled_tools: [session_create, get_links]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if want := []string{"session_create", "get_links"}; !reflect.DeepEqual(cfg.EnabledTools, want) {
			t.Errorf("EnabledTools = %v, want %v", cfg.EnabledTools, want)
		}
	})

	t.Run("env enables get_links", func(t *testing.T) {
		t.Setenv("MCP_ENABLED_TOOLS", "session_create,get_links")
		cfg, err := Load("/nonexistent/path/config.yaml")
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if want := []string{"session_create", "get_links"}; !reflect.DeepEqual(cfg.EnabledTools, want) {
			t.Errorf("EnabledTools = %v, want %v", cfg.EnabledTools, want)
		}
	})

	t.Run("yaml enables fetch alone", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("enabled_tools: [fetch]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if want := []string{"fetch"}; !reflect.DeepEqual(cfg.EnabledTools, want) {
			t.Errorf("EnabledTools = %v, want %v", cfg.EnabledTools, want)
		}
	})

	t.Run("env enables fetch alone", func(t *testing.T) {
		t.Setenv("MCP_ENABLED_TOOLS", "fetch")
		cfg, err := Load("/nonexistent/path/config.yaml")
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if want := []string{"fetch"}; !reflect.DeepEqual(cfg.EnabledTools, want) {
			t.Errorf("EnabledTools = %v, want %v", cfg.EnabledTools, want)
		}
	})

	for _, value := range []string{"0", "-5", "abc", "1.5"} {
		t.Run("invalid MCP_MAX_RESPONSE_CHARS "+value, func(t *testing.T) {
			t.Setenv("MCP_MAX_RESPONSE_CHARS", value)
			_, err := Load("/nonexistent/path/config.yaml")
			if err == nil {
				t.Fatalf("Load() expected error for MCP_MAX_RESPONSE_CHARS=%q, got nil", value)
			}
			if !strings.Contains(err.Error(), "MCP_MAX_RESPONSE_CHARS") {
				t.Errorf("error %q does not name MCP_MAX_RESPONSE_CHARS", err)
			}
		})
	}

	t.Run("default allowedOrigins is empty (loopback)", func(t *testing.T) {
		cfg, err := Load("/nonexistent/path/config.yaml")
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if len(cfg.Server.AllowedOrigins) != 0 {
			t.Errorf("Server.AllowedOrigins = %v, want empty", cfg.Server.AllowedOrigins)
		}
	})

	t.Run("yaml sets allowedOrigins", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		yaml := "server:\n  allowedOrigins: [\"https://app.example\", \"http://[::1]:6274\"]\n"
		if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if want := []string{"https://app.example", "http://[::1]:6274"}; !reflect.DeepEqual(cfg.Server.AllowedOrigins, want) {
			t.Errorf("Server.AllowedOrigins = %v, want %v", cfg.Server.AllowedOrigins, want)
		}
	})

	t.Run("non-canonical allowed origin names the form to use", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Server.AllowedOrigins = []string{"https://App.Example:443"}
		errs := cfg.Validate()
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), `"https://app.example"`) {
			t.Errorf("Validate() = %v, want one error naming \"https://app.example\"", errs)
		}
	})

	t.Run("uncompressed IPv6 allowed origin names the compressed form", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Server.AllowedOrigins = []string{"http://[0:0:0:0:0:0:0:1]:3000"}
		errs := cfg.Validate()
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), `"http://[::1]:3000"`) {
			t.Errorf("Validate() = %v, want one error naming \"http://[::1]:3000\"", errs)
		}
	})

	t.Run("leading-zero port names the plain form", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Server.AllowedOrigins = []string{"http://localhost:06274"}
		errs := cfg.Validate()
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), `"http://localhost:6274"`) {
			t.Errorf("Validate() = %v, want one error naming \"http://localhost:6274\"", errs)
		}
	})

	t.Run("canonical allowed origins are valid", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Server.AllowedOrigins = []string{"https://app.example", "http://localhost:6274", "https://app.example:8443", "http://[::1]:3000",
			"http://[::1]", "https://xn--bcher-kva.example", "http://localhost:65535"}
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("Validate() = %v, want none", errs)
		}
	})

	for _, origin := range []string{"app.example", "ftp://app.example", "https://app.example/", "https://app.example/path", "https://", "*",
		"https://App.Example", "HTTPS://app.example", "https://app.example:443", "http://localhost:80",
		"http://localhost:", "http://localhost:0080", "http://localhost:0", "http://localhost:99999", "https://bücher.example",
		"http://[0:0:0:0:0:0:0:1]", "http://[0:0:0:0:0:0:0:1]:3000", "http://[::FFFF:7f00:1]", "http://[not-an-ip]"} {
		t.Run("invalid allowed origin "+origin, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Server.AllowedOrigins = []string{origin}
			errs := cfg.Validate()
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "allowed origin") {
				t.Errorf("Validate() = %v, want one allowed origin error", errs)
			}
		})
	}

	t.Run("removed maxPerConnection key", func(t *testing.T) {
		logs := captureWarnings(t)
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("session:\n  maxPerConnection: 10\n  maxTotal: 2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Session.MaxTotal != 2 {
			t.Errorf("Session.MaxTotal = %d, want 2", cfg.Session.MaxTotal)
		}
		warnings := logs.lines()
		if len(warnings) != 1 {
			t.Fatalf("got %d warnings, want 1: %v", len(warnings), warnings)
		}
		if !strings.Contains(warnings[0], "maxPerConnection") || !strings.Contains(warnings[0], "maxTotal") {
			t.Errorf("warning %q does not name maxPerConnection and maxTotal", warnings[0])
		}
	})

	t.Run("no warning without removed keys", func(t *testing.T) {
		logs := captureWarnings(t)
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("session:\n  maxTotal: 2\nenabled_tools: [navigate]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if warnings := logs.lines(); len(warnings) != 0 {
			t.Errorf("got warnings %v, want none", warnings)
		}
	})

	t.Run("disabled tool in enabled_tools from file", func(t *testing.T) {
		logs := captureWarnings(t)
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("enabled_tools: [session_list, navigate]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		assertOnlyNavigate(t, cfg, logs)
	})

	t.Run("disabled tool in enabled_tools from env", func(t *testing.T) {
		logs := captureWarnings(t)
		t.Setenv("MCP_ENABLED_TOOLS", "session_list,navigate")
		cfg, err := Load("/nonexistent/path/config.yaml")
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		assertOnlyNavigate(t, cfg, logs)
	})

	t.Run("disabled tool alone enables no tools", func(t *testing.T) {
		captureWarnings(t)
		t.Setenv("MCP_ENABLED_TOOLS", "session_list")
		cfg, err := Load("/nonexistent/path/config.yaml")
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.EnabledTools == nil || len(cfg.EnabledTools) != 0 {
			t.Errorf("EnabledTools = %#v, want an empty, non-nil list", cfg.EnabledTools)
		}
		if cfg.ToolEnabled("navigate") {
			t.Error("ToolEnabled(navigate) = true, want false")
		}
	})

	t.Run("maxPerPrincipal", func(t *testing.T) {
		const authYAML = "auth:\n  enabled: true\n  resource: \"https://mcp.example.com/mcp\"\n  issuers:\n    - issuer: \"https://idp.example.com\"\n"
		tests := []struct {
			name    string
			yaml    string
			want    int
			wantErr bool
		}{
			{name: "default with auth", yaml: authYAML, want: DefaultMaxPerPrincipal},
			{name: "set with auth", yaml: authYAML + "session:\n  maxPerPrincipal: 3\n", want: 3},
			{name: "equal to maxTotal with auth", yaml: authYAML + "session:\n  maxTotal: 4\n  maxPerPrincipal: 4\n", want: 4},
			{name: "zero with auth", yaml: authYAML + "session:\n  maxPerPrincipal: 0\n", wantErr: true},
			{name: "negative with auth", yaml: authYAML + "session:\n  maxPerPrincipal: -1\n", wantErr: true},
			{name: "above maxTotal with auth", yaml: authYAML + "session:\n  maxTotal: 5\n  maxPerPrincipal: 6\n", wantErr: true},
			{name: "maxTotal 1 and default without auth", yaml: "session:\n  maxTotal: 1\n", want: DefaultMaxPerPrincipal},
			{name: "zero without auth is not checked", yaml: "session:\n  maxPerPrincipal: 0\n", want: 0},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "config.yaml")
				if err := os.WriteFile(path, []byte(tt.yaml), 0o600); err != nil {
					t.Fatal(err)
				}
				cfg, err := Load(path)
				if tt.wantErr {
					if err == nil || !strings.Contains(err.Error(), "maxPerPrincipal") {
						t.Errorf("Load() error = %v, want one naming maxPerPrincipal", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("Load() error = %v", err)
				}
				if cfg.Session.MaxPerPrincipal != tt.want {
					t.Errorf("MaxPerPrincipal = %d, want %d", cfg.Session.MaxPerPrincipal, tt.want)
				}
			})
		}
	})

	t.Run("ToProfileConfig is per principal only with auth", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Session.ProfileDir = "/srv/profiles"
		if pc := cfg.ToProfileConfig(); pc.Dir != "/srv/profiles" || pc.PerPrincipal {
			t.Errorf("auth off: ToProfileConfig = %+v", pc)
		}
		cfg.Auth.Enabled = true
		if pc := cfg.ToProfileConfig(); !pc.PerPrincipal {
			t.Errorf("auth on: ToProfileConfig = %+v, want PerPrincipal", pc)
		}
	})

	t.Run("session_list kept with auth enabled", func(t *testing.T) {
		logs := captureWarnings(t)
		path := filepath.Join(t.TempDir(), "config.yaml")
		content := "auth:\n  enabled: true\n  resource: \"https://mcp.example.com/mcp\"\n  issuers:\n    - issuer: \"https://idp.example.com\"\n" +
			"enabled_tools: [session_list, navigate]\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if want := []string{"session_list", "navigate"}; !reflect.DeepEqual(cfg.EnabledTools, want) {
			t.Errorf("EnabledTools = %v, want %v", cfg.EnabledTools, want)
		}
		if warnings := logs.lines(); len(warnings) != 0 {
			t.Errorf("got warnings %v, want none", warnings)
		}
	})

	t.Run("unknown tool in enabled_tools still fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("enabled_tools: [no_such_tool]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "no_such_tool") {
			t.Errorf("Load() error = %v, want an invalid enabled tool error naming no_such_tool", err)
		}
	})

	t.Run("no enabled_tools enables every tool", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("enabled_tools: []\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if !cfg.ToolEnabled("navigate") || !cfg.ToolEnabled("fetch") {
			t.Error("ToolEnabled = false with an empty enabled_tools, want every tool enabled")
		}
	})

	t.Run("empty enabled_tools enables every tool with auth on", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		content := "auth:\n  enabled: true\n  resource: \"https://mcp.example.com/mcp\"\n  issuers:\n    - issuer: \"https://idp.example.com\"\n" +
			"enabled_tools: []\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.EnabledTools != nil {
			t.Errorf("EnabledTools = %#v, want nil", cfg.EnabledTools)
		}
		for _, name := range []string{"navigate", "fetch", "session_list"} {
			if !cfg.ToolEnabled(name) {
				t.Errorf("ToolEnabled(%q) = false with auth on and an empty enabled_tools, want true", name)
			}
		}
	})

	t.Run("yaml zero budget fails validation", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Tools.MaxResponseChars = 0
		errs := cfg.Validate()
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), "maxResponseChars") {
			t.Errorf("Validate() = %v, want one maxResponseChars error", errs)
		}
	})
}

// warningLog collects the messages of the warnings logged while a test runs.
type warningLog struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warningLog) lines() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.msgs)
}

// warningHandler is a slog.Handler that records each warning's message and
// attributes as one line.
type warningHandler struct{ log *warningLog }

func (h warningHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (h warningHandler) WithAttrs([]slog.Attr) slog.Handler           { return h }
func (h warningHandler) WithGroup(string) slog.Handler                { return h }
func (h warningHandler) Handle(_ context.Context, r slog.Record) error {
	line := r.Message
	r.Attrs(func(a slog.Attr) bool {
		line += " " + a.String()
		return true
	})
	h.log.mu.Lock()
	defer h.log.mu.Unlock()
	h.log.msgs = append(h.log.msgs, line)
	return nil
}

// captureWarnings routes slog's default logger to a warningLog for the rest of
// the test. The "config file not found" warning is left out, so tests count
// only the warnings about removed settings.
func captureWarnings(t *testing.T) *filteredWarnings {
	t.Helper()
	log := &warningLog{}
	prev := slog.Default()
	slog.SetDefault(slog.New(warningHandler{log: log}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &filteredWarnings{log: log}
}

// filteredWarnings reads a warningLog without the "config file not found"
// warning.
type filteredWarnings struct{ log *warningLog }

func (f *filteredWarnings) lines() []string {
	var out []string
	for _, l := range f.log.lines() {
		if !strings.HasPrefix(l, "config file not found") {
			out = append(out, l)
		}
	}
	return out
}

// assertOnlyNavigate checks that cfg enables navigate only, and that one
// warning naming session_list was logged.
func assertOnlyNavigate(t *testing.T, cfg *Config, logs *filteredWarnings) {
	t.Helper()
	if want := []string{"navigate"}; !reflect.DeepEqual(cfg.EnabledTools, want) {
		t.Errorf("EnabledTools = %v, want %v", cfg.EnabledTools, want)
	}
	if !cfg.ToolEnabled("navigate") || cfg.ToolEnabled("session_list") || cfg.ToolEnabled("click") {
		t.Error("ToolEnabled: want navigate only")
	}
	warnings := logs.lines()
	if len(warnings) != 1 || !strings.Contains(warnings[0], "session_list") || !strings.Contains(warnings[0], "auth") {
		t.Errorf("warnings = %v, want one naming session_list and saying it needs auth", warnings)
	}
}

func TestValidateAuth(t *testing.T) {
	valid := func() AuthConfig {
		return AuthConfig{
			Enabled:  true,
			Resource: "https://mcp.example.com/mcp",
			Issuers:  []AuthIssuerConfig{{Issuer: "https://idp.example.com/realms/agents"}},
		}
	}
	tests := []struct {
		name    string
		mutate  func(*AuthConfig)
		wantErr string
	}{
		{name: "valid", mutate: func(*AuthConfig) {}},
		{name: "disabled skips checks", mutate: func(a *AuthConfig) { *a = AuthConfig{Resource: "not a url"} }},
		{name: "missing resource", mutate: func(a *AuthConfig) { a.Resource = "" }, wantErr: "required"},
		{name: "relative resource", mutate: func(a *AuthConfig) { a.Resource = "/mcp" }, wantErr: "absolute URL"},
		{name: "resource with fragment", mutate: func(a *AuthConfig) { a.Resource = "https://mcp.example.com/mcp#x" }, wantErr: "fragment"},
		{name: "resource with query", mutate: func(a *AuthConfig) { a.Resource = "https://mcp.example.com/mcp?a=b" }, wantErr: "query"},
		{name: "http resource", mutate: func(a *AuthConfig) { a.Resource = "http://mcp.example.com/mcp" }, wantErr: "https"},
		{name: "http issuer", mutate: func(a *AuthConfig) { a.Issuers[0].Issuer = "http://idp.example.com" }, wantErr: "https"},
		{name: "http jwksURI", mutate: func(a *AuthConfig) { a.Issuers[0].JWKSURI = "http://idp.example.com/jwks" }, wantErr: "https"},
		{name: "no issuers", mutate: func(a *AuthConfig) { a.Issuers = nil }, wantErr: "at least one"},
		{name: "duplicate issuer", mutate: func(a *AuthConfig) { a.Issuers = append(a.Issuers, a.Issuers[0]) }, wantErr: "more than once"},
		{name: "loopback http issuer", mutate: func(a *AuthConfig) {
			a.Resource = "http://127.0.0.1:3000/mcp"
			a.Issuers[0].Issuer = "http://127.0.0.1:8080"
			a.Issuers[0].JWKSURI = "http://localhost:8080/jwks"
		}},
		{name: "loopback ipv6 resource", mutate: func(a *AuthConfig) { a.Resource = "http://[::1]:3000/mcp" }},
		{name: "empty audience", mutate: func(a *AuthConfig) { a.Issuers[0].Audiences = []string{""} },
			wantErr: `invalid auth issuer "https://idp.example.com/realms/agents": audiences must not contain an empty entry`},
		{name: "white-space audience", mutate: func(a *AuthConfig) { a.Issuers[0].Audiences = []string{"  "} },
			wantErr: `invalid auth issuer "https://idp.example.com/realms/agents": audiences must not contain an empty entry`},
		{name: "empty audience among others", mutate: func(a *AuthConfig) { a.Issuers[0].Audiences = []string{"client-a", "", " "} },
			wantErr: "audiences must not contain an empty entry"},
		{name: "client audience", mutate: func(a *AuthConfig) { a.Issuers[0].Audiences = []string{"client-a"} }},
		{name: "clients and scopes", mutate: func(a *AuthConfig) {
			a.Issuers[0].AllowedClients = []string{"client-a", "client-b"}
			a.Issuers[0].RequiredScopes = []string{"mcp:use", "api://x/.default", "!#[]~"}
		}},
		{name: "scope with a space", mutate: func(a *AuthConfig) { a.Issuers[0].RequiredScopes = []string{"a b"} },
			wantErr: `requiredScopes entry "a b" is not a scope token`},
		{name: "scope with a quote", mutate: func(a *AuthConfig) { a.Issuers[0].RequiredScopes = []string{`a"b`} },
			wantErr: `requiredScopes entry "a\"b" is not a scope token`},
		{name: "scope with a backslash", mutate: func(a *AuthConfig) { a.Issuers[0].RequiredScopes = []string{`a\b`} },
			wantErr: "is not a scope token"},
		{name: "scope with a non-ASCII letter", mutate: func(a *AuthConfig) { a.Issuers[0].RequiredScopes = []string{"é"} },
			wantErr: "is not a scope token"},
		{name: "empty scope", mutate: func(a *AuthConfig) { a.Issuers[0].RequiredScopes = []string{""} },
			wantErr: `invalid auth issuer "https://idp.example.com/realms/agents": requiredScopes must not contain an empty entry`},
		{name: "repeated scope", mutate: func(a *AuthConfig) { a.Issuers[0].RequiredScopes = []string{"mcp:use", "mcp:use"} },
			wantErr: `requiredScopes lists "mcp:use" more than once`},
		{name: "empty client", mutate: func(a *AuthConfig) { a.Issuers[0].AllowedClients = []string{" "} },
			wantErr: `invalid auth issuer "https://idp.example.com/realms/agents": allowedClients must not contain an empty entry`},
		{name: "repeated client", mutate: func(a *AuthConfig) { a.Issuers[0].AllowedClients = []string{"a", "b", "a"} },
			wantErr: `allowedClients lists "a" more than once`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Auth = valid()
			tt.mutate(&cfg.Auth)
			errs := cfg.Validate()
			if tt.wantErr == "" {
				if len(errs) > 0 {
					t.Fatalf("Validate() = %v, want no errors", errs)
				}
				return
			}
			if len(errs) != 1 {
				t.Fatalf("Validate() = %v, want exactly one error containing %q", errs, tt.wantErr)
			}
			if !strings.Contains(errs[0].Error(), tt.wantErr) {
				t.Errorf("Validate() error = %q, want it to contain %q", errs[0], tt.wantErr)
			}
		})
	}
}

func TestLoadAuthFromYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	yamlContent := `
auth:
  enabled: true
  resource: "https://mcp.example.com/mcp"
  issuers:
    - issuer: "https://a.example.com"
      audiences: ["client-a"]
      allowedClients: ["client-a", "client-b"]
      requiredScopes: ["mcp:use", "x"]
      requireAccessTokenType: true
    - issuer: "https://b.example.com"
      jwksURI: "https://b.example.com/keys"
      requiredScopes: ["x", "y"]
`
	if err := os.WriteFile(path, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.Auth.Enabled || cfg.Auth.Resource != "https://mcp.example.com/mcp" || len(cfg.Auth.Issuers) != 2 {
		t.Fatalf("Auth = %+v", cfg.Auth)
	}
	if got := cfg.Auth.EffectiveAudiences(cfg.Auth.Issuers[0]); len(got) != 1 || got[0] != "client-a" {
		t.Errorf("EffectiveAudiences(a) = %v, want [client-a]", got)
	}
	if got := cfg.Auth.EffectiveAudiences(cfg.Auth.Issuers[1]); len(got) != 1 || got[0] != "https://mcp.example.com/mcp" {
		t.Errorf("EffectiveAudiences(b) = %v, want [resource]", got)
	}
	if cfg.Auth.Issuers[1].JWKSURI != "https://b.example.com/keys" {
		t.Errorf("JWKSURI = %q", cfg.Auth.Issuers[1].JWKSURI)
	}
	if got := cfg.Auth.Issuers[0].AllowedClients; !slices.Equal(got, []string{"client-a", "client-b"}) {
		t.Errorf("AllowedClients(a) = %v", got)
	}
	if !cfg.Auth.Issuers[0].RequireAccessTokenType || cfg.Auth.Issuers[1].RequireAccessTokenType {
		t.Errorf("RequireAccessTokenType = %v, %v; want true, false",
			cfg.Auth.Issuers[0].RequireAccessTokenType, cfg.Auth.Issuers[1].RequireAccessTokenType)
	}
	if got := cfg.Auth.Issuers[1].AllowedClients; got != nil {
		t.Errorf("AllowedClients(b) = %v, want none", got)
	}
	if got := cfg.Auth.ScopesSupported(); !slices.Equal(got, []string{"mcp:use", "x", "y"}) {
		t.Errorf("ScopesSupported() = %v, want [mcp:use x y]", got)
	}
	cfg.Auth.Issuers[0].RequiredScopes, cfg.Auth.Issuers[1].RequiredScopes = nil, nil
	if got := cfg.Auth.ScopesSupported(); got != nil {
		t.Errorf("ScopesSupported() with no required scopes = %v, want nil", got)
	}
	if LoadWithDefaults().Auth.Enabled {
		t.Error("auth is enabled by default")
	}
}

// TestToolEnabledAuthOnly checks that ToolEnabled leaves out an auth-only tool
// with auth off, even with every tool enabled, and serves it with auth on.
func TestToolEnabledAuthOnly(t *testing.T) {
	cfg := LoadWithDefaults()
	for _, name := range []string{"session_list", "session_list_profiles"} {
		if cfg.ToolEnabled(name) {
			t.Errorf("ToolEnabled(%s) with auth off = true, want false", name)
		}
	}
	if !cfg.ToolEnabled("session_delete_profile") {
		t.Error("ToolEnabled(session_delete_profile) with auth off = false, want true")
	}
	if !cfg.ToolEnabled("navigate") {
		t.Error("ToolEnabled(navigate) with auth off = false, want true")
	}
	cfg.Auth.Enabled = true
	for _, name := range []string{"session_list", "session_list_profiles"} {
		if !cfg.ToolEnabled(name) {
			t.Errorf("ToolEnabled(%s) with auth on = false, want true", name)
		}
	}
}

// TestValidateProfileLimits checks that a config file without the profile
// limit keys loads with their defaults, that ToProfileConfig carries them, and
// that either key set below 1 fails Validate.
func TestValidateProfileLimits(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("session:\n  profileDir: /var/lib/profiles\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Session.MaxProfileBytes != 5242880 || cfg.Session.MaxProfilesPerPrincipal != 20 {
		t.Errorf("profile limits = %d bytes, %d profiles; want 5242880, 20", cfg.Session.MaxProfileBytes, cfg.Session.MaxProfilesPerPrincipal)
	}
	if errs := cfg.Validate(); len(errs) != 0 {
		t.Errorf("Validate() = %v, want no errors", errs)
	}
	if pc := cfg.ToProfileConfig(); pc.MaxBytes != 5242880 || pc.MaxCount != 20 {
		t.Errorf("ToProfileConfig limits = %d, %d; want 5242880, 20", pc.MaxBytes, pc.MaxCount)
	}

	for _, tt := range []struct {
		key string
		set func(*Config)
	}{
		{"maxProfileBytes", func(c *Config) { c.Session.MaxProfileBytes = 0 }},
		{"maxProfilesPerPrincipal", func(c *Config) { c.Session.MaxProfilesPerPrincipal = 0 }},
	} {
		t.Run(tt.key+" 0", func(t *testing.T) {
			cfg := LoadWithDefaults()
			tt.set(cfg)
			errs := cfg.Validate()
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.key) {
				t.Errorf("Validate() = %v, want one error naming %s", errs, tt.key)
			}
		})
	}
}

// TestShippedConfigLogLevel checks that the repository's config.yaml, which
// task run and the Docker image load, logs at info, the code default.
func TestShippedConfigLogLevel(t *testing.T) {
	t.Setenv("MCP_LOG_LEVEL", "")
	cfg, err := Load(filepath.Join("..", "..", "config.yaml"))
	if err != nil {
		t.Fatalf("Load(config.yaml): %v", err)
	}
	if cfg.Logging.Level != "info" {
		t.Errorf("Logging.Level = %q, want info", cfg.Logging.Level)
	}
	if DefaultLogLevel != "info" {
		t.Errorf("DefaultLogLevel = %q, want info, the shipped level", DefaultLogLevel)
	}
}

// refusedRowFor returns the first row of refusedLaunchArgs that matches arg.
func refusedRowFor(arg string) refusedLaunchArg {
	for _, row := range refusedLaunchArgs {
		if row.matches(arg) {
			return row
		}
	}
	return refusedLaunchArg{}
}

// TestValidateBrowserProxyArgs checks that, while tools.allowPrivateNetwork
// is off, every launch argument that would send a browser around the egress
// proxy fails Validate naming it, in every engine's args, and that startup
// fails naming the environment variable that does the same. With the setting
// on, and for the shipped config.yaml, the config loads.
func TestValidateBrowserProxyArgs(t *testing.T) {
	engines := map[string]func(*Config) *[]string{
		"chromium": func(c *Config) *[]string { return &c.Browser.Chromium.Args },
		"firefox":  func(c *Config) *[]string { return &c.Browser.Firefox.Args },
		"webkit":   func(c *Config) *[]string { return &c.Browser.WebKit.Args },
	}
	var args []string
	for _, row := range refusedLaunchArgs {
		if row.unsafe {
			continue
		}
		refused := row.name
		args = append(args,
			"--"+refused, "-"+refused, "--"+refused+"=http://proxy:3128", "-"+refused+"=x", "/"+refused+"=x")
	}
	for engine, field := range engines {
		for _, arg := range args {
			t.Run(engine+"/"+arg, func(t *testing.T) {
				cfg := LoadWithDefaults()
				*field(cfg) = []string{"--disable-gpu", arg}
				errs := cfg.Validate()
				if len(errs) != 1 || !strings.Contains(errs[0].Error(), arg) || !strings.Contains(errs[0].Error(), "browser."+engine+".args") {
					t.Errorf("Validate() = %v, want one error naming %q in browser.%s.args", errs, arg, engine)
				} else if wantHint := refusedRowFor(arg).reason == reasonAroundProxy; strings.Contains(errs[0].Error(), "upstream proxy") != wantHint {
					t.Errorf("Validate() = %v, want the upstream proxy hint %v", errs, wantHint)
				}
				cfg.Tools.AllowPrivateNetwork = true
				if errs := cfg.Validate(); len(errs) != 0 {
					t.Errorf("Validate() with allowPrivateNetwork = %v, want none", errs)
				}
			})
		}
	}

	// The WebRTC and QUIC switches, named here as well as in the list, so
	// dropping one from refusedLaunchArgs fails the test.
	for _, arg := range []string{
		"--force-webrtc-ip-handling-policy=default",
		"--webrtc-ip-handling-policy=default_public_and_private_interfaces",
		"--enable-quic",
	} {
		for engine, field := range engines {
			t.Run("udp/"+engine+"/"+arg, func(t *testing.T) {
				cfg := LoadWithDefaults()
				*field(cfg) = []string{arg}
				errs := cfg.Validate()
				if len(errs) != 1 || !strings.Contains(errs[0].Error(), arg) || strings.Contains(errs[0].Error(), "upstream proxy") {
					t.Errorf("Validate() = %v, want one error naming %q and no upstream proxy hint", errs, arg)
				}
				cfg.Browser.AllowUnsafeArgs = true
				if errs := cfg.Validate(); len(errs) != 1 || !strings.Contains(errs[0].Error(), arg) {
					t.Errorf("Validate() with allowUnsafeArgs = %v, want one error naming %q", errs, arg)
				}
				cfg.Browser.AllowUnsafeArgs = false
				cfg.Tools.AllowPrivateNetwork = true
				if errs := cfg.Validate(); len(errs) != 0 {
					t.Errorf("Validate() with allowPrivateNetwork = %v, want none", errs)
				}
			})
		}
	}

	t.Run("other arguments pass", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Browser.Chromium.Args = []string{"--no-sandbox", "--disable-dev-shm-usage", "--proxy", "proxy-server", "--host-rules=MAP x 1.2.3.4", "--disable-quic", "--enforce-webrtc-ip-permission-check"}
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("Validate() = %v, want none", errs)
		}
	})

	t.Run("environment variable", func(t *testing.T) {
		const name = "PLAYWRIGHT_DISABLE_FORCED_CHROMIUM_PROXIED_LOOPBACK"
		for _, value := range []string{"1", ""} {
			cfg := LoadWithDefaults()
			lookup := func(key string) (string, bool) {
				if key == name {
					return value, true
				}
				return "", false
			}
			if err := cfg.CheckLaunchEnvironment(lookup); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("CheckLaunchEnvironment with %s=%q = %v, want an error naming it", name, value, err)
			}
			cfg.Tools.AllowPrivateNetwork = true
			if err := cfg.CheckLaunchEnvironment(lookup); err != nil {
				t.Errorf("CheckLaunchEnvironment with allowPrivateNetwork = %v, want nil", err)
			}
		}
		if err := LoadWithDefaults().CheckLaunchEnvironment(func(string) (string, bool) { return "", false }); err != nil {
			t.Errorf("CheckLaunchEnvironment with nothing set = %v, want nil", err)
		}

		t.Setenv(name, "1")
		t.Setenv("MCP_CONFIG_PATH", "/nonexistent/path/config.yaml")
		if _, err := Load(""); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Load() = %v, want startup to fail naming %s", err, name)
		}
		t.Setenv("MCP_ALLOW_PRIVATE_NETWORK", "true")
		if _, err := Load(""); err != nil {
			t.Errorf("Load() with MCP_ALLOW_PRIVATE_NETWORK=true = %v, want nil", err)
		}
	})

	t.Run("shipped config.yaml loads", func(t *testing.T) {
		if _, err := Load(filepath.Join("..", "..", "config.yaml")); err != nil {
			t.Errorf("Load(config.yaml) = %v", err)
		}
	})
}

// TestValidateUnsafeBrowserArgs checks that every launch argument that
// weakens isolation between sessions fails Validate, with one dash or two and
// with or without a value, in every engine's args, naming the engine, the
// argument, and browser.allowUnsafeArgs; that ordinary arguments load; and
// that with browser.allowUnsafeArgs the same configs load while the proxy
// arguments are still refused.
func TestValidateUnsafeBrowserArgs(t *testing.T) {
	engines := map[string]func(*Config) *[]string{
		"chromium": func(c *Config) *[]string { return &c.Browser.Chromium.Args },
		"firefox":  func(c *Config) *[]string { return &c.Browser.Firefox.Args },
		"webkit":   func(c *Config) *[]string { return &c.Browser.WebKit.Args },
	}
	unsafeArgs := []string{
		"--remote-debugging-port=0", "-remote-debugging-port=9222", "--remote-debugging-pipe", "-remote-debugging-address",
		"--remote-allow-origins=*", "-remote-allow-origins",
		"--start-debugger-server", "-start-debugger-server=6000",
		"--marionette", "-marionette-port=2828",
		"--disable-web-security", "-disable-web-security=1",
		"--disable-site-isolation-trials", "-disable-site-isolation-trials=1",
		"--single-process", "-single-process=1",
		"--allow-file-access-from-files", "-allow-file-access-from-files=1",
		"--disable-features=IsolateOrigins", "-disable-features=Translate,site-per-process",
		"--disable-features=SitePerProcess", "--disable-features=isolateorigins,Translate",
		"--user-data-dir=/tmp/shared", "-user-data-dir",
		"--load-extension=/srv/ext", "-load-extension",
		"--disable-extensions-except=/srv/ext", "-disable-extensions-except",
	}
	for engine, field := range engines {
		for _, arg := range unsafeArgs {
			t.Run(engine+"/"+arg, func(t *testing.T) {
				cfg := LoadWithDefaults()
				*field(cfg) = []string{"--disable-gpu", arg}
				errs := cfg.Validate()
				if len(errs) != 1 {
					t.Fatalf("Validate() = %v, want one error", errs)
				}
				for _, want := range []string{arg, "browser." + engine + ".args", "browser.allowUnsafeArgs"} {
					if !strings.Contains(errs[0].Error(), want) {
						t.Errorf("Validate() = %v, want it to name %q", errs[0], want)
					}
				}
				if got, want := cfg.UnsafeLaunchArgs(), []string{engine + ": " + arg}; !slices.Equal(got, want) {
					t.Errorf("UnsafeLaunchArgs() = %q, want %q", got, want)
				}
			})
			t.Run("allowed/"+engine+"/"+arg, func(t *testing.T) {
				cfg := LoadWithDefaults()
				cfg.Browser.AllowUnsafeArgs = true
				*field(cfg) = []string{"--disable-gpu", arg}
				if errs := cfg.Validate(); len(errs) != 0 {
					t.Errorf("Validate() with allowUnsafeArgs = %v, want none", errs)
				}
			})
		}
	}

	t.Run("ordinary arguments load", func(t *testing.T) {
		cfg := LoadWithDefaults()
		args := []string{"--disable-features=Translate", "--disable-gpu", "--disable-dev-shm-usage", "--disable-features", "--remote-debugging", "--user-data"}
		cfg.Browser.Chromium.Args = args
		cfg.Browser.Firefox.Args = args
		cfg.Browser.WebKit.Args = args
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("Validate() = %v, want none", errs)
		}
		if got := cfg.UnsafeLaunchArgs(); len(got) != 0 {
			t.Errorf("UnsafeLaunchArgs() = %q, want none", got)
		}
	})

	t.Run("allowed/proxy arguments still fail", func(t *testing.T) {
		for engine, field := range engines {
			cfg := LoadWithDefaults()
			cfg.Browser.AllowUnsafeArgs = true
			*field(cfg) = []string{"--remote-debugging-port=0", "--proxy-server=http://proxy:3128"}
			errs := cfg.Validate()
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "--proxy-server=http://proxy:3128") || !strings.Contains(errs[0].Error(), "tools.allowPrivateNetwork") {
				t.Errorf("%s: Validate() with allowUnsafeArgs = %v, want one error naming the proxy argument", engine, errs)
			}
		}
	})

	t.Run("allowed/from the file", func(t *testing.T) {
		yamlContent := `
browser:
  allowUnsafeArgs: true
  chromium:
    args: ["--remote-debugging-port=0", "--single-process"]
`
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(yamlContent), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() = %v, want nil", err)
		}
		want := []string{"chromium: --remote-debugging-port=0", "chromium: --single-process"}
		if got := cfg.UnsafeLaunchArgs(); !slices.Equal(got, want) {
			t.Errorf("UnsafeLaunchArgs() = %q, want %q", got, want)
		}

		if err := os.WriteFile(path, []byte(strings.Replace(yamlContent, "allowUnsafeArgs: true", "allowUnsafeArgs: false", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "--remote-debugging-port=0") || !strings.Contains(err.Error(), "--single-process") {
			t.Errorf("Load() without allowUnsafeArgs = %v, want an error naming both arguments", err)
		}
	})
}

// TestChromiumSandboxSetting checks the value of browser.chromiumSandbox in
// effect: on with no file, off when the file or MCP_CHROMIUM_SANDBOX says so,
// off for a file with --no-sandbox in chromium.args and no key, and on for
// the repository's config.yaml; an unparsable override fails the load.
func TestChromiumSandboxSetting(t *testing.T) {
	writeConfig := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, tt := range []struct {
		name string
		file string // "" for no file
		env  string // MCP_CHROMIUM_SANDBOX, "" for unset
		want bool
	}{
		{name: "no file", want: true},
		{name: "file without the key or --no-sandbox", file: "browser:\n  chromium:\n    args: [\"--disable-dev-shm-usage\"]\n", want: true},
		{name: "file sets false", file: "browser:\n  chromiumSandbox: false\n", want: false},
		{name: "override sets false", env: "false", want: false},
		{name: "override sets off over a file's true", file: "browser:\n  chromiumSandbox: true\n", env: "off", want: false},
		{name: "override sets true over a file's false", file: "browser:\n  chromiumSandbox: false\n", env: "1", want: true},
		{name: "file with --no-sandbox and no key", file: "browser:\n  chromium:\n    args: [\"--no-sandbox\", \"--disable-dev-shm-usage\"]\n", want: false},
		{name: "file with -no-sandbox=1 and no key", file: "browser:\n  chromium:\n    args: [\"-no-sandbox=1\"]\n", want: false},
		{name: "--no-sandbox in firefox args leaves it on", file: "browser:\n  firefox:\n    args: [\"--no-sandbox\"]\n", want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := "/nonexistent/path/config.yaml"
			if tt.file != "" {
				path = writeConfig(t, tt.file)
			}
			if tt.env != "" {
				t.Setenv("MCP_CHROMIUM_SANDBOX", tt.env)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() = %v", err)
			}
			if got := cfg.Browser.ChromiumSandboxEnabled(); got != tt.want {
				t.Errorf("ChromiumSandboxEnabled() = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("unparsable override", func(t *testing.T) {
		t.Setenv("MCP_CHROMIUM_SANDBOX", "maybe")
		if _, err := Load("/nonexistent/path/config.yaml"); err == nil || !strings.Contains(err.Error(), "MCP_CHROMIUM_SANDBOX") {
			t.Errorf("Load() = %v, want an error naming MCP_CHROMIUM_SANDBOX", err)
		}
	})

	t.Run("repository config.yaml", func(t *testing.T) {
		cfg, err := Load(filepath.Join("..", "..", "config.yaml"))
		if err != nil {
			t.Fatalf("Load(config.yaml) = %v", err)
		}
		if !cfg.Browser.ChromiumSandboxEnabled() {
			t.Error("ChromiumSandboxEnabled() = false for config.yaml, want true")
		}
		if cfg.Browser.ChromiumSandbox != nil && !*cfg.Browser.ChromiumSandbox {
			t.Errorf("ChromiumSandbox = false, want config.yaml to leave it unset or true")
		}
		if slices.ContainsFunc(cfg.Browser.Chromium.Args, isNoSandboxArg) {
			t.Errorf("chromium.args = %q, want no --no-sandbox", cfg.Browser.Chromium.Args)
		}
	})
}

// TestValidateChromiumSandbox checks that chromium.args contradicting the
// sandbox setting fail Validate naming the argument and the setting, and that
// browser.allowUnsafeArgs lifts neither rule.
func TestValidateChromiumSandbox(t *testing.T) {
	on, off := true, false
	for _, tt := range []struct {
		name    string
		sandbox *bool
		args    []string
		allow   bool
		wantArg string // the argument the one error names, or "" for none
	}{
		{name: "true with --no-sandbox", sandbox: &on, args: []string{"--no-sandbox"}, wantArg: "--no-sandbox"},
		{name: "true with -no-sandbox=1", sandbox: &on, args: []string{"--disable-gpu", "-no-sandbox=1"}, wantArg: "-no-sandbox=1"},
		{name: "true with --no-sandbox and allowUnsafeArgs", sandbox: &on, args: []string{"--no-sandbox"}, allow: true, wantArg: "--no-sandbox"},
		{name: "unset on with --disable-setuid-sandbox", args: []string{"--disable-setuid-sandbox"}, wantArg: "--disable-setuid-sandbox"},
		{name: "true with --disable-gpu-sandbox", sandbox: &on, args: []string{"--disable-gpu-sandbox"}, wantArg: "--disable-gpu-sandbox"},
		{name: "on with --disable-setuid-sandbox and allowUnsafeArgs", sandbox: &on, args: []string{"--disable-setuid-sandbox"}, allow: true, wantArg: "--disable-setuid-sandbox"},
		{name: "false with --disable-setuid-sandbox", sandbox: &off, args: []string{"--disable-setuid-sandbox"}},
		{name: "unset with --no-sandbox and --disable-setuid-sandbox", args: []string{"--no-sandbox", "--disable-setuid-sandbox"}},
		{name: "false with --no-sandbox", sandbox: &off, args: []string{"--no-sandbox"}},
		{name: "true with other arguments", sandbox: &on, args: []string{"--disable-dev-shm-usage", "--disable-gpu"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Browser.ChromiumSandbox = tt.sandbox
			cfg.Browser.Chromium.Args = tt.args
			cfg.Browser.AllowUnsafeArgs = tt.allow
			errs := cfg.Validate()
			if tt.wantArg == "" {
				if len(errs) != 0 {
					t.Errorf("Validate() = %v, want none", errs)
				}
				return
			}
			if len(errs) != 1 {
				t.Fatalf("Validate() = %v, want one error", errs)
			}
			for _, want := range []string{strconv.Quote(tt.wantArg), "browser.chromiumSandbox"} {
				if !strings.Contains(errs[0].Error(), want) {
					t.Errorf("Validate() = %v, want it to name %s", errs[0], want)
				}
			}
		})
	}
}

// TestHideAutomationFlagSetting checks the value of browser.hideAutomationFlag
// in effect: the setting when the file or MCP_HIDE_AUTOMATION_FLAG sets it;
// unset, on with a --disable-blink-features argument naming
// AutomationControlled in chromium.args (two dashes, the name in any case, the
// feature in exactly that case, among other features) and off without one, as
// Chromium honors only those forms; off for the repository's config.yaml.
func TestHideAutomationFlagSetting(t *testing.T) {
	on, off := true, false
	for _, tt := range []struct {
		name    string
		setting *bool
		args    []string
		want    bool
	}{
		{name: "unset, no args", want: false},
		{name: "unset, other args", args: []string{"--disable-gpu", "--disable-blink-features=Foo"}, want: false},
		{name: "unset, the argument", args: []string{"--disable-blink-features=AutomationControlled"}, want: true},
		{name: "unset, one dash hides nothing", args: []string{"-disable-blink-features=AutomationControlled"}, want: false},
		{name: "unset, slash hides nothing", args: []string{"/disable-blink-features=AutomationControlled"}, want: false},
		{name: "unset, value in another case hides nothing", args: []string{"--disable-blink-features=automationcontrolled"}, want: false},
		{name: "unset, among other features", args: []string{"--disable-gpu", "--disable-blink-features=Foo, AutomationControlled ,Bar"}, want: true},
		{name: "unset, name in another case", args: []string{"--Disable-Blink-Features=AutomationControlled"}, want: true},
		{name: "unset, feature only as a prefix", args: []string{"--disable-blink-features=AutomationControlledX"}, want: false},
		{name: "unset, another switch naming the feature", args: []string{"--disable-features=AutomationControlled"}, want: false},
		{name: "true, no args", setting: &on, want: true},
		{name: "false, no args", setting: &off, want: false},
		{name: "false wins over the argument", setting: &off, args: []string{"--disable-blink-features=AutomationControlled"}, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bc := BrowserConfig{HideAutomationFlag: tt.setting, Chromium: BrowserLaunchConfig{Args: tt.args}}
			if got := bc.HideAutomationFlagEnabled(); got != tt.want {
				t.Errorf("HideAutomationFlagEnabled() = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("argument in firefox args leaves it off", func(t *testing.T) {
		bc := BrowserConfig{Firefox: BrowserLaunchConfig{Args: []string{"--disable-blink-features=AutomationControlled"}}}
		if bc.HideAutomationFlagEnabled() {
			t.Error("HideAutomationFlagEnabled() = true, want false")
		}
	})

	t.Run("override sets true over a file's false", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("browser:\n  hideAutomationFlag: false\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() = %v", err)
		}
		if cfg.Browser.HideAutomationFlagEnabled() {
			t.Fatal("HideAutomationFlagEnabled() = true for the file alone, want false")
		}
		t.Setenv("MCP_HIDE_AUTOMATION_FLAG", "true")
		if cfg, err = Load(path); err != nil {
			t.Fatalf("Load() = %v", err)
		}
		if !cfg.Browser.HideAutomationFlagEnabled() {
			t.Error("HideAutomationFlagEnabled() = false with MCP_HIDE_AUTOMATION_FLAG=true, want true")
		}
	})

	t.Run("repository config.yaml", func(t *testing.T) {
		cfg, err := Load(filepath.Join("..", "..", "config.yaml"))
		if err != nil {
			t.Fatalf("Load(config.yaml) = %v", err)
		}
		if cfg.Browser.HideAutomationFlagEnabled() {
			t.Error("HideAutomationFlagEnabled() = true for config.yaml, want false")
		}
	})
}

func TestInvalidEnvVarHideAutomationFlagReturnsError(t *testing.T) {
	t.Setenv("MCP_HIDE_AUTOMATION_FLAG", "maybe")

	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil || !strings.Contains(err.Error(), "MCP_HIDE_AUTOMATION_FLAG") {
		t.Errorf("Load() error = %v, want one naming MCP_HIDE_AUTOMATION_FLAG", err)
	}
}

// TestValidateHideAutomationFlag checks that browser.hideAutomationFlag false
// with a chromium.args entry hiding the automation flag fails Validate naming
// the argument and the setting, with or without browser.allowUnsafeArgs, and
// that the argument is accepted with the setting unset or true.
func TestValidateHideAutomationFlag(t *testing.T) {
	on, off := true, false
	for _, tt := range []struct {
		name    string
		setting *bool
		args    []string
		allow   bool
		wantArg string // the argument the one error names, or "" for none
	}{
		{name: "false with the argument", setting: &off, args: []string{"--disable-blink-features=AutomationControlled"}, wantArg: "--disable-blink-features=AutomationControlled"},
		{name: "false with the argument among features", setting: &off, args: []string{"--disable-gpu", "--Disable-Blink-Features=Foo,AutomationControlled"}, wantArg: "--Disable-Blink-Features=Foo,AutomationControlled"},
		{name: "false with forms that hide nothing", setting: &off, args: []string{"--disable-blink-features=automationcontrolled", "-disable-blink-features=AutomationControlled"}},
		{name: "false with the argument and allowUnsafeArgs", setting: &off, args: []string{"--disable-blink-features=AutomationControlled"}, allow: true, wantArg: "--disable-blink-features=AutomationControlled"},
		{name: "false with other blink features", setting: &off, args: []string{"--disable-blink-features=Foo"}},
		{name: "false, no args", setting: &off},
		{name: "unset with the argument", args: []string{"--disable-blink-features=AutomationControlled"}},
		{name: "true with the argument", setting: &on, args: []string{"--disable-blink-features=AutomationControlled"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Browser.HideAutomationFlag = tt.setting
			cfg.Browser.Chromium.Args = tt.args
			cfg.Browser.AllowUnsafeArgs = tt.allow
			errs := cfg.Validate()
			if tt.wantArg == "" {
				if len(errs) != 0 {
					t.Errorf("Validate() = %v, want none", errs)
				}
				return
			}
			if len(errs) != 1 {
				t.Fatalf("Validate() = %v, want one error", errs)
			}
			for _, want := range []string{strconv.Quote(tt.wantArg), "browser.hideAutomationFlag"} {
				if !strings.Contains(errs[0].Error(), want) {
					t.Errorf("Validate() = %v, want it to name %s", errs[0], want)
				}
			}
		})
	}
}

// TestValidateEnabledTypes checks browser.enabledTypes and browser.defaultType:
// an empty list, an unknown type, and a defaultType that is not enabled each
// fail Validate naming the keys, and ToBrowserTypes carries the list, without
// repeats, and the default.
func TestValidateEnabledTypes(t *testing.T) {
	for _, tt := range []struct {
		name        string
		enabled     []string
		defaultType string
		want        []string // substrings of the one error, or nil for none
	}{
		{name: "default", enabled: []string{"chromium"}, defaultType: "chromium"},
		{name: "all three", enabled: []string{"chromium", "firefox", "webkit"}, defaultType: "webkit"},
		{name: "firefox only", enabled: []string{"firefox"}, defaultType: "firefox"},
		{name: "empty list", enabled: []string{}, defaultType: "chromium", want: []string{"browser.enabledTypes", "MCP_ENABLED_BROWSER_TYPES"}},
		{name: "nil list", enabled: nil, defaultType: "chromium", want: []string{"browser.enabledTypes"}},
		{name: "unknown type", enabled: []string{"chromium", "chrome"}, defaultType: "chromium", want: []string{"browser.enabledTypes", `"chrome"`}},
		{name: "default not enabled", enabled: []string{"chromium"}, defaultType: "firefox", want: []string{"browser.defaultType", "browser.enabledTypes", `"firefox"`}},
		{name: "default unknown", enabled: []string{"chromium"}, defaultType: "safari", want: []string{"browser.defaultType", `"safari"`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Browser.EnabledTypes = tt.enabled
			cfg.Browser.DefaultType = tt.defaultType
			errs := cfg.Validate()
			if tt.want == nil {
				if len(errs) != 0 {
					t.Errorf("Validate() = %v, want none", errs)
				}
				return
			}
			if len(errs) != 1 {
				t.Fatalf("Validate() = %v, want one error", errs)
			}
			for _, want := range tt.want {
				if !strings.Contains(errs[0].Error(), want) {
					t.Errorf("Validate() = %v, want it to name %s", errs[0], want)
				}
			}
		})
	}

	t.Run("ToBrowserTypes", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Browser.EnabledTypes = []string{"webkit", "chromium", "webkit"}
		cfg.Browser.DefaultType = "chromium"
		got := cfg.Browser.ToBrowserTypes()
		want := []browser.BrowserType{browser.BrowserWebKit, browser.BrowserChromium}
		if !slices.Equal(got.Enabled, want) || got.Default != browser.BrowserChromium {
			t.Errorf("ToBrowserTypes() = %+v, want Enabled %v and Default chromium", got, want)
		}
		if !cfg.Browser.TypeEnabled("webkit") || cfg.Browser.TypeEnabled("firefox") {
			t.Errorf("TypeEnabled(webkit), TypeEnabled(firefox) = %v, %v; want true, false", cfg.Browser.TypeEnabled("webkit"), cfg.Browser.TypeEnabled("firefox"))
		}
	})

	t.Run("upgrade with defaultType firefox fails to load", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("browser:\n  defaultType: \"firefox\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "browser.enabledTypes") {
			t.Errorf("Load() = %v, want an error naming browser.enabledTypes", err)
		}
		t.Setenv("MCP_ENABLED_BROWSER_TYPES", "chromium,firefox")
		if _, err := Load(path); err != nil {
			t.Errorf("Load() with MCP_ENABLED_BROWSER_TYPES=chromium,firefox = %v, want nil", err)
		}
	})
}

// TestValidateMaxProcesses checks browser.maxProcesses: a config file without
// the key loads with 10, the file and MCP_MAX_BROWSER_PROCESSES set it, and
// Validate refuses a value below 1, as Load does an unparsable variable.
func TestValidateMaxProcesses(t *testing.T) {
	write := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("file without the key", func(t *testing.T) {
		cfg, err := Load(write(t, "browser:\n  headless: true\n"))
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Browser.MaxProcesses != 10 {
			t.Errorf("Browser.MaxProcesses = %d, want 10", cfg.Browser.MaxProcesses)
		}
	})

	t.Run("file sets it", func(t *testing.T) {
		cfg, err := Load(write(t, "browser:\n  maxProcesses: 3\n"))
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Browser.MaxProcesses != 3 {
			t.Errorf("Browser.MaxProcesses = %d, want 3", cfg.Browser.MaxProcesses)
		}
	})

	t.Run("variable overrides the file", func(t *testing.T) {
		t.Setenv("MCP_MAX_BROWSER_PROCESSES", "4")
		cfg, err := Load(write(t, "browser:\n  maxProcesses: 3\n"))
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if cfg.Browser.MaxProcesses != 4 {
			t.Errorf("Browser.MaxProcesses = %d, want 4", cfg.Browser.MaxProcesses)
		}
	})

	for _, value := range []int{0, -1} {
		t.Run(fmt.Sprintf("%d fails Validate", value), func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Browser.MaxProcesses = value
			errs := cfg.Validate()
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "browser.maxProcesses") {
				t.Errorf("Validate() = %v, want one error naming browser.maxProcesses", errs)
			}
		})
	}

	t.Run("1 passes Validate", func(t *testing.T) {
		cfg := LoadWithDefaults()
		cfg.Browser.MaxProcesses = 1
		if errs := cfg.Validate(); len(errs) != 0 {
			t.Errorf("Validate() = %v, want no errors", errs)
		}
	})

	t.Run("unparsable variable", func(t *testing.T) {
		t.Setenv("MCP_MAX_BROWSER_PROCESSES", "many")
		if _, err := Load("/nonexistent/path/config.yaml"); err == nil || !strings.Contains(err.Error(), "MCP_MAX_BROWSER_PROCESSES") {
			t.Errorf("Load() error = %v, want one naming MCP_MAX_BROWSER_PROCESSES", err)
		}
	})
}

// TestValidateHeadedDisplay checks that headless off is refused, naming
// browser.headless, only on Linux with DISPLAY empty and no Xvfb on the
// PATH, and that the lookup is not consulted where no virtual display is
// started.
func TestValidateHeadedDisplay(t *testing.T) {
	found := func(string) (string, error) { return "/usr/bin/Xvfb", nil }
	missing := func(name string) (string, error) {
		return "", fmt.Errorf("exec: %q: executable file not found in $PATH", name)
	}
	unused := func(string) (string, error) {
		t.Error("lookPath consulted where no virtual display is started")
		return "", nil
	}
	tests := []struct {
		name     string
		headless bool
		goos     string
		display  string
		lookPath func(string) (string, error)
		wantErr  bool
	}{
		{"headed, linux, no DISPLAY, no Xvfb", false, "linux", "", missing, true},
		{"headed, linux, no DISPLAY, Xvfb", false, "linux", "", found, false},
		{"headed, linux, DISPLAY set", false, "linux", ":0", unused, false},
		{"headed, windows", false, "windows", "", unused, false},
		{"headed, darwin", false, "darwin", "", unused, false},
		{"headless, linux, no DISPLAY, no Xvfb", true, "linux", "", unused, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := LoadWithDefaults()
			cfg.Browser.Headless = tt.headless
			var looked []string
			lookPath := func(name string) (string, error) {
				looked = append(looked, name)
				return tt.lookPath(name)
			}
			err := cfg.ValidateHeadedDisplay(tt.goos, tt.display, lookPath)
			if !tt.wantErr {
				if err != nil {
					t.Errorf("ValidateHeadedDisplay = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "browser.headless") || !strings.Contains(err.Error(), "Xvfb") || !strings.Contains(err.Error(), "DISPLAY") {
				t.Errorf("ValidateHeadedDisplay = %v, want an error naming browser.headless, Xvfb, and DISPLAY", err)
			}
			if !slices.Equal(looked, []string{browser.XvfbCommand}) {
				t.Errorf("looked up %q, want [%s]", looked, browser.XvfbCommand)
			}
		})
	}
}
