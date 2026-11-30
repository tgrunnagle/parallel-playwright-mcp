package session

import (
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// DefaultNetworkLogBufferSize is the default maximum number of network log entries.
const DefaultNetworkLogBufferSize = 100

// NetworkLogEntry represents a single captured HTTP request/response.
type NetworkLogEntry struct {
	// Timestamp is when the request was initiated.
	Timestamp time.Time `json:"timestamp"`
	// Method is the HTTP method (GET, POST, etc.).
	Method string `json:"method"`
	// URL is the full request URL.
	URL string `json:"url"`
	// Status is the HTTP response status code (0 if request failed).
	Status int `json:"status"`
	// Duration is the time from request start to response complete.
	Duration time.Duration `json:"duration"`
	// RequestSize is the size of the request body in bytes.
	RequestSize int64 `json:"requestSize"`
	// ResponseSize is the size of the response body in bytes.
	ResponseSize int64 `json:"responseSize"`
	// ResourceType is the type of resource (document, script, image, etc.).
	ResourceType string `json:"resourceType,omitempty"`
	// Blocked is true when the session's resource-blocking route aborted the
	// request (see BlockResources).
	Blocked bool `json:"blocked,omitempty"`
}

// NetworkLogBuffer is a thread-safe circular buffer for network log entries.
// It maintains a fixed maximum size, automatically discarding oldest entries
// when capacity is reached.
type NetworkLogBuffer struct {
	entries []NetworkLogEntry
	maxSize int
	head    int // Index where next entry will be written
	count   int // Number of valid entries (0 to maxSize)
	total   int // Entries ever appended; only increases, Clear included
	// blocked holds requests the resource-blocking route aborted whose
	// requestfailed event has not been logged yet.
	blocked map[playwright.Request]struct{}
	// pages are the pages SetupNetworkLogging logs into this buffer. Only their
	// requests are marked blocked, since only their requestfailed handlers
	// consume the marks.
	pages map[playwright.Page]struct{}
	mu    sync.RWMutex
}

// NewNetworkLogBuffer creates a new NetworkLogBuffer with the specified maximum size.
// If maxSize <= 0, DefaultNetworkLogBufferSize is used.
func NewNetworkLogBuffer(maxSize int) *NetworkLogBuffer {
	if maxSize <= 0 {
		maxSize = DefaultNetworkLogBufferSize
	}
	return &NetworkLogBuffer{
		entries: make([]NetworkLogEntry, maxSize),
		maxSize: maxSize,
	}
}

// Add appends a network log entry to the buffer.
// If the buffer is full, the oldest entry is overwritten.
func (b *NetworkLogBuffer) Add(entry NetworkLogEntry) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.entries[b.head] = entry
	b.head = (b.head + 1) % b.maxSize
	if b.count < b.maxSize {
		b.count++
	}
	b.total++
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

// unwatchPage undoes watchPage.
func (b *NetworkLogBuffer) unwatchPage(page playwright.Page) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.pages, page)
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
		b.blocked = make(map[playwright.Request]struct{})
	}
	b.blocked[request] = struct{}{}
}

// takeBlocked reports whether request was marked blocked, and forgets it.
func (b *NetworkLogBuffer) takeBlocked(request playwright.Request) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.blocked[request]
	delete(b.blocked, request)
	return ok
}

// BlockableResourceTypes are the resource types a session may block.
var BlockableResourceTypes = []string{"image", "media", "font", "stylesheet"}

// BlockResources registers one route on the browser context that aborts every
// request whose resource type is in types and continues the rest. Each aborted
// request is marked in buffer, so the network log records it as blocked
// rather than failed. Callers register it only when types is non-empty, so
// sessions that block nothing pay no routing cost.
func BlockResources(browserContext playwright.BrowserContext, types []string, buffer *NetworkLogBuffer) error {
	block := make(map[string]bool, len(types))
	for _, t := range types {
		block[t] = true
	}
	return browserContext.Route("**/*", func(route playwright.Route) {
		request := route.Request()
		if !block[request.ResourceType()] {
			if err := route.Continue(); err != nil {
				slog.Debug("failed to continue routed request", "url", request.URL(), "error", err)
			}
			return
		}
		if buffer != nil {
			buffer.markBlocked(request)
		}
		if err := route.Abort("blockedbyclient"); err != nil {
			if buffer != nil {
				buffer.takeBlocked(request)
			}
			slog.Debug("failed to abort blocked request", "url", request.URL(), "error", err)
		}
	})
}

// Total returns the number of entries ever appended to the buffer. It only
// increases: eviction and Clear do not lower it, so it marks a point in the
// stream that Since can read from.
func (b *NetworkLogBuffer) Total() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.total
}

// Since returns, in chronological order, the entries appended after the buffer's
// Total was mark and still held. Entries evicted since then are not returned.
func (b *NetworkLogBuffer) Since(mark int) []NetworkLogEntry {
	b.mu.RLock()
	defer b.mu.RUnlock()

	n := min(b.total-mark, b.count)
	if n <= 0 {
		return []NetworkLogEntry{}
	}
	result := make([]NetworkLogEntry, n)
	start := (b.head - n + b.maxSize) % b.maxSize
	for i := range n {
		result[i] = b.entries[(start+i)%b.maxSize]
	}
	return result
}

// Entries returns up to limit entries in chronological order (oldest first).
// If limit <= 0, all entries are returned.
func (b *NetworkLogBuffer) Entries(limit int) []NetworkLogEntry {
	b.mu.RLock()
	defer b.mu.RUnlock()

	if b.count == 0 {
		return []NetworkLogEntry{}
	}

	// Determine how many entries to return
	n := b.count
	if limit > 0 && limit < n {
		n = limit
	}

	result := make([]NetworkLogEntry, n)

	// Calculate start index for reading (oldest entry we want)
	// Skip (count - n) oldest entries if limit is less than count
	startOffset := b.count - n
	startIndex := (b.head - b.count + startOffset + b.maxSize) % b.maxSize

	for i := 0; i < n; i++ {
		result[i] = b.entries[(startIndex+i)%b.maxSize]
	}

	return result
}

// Clear removes all entries from the buffer. Total is unchanged.
func (b *NetworkLogBuffer) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.head = 0
	b.count = 0
}

// Len returns the current number of entries in the buffer.
func (b *NetworkLogBuffer) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.count
}

// pendingRequest tracks an in-flight HTTP request for duration calculation.
type pendingRequest struct {
	StartTime    time.Time
	Method       string
	URL          string
	RequestSize  int64
	ResourceType string
}

// SetupNetworkLogging attaches request/response event listeners to a page
// and routes captured network activity to the provided buffer.
// Returns a cleanup function that removes the event listeners.
//
// IMPORTANT: The response and requestfailed handler bodies are dispatched in
// goroutines to avoid deadlocking the playwright-go driver. The driver dispatches
// events synchronously on its message loop, so calling a Playwright method that
// round-trips to the driver (like response.HeadersArray()) from within an event
// handler would block the loop waiting for a reply that can never be processed.
// The request handler is the exception; see its comment.
func SetupNetworkLogging(page playwright.Page, buffer *NetworkLogBuffer) func() {
	if buffer == nil {
		return func() {} // No-op if buffer is nil
	}

	// Pending requests are keyed by the Request object itself: playwright-go
	// returns the same instance from Response.Request(), so this pairs each
	// response with exactly its own request, even when identical requests are
	// in flight at once.
	pending := make(map[playwright.Request]*pendingRequest)
	var mu sync.Mutex

	// Handler for request events. Unlike the other handlers this runs
	// synchronously: everything it reads (method, URL, resource type, post data)
	// comes from the request's initializer, with no driver round-trip, so it
	// cannot deadlock the driver. It must be synchronous because the driver
	// delivers "request" before "response" on the same loop, and the pending
	// entry has to exist before the response handler looks it up.
	requestHandler := func(request playwright.Request) {
		var requestSize int64
		if postData, err := request.PostDataBuffer(); err == nil && postData != nil {
			requestSize = int64(len(postData))
		}

		mu.Lock()
		pending[request] = &pendingRequest{
			StartTime:    time.Now(),
			Method:       request.Method(),
			URL:          request.URL(),
			RequestSize:  requestSize,
			ResourceType: request.ResourceType(),
		}
		mu.Unlock()
	}

	// Handler for response events - dispatched in goroutine to avoid driver deadlock
	responseHandler := func(response playwright.Response) {
		go func() {
			request := response.Request()

			mu.Lock()
			pendingReq, found := pending[request]
			if found {
				delete(pending, request)
			}
			mu.Unlock()

			// Calculate duration if we have the matching request
			var duration time.Duration
			var requestSize int64
			var resourceType string
			var timestamp time.Time

			if found {
				duration = time.Since(pendingReq.StartTime)
				requestSize = pendingReq.RequestSize
				resourceType = pendingReq.ResourceType
				timestamp = pendingReq.StartTime
			} else {
				// Request wasn't tracked, use current time and what we can get from response
				resourceType = request.ResourceType()
				timestamp = time.Now()
			}

			// Get response size from Content-Length header.
			// Note: We intentionally don't fall back to reading the response body for size
			// because response.Body() is a blocking operation that would wait for the entire
			// response to be received, potentially causing significant delays for large
			// responses or slow connections. The Content-Length header provides the size
			// without this overhead. For responses without Content-Length (e.g., chunked
			// transfer encoding), ResponseSize will be 0.
			var responseSize int64
			headers, err := response.HeadersArray()
			if err == nil {
				for _, h := range headers {
					if strings.EqualFold(h.Name, "content-length") {
						if size, parseErr := strconv.ParseInt(h.Value, 10, 64); parseErr == nil {
							responseSize = size
						}
						break
					}
				}
			}

			entry := NetworkLogEntry{
				Timestamp:    timestamp,
				Method:       request.Method(),
				URL:          response.URL(),
				Status:       response.Status(),
				Duration:     duration,
				RequestSize:  requestSize,
				ResponseSize: responseSize,
				ResourceType: resourceType,
			}

			buffer.Add(entry)
		}()
	}

	// Handler for failed requests - dispatched in goroutine to avoid driver deadlock
	requestFailedHandler := func(request playwright.Request) {
		go func() {
			mu.Lock()
			pendingReq, found := pending[request]
			if found {
				delete(pending, request)
			}
			mu.Unlock()

			// Record failed request with status 0
			var requestSize int64
			var resourceType string
			var timestamp time.Time

			if found {
				requestSize = pendingReq.RequestSize
				resourceType = pendingReq.ResourceType
				timestamp = pendingReq.StartTime
			} else {
				resourceType = request.ResourceType()
				timestamp = time.Now()
			}

			entry := NetworkLogEntry{
				Timestamp:    timestamp,
				Method:       request.Method(),
				URL:          request.URL(),
				Status:       0, // No response received
				Duration:     0,
				RequestSize:  requestSize,
				ResponseSize: 0,
				ResourceType: resourceType,
				Blocked:      buffer.takeBlocked(request),
			}

			buffer.Add(entry)
		}()
	}

	// Attach event listeners
	buffer.watchPage(page)
	page.On("request", requestHandler)
	page.On("response", responseHandler)
	page.On("requestfailed", requestFailedHandler)

	// Return cleanup function
	return func() {
		page.RemoveListener("request", requestHandler)
		page.RemoveListener("response", responseHandler)
		page.RemoveListener("requestfailed", requestFailedHandler)
		buffer.unwatchPage(page)
	}
}
