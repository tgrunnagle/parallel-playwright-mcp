package tools

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"golang.org/x/net/http/httpguts"
)

// refusedHeaderNames are the extraHeaders names session_create refuses,
// matched without regard to case, because they route or frame a request:
// Firefox and WebKit put them on the wire as given, so a page's requests
// could reach another virtual host or carry a body the server misreads.
// Any name starting "Proxy-" is refused too (refusedHeaderPrefix).
var refusedHeaderNames = []string{
	"Host", "Content-Length", "Transfer-Encoding", "Trailer", "TE", "Expect",
	"Connection", "Keep-Alive", "Upgrade",
}

// refusedHeaderPrefix starts every other refused extraHeaders name.
const refusedHeaderPrefix = "Proxy-"

// refusedHeaderList names the refused headers for session_create's
// description.
var refusedHeaderList = strings.Join(refusedHeaderNames, ", ") + ", and any name starting " + refusedHeaderPrefix

// maxReportedHeaderName is the most characters of a header name an error or
// log line repeats.
const maxReportedHeaderName = 64

// headerRefused reports whether session_create refuses the extraHeaders name.
func headerRefused(name string) bool {
	if len(name) >= len(refusedHeaderPrefix) && strings.EqualFold(name[:len(refusedHeaderPrefix)], refusedHeaderPrefix) {
		return true
	}
	return slices.ContainsFunc(refusedHeaderNames, func(refused string) bool { return strings.EqualFold(name, refused) })
}

// reportedHeaderName is name as errors and logs repeat it: cut to
// maxReportedHeaderName characters.
func reportedHeaderName(name string) string {
	if utf8.RuneCountInString(name) <= maxReportedHeaderName {
		return name
	}
	runes := 0
	for i := range name {
		if runes == maxReportedHeaderName {
			return name[:i]
		}
		runes++
	}
	return name
}

// parseExtraHeaders returns the extraHeaders argument as a header map, or nil
// when it is absent or empty. It returns a -32602 error on extraHeaders when
// the argument is not an object, or for the first entry, in name order, that
// is refused (headerRefused), whose name is not a valid HTTP header name,
// whose value is not a string, or whose value holds a control character. The
// error quotes the name, cut to maxReportedHeaderName characters, and never
// the value.
func parseExtraHeaders(args map[string]any) (map[string]string, *mcp.CallToolResult) {
	v, ok := args["extraHeaders"]
	if !ok || v == nil {
		return nil, nil
	}
	raw, ok := v.(map[string]any)
	if !ok {
		return nil, paramErrorResult("extraHeaders", "extraHeaders must be an object of header name to string value")
	}
	if len(raw) == 0 {
		return nil, nil
	}
	headers := make(map[string]string, len(raw))
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		reported := reportedHeaderName(name)
		var reason string
		value, isString := raw[name].(string)
		switch {
		case !httpguts.ValidHeaderFieldName(name):
			reason = fmt.Sprintf("extraHeaders name %q is not a valid HTTP header name", reported)
		case headerRefused(name):
			reason = fmt.Sprintf("extraHeaders may not set %q: the server refuses headers that route or frame a request", reported)
		case !isString:
			reason = fmt.Sprintf("extraHeaders value for %q must be a string", reported)
		case !httpguts.ValidHeaderFieldValue(value):
			reason = fmt.Sprintf("extraHeaders value for %q contains a control character", reported)
		default:
			headers[name] = value
			continue
		}
		slog.Debug("extraHeaders refused", "tool", "session_create", "header", reported)
		return nil, paramErrorResult("extraHeaders", reason)
	}
	return headers, nil
}

// headerValueString returns the string argument name, which the browser sends
// in a request header (userAgent as User-Agent, locale as Accept-Language),
// or "" when it is absent or null. A value of another type, or one holding a
// control character such as a line break, is a -32602 error on name that
// never repeats the value.
func headerValueString(args map[string]any, name string) (string, *mcp.CallToolResult) {
	s, bad := optionalString(args, name)
	if bad != nil {
		return "", bad
	}
	if !httpguts.ValidHeaderFieldValue(s) {
		slog.Debug("header value refused", "tool", "session_create", "parameter", name)
		return "", paramErrorResult(name, name+" contains a control character")
	}
	return s, nil
}
