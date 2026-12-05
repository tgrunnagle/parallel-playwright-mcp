package tools

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
)

// TestPrincipalLimiter checks the two tiers of principalLimiter: a principal
// takes its share and then a server-wide place, gives the share back when the
// server-wide place is not free, holds nothing while it waits, and leaves no
// entry once its count is back to zero.
func TestPrincipalLimiter(t *testing.T) {
	alice := auth.Principal{Issuer: "https://idp.example", Subject: "alice"}
	bob := auth.Principal{Issuer: "https://idp.example", Subject: "bob"}

	t.Run("nil is no limit", func(t *testing.T) {
		if l := newPrincipalLimiter(0, 0); l != nil {
			t.Fatalf("newPrincipalLimiter(0, 0) = %+v, want nil", l)
		}
		var l *principalLimiter
		release, tier := l.tryAcquire(alice)
		if tier != tierNone {
			t.Fatalf("tryAcquire on nil refused with tier %v", tier)
		}
		release()
		release, _, err := l.acquire(context.Background(), alice)
		if err != nil {
			t.Fatalf("acquire on nil: %v", err)
		}
		release()
	})

	t.Run("share then total", func(t *testing.T) {
		l := newPrincipalLimiter(3, 2)
		a1, _ := l.tryAcquire(alice)
		a2, _ := l.tryAcquire(alice)
		if _, tier := l.tryAcquire(alice); tier != tierShare {
			t.Fatalf("alice's third: tier %v, want tierShare", tier)
		}
		b1, tier := l.tryAcquire(bob)
		if tier != tierNone {
			t.Fatalf("bob's first: tier %v, want admitted", tier)
		}
		if _, tier := l.tryAcquire(bob); tier != tierTotal {
			t.Fatalf("bob's second: tier %v, want tierTotal", tier)
		}
		// Refused by the total, bob gave his share back.
		if _, n, _ := l.counts(bob); n != 1 {
			t.Errorf("bob's count after a total refusal = %d, want 1", n)
		}
		a1()
		a1() // a second release does nothing
		if total, n, _ := l.counts(alice); total != 2 || n != 1 {
			t.Errorf("after one release: total %d, alice %d; want 2 and 1", total, n)
		}
		a2()
		b1()
		if total, _, entries := l.counts(alice); total != 0 || entries != 0 {
			t.Errorf("after every release: total %d, entries %d; want 0 and 0", total, entries)
		}
	})

	t.Run("waiter holds no server-wide slot", func(t *testing.T) {
		l := newPrincipalLimiter(5, 2)
		a1, _ := l.tryAcquire(alice)
		a2, _ := l.tryAcquire(alice)
		got := make(chan func(), 1)
		go func() {
			release, _, err := l.acquire(context.Background(), alice)
			if err != nil {
				t.Errorf("alice's third acquire: %v", err)
				got <- func() {}
				return
			}
			got <- release
		}()
		// The waiter is parked on alice's share.
		time.Sleep(100 * time.Millisecond)
		select {
		case <-got:
			t.Fatal("alice's third acquire returned while she held her share")
		default:
		}
		if total, n, _ := l.counts(alice); total != 2 || n != 2 {
			t.Fatalf("while alice's third waits: total %d, alice %d; want 2 and 2", total, n)
		}
		a1()
		var a3 func()
		select {
		case a3 = <-got:
		case <-time.After(5 * time.Second):
			t.Fatal("alice's third acquire did not proceed after a release")
		}
		a2()
		a3()
	})

	t.Run("waiter on the total gives its share back", func(t *testing.T) {
		l := newPrincipalLimiter(1, 2)
		b1, _ := l.tryAcquire(bob)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, tier, err := l.acquire(ctx, alice)
		if !errors.Is(err, context.DeadlineExceeded) || tier != tierTotal {
			t.Fatalf("acquire at the total = (%v, %v), want DeadlineExceeded on tierTotal", tier, err)
		}
		if _, n, entries := l.counts(alice); n != 0 || entries != 1 {
			t.Errorf("after alice's wait: alice %d, entries %d; want 0 and 1 (bob's)", n, entries)
		}
		b1()
	})

	t.Run("cancelled while waiting", func(t *testing.T) {
		l := newPrincipalLimiter(1, 0)
		held, _ := l.tryAcquire(alice)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, _, err := l.acquire(ctx, bob)
			done <- err
		}()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled acquire = %v, want context.Canceled", err)
		}
		held()
		if total, _, _ := l.counts(alice); total != 0 {
			t.Errorf("total after release = %d, want 0", total)
		}
	})

	t.Run("entries are removed at zero", func(t *testing.T) {
		l := newPrincipalLimiter(100, 20)
		for i := range 1000 {
			p := auth.Principal{Issuer: "https://idp.example", Subject: fmt.Sprintf("user-%d", i)}
			release, tier := l.tryAcquire(p)
			if tier != tierNone {
				t.Fatalf("principal %d refused with tier %v", i, tier)
			}
			release()
		}
		if total, _, entries := l.counts(alice); total != 0 || entries != 0 {
			t.Errorf("after 1000 principals finished: total %d, entries %d; want 0 and 0", total, entries)
		}
	})
}
