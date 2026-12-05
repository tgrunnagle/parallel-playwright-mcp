package tools

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/zlib"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// fetchMaxBodyBytes is the most fetch reads of a response body, counted after
// decompression. A larger body fails the call rather than being cut, so a
// partial document is never returned as the whole.
const fetchMaxBodyBytes = 20 << 20

// fetchMaxBodyDescription names fetchMaxBodyBytes in messages.
const fetchMaxBodyDescription = "20 MB"

// fetchMaxTextBytes is the most text fetch extracts from a PDF, counted as
// UTF-8. Extraction stops there and the text ends with a truncation notice,
// so a small, well-compressed PDF cannot fill the server's memory with its
// text.
const fetchMaxTextBytes = 20 << 20

// fetchMaxIndentedBytes is the most re-indenting a JSON body may produce. A
// body whose indented form could be larger, such as a deeply nested one, is
// returned as served.
const fetchMaxIndentedBytes = fetchMaxBodyBytes

// fetchMaxRedirects is the most redirect hops fetch follows.
const fetchMaxRedirects = 10

// emptyBodyNotice is the content of a response with an empty body.
const emptyBodyNotice = "[empty response body]"

// FetchTool returns the fetch MCP tool definition.
func FetchTool() mcp.Tool {
	return mcp.NewTool("fetch",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Download a URL with an HTTP GET and return its text: a PDF as extracted text with a --- page <n> of <total> --- line before each page (stopping at "+byteSizeDescription(fetchMaxTextBytes)+" of text with a truncation notice, and as one [no text layer: ...] line when no page has text), JSON re-indented, and XML, CSV, HTML, and other text bodies as served, cut at the response budget (read the rest with offset); "+
			"text is decoded to UTF-8 from its byte order mark, Content-Type charset, or HTML <meta> declaration, else read as UTF-8 when valid and as windows-1252 otherwise; a body of any media type, application/octet-stream included, is read as text when it is valid UTF-8 without control characters or starts with a byte order mark. "+
			"With sessionId the request carries that session's cookies, user agent, and extra headers, and the response's Set-Cookie headers are not saved to the session; without it the request carries no cookies, sends the user agent a new Chromium session would, and opens a temporary browser session only to read a PDF. "+
			"Use it for PDFs, JSON APIs, and other documents a browser downloads instead of rendering"+
			wrapClause("; use ", workflowList("and", "navigate", "extract_text"), " to read a rendered web page")+"; to read part of a long PDF, read pageCount from the source block, then call again with pages, such as \"57\" or \"57-60\": only those pages are extracted, and totalChars, contentHash, offset, and maxChars apply to their text, while pages on a body that is not a PDF, or starting past the last page, returns [-32602]. "+
			"Only http and https URLs are fetched, ports Chromium refuses are refused too, and a host that resolves to a private network address (loopback, localhost, RFC 1918, link-local) is refused when the connection is made while the server's tools.allowPrivateNetwork setting is off; up to "+strconv.Itoa(fetchMaxRedirects)+" redirects are followed, each checked by the same rules, with a refused URL or redirect returning [-32602]; a status of 400 or above returns a [-32004] error naming the status and final URL, with the response's Retry-After value and the start of its body when that is text, and a hint for the status; a body over "+fetchMaxBodyDescription+", a content encoding other than gzip or deflate, a body that is not text, or a PDF that cannot be opened (password-protected, damaged, or not a PDF) returns a [-32004] error; and the last content block is the source block: url (final URL), httpStatus, contentType, fetchedAt (RFC 3339 UTC), totalChars, contentHash, and for a PDF pageCount."),
		mcp.WithString("url",
			mcp.Required(),
			mcp.Description("http or https URL to download"),
		),
		mcp.WithString("sessionId",
			mcp.Description("Browser session whose cookies, user agent, and extra headers the request carries (default: none; the request carries no cookies)"),
		),
		mcp.WithNumber("maxChars",
			mcp.Description("Maximum characters to return (default and upper bound: the server's response budget)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Character offset to start from, for reading the next slice of truncated output (default: 0)"),
		),
		mcp.WithString("pages",
			mcp.Description("PDF pages to extract, counted from 1: one page, such as \"57\", or one inclusive range, such as \"57-60\"; a range ending past the last page is cut to it (default: every page). Read the page count from pageCount in the source block"),
		),
	)
}

// fetchSlotOperation names the wait for a fetch slot in a timeout error.
const fetchSlotOperation = "waiting for a fetch slot"

// The settings the fetch slots come from, named in warnings.
const (
	fetchLimitTotalSetting = "session.maxTotal"
	fetchLimitShareSetting = "session.maxPerPrincipal"
)

// FetchOptions configures the fetch tool. A nil *FetchOptions sends the
// built-in Chromium user agent and sets no concurrency limit.
type FetchOptions struct {
	// UserAgent returns the user agent a session-less fetch sends. It must not
	// launch a browser or wait on one. Nil, or a function returning "", sends
	// browser.BuiltinUserAgent(browser.BrowserChromium). The server passes
	// browser.UserAgentFunc for Chromium.
	UserAgent func() string
	// MaxConcurrent is the most fetches that run at once, with or without a
	// sessionId; a call over it waits for a fetch slot within its timeout.
	// Zero or less is no limit. The server sets it to session.maxTotal.
	MaxConcurrent int
	// MaxConcurrentPerPrincipal is the most fetches one principal runs at
	// once, its share of MaxConcurrent; a call over it waits the same way.
	// Zero or less is no share. The server sets it to session.maxPerPrincipal
	// with auth on, and to 0 with auth off.
	MaxConcurrentPerPrincipal int
}

// fetchSlots bounds the fetches that run at once, server-wide and per
// principal, and logs the calls that time out waiting.
type fetchSlots struct {
	opts   FetchOptions
	slots  *principalLimiter
	warner *limitWarner
}

// newFetchSlots returns the fetch slots opts sets; nil opts set no limit.
func newFetchSlots(opts *FetchOptions) *fetchSlots {
	var o FetchOptions
	if opts != nil {
		o = *opts
	}
	return &fetchSlots{
		opts:   o,
		slots:  newPrincipalLimiter(o.MaxConcurrent, o.MaxConcurrentPerPrincipal),
		warner: &limitWarner{attrs: []any{"tool", "fetch"}},
	}
}

// acquire waits for a fetch slot for ctx's principal and returns the function
// that releases it. When ctx ends first it returns [-32003] naming the wait.
func (s *fetchSlots) acquire(ctx context.Context) (func(), error) {
	release, tier, err := s.slots.acquire(ctx, principalOf(ctx))
	if err == nil {
		return release, nil
	}
	setting, value := fetchLimitTotalSetting, s.opts.MaxConcurrent
	if tier == tierShare {
		setting, value = fetchLimitShareSetting, s.opts.MaxConcurrentPerPrincipal
	}
	s.warner.refused(ctx, setting, value, "no fetch slot became free before the call's deadline", "fetch calls timed out waiting for a fetch slot")
	return nil, errors.WrapTimeoutError(fetchSlotOperation, 0, err)
}

// FetchHandler returns the handler function for fetch.
// policy decides which URLs and addresses it may reach; nil applies the scheme
// and port rules only. opts sets the user agent and the fetch slots; nil sets
// no limit.
func FetchHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig, policy *URLPolicy, opts *FetchOptions) server.ToolHandlerFunc {
	// The transport belongs to the handler and is shared by its calls, so
	// connections are reused.
	transport := policy.fetchTransport()
	slots := newFetchSlots(opts)
	var userAgent func() string
	if opts != nil {
		userAgent = opts.UserAgent
	}
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "fetch")

		// Apply timeout with navigation category (download plus any PDF extraction)
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		rawURL := req.GetString("url", "")
		if rawURL == "" {
			slog.Error("missing required url", "tool", "fetch")
			return requiredParamResult("url"), nil
		}
		// The URL is checked before any session is touched, so a refused URL
		// makes no request.
		target, err := policy.checkURL(ctx, rawURL, useFetch)
		if err != nil {
			return errorResult(err), nil
		}

		maxChars, offset, err := textPageParams(args, responseConfig.budget())
		if err != nil {
			return errorResult(err), nil
		}
		pages, err := pdfPagesParam(args)
		if err != nil {
			return errorResult(err), nil
		}

		fr := fetchRequest{url: target, transport: transport}
		// bctx is the browser context a PDF's text is extracted in: the
		// session's, or for a session-less fetch, a temporary session's
		// opened only once the body is known to be a PDF.
		var bctx playwright.BrowserContext
		sessionID := req.GetString("sessionId", "")
		getSession := func() (*session.BrowserSession, *mcp.CallToolResult) {
			sess, ok := mgr.GetSession(ctx, sessionID)
			if !ok {
				slog.Error("session not found", "tool", "fetch", "sessionID", session.LogID(sessionID))
				return nil, errorResult(errors.NewSessionNotFoundError(sessionID))
			}
			return sess, nil
		}
		// An unknown session is refused before the wait for a slot.
		if sessionID != "" {
			if _, notFound := getSession(); notFound != nil {
				return notFound, nil
			}
		}

		// Every fetch holds a slot, with a session or without, from here until
		// the handler returns, PDF extraction included: each may hold a body
		// and its text up to the fetch limits.
		release, err := slots.acquire(ctx)
		if err != nil {
			return errorResult(err), nil
		}
		defer release()

		if sessionID != "" {
			// Looked up again after the wait, which can last the call's whole
			// timeout: a session closed meanwhile is not found, rather than
			// fetched for without its cookies.
			sess, notFound := getSession()
			if notFound != nil {
				return notFound, nil
			}
			ua, err := sessionUserAgent(ctx, sess)
			if err != nil {
				return errorResult(err), nil
			}
			fr.userAgent = ua
			fr.headers = sess.ExtraHeaders
			fr.cookies = sess.Context
			bctx = sess.Context
		} else {
			fr.userAgent = sessionlessUserAgent(userAgent)
		}

		resp, err := doFetch(ctx, fr)
		if err != nil {
			return errorResult(err), nil
		}

		kind := fetchedKind(resp.mediaType, resp.charset, resp.body)
		if kind != kindPDF && !pages.all() {
			return paramErrorResult("pages", "pages applies to PDF documents"), nil
		}
		if kind == kindPDF && sessionID == "" {
			tmp, closeTmp, errResult := createTemporarySession(ctx, mgr, "fetch", browser.BrowserChromium)
			if errResult != nil {
				return errResult, nil
			}
			defer closeTmp()
			bctx = tmp.Context
		}

		text, pageCount, err := fetchedText(ctx, bctx, kind, resp, pages)
		if err != nil {
			return errorResult(err), nil
		}

		var result *mcp.CallToolResult
		if text == "" && offset == 0 {
			result = mcp.NewToolResultText(emptyBodyNotice)
		} else {
			result = textPageResult(text, offset, maxChars)
		}
		status := resp.status
		return withSourceBlock(result, sourceBlock{
			URL:         resp.finalURL,
			HTTPStatus:  &status,
			ContentType: resp.mediaType,
			FetchedAt:   time.Now().UTC().Format(time.RFC3339),
			TotalChars:  utf8.RuneCountInString(text),
			ContentHash: contentHash(text),
			PageCount:   pageCount,
		}), nil
	}
}

// sessionlessUserAgent returns the user agent a fetch without a session
// sends: userAgent's, or the built-in Chromium entry when userAgent is nil or
// returns "", so the request never goes out with Go's default.
func sessionlessUserAgent(userAgent func() string) string {
	if userAgent != nil {
		if ua := userAgent(); ua != "" {
			return ua
		}
	}
	return browser.BuiltinUserAgent(browser.BrowserChromium)
}

// sessionCookieTransport adds a browser context's cookies to each request it
// sends, so every redirect hop carries the session's cookies for that hop's
// URL. It writes the Cookie header itself, with the values byte for byte as
// the browser sends them, rather than through net/http's cookie jar, which
// rewrites values holding quotes, commas, spaces, or other bytes. The
// response's Set-Cookie headers are never written back to the session.
type sessionCookieTransport struct {
	base http.RoundTripper
	bctx playwright.BrowserContext
}

// RoundTrip sends req, on a copy carrying the session's cookies for its URL.
func (t sessionCookieTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := sessionCookieHeader(t.bctx, req.URL)
	if header == "" {
		return t.base.RoundTrip(req)
	}
	// A RoundTripper must not change the request it is given.
	out := req.Clone(req.Context())
	out.Header.Set("Cookie", header)
	return t.base.RoundTrip(out)
}

// sessionCookieHeader returns the Cookie header the browser would send to u
// from bctx's cookies, or "" when there are none. A failure to read them is
// logged and sends none.
func sessionCookieHeader(bctx playwright.BrowserContext, u *url.URL) string {
	cookies, err := bctx.Cookies(u.String())
	if err != nil {
		slog.Warn("could not read session cookies for fetch", "tool", "fetch", "url", u.Redacted(), "error", err)
		return ""
	}
	matched := make([]playwright.Cookie, 0, len(cookies))
	for _, c := range cookies {
		if cookieMatches(c, u) {
			matched = append(matched, c)
		}
	}
	// Longer paths first, as RFC 6265 §5.4 and the browser order them.
	sort.SliceStable(matched, func(i, j int) bool { return len(matched[i].Path) > len(matched[j].Path) })
	var b strings.Builder
	for _, c := range matched {
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		b.WriteString(c.Name)
		b.WriteString("=")
		b.WriteString(c.Value)
	}
	return b.String()
}

// cookieMatches applies the domain and path rules of RFC 6265 §5.4 to a
// cookie Playwright returned for u. Playwright's own filter treats every
// cookie as a domain cookie and matches paths by bare prefix, so it lets a
// host-only cookie through to subdomains and a cookie for /app through to
// /apppublic; the browser sends neither.
func cookieMatches(c playwright.Cookie, u *url.URL) bool {
	host := u.Hostname()
	if domain, ok := strings.CutPrefix(c.Domain, "."); ok {
		// A domain cookie: the host is the domain or a subdomain of it.
		if !strings.EqualFold(host, domain) && !hasSuffixFold(host, "."+domain) {
			return false
		}
	} else if !strings.EqualFold(host, c.Domain) {
		// A host-only cookie, which Chromium reports without the leading dot.
		return false
	}
	// The browser compares the path as it appears in the URL, percent-encoded.
	return cookiePathMatches(c.Path, u.EscapedPath())
}

// cookiePathMatches is the path-match of RFC 6265 §5.1.4.
func cookiePathMatches(cookiePath, requestPath string) bool {
	if requestPath == "" {
		requestPath = "/"
	}
	if cookiePath == "" || cookiePath == requestPath {
		return true
	}
	if !strings.HasPrefix(requestPath, cookiePath) {
		return false
	}
	return strings.HasSuffix(cookiePath, "/") || requestPath[len(cookiePath)] == '/'
}

// hasSuffixFold reports whether s ends with suffix, ignoring ASCII case.
func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix)
}

// sessionUserAgentTimeout bounds reading the session's user agent, so a page
// that is busy or mid-navigation does not use up the call's timeout.
const sessionUserAgentTimeout = 2 * time.Second

// sessionUserAgentJS reads the user agent the page's context sends and returns
// it through the bounded return, cut to the transit cap it receives as its
// argument. It is a read script (readScripts).
var sessionUserAgentJS = boundedScript("(root, cap)", "navigator.userAgent")

// sessionUserAgent returns the user agent sess's browser sends, read from its
// active page, so a fetch looks like the session's own requests. The read is
// bounded by sessionUserAgentTimeout as well as ctx. When it fails or times
// out it returns the empty string, logged at Warn, and the request goes out
// with Go's default user agent. A page that altered the built-ins the read
// returns its result with gives errPageAltered, which fails the fetch.
func sessionUserAgent(ctx context.Context, sess *session.BrowserSession) (string, error) {
	page := sess.ActivePage()
	if page == nil {
		return "", nil
	}
	uaCtx, cancel := context.WithTimeout(ctx, sessionUserAgentTimeout)
	defer cancel()
	var v string
	err := readIsolated(onPage(page), scriptUserAgent, minTransitCap, PlaywrightTimeoutFromContext(uaCtx), "reading the session's user agent", &v)
	if err == nil {
		var ua string
		if ua, _, err = readBounded(v, "fetch", sess.ID); err == nil {
			return ua, nil
		}
		if stderrors.Is(err, errPageAltered) {
			return "", err
		}
	}
	if ctx.Err() == nil {
		slog.Warn("could not read session user agent; fetching with Go's default user agent", "tool", "fetch", "sessionID", session.LogID(sess.ID), "error", err)
	}
	return "", nil
}

// fetchRequest is one fetch: the URL, the transport it goes through, and what
// the session adds to the request.
type fetchRequest struct {
	url *url.URL
	// transport sends the request: the handler's, from URLPolicy.fetchTransport.
	transport http.RoundTripper
	userAgent string
	headers   map[string]string
	// cookies is the browser context whose cookies the request carries; nil
	// sends none.
	cookies playwright.BrowserContext
}

// fetchResponse is a fetched response whose status is below 400 and whose body
// is within fetchMaxBodyBytes.
type fetchResponse struct {
	// finalURL is the URL after redirects.
	finalURL string
	status   int
	// mediaType is the Content-Type's media type, lowercased and without
	// parameters; empty when the header is missing or cannot be parsed.
	mediaType string
	// charset is the Content-Type's charset parameter as served; empty when
	// it has none.
	charset string
	body    []byte
}

// doFetch makes the GET request and reads the body through the size limit. Its
// errors are MCP errors: [-32602] for a refused URL or redirect, [-32003] when
// ctx ends, and [-32004] for a failed request, an HTTP error status, or a body
// over the limit.
func doFetch(ctx context.Context, fr fetchRequest) (*fetchResponse, error) {
	target := fr.url.String()
	transport := fr.transport
	if fr.cookies != nil {
		transport = sessionCookieTransport{base: transport, bctx: fr.cookies}
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > fetchMaxRedirects {
				return errors.NewNavigationError(req.URL.String(), fmt.Sprintf("more than %d redirects", fetchMaxRedirects))
			}
			return checkFetchURL(req.URL)
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.NewInvalidParamsError("url", fmt.Sprintf("invalid URL: %v", err))
	}
	req.Header.Set("Accept", "*/*")
	for k, v := range fr.headers {
		// An Accept-Encoding header would stop the transport decompressing the
		// body, so the limit would count compressed bytes and the text would
		// be the compressed body.
		if strings.EqualFold(k, "Accept-Encoding") {
			continue
		}
		req.Header.Set(k, v)
	}
	if fr.userAgent != "" {
		req.Header.Set("User-Agent", fr.userAgent)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fetchRequestError(ctx, target, err)
	}
	defer resp.Body.Close()

	finalURL := resp.Request.URL.String()
	if resp.StatusCode >= 400 {
		slog.Error("fetch returned HTTP error", "tool", "fetch", "url", finalURL, "status", resp.StatusCode)
		return nil, httpStatusError(finalURL, resp)
	}

	mediaType, charsetLabel := parseContentType(resp.Header.Get("Content-Type"))

	// The transport has already decoded gzip and removed its header. A server
	// may still answer with another encoding it was not offered: deflate is
	// decoded here, and any other is refused rather than returned as text.
	var body io.Reader = resp.Body
	switch encoding := contentEncoding(resp.Header); encoding {
	case "", "identity":
	case "deflate":
		dr, err := deflateReader(resp.Body)
		if err != nil {
			return nil, fetchRequestError(ctx, finalURL, err)
		}
		defer dr.Close()
		body = dr
	default:
		slog.Error("fetch response has an unsupported content encoding", "tool", "fetch", "url", finalURL, "encoding", encoding)
		return nil, errors.NewNavigationError(finalURL, `unsupported content encoding "`+cleanRemoteText(encoding, fetchMaxHeaderChars)+`"`)
	}

	// A declared length over the limit is refused before reading. Otherwise the
	// body is read through the limit, plus one byte to tell a body of exactly
	// the limit from a larger one. A compressed body's declared length is the
	// compressed one, so only the read counts the decoded bytes.
	limitErr := errors.NewNavigationError(finalURL, "response body exceeds the "+fetchMaxBodyDescription+" limit")
	if resp.ContentLength > fetchMaxBodyBytes {
		return nil, limitErr
	}
	var buf bytes.Buffer
	if resp.ContentLength > 0 {
		buf.Grow(int(resp.ContentLength))
	}
	n, err := buf.ReadFrom(io.LimitReader(body, fetchMaxBodyBytes+1))
	if err != nil {
		return nil, fetchRequestError(ctx, finalURL, err)
	}
	if n > fetchMaxBodyBytes {
		return nil, limitErr
	}

	return &fetchResponse{
		finalURL:  finalURL,
		status:    resp.StatusCode,
		mediaType: mediaType,
		charset:   charsetLabel,
		body:      buf.Bytes(),
	}, nil
}

// fetchErrorBodyBytes is the most of an HTTP error response's body fetch
// reads, for the excerpt its error quotes.
const fetchErrorBodyBytes = 2048

// fetchErrorExcerptChars is the most characters of an HTTP error response's
// body that its error quotes.
const fetchErrorExcerptChars = 300

// fetchErrorBodyWait is the longest fetch waits for the bytes of an HTTP
// error response's body it reads for the excerpt. The excerpt is optional, so
// a server that stalls the body does not hold the call to its timeout.
const fetchErrorBodyWait = 2 * time.Second

// httpStatusError returns the [-32004] error for a response with a status of
// 400 or above. Its reason is "HTTP <code>", then the Retry-After header as
// retry after "<value>" when the response has one, then the start of the body
// as response began: "<excerpt>" when it is text; both are cleaned with
// cleanRemoteText. Its hint is HTTPStatusHint's for the status.
func httpStatusError(finalURL string, resp *http.Response) *errors.NavigationError {
	reason := "HTTP " + strconv.Itoa(resp.StatusCode)
	if retryAfter := cleanRemoteText(resp.Header.Get("Retry-After"), fetchMaxHeaderChars); retryAfter != "" {
		reason += `, retry after "` + retryAfter + `"`
	}
	if excerpt := errorExcerpt(resp); excerpt != "" {
		reason += `, response began: "` + excerpt + `"`
	}
	navErr := errors.NewNavigationError(finalURL, reason)
	navErr.Hint = errors.HTTPStatusHint(resp.StatusCode)
	return navErr
}

// errorExcerpt returns the start of an HTTP error response's body, from at
// most fetchErrorBodyBytes read within fetchErrorBodyWait, decoded from its
// character set and cleaned with cleanRemoteText. It returns "" when the body
// still has a Content-Encoding (the transport removes gzip's once it has
// decoded it), or when the body is not text: its media type is neither one
// isTextMediaType nor isJSONMediaType names, and what was read fails
// looksLikeText.
func errorExcerpt(resp *http.Response) string {
	if enc := contentEncoding(resp.Header); enc != "" && enc != "identity" {
		return ""
	}
	// Closing the body ends a read the server stalls. A failed read still
	// leaves what arrived, which is enough for an excerpt.
	stop := time.AfterFunc(fetchErrorBodyWait, func() { resp.Body.Close() })
	head, _ := io.ReadAll(io.LimitReader(resp.Body, fetchErrorBodyBytes))
	stop.Stop()
	if len(head) == fetchErrorBodyBytes {
		head = trimCutRune(head)
	}
	mediaType, charsetLabel := parseContentType(resp.Header.Get("Content-Type"))
	if !isTextMediaType(mediaType) && !isJSONMediaType(mediaType) && !looksLikeText(head, charsetLabel) {
		return ""
	}
	return cleanRemoteText(string(decodeText(head, mediaType, charsetLabel)), fetchErrorExcerptChars)
}

// contentEncoding returns a response's Content-Encoding values, joined with
// ", ", trimmed and lowercased; "" when it has none.
func contentEncoding(h http.Header) string {
	return strings.ToLower(strings.TrimSpace(strings.Join(h.Values("Content-Encoding"), ", ")))
}

// parseContentType returns a Content-Type's media type, lowercased, and its
// charset parameter. A malformed parameter still yields the media type; a
// header that cannot be parsed yields neither.
func parseContentType(ct string) (mediaType, charsetLabel string) {
	if ct == "" {
		return "", ""
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil && !stderrors.Is(err, mime.ErrInvalidMediaParameter) {
		return "", ""
	}
	return strings.ToLower(mt), params["charset"]
}

// fetchRequestError turns a failed request or body read into an MCP error. A
// redirect refused by checkFetchURL, and a connection the URL policy refused,
// keep their own error.
func fetchRequestError(ctx context.Context, target string, err error) error {
	var mcpErr errors.MCPError
	if stderrors.As(err, &mcpErr) {
		return mcpErr
	}
	if ctx.Err() != nil {
		slog.Error("fetch timed out", "tool", "fetch", "url", target, "error", err)
		return errors.WrapTimeoutError("fetch of "+target, 0, ctx.Err())
	}
	slog.Error("fetch failed", "tool", "fetch", "url", target, "error", err)
	return errors.WrapNavigationError(target, "", err)
}

// fetchedText returns the text of a fetched body of the given kind: PDF text
// of the pages selected by pages extracted in a page of bctx, JSON
// re-indented, and other text as served, and, for a PDF, the document's page
// count (0 otherwise). JSON and text are first decoded to UTF-8 from their
// character set (see decodeText). Any other kind is refused with [-32004].
func fetchedText(ctx context.Context, bctx playwright.BrowserContext, kind bodyKind, resp *fetchResponse, pages pdfPageRange) (string, int, error) {
	switch kind {
	case kindPDF:
		return extractPDFText(ctx, bctx, resp.body, resp.finalURL, fetchMaxTextBytes, pages)
	case kindJSON:
		return indentedJSON(decodeText(resp.body, resp.mediaType, resp.charset)), 0, nil
	case kindText:
		return string(decodeText(resp.body, resp.mediaType, resp.charset)), 0, nil
	default:
		contentType := resp.mediaType
		if contentType == "" {
			contentType = "unknown"
		}
		return "", 0, errors.NewNavigationError(resp.finalURL, fmt.Sprintf("unsupported content type %s; fetch reads PDF, JSON, and text", contentType))
	}
}

// indentedJSON returns body, already decoded to UTF-8, re-indented. A body
// that is not valid JSON, or whose indented form could pass
// fetchMaxIndentedBytes, is returned as served.
func indentedJSON(body []byte) string {
	if indentedSizeExceeds(body, fetchMaxIndentedBytes) {
		slog.Debug("JSON body returned as served: its indented form is too large", "tool", "fetch", "bytes", len(body))
		return string(body)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, body, "", "  "); err != nil {
		// Not valid JSON despite its type: return it as served.
		return string(body)
	}
	return out.String()
}

// indentedSizeExceeds reports whether json.Indent with a two-space indent
// could write more than limit bytes for body. It adds, to the body's length,
// a newline and the indent after each opening bracket, comma, and closing
// bracket outside strings, and a space after each colon. That is an upper
// bound: Indent writes less for empty containers and drops the body's own
// whitespace. The scan stops as soon as the bound passes limit.
func indentedSizeExceeds(body []byte, limit int) bool {
	size := len(body)
	depth := 0
	inString, escaped := false, false
	for _, c := range body {
		if size > limit {
			return true
		}
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{', '[':
			depth++
			size += 1 + 2*depth
		case ',':
			size += 1 + 2*depth
		case '}', ']':
			if depth > 0 {
				depth--
			}
			size += 1 + 2*depth
		case ':':
			size++
		}
	}
	return size > limit
}

// bodyKind is how fetch turns a body into text.
type bodyKind int

const (
	kindUnsupported bodyKind = iota
	kindPDF
	kindJSON
	kindText
)

// pdfMagic starts every PDF file.
var pdfMagic = []byte("%PDF-")

// fetchedKind classifies a body by its media type. A body served as
// application/octet-stream, or with no type, is a PDF when it starts with the
// PDF header. A body of any other type that is not PDF, JSON, XML, or text/*
// is text when it passes looksLikeText in the declared charsetLabel, so CSV,
// NDJSON, JavaScript, YAML, and text served as application/octet-stream are
// read.
func fetchedKind(mediaType, charsetLabel string, body []byte) bodyKind {
	switch {
	case mediaType == "application/pdf" || mediaType == "application/x-pdf":
		return kindPDF
	case isJSONMediaType(mediaType):
		return kindJSON
	case isTextMediaType(mediaType):
		return kindText
	case (mediaType == "application/octet-stream" || mediaType == "") && bytes.HasPrefix(body, pdfMagic):
		return kindPDF
	case looksLikeText(body, charsetLabel):
		return kindText
	}
	return kindUnsupported
}

// isJSONMediaType reports whether mediaType is application/json or a +json
// type.
func isJSONMediaType(mediaType string) bool {
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// isTextMediaType reports whether mediaType is read as text by its type
// alone: text/*, application/xml, or a +xml type.
func isTextMediaType(mediaType string) bool {
	return strings.HasPrefix(mediaType, "text/") || mediaType == "application/xml" || strings.HasSuffix(mediaType, "+xml")
}

// deflateReader decodes a body served with Content-Encoding deflate: a zlib
// stream, as RFC 9110 defines it, or a raw deflate stream when the zlib header
// is absent, as some servers send it. An empty body stays empty.
func deflateReader(r io.Reader) (io.ReadCloser, error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(2)
	switch {
	case len(head) == 0:
		return io.NopCloser(br), nil
	case len(head) == 2 && isZlibHeader(head):
		return zlib.NewReader(br)
	}
	return flate.NewReader(br), nil
}

// isZlibHeader reports whether h, two bytes, is a zlib header (RFC 1950): the
// deflate method, a window of at most 32 KB, and a check value that makes the
// pair a multiple of 31.
func isZlibHeader(h []byte) bool {
	return h[0]&0x0f == 8 && h[0]>>4 <= 7 && (uint16(h[0])<<8|uint16(h[1]))%31 == 0
}
