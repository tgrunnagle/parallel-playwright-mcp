package session

import (
	"log/slog"

	"github.com/mxschmitt/playwright-go"
)

// BlockableResourceTypes are the resource types a session may block.
var BlockableResourceTypes = []string{"image", "media", "font", "stylesheet"}

// BlockResources registers one route on the browser context that aborts every
// request whose resource type is in types and continues the rest. Each aborted
// request is marked in buffer, so the network log records it as blocked
// rather than failed. Callers register it only when types is non-empty, so
// sessions that block nothing pay no routing cost.
func BlockResources(browserContext playwright.BrowserContext, types []string, buffer *NetworkLogBuffer) error {
	return routeRequests(browserContext, types, nil, buffer)
}

// routeRequests registers the session's one route on the browser context. It
// aborts a request whose host guard refuses, then one whose resource type is
// in types, and continues the rest. Each aborted request is marked in buffer,
// so the network log records it as blocked rather than failed. A nil guard
// judges no host. Routing turns off the browser's HTTP cache for the
// context, so callers register it only when there is something to refuse.
func routeRequests(browserContext playwright.BrowserContext, types []string, guard *hostGuard, buffer *NetworkLogBuffer) error {
	block := make(map[string]bool, len(types))
	for _, t := range types {
		block[t] = true
	}
	return browserContext.Route("**/*", func(route playwright.Route) {
		request := route.Request()
		if guard != nil {
			if refusal, host := guard.refuses(request.URL()); refusal != NotRefused {
				msg := "refused a page request to a private network address"
				if refusal == RefusedUnchecked {
					msg = "refused a page request whose host could not be checked against the URL policy"
				}
				slog.Debug(msg, "host", host, "sessionID", LogID(guard.sessionID))
				guard.noteRefused(request, refusal)
				abortBlocked(route, request, buffer)
				return
			}
		}
		if !block[request.ResourceType()] {
			if err := route.Continue(); err != nil {
				slog.Debug("failed to continue routed request", "url", request.URL(), "error", err)
			}
			return
		}
		abortBlocked(route, request, buffer)
	})
}

// abortBlocked aborts a routed request, marking it in buffer first so its
// failure is logged as blocked.
func abortBlocked(route playwright.Route, request playwright.Request, buffer *NetworkLogBuffer) {
	if buffer != nil {
		buffer.markBlocked(request)
	}
	if err := route.Abort("blockedbyclient"); err != nil {
		if buffer != nil {
			buffer.takeBlocked(request)
		}
		slog.Debug("failed to abort blocked request", "url", request.URL(), "error", err)
	}
}

// watchPage records that page's network activity is logged into b.
func (b *NetworkLogBuffer) watchPage(page playwright.Page) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pages == nil {
		b.pages = make(map[playwright.Page]struct{})
	}
	b.pages[page] = struct{}{}
}

// unwatchPage undoes watchPage and drops the page's outstanding blocked marks:
// once its requestfailed handler is removed, nothing would consume them, and
// a page closing mid-abort may never report the failure at all.
func (b *NetworkLogBuffer) unwatchPage(page playwright.Page) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.pages, page)
	for request, owner := range b.blocked {
		if owner == page {
			delete(b.blocked, request)
		}
	}
}

// markBlocked records that the resource-blocking route is aborting request, so
// its failure is logged as blocked. A request from a page b does not log, or
// with no page (a service worker's), is not marked: no handler would ever
// consume the mark.
func (b *NetworkLogBuffer) markBlocked(request playwright.Request) {
	frame := request.Frame()
	if frame == nil {
		return
	}
	page := frame.Page()
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, logged := b.pages[page]; !logged {
		return
	}
	if b.blocked == nil {
		b.blocked = make(map[playwright.Request]playwright.Page)
	}
	b.blocked[request] = page
}

// takeBlocked reports whether request was marked blocked, and forgets it.
func (b *NetworkLogBuffer) takeBlocked(request playwright.Request) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.blocked[request]
	delete(b.blocked, request)
	return ok
}
