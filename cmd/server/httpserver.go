package main

import (
	"net"
	"net/http"
	"time"

	"golang.org/x/net/netutil"
)

// The HTTP server's limits. A connection must send its request headers within
// readHeaderTimeout and its whole request within readTimeout; net/http clears
// the read deadline once the body is read, so neither ends a long tool call.
// A keep-alive connection is closed after idleTimeout without a request. There
// is no write timeout: a tool call may run for tools.MaxTimeoutMs. (A legacy
// GET /mcp stream, which would have no end, is disabled: it answers 405.)
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	idleTimeout       = 120 * time.Second
	maxHeaderBytes    = 64 << 10
)

// httpLimits are the time and size limits newHTTPServer sets. Tests shorten
// them; the server runs with defaultHTTPLimits.
type httpLimits struct {
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	IdleTimeout       time.Duration
	MaxHeaderBytes    int
}

// defaultHTTPLimits are the limits the server runs with.
var defaultHTTPLimits = httpLimits{
	ReadHeaderTimeout: readHeaderTimeout,
	ReadTimeout:       readTimeout,
	IdleTimeout:       idleTimeout,
	MaxHeaderBytes:    maxHeaderBytes,
}

// newHTTPServer builds the HTTP server for handler on addr with limits, and
// no write timeout.
func newHTTPServer(addr string, handler http.Handler, limits httpLimits) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: limits.ReadHeaderTimeout,
		ReadTimeout:       limits.ReadTimeout,
		IdleTimeout:       limits.IdleTimeout,
		MaxHeaderBytes:    limits.MaxHeaderBytes,
	}
}

// listen opens a TCP listener on addr. With maxConns above 0 it holds at most
// maxConns connections at once: the next connection waits in the kernel's
// accept queue until one closes. 0 means no cap.
func listen(addr string, maxConns int) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if maxConns > 0 {
		ln = netutil.LimitListener(ln, maxConns)
	}
	return ln, nil
}
