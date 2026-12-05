//go:build integration

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
)

// testLimits are short limits, so the tests can watch each one end a
// connection. The read timeout is well above the header and idle timeouts:
// net/http falls back to ReadTimeout when either is 0, so a close well before
// the read timeout shows the named limit made it.
var testLimits = httpLimits{
	ReadHeaderTimeout: 300 * time.Millisecond,
	ReadTimeout:       1500 * time.Millisecond,
	IdleTimeout:       400 * time.Millisecond,
	MaxHeaderBytes:    maxHeaderBytes,
}

// beforeReadTimeout is the latest a close made by the header or idle timeout
// d may come: halfway between d and the read timeout.
func beforeReadTimeout(d time.Duration) time.Duration {
	return (d + testLimits.ReadTimeout) / 2
}

// serveLimited serves handler on a new 127.0.0.1 listener from listen,
// capped at maxConns connections, through newHTTPServer with limits, and
// returns the listener's address. The server is closed when the test ends.
func serveLimited(t *testing.T, handler http.Handler, limits httpLimits, maxConns int) string {
	t.Helper()
	ln, err := listen("127.0.0.1:0", maxConns)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := newHTTPServer(ln.Addr().String(), handler, limits)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
	})
	return ln.Addr().String()
}

// dial opens a TCP connection to addr, closed when the test ends.
func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// waitClosed reads from conn, discarding what it reads, until the server
// closes it, and returns how long that took. It fails the test if conn is
// still open after within.
func waitClosed(t *testing.T, conn net.Conn, within time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	conn.SetReadDeadline(start.Add(within))
	_, err := io.Copy(io.Discard, conn)
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Fatalf("connection still open after %s", within)
	}
	return time.Since(start)
}

// assertOpen reads from conn for d and fails the test if the server closes it
// in that time. Data the server sends is discarded.
func assertOpen(t *testing.T, r io.Reader, conn net.Conn, d time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(d))
	_, err := io.Copy(io.Discard, r)
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("connection closed within %s (read error %v)", d, err)
	}
	conn.SetReadDeadline(time.Time{})
}

// limitsHandler is the server's handler with the default configuration and
// one tool, "slow", that sleeps for sleep and counts its calls in calls.
func limitsHandler(t *testing.T, sleep time.Duration, calls *atomic.Int32) http.Handler {
	t.Helper()
	cfg := config.LoadWithDefaults()
	mcpServer := server.NewMCPServer("limits-test", "1.0.0", server.WithToolCapabilities(true))
	mcpServer.AddTool(mcp.NewTool("slow"), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		calls.Add(1)
		select {
		case <-time.After(sleep):
			return mcp.NewToolResultText("done"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	return newHTTPHandler(t.Context(), cfg, mcpServer, shutdown.NewRequestTracker(), nil)
}

// slowCallBody is a sessionless 2026-07-28 tools/call request for "slow".
const slowCallBody = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow","arguments":{},` +
	`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
	`"io.modelcontextprotocol/clientInfo":{"name":"limits-test","version":"1.0.0"},` +
	`"io.modelcontextprotocol/clientCapabilities":{}}}}`

// slowCallHead is the request line and headers of a POST of slowCallBody,
// ending with the blank line.
func slowCallHead(addr string) string {
	return "POST /mcp HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Content-Type: application/json\r\n" +
		"Accept: application/json, text/event-stream\r\n" +
		"MCP-Protocol-Version: 2026-07-28\r\n" +
		"Mcp-Method: tools/call\r\n" +
		"Mcp-Name: slow\r\n" +
		fmt.Sprintf("Content-Length: %d\r\n", len(slowCallBody)) +
		"\r\n"
}

// TestHTTPServerLimits checks each limit newHTTPServer sets on a real
// listener with shortened limits, and that none of them ends a long tool call
// or a stream. The listener is capped at the default maxConnections, as the
// server's is.
func TestHTTPServerLimits(t *testing.T) {
	t.Run("partial header", func(t *testing.T) {
		var calls atomic.Int32
		addr := serveLimited(t, limitsHandler(t, 0, &calls), testLimits, config.DefaultMaxConnections)
		conn := dial(t, addr)
		if _, err := io.WriteString(conn, "POST /mcp HTTP/1.1\r\nHost: 127.0.0.1\r\nX-A: "); err != nil {
			t.Fatal(err)
		}
		elapsed := waitClosed(t, conn, 10*testLimits.ReadTimeout)
		if elapsed < testLimits.ReadHeaderTimeout/2 {
			t.Errorf("closed after %s, before the header timeout %s", elapsed, testLimits.ReadHeaderTimeout)
		}
		if limit := beforeReadTimeout(testLimits.ReadHeaderTimeout); elapsed > limit {
			t.Errorf("closed after %s, past %s: the read timeout %s closed it, not the header timeout", elapsed, limit, testLimits.ReadTimeout)
		}
	})

	t.Run("stalled body", func(t *testing.T) {
		var calls atomic.Int32
		addr := serveLimited(t, limitsHandler(t, 0, &calls), testLimits, config.DefaultMaxConnections)
		conn := dial(t, addr)
		half := slowCallBody[:len(slowCallBody)/2]
		if _, err := io.WriteString(conn, slowCallHead(addr)+half); err != nil {
			t.Fatal(err)
		}
		elapsed := waitClosed(t, conn, 10*testLimits.ReadTimeout)
		if elapsed < testLimits.ReadTimeout/2 {
			t.Errorf("ended after %s, before the read timeout %s", elapsed, testLimits.ReadTimeout)
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("the tool handler ran %d times for a request whose body never arrived", n)
		}
	})

	t.Run("long call", func(t *testing.T) {
		var calls atomic.Int32
		sleep := 3 * testLimits.ReadTimeout
		addr := serveLimited(t, limitsHandler(t, sleep, &calls), testLimits, config.DefaultMaxConnections)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/mcp", strings.NewReader(slowCallBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", "slow")
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("tools/call: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading the result after %s: %v", time.Since(start), err)
		}
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"done"`) {
			t.Errorf("status = %d, body = %s; want 200 and the tool's result", resp.StatusCode, body)
		}
		if elapsed := time.Since(start); elapsed < sleep {
			t.Errorf("answered after %s, before the tool's %s", elapsed, sleep)
		}
	})

	t.Run("stream", func(t *testing.T) {
		var calls atomic.Int32
		addr := serveLimited(t, limitsHandler(t, 0, &calls), testLimits, config.DefaultMaxConnections)
		conn := dial(t, addr)
		// A legacy client's standalone GET stream.
		if _, err := io.WriteString(conn, "GET /mcp HTTP/1.1\r\nHost: "+addr+"\r\nAccept: text/event-stream\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("reading the stream's response: %v", err)
		}
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			t.Fatalf("GET /mcp: status = %d, Content-Type = %q; want a 200 event stream", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		assertOpen(t, resp.Body, conn, 2*(testLimits.ReadTimeout+testLimits.IdleTimeout))
	})

	t.Run("idle", func(t *testing.T) {
		var calls atomic.Int32
		addr := serveLimited(t, limitsHandler(t, 0, &calls), testLimits, config.DefaultMaxConnections)
		conn := dial(t, addr)
		if _, err := io.WriteString(conn, "GET /health HTTP/1.1\r\nHost: "+addr+"\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("GET /health: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Close {
			t.Fatalf("GET /health: status = %d, close = %v; want 200 on a kept-alive connection", resp.StatusCode, resp.Close)
		}
		elapsed := waitClosed(t, conn, 10*testLimits.ReadTimeout)
		if elapsed < testLimits.IdleTimeout/2 {
			t.Errorf("idle connection closed after %s, before the idle timeout %s", elapsed, testLimits.IdleTimeout)
		}
		if limit := beforeReadTimeout(testLimits.IdleTimeout); elapsed > limit {
			t.Errorf("idle connection closed after %s, past %s: the read timeout %s closed it, not the idle timeout", elapsed, limit, testLimits.ReadTimeout)
		}
	})

	t.Run("large header", func(t *testing.T) {
		var calls atomic.Int32
		addr := serveLimited(t, limitsHandler(t, 0, &calls), testLimits, config.DefaultMaxConnections)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Large", strings.Repeat("a", 128<<10))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /health with a 128 KiB header: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Errorf("status = %d, want 431", resp.StatusCode)
		}
	})
}

// TestConnectionLimit checks that the listener listen returns holds at most
// its cap of connections, that a cap of 0 holds any number, and that graceful
// shutdown is not held up by a full cap.
func TestConnectionLimit(t *testing.T) {
	// health sends GET /health on conn and returns the reader its response
	// arrives on.
	health := func(t *testing.T, conn net.Conn, addr string) *bufio.Reader {
		t.Helper()
		if _, err := io.WriteString(conn, "GET /health HTTP/1.1\r\nHost: "+addr+"\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		return bufio.NewReader(conn)
	}
	// statusWithin reads one response from br, waiting at most d.
	statusWithin := func(conn net.Conn, br *bufio.Reader, d time.Duration) (int, error) {
		conn.SetReadDeadline(time.Now().Add(d))
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}

	t.Run("cap of 2", func(t *testing.T) {
		var calls atomic.Int32
		addr := serveLimited(t, limitsHandler(t, 0, &calls), defaultHTTPLimits, 2)
		held := dial(t, addr)
		dial(t, addr)

		third := dial(t, addr)
		br := health(t, third, addr)
		if status, err := statusWithin(third, br, 500*time.Millisecond); err == nil {
			t.Fatalf("third connection answered %d while the cap was full", status)
		} else if ne, ok := errors.AsType[net.Error](err); !ok || !ne.Timeout() {
			t.Fatalf("third connection: %v, want no answer", err)
		}

		held.Close()
		status, err := statusWithin(third, br, 5*time.Second)
		if err != nil || status != http.StatusOK {
			t.Fatalf("after one held connection closed: status = %d, err = %v; want 200", status, err)
		}
	})

	t.Run("no cap", func(t *testing.T) {
		var calls atomic.Int32
		addr := serveLimited(t, limitsHandler(t, 0, &calls), defaultHTTPLimits, 0)
		for range 10 {
			dial(t, addr)
		}
		conn := dial(t, addr)
		br := health(t, conn, addr)
		if status, err := statusWithin(conn, br, 2*time.Second); err != nil || status != http.StatusOK {
			t.Fatalf("eleventh connection: status = %d, err = %v; want 200 at once", status, err)
		}
	})

	t.Run("shutdown at the cap", func(t *testing.T) {
		var calls atomic.Int32
		const maxConns = 2
		ln, err := listen("127.0.0.1:0", maxConns)
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		srv := newHTTPServer(addr, limitsHandler(t, 0, &calls), defaultHTTPLimits)
		served := make(chan error, 1)
		go func() { served <- srv.Serve(ln) }()
		t.Cleanup(func() { srv.Close() })

		// Every slot is held by a connection that never completes a header.
		for range maxConns {
			conn := dial(t, addr)
			if _, err := io.WriteString(conn, "GET /health HTTP/1.1\r\nX-A: "); err != nil {
				t.Fatal(err)
			}
		}
		// One more waits to be accepted: its request gets no answer.
		waiting := dial(t, addr)
		br := health(t, waiting, addr)
		if status, err := statusWithin(waiting, br, 500*time.Millisecond); err == nil {
			t.Fatalf("a connection past the cap answered %d", status)
		} else if ne, ok := errors.AsType[net.Error](err); !ok || !ne.Timeout() {
			t.Fatalf("a connection past the cap: %v, want no answer", err)
		}

		cfg := shutdown.DefaultConfig().
			WithDrainTimeout(time.Second).
			WithPhaseTimeout(time.Second).
			WithTotalTimeout(3 * time.Second)
		coord := shutdown.NewCoordinator(cfg, srv, nil, nil, shutdown.NewRequestTracker())

		start := time.Now()
		// The drain times out, since the held connections never finish a
		// request; the coordinator goes on and returns.
		coord.Shutdown(context.Background())
		if elapsed := time.Since(start); elapsed > cfg.TotalTimeout+time.Second {
			t.Errorf("shutdown took %s, want at most the total timeout %s", elapsed, cfg.TotalTimeout)
		}
		select {
		case err := <-served:
			if !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("Serve = %v, want ErrServerClosed", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after shutdown")
		}
	})
}
