package tools

import (
	"bytes"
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

// fetchMaxTextChars is the most text fetch extracts from a PDF. Extraction
// stops there and the text ends with a truncation notice, so a small,
// well-compressed PDF cannot fill the server's memory with its text.
const fetchMaxTextChars = 20 << 20

// fetchMaxTextDescription names fetchMaxTextChars in messages.
const fetchMaxTextDescription = "20M character"

// fetchMaxIndentedBytes is the most re-indenting a JSON body may produce. A
// body whose indented form could be larger, such as a deeply nested one, is
// returned as served.
const fetchMaxIndentedBytes = fetchMaxBodyBytes

// fetchMaxRedirects is the most redirect hops fetch follows.
const fetchMaxRedirects = 10

// restrictedPorts are the ports Chromium refuses to navigate to: the "bad
// ports" of the Fetch standard (https://fetch.spec.whatwg.org/#port-blocking),
// which Chromium's net/base/port_util.cc follows. fetch refuses them too, so it
// reaches no port navigate cannot.
var restrictedPorts = map[int]bool{
	0: true, 1: true, 7: true, 9: true, 11: true, 13: true, 15: true, 17: true,
	19: true, 20: true, 21: true, 22: true, 23: true, 25: true, 37: true, 42: true,
	43: true, 53: true, 69: true, 77: true, 79: true, 87: true, 95: true, 101: true,
	102: true, 103: true, 104: true, 109: true, 110: true, 111: true, 113: true,
	115: true, 117: true, 119: true, 123: true, 135: true, 137: true, 139: true,
	143: true, 161: true, 179: true, 389: true, 427: true, 465: true, 512: true,
	513: true, 514: true, 515: true, 526: true, 530: true, 531: true, 532: true,
	540: true, 548: true, 554: true, 556: true, 563: true, 587: true, 601: true,
	636: true, 989: true, 990: true, 993: true, 995: true, 1719: true, 1720: true,
	1723: true, 2049: true, 3659: true, 4045: true, 4190: true, 5060: true,
	5061: true, 6000: true, 6566: true, 6665: true, 6666: true, 6667: true,
	6668: true, 6669: true, 6679: true, 6697: true, 10080: true,
}

// noTextLayerNotice follows the page markers of a PDF with no extractable text.
const noTextLayerNotice = "[no text layer: this PDF may be scanned images]"

// emptyBodyNotice is the content of a response with an empty body.
const emptyBodyNotice = "[empty response body]"

// fetchTransport is shared by every fetch call so connections are reused. It
// requests gzip and decompresses it itself, so the body limit counts the
// decompressed bytes.
var fetchTransport http.RoundTripper = http.DefaultTransport.(*http.Transport).Clone()

// FetchTool returns the fetch MCP tool definition.
func FetchTool() mcp.Tool {
	return mcp.NewTool("fetch",
		readOnlyPageHints.option(),
		timeoutParam(TimeoutNavigation),
		mcp.WithDescription("Download a URL with an HTTP GET and return its text: a PDF as extracted text with a --- page <n> of <total> --- line before each page (stopping at "+fetchMaxTextDescription+"s with a truncation notice), JSON re-indented, and XML, CSV, HTML, and other text bodies as served, cut at the response budget (read the rest with offset). "+
			"With sessionId the request carries that session's cookies, user agent, and extra headers, and the response's Set-Cookie headers are not saved to the session; without it the request is made from a temporary session that starts without cookies. "+
			"Use it for PDFs, JSON APIs, and other documents a browser downloads instead of rendering; use navigate and extract_text to read a rendered web page. "+
			"A status of 400 or above, a body over "+fetchMaxBodyDescription+", or an unsupported binary type returns a [-32004] error, and the last content block is the source block: url (final URL), httpStatus, contentType, fetchedAt (RFC 3339 UTC), totalChars, and contentHash."),
		mcp.WithString("url",
			mcp.Required(),
			mcp.Description("http or https URL to download"),
		),
		mcp.WithString("sessionId",
			mcp.Description("Browser session whose cookies, user agent, and extra headers the request carries (default: a temporary session)"),
		),
		mcp.WithNumber("maxChars",
			mcp.Description("Maximum characters to return (default and upper bound: the server's response budget)"),
		),
		mcp.WithNumber("offset",
			mcp.Description("Character offset to start from, for reading the next slice of truncated output (default: 0)"),
		),
	)
}

// FetchHandler returns the handler function for fetch.
func FetchHandler(mgr session.BrowserSessionManager, timeoutConfig *TimeoutConfig, responseConfig *ResponseConfig) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		slog.Debug("tool handler called", "tool", "fetch")

		// Apply timeout with navigation category (download plus any PDF extraction)
		args := req.GetArguments()
		ctx, cancel := ApplyTimeout(ctx, args, TimeoutNavigation, timeoutConfig)
		defer cancel()

		mcpSessionID := getMCPSessionID(ctx)

		rawURL := req.GetString("url", "")
		if rawURL == "" {
			slog.Error("missing required url", "tool", "fetch")
			return requiredParamResult("url"), nil
		}
		// The URL is checked before any session is touched, so a refused URL
		// makes no request.
		target, err := parseFetchURL(rawURL)
		if err != nil {
			return errorResult(err), nil
		}

		maxChars, offset, err := textPageParams(args, responseConfig.budget())
		if err != nil {
			return errorResult(err), nil
		}

		sess, closeSession, errResult := fetchSession(ctx, mgr, mcpSessionID, req.GetString("sessionId", ""))
		if errResult != nil {
			return errResult, nil
		}
		defer closeSession()

		resp, err := doFetch(ctx, fetchRequest{
			url:       target,
			userAgent: sessionUserAgent(ctx, sess),
			headers:   sess.ExtraHeaders,
			cookies:   sess.Context,
		})
		if err != nil {
			return errorResult(err), nil
		}

		text, err := fetchedText(ctx, sess.Context, resp)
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
		}), nil
	}
}

// fetchSession returns the session a fetch runs in and the function that
// releases it. With a sessionID it is that session, checked for ownership;
// without one it is a temporary session the release function closes.
func fetchSession(ctx context.Context, mgr session.BrowserSessionManager, mcpSessionID, sessionID string) (*session.BrowserSession, func(), *mcp.CallToolResult) {
	if sessionID != "" {
		sess, ok := mgr.GetSession(mcpSessionID, sessionID)
		if !ok {
			slog.Error("session not found", "tool", "fetch", "sessionID", sessionID)
			return nil, nil, errorResult(errors.NewSessionNotFoundError(sessionID))
		}
		return sess, func() {}, nil
	}

	sess, err := mgr.CreateSession(ctx, mcpSessionID, session.SessionOptions{
		BrowserType: browser.BrowserChromium,
		Headless:    true,
		Temporary:   true,
	})
	if err != nil {
		if result, ok := sessionLimitResult(err); ok {
			slog.Warn("session limit reached", "tool", "fetch", "mcpSessionID", mcpSessionID, "error", err)
			return nil, nil, result
		}
		slog.Error("failed to create temporary session", "tool", "fetch", "error", err)
		return nil, nil, internalErrorResult("Failed to create temporary session: %v", err)
	}
	// The call's context may have expired by the time the session is closed.
	return sess, func() { _ = mgr.CloseSession(context.WithoutCancel(ctx), mcpSessionID, sess.ID) }, nil
}

// parseFetchURL parses rawURL and checks it against checkFetchURL.
func parseFetchURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.NewInvalidParamsError("url", fmt.Sprintf("invalid URL: %v", err))
	}
	if err := checkFetchURL(u); err != nil {
		return nil, err
	}
	return u, nil
}

// checkFetchURL refuses a URL fetch must not request: one whose scheme is not
// http or https, that has no host, or whose port is on Chromium's restricted
// list. It is applied to the URL asked for and to every redirect hop.
func checkFetchURL(u *url.URL) error {
	switch u.Scheme {
	case "http", "https":
	default:
		return errors.NewInvalidParamsError("url", fmt.Sprintf("scheme %q is not supported; only http and https URLs can be fetched", u.Scheme))
	}
	if u.Hostname() == "" {
		return errors.NewInvalidParamsError("url", "URL has no host")
	}
	if p := u.Port(); p != "" {
		port, err := strconv.Atoi(p)
		if err != nil || port < 0 || port > 65535 {
			return errors.NewInvalidParamsError("url", fmt.Sprintf("invalid port %q", p))
		}
		if restrictedPorts[port] {
			return errors.NewInvalidParamsError("url", fmt.Sprintf("port %d is restricted; browsers refuse to connect to it", port))
		}
	}
	return nil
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
	return cookiePathMatches(c.Path, u.Path)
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

// sessionUserAgentJS reads the user agent the page's context sends.
const sessionUserAgentJS = `() => navigator.userAgent`

// sessionUserAgent returns the user agent sess's browser sends, read from its
// active page, so a fetch looks like the session's own requests. When it
// cannot be read within sessionUserAgentTimeout it returns the empty string
// and the request goes out with Go's default user agent.
func sessionUserAgent(ctx context.Context, sess *session.BrowserSession) string {
	page := sess.ActivePage()
	if page == nil {
		return ""
	}
	// page.Evaluate takes no timeout, so it runs in a goroutine bounded by ctx,
	// as in detectSuspectedBlock.
	ch := make(chan string, 1)
	go func() {
		v, err := page.Evaluate(sessionUserAgentJS)
		if err != nil {
			slog.Debug("could not read session user agent", "tool", "fetch", "error", err)
		}
		ua, _ := v.(string)
		ch <- ua
	}()
	timer := time.NewTimer(sessionUserAgentTimeout)
	defer timer.Stop()
	select {
	case ua := <-ch:
		return ua
	case <-timer.C:
		slog.Debug("reading session user agent timed out", "tool", "fetch")
		return ""
	case <-ctx.Done():
		return ""
	}
}

// fetchRequest is one fetch: the URL, and what the session adds to the request.
type fetchRequest struct {
	url       *url.URL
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
	body      []byte
}

// doFetch makes the GET request and reads the body through the size limit. Its
// errors are MCP errors: [-32602] for a refused URL or redirect, [-32003] when
// ctx ends, and [-32004] for a failed request, an HTTP error status, or a body
// over the limit.
func doFetch(ctx context.Context, fr fetchRequest) (*fetchResponse, error) {
	target := fr.url.String()
	transport := fetchTransport
	if fr.cookies != nil {
		transport = sessionCookieTransport{base: fetchTransport, bctx: fr.cookies}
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
		return nil, errors.NewNavigationError(finalURL, fmt.Sprintf("HTTP %d", resp.StatusCode))
	}

	mediaType := ""
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		// A malformed parameter still yields the media type.
		if mt, _, err := mime.ParseMediaType(ct); err == nil || stderrors.Is(err, mime.ErrInvalidMediaParameter) {
			mediaType = strings.ToLower(mt)
		}
	}

	// A declared length over the limit is refused before reading. Otherwise the
	// body is read through the limit, plus one byte to tell a body of exactly
	// the limit from a larger one. A gzip body's declared length is the
	// compressed one, so only the read counts it.
	limitErr := errors.NewNavigationError(finalURL, "response body exceeds the "+fetchMaxBodyDescription+" limit")
	if resp.ContentLength > fetchMaxBodyBytes {
		return nil, limitErr
	}
	var buf bytes.Buffer
	if resp.ContentLength > 0 {
		buf.Grow(int(resp.ContentLength))
	}
	n, err := buf.ReadFrom(io.LimitReader(resp.Body, fetchMaxBodyBytes+1))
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
		body:      buf.Bytes(),
	}, nil
}

// fetchRequestError turns a failed request or body read into an MCP error. A
// redirect refused by checkFetchURL keeps its own error.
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

// fetchedText returns the text of a fetched body: PDF text extracted in the
// browser, JSON re-indented, and other text as served, decoded as UTF-8. Any
// other type is refused with [-32004].
func fetchedText(ctx context.Context, bctx playwright.BrowserContext, resp *fetchResponse) (string, error) {
	switch fetchedKind(resp.mediaType, resp.body) {
	case kindPDF:
		return extractPDFText(ctx, bctx, resp.body, fetchMaxTextChars)
	case kindJSON:
		return indentedJSON(resp.body), nil
	case kindText:
		return strings.ToValidUTF8(string(resp.body), "�"), nil
	default:
		contentType := resp.mediaType
		if contentType == "" {
			contentType = "unknown"
		}
		return "", errors.NewNavigationError(resp.finalURL, fmt.Sprintf("unsupported content type %s; fetch reads PDF, JSON, and text", contentType))
	}
}

// indentedJSON returns body without a leading byte order mark, re-indented.
// A body that is not valid JSON, or whose indented form could pass
// fetchMaxIndentedBytes, is returned as served.
func indentedJSON(body []byte) string {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	if indentedSizeExceeds(body, fetchMaxIndentedBytes) {
		slog.Debug("JSON body returned as served: its indented form is too large", "tool", "fetch", "bytes", len(body))
		return strings.ToValidUTF8(string(body), "�")
	}
	var out bytes.Buffer
	if err := json.Indent(&out, body, "", "  "); err != nil {
		// Not valid JSON despite its type: return it as served.
		return strings.ToValidUTF8(string(body), "�")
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
// PDF header; a body with no type is text when it is valid UTF-8 without NUL
// bytes.
func fetchedKind(mediaType string, body []byte) bodyKind {
	switch {
	case mediaType == "application/pdf" || mediaType == "application/x-pdf":
		return kindPDF
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		return kindJSON
	case strings.HasPrefix(mediaType, "text/"), mediaType == "application/xml", strings.HasSuffix(mediaType, "+xml"):
		return kindText
	case mediaType == "application/octet-stream" || mediaType == "":
		if bytes.HasPrefix(body, pdfMagic) {
			return kindPDF
		}
		if mediaType == "" && utf8.Valid(body) && bytes.IndexByte(body, 0) < 0 {
			return kindText
		}
	}
	return kindUnsupported
}
