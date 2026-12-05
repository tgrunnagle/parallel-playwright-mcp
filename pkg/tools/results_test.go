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
// [-32003] naming the engine when it is not responding, [-32603] when it was
// lost, and nothing for any other error.
func TestEngineErrorResult(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		ok     bool
		prefix string
		cause  string
	}{
		{"unresponsive", fmt.Errorf("failed to create browser context: %w", &browser.EngineUnresponsiveError{BrowserType: browser.BrowserFirefox}), true, "[-32003]", "the firefox engine is not responding"},
		{"lost", fmt.Errorf("failed to create browser context: %w", browser.ErrEngineLost), true, "[-32603]", "the browser engine was lost"},
		{"other error", errors.New("pool not running"), false, "", ""},
		{"deadline", context.DeadlineExceeded, false, "", ""},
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
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, tt.prefix) || !strings.Contains(text, tt.cause) {
				t.Errorf("result %q (IsError %v), want a %s error with cause %q", text, result.IsError, tt.prefix, tt.cause)
			}
			if strings.Contains(strings.ToLower(text), "increase the timeout") {
				t.Errorf("result %q advises a longer timeout, which cannot help", text)
			}
			if want := "retry later; /health answers 503 until the engine answers again."; tt.prefix == "[-32003]" && !strings.HasSuffix(text, want) {
				t.Errorf("result %q does not end with %q", text, want)
			}
		})
	}
}
