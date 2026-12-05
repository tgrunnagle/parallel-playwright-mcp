package tools

import (
	"context"
	stderrors "errors"
	"testing"
)

// TestCallWithContextRecovers checks that a call passed to callWithContext
// that panics yields errCallPanicked instead of ending the process.
func TestCallWithContextRecovers(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func() (any, error)
	}{
		{"panic with a string", func() (any, error) { panic("page value") }},
		{"failed type assertion", func() (any, error) {
			var v any = 42
			return v.(string), nil
		}},
		{"nil map write", func() (any, error) {
			var m map[string]int
			m["x"] = 1
			return nil, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := callWithContext(context.Background(), tc.call)
			if !stderrors.Is(err, errCallPanicked) || v != nil {
				t.Errorf("callWithContext = %v, %v, want nil, errCallPanicked", v, err)
			}
		})
	}

	t.Run("a call that returns is unchanged", func(t *testing.T) {
		v, err := callWithContext(context.Background(), func() (any, error) { return "ok", nil })
		if v != "ok" || err != nil {
			t.Errorf("callWithContext = %v, %v, want ok, nil", v, err)
		}
	})
}
