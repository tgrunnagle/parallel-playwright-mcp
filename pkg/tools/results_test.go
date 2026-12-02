package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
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
