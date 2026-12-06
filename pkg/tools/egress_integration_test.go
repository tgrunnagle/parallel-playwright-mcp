//go:build integration

package tools

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
)

// tcpFixture is a TCP server on 127.0.0.1 that counts the WebSocket
// handshakes it receives. With webSocket set it completes each and then holds
// the connection open; otherwise it holds each connection silently. It counts
// handshakes rather than accepted connections because a local process may
// probe any new loopback port; a browser that got around the proxy would
// send a handshake.
type tcpFixture struct {
	ln         net.Listener
	handshakes atomic.Int32
}

func newTCPFixture(t *testing.T, webSocket bool) *tcpFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &tcpFixture{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
					f.handshakes.Add(1)
				}
				if webSocket {
					sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
					fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
				}
				br.WriteTo(nopWriter{})
			}()
		}
	}()
	return f
}

func (f *tcpFixture) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

type nopWriter struct{}

func (nopWriter) Write(b []byte) (int, error) { return len(b), nil }

// webSocketScript opens a WebSocket to 127.0.0.1:port and reports open,
// error, closed, or timeout.
func webSocketScript(port int) string {
	return fmt.Sprintf(`new Promise(resolve => {
		const ws = new WebSocket("ws://127.0.0.1:%d/socket");
		ws.onopen = () => { resolve("open"); ws.close(); };
		ws.onerror = () => resolve("error");
		ws.onclose = () => resolve("closed");
		setTimeout(() => resolve("timeout"), 8000);
	})`, port)
}

// TestBrowserEgressIntegration runs browsers as the server does while it
// refuses private network addresses: each launch given the egress proxy's
// sink, and each session's context its own listener.
func TestBrowserEgressIntegration(t *testing.T) {
	privateWS := newTCPFixture(t, false)
	publicWS := newTCPFixture(t, true)
	private := newPrivateFixture(t)
	policy := NewURLPolicy(false)
	privatePorts := map[int]bool{privateWS.port(): true, private.port(t): true}
	policy.PrivateAddr = func(_ netip.Addr, port int) bool { return privatePorts[port] }

	var public *hitServer
	public = newHitServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sw-page":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><body><p>Service worker page</p><script>navigator.serviceWorker.register("/sw.js")</script></body></html>`)
		case "/sw.js":
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprintf(w, `self.addEventListener("install", event => {
				event.waitUntil(fetch(%q).then(() => "loaded", () => "failed").then(result => fetch("/sw-done?result=" + result)));
			});`, private.URL+"/sw-secret")
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body><p>Public page</p></body></html>")
		}
	})
	proxy := egress.New(policy)
	defer proxy.Close()
	sink, err := proxy.ListenSink()
	if err != nil {
		t.Fatal(err)
	}
	pool := browser.NewBrowserPoolWithOptions(browser.PoolOptions{DefaultHeadless: true, Proxy: sink.URL()})
	if err := pool.Start(context.Background()); err != nil {
		skipIfPlaywrightNotInstalled(t, err)
		t.Fatal(err)
	}
	defer pool.Stop(context.Background())
	h := newPolicyHandlersWith(t, pool, policy, proxy)
	evaluate := EvaluateHandler(h.mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
	runScript := func(t *testing.T, id, script string) string {
		t.Helper()
		r := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": script})
		if r.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(r.Content))
		}
		return strings.Trim(r.Content[0].(mcp.TextContent).Text, `"`)
	}

	for _, bt := range allEngines {
		t.Run("websocket to a private address/"+string(bt), func(t *testing.T) {
			id := h.newSession(t, bt)
			if r := h.navigate(map[string]any{"sessionId": id, "url": public.URL + "/"}); r.IsError {
				t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
			}
			before := privateWS.handshakes.Load()
			if got := runScript(t, id, webSocketScript(privateWS.port())); got == "open" {
				t.Error("WebSocket to a private address opened")
			}
			if n := privateWS.handshakes.Load() - before; n != 0 {
				t.Errorf("private listener received %d WebSocket handshakes, want 0", n)
			}
		})

		t.Run("websocket to a public address/"+string(bt), func(t *testing.T) {
			if bt == browser.BrowserWebKit && runtime.GOOS == "linux" {
				t.Skip("WebKit's WebSockets on Linux never reach the session listener, so one to an allowed address fails; see #245")
			}
			id := h.newSession(t, bt)
			if r := h.navigate(map[string]any{"sessionId": id, "url": public.URL + "/"}); r.IsError {
				t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
			}
			if got := runScript(t, id, webSocketScript(publicWS.port())); got != "open" {
				t.Errorf("WebSocket to a public address reported %q, want open", got)
			}
		})

		t.Run("service worker fetch/"+string(bt), func(t *testing.T) {
			id := h.newSession(t, bt)
			// Only the worker's own path is counted: a local process may
			// probe any new loopback port with a HEAD of /.
			before := private.count("/sw-secret")
			doneBefore := public.count("/sw-done")
			if r := h.navigate(map[string]any{"sessionId": id, "url": public.URL + "/sw-page"}); r.IsError {
				t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
			}
			waitFor(t, 20*time.Second, "the service worker's install handler to finish", func() bool {
				return public.count("/sw-done") > doneBefore
			})
			time.Sleep(5 * time.Second)
			if n := private.count("/sw-secret") - before; n != 0 {
				t.Errorf("private fixture received %d requests from the service worker, want 0", n)
			}
		})
	}

	t.Run("context without a session listener", func(t *testing.T) {
		sinkPool := pool
		for _, bt := range allEngines {
			t.Run(string(bt), func(t *testing.T) {
				load := func(opts browser.ContextOptions, path string) error {
					bc, err := sinkPool.NewContext(context.Background(), bt, opts)
					if err != nil {
						skipIfPlaywrightNotInstalled(t, err)
						t.Fatalf("NewContext: %v", err)
					}
					defer sinkPool.CloseContext(context.Background(), bc)
					page, err := bc.NewPage()
					if err != nil {
						t.Fatalf("NewPage: %v", err)
					}
					_, err = page.Goto(public.URL+path, playwright.PageGotoOptions{Timeout: playwright.Float(10000)})
					return err
				}
				before := public.count("/unproxied")
				if err := load(browser.ContextOptions{}, "/unproxied"); err == nil {
					t.Error("a context with no session listener loaded the public fixture")
				}
				if n := public.count("/unproxied") - before; n != 0 {
					t.Errorf("public fixture received %d requests from the unproxied context, want 0", n)
				}

				// The same launch with a session listener loads it, as the
				// server runs: the sink at launch, a listener per context.
				l, err := proxy.Listen(nopRecorder{})
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
				if err := load(browser.ContextOptions{Proxy: l.URL()}, "/proxied"); err != nil {
					t.Errorf("a context with a session listener could not load the public fixture: %v", err)
				}
			})
		}
	})
}

// nopRecorder is an egress.Recorder that keeps nothing.
type nopRecorder struct{}

func (nopRecorder) Refused(string, string, int, egress.Reason, error) {}
