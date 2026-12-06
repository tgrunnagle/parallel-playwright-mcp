package egress_test

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/tools"
)

// fixture is an httptest server on 127.0.0.1 that counts the requests it
// gets by path and records the headers of the last request. Tests count
// requests for a path of their own rather than connections, since a local
// process may probe any new loopback port.
type fixture struct {
	*httptest.Server
	mu    sync.Mutex
	paths map[string]int
	last  http.Header
	host  string
}

func newFixture(t *testing.T, useTLS bool) *fixture {
	t.Helper()
	f := &fixture{paths: make(map[string]int)}
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths[r.URL.Path]++
		f.last = r.Header.Clone()
		f.host = r.Host
		f.mu.Unlock()
		fmt.Fprint(w, "fixture body")
	}))
	if useTLS {
		f.StartTLS()
	} else {
		f.Start()
	}
	t.Cleanup(f.Close)
	return f
}

func (f *fixture) port() int {
	return f.Listener.Addr().(*net.TCPAddr).Port
}

// hits returns how many requests for path the fixture got.
func (f *fixture) hits(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paths[path]
}

// sendThrough writes a GET for path on a connection a CONNECT was answered
// on, so a tunnel the proxy should not have opened would reach the fixture.
func sendThrough(conn net.Conn, path string) {
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: fixture\r\n\r\n", path)
}

// silentServer accepts connections on 127.0.0.1 and holds them open without
// reading or writing, or, with hangUp, closes each one at once.
func silentServer(t *testing.T, hangUp bool) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if hangUp {
				c.Close()
				continue
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	return ln
}

// waitFor polls cond for up to 2 seconds.
func waitFor(cond func() bool) bool {
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// recorder is an egress.Recorder that keeps what it is told.
type recorder struct {
	mu      sync.Mutex
	entries []recorded
}

type recorded struct {
	method string
	host   string
	port   int
	reason egress.Reason
	err    error
}

func (r *recorder) Refused(method, host string, port int, reason egress.Reason, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, recorded{method, host, port, reason, err})
}

func (r *recorder) all() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recorded(nil), r.entries...)
}

// loopbackPublic is an address test under which 127.0.0.1 stands for a
// public address, except on the ports in private, and every other address
// is judged as the server judges it.
func loopbackPublic(private ...int) func(netip.Addr, int) bool {
	return func(addr netip.Addr, port int) bool {
		for _, p := range private {
			if port == p {
				return true
			}
		}
		if addr == netip.MustParseAddr("127.0.0.1") {
			return false
		}
		return tools.IsPrivateNetworkAddr(addr)
	}
}

// startProxy opens a session listener for policy and returns it with its
// recorder.
func startProxy(t *testing.T, policy *tools.URLPolicy) (*egress.Proxy, *egress.Listener, *recorder) {
	t.Helper()
	if policy.ProxyFunc == nil {
		policy.ProxyFunc = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	proxy := egress.New(policy)
	t.Cleanup(func() { proxy.Close() })
	rec := &recorder{}
	l, err := proxy.Listen(rec)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	return proxy, l, rec
}

// dialProxy connects to the listener.
func dialProxy(t *testing.T, l *egress.Listener) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", l.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial the listener: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	return conn, bufio.NewReader(conn)
}

// connect sends CONNECT target on a new connection and returns the status,
// and the connection and reader for a tunnel.
func connect(t *testing.T, l *egress.Listener, target string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, br := dialProxy(t, l)
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("CONNECT %s: no answer: %v", target, err)
	}
	return resp.StatusCode, conn, br
}

// get sends a plain absolute-URI GET on conn and returns the response, or
// the error when the connection closed unanswered.
func get(conn net.Conn, br *bufio.Reader, rawURL string) (*http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\n\r\n", rawURL, u.Host)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(strings.NewReader(string(body)))
	return resp, nil
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// TestProxyResolvesOncePerConnection checks that each connection to a name
// makes one lookup and connects to an address it returned: a name that
// answers public and then private is reached once and refused after.
func TestProxyResolvesOncePerConnection(t *testing.T) {
	for _, mode := range []string{"CONNECT", "plain"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, false)
			var lookups atomic.Int32
			policy := tools.NewURLPolicy(false)
			policy.PrivateAddr = loopbackPublic()
			policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
				if host != "flip.test" {
					return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
				}
				if lookups.Add(1) == 1 {
					return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
				}
				return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
			}
			_, l, rec := startProxy(t, policy)
			target := fmt.Sprintf("flip.test:%d", f.port())

			allowed := func() bool {
				if mode == "CONNECT" {
					status, conn, br := connect(t, l, target)
					if status != http.StatusOK {
						return false
					}
					sendThrough(conn, "/once")
					resp, err := http.ReadResponse(br, nil)
					return err == nil && resp.StatusCode == http.StatusOK && body(t, resp) == "fixture body"
				}
				conn, br := dialProxy(t, l)
				resp, err := get(conn, br, "http://"+target+"/once")
				return err == nil && resp.StatusCode == http.StatusOK && body(t, resp) == "fixture body"
			}
			if !allowed() {
				t.Fatal("first connection, whose lookup answers public, was refused")
			}
			if n := lookups.Load(); n != 1 {
				t.Errorf("lookups after the first connection = %d, want 1", n)
			}
			if n := f.hits("/once"); n != 1 {
				t.Errorf("fixture got %d requests, want 1", n)
			}
			if allowed() {
				t.Error("second connection, whose lookup answers private, was allowed")
			}
			if n := lookups.Load(); n != 2 {
				t.Errorf("lookups after the second connection = %d, want 2", n)
			}
			if n := f.hits("/once"); n != 1 {
				t.Errorf("fixture got %d requests after the flip, want 1", n)
			}
			wantMethod := map[string]string{"CONNECT": http.MethodConnect, "plain": http.MethodGet}[mode]
			if got := rec.all(); len(got) != 1 || got[0].reason != egress.ReasonPrivate || got[0].host != "flip.test" || got[0].port != f.port() || got[0].method != wantMethod {
				t.Errorf("recorded %+v, want one private refusal of %s flip.test:%d", got, wantMethod, f.port())
			}
		})
	}
}

// TestProxyTargets checks the targets the proxy refuses with no connection
// made, as CONNECT (403) and as a plain request (closed unanswered), its
// answers to malformed requests, the header timeout, a tunnel a TLS client
// uses, and the request it forwards.
func TestProxyTargets(t *testing.T) {
	f := newFixture(t, false)
	port := f.port()

	// The server's own address test: every loopback form is private.
	strict := tools.NewURLPolicy(false)
	strict.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	// 127.0.0.1 stands for a public address; the mixed name has one public
	// and one private answer.
	public := tools.NewURLPolicy(false)
	public.PrivateAddr = loopbackPublic()
	public.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "mixed.test":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.1.2.3")}, nil
		case "public.test":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	_, strictL, _ := startProxy(t, strict)
	publicProxy, publicL, _ := startProxy(t, public)

	refusals := []struct {
		name   string
		l      *egress.Listener
		target string
	}{
		{"127.0.0.1", strictL, fmt.Sprintf("127.0.0.1:%d", port)},
		{"2130706433", strictL, fmt.Sprintf("2130706433:%d", port)},
		{"[::ffff:127.0.0.1]", strictL, fmt.Sprintf("[::ffff:127.0.0.1]:%d", port)},
		{"localhost", strictL, fmt.Sprintf("localhost:%d", port)},
		{"one public and one private answer", publicL, fmt.Sprintf("mixed.test:%d", port)},
		{"the proxy's own listener", publicL, publicL.Addr()},
		{"the proxy's own listener by name", publicL, "public.test:" + publicL.Addr()[strings.LastIndex(publicL.Addr(), ":")+1:]},
	}
	for i, tc := range refusals {
		t.Run("refused/"+tc.name, func(t *testing.T) {
			path := fmt.Sprintf("/refused%d", i)
			status, tunnel, _ := connect(t, tc.l, tc.target)
			if status != http.StatusForbidden {
				t.Errorf("CONNECT %s = %d, want 403", tc.target, status)
			}
			sendThrough(tunnel, path)
			conn, br := dialProxy(t, tc.l)
			if resp, err := get(conn, br, "http://"+tc.target+path); err == nil {
				t.Errorf("plain GET of %s answered %s, want the connection closed", tc.target, resp.Status)
			}
			if n := f.hits(path); n != 0 {
				t.Errorf("fixture got %d requests, want 0", n)
			}
		})
	}

	t.Run("private target second on a kept-alive connection", func(t *testing.T) {
		private := newFixture(t, false)
		policy := tools.NewURLPolicy(false)
		policy.PrivateAddr = loopbackPublic(private.port())
		_, l, _ := startProxy(t, policy)
		conn, br := dialProxy(t, l)
		resp, err := get(conn, br, fmt.Sprintf("http://127.0.0.1:%d/first", port))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("first request: %v, %v; want 200", resp, err)
		}
		if resp, err := get(conn, br, fmt.Sprintf("http://127.0.0.1:%d/second", private.port())); err == nil {
			t.Errorf("second request answered %s, want the connection closed", resp.Status)
		}
		if n := private.hits("/second"); n != 0 {
			t.Errorf("private fixture got %d requests, want 0", n)
		}
	})

	t.Run("plain POST refusal records its method", func(t *testing.T) {
		_, l, rec := startProxy(t, strict)
		conn, br := dialProxy(t, l)
		fmt.Fprintf(conn, "POST http://127.0.0.1:%d/posted HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nContent-Length: 2\r\n\r\nhi", port, port)
		if resp, err := http.ReadResponse(br, nil); err == nil {
			t.Errorf("plain POST of a private target answered %s, want the connection closed", resp.Status)
		}
		if n := f.hits("/posted"); n != 0 {
			t.Errorf("fixture got %d requests, want 0", n)
		}
		if got := rec.all(); len(got) != 1 || got[0].method != http.MethodPost || got[0].reason != egress.ReasonPrivate || got[0].port != port {
			t.Errorf("recorded %+v, want one private refusal of POST 127.0.0.1:%d", got, port)
		}
	})

	t.Run("absolute ws: URI without a port judged on port 80", func(t *testing.T) {
		_, l, rec := startProxy(t, strict)
		conn, br := dialProxy(t, l)
		fmt.Fprint(conn, "GET ws://localhost/ws HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		if resp, err := http.ReadResponse(br, nil); err == nil {
			t.Errorf("handshake to a private target answered %s, want the connection closed", resp.Status)
		}
		if got := rec.all(); len(got) != 1 || got[0].reason != egress.ReasonPrivate || got[0].host != "localhost" || got[0].port != 80 {
			t.Errorf("recorded %+v, want one private refusal of localhost:80", got)
		}
	})

	t.Run("forwarded request", func(t *testing.T) {
		conn, br := dialProxy(t, publicL)
		fmt.Fprintf(conn, "GET http://public.test:%d/path?q=1 HTTP/1.1\r\nHost: public.test:%d\r\nProxy-Connection: keep-alive\r\nX-Page: kept\r\n\r\n", port, port)
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != http.StatusOK || body(t, resp) != "fixture body" {
			t.Fatalf("GET through the proxy: %v, %v", resp, err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.host != fmt.Sprintf("public.test:%d", port) {
			t.Errorf("target got Host %q, want public.test:%d", f.host, port)
		}
		for _, h := range []string{"Via", "X-Forwarded-For", "Forwarded", "Proxy-Connection"} {
			if v := f.last.Get(h); v != "" {
				t.Errorf("target got %s: %q, want none", h, v)
			}
		}
		if f.last.Get("X-Page") != "kept" {
			t.Errorf("target got X-Page %q, want the page's header kept", f.last.Get("X-Page"))
		}
	})

	t.Run("malformed requests answer 400", func(t *testing.T) {
		for _, target := range []string{"127.0.0.1:0", "127.0.0.1:70000", "127.0.0.1", ":80"} {
			if status, _, _ := connect(t, publicL, target); status != http.StatusBadRequest {
				t.Errorf("CONNECT %s = %d, want 400", target, status)
			}
		}
		conn, br := dialProxy(t, publicL)
		fmt.Fprint(conn, "GET /no-host HTTP/1.0\r\n\r\n")
		if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Errorf("origin-form GET with no Host: %v, %v; want 400", resp, err)
		}
		conn, br = dialProxy(t, publicL)
		fmt.Fprint(conn, "GET http://127.0.0.1:0/ HTTP/1.1\r\nHost: 127.0.0.1:0\r\n\r\n")
		if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET to port 0: %v, %v; want 400", resp, err)
		}
		conn, br = dialProxy(t, publicL)
		fmt.Fprintf(conn, "GET wss://127.0.0.1:%d/ HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n", port, port)
		if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET of an absolute wss: URI: %v, %v; want 400", resp, err)
		}
	})

	t.Run("silent client dropped at the header timeout", func(t *testing.T) {
		proxy := egress.New(public)
		t.Cleanup(func() { proxy.Close() })
		egress.SetHeaderTimeout(proxy, 200*time.Millisecond)
		l, err := proxy.Listen(&recorder{})
		if err != nil {
			t.Fatal(err)
		}
		conn, _ := dialProxy(t, l)
		fmt.Fprint(conn, "CONNECT 127.0.0.1:1 HTTP/1.1\r\n")
		start := time.Now()
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, err := conn.Read(make([]byte, 1))
		elapsed := time.Since(start)
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatal("connection still open 5 seconds after the header timeout")
		}
		if n != 0 || err == nil {
			t.Errorf("Read = %d bytes, %v; want the connection closed with no answer", n, err)
		}
		if elapsed < 150*time.Millisecond || elapsed > 3*time.Second {
			t.Errorf("dropped after %v, want about the 200ms header timeout", elapsed)
		}
	})

	t.Run("TLS through an allowed CONNECT", func(t *testing.T) {
		secure := newFixture(t, true)
		proxyURL, _ := url.Parse(publicL.URL())
		transport := secure.Client().Transport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyURL(proxyURL)
		client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
		resp, err := client.Get(secure.URL + "/tls")
		if err != nil {
			t.Fatalf("GET %s through the proxy: %v", secure.URL, err)
		}
		defer resp.Body.Close()
		if got := body(t, resp); got != "fixture body" || resp.TLS == nil {
			t.Errorf("body = %q, TLS = %v; want the fixture's body over TLS", got, resp.TLS != nil)
		}
	})

	t.Run("sink refuses everything", func(t *testing.T) {
		sink, err := publicProxy.ListenSink()
		if err != nil {
			t.Fatal(err)
		}
		target := fmt.Sprintf("127.0.0.1:%d", port)
		status, tunnel, _ := connect(t, sink, target)
		if status != http.StatusForbidden {
			t.Errorf("CONNECT through the sink = %d, want 403", status)
		}
		sendThrough(tunnel, "/sink")
		conn, br := dialProxy(t, sink)
		if resp, err := get(conn, br, "http://"+target+"/sink"); err == nil {
			t.Errorf("plain GET through the sink answered %s, want the connection closed", resp.Status)
		}
		if n := f.hits("/sink"); n != 0 {
			t.Errorf("fixture got %d requests through the sink, want 0", n)
		}
	})

	t.Run("unreachable target", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		closed := ln.Addr().String()
		ln.Close()
		_, l, rec := startProxy(t, public)
		if status, _, _ := connect(t, l, closed); status != http.StatusBadGateway {
			t.Errorf("CONNECT to a closed port = %d, want 502", status)
		}
		got := rec.all()
		if len(got) != 1 || got[0].reason != egress.ReasonConnect || !strings.HasPrefix(got[0].err.Error(), "could not connect to "+closed+": ") {
			t.Errorf("recorded %+v, want a connect failure naming %s", got, closed)
		}
	})

	t.Run("browser closing a tunnel closes a silent target", func(t *testing.T) {
		silent := silentServer(t, false)
		_, l, _ := startProxy(t, public)
		status, tunnel, _ := connect(t, l, silent.Addr().String())
		if status != http.StatusOK {
			t.Fatalf("CONNECT to a silent target = %d, want 200", status)
		}
		if !waitFor(func() bool { return egress.TunnelCount(l) == 2 }) {
			t.Fatalf("listener holds %d tunnel connections, want 2", egress.TunnelCount(l))
		}
		tunnel.Close()
		if !waitFor(func() bool { return egress.TunnelCount(l) == 0 }) {
			t.Errorf("listener still holds %d tunnel connections after the browser closed its side", egress.TunnelCount(l))
		}
	})

	t.Run("target that closes unanswered", func(t *testing.T) {
		closer := silentServer(t, true)
		_, l, _ := startProxy(t, public)
		conn, br := dialProxy(t, l)
		if resp, err := get(conn, br, "http://"+closer.Addr().String()+"/"); err == nil {
			t.Errorf("plain GET answered %s, want the connection closed", resp.Status)
		}
	})

	t.Run("second address used when the first refuses", func(t *testing.T) {
		policy := tools.NewURLPolicy(false)
		policy.PrivateAddr = func(netip.Addr, int) bool { return false }
		policy.Lookup = func(context.Context, string) ([]netip.Addr, error) {
			// Nothing listens on ::1 at the fixture's port.
			return []netip.Addr{netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")}, nil
		}
		_, l, rec := startProxy(t, policy)
		conn, br := dialProxy(t, l)
		resp, err := get(conn, br, fmt.Sprintf("http://two.test:%d/fallback", port))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET of a name whose first address refuses: %v, %v; want 200", resp, err)
		}
		if n := f.hits("/fallback"); n != 1 {
			t.Errorf("fixture got %d requests, want 1", n)
		}
		if got := rec.all(); len(got) != 0 {
			t.Errorf("recorded %+v, want nothing", got)
		}
	})

	t.Run("address DialControl refuses", func(t *testing.T) {
		proxy := egress.New(dialRefuser{public})
		t.Cleanup(func() { proxy.Close() })
		rec := &recorder{}
		l, err := proxy.Listen(rec)
		if err != nil {
			t.Fatal(err)
		}
		target := fmt.Sprintf("public.test:%d", port)
		status, tunnel, _ := connect(t, l, target)
		if status != http.StatusForbidden {
			t.Errorf("CONNECT %s = %d, want 403", target, status)
		}
		sendThrough(tunnel, "/dialcontrol")
		if n := f.hits("/dialcontrol"); n != 0 {
			t.Errorf("fixture got %d requests, want 0", n)
		}
		if got := rec.all(); len(got) != 1 || got[0].reason != egress.ReasonPrivate {
			t.Errorf("recorded %+v, want one private refusal", got)
		}
	})

	t.Run("browser leaving mid-lookup records nothing", func(t *testing.T) {
		started := make(chan struct{}, 1)
		returned := make(chan struct{})
		policy := tools.NewURLPolicy(false)
		policy.PrivateAddr = loopbackPublic()
		policy.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			defer close(returned)
			started <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		_, l, rec := startProxy(t, policy)
		conn, _ := dialProxy(t, l)
		fmt.Fprint(conn, "GET http://slow.test/ HTTP/1.1\r\nHost: slow.test\r\n\r\n")
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("the proxy never looked the target up")
		}
		conn.Close()
		select {
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Fatal("the lookup was not cancelled when the browser left")
		}
		time.Sleep(200 * time.Millisecond)
		if got := rec.all(); len(got) != 0 {
			t.Errorf("recorded %+v, want nothing for an abandoned request", got)
		}
	})

	t.Run("listen after close", func(t *testing.T) {
		proxy := egress.New(public)
		proxy.Close()
		if _, err := proxy.Listen(&recorder{}); err == nil {
			t.Error("Listen after Close succeeded, want an error")
		}
		if _, err := proxy.ListenSink(); err == nil {
			t.Error("ListenSink after Close succeeded, want an error")
		}
	})
}

// dialRefuser is a policy whose dialer refuses every address, though its
// lookup allows them.
type dialRefuser struct{ *tools.URLPolicy }

func (dialRefuser) DialControl(_, address string, _ syscall.RawConn) error {
	return fmt.Errorf("%w: %s refused at dial", egress.ErrPrivate, address)
}

// upgradeFixture is a TCP server that answers one upgrade request with 101
// and then echoes, counting the upgrade requests it gets and keeping the
// last one.
type upgradeFixture struct {
	ln       net.Listener
	upgrades atomic.Int32
	mu       sync.Mutex
	req      *http.Request
}

func newUpgradeFixture(t *testing.T) *upgradeFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &upgradeFixture{ln: ln}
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
				if err != nil || req.Header.Get("Upgrade") == "" {
					return
				}
				f.upgrades.Add(1)
				f.mu.Lock()
				f.req = req
				f.mu.Unlock()
				fmt.Fprint(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
				io.Copy(c, br)
			}()
		}
	}()
	return f
}

func (f *upgradeFixture) port() int { return f.ln.Addr().(*net.TCPAddr).Port }

// TestProxyWebSocketUpgrade checks WebKit's WebSocket handshakes through a
// proxy: on Windows an origin-form GET with Upgrade whose target is only in
// Host, and on Linux an absolute-form GET of the ws: URL. Each is refused and
// recorded for a private target, and tunnelled both ways for a public one,
// with the target sent the origin-form request.
func TestProxyWebSocketUpgrade(t *testing.T) {
	forms := []struct {
		name string
		uri  func(port int) string
	}{
		{"origin form", func(int) string { return "/ws?x=1" }},
		{"absolute ws URI", func(port int) string { return fmt.Sprintf("ws://127.0.0.1:%d/ws?x=1", port) }},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			public := newUpgradeFixture(t)
			private := newUpgradeFixture(t)
			policy := tools.NewURLPolicy(false)
			policy.PrivateAddr = loopbackPublic(private.port())
			_, l, rec := startProxy(t, policy)

			handshake := func(port int) (net.Conn, *bufio.Reader, *http.Response, error) {
				conn, br := dialProxy(t, l)
				fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", form.uri(port), port)
				resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
				return conn, br, resp, err
			}

			t.Run("private target refused", func(t *testing.T) {
				if _, _, resp, err := handshake(private.port()); err == nil {
					t.Errorf("handshake answered %s, want the connection closed", resp.Status)
				}
				if n := private.upgrades.Load(); n != 0 {
					t.Errorf("private fixture got %d upgrade requests, want 0", n)
				}
				if got := rec.all(); len(got) != 1 || got[0].reason != egress.ReasonPrivate || got[0].port != private.port() {
					t.Errorf("recorded %+v, want one private refusal", got)
				}
			})

			t.Run("public target tunnelled", func(t *testing.T) {
				conn, br, resp, err := handshake(public.port())
				if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
					t.Fatalf("handshake: %v, %v; want 101", resp, err)
				}
				fmt.Fprint(conn, "hello")
				got := make([]byte, 5)
				if _, err := io.ReadFull(br, got); err != nil || string(got) != "hello" {
					t.Errorf("echo = %q, %v; want hello", got, err)
				}
				public.mu.Lock()
				defer public.mu.Unlock()
				if public.req.Host != "127.0.0.1:"+strconv.Itoa(public.port()) || public.req.RequestURI != "/ws?x=1" || public.req.Header.Get("Upgrade") != "websocket" {
					t.Errorf("target got %s %s Host %s Upgrade %q, want the handshake in origin form", public.req.Method, public.req.RequestURI, public.req.Host, public.req.Header.Get("Upgrade"))
				}
			})
		})
	}
}

// upstream is a stand-in for an operator's upstream proxy: it records what
// it receives, answers plain requests itself, and tunnels CONNECTs to an
// echo, or refuses them with 403 once refuseConnect is set.
type upstream struct {
	*httptest.Server
	refuseConnect atomic.Bool
	mu            sync.Mutex
	requests      []string
	uris          []string
	auths         []string
	upgrades      []string
}

func newUpstream(t *testing.T, useTLS bool) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.requests = append(u.requests, r.Method+" "+r.Host)
		u.uris = append(u.uris, r.RequestURI)
		u.auths = append(u.auths, r.Header.Get("Proxy-Authorization"))
		u.upgrades = append(u.upgrades, r.Header.Get("Upgrade"))
		u.mu.Unlock()
		if r.Method == http.MethodConnect && u.refuseConnect.Load() {
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodConnect {
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			fmt.Fprint(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
			io.Copy(conn, buf)
			return
		}
		fmt.Fprint(w, "from upstream")
	}))
	if useTLS {
		u.StartTLS()
	} else {
		u.Start()
	}
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) record() (uris, auths []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.uris...), append([]string(nil), u.auths...)
}

func (u *upstream) seen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.requests...)
}

// TestProxyUpstream checks the environment proxy: refused, before anything
// reaches it, while tools.allowUpstreamProxy is off; with it on, a public
// target goes through it, while a private target and a name the lookup does
// not find never reach it.
func TestProxyUpstream(t *testing.T) {
	const privatePort = 4444
	newPolicy := func(up *upstream, allow bool, user *url.Userinfo) *tools.URLPolicy {
		upURL, _ := url.Parse(up.URL)
		upURL.User = user
		policy := tools.NewURLPolicy(false)
		policy.AllowUpstreamProxy = allow
		policy.PrivateAddr = loopbackPublic(privatePort)
		policy.ProxyFunc = func(r *http.Request) (*url.URL, error) {
			if r.URL.Scheme != "http" && r.URL.Scheme != "https" {
				t.Errorf("proxy chosen for scheme %q, want http or https", r.URL.Scheme)
			}
			return upURL, nil
		}
		policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "public.test" {
				return []netip.Addr{netip.MustParseAddr("192.0.2.10")}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return policy
	}

	t.Run("setting off", func(t *testing.T) {
		up := newUpstream(t, false)
		_, l, rec := startProxy(t, newPolicy(up, false, nil))
		conn, br := dialProxy(t, l)
		if resp, err := get(conn, br, "http://public.test/"); err == nil {
			t.Errorf("plain GET answered %s, want the connection closed", resp.Status)
		}
		if status, _, _ := connect(t, l, "public.test:443"); status != http.StatusForbidden {
			t.Errorf("CONNECT = %d, want 403", status)
		}
		if got := up.seen(); len(got) != 0 {
			t.Errorf("upstream received %q, want nothing", got)
		}
		for _, r := range rec.all() {
			if r.reason != egress.ReasonUpstream || !strings.Contains(r.err.Error(), "tools.allowUpstreamProxy") {
				t.Errorf("recorded %+v, want an upstream refusal naming tools.allowUpstreamProxy", r)
			}
		}
		if n := len(rec.all()); n != 2 {
			t.Errorf("recorded %d refusals, want 2", n)
		}
	})

	t.Run("setting on", func(t *testing.T) {
		up := newUpstream(t, false)
		_, l, rec := startProxy(t, newPolicy(up, true, nil))

		conn, br := dialProxy(t, l)
		resp, err := get(conn, br, "http://public.test/page")
		if err != nil || body(t, resp) != "from upstream" {
			t.Fatalf("plain GET of a public target: %v, %v; want the upstream's answer", resp, err)
		}
		status, tunnel, tbr := connect(t, l, "public.test:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT to a public target = %d, want 200", status)
		}
		fmt.Fprint(tunnel, "ping")
		got := make([]byte, 4)
		if _, err := io.ReadFull(tbr, got); err != nil || string(got) != "ping" {
			t.Errorf("tunnel through the upstream echoed %q, %v", got, err)
		}
		if seen := up.seen(); len(seen) != 2 || seen[0] != "GET public.test" || seen[1] != "CONNECT public.test:443" {
			t.Errorf("upstream received %q, want the GET and the CONNECT for public.test", seen)
		}

		before := len(up.seen())
		for _, target := range []string{fmt.Sprintf("127.0.0.1:%d", privatePort), "unknown.test:443"} {
			if status, _, _ := connect(t, l, target); status != http.StatusForbidden {
				t.Errorf("CONNECT %s = %d, want 403", target, status)
			}
		}
		if seen := up.seen(); len(seen) != before {
			t.Errorf("upstream received %q, want nothing more", seen[before:])
		}
		// An upstream that refuses connections is named in the failure.
		closedUp := newUpstream(t, false)
		closedUp.Close()
		_, downL, downRec := startProxy(t, newPolicy(closedUp, true, nil))
		if status, _, _ := connect(t, downL, "public.test:443"); status != http.StatusBadGateway {
			t.Errorf("CONNECT through an upstream that is down = %d, want 502", status)
		}
		if got := downRec.all(); len(got) != 1 || got[0].reason != egress.ReasonConnect || !strings.HasPrefix(got[0].err.Error(), "could not connect to public.test:443 through the upstream proxy: ") {
			t.Errorf("recorded %+v, want a connect failure naming the upstream proxy", got)
		}

		reasons := map[string]egress.Reason{}
		for _, r := range rec.all() {
			reasons[r.host] = r.reason
		}
		if reasons["127.0.0.1"] != egress.ReasonPrivate || reasons["unknown.test"] != egress.ReasonUnresolved {
			t.Errorf("reasons = %v, want private for 127.0.0.1 and unresolved for unknown.test", reasons)
		}
	})

	t.Run("upstream refuses the CONNECT", func(t *testing.T) {
		up := newUpstream(t, false)
		up.refuseConnect.Store(true)
		_, l, rec := startProxy(t, newPolicy(up, true, nil))
		if status, _, _ := connect(t, l, "public.test:443"); status != http.StatusBadGateway {
			t.Errorf("CONNECT the upstream refuses = %d, want 502", status)
		}
		if got := rec.all(); len(got) != 1 || got[0].reason != egress.ReasonConnect || got[0].method != http.MethodConnect || !strings.Contains(got[0].err.Error(), "through the upstream proxy: the upstream proxy answered 403") {
			t.Errorf("recorded %+v, want a CONNECT failure naming the upstream's 403", got)
		}
	})

	t.Run("credentials and upgrades through the upstream", func(t *testing.T) {
		up := newUpstream(t, false)
		_, l, _ := startProxy(t, newPolicy(up, true, url.UserPassword("user", "pass")))
		const wantAuth = "Basic dXNlcjpwYXNz"

		conn, br := dialProxy(t, l)
		if resp, err := get(conn, br, "http://public.test/page"); err != nil || body(t, resp) != "from upstream" {
			t.Fatalf("plain GET: %v, %v; want the upstream's answer", resp, err)
		}
		if status, _, _ := connect(t, l, "public.test:443"); status != http.StatusOK {
			t.Fatalf("CONNECT = %d, want 200", status)
		}
		conn, br = dialProxy(t, l)
		fmt.Fprint(conn, "GET /ws?x=1 HTTP/1.1\r\nHost: public.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("upgrade through the upstream: %v, %v; want the upstream's answer", resp, err)
		}
		conn, br = dialProxy(t, l)
		fmt.Fprint(conn, "GET ws://public.test/ws?x=2 HTTP/1.1\r\nHost: public.test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("absolute ws: upgrade through the upstream: %v, %v; want the upstream's answer", resp, err)
		}
		uris, auths := up.record()
		wantURIs := []string{"http://public.test/page", "public.test:443", "http://public.test/ws?x=1", "http://public.test/ws?x=2"}
		if fmt.Sprint(uris) != fmt.Sprint(wantURIs) {
			t.Errorf("upstream got request URIs %q, want %q", uris, wantURIs)
		}
		up.mu.Lock()
		request, upgrade := up.requests[3], up.upgrades[3]
		up.mu.Unlock()
		if request != "GET public.test" || upgrade != "websocket" {
			t.Errorf("upstream got %q with Upgrade %q for the absolute ws: upgrade, want GET public.test with Upgrade websocket", request, upgrade)
		}
		for i, a := range auths {
			if a != wantAuth {
				t.Errorf("request %d carried Proxy-Authorization %q, want %q", i, a, wantAuth)
			}
		}
	})

	t.Run("https upstream", func(t *testing.T) {
		up := newUpstream(t, true)
		roots := x509.NewCertPool()
		roots.AddCert(up.Certificate())
		open := func(trusted bool) (*egress.Listener, *recorder) {
			proxy := egress.New(newPolicy(up, true, nil))
			t.Cleanup(func() { proxy.Close() })
			if trusted {
				egress.SetUpstreamRoots(proxy, roots)
			}
			rec := &recorder{}
			l, err := proxy.Listen(rec)
			if err != nil {
				t.Fatal(err)
			}
			return l, rec
		}

		l, _ := open(true)
		conn, br := dialProxy(t, l)
		if resp, err := get(conn, br, "http://public.test/page"); err != nil || body(t, resp) != "from upstream" {
			t.Fatalf("plain GET through an https upstream: %v, %v; want the upstream's answer", resp, err)
		}
		status, tunnel, tbr := connect(t, l, "public.test:443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT through an https upstream = %d, want 200", status)
		}
		fmt.Fprint(tunnel, "ping")
		got := make([]byte, 4)
		if _, err := io.ReadFull(tbr, got); err != nil || string(got) != "ping" {
			t.Errorf("tunnel through the https upstream echoed %q, %v", got, err)
		}

		untrusted, rec := open(false)
		if status, _, _ := connect(t, untrusted, "public.test:443"); status != http.StatusBadGateway {
			t.Errorf("CONNECT through an upstream with an untrusted certificate = %d, want 502", status)
		}
		if got := rec.all(); len(got) != 1 || got[0].reason != egress.ReasonConnect || !strings.Contains(got[0].err.Error(), "through the upstream proxy: ") {
			t.Errorf("recorded %+v, want a connect failure naming the upstream proxy", got)
		}
	})
}

// TestReasonOf checks how the proxy classifies errors.
func TestReasonOf(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want egress.Reason
	}{
		{nil, egress.ReasonNone},
		{fmt.Errorf("x: %w", egress.ErrPrivate), egress.ReasonPrivate},
		{fmt.Errorf("x: %w", egress.ErrUpstreamNotAllowed), egress.ReasonUpstream},
		{fmt.Errorf("x: %w", egress.ErrUnresolved), egress.ReasonUnresolved},
		{&egress.ConnectError{Target: "a:1", Err: errors.New("refused")}, egress.ReasonConnect},
		{errors.New("other"), egress.ReasonUnresolved},
	} {
		if got := egress.ReasonOf(tc.err); got != tc.want {
			t.Errorf("ReasonOf(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
	err := &egress.ConnectError{Target: "127.0.0.1:9", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	if got := err.Error(); got != "could not connect to 127.0.0.1:9: connection refused" {
		t.Errorf("ConnectError = %q", got)
	}
	err.Upstream = true
	if got := err.Error(); got != "could not connect to 127.0.0.1:9 through the upstream proxy: connection refused" {
		t.Errorf("upstream ConnectError = %q", got)
	}
}
