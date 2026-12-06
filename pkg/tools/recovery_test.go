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

// TestExtractElementInfoRejectsPageValues checks that a page that makes the
// element script return a tag that is not a string, such as a page that
// replaced String.prototype.toLowerCase, gets an error instead of a panic.
func TestExtractElementInfoRejectsPageValues(t *testing.T) {
	for _, tag := range []any{42, nil, map[string]any{}} {
		info, err := extractElementInfo(&mockElementHandle{info: map[string]any{"tag": tag}})
		if err == nil || info != nil {
			t.Errorf("tag %v: extractElementInfo = %v, %v; want an error", tag, info, err)
		}
	}
	info, err := extractElementInfo(&mockElementHandle{info: map[string]any{"tag": "h1", "text": "hi"}})
	if err != nil || info.Tag != "h1" || info.Text != "hi" {
		t.Errorf("extractElementInfo = %+v, %v; want tag h1", info, err)
	}
}
