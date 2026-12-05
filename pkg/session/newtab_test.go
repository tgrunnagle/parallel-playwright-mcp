package session

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// TestNewTabTracksPageWithoutActivating opens a tab whose page event has not
// been seen, as the mock context never sends one, so NewTab tracks the page
// itself.
func TestNewTabTracksPageWithoutActivating(t *testing.T) {
	_, sess, _, first := newTabSession(t)

	tabID, page, err := sess.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	if !tabIDPattern.MatchString(tabID) {
		t.Errorf("tab ID = %q, want it to match %s", tabID, tabIDPattern)
	}
	if got, ok := sess.GetPage(tabID); !ok || got != page {
		t.Errorf("GetPage(%q) = %v, %v; want the new page", tabID, got, ok)
	}
	if sess.ActivePage() != first {
		t.Error("the new tab became the active tab")
	}
	tabs := sess.ListPages(context.Background(), testTitleWait)
	if len(tabs) != 2 || tabs[1].TabID != tabID || tabs[1].IsActive {
		t.Errorf("ListPages() = %+v, want the initial tab then the new one, inactive", tabs)
	}

	// Closing the tab stops tracking it.
	page.(*mockPage).fireClose()
	if _, ok := sess.GetPage(tabID); ok {
		t.Error("the new tab is still tracked after it closed")
	}
}

// TestNewTabUsesPageEventID checks that a page the context's page event
// already tracked keeps that tab ID and is tracked once.
func TestNewTabUsesPageEventID(t *testing.T) {
	_, sess, ctx, _ := newTabSession(t)
	page := &mockPage{url: "about:blank"}
	ctx.newPageFunc = func() (playwright.Page, error) {
		ctx.openPage(page)
		return page, nil
	}

	tabID, got, err := sess.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	eventID := tabIDOf(sess, page)
	if got != page || tabID != eventID {
		t.Errorf("NewTab = %q, %v; want the page event's tab %q", tabID, got, eventID)
	}
	if n := sess.PageCount(); n != 2 {
		t.Errorf("PageCount = %d, want 2", n)
	}
	if n := len(page.closeHandlers); n != 1 {
		t.Errorf("page has %d close handlers, want 1", n)
	}
}

// TestNewTabDuringActionIsNotActivated opens a tab while an action's tab watch
// runs: the action must neither switch to it nor claim it. A popup the
// action's page opens while NewTab waits still becomes active and is claimed.
func TestNewTabDuringActionIsNotActivated(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	page := &mockPage{}
	popup := &mockPage{opener: first}
	ctx.newPageFunc = func() (playwright.Page, error) {
		ctx.openPage(popup)
		ctx.openPage(page)
		return page, nil
	}

	watch := sess.WatchTabs(first)
	tabID, _, err := sess.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	if sess.ActivePage() != popup {
		t.Errorf("active tab = %q, want the action's popup %q; the new tab is %q", sess.ActiveTabID, tabIDOf(sess, popup), tabID)
	}
	if _, opened := sess.EndTabWatch(watch); opened != popup {
		t.Errorf("the running action claimed %v, want its popup and not the new tab", opened)
	}
}

// TestNewTabCountsOpensInFlight checks that a NewTab waiting on the browser
// counts toward MaxTabs, so a second call refuses without opening a page.
func TestNewTabCountsOpensInFlight(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	for i := sess.PageCount(); i < MaxTabs-1; i++ {
		ctx.openPage(&mockPage{opener: first})
	}
	release := make(chan struct{})
	var calls atomic.Int32
	ctx.newPageFunc = func() (playwright.Page, error) {
		calls.Add(1)
		<-release
		return &mockPage{}, nil
	}

	firstDone := make(chan error, 1)
	go func() {
		_, _, err := sess.NewTab(context.Background())
		firstDone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for openingCount(sess) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the first NewTab never started opening its page")
		}
		time.Sleep(time.Millisecond)
	}

	if _, _, err := sess.NewTab(context.Background()); !errors.Is(err, ErrTabLimit) {
		t.Errorf("second NewTab = %v, want ErrTabLimit", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("NewPage called %d times, want 1", n)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Errorf("first NewTab: %v", err)
	}
	if n := sess.PageCount(); n != MaxTabs {
		t.Errorf("PageCount = %d, want %d", n, MaxTabs)
	}
}

// TestNewTabPastCapThenTabCloses has the page event close NewTab's page past
// the cap, then another tab close before NewTab looks: NewTab must still
// report the limit rather than track the closing page.
func TestNewTabPastCapThenTabCloses(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	var others []*mockPage
	page := &mockPage{closeCalls: make(chan struct{}, 1)}
	ctx.newPageFunc = func() (playwright.Page, error) {
		for i := sess.PageCount(); i < MaxTabs; i++ {
			other := &mockPage{opener: first}
			others = append(others, other)
			ctx.openPage(other)
		}
		ctx.openPage(page)
		others[0].fireClose()
		return page, nil
	}

	if _, _, err := sess.NewTab(context.Background()); !errors.Is(err, ErrTabLimit) {
		t.Fatalf("NewTab = %v, want ErrTabLimit", err)
	}
	select {
	case <-page.closeCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("the page opened past the limit was not closed")
	}
	if tabIDOf(sess, page) != "" {
		t.Error("the page opened past the limit is tracked")
	}
	if n := openingCount(sess); n != 0 {
		t.Errorf("newTabsOpening = %d, want 0", n)
	}
	sess.mu.RLock()
	defer sess.mu.RUnlock()
	if sess.closingPastCap != nil {
		t.Errorf("closingPastCap = %v, want it cleared", sess.closingPastCap)
	}
}

// TestRemoveTabMovesActiveTab removes a tab that became active when the
// active tab closed: another open tab becomes active, as on a close event.
func TestRemoveTabMovesActiveTab(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	other := &mockPage{}
	ctx.openPage(other)
	tabID, _, err := sess.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	first.fireClose()
	if sess.ActiveTabID != tabID {
		t.Fatalf("ActiveTabID = %q after the active tab closed, want the newest tab %q", sess.ActiveTabID, tabID)
	}

	sess.RemoveTab(tabID)
	if _, ok := sess.GetPage(tabID); ok {
		t.Error("the removed tab is still tracked")
	}
	if sess.ActivePage() != other {
		t.Errorf("ActiveTabID = %q, want the remaining tab %q", sess.ActiveTabID, tabIDOf(sess, other))
	}
}

// openingCount returns sess.newTabsOpening.
func openingCount(sess *BrowserSession) int {
	sess.mu.RLock()
	defer sess.mu.RUnlock()
	return sess.newTabsOpening
}

func TestNewTabAtLimit(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	for i := sess.PageCount(); i < MaxTabs; i++ {
		ctx.openPage(&mockPage{opener: first})
	}
	called := false
	ctx.newPageFunc = func() (playwright.Page, error) {
		called = true
		return &mockPage{}, nil
	}

	if _, _, err := sess.NewTab(context.Background()); !errors.Is(err, ErrTabLimit) {
		t.Errorf("NewTab at the limit = %v, want ErrTabLimit", err)
	}
	if called {
		t.Error("NewTab opened a page at the limit")
	}
}

// TestNewTabLimitReachedWhileOpening fills the session while the page opens:
// the page is closed and not tracked.
func TestNewTabLimitReachedWhileOpening(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	page := &mockPage{closeCalls: make(chan struct{}, 1)}
	ctx.newPageFunc = func() (playwright.Page, error) {
		for i := sess.PageCount(); i < MaxTabs; i++ {
			ctx.openPage(&mockPage{opener: first})
		}
		return page, nil
	}

	if _, _, err := sess.NewTab(context.Background()); !errors.Is(err, ErrTabLimit) {
		t.Fatalf("NewTab = %v, want ErrTabLimit", err)
	}
	select {
	case <-page.closeCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("the page opened past the limit was not closed")
	}
	if tabIDOf(sess, page) != "" {
		t.Error("the page opened past the limit is tracked")
	}
}

func TestNewTabPageError(t *testing.T) {
	_, sess, ctx, _ := newTabSession(t)
	ctx.newPageErr = errors.New("context closed")

	_, _, err := sess.NewTab(context.Background())
	if err == nil || !errors.Is(err, ctx.newPageErr) {
		t.Errorf("NewTab = %v, want it to wrap the NewPage error", err)
	}
	if n := sess.PageCount(); n != 1 {
		t.Errorf("PageCount = %d, want 1", n)
	}
	if n := openingCount(sess); n != 0 {
		t.Errorf("newTabsOpening = %d, want 0", n)
	}
}

// TestNewTabAbandoned ends the call while the browser has not opened the
// page: NewTab returns at once, and the page is closed when it opens.
func TestNewTabAbandoned(t *testing.T) {
	_, sess, ctx, _ := newTabSession(t)
	release := make(chan struct{})
	page := &mockPage{closeCalls: make(chan struct{}, 1)}
	ctx.newPageFunc = func() (playwright.Page, error) {
		<-release
		return page, nil
	}

	callCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _, err := sess.NewTab(callCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("NewTab = %v, want context.DeadlineExceeded", err)
	}

	close(release)
	select {
	case <-page.closeCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("the page that opened after the deadline was not closed")
	}
	if tabIDOf(sess, page) != "" {
		t.Error("the abandoned page is tracked")
	}
	// The open goroutine decrements the count before it hands the page to
	// the close, so the count is settled once the page closed.
	if n := openingCount(sess); n != 0 {
		t.Errorf("newTabsOpening = %d, want 0", n)
	}
}

// TestNewTabPageClosedOnArrival checks that a page closed before NewTab
// registered its close handler is not left tracked.
func TestNewTabPageClosedOnArrival(t *testing.T) {
	_, sess, ctx, _ := newTabSession(t)
	page := &mockPage{closed: true}
	ctx.newPageFunc = func() (playwright.Page, error) { return page, nil }

	if _, _, err := sess.NewTab(context.Background()); err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	if tabIDOf(sess, page) != "" {
		t.Error("a page closed on arrival is tracked")
	}
}

func TestNewTabWithoutContext(t *testing.T) {
	if _, _, err := (&BrowserSession{}).NewTab(context.Background()); err == nil {
		t.Error("NewTab on a session without a context succeeded")
	}
}
