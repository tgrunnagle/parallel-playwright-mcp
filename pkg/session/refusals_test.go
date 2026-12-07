package session

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
)

// navRequest is a mockRequest that says whether it is a navigation.
type navRequest struct {
	*mockRequest
	navigation bool
}

func (r *navRequest) IsNavigationRequest() bool { return r.navigation }

// subFrame is a mockFrame with a parent frame, nil for a main frame.
type subFrame struct {
	*mockFrame
	parent playwright.Frame
}

func (f *subFrame) ParentFrame() playwright.Frame { return f.parent }

// loggedEntries waits until buffer holds n entries and returns them.
func loggedEntries(t *testing.T, buffer *NetworkLogBuffer, n int) []NetworkLogEntry {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for buffer.Len() < n {
		if time.Now().After(deadline) {
			t.Fatalf("network log has %d entries, want %d", buffer.Len(), n)
		}
		time.Sleep(time.Millisecond)
	}
	return buffer.Entries(0)
}

// TestRequestFailedReadsRefusalRecord checks how a failed request reads the
// session's refusal record: a target refused within the last 5 seconds is
// logged blocked and, for a main-frame navigation, recorded as a refused
// navigation; an unreachable target is logged failed but its navigation is
// recorded with the reason to report; anything else is an ordinary failure.
func TestRequestFailedReadsRefusalRecord(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	setup := func(t *testing.T) (*refusalRecord, *time.Time, *NetworkLogBuffer, *mockNetworkPage, *BrowserSession) {
		t.Helper()
		now := t0
		record := newRefusalRecord("sess-test", nil, true)
		record.now = func() time.Time { return now }
		buffer := NewNetworkLogBuffer(10)
		buffer.refusals = record
		page := &mockNetworkPage{}
		SetupNetworkLogging(page, buffer)
		return record, &now, buffer, page, &BrowserSession{refusals: record}
	}
	request := func(page playwright.Page, rawURL string, navigation bool, parent playwright.Frame) *navRequest {
		return &navRequest{
			mockRequest: &mockRequest{method: "GET", url: rawURL, resourceType: "document", frame: &subFrame{mockFrame: &mockFrame{page: page}, parent: parent}},
			navigation:  navigation,
		}
	}

	for _, tc := range []struct {
		name        string
		host        string
		port        int
		reason      egress.Reason
		after       time.Duration
		url         string
		wantBlocked bool
		wantRefusal egress.Reason
	}{
		{name: "private target", host: "127.0.0.1", port: 8080, reason: egress.ReasonPrivate, after: time.Second, url: "http://127.0.0.1:8080/", wantBlocked: true, wantRefusal: egress.ReasonPrivate},
		{name: "unresolved name, default port, any case", host: "missing.test", port: 80, reason: egress.ReasonUnresolved, after: time.Second, url: "http://Missing.TEST/page", wantBlocked: true, wantRefusal: egress.ReasonUnresolved},
		{name: "upstream refused, https", host: "example.com", port: 443, reason: egress.ReasonUpstream, after: time.Second, url: "https://example.com/", wantBlocked: true, wantRefusal: egress.ReasonUpstream},
		{name: "IPv6 literal", host: "::1", port: 9000, reason: egress.ReasonPrivate, after: time.Second, url: "http://[::1]:9000/", wantBlocked: true, wantRefusal: egress.ReasonPrivate},
		{name: "record older than 5 seconds", host: "127.0.0.1", port: 8080, reason: egress.ReasonPrivate, after: 5 * time.Second, url: "http://127.0.0.1:8080/"},
		{name: "no record for the port", host: "127.0.0.1", port: 8080, reason: egress.ReasonPrivate, after: time.Second, url: "http://127.0.0.1:8081/"},
		{name: "no record for the host", host: "127.0.0.1", port: 80, reason: egress.ReasonPrivate, after: time.Second, url: "http://127.0.0.2/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record, now, buffer, page, sess := setup(t)
			record.Refused("GET", tc.host, tc.port, tc.reason, errors.New("refused"))
			*now = now.Add(tc.after)
			page.simulateRequestFailed(request(page, tc.url, true, nil))
			entries := loggedEntries(t, buffer, 1)
			if entries[0].Blocked != tc.wantBlocked {
				t.Errorf("entry blocked = %v, want %v", entries[0].Blocked, tc.wantBlocked)
			}
			if got, _ := sess.TakeRefusedNavigation(page); got != tc.wantRefusal {
				t.Errorf("TakeRefusedNavigation = %v, want %v", got, tc.wantRefusal)
			}
			if got, _ := sess.TakeRefusedNavigation(page); got != egress.ReasonNone {
				t.Errorf("second TakeRefusedNavigation = %v, want egress.ReasonNone", got)
			}
		})
	}

	t.Run("unreachable target", func(t *testing.T) {
		record, _, buffer, page, sess := setup(t)
		cause := &egress.ConnectError{Target: "127.0.0.1:9999", Err: errors.New("connection refused")}
		record.Refused("GET", "127.0.0.1", 9999, egress.ReasonConnect, cause)
		page.simulateRequestFailed(request(page, "http://127.0.0.1:9999/", true, nil))
		if entries := loggedEntries(t, buffer, 1); entries[0].Blocked {
			t.Error("an unreachable target's entry is blocked, want failed")
		}
		refusal, detail := sess.TakeRefusedNavigation(page)
		if refusal != egress.ReasonConnect || detail != "could not connect to 127.0.0.1:9999: connection refused" {
			t.Errorf("TakeRefusedNavigation = %v, %q; want egress.ReasonConnect and the connect error", refusal, detail)
		}
	})

	t.Run("subresource and subframe are not refused navigations", func(t *testing.T) {
		record, _, buffer, page, sess := setup(t)
		record.Refused("GET", "127.0.0.1", 8080, egress.ReasonPrivate, errors.New("refused"))
		page.simulateRequestFailed(request(page, "http://127.0.0.1:8080/x.png", false, nil))
		page.simulateRequestFailed(request(page, "http://127.0.0.1:8080/frame", true, &mockFrame{page: page}))
		for _, e := range loggedEntries(t, buffer, 2) {
			if !e.Blocked {
				t.Errorf("entry %s not blocked", e.URL)
			}
		}
		if got, _ := sess.TakeRefusedNavigation(page); got != egress.ReasonNone {
			t.Errorf("TakeRefusedNavigation = %v, want egress.ReasonNone", got)
		}
	})

	t.Run("expired records are pruned", func(t *testing.T) {
		record, now, _, _, _ := setup(t)
		record.Refused("GET", "a.test", 80, egress.ReasonPrivate, nil)
		*now = now.Add(refusalWindow)
		record.Refused("GET", "b.test", 80, egress.ReasonPrivate, nil)
		record.mu.Lock()
		defer record.mu.Unlock()
		if _, ok := record.targets["a.test:80"]; ok || len(record.targets) != 1 {
			t.Errorf("targets = %v, want only b.test:80", record.targets)
		}
	})

	t.Run("a session without a listener reports nothing", func(t *testing.T) {
		if got, detail := (&BrowserSession{}).TakeRefusedNavigation(&mockNetworkPage{}); got != egress.ReasonNone || detail != "" {
			t.Errorf("TakeRefusedNavigation = %v, %q; want egress.ReasonNone", got, detail)
		}
	})
}

// TestAwaitRefusedNavigation checks the wait for the commit that ends a
// refused main-frame navigation: it lasts until the page's main frame
// commits the error page (Chromium's, or Firefox's at the failed URL), ctx
// ends, the page leaves, the session closes, or the bound passes, and is
// skipped when nothing awaits a commit, on an engine that commits no error
// page, and for a session without a listener.
//
// Cases that must end before the bound use a bound of minutes, so a slow
// runner cannot fail them; only the bound case uses a short one.
func TestAwaitRefusedNavigation(t *testing.T) {
	const (
		long  = 5 * time.Minute
		short = 50 * time.Millisecond
		// settle is how long a wait must stay blocked to count as waiting.
		// A slow runner can only make the check weaker, never fail it.
		settle = 50 * time.Millisecond
		// prompt bounds a wait that must not wait at all, or a wait's return
		// once released: far below long, far above any scheduling stall.
		prompt     = 10 * time.Second
		refusedURL = "http://127.0.0.1:8080/"
	)
	setup := func(t *testing.T, commitsErrorPage bool, bound time.Duration) (*mockNetworkPage, *BrowserSession) {
		t.Helper()
		record := newRefusalRecord("sess-test", nil, commitsErrorPage)
		record.commitWait = bound
		buffer := NewNetworkLogBuffer(10)
		buffer.refusals = record
		page := &mockNetworkPage{}
		t.Cleanup(SetupNetworkLogging(page, buffer))
		record.Refused("GET", "127.0.0.1", 8080, egress.ReasonPrivate, errors.New("refused"))
		return page, &BrowserSession{refusals: record}
	}
	failNavigation := func(page *mockNetworkPage, rawURL string, parent playwright.Frame) {
		page.simulateRequestFailed(&navRequest{
			mockRequest: &mockRequest{method: "GET", url: rawURL, resourceType: "document", frame: &subFrame{mockFrame: &mockFrame{page: page}, parent: parent}},
			navigation:  true,
		})
	}
	mainFrame := func(page playwright.Page) playwright.Frame {
		return &subFrame{mockFrame: &mockFrame{page: page}}
	}
	// commit simulates page's main frame committing a navigation to url.
	commit := func(page *mockNetworkPage, url string) {
		page.simulateFrameNavigated(&subFrame{mockFrame: &mockFrame{page: page, url: url}})
	}
	// start runs AwaitRefusedNavigation in the background; the channel is
	// closed when it returns.
	start := func(ctx context.Context, sess *BrowserSession, page playwright.Page) chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			sess.AwaitRefusedNavigation(ctx, page)
		}()
		return done
	}
	wantWaiting := func(t *testing.T, done chan struct{}, what string) {
		t.Helper()
		select {
		case <-done:
			t.Fatalf("the wait returned %s, want it still waiting", what)
		case <-time.After(settle):
		}
	}
	wantReturned := func(t *testing.T, done chan struct{}, what string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(prompt):
			t.Fatalf("the wait did not return %s", what)
		}
	}
	// wantNoWait fails unless AwaitRefusedNavigation returns at once.
	wantNoWait := func(t *testing.T, sess *BrowserSession, page playwright.Page, what string) {
		t.Helper()
		wantReturned(t, start(context.Background(), sess, page), what)
	}

	t.Run("Chromium's error page ends the wait; other commits do not", func(t *testing.T) {
		page, sess := setup(t, true, long)
		failNavigation(page, refusedURL, nil)
		done := start(context.Background(), sess, page)
		wantWaiting(t, done, "before any commit")
		page.simulateFrameNavigated(&subFrame{mockFrame: &mockFrame{page: page, url: chromiumErrorPageURL}, parent: mainFrame(page)})
		wantWaiting(t, done, "on a subframe's commit")
		commit(page, "http://127.0.0.1:7000/shown#section")
		wantWaiting(t, done, "on a same-document navigation of the page still shown")
		commit(page, chromiumErrorPageURL)
		wantReturned(t, done, "on the error page's commit")
		wantNoWait(t, sess, page, "after the commit")
	})

	t.Run("Firefox's error page at the failed URL ends the wait", func(t *testing.T) {
		page, sess := setup(t, true, long)
		failNavigation(page, refusedURL+"redirected", nil)
		done := start(context.Background(), sess, page)
		wantWaiting(t, done, "before any commit")
		commit(page, refusedURL+"redirected")
		wantReturned(t, done, "on the error page's commit")
	})

	t.Run("commit before the wait", func(t *testing.T) {
		page, sess := setup(t, true, long)
		failNavigation(page, refusedURL, nil)
		commit(page, chromiumErrorPageURL)
		wantNoWait(t, sess, page, "when the commit came first")
	})

	t.Run("two failures before one commit release both waits", func(t *testing.T) {
		page, sess := setup(t, true, long)
		failNavigation(page, refusedURL+"first", nil)
		first := start(context.Background(), sess, page)
		wantWaiting(t, first, "before any commit")
		failNavigation(page, refusedURL+"second", nil)
		second := start(context.Background(), sess, page)
		// The later failure's error page is the one shown last.
		commit(page, refusedURL+"first")
		wantWaiting(t, second, "on the earlier failure's error page")
		commit(page, refusedURL+"second")
		wantReturned(t, first, "for the first failure")
		wantReturned(t, second, "for the second failure")
	})

	t.Run("no commit: the bound, then no wait, and a late commit is ignored", func(t *testing.T) {
		page, sess := setup(t, true, short)
		failNavigation(page, refusedURL, nil)
		began := time.Now()
		sess.AwaitRefusedNavigation(context.Background(), page)
		if took := time.Since(began); took < short {
			t.Errorf("wait took %v, want at least the bound %v", took, short)
		}
		sess.refusals.mu.Lock()
		marks := len(sess.refusals.uncommitted)
		sess.refusals.mu.Unlock()
		if marks != 0 {
			t.Errorf("%d marks left after the bound, want 0", marks)
		}
		commit(page, chromiumErrorPageURL)
		wantNoWait(t, sess, page, "after the bound and a late commit")
	})

	t.Run("a stale wait at its bound keeps a newer mark", func(t *testing.T) {
		// A wait whose bound passes as its mark is released and replaced
		// (the timer and the release ready at once) must drop only its own
		// mark. The replacement is made directly, since the select picking
		// the timer over the closed mark cannot be forced.
		page, sess := setup(t, true, short)
		failNavigation(page, refusedURL, nil)
		r := sess.refusals
		r.mu.Lock()
		stale := r.uncommitted[page]
		newer := &uncommittedNavigation{failedURL: refusedURL, done: make(chan struct{})}
		r.mu.Unlock()
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.awaitRefusedNavigation(context.Background(), page)
		}()
		// Let the wait read the stale mark, then replace it without
		// releasing the waits on it.
		time.Sleep(short / 5)
		r.mu.Lock()
		if r.uncommitted[page] != stale {
			r.mu.Unlock()
			t.Fatal("the mark changed before the replacement")
		}
		r.uncommitted[page] = newer
		r.mu.Unlock()
		wantReturned(t, done, "at its bound")
		r.mu.Lock()
		kept := r.uncommitted[page] == newer
		r.mu.Unlock()
		if !kept {
			t.Error("the stale wait dropped the newer mark")
		}
	})

	t.Run("ctx ends the wait", func(t *testing.T) {
		page, sess := setup(t, true, long)
		failNavigation(page, refusedURL, nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := start(ctx, sess, page)
		wantWaiting(t, done, "before ctx ended")
		cancel()
		wantReturned(t, done, "when ctx ended")
	})

	t.Run("the page leaving the session ends the wait", func(t *testing.T) {
		page, sess := setup(t, true, long)
		failNavigation(page, refusedURL, nil)
		done := start(context.Background(), sess, page)
		wantWaiting(t, done, "before the page left")
		sess.refusals.forgetPage(page)
		wantReturned(t, done, "when the page left")
	})

	t.Run("the session closing ends the wait and marks nothing after", func(t *testing.T) {
		page, sess := setup(t, true, long)
		failNavigation(page, refusedURL, nil)
		done := start(context.Background(), sess, page)
		wantWaiting(t, done, "before the session closed")
		sess.refusals.close()
		wantReturned(t, done, "when the session closed")
		failNavigation(page, refusedURL, nil)
		wantNoWait(t, sess, page, "after close")
	})

	for _, tc := range []struct {
		name             string
		commitsErrorPage bool
		url              string
		parent           func(playwright.Page) playwright.Frame
	}{
		{name: "engine that commits no error page", url: refusedURL},
		{name: "failure the proxy did not cause", commitsErrorPage: true, url: "http://127.0.0.1:8081/"},
		{name: "subframe navigation", commitsErrorPage: true, url: refusedURL, parent: mainFrame},
	} {
		t.Run("no wait: "+tc.name, func(t *testing.T) {
			page, sess := setup(t, tc.commitsErrorPage, long)
			var parent playwright.Frame
			if tc.parent != nil {
				parent = tc.parent(page)
			}
			failNavigation(page, tc.url, parent)
			wantNoWait(t, sess, page, "with nothing awaiting a commit")
		})
	}

	t.Run("no wait: session without a listener", func(t *testing.T) {
		wantNoWait(t, &BrowserSession{}, &mockNetworkPage{}, "without a listener")
	})
}

// TestFrameNavigatedListener checks that SetupNetworkLogging listens for
// main-frame commits only when the buffer has a refusal record, and that its
// cleanup removes the listener.
func TestFrameNavigatedListener(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal bool
		want    int
	}{
		{name: "with a refusal record", refusal: true, want: 1},
		{name: "without one", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buffer := NewNetworkLogBuffer(10)
			if tc.refusal {
				buffer.refusals = newRefusalRecord("sess-test", nil, true)
			}
			page := &mockNetworkPage{}
			cleanup := SetupNetworkLogging(page, buffer)
			if got := len(page.frameNavigatedHandlers); got != tc.want {
				t.Errorf("framenavigated listeners = %d, want %d", got, tc.want)
			}
			cleanup()
			if got := len(page.frameNavigatedHandlers); got != 0 {
				t.Errorf("framenavigated listeners after cleanup = %d, want 0", got)
			}
		})
	}
}

// portPolicy is an egress.Policy for IP literals that treats the ports in
// private as private network addresses.
type portPolicy struct {
	mu      sync.Mutex
	private map[int]bool
}

func (p *portPolicy) ConnectAddrs(_ context.Context, host string, port int) ([]netip.Addr, error) {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", egress.ErrUnresolved, host)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.private[port] {
		return nil, fmt.Errorf("%w: port %d", egress.ErrPrivate, port)
	}
	return []netip.Addr{addr}, nil
}

func (p *portPolicy) DialControl(string, string, syscall.RawConn) error { return nil }

func (p *portPolicy) UpstreamProxy(*url.URL) (*url.URL, error) { return nil, nil }

// failingEgress is an EgressProxy whose listener cannot be opened.
type failingEgress struct{}

func (failingEgress) Listen(egress.Recorder) (*egress.Listener, error) {
	return nil, errors.New("no ports left")
}

// echoServer starts a TCP server on 127.0.0.1 that echoes what it reads,
// and returns its port.
func echoServer(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// openTunnel opens a CONNECT tunnel through the proxy listener at proxyURL
// to 127.0.0.1:port and checks that it echoes.
func openTunnel(t *testing.T, proxyURL string, port int) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(proxyURL, "http://"), 2*time.Second)
	if err != nil {
		t.Fatalf("dial the session listener: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetDeadline(time.Time{})
	fmt.Fprintf(conn, "CONNECT 127.0.0.1:%d HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", port, port)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT answered %v, %v; want 200", resp, err)
	}
	fmt.Fprint(conn, "ping")
	got := make([]byte, 4)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "ping" {
		t.Fatalf("tunnel echoed %q, %v; want ping", got, err)
	}
	return conn
}

// wantClosed checks that the listener at proxyURL refuses connections and
// that the tunnel conn has been closed.
func wantClosed(t *testing.T, proxyURL string, tunnel net.Conn) {
	t.Helper()
	if c, err := net.DialTimeout("tcp", strings.TrimPrefix(proxyURL, "http://"), 5*time.Second); err == nil {
		c.Close()
		t.Errorf("dial to %s succeeded after the session ended, want refused", proxyURL)
	}
	if tunnel == nil {
		return
	}
	tunnel.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := tunnel.Read(make([]byte, 1)); err == nil {
		t.Error("tunnel still open after the session ended")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("tunnel still open after the session ended: read timed out")
	}
}

// TestSessionListenerLifecycle checks a session's egress listener: CreateSession
// opens it on 127.0.0.1 and passes it to the pool as the context's proxy, and
// it is closed, with its tunnels, when the session closes, when creation
// fails, and when the engine is lost. A listener that cannot be opened fails
// the creation before any context is created. Refusals on concurrent
// sessions' listeners land in their own records.
func TestSessionListenerLifecycle(t *testing.T) {
	echoPort := echoServer(t)
	policy := &portPolicy{private: map[int]bool{}}
	proxy := egress.New(policy)
	t.Cleanup(func() { proxy.Close() })

	// newManager returns a manager on proxy whose pool records each
	// context's proxy and answers with newContext, or a fresh context.
	newManager := func(newContext func() (playwright.BrowserContext, error)) (BrowserSessionManager, *mockBrowserPool, *[]string) {
		var mu sync.Mutex
		proxies := &[]string{}
		pool := &mockBrowserPool{newContextFunc: func(_ context.Context, _ browser.BrowserType, opts browser.ContextOptions) (playwright.BrowserContext, error) {
			mu.Lock()
			*proxies = append(*proxies, opts.Proxy)
			mu.Unlock()
			if newContext != nil {
				return newContext()
			}
			return &mockBrowserContext{}, nil
		}}
		return NewManagerWithOptions(pool, ManagerOptions{Egress: proxy}), pool, proxies
	}

	t.Run("CloseSession closes the listener and its tunnels", func(t *testing.T) {
		mgr, _, proxies := newManager(nil)
		sess, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if len(*proxies) != 1 || !strings.HasPrefix((*proxies)[0], "http://127.0.0.1:") {
			t.Fatalf("context proxies = %q, want one http://127.0.0.1 listener", *proxies)
		}
		tunnel := openTunnel(t, (*proxies)[0], echoPort)
		if err := mgr.CloseSession(context.Background(), sess.ID); err != nil {
			t.Fatalf("CloseSession: %v", err)
		}
		wantClosed(t, (*proxies)[0], tunnel)
	})

	t.Run("only Chromium and Firefox sessions wait for an error page", func(t *testing.T) {
		mgr, _, _ := newManager(nil)
		for _, tc := range []struct {
			browserType browser.BrowserType
			want        bool
		}{
			{"", true}, // the default, Chromium
			{browser.BrowserChromium, true},
			{browser.BrowserFirefox, true},
			{browser.BrowserWebKit, false},
		} {
			sess, err := mgr.CreateSession(context.Background(), SessionOptions{BrowserType: tc.browserType})
			if err != nil {
				t.Fatalf("CreateSession(%q): %v", tc.browserType, err)
			}
			if got := sess.refusals.commitsErrorPage; got != tc.want {
				t.Errorf("CreateSession(%q): commitsErrorPage = %v, want %v", tc.browserType, got, tc.want)
			}
			mgr.CloseSession(context.Background(), sess.ID)
		}
	})

	t.Run("a failed context creation closes the listener", func(t *testing.T) {
		mgr, _, proxies := newManager(func() (playwright.BrowserContext, error) { return nil, errors.New("launch failed") })
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err == nil {
			t.Fatal("CreateSession succeeded, want the pool's error")
		}
		if len(*proxies) != 1 || (*proxies)[0] == "" {
			t.Fatalf("context proxies = %q, want one listener", *proxies)
		}
		wantClosed(t, (*proxies)[0], nil)
	})

	t.Run("a failed first page closes the listener", func(t *testing.T) {
		mgr, _, proxies := newManager(func() (playwright.BrowserContext, error) {
			return &mockBrowserContext{newPageErr: errors.New("no page")}, nil
		})
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err == nil {
			t.Fatal("CreateSession succeeded, want the page error")
		}
		wantClosed(t, (*proxies)[0], nil)
	})

	t.Run("a context lost before the session is ready closes the listener", func(t *testing.T) {
		mgr, pool, proxies := newManager(nil)
		pool.checkContextFunc = func(playwright.BrowserContext) error { return browser.ErrEngineLost }
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err == nil {
			t.Fatal("CreateSession succeeded, want the lost engine's error")
		}
		wantClosed(t, (*proxies)[0], nil)
	})

	t.Run("the contexts-lost handler closes the listener and its tunnels", func(t *testing.T) {
		bc := &mockBrowserContext{}
		mgr, pool, proxies := newManager(func() (playwright.BrowserContext, error) { return bc, nil })
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		tunnel := openTunnel(t, (*proxies)[0], echoPort)
		pool.lostHandler(browser.BrowserChromium, []playwright.BrowserContext{bc})
		wantClosed(t, (*proxies)[0], tunnel)
	})

	t.Run("a listener that cannot be opened creates no context", func(t *testing.T) {
		called := false
		pool := &mockBrowserPool{newContextFunc: func(context.Context, browser.BrowserType, browser.ContextOptions) (playwright.BrowserContext, error) {
			called = true
			return &mockBrowserContext{}, nil
		}}
		mgr := NewManagerWithOptions(pool, ManagerOptions{Egress: failingEgress{}, MaxTotal: 1})
		_, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if err == nil || !strings.Contains(err.Error(), "failed to create browser context") {
			t.Fatalf("CreateSession error = %v, want a failed context creation", err)
		}
		if called {
			t.Error("NewContext was called without a listener")
		}
		// The slot was released: another creation reaches the pool.
		mgr = NewManagerWithOptions(pool, ManagerOptions{MaxTotal: 1})
		if _, err := mgr.CreateSession(context.Background(), SessionOptions{}); err != nil {
			t.Errorf("CreateSession without egress: %v", err)
		}
	})

	t.Run("concurrent refusals land in their own records", func(t *testing.T) {
		mgr, _, _ := newManager(nil)
		const n = 5
		sessions := make([]*BrowserSession, n)
		for i := range sessions {
			sess, err := mgr.CreateSession(context.Background(), SessionOptions{})
			if err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
			sessions[i] = sess
		}
		// Each session asks for its own private port, many times at once.
		ports := make([]int, n)
		policy.mu.Lock()
		for i := range ports {
			ports[i] = 40000 + i
			policy.private[ports[i]] = true
		}
		policy.mu.Unlock()
		var wg sync.WaitGroup
		for i, sess := range sessions {
			for range 4 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					conn, err := net.DialTimeout("tcp", sess.egress.Addr(), 2*time.Second)
					if err != nil {
						t.Errorf("dial: %v", err)
						return
					}
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(5 * time.Second))
					fmt.Fprintf(conn, "CONNECT 127.0.0.1:%d HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", ports[i], ports[i])
					resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
					if err != nil || resp.StatusCode != http.StatusForbidden {
						t.Errorf("CONNECT to a private port answered %v, %v; want 403", resp, err)
					}
				}()
			}
		}
		wg.Wait()
		for i, sess := range sessions {
			sess.refusals.mu.Lock()
			for key, entry := range sess.refusals.targets {
				if key != fmt.Sprintf("127.0.0.1:%d", ports[i]) || entry.reason != egress.ReasonPrivate {
					t.Errorf("session %d holds %s = %v, want only its own private target", i, key, entry.reason)
				}
			}
			if len(sess.refusals.targets) != 1 {
				t.Errorf("session %d holds %d targets, want 1", i, len(sess.refusals.targets))
			}
			sess.refusals.mu.Unlock()
		}
		mgr.CloseAll(context.Background())
	})
}

// TestConnectionEntriesCollapse checks the connection entries and debug lines
// the refusal record adds for refused targets: one of each per target per 10
// seconds, measured on the record's clock, none for a failed connection to an
// allowed target beyond its own debug line, and, through the egress proxy,
// each session's refusals in its own network log.
func TestConnectionEntriesCollapse(t *testing.T) {
	t.Run("one entry and one debug line per target per window", func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(prev) })
		lines := func() int { return strings.Count(logs.String(), "egress proxy refused a connection") }

		const id = "sess-0123456789abcdef"
		buffer := NewNetworkLogBuffer(0)
		record := newRefusalRecord(id, buffer, true)
		t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		now := t0
		record.now = func() time.Time { return now }
		want := func(entries, debugLines int) {
			t.Helper()
			if n := buffer.Len(); n != entries {
				t.Errorf("network log holds %d entries, want %d", n, entries)
			}
			if n := lines(); n != debugLines {
				t.Errorf("%d debug lines logged, want %d", n, debugLines)
			}
		}

		// Ten refusals of one target within 10 seconds.
		for i := range 10 {
			now = t0.Add(time.Duration(i) * 900 * time.Millisecond)
			record.Refused(http.MethodConnect, "127.0.0.1", 4100, egress.ReasonPrivate, errors.New("refused"))
		}
		want(1, 1)
		got := buffer.Entries(0)[0]
		if got.URL != "127.0.0.1:4100" || got.Method != http.MethodConnect || got.Status != 0 || got.ResourceType != ResourceTypeConnection || !got.Blocked || !got.Timestamp.Equal(t0) {
			t.Errorf("entry = %+v, want CONNECT 127.0.0.1:4100, status 0, resourceType connection, blocked, at the first refusal", got)
		}
		if out := logs.String(); !strings.Contains(out, LogID(id)) || strings.Contains(out, id) || !strings.Contains(out, "host=127.0.0.1") || !strings.Contains(out, "port=4100") || !strings.Contains(out, "reason=private") {
			t.Errorf("debug line = %q, want host, port, reason, and only the short session ID", out)
		}

		// A second target, named in another case: its own entry, with the
		// plain request's method.
		record.Refused(http.MethodGet, "Private.TEST.", 80, egress.ReasonUnresolved, errors.New("no such host"))
		want(2, 2)
		if got := buffer.Entries(0)[1]; got.URL != "private.test:80" || got.Method != http.MethodGet || !got.Blocked {
			t.Errorf("entry = %+v, want GET private.test:80, blocked", got)
		}

		// The first target once its window has passed, then again inside
		// the new window.
		now = t0.Add(reportWindow)
		record.Refused(http.MethodConnect, "127.0.0.1", 4100, egress.ReasonPrivate, errors.New("refused"))
		want(3, 3)
		now = now.Add(reportWindow - time.Millisecond)
		record.Refused(http.MethodConnect, "127.0.0.1", 4100, egress.ReasonPrivate, errors.New("refused"))
		want(3, 3)

		// A failed connection to an allowed target logs a debug line,
		// collapsed the same way, and adds no entry.
		cause := &egress.ConnectError{Target: "203.0.113.7:443", Err: errors.New("connection refused")}
		for range 3 {
			record.Refused(http.MethodConnect, "203.0.113.7", 443, egress.ReasonConnect, cause)
		}
		want(3, 4)
	})

	t.Run("refusals on two sessions' listeners land in their own buffers", func(t *testing.T) {
		policy := &portPolicy{private: map[int]bool{4201: true, 4202: true}}
		proxy := egress.New(policy)
		t.Cleanup(func() { proxy.Close() })
		mgr := NewManagerWithOptions(&mockBrowserPool{}, ManagerOptions{Egress: proxy})
		t.Cleanup(func() { mgr.CloseAll(context.Background()) })
		a, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		b, err := mgr.CreateSession(context.Background(), SessionOptions{})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		for range 3 {
			refuseThrough(t, a, 4201)
			refuseThrough(t, b, 4202)
		}
		for _, tc := range []struct {
			sess *BrowserSession
			port int
		}{{a, 4201}, {b, 4202}} {
			entries := tc.sess.NetworkLogs.Entries(0)
			want := fmt.Sprintf("127.0.0.1:%d", tc.port)
			if len(entries) != 1 || entries[0].URL != want || entries[0].ResourceType != ResourceTypeConnection || !entries[0].Blocked || entries[0].Method != http.MethodConnect {
				t.Errorf("session %s network log = %+v, want one blocked CONNECT %s connection entry", tc.sess.ID, entries, want)
			}
		}
	})
}

// refuseThrough sends CONNECT 127.0.0.1:port through sess's egress listener
// and checks that the proxy refuses it.
func refuseThrough(t *testing.T, sess *BrowserSession, port int) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", sess.egress.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial the session listener: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "CONNECT 127.0.0.1:%d HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", port, port)
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("CONNECT 127.0.0.1:%d answered %v, %v; want 403", port, resp, err)
	}
}
