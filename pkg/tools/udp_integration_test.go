//go:build integration

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
)

// localAddress returns a non-loopback IPv4 address of this machine for the
// page's STUN, TURN, and WebTransport targets, so no engine can treat the
// target as loopback: an RFC 1918 address when there is one, since Firefox
// does not reach a carrier-grade NAT address such as a Tailscale one. It
// skips the test when the machine has none.
func localAddress(t *testing.T) netip.Addr {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	var fallback netip.Addr
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipNet.IP.To4())
			switch {
			case !ok || addr.IsLoopback() || addr.IsLinkLocalUnicast():
			case addr.IsPrivate():
				return addr
			case !fallback.IsValid():
				fallback = addr
			}
		}
	}
	if !fallback.IsValid() {
		t.Skip("this machine has no non-loopback IPv4 address to send UDP to")
	}
	return fallback
}

// udpCounter is a UDP listener that counts the datagrams it receives.
type udpCounter struct {
	conn *net.UDPConn
	n    atomic.Int32
}

func newUDPCounter(t *testing.T, addr netip.Addr) *udpCounter {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: addr.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}
	u := &udpCounter{conn: conn}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := conn.ReadFromUDP(buf); err != nil {
				return
			}
			u.n.Add(1)
		}
	}()
	return u
}

func (u *udpCounter) port() int { return u.conn.LocalAddr().(*net.UDPAddr).Port }

// tcpCounter is a TCP listener that counts the connections it accepts and
// holds each open, as a TURN server that never answers would.
type tcpCounter struct {
	ln    net.Listener
	n     atomic.Int32
	mu    sync.Mutex
	conns []net.Conn
}

func newTCPCounter(t *testing.T, addr netip.Addr) *tcpCounter {
	t.Helper()
	ln, err := net.Listen("tcp4", netip.AddrPortFrom(addr, 0).String())
	if err != nil {
		t.Fatal(err)
	}
	c := &tcpCounter{ln: ln}
	t.Cleanup(func() {
		ln.Close()
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, conn := range c.conns {
			conn.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			c.n.Add(1)
			c.mu.Lock()
			c.conns = append(c.conns, conn)
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *tcpCounter) port() int { return c.ln.Addr().(*net.TCPAddr).Port }

// peerConnectionScript creates an RTCPeerConnection with iceServer, sets a
// local offer with a data channel, waits 3 seconds, and reports "done", or
// "unsupported" when the engine has no RTCPeerConnection or refuses the
// server's URL, as WebKit 26.5 on Linux did a TURN URL with ?transport=tcp.
func peerConnectionScript(iceServer string) string {
	return fmt.Sprintf(`(async () => {
		if (typeof RTCPeerConnection === "undefined") return "unsupported";
		let pc;
		try {
			pc = new RTCPeerConnection({iceServers: [%s]});
		} catch (e) {
			return "unsupported: " + e;
		}
		pc.createDataChannel("probe");
		await pc.setLocalDescription(await pc.createOffer());
		await new Promise(resolve => setTimeout(resolve, 3000));
		pc.close();
		return "done";
	})()`, iceServer)
}

// stunScript is peerConnectionScript with a STUN server at addr and port.
func stunScript(addr netip.Addr, port int) string {
	return peerConnectionScript(fmt.Sprintf(`{urls: "stun:%s:%d"}`, addr, port))
}

// turnTCPScript is peerConnectionScript with a TURN server over TCP at addr
// and port.
func turnTCPScript(addr netip.Addr, port int) string {
	return peerConnectionScript(fmt.Sprintf(`{urls: "turn:%s:%d?transport=tcp", username: "user", credential: "secret"}`, addr, port))
}

// webRTCRealmsScript reports which globals a page can reach have
// RTCPeerConnection: the page's own, a new same-origin iframe's read before
// it loads anything, and a popup's read as window.open returns it. It
// returns the realms that have it, comma-separated, or "none", and "popup
// blocked" when window.open returns null.
const webRTCRealmsScript = `(() => {
	const has = w => typeof w.RTCPeerConnection !== "undefined" || typeof w.webkitRTCPeerConnection !== "undefined";
	const found = [];
	if (has(window)) found.push("page");
	const frame = document.createElement("iframe");
	document.body.appendChild(frame);
	if (has(frame.contentWindow)) found.push("iframe");
	const popup = window.open("about:blank");
	if (popup === null) return "popup blocked";
	if (has(popup)) found.push("popup");
	popup.close();
	return found.join(",") || "none";
})()`

// webTransportScript opens a WebTransport session to addr and port, waits 4
// seconds, and reports "done", or "unsupported" when the engine has no
// WebTransport.
func webTransportScript(addr netip.Addr, port int) string {
	return fmt.Sprintf(`(async () => {
		if (typeof WebTransport === "undefined") return "unsupported";
		try {
			const wt = new WebTransport("https://%s:%d/");
			wt.ready.catch(() => {});
			wt.closed.catch(() => {});
		} catch (e) {
			return "threw: " + e;
		}
		await new Promise(resolve => setTimeout(resolve, 4000));
		return "done";
	})()`, addr, port)
}

// networkEntries returns the session's network log as get_network_logs
// returns it.
func (h *policyHandlers) networkEntries(t *testing.T, id string) []map[string]any {
	t.Helper()
	r := h.networkLogs(map[string]any{"sessionId": id, "limit": 1000})
	if r.IsError {
		t.Fatalf("get_network_logs failed: %s", extractTextContent(r.Content))
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(r.Content[0].(mcp.TextContent).Text), &entries); err != nil {
		t.Fatalf("network log is not a JSON array: %v", err)
	}
	return entries
}

// waitForEntry polls the session's network log until an entry has
// resourceType and url, and returns it.
func (h *policyHandlers) waitForEntry(t *testing.T, id, resourceType, url string) map[string]any {
	t.Helper()
	var seen []string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		seen = seen[:0]
		for _, e := range h.networkEntries(t, id) {
			if e["resourceType"] == resourceType && e["url"] == url {
				return e
			}
			seen = append(seen, fmt.Sprintf("%v %v", e["resourceType"], e["url"]))
		}
	}
	t.Fatalf("network log has no %s entry for %s; last poll saw %q", resourceType, url, seen)
	return nil
}

// TestBrowserUDPIntegration checks, per engine, that no UDP leaves a browser
// around the egress proxy while private network addresses are refused, that
// WebRTC over TURN/TCP still goes through the proxy and is judged, and that
// WebSockets and the proxy's refusals appear in get_network_logs. It pins
// what each engine gives up: WebKit pages have no RTCPeerConnection while the
// proxy runs, since WebKit on Linux sends WebRTC UDP and TURN/TCP around it
// (#256), and Firefox makes no TURN/TCP connection through Playwright's
// proxy.
func TestBrowserUDPIntegration(t *testing.T) {
	local := localAddress(t)
	privateWS := newTCPFixture(t, false)
	publicWS := newTCPFixture(t, true)
	private := newPrivateFixture(t)
	turnPrivate := newTCPCounter(t, local)
	turnPublic := newTCPCounter(t, local)
	stun := newUDPCounter(t, local)
	transport := newUDPCounter(t, local)

	policy := NewURLPolicy(false)
	privatePorts := map[int]bool{
		privateWS.port():   true,
		private.port(t):    true,
		turnPrivate.port(): true,
		stun.port():        true,
		transport.port():   true,
	}
	policy.PrivateAddr = func(_ netip.Addr, port int) bool { return privatePorts[port] }

	public := newHitServer(t, func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(func() { proxy.Close() })
	pool := startSinkPool(t)
	h := newPolicyHandlersWith(t, pool, policy, proxy)

	openPool, _ := setupPoolAndManager(t)
	t.Cleanup(func() { openPool.Stop(context.Background()) })
	open := newPolicyHandlersWith(t, openPool, nil, nil)

	// run runs script in session id on hs with evaluate and returns its
	// result.
	run := func(t *testing.T, hs *policyHandlers, id, script string) string {
		t.Helper()
		evaluate := EvaluateHandler(hs.mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
		r := callTool(t, evaluate, "evaluate", map[string]any{"sessionId": id, "expression": script, "timeout": 30000})
		if r.IsError {
			t.Fatalf("evaluate failed: %s", extractTextContent(r.Content))
		}
		return strings.Trim(r.Content[0].(mcp.TextContent).Text, `"`)
	}
	// sessionOn opens a session of bt on hs and loads the public page at
	// path.
	sessionOn := func(t *testing.T, hs *policyHandlers, bt browser.BrowserType, path string) string {
		t.Helper()
		id := hs.newSession(t, bt)
		if r := hs.navigate(map[string]any{"sessionId": id, "url": public.URL + path}); r.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(r.Content))
		}
		return id
	}

	for _, bt := range allEngines {
		t.Run("webrtc sends no udp/"+string(bt), func(t *testing.T) {
			id := sessionOn(t, h, bt, "/")
			before := stun.n.Load()
			got := run(t, h, id, stunScript(local, stun.port()))
			t.Logf("RTCPeerConnection: %s", got)
			if n := stun.n.Load() - before; n != 0 {
				t.Errorf("STUN listener received %d datagrams, want 0 (script: %s)", n, got)
			}
		})

		t.Run("turn over tcp is judged/"+string(bt), func(t *testing.T) {
			id := sessionOn(t, h, bt, "/")
			beforePrivate := turnPrivate.n.Load()
			got := run(t, h, id, turnTCPScript(local, turnPrivate.port()))
			if n := turnPrivate.n.Load() - beforePrivate; n != 0 {
				t.Errorf("TURN listener on a private port accepted %d connections, want 0 (script: %s)", n, got)
			}
			if bt == browser.BrowserWebKit {
				// WebKit pages have no RTCPeerConnection while the proxy
				// runs, since WebKit 27.2 on Linux makes TURN/TCP
				// connections around it (#256).
				if got != "unsupported" {
					t.Errorf("WebKit RTCPeerConnection: %s, want unsupported", got)
				}
				return
			}
			if strings.HasPrefix(got, "unsupported") {
				t.Skipf("%s cannot make a TURN/TCP connection: %s", bt, got)
			}

			beforePublic := turnPublic.n.Load()
			run(t, h, id, turnTCPScript(local, turnPublic.port()))
			if bt == browser.BrowserFirefox {
				// Measured for #210 on Windows and Linux, pref on or off:
				// Firefox sends no TURN/TCP through Playwright's proxy, the
				// context's or the launch's, so it loses WebRTC relaying
				// while private addresses are refused. A Firefox that
				// starts connecting turns this red; update the test then.
				time.Sleep(2 * time.Second)
				if n := turnPublic.n.Load() - beforePublic; n != 0 {
					t.Errorf("Firefox's TURN listener on a public port accepted %d connections, want 0 as measured", n)
				}
				return
			}
			waitFor(t, 5*time.Second, "the TURN listener on a public port to accept a connection", func() bool {
				return turnPublic.n.Load() > beforePublic
			})
		})

		t.Run("webtransport sends no udp/"+string(bt), func(t *testing.T) {
			id := sessionOn(t, h, bt, "/")
			before := transport.n.Load()
			got := run(t, h, id, webTransportScript(local, transport.port()))
			if n := transport.n.Load() - before; n != 0 {
				t.Errorf("WebTransport listener received %d datagrams, want 0 (script: %s)", n, got)
			}
			t.Logf("WebTransport: %s", got)
		})

		t.Run("websocket refusal is logged/"+string(bt), func(t *testing.T) {
			id := sessionOn(t, h, bt, "/")
			if got := run(t, h, id, webSocketScript(privateWS.port())); got == "open" {
				t.Error("WebSocket to a private address opened")
			}
			h.waitForEntry(t, id, "websocket", fmt.Sprintf("ws://127.0.0.1:%d/socket", privateWS.port()))
			conn := h.waitForEntry(t, id, "connection", fmt.Sprintf("127.0.0.1:%d", privateWS.port()))
			if conn["blocked"] != true || conn["status"] != float64(0) {
				t.Errorf("connection entry = %v, want blocked: true and status 0", conn)
			}
		})

		t.Run("service worker refusal is logged/"+string(bt), func(t *testing.T) {
			doneBefore := public.count("/sw-done")
			id := sessionOn(t, h, bt, "/sw-page")
			waitFor(t, 20*time.Second, "the service worker's install handler to finish", func() bool {
				return public.count("/sw-done") > doneBefore
			})
			conn := h.waitForEntry(t, id, "connection", fmt.Sprintf("127.0.0.1:%d", private.port(t)))
			if conn["blocked"] != true {
				t.Errorf("connection entry = %v, want blocked: true", conn)
			}
		})

		t.Run("websocket entry without a proxy/"+string(bt), func(t *testing.T) {
			id := sessionOn(t, open, bt, "/")
			if got := run(t, open, id, webSocketScript(publicWS.port())); got != "open" {
				t.Fatalf("WebSocket to the loopback fixture reported %q, want open", got)
			}
			open.waitForEntry(t, id, "websocket", fmt.Sprintf("ws://127.0.0.1:%d/socket", publicWS.port()))
			for _, e := range open.networkEntries(t, id) {
				if e["resourceType"] == "connection" {
					t.Errorf("network log holds a connection entry %v with no proxy", e)
				}
			}
		})
	}

	// Chromium's headless shell, which an operator can still choose, honors
	// a different WebRTC switch from full Chromium; it sends no UDP either.
	t.Run("webrtc sends no udp/chromium-headless-shell", func(t *testing.T) {
		shellPool := startSinkPoolWith(t, &browser.BrowserLaunchOptions{Channel: "chromium-headless-shell"})
		shell := newPolicyHandlersWith(t, shellPool, policy, proxy)
		id := sessionOn(t, shell, browser.BrowserChromium, "/")
		before := stun.n.Load()
		got := run(t, shell, id, stunScript(local, stun.port()))
		if n := stun.n.Load() - before; n != 0 {
			t.Errorf("STUN listener received %d datagrams, want 0 (script: %s)", n, got)
		}
	})

	// No realm of a WebKit page has WebRTC while the proxy runs, and on
	// Linux, where WebKit has it, the same page has it without the proxy.
	t.Run("webkit pages have no webrtc", func(t *testing.T) {
		if got := run(t, h, sessionOn(t, h, browser.BrowserWebKit, "/"), webRTCRealmsScript); got != "none" {
			t.Errorf("WebKit realms with RTCPeerConnection behind the proxy: %s, want none", got)
		}
		got := run(t, open, sessionOn(t, open, browser.BrowserWebKit, "/"), webRTCRealmsScript)
		t.Logf("WebKit realms with RTCPeerConnection without a proxy: %s", got)
		if runtime.GOOS == "linux" && got != "page,iframe,popup" {
			t.Errorf("WebKit realms with RTCPeerConnection without a proxy: %s, want page,iframe,popup", got)
		}
	})

	// The control: with no proxy, Chromium gets no UDP flag and its STUN
	// request reaches the listener, so the listener is known to work.
	t.Run("webrtc sends udp without a proxy/chromium", func(t *testing.T) {
		id := sessionOn(t, open, browser.BrowserChromium, "/")
		before := stun.n.Load()
		got := run(t, open, id, stunScript(local, stun.port()))
		waitFor(t, 3*time.Second, "the STUN listener to receive a datagram", func() bool {
			return stun.n.Load() > before
		})
		t.Logf("RTCPeerConnection: %s, %d datagrams", got, stun.n.Load()-before)
	})
}
