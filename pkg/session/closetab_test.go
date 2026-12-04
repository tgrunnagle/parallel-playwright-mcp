package session

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// closePage is a page whose Close, when release is set, waits for release to
// close before it returns err. A page whose close fails stays open.
type closePage struct {
	*mockPage
	release chan struct{}
	err     error
	mu      sync.Mutex
	isOpen  bool
}

func newClosePage(url string) *closePage {
	return &closePage{mockPage: &mockPage{url: url}, isOpen: true}
}

func (p *closePage) Close(...playwright.PageCloseOptions) error {
	if p.release != nil {
		<-p.release
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		p.isOpen = false
	}
	return p.err
}

func (p *closePage) IsClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.isOpen
}

// closeTabSession returns a session tracking tab-1 (active), tab-2 opened by
// tab-1, and tab-3, in that order.
func closeTabSession() (*BrowserSession, map[string]*closePage) {
	sess := &BrowserSession{ID: "sess-close"}
	pages := map[string]*closePage{}
	for _, id := range []string{"tab-1", "tab-2", "tab-3"} {
		pages[id] = newClosePage("https://example.com/" + id)
		sess.AddPage(id, pages[id])
	}
	sess.tabOpeners = map[string]string{"tab-2": "tab-1"}
	sess.ActiveTabID = "tab-1"
	return sess, pages
}

func TestCloseTabInactive(t *testing.T) {
	sess, pages := closeTabSession()

	active, remaining, err := sess.CloseTab(context.Background(), "tab-3")
	if err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	if active != "" || remaining != 2 {
		t.Errorf("CloseTab = %q, %d; want \"\" (active unchanged) and 2", active, remaining)
	}
	if !pages["tab-3"].IsClosed() {
		t.Error("the page was not closed")
	}
	if _, ok := sess.GetPage("tab-3"); ok {
		t.Error("the closed tab is still tracked")
	}
	if sess.ActiveTabID != "tab-1" {
		t.Errorf("ActiveTabID = %q, want tab-1 unchanged", sess.ActiveTabID)
	}
	if len(sess.closingTabs) != 0 {
		t.Errorf("closingTabs = %v, want empty", sess.closingTabs)
	}
}

func TestCloseTabActive(t *testing.T) {
	t.Run("opener becomes active", func(t *testing.T) {
		sess, _ := closeTabSession()
		sess.ActiveTabID = "tab-2"
		active, remaining, err := sess.CloseTab(context.Background(), "tab-2")
		if err != nil {
			t.Fatalf("CloseTab: %v", err)
		}
		if active != "tab-1" || remaining != 2 || sess.ActiveTabID != "tab-1" {
			t.Errorf("CloseTab = %q, %d, ActiveTabID %q; want tab-1, 2, tab-1", active, remaining, sess.ActiveTabID)
		}
	})

	t.Run("most recent tab becomes active", func(t *testing.T) {
		sess, _ := closeTabSession()
		active, remaining, err := sess.CloseTab(context.Background(), "tab-1")
		if err != nil {
			t.Fatalf("CloseTab: %v", err)
		}
		if active != "tab-3" || remaining != 2 || sess.ActiveTabID != "tab-3" {
			t.Errorf("CloseTab = %q, %d, ActiveTabID %q; want tab-3, 2, tab-3", active, remaining, sess.ActiveTabID)
		}
	})

	t.Run("tab still closing is passed over", func(t *testing.T) {
		// tab-3, the most recently opened, is still closing after its
		// tab_close ran out of time, so closing the active tab-1 makes
		// tab-2 active.
		sess, pages := closeTabSession()
		pages["tab-3"].release = make(chan struct{})
		defer close(pages["tab-3"].release)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if _, _, err := sess.CloseTab(ctx, "tab-3"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("closing tab-3 = %v, want the deadline", err)
		}
		active, _, err := sess.CloseTab(context.Background(), "tab-1")
		if err != nil {
			t.Fatalf("CloseTab: %v", err)
		}
		if active != "tab-2" || sess.ActiveTabID != "tab-2" {
			t.Errorf("CloseTab = %q, ActiveTabID %q; want tab-2, not the closing tab-3", active, sess.ActiveTabID)
		}
	})

	t.Run("every remaining tab closing", func(t *testing.T) {
		// With only closing tabs left, the rule falls back to them rather
		// than leaving the session without an active tab.
		sess, _ := closeTabSession()
		sess.mu.Lock()
		sess.closingTabs = map[string]int{"tab-2": 1, "tab-3": 1}
		sess.mu.Unlock()
		sess.RemoveTab("tab-1")
		if sess.ActiveTabID != "tab-3" {
			t.Errorf("ActiveTabID = %q, want tab-3", sess.ActiveTabID)
		}
	})

	t.Run("tab made active while closing", func(t *testing.T) {
		// tab-3 becomes the active tab, as by tab_switch, while its close
		// is in flight: CloseTab reports the tab that took its place.
		sess, pages := closeTabSession()
		page := pages["tab-3"]
		page.release = make(chan struct{})
		done := make(chan struct{})
		var active string
		var err error
		go func() {
			defer close(done)
			active, _, err = sess.CloseTab(context.Background(), "tab-3")
		}()
		waitFor(t, func() bool {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			return sess.closingTabs["tab-3"] == 1
		})
		if !sess.SetActiveTab("tab-3") {
			t.Fatal("SetActiveTab(tab-3) failed")
		}
		close(page.release)
		<-done
		if err != nil || active != "tab-2" || sess.ActiveTabID != "tab-2" {
			t.Errorf("CloseTab = %q, %v, ActiveTabID %q; want tab-2", active, err, sess.ActiveTabID)
		}
	})

	t.Run("close event first", func(t *testing.T) {
		// The page's close event untracks the tab before Close returns:
		// CloseTab still reports the tab that became active.
		sess, pages := closeTabSession()
		page := pages["tab-1"]
		page.release = make(chan struct{})
		done := make(chan struct{})
		var active string
		var err error
		go func() {
			defer close(done)
			active, _, err = sess.CloseTab(context.Background(), "tab-1")
		}()
		waitFor(t, func() bool {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			return sess.closingTabs["tab-1"] == 1
		})
		sess.pageClosed("tab-1")
		close(page.release)
		<-done
		if err != nil || active != "tab-3" {
			t.Errorf("CloseTab = %q, %v; want tab-3", active, err)
		}
	})
}

func TestCloseTabErrors(t *testing.T) {
	t.Run("unknown tab", func(t *testing.T) {
		sess, _ := closeTabSession()
		if _, _, err := sess.CloseTab(context.Background(), "tab-9"); !errors.Is(err, ErrTabNotOpen) {
			t.Errorf("CloseTab = %v, want ErrTabNotOpen", err)
		}
	})

	t.Run("last tab", func(t *testing.T) {
		sess := &BrowserSession{ID: "sess-close"}
		page := newClosePage("https://example.com/")
		sess.AddPage("tab-1", page)
		sess.ActiveTabID = "tab-1"
		if _, _, err := sess.CloseTab(context.Background(), "tab-1"); !errors.Is(err, ErrLastTab) {
			t.Errorf("CloseTab = %v, want ErrLastTab", err)
		}
		if page.IsClosed() || sess.PageCount() != 1 || sess.ActiveTabID != "tab-1" {
			t.Error("refusing the last tab changed the session")
		}
	})

	t.Run("close fails", func(t *testing.T) {
		sess, pages := closeTabSession()
		pages["tab-1"].err = errors.New("boom")
		_, _, err := sess.CloseTab(context.Background(), "tab-1")
		if err == nil || !errors.Is(err, pages["tab-1"].err) {
			t.Errorf("CloseTab = %v, want the close error", err)
		}
		if _, ok := sess.GetPage("tab-1"); !ok || sess.ActiveTabID != "tab-1" {
			t.Error("a tab that failed to close left the session or stopped being active")
		}
		if len(sess.closingTabs) != 0 {
			t.Errorf("closingTabs = %v, want empty", sess.closingTabs)
		}
	})

	t.Run("close fails on a closed page", func(t *testing.T) {
		// Closing a page that closed on its own may fail; the tab still
		// leaves the session.
		sess, pages := closeTabSession()
		page := pages["tab-3"]
		page.err = errors.New("target closed")
		page.isOpen = false
		if _, _, err := sess.CloseTab(context.Background(), "tab-3"); err != nil {
			t.Errorf("CloseTab = %v, want success", err)
		}
		if _, ok := sess.GetPage("tab-3"); ok {
			t.Error("the closed tab is still tracked")
		}
	})

	t.Run("deadline", func(t *testing.T) {
		sess, pages := closeTabSession()
		page := pages["tab-3"]
		page.release = make(chan struct{})
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, _, err := sess.CloseTab(ctx, "tab-3")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("CloseTab = %v, want the deadline", err)
		}
		if _, ok := sess.GetPage("tab-3"); !ok {
			t.Error("the tab left the session before its close finished")
		}
		// A still-closing tab does not count toward the tabs kept open.
		if _, _, err := sess.CloseTab(context.Background(), "tab-2"); err != nil {
			t.Fatalf("closing tab-2: %v", err)
		}
		if _, _, err := sess.CloseTab(context.Background(), "tab-1"); !errors.Is(err, ErrLastTab) {
			t.Errorf("closing tab-1 while tab-3 closes = %v, want ErrLastTab", err)
		}

		close(page.release)
		waitFor(t, func() bool {
			_, ok := sess.GetPage("tab-3")
			return !ok
		})
		sess.mu.RLock()
		closing := len(sess.closingTabs)
		sess.mu.RUnlock()
		if closing != 0 {
			t.Errorf("closingTabs has %d entries after the close finished, want 0", closing)
		}
	})
}

// TestCloseTabBackgroundCloseFails abandons a close at its deadline and then
// lets it fail with the page still open: the tab stays tracked and its claim
// is released, so it counts as open again.
func TestCloseTabBackgroundCloseFails(t *testing.T) {
	sess, pages := closeTabSession()
	page := pages["tab-3"]
	page.release = make(chan struct{})
	page.err = errors.New("protocol error")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := sess.CloseTab(ctx, "tab-3"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CloseTab = %v, want the deadline", err)
	}
	close(page.release)
	waitFor(t, func() bool {
		sess.mu.RLock()
		defer sess.mu.RUnlock()
		return len(sess.closingTabs) == 0
	})
	if _, ok := sess.GetPage("tab-3"); !ok || page.IsClosed() {
		t.Error("a tab whose background close failed left the session")
	}
	if n := sess.PageCount(); n != 3 {
		t.Errorf("PageCount = %d, want 3", n)
	}
}

// TestCloseTabConcurrent closes both tabs of a two-tab session at once: the
// second close is refused while the first is still in flight, and the session
// keeps a tab.
func TestCloseTabConcurrent(t *testing.T) {
	t.Run("different tabs", func(t *testing.T) {
		sess := &BrowserSession{ID: "sess-close"}
		release := make(chan struct{})
		for _, id := range []string{"tab-1", "tab-2"} {
			page := newClosePage("https://example.com/" + id)
			page.release = release
			sess.AddPage(id, page)
		}
		sess.ActiveTabID = "tab-1"

		first := make(chan error, 1)
		go func() {
			_, _, err := sess.CloseTab(context.Background(), "tab-1")
			first <- err
		}()
		waitFor(t, func() bool {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			return sess.closingTabs["tab-1"] == 1
		})
		// tab-1's Close is blocked, so only the claim keeps tab-2 open.
		if _, _, err := sess.CloseTab(context.Background(), "tab-2"); !errors.Is(err, ErrLastTab) {
			t.Errorf("closing tab-2 while tab-1 closes = %v, want ErrLastTab", err)
		}
		close(release)
		if err := <-first; err != nil {
			t.Fatalf("closing tab-1: %v", err)
		}
		if n := sess.PageCount(); n != 1 {
			t.Errorf("PageCount = %d, want 1", n)
		}
		if sess.ActiveTabID != "tab-2" {
			t.Errorf("ActiveTabID = %q, want tab-2", sess.ActiveTabID)
		}
	})

	t.Run("same tab twice", func(t *testing.T) {
		sess, pages := closeTabSession()
		release := make(chan struct{})
		pages["tab-3"].release = release
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				_, _, err := sess.CloseTab(context.Background(), "tab-3")
				errs <- err
			}()
		}
		waitFor(t, func() bool {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			return sess.closingTabs["tab-3"] == 2
		})
		close(release)
		for range 2 {
			if err := <-errs; err != nil {
				t.Errorf("CloseTab = %v, want success", err)
			}
		}
		if n := sess.PageCount(); n != 2 || len(sess.closingTabs) != 0 {
			t.Errorf("PageCount = %d, closingTabs %v; want 2 and empty", n, sess.closingTabs)
		}
	})
}
