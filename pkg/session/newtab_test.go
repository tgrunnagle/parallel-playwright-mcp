package session

import (
	"context"
	"errors"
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
// runs: the action must neither switch to it nor claim it.
func TestNewTabDuringActionIsNotActivated(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)
	page := &mockPage{}
	ctx.newPageFunc = func() (playwright.Page, error) {
		ctx.openPage(page)
		return page, nil
	}

	watch := sess.WatchTabs(first)
	tabID, _, err := sess.NewTab(context.Background())
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	if sess.ActivePage() != first {
		t.Errorf("active tab = %q, want the initial tab; the new tab %q became active", sess.ActiveTabID, tabID)
	}
	if opened := sess.EndTabWatch(watch); opened != nil {
		t.Error("the running action claimed the new tab")
	}

	// A popup opened by the page once NewTab is done still becomes active.
	watch = sess.WatchTabs(first)
	popup := &mockPage{opener: first}
	ctx.openPage(popup)
	if sess.ActivePage() != popup {
		t.Error("a popup the action opened did not become active after NewTab returned")
	}
	sess.EndTabWatch(watch)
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
