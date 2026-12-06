package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
)

// Owners the tests create engines for.
var (
	alice = PrincipalOwner(auth.Principal{Issuer: "https://idp.example.com", Subject: "alice"})
	bob   = PrincipalOwner(auth.Principal{Issuer: "https://idp.example.com", Subject: "bob"})
	carol = PrincipalOwner(auth.Principal{Issuer: "https://idp.example.com", Subject: "carol"})
)

// sessionOwner returns the owner for a session named id.
func sessionOwner(id string) EngineOwner {
	return SessionOwner("sess-"+id, "sess-"+id[:min(len(id), 8)])
}

// ownerBrowser is a launched fake browser. Its contexts know it, so a test can
// tell which browser made a context. Close marks it closed and, unless
// keepConnected is set, disconnects it, firing its disconnect handlers as
// Playwright does during Close.
type ownerBrowser struct {
	playwright.Browser

	// probe, when set, answers each probe (a NewContext with no options);
	// create, when set, runs before each other NewContext and may fail it.
	probe  func() error
	create func() error
	// keepConnected keeps the browser connected after Close.
	keepConnected bool
	// storageErr is what its contexts' SetStorageState returns.
	storageErr error

	mu           sync.Mutex
	closed       bool
	disconnected bool
	handlers     []func(playwright.Browser)
	probes       int
}

func (b *ownerBrowser) NewContext(opts ...playwright.BrowserNewContextOptions) (playwright.BrowserContext, error) {
	if len(opts) == 0 {
		b.mu.Lock()
		b.probes++
		probe := b.probe
		b.mu.Unlock()
		if probe != nil {
			if err := probe(); err != nil {
				return nil, err
			}
		}
		return &fakeBrowserContext{}, nil
	}
	if b.create != nil {
		if err := b.create(); err != nil {
			return nil, err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, errors.New("browser has been closed")
	}
	return &ownerContext{browser: b}, nil
}

func (b *ownerBrowser) Close(...playwright.BrowserCloseOptions) error {
	b.mu.Lock()
	b.closed = true
	keep := b.keepConnected
	b.mu.Unlock()
	if !keep {
		b.disconnect()
	}
	return nil
}

// disconnect marks the browser disconnected and fires its handlers once.
func (b *ownerBrowser) disconnect() {
	b.mu.Lock()
	if b.disconnected {
		b.mu.Unlock()
		return
	}
	b.disconnected = true
	handlers := append([]func(playwright.Browser){}, b.handlers...)
	b.mu.Unlock()
	for _, h := range handlers {
		h(b)
	}
}

func (b *ownerBrowser) IsConnected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.disconnected
}

func (b *ownerBrowser) OnDisconnected(fn func(playwright.Browser)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers = append(b.handlers, fn)
}

func (b *ownerBrowser) Version() string { return "130.0.6723.31" }

func (b *ownerBrowser) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

func (b *ownerBrowser) probeCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.probes
}

// ownerContext is a context made by an ownerBrowser.
type ownerContext struct {
	fakeBrowserContext
	browser *ownerBrowser
}

func (c *ownerContext) SetStorageState(string) error { return c.browser.storageErr }

// browserOf returns the fake browser that made c.
func browserOf(t *testing.T, c playwright.BrowserContext) *ownerBrowser {
	t.Helper()
	oc, ok := c.(*ownerContext)
	if !ok {
		t.Fatalf("context %T was not made by an ownerBrowser", c)
	}
	return oc.browser
}

// fakeLauncher launches ownerBrowsers for a pool and counts the launches.
type fakeLauncher struct {
	mu       sync.Mutex
	browsers []*ownerBrowser
	// gate, when set, is called with each launch's number, counting from 1,
	// before it returns; it may block or fail the launch.
	gate func(n int) error
	// configure, when set, configures each browser before it is returned.
	configure func(n int, b *ownerBrowser)
	started   chan int
}

func (l *fakeLauncher) launch(_ *playwright.Playwright, _ BrowserType, _ playwright.BrowserTypeLaunchOptions) (playwright.Browser, error) {
	l.mu.Lock()
	n := len(l.browsers) + 1
	b := &ownerBrowser{}
	l.browsers = append(l.browsers, b)
	gate, configure, started := l.gate, l.configure, l.started
	l.mu.Unlock()
	if started != nil {
		started <- n
	}
	if gate != nil {
		if err := gate(n); err != nil {
			return nil, err
		}
	}
	if configure != nil {
		configure(n, b)
	}
	return b, nil
}

// count returns the number of launches started.
func (l *fakeLauncher) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.browsers)
}

// browser returns the browser of launch n, counting from 1.
func (l *fakeLauncher) browser(n int) *ownerBrowser {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.browsers[n-1]
}

// newOwnerPool returns a running pool that launches through a fakeLauncher
// and times idle and exit waits on a fakeClock.
func newOwnerPool(t *testing.T) (*browserPool, *fakeLauncher, *fakeClock) {
	t.Helper()
	p := NewBrowserPool().(*browserPool)
	l := &fakeLauncher{}
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	p.running = true
	p.launchBrowser = l.launch
	p.now = clock.now
	p.afterFunc = clock.afterFunc
	t.Cleanup(func() {
		_ = p.Stop(context.Background())
		p.background.Wait()
	})
	return p, l, clock
}

// mustContext creates a context for owner on browserType and fails the test
// on an error.
func mustContext(t *testing.T, p *browserPool, browserType BrowserType, owner EngineOwner) playwright.BrowserContext {
	t.Helper()
	c, err := p.NewContext(context.Background(), browserType, ContextOptions{Owner: owner})
	if err != nil {
		t.Fatalf("NewContext(%s, %v) = %v, want a context", browserType, owner, err)
	}
	return c
}

// waitUntil polls cond until it holds, failing the test after five seconds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for start := time.Now(); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// TestEnginePerOwner checks that contexts for two owners on one browser type
// come from two browsers, and that two contexts for one owner, or for the
// zero owner, come from one.
func TestEnginePerOwner(t *testing.T) {
	p, l, _ := newOwnerPool(t)

	a1 := mustContext(t, p, BrowserChromium, alice)
	b1 := mustContext(t, p, BrowserChromium, bob)
	if browserOf(t, a1) == browserOf(t, b1) {
		t.Error("contexts of two owners came from one browser")
	}
	a2 := mustContext(t, p, BrowserChromium, alice)
	if browserOf(t, a1) != browserOf(t, a2) {
		t.Error("two contexts of one owner came from two browsers")
	}
	z1 := mustContext(t, p, BrowserChromium, EngineOwner{})
	z2 := mustContext(t, p, BrowserChromium, EngineOwner{})
	if browserOf(t, z1) != browserOf(t, z2) {
		t.Error("two contexts of the zero owner came from two browsers")
	}
	if browserOf(t, z1) == browserOf(t, a1) || browserOf(t, z1) == browserOf(t, b1) {
		t.Error("the zero owner's context came from an owner's browser")
	}
	if got := l.count(); got != 3 {
		t.Errorf("launches = %d, want 3: alice, bob, and the zero owner", got)
	}
	// One owner gets one engine per browser type.
	f1 := mustContext(t, p, BrowserFirefox, alice)
	if browserOf(t, f1) == browserOf(t, a1) {
		t.Error("alice's Firefox context came from her Chromium browser")
	}
	if got := p.Stats().Browsers[BrowserChromium].ActiveContexts; got != 5 {
		t.Errorf("Chromium ActiveContexts = %d, want 5", got)
	}
}

// TestLaunchPerOwner checks that concurrent callers for one owner share one
// launch, that a launch does not hold up another owner's callers, and that a
// caller whose deadline passes during a launch gets its context error.
func TestLaunchPerOwner(t *testing.T) {
	t.Run("one launch for concurrent callers", func(t *testing.T) {
		p, l, _ := newOwnerPool(t)
		release := make(chan struct{})
		l.started = make(chan int, 10)
		l.gate = func(int) error { <-release; return nil }

		const callers = 10
		results := make(chan playwright.BrowserContext, callers)
		errs := make(chan error, callers)
		for range callers {
			go func() {
				c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{Owner: alice})
				if err != nil {
					errs <- err
					return
				}
				results <- c
			}()
		}
		<-l.started
		// Give the other callers time to arrive and find the launch.
		waitUntil(t, "every caller to wait", func() bool {
			p.mu.RLock()
			defer p.mu.RUnlock()
			return p.waiting[engineKey{browserType: BrowserChromium, owner: alice}] == callers
		})
		close(release)

		var first *ownerBrowser
		for range callers {
			select {
			case c := <-results:
				if b := browserOf(t, c); first == nil {
					first = b
				} else if b != first {
					t.Error("concurrent callers got contexts from two browsers")
				}
			case err := <-errs:
				t.Fatalf("NewContext = %v, want a context", err)
			case <-time.After(5 * time.Second):
				t.Fatal("NewContext did not return")
			}
		}
		if got := l.count(); got != 1 {
			t.Errorf("launches = %d, want 1 for %d concurrent callers", got, callers)
		}
		mustContext(t, p, BrowserChromium, alice)
		if got := l.count(); got != 1 {
			t.Errorf("launches = %d after a later call, want 1", got)
		}
	})

	t.Run("another owner does not wait", func(t *testing.T) {
		p, l, _ := newOwnerPool(t)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		l.started = make(chan int, 2)
		// Alice's launch, the first, never returns until the test ends.
		l.gate = func(n int) error {
			if n == 1 {
				<-release
			}
			return nil
		}
		go func() { _, _ = p.NewContext(context.Background(), BrowserChromium, ContextOptions{Owner: alice}) }()
		<-l.started

		done := make(chan error, 1)
		go func() {
			c, err := p.NewContext(context.Background(), BrowserChromium, ContextOptions{Owner: bob})
			if err == nil && c == nil {
				err = errors.New("nil context")
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("bob's NewContext = %v, want a context", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("bob's NewContext waited on alice's launch")
		}
	})

	t.Run("deadline during the launch", func(t *testing.T) {
		p, l, _ := newOwnerPool(t)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		l.gate = func(int) error { <-release; return nil }

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		c, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice})
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("NewContext returned after %v, want at its deadline", elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) || c != nil {
			t.Errorf("NewContext = %v, %v; want nil, %v", c, err, context.DeadlineExceeded)
		}
	})

	t.Run("an abandoned launch is not repeated", func(t *testing.T) {
		// The caller gives up during the launch of a session's engine. The
		// engine is closed as idle once the launch returns, and the
		// abandoned creation must not launch it again for nobody.
		p, l, _ := newOwnerPool(t)
		release := make(chan struct{})
		l.gate = func(n int) error {
			if n == 1 {
				<-release
			}
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: sessionOwner("gone")})
		var abandoned *AbandonedError
		if !errors.As(err, &abandoned) {
			t.Fatalf("NewContext = %v, want an *AbandonedError", err)
		}
		close(release)
		select {
		case <-abandoned.Done:
		case <-time.After(5 * time.Second):
			t.Fatal("the abandoned creation did not end")
		}
		p.background.Wait()
		if got := l.count(); got != 1 {
			t.Errorf("launches = %d, want 1: the abandoned creation launched again", got)
		}
		if !l.browser(1).isClosed() {
			t.Error("the engine no caller waits on was not closed")
		}
	})
}

// TestEngineExit checks when an engine is closed: a session's at once when
// its last context closes, a principal's 60 seconds after its last context
// closes unless it gained a context or a waiting creation meanwhile, and
// never the zero owner's; and that a NewContext racing the close never
// returns a context on a closed browser.
func TestEngineExit(t *testing.T) {
	ctx := context.Background()

	t.Run("session engine closes with its context", func(t *testing.T) {
		p, l, _ := newOwnerPool(t)
		owner := sessionOwner("one")
		c := mustContext(t, p, BrowserChromium, owner)
		b := browserOf(t, c)
		if err := p.CloseContext(ctx, c); err != nil {
			t.Fatalf("CloseContext = %v", err)
		}
		if !b.isClosed() {
			t.Error("the session's engine was not closed with its context")
		}
		if len(p.Engines()) != 0 {
			t.Errorf("Engines() = %v, want none", p.Engines())
		}
		next := mustContext(t, p, BrowserChromium, owner)
		if browserOf(t, next) == b || l.count() != 2 {
			t.Errorf("the next NewContext reused the closed engine (launches %d), want a new launch", l.count())
		}
	})

	t.Run("principal engine closes 60 seconds after its last context", func(t *testing.T) {
		p, l, clock := newOwnerPool(t)
		c1 := mustContext(t, p, BrowserChromium, alice)
		c2 := mustContext(t, p, BrowserChromium, alice)
		b := browserOf(t, c1)
		_ = p.CloseContext(ctx, c1)
		clock.advance(time.Hour)
		if b.isClosed() {
			t.Fatal("the engine closed while it had a context")
		}
		_ = p.CloseContext(ctx, c2)
		clock.advance(59 * time.Second)
		if b.isClosed() {
			t.Fatal("the engine closed 59 seconds after its last context")
		}
		clock.advance(time.Second)
		p.background.Wait()
		if !b.isClosed() {
			t.Fatal("the engine was not closed 60 seconds after its last context")
		}
		next := mustContext(t, p, BrowserChromium, alice)
		if browserOf(t, next) == b || l.count() != 2 {
			t.Errorf("the next NewContext reused the closed engine (launches %d), want a new launch", l.count())
		}
	})

	t.Run("a new context restarts the wait", func(t *testing.T) {
		p, _, clock := newOwnerPool(t)
		c1 := mustContext(t, p, BrowserChromium, alice)
		b := browserOf(t, c1)
		_ = p.CloseContext(ctx, c1)
		clock.advance(30 * time.Second)
		c2 := mustContext(t, p, BrowserChromium, alice)
		clock.advance(40 * time.Second)
		_ = p.CloseContext(ctx, c2)
		clock.advance(59 * time.Second)
		if b.isClosed() {
			t.Fatal("the engine closed less than 60 seconds after its last context")
		}
		clock.advance(time.Second)
		p.background.Wait()
		if !b.isClosed() {
			t.Fatal("the engine was not closed 60 seconds after its last context")
		}
	})

	t.Run("not while a creation waits", func(t *testing.T) {
		p, l, clock := newOwnerPool(t)
		c1 := mustContext(t, p, BrowserChromium, alice)
		b := browserOf(t, c1)
		_ = p.CloseContext(ctx, c1)

		started := make(chan struct{})
		release := make(chan struct{})
		b.create = func() error {
			close(started)
			<-release
			return nil
		}
		got := make(chan playwright.BrowserContext, 1)
		go func() {
			c, _ := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice})
			got <- c
		}()
		<-started
		clock.advance(time.Hour)
		if b.isClosed() {
			t.Fatal("the engine closed while a creation waited on it")
		}
		b.create = nil
		close(release)
		c2 := <-got
		if c2 == nil || browserOf(t, c2) != b {
			t.Fatal("the waiting creation did not get a context on the engine")
		}
		_ = p.CloseContext(ctx, c2)
		// The creation's context cancelled the expired wait: the engine
		// stays open for a new 60 seconds after its last context closes.
		p.background.Wait()
		if b.isClosed() {
			t.Fatal("the engine closed at once when its context closed after the wait had ended")
		}
		clock.advance(59 * time.Second)
		p.background.Wait()
		if b.isClosed() {
			t.Fatal("the engine closed less than 60 seconds after its last context")
		}
		clock.advance(time.Second)
		p.background.Wait()
		if !b.isClosed() {
			t.Error("the engine was not closed 60 seconds after its last context")
		}
		if l.count() != 1 {
			t.Errorf("launches = %d, want 1", l.count())
		}
	})

	t.Run("closes once a creation waiting at the wait's end leaves", func(t *testing.T) {
		// The 60 seconds end while a creation waits on the engine; the
		// creation then fails. The engine closes as soon as it leaves,
		// without a new wait.
		p, l, clock := newOwnerPool(t)
		c1 := mustContext(t, p, BrowserChromium, alice)
		b := browserOf(t, c1)
		_ = p.CloseContext(ctx, c1)

		started := make(chan struct{})
		release := make(chan struct{})
		b.create = func() error {
			close(started)
			<-release
			return errors.New("creation failed")
		}
		done := make(chan error, 1)
		go func() {
			_, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice})
			done <- err
		}()
		<-started
		clock.advance(principalIdleWait)
		if b.isClosed() {
			t.Fatal("the engine closed while a creation waited on it")
		}
		close(release)
		if err := <-done; err == nil {
			t.Fatal("NewContext succeeded, want the creation's error")
		}
		p.background.Wait()
		if !b.isClosed() {
			t.Error("the engine was not closed once the waiting creation left")
		}
		b.create = nil
		if c := mustContext(t, p, BrowserChromium, alice); browserOf(t, c) == b || l.count() != 2 {
			t.Errorf("alice's next NewContext did not launch a new engine (launches %d)", l.count())
		}
	})

	t.Run("unresponsive principal engine closes too", func(t *testing.T) {
		p, _, clock := newOwnerPool(t)
		p.reprobeInterval = time.Hour
		c := mustContext(t, p, BrowserChromium, alice)
		b := browserOf(t, c)
		key := engineKey{browserType: BrowserChromium, owner: alice}
		p.mu.Lock()
		p.probeFailedLocked(key, b, p.healthLocked(b), errors.New("probe failed"))
		p.mu.Unlock()
		_ = p.CloseContext(ctx, c)
		// Refusals while it waits do not restart the wait.
		clock.advance(30 * time.Second)
		if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice}); !errors.Is(err, ErrEngineUnresponsive) {
			t.Fatalf("NewContext = %v, want %v", err, ErrEngineUnresponsive)
		}
		clock.advance(30 * time.Second)
		p.background.Wait()
		if !b.isClosed() {
			t.Fatal("the unresponsive engine was not closed 60 seconds after its last context")
		}
		if c := mustContext(t, p, BrowserChromium, alice); browserOf(t, c) == b {
			t.Error("the next NewContext reused the closed engine")
		}
	})

	t.Run("zero owner never closes", func(t *testing.T) {
		p, _, clock := newOwnerPool(t)
		c := mustContext(t, p, BrowserChromium, EngineOwner{})
		b := browserOf(t, c)
		_ = p.CloseContext(ctx, c)
		clock.advance(24 * time.Hour)
		p.background.Wait()
		if b.isClosed() {
			t.Error("the zero owner's engine was closed")
		}
	})

	t.Run("racing the close", func(t *testing.T) {
		// A NewContext for the owner runs at the same time as the close of
		// its engine's last context (a session's engine) or the end of its
		// idle wait (a principal's). Whichever wins, the context it returns
		// is on a browser that stays open. A NewContext that comes after
		// the close but before the closed browser has disconnected is
		// refused as pending instead.
		got := 0
		for i := range 100 {
			for _, owner := range []EngineOwner{sessionOwner("race"), alice} {
				p, _, clock := newOwnerPool(t)
				first := mustContext(t, p, BrowserChromium, owner)
				if owner.Session == "" {
					_ = p.CloseContext(ctx, first)
				}
				var wg sync.WaitGroup
				var c playwright.BrowserContext
				var err error
				wg.Add(2)
				go func() {
					defer wg.Done()
					c, err = p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: owner})
				}()
				go func() {
					defer wg.Done()
					if owner.Session != "" {
						_ = p.CloseContext(ctx, first)
					} else {
						clock.advance(principalIdleWait)
					}
				}()
				wg.Wait()
				p.background.Wait()
				var pending *EngineUnresponsiveError
				if errors.As(err, &pending) && pending.Pending {
					_ = p.Stop(ctx)
					continue
				}
				if err != nil {
					t.Fatalf("round %d: NewContext = %v, want a context or a pending refusal", i, err)
				}
				if browserOf(t, c).isClosed() {
					t.Fatalf("round %d (%v): NewContext returned a context on a closed browser", i, owner)
				}
				got++
				_ = p.Stop(ctx)
			}
		}
		if got == 0 {
			t.Error("every racing NewContext was refused as pending; none returned a context")
		}
	})
}

// captureLogs sends slog's default output to a buffer until the test ends.
func captureLogs(t *testing.T) *syncLogBuffer {
	t.Helper()
	buf := &syncLogBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buf
}

// syncLogBuffer is a buffer safe for a log handler's concurrent writes.
type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// records returns the logged records whose message starts with prefix.
func (b *syncLogBuffer) records(t *testing.T, prefix string) []map[string]any {
	t.Helper()
	b.mu.Lock()
	text := b.buf.String()
	b.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		if msg, _ := rec["msg"].(string); strings.HasPrefix(msg, prefix) {
			out = append(out, rec)
		}
	}
	return out
}

// TestProcessLimit checks the process slots: at the cap a new owner is
// refused at once without a launch while an existing owner's next context
// succeeds; a slot comes back when an engine's browser disconnects, not when
// the pool closes it; an engine whose close never disconnects logs one error
// and keeps its slot; and a failed launch keeps none.
func TestProcessLimit(t *testing.T) {
	ctx := context.Background()

	t.Run("third owner refused at the cap", func(t *testing.T) {
		p, l, _ := newOwnerPool(t)
		p.maxProcesses = 2
		logs := captureLogs(t)
		a := mustContext(t, p, BrowserChromium, alice)
		mustContext(t, p, BrowserChromium, bob)

		start := time.Now()
		c, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: carol})
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("refusal took %v, want at once", elapsed)
		}
		var limitErr *ProcessLimitError
		if !errors.As(err, &limitErr) || !errors.Is(err, ErrProcessLimit) || limitErr.Max != 2 || c != nil {
			t.Fatalf("NewContext(carol) = %v, %v; want a *ProcessLimitError with Max 2", c, err)
		}
		if got := l.count(); got != 2 {
			t.Errorf("launches = %d, want 2: the refusal launches nothing", got)
		}
		if a2 := mustContext(t, p, BrowserChromium, alice); browserOf(t, a2) != browserOf(t, a) {
			t.Error("alice's second context did not use her engine")
		}
		// One warn line per 10 seconds at most, a debug line per refusal.
		_, _ = p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: carol})
		if got := len(logs.records(t, "browser process limit reached:")); got != 1 {
			t.Errorf("warn lines = %d after two refusals, want 1", got)
		}
		if got := len(logs.records(t, "browser process limit reached;")); got != 2 {
			t.Errorf("debug lines = %d after two refusals, want 2", got)
		}

		// Bob's browser disconnects: his slot comes back.
		l.browser(2).disconnect()
		p.background.Wait()
		if c := mustContext(t, p, BrowserChromium, carol); browserOf(t, c) != l.browser(3) {
			t.Error("carol's context did not come from a new launch")
		}
	})

	t.Run("a close that never disconnects keeps its slot", func(t *testing.T) {
		p, l, clock := newOwnerPool(t)
		p.maxProcesses = 2
		logs := captureLogs(t)
		l.configure = func(_ int, b *ownerBrowser) { b.keepConnected = true }
		s1 := mustContext(t, p, BrowserChromium, sessionOwner("one"))
		mustContext(t, p, BrowserChromium, sessionOwner("two"))
		if err := p.CloseContext(ctx, s1); err != nil {
			t.Fatalf("CloseContext = %v", err)
		}
		if !l.browser(1).isClosed() {
			t.Fatal("the session's engine was not closed")
		}
		if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: sessionOwner("three")}); !errors.Is(err, ErrProcessLimit) {
			t.Fatalf("NewContext = %v, want %v: the closed engine still holds its slot", err, ErrProcessLimit)
		}
		clock.advance(exitWait)
		clock.advance(time.Hour)
		if got := logs.records(t, "browser engine did not exit"); len(got) != 1 || got[0]["level"] != "ERROR" || got[0]["sessionID"] != "sess-one" {
			t.Errorf("did-not-exit records = %v, want one error naming the session", got)
		}

		l.browser(1).disconnect()
		p.background.Wait()
		mustContext(t, p, BrowserChromium, sessionOwner("three"))
	})

	t.Run("an owner's closed engine that never disconnects blocks only its relaunch", func(t *testing.T) {
		// Alice's closed engine never exits. Her next NewContext is refused
		// as pending, with no launch, so she holds one slot, not one per
		// close; bob still launches. Once the browser exits, she launches.
		p, l, clock := newOwnerPool(t)
		p.maxProcesses = 3
		l.configure = func(n int, b *ownerBrowser) { b.keepConnected = n == 1 }
		a := mustContext(t, p, BrowserChromium, alice)
		_ = p.CloseContext(ctx, a)
		clock.advance(principalIdleWait)
		p.background.Wait()
		if !l.browser(1).isClosed() {
			t.Fatal("alice's idle engine was not closed")
		}
		for range 3 {
			c, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice})
			var ue *EngineUnresponsiveError
			if !errors.As(err, &ue) || !ue.Pending || !ue.Owned || c != nil {
				t.Fatalf("alice's NewContext = %v, %v; want a pending EngineUnresponsiveError", c, err)
			}
		}
		if got := l.count(); got != 1 {
			t.Errorf("launches = %d, want 1: the refusals launch nothing", got)
		}
		mustContext(t, p, BrowserChromium, bob)

		l.browser(1).disconnect()
		p.background.Wait()
		if c := mustContext(t, p, BrowserChromium, alice); browserOf(t, c) != l.browser(3) {
			t.Error("alice's context did not come from a new launch once her old browser exited")
		}
	})

	t.Run("a failed creation closes the session's engine", func(t *testing.T) {
		// A session's first context fails on its new engine, at creation or
		// while loading its profile: the engine no caller waits on is
		// closed and its slot comes back, so the next session launches.
		for _, tt := range []struct {
			name      string
			configure func(b *ownerBrowser)
			opts      ContextOptions
		}{
			{"creation", func(b *ownerBrowser) { b.create = func() error { return errors.New("bad context option") } }, ContextOptions{}},
			{"profile", func(b *ownerBrowser) { b.storageErr = errors.New("malformed profile") }, ContextOptions{StorageStatePath: "profile.json"}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				p, l, _ := newOwnerPool(t)
				p.maxProcesses = 1
				l.configure = func(n int, b *ownerBrowser) {
					if n == 1 {
						tt.configure(b)
					}
				}
				opts := tt.opts
				opts.Owner = sessionOwner("bad")
				c, err := p.NewContext(ctx, BrowserChromium, opts)
				if err == nil || errors.Is(err, ErrEngineLost) || c != nil {
					t.Fatalf("NewContext = %v, %v; want the creation's own error", c, err)
				}
				if tt.name == "profile" && !errors.Is(err, ErrStorageState) {
					t.Errorf("NewContext error = %v, want %v", err, ErrStorageState)
				}
				p.background.Wait()
				if !l.browser(1).isClosed() {
					t.Fatal("the failed session's engine was not closed")
				}
				if next := mustContext(t, p, BrowserChromium, sessionOwner("next")); browserOf(t, next) != l.browser(2) {
					t.Error("the next session's context did not come from a new launch")
				}
			})
		}
	})

	t.Run("a failed launch keeps no slot", func(t *testing.T) {
		p, l, _ := newOwnerPool(t)
		p.maxProcesses = 2
		l.gate = func(n int) error {
			if n == 1 {
				return errors.New("launch failed")
			}
			return nil
		}
		if _, err := p.NewContext(ctx, BrowserChromium, ContextOptions{Owner: alice}); err == nil {
			t.Fatal("NewContext succeeded on a failed launch")
		}
		mustContext(t, p, BrowserChromium, alice)
		mustContext(t, p, BrowserChromium, bob)
		p.mu.RLock()
		held := p.processes
		p.mu.RUnlock()
		if held != 2 {
			t.Errorf("process slots held = %d, want 2", held)
		}
	})
}

// TestEngineLostPerOwner checks that one owner's lost engine takes only its
// own contexts: the handler receives them alone, the other owner's engine
// and contexts stay tracked, and the owner's next NewContext launches anew.
func TestEngineLostPerOwner(t *testing.T) {
	p, l, _ := newOwnerPool(t)
	rec := &lostRecorder{}
	p.SetContextsLostHandler(rec.handle)
	a1 := mustContext(t, p, BrowserChromium, alice)
	a2 := mustContext(t, p, BrowserChromium, alice)
	b1 := mustContext(t, p, BrowserChromium, bob)

	browserOf(t, a1).disconnect()
	p.background.Wait()

	rec.mu.Lock()
	got := rec.calls[BrowserChromium]
	rec.mu.Unlock()
	if len(got) != 2 || !((got[0] == a1 && got[1] == a2) || (got[0] == a2 && got[1] == a1)) {
		t.Errorf("lost handler got %v, want alice's two contexts", got)
	}
	p.mu.RLock()
	_, bobEngine := p.browsers[engineKey{browserType: BrowserChromium, owner: bob}]
	_, bobContext := p.contextKeys[b1]
	_, aliceContext := p.contextKeys[a1]
	p.mu.RUnlock()
	if !bobEngine || !bobContext {
		t.Errorf("bob's engine tracked %v, context tracked %v; want both", bobEngine, bobContext)
	}
	if aliceContext {
		t.Error("alice's lost context is still tracked")
	}
	if got := p.Stats().Browsers[BrowserChromium]; !got.Running || got.ActiveContexts != 1 {
		t.Errorf("Chromium stats = %+v, want running with bob's one context", got)
	}
	if got := p.Engines()[BrowserChromium]; got != EngineOK {
		t.Errorf("Engines()[chromium] = %q, want %q", got, EngineOK)
	}
	next := mustContext(t, p, BrowserChromium, alice)
	if browserOf(t, next) == browserOf(t, a1) || l.count() != 3 {
		t.Errorf("alice's next NewContext did not launch a new engine (launches %d)", l.count())
	}
}

// ownerProbeFails makes every probe of b fail at once.
func ownerProbeFails(b *ownerBrowser) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.probe = func() error { return errors.New("probe refused") }
}

// TestEngineOwnerLogAttrs checks that the pool's launch and lost-engine log
// lines name the engine's owner: a principal by issuer and subject, a session
// by its log form only, never its full ID.
func TestEngineOwnerLogAttrs(t *testing.T) {
	logs := captureLogs(t)
	p, _, _ := newOwnerPool(t)
	// An ID longer than 8 characters, so its log form differs from it.
	session := SessionOwner("sess-0123456789abcdef", "sess-0123")
	a := mustContext(t, p, BrowserChromium, alice)
	s := mustContext(t, p, BrowserChromium, session)
	browserOf(t, a).disconnect()
	browserOf(t, s).disconnect()
	p.background.Wait()

	for _, msg := range []string{"lazy-launching browser engine", "browser engine lost:"} {
		recs := logs.records(t, msg)
		var sawAlice, sawSession bool
		for _, rec := range recs {
			if rec["ownerIssuer"] == alice.Principal.Issuer && rec["ownerSubject"] == alice.Principal.Subject {
				sawAlice = true
			}
			switch rec["sessionID"] {
			case "sess-0123":
				sawSession = true
			case session.Session:
				t.Errorf("%q logged the full session ID: %v", msg, rec)
			}
		}
		if !sawAlice || !sawSession {
			t.Errorf("%q records = %v, want one naming alice by issuer and subject and one naming the session by its log form", msg, recs)
		}
	}
}
