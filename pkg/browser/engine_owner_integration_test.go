//go:build integration

package browser

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// TestEnginePerOwnerIntegration checks, with real browsers, that each owner's
// engine is its own browser process: text one owner copies does not reach
// another owner's paste, and closing one owner's browser leaves the other's
// pages working.
func TestEnginePerOwnerIntegration(t *testing.T) {
	ctx := context.Background()
	newPool := func(t *testing.T) BrowserPool {
		t.Helper()
		pool := NewBrowserPoolWithOptions(PoolOptions{DefaultHeadless: true})
		if err := pool.Start(ctx); err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("Start failed: %v", err)
		}
		t.Cleanup(func() { _ = pool.Stop(ctx) })
		return pool
	}
	newPage := func(t *testing.T, pool BrowserPool, browserType BrowserType, owner EngineOwner) playwright.Page {
		t.Helper()
		c, err := pool.NewContext(ctx, browserType, ContextOptions{Owner: owner})
		if err != nil {
			t.Fatalf("NewContext(%s, %v) failed: %v", browserType, owner, err)
		}
		t.Cleanup(func() { _ = pool.CloseContext(ctx, c) })
		page, err := c.NewPage()
		if err != nil {
			t.Fatalf("NewPage failed: %v", err)
		}
		return page
	}

	t.Run("clipboard", func(t *testing.T) {
		// Headless on Linux each browser process has its own clipboard; on
		// Windows WebKit writes the host's, and a display's clipboard is
		// shared by every process on it.
		if runtime.GOOS != "linux" {
			t.Skip("the clipboard is per browser process only on Linux")
		}
		// copyText types text into a fresh input on page and copies it with
		// Control+C.
		copyText := func(t *testing.T, page playwright.Page, text string) {
			t.Helper()
			if err := page.SetContent(`<input id="field">`); err != nil {
				t.Fatalf("SetContent failed: %v", err)
			}
			if err := page.Locator("#field").Fill(text); err != nil {
				t.Fatalf("Fill failed: %v", err)
			}
			if err := page.Locator("#field").Press("Control+A"); err != nil {
				t.Fatalf("Control+A failed: %v", err)
			}
			if err := page.Locator("#field").Press("Control+C"); err != nil {
				t.Fatalf("Control+C failed: %v", err)
			}
		}
		// paste presses Control+V in a fresh, empty input on page and
		// returns what it holds.
		paste := func(t *testing.T, page playwright.Page) string {
			t.Helper()
			if err := page.SetContent(`<input id="field">`); err != nil {
				t.Fatalf("SetContent failed: %v", err)
			}
			if err := page.Locator("#field").Press("Control+V"); err != nil {
				t.Fatalf("Control+V failed: %v", err)
			}
			value, err := page.Locator("#field").InputValue()
			if err != nil {
				t.Fatalf("InputValue failed: %v", err)
			}
			return value
		}

		for _, browserType := range []BrowserType{BrowserChromium, BrowserFirefox, BrowserWebKit} {
			t.Run(string(browserType), func(t *testing.T) {
				pool := newPool(t)
				aliceFirst := newPage(t, pool, browserType, alice)
				aliceSecond := newPage(t, pool, browserType, alice)
				bobPage := newPage(t, pool, browserType, bob)

				copyText(t, aliceFirst, "alice-"+string(browserType))
				if got := paste(t, aliceSecond); got != "alice-"+string(browserType) {
					t.Fatalf("alice's second context pasted %q, want her copied text: the premise of this test does not hold", got)
				}
				if got := paste(t, bobPage); got != "" {
					t.Errorf("bob's context pasted %q, want nothing: alice's copy reached another owner", got)
				}
				copyText(t, bobPage, "bob-"+string(browserType))
				if got := paste(t, aliceSecond); got != "alice-"+string(browserType) {
					t.Errorf("alice's context pasted %q after bob copied, want her own text", got)
				}
			})
		}
	})

	t.Run("lost engine", func(t *testing.T) {
		pool := newPool(t)
		p := pool.(*browserPool)
		newPage(t, pool, BrowserChromium, alice)
		bobPage := newPage(t, pool, BrowserChromium, bob)

		p.mu.RLock()
		aliceBrowser := p.browsers[engineKey{browserType: BrowserChromium, owner: alice}]
		p.mu.RUnlock()
		if err := aliceBrowser.Close(); err != nil {
			t.Fatalf("closing alice's browser: %v", err)
		}
		for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
			p.mu.RLock()
			_, held := p.browsers[engineKey{browserType: BrowserChromium, owner: alice}]
			p.mu.RUnlock()
			if !held {
				break
			}
			if time.Since(start) > 10*time.Second {
				t.Fatal("the pool did not drop alice's closed engine")
			}
		}

		got, err := bobPage.Evaluate("() => 6 * 7")
		if err != nil {
			t.Fatalf("Evaluate on bob's page after alice's engine was lost: %v", err)
		}
		if n, ok := got.(int); !ok || n != 42 {
			t.Errorf("Evaluate = %v (%T), want 42", got, got)
		}
		if engines := pool.Engines(); engines[BrowserChromium] != EngineOK {
			t.Errorf("Engines() = %v, want chromium ok", engines)
		}
	})
}
