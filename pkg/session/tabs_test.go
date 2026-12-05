package session

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// newTabSession creates a session on a mock pool and returns it with its
// context and first page.
func newTabSession(t *testing.T) (BrowserSessionManager, *BrowserSession, *mockBrowserContext, *mockPage) {
	t.Helper()
	mgr := NewManager(&mockBrowserPool{})
	sess, err := mgr.CreateSession(context.Background(), SessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	ctx := sess.Context.(*mockBrowserContext)
	first := sess.ActivePage().(*mockPage)
	return mgr, sess, ctx, first
}

// tabIDOf returns the tab ID tracking page, or "" when it is not tracked.
func tabIDOf(sess *BrowserSession, page playwright.Page) string {
	sess.mu.RLock()
	defer sess.mu.RUnlock()
	for id, p := range sess.Pages {
		if p == page {
			return id
		}
	}
	return ""
}

func TestPageOpenedOutsideActionIsTrackedNotActivated(t *testing.T) {
	mgr, sess, ctx, first := newTabSession(t)

	popup := &mockPage{url: "http://h/popup", opener: first}
	ctx.openPage(popup)

	if got := sess.PageCount(); got != 2 {
		t.Errorf("PageCount = %d, want 2", got)
	}
	if sess.ActivePage() != first {
		t.Error("a tab opened outside an action became the active tab")
	}
	if got, ok := mgr.GetSession(context.Background(), sess.ID); !ok || got.PageCount() != 2 {
		t.Errorf("GetSession = %v, %v; want the session with 2 tabs", got, ok)
	}

	// The same page reported again is not tracked twice.
	ctx.openPage(popup)
	if got := sess.PageCount(); got != 2 {
		t.Errorf("PageCount after a repeated page event = %d, want 2", got)
	}
}

func TestPageOpenedDuringActionBecomesActive(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)

	watch := sess.WatchTabs(first)
	popup := &mockPage{url: "http://h/popup", opener: first}
	ctx.openPage(popup)
	if sess.ActivePage() != popup {
		t.Error("a tab opened during an action did not become the active tab")
	}
	popupID := tabIDOf(sess, popup)
	if id, got := sess.EndTabWatch(watch); got != popup || id != popupID {
		t.Errorf("EndTabWatch = %q, %v; want the opened tab %q and its page", id, got, popupID)
	}
	if sess.WatchingTabs() {
		t.Error("WatchingTabs = true after the only watch ended")
	}
	// A deadline can end the watch before the summary does; the summary must
	// still learn which tab the action opened.
	if id, got := sess.EndTabWatch(watch); got != popup || id != popupID {
		t.Errorf("EndTabWatch on an ended watch = %q, %v; want the opened tab %q and its page", id, got, popupID)
	}

	// After the watch ends, a new tab leaves the active tab alone.
	ctx.openPage(&mockPage{url: "http://h/later", opener: popup})
	if sess.ActivePage() != popup {
		t.Error("a tab opened after the action ended became the active tab")
	}
}

func TestEndTabWatchWithoutTab(t *testing.T) {
	_, sess, _, first := newTabSession(t)
	if id, got := sess.EndTabWatch(sess.WatchTabs(first)); got != nil || id != "" {
		t.Errorf("EndTabWatch with no tab opened = %q, %v; want no tab", id, got)
	}
}

func TestEndTabWatchAfterTabClosed(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	watch := sess.WatchTabs(first)
	popup := &mockPage{opener: first}
	ctx.openPage(popup)
	popup.fireClose()
	if id, got := sess.EndTabWatch(watch); got != nil || id != "" {
		t.Errorf("EndTabWatch after the opened tab closed = %q, %v; want no tab", id, got)
	}
}

func TestClosingActiveTabReturnsToOpener(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)

	watch := sess.WatchTabs(first)
	popup := &mockPage{opener: first}
	ctx.openPage(popup)
	sess.EndTabWatch(watch)

	// A tab opened later, outside any action, is more recent than the opener.
	ctx.openPage(&mockPage{opener: first})

	popup.fireClose()
	if sess.ActivePage() != first {
		t.Error("closing the active tab did not return to the tab that opened it")
	}
	if got := sess.PageCount(); got != 2 {
		t.Errorf("PageCount = %d, want 2", got)
	}
}

func TestClosingActiveTabFallsBackToMostRecent(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)

	a := &mockPage{url: "a", opener: first}
	ctx.openPage(a)
	c := &mockPage{url: "c", opener: first}
	ctx.openPage(c)
	watch := sess.WatchTabs(a)
	b := &mockPage{url: "b", opener: a}
	ctx.openPage(b)
	sess.EndTabWatch(watch)

	// b's opener closes first, so closing b falls back to the newest tab, c.
	a.fireClose()
	if sess.ActivePage() != b {
		t.Fatal("closing an inactive tab changed the active tab")
	}
	b.fireClose()
	if sess.ActivePage() != c {
		t.Errorf("active page = %v, want the most recently opened tab", sess.ActivePage())
	}
}

func TestClosingEveryTabLeavesNoActivePage(t *testing.T) {
	_, sess, _, first := newTabSession(t)
	first.fireClose()
	if sess.ActivePage() != nil {
		t.Error("a session with every tab closed still has an active page")
	}
	if got := sess.PageCount(); got != 0 {
		t.Errorf("PageCount = %d, want 0", got)
	}
}

// TestConcurrentActionsClaimOnlyTheirTabs runs two actions on one session at
// once: a click on one tab that opens a popup, and a hover on another. Only
// the click's watch claims the popup.
func TestConcurrentActionsClaimOnlyTheirTabs(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	other := &mockPage{url: "http://h/other", opener: first}
	ctx.openPage(other)

	click := sess.WatchTabs(first)
	hover := sess.WatchTabs(other)
	popup := &mockPage{url: "http://h/popup", opener: first}
	ctx.openPage(popup)

	if _, got := sess.EndTabWatch(hover); got != nil {
		t.Errorf("the hover's watch claimed %v, want no tab", got)
	}
	if _, got := sess.EndTabWatch(click); got != popup {
		t.Errorf("the click's watch claimed %v, want the popup", got)
	}
	if sess.ActivePage() != popup {
		t.Error("the popup did not become the active tab")
	}
}

// TestTabWithoutRunningOpenerClaimedByAll checks that a tab whose opener no
// action runs on, such as one opened with noopener, is claimed by every
// running action, so it is never activated without a summary reporting it.
func TestTabWithoutRunningOpenerClaimedByAll(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	a := sess.WatchTabs(first)
	b := sess.WatchTabs(first)
	popup := &mockPage{url: "http://h/popup"}
	ctx.openPage(popup)
	_, gotA := sess.EndTabWatch(a)
	_, gotB := sess.EndTabWatch(b)
	if gotA != popup || gotB != popup {
		t.Error("a tab with no opener was not claimed by every running action")
	}
}

// TestPageOrderKeepsOneEntryPerTab checks the bookkeeping pageClosed's
// fallback depends on: adding a page appends its tab ID once, and replacing
// the page under the same ID leaves the order alone.
func TestPageOrderKeepsOneEntryPerTab(t *testing.T) {
	_, sess, _, first := newTabSession(t)
	firstID := tabIDOf(sess, first)

	sess.AddPage("tab-plain", &mockPage{})
	sess.AddPageWithLogging("tab-logged", &mockPage{})
	sess.AddPageWithLogging("tab-logged", &mockPage{})

	want := []string{firstID, "tab-plain", "tab-logged"}
	sess.mu.RLock()
	got := slices.Clone(sess.tabOrder)
	sess.mu.RUnlock()
	if !slices.Equal(got, want) {
		t.Errorf("tabOrder = %v, want %v", got, want)
	}
}

func TestTabCap(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	_, sess, ctx, first := newTabSession(t)

	for i := sess.PageCount(); i < MaxTabs; i++ {
		ctx.openPage(&mockPage{opener: first})
	}
	if got := sess.PageCount(); got != MaxTabs {
		t.Fatalf("PageCount = %d, want %d", got, MaxTabs)
	}

	for i := 0; i < 3; i++ {
		extra := &mockPage{opener: first, closeCalls: make(chan struct{}, 1)}
		ctx.openPage(extra)
		select {
		case <-extra.closeCalls:
		case <-time.After(2 * time.Second):
			t.Fatalf("tab %d past the cap was not closed", i+1)
		}
		if tabIDOf(sess, extra) != "" {
			t.Errorf("tab %d past the cap is tracked", i+1)
		}
	}
	if got := sess.PageCount(); got != MaxTabs {
		t.Errorf("PageCount after tabs past the cap = %d, want %d", got, MaxTabs)
	}
	if n := strings.Count(logs.String(), "session tab limit reached"); n != 1 {
		t.Errorf("logged the tab limit warning %d times after 3 tabs past the cap, want once:\n%s", n, logs.String())
	}
}

// TestCloseSessionWhileTabsClose closes a session while its tabs fire close
// events from other goroutines. Run under -race (task test:race) it checks
// that the close path and the close handlers share Pages safely.
func TestCloseSessionWhileTabsClose(t *testing.T) {
	mgr, sess, ctx, first := newTabSession(t)
	pages := []*mockPage{first}
	for i := 0; i < 10; i++ {
		p := &mockPage{opener: first}
		ctx.openPage(p)
		pages = append(pages, p)
	}

	var wg sync.WaitGroup
	for _, p := range pages {
		wg.Add(1)
		go func(p *mockPage) {
			defer wg.Done()
			p.fireClose()
		}(p)
	}
	if err := mgr.CloseSession(context.Background(), sess.ID); err != nil {
		t.Errorf("CloseSession: %v", err)
	}
	wg.Wait()

	if got := sess.PageCount(); got != 0 {
		t.Errorf("PageCount after every tab closed = %d, want 0", got)
	}
}
