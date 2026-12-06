package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// TestSessionCreateTimeoutResult checks which session creation errors map to
// the [-32003] timeout result: a context that ended, by deadline or by
// cancellation, and nothing else.
func TestSessionCreateTimeoutResult(t *testing.T) {
	tests := []struct {
		name string
		err  error
		ok   bool
	}{
		{"deadline exceeded", fmt.Errorf("failed to create browser context: %w", context.DeadlineExceeded), true},
		{"canceled", fmt.Errorf("failed to create browser context: %w", context.Canceled), true},
		{"other error", errors.New("pool not running"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, ok := sessionCreateTimeoutResult(tt.err)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if !ok {
				if result != nil {
					t.Errorf("result = %v, want nil", result)
				}
				return
			}
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, createSessionOperation) {
				t.Errorf("result %q (IsError %v), want a [-32003] error naming %q", text, result.IsError, createSessionOperation)
			}
		})
	}
}

// TestEngineErrorResult checks the results for a creation its engine refused:
// [-32003] naming the engine when it is not responding, ending with the
// advice for a shared engine or for an owner's; [-32603] when it was lost;
// [-32603] with the browser.maxProcesses text at the process limit; and
// nothing for any other error.
func TestEngineErrorResult(t *testing.T) {
	tests := []struct {
		name string
		err  error
		ok   bool
		want string
	}{
		{"unresponsive", fmt.Errorf("failed to create browser context: %w", &browser.EngineUnresponsiveError{BrowserType: browser.BrowserFirefox}), true,
			"[-32003] Failed to create session: the firefox engine is not responding. A longer timeout will not help: retry later; /health answers 503 until the engine answers again."},
		{"owner's engine unresponsive", fmt.Errorf("failed to create browser context: %w", &browser.EngineUnresponsiveError{BrowserType: browser.BrowserChromium, Owned: true}), true,
			"[-32003] Failed to create session: the chromium engine is not responding. A longer timeout will not help: retry later, or close your sessions on it: the server replaces your browser once it has none."},
		{"owner's browser pending", fmt.Errorf("failed to create browser context: %w", &browser.EngineUnresponsiveError{BrowserType: browser.BrowserChromium, Owned: true, Pending: true}), true,
			"[-32003] Failed to create session: the chromium engine is not responding. A longer timeout will not help: retry later."},
		{"lost", fmt.Errorf("failed to create browser context: %w", browser.ErrEngineLost), true,
			"[-32603] Failed to create session: the browser engine was lost. Retry: the next session starts a new browser engine."},
		{"process limit", fmt.Errorf("failed to create browser context: %w", &browser.ProcessLimitError{Max: 10}), true,
			"[-32603] Browser limit reached: the server-wide limit of browser.maxProcesses (10) browser processes is in use. Close a session or retry shortly."},
		{"other error", errors.New("pool not running"), false, ""},
		{"deadline", context.DeadlineExceeded, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, ok := engineErrorResult(tt.err)
			if ok != tt.ok {
				t.Fatalf("ok = %v, want %v", ok, tt.ok)
			}
			if !ok {
				return
			}
			if text := extractTextContent(result.Content); !result.IsError || text != tt.want {
				t.Errorf("result %q (IsError %v), want the error %q", text, result.IsError, tt.want)
			}
		})
	}
}
