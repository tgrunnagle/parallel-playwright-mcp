package session

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// tabIDPattern is the form of every generated tab ID.
var tabIDPattern = regexp.MustCompile(`^tab-[0-9a-f]{8}$`)

// TestGenerateTabID checks the ID format, and that a session's worth of IDs
// do not repeat. With 32 random bits, MaxTabs draws repeat with a chance near
// 4e-8; newTabIDLocked handles a repeat in any case.
func TestGenerateTabID(t *testing.T) {
	const n = MaxTabs
	seen := make(map[string]bool, n)
	for range n {
		id := generateTabID()
		if !tabIDPattern.MatchString(id) {
			t.Fatalf("generateTabID() = %q, want it to match %s", id, tabIDPattern)
		}
		if seen[id] {
			t.Fatalf("generateTabID() returned %q twice in %d calls", id, n)
		}
		seen[id] = true
	}
}

func TestCreateSessionTracksInitialTab(t *testing.T) {
	_, sess, ctx, first := newTabSession(t)

	if sess.Pages == nil {
		t.Fatal("Pages is nil after CreateSession")
	}
	if !tabIDPattern.MatchString(sess.ActiveTabID) {
		t.Errorf("ActiveTabID = %q, want it to match %s", sess.ActiveTabID, tabIDPattern)
	}
	if got, ok := sess.GetPage(sess.ActiveTabID); !ok || got != first {
		t.Errorf("GetPage(ActiveTabID) = %v, %v; want the initial page", got, ok)
	}
	tabs := sess.ListPages(context.Background(), testTitleWait)
	if len(tabs) != 1 || tabs[0].TabID != sess.ActiveTabID || !tabs[0].IsActive {
		t.Errorf("ListPages() = %+v, want the initial tab, active", tabs)
	}

	// A tab the page opens later gets a generated ID too.
	ctx.openPage(&mockPage{url: "http://h/popup", opener: first})
	tabs = sess.ListPages(context.Background(), testTitleWait)
	if len(tabs) != 2 {
		t.Fatalf("ListPages() returned %d tabs, want 2", len(tabs))
	}
	if !tabIDPattern.MatchString(tabs[1].TabID) || tabs[1].TabID == tabs[0].TabID {
		t.Errorf("popup tab ID = %q, want a new ID matching %s", tabs[1].TabID, tabIDPattern)
	}
}

func TestListPages(t *testing.T) {
	t.Run("empty session lists no tabs", func(t *testing.T) {
		tabs := (&BrowserSession{}).ListPages(context.Background(), testTitleWait)
		if tabs == nil || len(tabs) != 0 {
			t.Errorf("ListPages() = %#v, want an empty, non-nil slice", tabs)
		}
	})

	t.Run("lists tabs oldest first with the active one marked", func(t *testing.T) {
		sess := &BrowserSession{}
		sess.AddPage("tab-c", &mockPage{url: "http://h/c", title: "C"})
		sess.AddPage("tab-a", &mockPage{url: "http://h/a", title: "A"})
		sess.AddPage("tab-b", &mockPage{url: "http://h/b", title: "B"})
		sess.SetActiveTab("tab-a")

		want := []TabInfo{
			{TabID: "tab-c", URL: "http://h/c", Title: "C"},
			{TabID: "tab-a", URL: "http://h/a", Title: "A", IsActive: true},
			{TabID: "tab-b", URL: "http://h/b", Title: "B"},
		}
		if got := sess.ListPages(context.Background(), testTitleWait); !slices.Equal(got, want) {
			t.Errorf("ListPages() = %+v, want %+v", got, want)
		}
	})

	t.Run("title that cannot be read is empty", func(t *testing.T) {
		sess := &BrowserSession{}
		sess.AddPage("tab-1", &mockPage{url: "http://h/1", title: "ignored", titleErr: errors.New("page closed")})

		got := sess.ListPages(context.Background(), testTitleWait)
		if len(got) != 1 || got[0].URL != "http://h/1" || got[0].Title != "" {
			t.Errorf("ListPages() = %+v, want one tab with its URL and an empty title", got)
		}
	})

	t.Run("tabs outside the tab order follow in ID order", func(t *testing.T) {
		sess := &BrowserSession{
			Pages: map[string]playwright.Page{
				"tab-z": &mockPage{},
				"tab-y": &mockPage{},
			},
		}
		sess.AddPage("tab-x", &mockPage{})

		var ids []string
		for _, tab := range sess.ListPages(context.Background(), testTitleWait) {
			ids = append(ids, tab.TabID)
		}
		if want := []string{"tab-x", "tab-y", "tab-z"}; !slices.Equal(ids, want) {
			t.Errorf("ListPages() IDs = %v, want %v", ids, want)
		}
	})

	t.Run("reads titles without holding the session lock", func(t *testing.T) {
		busy := &mockPage{title: "busy", titleBlock: make(chan struct{})}
		sess := &BrowserSession{}
		sess.AddPage("tab-busy", busy)

		listed := make(chan []TabInfo, 1)
		go func() { listed <- sess.ListPages(context.Background(), testTitleWait) }()
		waitFor(t, func() bool { return busy.titleCalls.Load() == 1 })

		// A new tab is tracked under the write lock while the title read waits.
		added := make(chan struct{})
		go func() {
			sess.AddPage("tab-new", &mockPage{})
			close(added)
		}()
		select {
		case <-added:
		case <-time.After(2 * time.Second):
			t.Fatal("AddPage blocked while ListPages waited for a title")
		}

		close(busy.titleBlock)
		if got := <-listed; len(got) != 1 || got[0].Title != "busy" {
			t.Errorf("ListPages() = %+v, want the one tab it copied, with its title", got)
		}
	})

	t.Run("a busy tab's title is left empty once wait passes", func(t *testing.T) {
		busy := &mockPage{url: "http://h/busy", title: "busy", titleBlock: make(chan struct{})}
		defer close(busy.titleBlock)
		sess := &BrowserSession{}
		sess.AddPage("tab-1", &mockPage{url: "http://h/1", title: "One"})
		sess.AddPage("tab-busy", busy)
		sess.AddPage("tab-3", &mockPage{url: "http://h/3", title: "Three"})

		start := time.Now()
		got := sess.ListPages(context.Background(), 50*time.Millisecond)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("ListPages took %v with a 50ms wait", elapsed)
		}
		want := []TabInfo{
			{TabID: "tab-1", URL: "http://h/1", Title: "One"},
			{TabID: "tab-busy", URL: "http://h/busy"},
			{TabID: "tab-3", URL: "http://h/3", Title: "Three"},
		}
		if !slices.Equal(got, want) {
			t.Errorf("ListPages() = %+v, want %+v", got, want)
		}
	})

	t.Run("one title read in flight per page", func(t *testing.T) {
		busy := &mockPage{title: "busy", titleBlock: make(chan struct{})}
		answering := &mockPage{title: "ok"}
		sess := &BrowserSession{}
		sess.AddPage("tab-busy", busy)
		sess.AddPage("tab-ok", answering)

		inFlight := func() int {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			return len(sess.titleReads)
		}
		const listings = 5
		for range listings {
			sess.ListPages(context.Background(), time.Millisecond)
			// Let the answering page's read finish, so the next listing starts
			// a new one for it while the busy page's read is still running.
			waitFor(t, func() bool { return inFlight() == 1 })
		}
		if got := busy.titleCalls.Load(); got != 1 {
			t.Errorf("busy page Title called %d times over %d listings, want 1", got, listings)
		}
		if got := answering.titleCalls.Load(); got != listings {
			t.Errorf("answering page Title called %d times over %d listings, want %d", got, listings, listings)
		}

		// Once the read finishes, the next listing gets the title.
		close(busy.titleBlock)
		waitFor(t, func() bool { return inFlight() == 0 })
		if got := sess.ListPages(context.Background(), testTitleWait); got[0].Title != "busy" {
			t.Errorf("ListPages() after the read finished = %+v, want the busy tab's title", got)
		}
	})

	t.Run("a busy tab's title is left empty once ctx ends", func(t *testing.T) {
		busy := &mockPage{title: "busy", titleBlock: make(chan struct{})}
		defer close(busy.titleBlock)
		sess := &BrowserSession{}
		sess.AddPage("tab-busy", busy)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		got := sess.ListPages(ctx, time.Minute)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("ListPages took %v after a 50ms ctx", elapsed)
		}
		if len(got) != 1 || got[0].Title != "" {
			t.Errorf("ListPages() = %+v, want one tab with an empty title", got)
		}
	})

	t.Run("a nil page entry is listed without a URL or title", func(t *testing.T) {
		sess := &BrowserSession{Pages: map[string]playwright.Page{"tab-nil": nil}}

		want := []TabInfo{{TabID: "tab-nil"}}
		if got := sess.ListPages(context.Background(), testTitleWait); !slices.Equal(got, want) {
			t.Errorf("ListPages() = %+v, want %+v", got, want)
		}
	})

	t.Run("a tab removed during its title read is cleared once the read ends", func(t *testing.T) {
		busy := &mockPage{title: "busy", titleBlock: make(chan struct{})}
		sess := &BrowserSession{}
		sess.AddPage("tab-busy", busy)

		sess.ListPages(context.Background(), time.Millisecond)
		sess.RemovePage("tab-busy")
		if got := sess.ListPages(context.Background(), testTitleWait); len(got) != 0 {
			t.Errorf("ListPages() after RemovePage = %+v, want no tabs", got)
		}

		close(busy.titleBlock)
		waitFor(t, func() bool {
			sess.mu.RLock()
			defer sess.mu.RUnlock()
			return len(sess.titleReads) == 0
		})
	})

	t.Run("ListPages and activePageInfo share a page's title read", func(t *testing.T) {
		busy := &mockPage{url: "http://h/busy", title: "busy", titleBlock: make(chan struct{})}
		sess := &BrowserSession{}
		sess.AddPage("tab-busy", busy)
		sess.SetActiveTab("tab-busy")

		sess.ListPages(context.Background(), time.Millisecond)
		if url, title := sess.activePageInfo(context.Background(), time.Millisecond); url != "http://h/busy" || title != "" {
			t.Errorf("activePageInfo() = %q, %q; want the URL and no title", url, title)
		}
		if got := busy.titleCalls.Load(); got != 1 {
			t.Errorf("busy page Title called %d times, want 1 shared read", got)
		}

		close(busy.titleBlock)
		if _, title := sess.activePageInfo(context.Background(), testTitleWait); title != "busy" {
			t.Errorf("activePageInfo() title after the read finished = %q, want busy", title)
		}
	})
}

func TestNewTabIDLockedSkipsTakenIDs(t *testing.T) {
	sess := &BrowserSession{}
	sess.AddPage("tab-taken", &mockPage{})
	ids := []string{"tab-taken", "tab-taken", "tab-free"}
	calls := 0
	generate := func() string {
		calls++
		return ids[calls-1]
	}

	if got := sess.newTabIDLocked(generate); got != "tab-free" {
		t.Errorf("newTabIDLocked() = %q, want tab-free", got)
	}
	if calls != 3 {
		t.Errorf("generator called %d times, want 3", calls)
	}
}

func TestActivePageInfoEmptyTitleOnError(t *testing.T) {
	sess := &BrowserSession{}
	sess.AddPage("tab-1", &mockPage{url: "http://h/1", title: "ignored", titleErr: errors.New("page closed")})
	sess.SetActiveTab("tab-1")

	if url, title := sess.activePageInfo(context.Background(), testTitleWait); url != "http://h/1" || title != "" {
		t.Errorf("activePageInfo() = %q, %q; want the URL and an empty title", url, title)
	}
}

func TestTabPageInfo(t *testing.T) {
	t.Run("reads the tab's URL and title", func(t *testing.T) {
		sess := &BrowserSession{}
		sess.AddPage("tab-1", &mockPage{url: "http://h/1", title: "One"})
		sess.AddPage("tab-2", &mockPage{url: "http://h/2", title: "Two"})
		sess.SetActiveTab("tab-1")

		url, title, ok := sess.TabPageInfo(context.Background(), "tab-2", testTitleWait)
		if !ok || url != "http://h/2" || title != "Two" {
			t.Errorf("TabPageInfo(tab-2) = %q, %q, %v; want http://h/2, Two, true", url, title, ok)
		}
	})

	t.Run("unknown tab", func(t *testing.T) {
		sess := &BrowserSession{}
		sess.AddPage("tab-1", &mockPage{url: "http://h/1", title: "One"})
		if url, title, ok := sess.TabPageInfo(context.Background(), "tab-9", testTitleWait); ok || url != "" || title != "" {
			t.Errorf("TabPageInfo(tab-9) = %q, %q, %v; want empty and false", url, title, ok)
		}
	})

	t.Run("title that cannot be read is empty", func(t *testing.T) {
		sess := &BrowserSession{}
		sess.AddPage("tab-1", &mockPage{url: "http://h/1", title: "ignored", titleErr: errors.New("page closed")})
		if url, title, ok := sess.TabPageInfo(context.Background(), "tab-1", testTitleWait); !ok || url != "http://h/1" || title != "" {
			t.Errorf("TabPageInfo(tab-1) = %q, %q, %v; want the URL, an empty title, and true", url, title, ok)
		}
	})

	t.Run("title not given before the wait passes is empty", func(t *testing.T) {
		busy := &mockPage{url: "http://h/busy", title: "late", titleBlock: make(chan struct{})}
		defer close(busy.titleBlock)
		sess := &BrowserSession{}
		sess.AddPage("tab-1", busy)

		start := time.Now()
		url, title, ok := sess.TabPageInfo(context.Background(), "tab-1", 50*time.Millisecond)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("TabPageInfo took %v with a 50ms wait", elapsed)
		}
		if !ok || url != "http://h/busy" || title != "" {
			t.Errorf("TabPageInfo(tab-1) = %q, %q, %v; want the URL, an empty title, and true", url, title, ok)
		}
	})
}

// testTitleWait bounds title reads in tests whose pages answer at once.
const testTitleWait = 5 * time.Second

// waitFor polls cond until it holds or two seconds pass.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 2s")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTabHelpersOnZeroValueSession(t *testing.T) {
	sess := &BrowserSession{}

	if sess.ActivePage() != nil {
		t.Error("ActivePage() on a zero-value session is not nil")
	}
	if sess.SetActiveTab("") {
		t.Error("SetActiveTab(\"\") on a zero-value session succeeded")
	}
	if sess.RemovePage("tab-1") != nil {
		t.Error("RemovePage on a zero-value session returned a page")
	}
	if _, ok := sess.GetPage("tab-1"); ok {
		t.Error("GetPage on a zero-value session found a page")
	}
	if n := sess.PageCount(); n != 0 {
		t.Errorf("PageCount() = %d, want 0", n)
	}

	page := &mockPage{}
	sess.AddPage("tab-1", page)
	if got, ok := sess.GetPage("tab-1"); !ok || got != page {
		t.Errorf("GetPage after AddPage on a zero-value session = %v, %v; want the page", got, ok)
	}

	logged := &BrowserSession{}
	logged.AddPageWithLogging("tab-1", page)
	if logged.PageCount() != 1 {
		t.Errorf("PageCount after AddPageWithLogging on a zero-value session = %d, want 1", logged.PageCount())
	}
}

func TestTabHelpersRemoveActiveTab(t *testing.T) {
	sess := &BrowserSession{}
	sess.AddPage("tab-1", &mockPage{})
	sess.AddPage("tab-2", &mockPage{})
	sess.SetActiveTab("tab-1")

	if sess.RemovePage("tab-1") == nil {
		t.Fatal("RemovePage on the active tab returned nil")
	}
	// The caller picks the next active tab; RemovePage leaves it alone.
	if sess.ActiveTabID != "tab-1" || sess.ActivePage() != nil {
		t.Errorf("after removing the active tab: ActiveTabID = %q, ActivePage = %v; want tab-1 and nil", sess.ActiveTabID, sess.ActivePage())
	}
	if !sess.SetActiveTab("tab-2") || sess.ActivePage() == nil {
		t.Error("SetActiveTab to the remaining tab failed")
	}
}

func TestTabHelpersConcurrentAccess(t *testing.T) {
	sess := &BrowserSession{}
	var wg sync.WaitGroup
	for i := range 20 {
		id := fmt.Sprintf("tab-%d", i)
		wg.Go(func() {
			sess.AddPage(id, &mockPage{url: "http://h/" + id})
			sess.SetActiveTab(id)
			_ = sess.ListPages(context.Background(), testTitleWait)
			_ = sess.ActivePage()
			if i%2 == 0 {
				sess.RemovePage(id)
			}
		})
	}
	wg.Wait()

	if n := len(sess.ListPages(context.Background(), testTitleWait)); n != 10 {
		t.Errorf("ListPages() returned %d tabs after concurrent adds and removes, want 10", n)
	}
}
