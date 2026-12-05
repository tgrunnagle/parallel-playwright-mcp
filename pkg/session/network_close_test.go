package session

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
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

// runLoops runs body in n goroutines, each until stop closes, and returns a
// function that closes stop and waits for them. The function is safe to call
// more than once, and t.Cleanup calls it too, so the goroutines stop when a
// check fails the test early.
func runLoops(t *testing.T, n int, body func(stop <-chan struct{})) (stopAndWait func()) {
	t.Helper()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				body(stop)
			}
		}()
	}
	var once sync.Once
	stopAndWait = func() {
		once.Do(func() {
			close(stop)
			wg.Wait()
		})
	}
	t.Cleanup(stopAndWait)
	return stopAndWait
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

		stopLoops := runLoops(t, 4, func(<-chan struct{}) {
			page.emit(page.snapshot(), "wss://example.com/loop")
		})
		waitFor(t, func() bool { return sess.NetworkLogs.Total() > 0 })

		if _, _, err := sess.CloseTab(context.Background(), "tab-2"); err != nil {
			t.Fatalf("CloseTab: %v", err)
		}
		after := sess.NetworkLogs.Total()
		page.emit(late, "wss://example.com/late")
		time.Sleep(50 * time.Millisecond)
		stopLoops()
		if n := sess.NetworkLogs.Total() - after; n != 0 {
			t.Errorf("%d entries were appended after CloseTab returned, want 0", n)
		}
		for _, e := range sess.NetworkLogs.Entries(0) {
			if e.ResourceType != ResourceTypeWebSocket || e.URL != "wss://example.com/loop" {
				t.Errorf("entry = %+v, want only the loop's websocket entries", e)
			}
		}
	})

	t.Run("closing a session while the proxy refuses connections for it", func(t *testing.T) {
		const ports = 50
		policy := &portPolicy{private: map[int]bool{}}
		for p := range ports {
			policy.private[43000+p] = true
		}
		proxy := egress.New(policy)
		t.Cleanup(func() { proxy.Close() })
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{Egress: proxy})
		sess, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		addr := sess.egress.Addr()

		// Each refusal is of a new target, so none is collapsed.
		var next atomic.Int32
		stopLoops := runLoops(t, 4, func(stop <-chan struct{}) {
			conn, err := net.DialTimeout("tcp", addr, time.Second)
			if err != nil {
				// The listener has closed: pause rather than spin.
				select {
				case <-stop:
				case <-time.After(10 * time.Millisecond):
				}
				return
			}
			port := 43000 + int(next.Add(1))%ports
			conn.SetDeadline(time.Now().Add(2 * time.Second))
			fmt.Fprintf(conn, "CONNECT 127.0.0.1:%d HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", port, port)
			http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
			conn.Close()
		})
		waitFor(t, func() bool { return sess.NetworkLogs.Total() > 0 })

		if err := mgr.CloseSession(context.Background(), sess.ID); err != nil {
			t.Fatalf("CloseSession: %v", err)
		}
		after := sess.NetworkLogs.Total()
		// A connection the proxy was still handling when the listener
		// closed reports its refusal late.
		sess.refusals.Refused(http.MethodConnect, "127.0.0.1", 44000, egress.ReasonPrivate, errors.New("refused"))
		time.Sleep(50 * time.Millisecond)
		stopLoops()
		if n := sess.NetworkLogs.Total() - after; n != 0 {
			t.Errorf("%d entries were appended after CloseSession returned, want 0", n)
		}
	})
}
