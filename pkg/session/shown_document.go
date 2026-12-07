package session

import (
	"strings"
	"sync"

	"github.com/mxschmitt/playwright-go"
)

// shownDocument records, for one tab, the HTTP status of the response that
// produced the document the tab shows: the shown document. It differs from the
// response page.Goto returned when the page later replaced itself, as when a
// script redirects it. It also records whether that response carried
// Cloudflare's challenge header, cf-mitigated: challenge.
//
// A main-frame navigation response is held as pending until the main frame
// commits a new document. The commit takes the pending status and header when
// the response is for the committed URL, and clears the record when it is not,
// as for about:blank or a data: URL, which have no response. A same-document
// navigation (a fragment change, pushState) and a navigation that commits
// nothing (a download, a 204) leave the record as it was.
type shownDocument struct {
	mu sync.Mutex
	// pendingURL, pendingStatus, and pendingChallenged describe the latest
	// main-frame navigation response no commit has taken yet; hasPending says
	// there is one.
	pendingURL        string
	pendingStatus     int
	pendingChallenged bool
	hasPending        bool
	// status is the shown document's response status; known says there is one.
	status int
	known  bool
	// challenged says the shown document's response carried cf-mitigated:
	// challenge.
	challenged bool
}

// responded records a main-frame navigation response as pending. challenged
// says the response carried cf-mitigated: challenge.
func (d *shownDocument) responded(url string, status int, challenged bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pendingURL, d.pendingStatus, d.pendingChallenged, d.hasPending = url, status, challenged, true
}

// navigated applies the main frame's "navigated" event. The event carries
// newDocument only when the frame committed a new document, and error only
// when the navigation failed.
func (d *shownDocument) navigated(ev map[string]any) {
	if _, failed := ev["error"]; failed {
		return
	}
	newDocument, _ := ev["newDocument"].(map[string]any)
	if newDocument == nil {
		return
	}
	url, _ := ev["url"].(string)

	d.mu.Lock()
	defer d.mu.Unlock()
	fromResponse := newDocument["request"] != nil && d.hasPending && withoutFragment(d.pendingURL) == withoutFragment(url)
	if fromResponse {
		d.status, d.known, d.challenged = d.pendingStatus, true, d.pendingChallenged
	} else {
		d.status, d.known, d.challenged = 0, false, false
	}
	d.hasPending = false
}

// current returns the shown document's status, and false when there is none.
func (d *shownDocument) current() (int, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.status, d.known
}

// isChallenged reports whether the shown document's response carried
// cf-mitigated: challenge.
func (d *shownDocument) isChallenged() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.challenged
}

// cfMitigatedHeader is the response header Cloudflare sets to "challenge" on
// a challenge page.
const cfMitigatedHeader = "cf-mitigated"

// challengeHeader reports whether headers, a response's headers with
// lower-case names, hold cf-mitigated equal to challenge, ignoring case.
func challengeHeader(headers map[string]string) bool {
	return strings.EqualFold(strings.TrimSpace(headers[cfMitigatedHeader]), "challenge")
}

// withoutFragment returns url without its fragment. A navigation response's
// URL has none, while the committed URL keeps the one the navigation asked for.
func withoutFragment(url string) string {
	before, _, _ := strings.Cut(url, "#")
	return before
}

// eventSource is the event method a Frame's implementation has but the Frame
// interface does not list.
type eventSource interface {
	On(name string, handler any)
}

// responseReceived is the context's response listener. It records each
// main-frame navigation response against its page. playwright-go calls it on
// its event dispatch goroutine, so it reads only what the response already
// holds and never waits on the browser: Headers, not AllHeaders.
func (s *BrowserSession) responseReceived(resp playwright.Response) {
	req := resp.Request()
	if req == nil || !req.IsNavigationRequest() {
		return
	}
	// Frame is nil for a service worker request, and for a navigation request
	// sent before its frame was known.
	frame := resp.Frame()
	if frame == nil || frame.ParentFrame() != nil {
		return
	}
	if doc := s.shownDocumentFor(frame.Page()); doc != nil {
		doc.responded(resp.URL(), resp.Status(), challengeHeader(resp.Headers()))
	}
}

// shownDocumentFor returns page's shown-document record, creating it at the
// page's first navigation response. Creating it subscribes the record to the
// main frame's "navigated" event, which reports whether a navigation committed
// a new document, and drops the record when the page closes. A page with no
// record has never had a navigation response, so it has no status to clear.
func (s *BrowserSession) shownDocumentFor(page playwright.Page) *shownDocument {
	if page == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if doc, ok := s.shownDocs[page]; ok {
		return doc
	}
	frame, ok := page.MainFrame().(eventSource)
	if !ok {
		return nil
	}
	doc := &shownDocument{}
	if s.shownDocs == nil {
		s.shownDocs = make(map[playwright.Page]*shownDocument)
	}
	s.shownDocs[page] = doc
	frame.On("navigated", doc.navigated)
	page.OnClose(func(playwright.Page) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.shownDocs[page] == doc {
			delete(s.shownDocs, page)
		}
	})
	return doc
}

// ShownDocumentStatus returns the HTTP status of the response that produced
// the document page now shows. It follows the script redirects that page.Goto's
// response does not. known is false when the shown document had no response
// (about:blank, a data: URL). tracked is false when the session keeps no record
// for page: before the page's first navigation response, once the page has
// closed, and for a page whose main frame cannot report navigations, as in unit
// tests. A tracked page with no known status had no response; only an untracked
// page leaves its status to the caller.
func (s *BrowserSession) ShownDocumentStatus(page playwright.Page) (status int, known, tracked bool) {
	s.mu.RLock()
	doc := s.shownDocs[page]
	s.mu.RUnlock()
	if doc == nil {
		return 0, false, false
	}
	status, known = doc.current()
	return status, known, true
}

// ShownDocumentChallenged reports whether the response that produced the
// document page now shows carried Cloudflare's challenge header, cf-mitigated:
// challenge. It is false for a page the session keeps no record for, and for a
// shown document with no response.
func (s *BrowserSession) ShownDocumentChallenged(page playwright.Page) bool {
	s.mu.RLock()
	doc := s.shownDocs[page]
	s.mu.RUnlock()
	return doc != nil && doc.isChallenged()
}
