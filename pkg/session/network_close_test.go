package session

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// webSocketPage is a closePage that emits WebSocket events from any
// goroutine, as the driver does: an emit takes a snapshot of the handlers
// and calls them after releasing its lock, so a handler can still run after
// RemoveListener returns.
type webSocketPage struct {
	*closePage
	mu       sync.Mutex
	handlers []func(playwright.WebSocket)
}

func (p *webSocketPage) On(event string, handler any) {
	h, ok := handler.(func(playwright.WebSocket))
	if event != "websocket" || !ok {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handlers = append(p.handlers, h)
}

func (p *webSocketPage) RemoveListener(event string, _ any) {
	if event != "websocket" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handlers = nil
}

// snapshot returns the handlers registered now, as the driver holds them
// while it dispatches an event.
func (p *webSocketPage) snapshot() []func(playwright.WebSocket) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.handlers)
}

func (p *webSocketPage) emit(handlers []func(playwright.WebSocket), url string) {
	for _, h := range handlers {
		h(&mockWebSocket{url: url})
	}
}

// TestNetworkLoggingAfterClose checks that nothing is appended to a session's
// network log once closing the source returns: a tab whose page keeps
// opening WebSockets, including an event the driver was already dispatching
// when the tab closed, and a session whose egress listener keeps refusing
// connections. Run it under the race detector (task test:race).
func TestNetworkLoggingAfterClose(t *testing.T) {
	t.Run("closing a tab while its page opens WebSockets", func(t *testing.T) {
		sess := &BrowserSession{
			ID:          "sess-ws",
			ConsoleLogs: NewConsoleLogBuffer(0),
			NetworkLogs: NewNetworkLogBuffer(0),
		}
		sess.AddPage("tab-1", newClosePage("https://example.com/keep"))
		page := &webSocketPage{closePage: newClosePage("https://example.com/ws")}
		sess.AddPageWithLogging("tab-2", page)
		sess.ActiveTabID = "tab-1"

		// The driver is mid-dispatch when the tab closes: it took the
		// handlers before the cleanup removed them and calls them after.
		late := page.snapshot()
		if len(late) != 1 {
			t.Fatalf("page has %d websocket handlers, want 1", len(late))
		}

		stop := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					page.emit(page.snapshot(), "wss://example.com/loop")
				}
			}()
		}
		waitFor(t, func() bool { return sess.NetworkLogs.Total() > 0 })

		if _, _, err := sess.CloseTab(context.Background(), "tab-2"); err != nil {
			t.Fatalf("CloseTab: %v", err)
		}
		after := sess.NetworkLogs.Total()
		page.emit(late, "wss://example.com/late")
		time.Sleep(50 * time.Millisecond)
		close(stop)
		wg.Wait()
		if n := sess.NetworkLogs.Total() - after; n != 0 {
			t.Errorf("%d entries were appended after CloseTab returned, want 0", n)
		}
		for _, e := range sess.NetworkLogs.Entries(0) {
			if e.ResourceType != ResourceTypeWebSocket || e.URL != "wss://example.com/loop" {
				t.Errorf("entry = %+v, want only the loop's websocket entries", e)
			}
		}
	})
}
