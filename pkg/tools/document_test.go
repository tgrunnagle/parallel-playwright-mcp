package tools

import (
	"context"
	"testing"
	"time"
)

// TestWithReadReserve checks that the navigation context ends the smaller of
// five seconds and a quarter of the timeout before the call's deadline.
func TestWithReadReserve(t *testing.T) {
	for _, tc := range []struct {
		timeout, wantReserve time.Duration
	}{
		{4 * time.Second, time.Second},
		{1500 * time.Millisecond, 375 * time.Millisecond},
		{20 * time.Second, 5 * time.Second},
		{30 * time.Second, 5 * time.Second},
	} {
		t.Run(tc.timeout.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			navCtx, navCancel := withReadReserve(ctx)
			defer navCancel()

			deadline, _ := ctx.Deadline()
			navDeadline, ok := navCtx.Deadline()
			if !ok {
				t.Fatal("navigation context has no deadline")
			}
			// Allow for the time between creating the two contexts.
			if got := deadline.Sub(navDeadline); got > tc.wantReserve || got < tc.wantReserve-50*time.Millisecond {
				t.Errorf("reserve = %v, want %v", got, tc.wantReserve)
			}
		})
	}

	t.Run("no deadline keeps no reserve", func(t *testing.T) {
		navCtx, cancel := withReadReserve(context.Background())
		defer cancel()
		if _, ok := navCtx.Deadline(); ok {
			t.Error("navigation context has a deadline its parent lacks")
		}
	})
}
