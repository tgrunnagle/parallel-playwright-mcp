package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Policy decides where the proxy may connect. The tools package's URLPolicy
// implements it.
type Policy interface {
	// ConnectAddrs returns the addresses a connection to host on port may
	// use. It looks a name up once. It returns an error wrapping ErrPrivate
	// when any address is private, and one wrapping ErrUnresolved when the
	// lookup fails or finds no such name.
	ConnectAddrs(ctx context.Context, host string, port int) ([]netip.Addr, error)
	// DialControl is the dialer's Control function: it refuses a private
	// address, with an error wrapping ErrPrivate, before the connection is
	// made.
	DialControl(network, address string, c syscall.RawConn) error
	// UpstreamProxy returns the upstream proxy a connection to target goes
	// through, or nil to connect directly. It returns an error wrapping
	// ErrUpstreamNotAllowed when the environment would send it through a
	// proxy the policy does not allow.
	UpstreamProxy(target *url.URL) (*url.URL, error)
}

// Timing of the proxy's connections.
const (
	// headerTimeout bounds reading a request's header. A client that sends
	// no complete header in time is dropped.
	headerTimeout = 10 * time.Second
	// dialTimeout bounds connecting to a target or an upstream proxy.
	dialTimeout = 30 * time.Second
	// idleTimeout bounds how long a kept-alive browser connection waits
	// for its next request.
	idleTimeout = 2 * time.Minute
)

// Proxy is the filtering proxy. Each browser session gets its own listener
// (Listen), and every browser launch gets the sink (ListenSink), so a
// context without a session listener reaches nothing.
type Proxy struct {
	policy        Policy
	headerTimeout time.Duration
	dialTimeout   time.Duration
	// upstreamRoots verifies an https upstream proxy's certificate; nil
	// means the system's roots.
	upstreamRoots *x509.CertPool
	transport     *http.Transport
	forwarder     *httputil.ReverseProxy

	mu        sync.Mutex
	listeners map[*Listener]struct{}
	closed    bool
}

// New returns a proxy that connects where policy allows.
func New(policy Policy) *Proxy {
	p := &Proxy{
		policy:        policy,
		headerTimeout: headerTimeout,
		dialTimeout:   dialTimeout,
		listeners:     make(map[*Listener]struct{}),
	}
	// Each plain request gets its own connection, dialed by the handler
	// before the transport runs, so every connection to a target pays for
	// exactly one lookup and goes to an address that lookup allowed.
	p.transport = &http.Transport{
		Proxy:               predialedProxy,
		DialContext:         predialed,
		DisableKeepAlives:   true,
		DisableCompression:  true,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	p.forwarder = &httputil.ReverseProxy{
		Rewrite:      rewrite,
		Transport:    p.transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { hangUp(w) },
		ErrorLog:     log.New(io.Discard, "", 0),
	}
	return p
}

// Listen opens a session listener on 127.0.0.1 and an ephemeral port. rec is
// told of every connection it refuses or cannot make.
func (p *Proxy) Listen(rec Recorder) (*Listener, error) {
	return p.listen(rec, false)
}

// ListenSink opens the sink listener, which refuses every request.
func (p *Proxy) ListenSink() (*Listener, error) {
	return p.listen(nil, true)
}

// Close closes every listener and its connections.
func (p *Proxy) Close() error {
	p.mu.Lock()
	p.closed = true
	listeners := make([]*Listener, 0, len(p.listeners))
	for l := range p.listeners {
		listeners = append(listeners, l)
	}
	p.mu.Unlock()
	for _, l := range listeners {
		l.Close()
	}
	return nil
}

func (p *Proxy) listen(rec Recorder, sink bool) (*Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("open proxy listener: %w", err)
	}
	l := &Listener{
		proxy:   p,
		rec:     rec,
		sink:    sink,
		ln:      ln,
		port:    ln.Addr().(*net.TCPAddr).Port,
		tunnels: make(map[net.Conn]struct{}),
	}
	l.srv = &http.Server{
		Handler:           l,
		ReadHeaderTimeout: p.headerTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		ln.Close()
		return nil, errors.New("open proxy listener: the proxy is closed")
	}
	p.listeners[l] = struct{}{}
	p.mu.Unlock()
	go l.srv.Serve(ln)
	return l, nil
}

// ownListener reports whether a connection to addr on port reaches one of
// the proxy's listeners, which are on loopback.
func (p *Proxy) ownListener(addr netip.Addr, port int) bool {
	addr = addr.Unmap()
	if !addr.IsLoopback() && !addr.IsUnspecified() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for l := range p.listeners {
		if l.port == port {
			return true
		}
	}
	return false
}

func (p *Proxy) forget(l *Listener) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.listeners, l)
}

// Listener is one of the proxy's listeners.
type Listener struct {
	proxy *Proxy
	rec   Recorder
	sink  bool
	ln    net.Listener
	port  int
	srv   *http.Server

	mu      sync.Mutex
	tunnels map[net.Conn]struct{}
	closed  bool
	once    sync.Once
}

// Addr returns the listener's address, 127.0.0.1:<port>.
func (l *Listener) Addr() string {
	return l.ln.Addr().String()
}

// URL returns the listener as a proxy server URL, http://127.0.0.1:<port>.
func (l *Listener) URL() string {
	return "http://" + l.Addr()
}

// Close closes the listener and every connection it holds, open tunnels
// included. It does not wait for their handlers to return. Once it returns,
// a dial to the listener's address is refused.
func (l *Listener) Close() error {
	l.once.Do(func() {
		l.proxy.forget(l)
		// The socket is closed here too: srv.Close closes only the
		// listeners Serve has started tracking, and Serve runs in its own
		// goroutine, which may not have started yet.
		l.ln.Close()
		l.srv.Close()
		l.mu.Lock()
		l.closed = true
		for c := range l.tunnels {
			c.Close()
		}
		l.tunnels = nil
		l.mu.Unlock()
	})
	return nil
}

// track registers the two ends of a tunnel so Close can close them. It
// reports false once the listener is closed.
func (l *Listener) track(conns ...net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	for _, c := range conns {
		l.tunnels[c] = struct{}{}
	}
	return true
}

func (l *Listener) untrack(conns ...net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range conns {
		delete(l.tunnels, c)
	}
}

// target is where a request asks to connect.
type target struct {
	// scheme chooses the upstream proxy: https for a CONNECT tunnel, the
	// URI's scheme for an absolute URI, with ws: read as http, and http
	// otherwise.
	scheme string
	host   string
	port   int
	// hostHeader is the Host the target is sent, for a plain request.
	hostHeader string
}

func (t target) hostPort() string {
	return net.JoinHostPort(t.host, strconv.Itoa(t.port))
}

// targetOf reads where r asks to connect: a CONNECT's authority, an absolute
// URI's host and port, or, for an origin-form request such as WebKit's
// WebSocket upgrade on Windows, its Host. An absolute ws: URI, which WebKit
// sends for a WebSocket upgrade on Linux, is a plain http target; wss: is
// not proxied, since a browser tunnels it with CONNECT.
func targetOf(r *http.Request) (target, error) {
	if r.Method == http.MethodConnect {
		host, port, err := net.SplitHostPort(r.Host)
		if err != nil {
			return target{}, fmt.Errorf("CONNECT target %q is not host:port", r.Host)
		}
		return newTarget("https", host, port, r.Host)
	}
	if r.URL.Host != "" {
		scheme := r.URL.Scheme
		if scheme == "ws" {
			scheme = "http"
		}
		defaultPort := map[string]string{"http": "80", "https": "443"}[scheme]
		if defaultPort == "" {
			return target{}, fmt.Errorf("scheme %q is not proxied", scheme)
		}
		port := r.URL.Port()
		if port == "" {
			port = defaultPort
		}
		return newTarget(scheme, r.URL.Hostname(), port, r.URL.Host)
	}
	if r.Host == "" {
		return target{}, errors.New("request has no host")
	}
	u := &url.URL{Host: r.Host}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	return newTarget("http", u.Hostname(), port, r.Host)
}

func newTarget(scheme, host, port, hostHeader string) (target, error) {
	if host == "" {
		return target{}, errors.New("request has no host")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return target{}, fmt.Errorf("port %q is outside 1 to 65535", port)
	}
	return target{scheme: scheme, host: host, port: n, hostHeader: hostHeader}, nil
}

// route is how the proxy reaches a target: directly, to one of addrs, or
// through upstream.
type route struct {
	addrs    []netip.Addr
	upstream *url.URL
}

// route asks the policy how to reach t. The environment proxy is checked
// first, so a connection it would carry while the policy allows none is
// refused before any lookup. Through an allowed upstream, the target is
// still looked up and judged, and a name the lookup does not find is refused,
// since the upstream may resolve it to a private address.
func (p *Proxy) route(ctx context.Context, t target) (route, error) {
	upstream, err := p.policy.UpstreamProxy(&url.URL{Scheme: t.scheme, Host: t.hostPort()})
	if err != nil {
		return route{}, err
	}
	addrs, err := p.policy.ConnectAddrs(ctx, t.host, t.port)
	if err != nil {
		return route{}, err
	}
	if upstream != nil {
		return route{upstream: upstream}, nil
	}
	if len(addrs) == 0 {
		return route{}, fmt.Errorf("%w: no address for %s", ErrUnresolved, t.host)
	}
	return route{addrs: addrs}, nil
}

// dial connects to t by rt: to the upstream proxy, or to the first of rt's
// addresses that answers. A target that is one of the proxy's own listeners
// is refused, whatever the address test says, with no connection made.
func (p *Proxy) dial(ctx context.Context, t target, rt route) (net.Conn, error) {
	if rt.upstream != nil {
		conn, err := p.dialUpstream(ctx, rt.upstream)
		if err != nil {
			return nil, &ConnectError{Target: t.hostPort(), Upstream: true, Err: err}
		}
		return conn, nil
	}
	for _, addr := range rt.addrs {
		if p.ownListener(addr, t.port) {
			return nil, fmt.Errorf("%w: %s is the proxy's own listener", ErrPrivate, t.hostPort())
		}
	}
	dialer := &net.Dialer{Timeout: p.dialTimeout, Control: p.policy.DialControl}
	var lastErr error
	for _, addr := range rt.addrs {
		conn, err := dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(addr, uint16(t.port)).String())
		if err == nil {
			return conn, nil
		}
		if errors.Is(err, ErrPrivate) {
			return nil, err
		}
		lastErr = err
	}
	return nil, &ConnectError{Target: t.hostPort(), Err: lastErr}
}

// dialUpstream connects to the upstream proxy u, over TLS for an https one.
// Its address is not judged: the operator who allowed it trusts it.
func (p *Proxy) dialUpstream(ctx context.Context, u *url.URL) (net.Conn, error) {
	port := u.Port()
	switch {
	case port != "":
	case u.Scheme == "http":
		port = "80"
	case u.Scheme == "https":
		port = "443"
	default:
		return nil, fmt.Errorf("upstream proxy scheme %q is not supported", u.Scheme)
	}
	dialer := &net.Dialer{Timeout: p.dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return conn, nil
	}
	tlsConn := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), RootCAs: p.upstreamRoots})
	hsCtx, cancel := context.WithTimeout(ctx, p.dialTimeout)
	defer cancel()
	if err := tlsConn.HandshakeContext(hsCtx); err != nil {
		conn.Close()
		return nil, err
	}
	return tlsConn, nil
}

// proxyAuthorization returns the Proxy-Authorization value for u's user
// info, or "".
func proxyAuthorization(u *url.URL) string {
	if u.User == nil {
		return ""
	}
	password, _ := u.User.Password()
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+password))
}

// connectThrough asks the upstream proxy on conn for a tunnel to hostPort.
func (p *Proxy) connectThrough(conn net.Conn, upstream *url.URL, hostPort string) (net.Conn, error) {
	conn.SetDeadline(time.Now().Add(p.dialTimeout))
	defer conn.SetDeadline(time.Time{})
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: hostPort},
		Host:   hostPort,
		Header: make(http.Header),
	}
	if auth := proxyAuthorization(upstream); auth != "" {
		req.Header.Set("Proxy-Authorization", auth)
	}
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the upstream proxy answered %s", resp.Status)
	}
	return &bufferedConn{Conn: conn, r: br}, nil
}

// bufferedConn reads through r, which may hold bytes read past a response.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// ServeHTTP judges and serves one request.
func (l *Listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	connect := r.Method == http.MethodConnect
	if l.sink {
		refuse(w, connect, http.StatusForbidden)
		return
	}
	t, err := targetOf(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rt, err := l.proxy.route(r.Context(), t)
	if err == nil {
		var conn net.Conn
		conn, err = l.proxy.dial(r.Context(), t, rt)
		if err == nil {
			switch {
			case connect:
				l.tunnel(w, t, rt, conn)
			case isUpgrade(r):
				l.upgrade(w, r, t, rt, conn)
			default:
				l.forward(w, r, t, rt, conn)
			}
			return
		}
	}
	if r.Context().Err() != nil {
		// The browser dropped the connection while the proxy looked the
		// target up or dialed it, so the error is the cancellation, not a
		// judgement of the target: nothing is recorded.
		hangUp(w)
		return
	}
	reason := ReasonOf(err)
	if l.rec != nil {
		l.rec.Refused(r.Method, t.host, t.port, reason, err)
	}
	status := http.StatusForbidden
	if reason == ReasonConnect {
		status = http.StatusBadGateway
	}
	refuse(w, connect, status)
}

// refuse answers a CONNECT with status and closes a plain request's
// connection unanswered: the browser then fails the request, as it would a
// connection it could not make.
func refuse(w http.ResponseWriter, connect bool, status int) {
	if connect {
		w.Header().Set("Connection", "close")
		http.Error(w, http.StatusText(status), status)
		return
	}
	hangUp(w)
}

// hangUp closes the request's connection without an answer.
func hangUp(w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	conn.Close()
}

// isUpgrade reports whether r asks to switch protocols, as a WebSocket
// handshake does.
func isUpgrade(r *http.Request) bool {
	return r.Header.Get("Upgrade") != "" && httpHeaderHasToken(r.Header, "Connection", "upgrade")
}

func httpHeaderHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// tunnel answers a CONNECT whose connection conn is made, and carries bytes
// both ways as splice does. The tunnel is never read by the proxy and has no
// idle timeout.
func (l *Listener) tunnel(w http.ResponseWriter, t target, rt route, conn net.Conn) {
	if rt.upstream != nil {
		tunneled, err := l.proxy.connectThrough(conn, rt.upstream, t.hostPort())
		if err != nil {
			conn.Close()
			err = &ConnectError{Target: t.hostPort(), Upstream: true, Err: err}
			if l.rec != nil {
				l.rec.Refused(http.MethodConnect, t.host, t.port, ReasonConnect, err)
			}
			refuse(w, true, http.StatusBadGateway)
			return
		}
		conn = tunneled
	}
	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		conn.Close()
		return
	}
	client.SetDeadline(time.Time{})
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		client.Close()
		conn.Close()
		return
	}
	l.splice(client, buf.Reader, conn)
}

// upgrade sends an upgrade request, such as a WebSocket handshake, to the
// target on conn and then carries bytes both ways, the target's answer
// included.
func (l *Listener) upgrade(w http.ResponseWriter, r *http.Request, t target, rt route, conn net.Conn) {
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authorization")
	out.Host = t.hostHeader
	var err error
	if rt.upstream != nil {
		out.URL = &url.URL{Scheme: "http", Host: t.hostHeader, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
		if auth := proxyAuthorization(rt.upstream); auth != "" {
			out.Header.Set("Proxy-Authorization", auth)
		}
		err = out.WriteProxy(conn)
	} else {
		out.URL = &url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
		err = out.Write(conn)
	}
	if err != nil {
		conn.Close()
		hangUp(w)
		return
	}
	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		conn.Close()
		return
	}
	client.SetDeadline(time.Time{})
	l.splice(client, buf.Reader, conn)
}

// splice copies bytes between the browser's connection and the remote end,
// the target or the upstream proxy, until both directions end, or the
// listener closes. When the browser's side ends, the remote connection is
// closed outright rather than half-closed: browsers do not half-close a
// proxied connection, and a remote end that stays silent would otherwise
// hold the tunnel open until the session ends. When the remote side ends
// first, the browser's connection is half-closed so it still reads every
// byte sent before.
func (l *Listener) splice(client net.Conn, fromClient io.Reader, remote net.Conn) {
	defer client.Close()
	defer remote.Close()
	if !l.track(client, remote) {
		return
	}
	defer l.untrack(client, remote)
	done := make(chan struct{}, 2)
	go func() {
		io.Copy(remote, fromClient)
		remote.Close()
		done <- struct{}{}
	}()
	go func() {
		io.Copy(client, remote)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
}

// closeWrite half-closes c when it can, and closes it otherwise.
func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		return
	}
	c.Close()
}

// planKey carries a forwarded request's predialed connection to the
// transport.
type planKey struct{}

// plan is a forwarded request's target, route, and predialed connection.
type plan struct {
	target target
	route  route
	mu     sync.Mutex
	conn   net.Conn
}

// take returns the predialed connection once.
func (pl *plan) take() net.Conn {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	c := pl.conn
	pl.conn = nil
	return c
}

// forward sends a plain request on conn and copies the answer back. The
// request keeps its headers, less the hop-by-hop ones, with no Via or
// X-Forwarded-For added, and a Host matching the target.
func (l *Listener) forward(w http.ResponseWriter, r *http.Request, t target, rt route, conn net.Conn) {
	pl := &plan{target: t, route: rt, conn: conn}
	defer func() {
		if c := pl.take(); c != nil {
			c.Close()
		}
	}()
	l.proxy.forwarder.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), planKey{}, pl)))
}

// rewrite builds the outgoing request: the target as an absolute URL, and
// the Host it was asked for.
func rewrite(pr *httputil.ProxyRequest) {
	pl := pr.In.Context().Value(planKey{}).(*plan)
	scheme := pl.target.scheme
	if scheme != "https" {
		scheme = "http"
	}
	pr.Out.URL = &url.URL{
		Scheme:   scheme,
		Host:     pl.target.hostHeader,
		Path:     pr.In.URL.Path,
		RawPath:  pr.In.URL.RawPath,
		RawQuery: pr.In.URL.RawQuery,
	}
	pr.Out.Host = pl.target.hostHeader
	pr.Out.Header.Del("Proxy-Connection")
	pr.Out.Header.Del("Proxy-Authorization")
}

// predialedProxy sends a forwarded request through the upstream proxy its
// route names, if any. The predialed connection to an https proxy has
// already done its TLS handshake, so the transport is told plain http.
func predialedProxy(r *http.Request) (*url.URL, error) {
	pl, ok := r.Context().Value(planKey{}).(*plan)
	if !ok {
		return nil, errors.New("no route for the request")
	}
	if pl.route.upstream == nil {
		return nil, nil
	}
	u := *pl.route.upstream
	u.Scheme = "http"
	return &u, nil
}

// predialed hands the transport the connection the handler made.
func predialed(ctx context.Context, _, _ string) (net.Conn, error) {
	pl, ok := ctx.Value(planKey{}).(*plan)
	if !ok {
		return nil, errors.New("no route for the request")
	}
	if c := pl.take(); c != nil {
		return c, nil
	}
	return nil, errors.New("the request's connection was already used")
}
