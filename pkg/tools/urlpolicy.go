package tools

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// URLPolicy decides which URLs the tools, and the pages of browser sessions,
// may request. One policy is built from the configuration and shared by
// navigate, get_links, navigate_and_extract_text, fetch, and the session
// manager. A nil *URLPolicy applies the scheme rules only and allows private
// network addresses, which is what tests that serve fixtures from 127.0.0.1
// rely on.
type URLPolicy struct {
	// AllowPrivateNetwork lets tools and pages reach private network
	// addresses. It is the tools.allowPrivateNetwork setting.
	AllowPrivateNetwork bool
	// AllowUpstreamProxy lets fetch send a request through the proxy the
	// environment configures for it while private network addresses are
	// refused. The proxy resolves the host again, so it must itself deny
	// private destinations. It is the tools.allowUpstreamProxy setting.
	AllowUpstreamProxy bool
	// PrivateAddr is the address test: it reports whether a connection to
	// addr on port is to a private network address. nil uses
	// IsPrivateNetworkAddr, which ignores the port. Tests replace it, so one
	// loopback port can stand for a private address and another for a public
	// one.
	PrivateAddr func(addr netip.Addr, port int) bool

	// Lookup resolves a host name; nil uses net.DefaultResolver. Tests
	// replace it, as the egress proxy's tests do.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// ProxyFunc picks the upstream proxy for a fetch request or an egress
	// connection; nil uses http.ProxyFromEnvironment. Tests replace it.
	ProxyFunc func(*http.Request) (*url.URL, error)
}

// NewURLPolicy returns the policy for the tools.allowPrivateNetwork setting.
func NewURLPolicy(allowPrivateNetwork bool) *URLPolicy {
	return &URLPolicy{AllowPrivateNetwork: allowPrivateNetwork}
}

// refusedNavigationReason is the [-32004] reason when the egress proxy
// refused the navigation a browser tool started, as when a redirect or the
// page itself sends it to a private network address.
const refusedNavigationReason = "the page tried to load a private network address, which this server refuses"

// uncheckedNavigationReason is the [-32004] reason when the egress proxy
// refused the navigation a browser tool started because the host could not
// be judged, as when its lookup failed, timed out, or found no such name.
const uncheckedNavigationReason = "the page tried to load a host that could not be resolved to check it against the URL policy"

// unresolvedProxyHostReason is the refusal of a fetch through a proxy whose
// host the server's resolver does not find: the proxy may resolve it to a
// private address, and the server cannot check that.
const unresolvedProxyHostReason = "host cannot be resolved to check it against the URL policy before it is sent to the proxy; the server's tools.allowPrivateNetwork setting is off"

// upstreamProxyReason is the refusal of a fetch the environment would send
// through a proxy while the policy refuses private network addresses and
// tools.allowUpstreamProxy is off: the proxy resolves the host itself, so a
// name the server judged public may reach a private address.
const upstreamProxyReason = "the request would go through the server's proxy, which resolves the host again and so cannot be held to the URL policy; the server's tools.allowUpstreamProxy setting is off"

// privateNetworkReason is the refusal of a URL whose host is a private
// network address. It names the setting that allows them.
const privateNetworkReason = "host resolves to a private network address; the server's tools.allowPrivateNetwork setting is off"

// hostLookupTimeout bounds one host lookup the policy makes.
const hostLookupTimeout = 2 * time.Second

// RefusesPrivateNetwork reports whether p refuses private network
// addresses, which is when the server runs the egress proxy. A nil policy
// allows them.
func (p *URLPolicy) RefusesPrivateNetwork() bool {
	return p != nil && !p.AllowPrivateNetwork
}

// privateNetworkError is the [-32602] refusal of a private network address.
func privateNetworkError() error {
	return errors.NewInvalidParamsError("url", privateNetworkReason)
}

// isPrivate applies the address test to addr and port.
func (p *URLPolicy) isPrivate(addr netip.Addr, port int) bool {
	addr = addr.Unmap()
	if p.PrivateAddr != nil {
		return p.PrivateAddr(addr, port)
	}
	return IsPrivateNetworkAddr(addr)
}

// RefusesHost reports whether a request to host on port goes to a private
// network address while p refuses them. host is an IP literal (IPv6 with or
// without brackets, and the decimal, hex, and octal IPv4 forms browsers
// accept, such as 2130706433), localhost or a name ending .localhost, which
// count as loopback without a lookup, or a name, which is looked up within
// hostLookupTimeout: it is refused when any address it resolves to is
// private. A lookup failure is returned, a name that does not exist included
// (a *net.DNSError with IsNotFound), and the caller decides: fetch refuses it
// through a proxy.
func (p *URLPolicy) RefusesHost(ctx context.Context, host string, port int) (bool, error) {
	if !p.RefusesPrivateNetwork() {
		return false, nil
	}
	addrs, err := p.resolveHost(ctx, host)
	if err != nil {
		return false, err
	}
	for _, addr := range addrs {
		if p.isPrivate(addr, port) {
			return true, nil
		}
	}
	return false, nil
}

// ConnectAddrs returns the addresses the egress proxy may connect to for a
// connection to host on port. host is read as RefusesHost reads it, and a
// name is looked up once, within hostLookupTimeout. While p refuses private
// network addresses, the result is an error wrapping egress.ErrPrivate when
// any address is private; a lookup failure, a name that does not exist
// included, is an error wrapping egress.ErrUnresolved.
func (p *URLPolicy) ConnectAddrs(ctx context.Context, host string, port int) ([]netip.Addr, error) {
	addrs, err := p.resolveHost(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", egress.ErrUnresolved, host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: %s has no address", egress.ErrUnresolved, host)
	}
	if p.RefusesPrivateNetwork() {
		for _, addr := range addrs {
			if p.isPrivate(addr, port) {
				return nil, fmt.Errorf("%w: %s resolves to %s", egress.ErrPrivate, host, addr)
			}
		}
	}
	return addrs, nil
}

// DialControl is the egress proxy's dialer Control: it refuses a private
// network address, with an error wrapping egress.ErrPrivate, before the
// connection is made.
func (p *URLPolicy) DialControl(network, address string, c syscall.RawConn) error {
	if !p.RefusesPrivateNetwork() {
		return nil
	}
	if err := p.dialControl(network, address, c); err != nil {
		return fmt.Errorf("%w: %s", egress.ErrPrivate, address)
	}
	return nil
}

// UpstreamProxy returns the proxy the environment (HTTP_PROXY, HTTPS_PROXY,
// NO_PROXY) picks for a connection to target, or nil for a direct one. While
// p refuses private network addresses and AllowUpstreamProxy is off, a
// connection the environment would proxy is refused with an error wrapping
// egress.ErrUpstreamNotAllowed whose text is upstreamProxyReason.
func (p *URLPolicy) UpstreamProxy(target *url.URL) (*url.URL, error) {
	proxy := http.ProxyFromEnvironment
	if p != nil && p.ProxyFunc != nil {
		proxy = p.ProxyFunc
	}
	u, err := proxy(&http.Request{URL: target})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", egress.ErrUnresolved, err)
	}
	if u != nil && p.RefusesPrivateNetwork() && !p.AllowUpstreamProxy {
		return nil, fmt.Errorf("%w: %s", egress.ErrUpstreamNotAllowed, upstreamProxyReason)
	}
	return u, nil
}

// resolveHost returns the addresses host stands for: an IP literal's own,
// loopback for localhost and names ending .localhost, or a lookup's answer
// within hostLookupTimeout.
func (p *URLPolicy) resolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if addr, ok := parseHostAddr(host); ok {
		return []netip.Addr{addr}, nil
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return []netip.Addr{netip.AddrFrom4([4]byte{127, 0, 0, 1})}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, hostLookupTimeout)
	defer cancel()
	return p.lookupHost(ctx, host)
}

// lookupHost resolves host with p.Lookup, or with net.DefaultResolver.
func (p *URLPolicy) lookupHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if p.Lookup != nil {
		return p.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// privatePrefixes are the private network address ranges.
var privatePrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),        // "this network", the unspecified address included
	netip.MustParsePrefix("10.0.0.0/8"),       // RFC 1918
	netip.MustParsePrefix("100.64.0.0/10"),    // carrier-grade NAT
	netip.MustParsePrefix("127.0.0.0/8"),      // loopback
	netip.MustParsePrefix("169.254.0.0/16"),   // link-local
	netip.MustParsePrefix("172.16.0.0/12"),    // RFC 1918
	netip.MustParsePrefix("192.0.0.0/24"),     // IETF protocol assignments, 192.0.0.192 (a cloud metadata address) included
	netip.MustParsePrefix("192.168.0.0/16"),   // RFC 1918
	netip.MustParsePrefix("198.18.0.0/15"),    // benchmarking, routed inside some private networks
	netip.MustParsePrefix("168.63.129.16/32"), // Azure WireServer, a platform control endpoint reachable from every Azure VM
	netip.MustParsePrefix("224.0.0.0/3"),      // multicast (224.0.0.0/4), reserved (240.0.0.0/4), and broadcast
	netip.MustParsePrefix("::/128"),           // unspecified
	netip.MustParsePrefix("::1/128"),          // loopback
	netip.MustParsePrefix("fc00::/7"),         // unique local
	netip.MustParsePrefix("fe80::/10"),        // link-local
	netip.MustParsePrefix("fec0::/10"),        // site-local, deprecated
	netip.MustParsePrefix("64:ff9b:1::/48"),   // local-use NAT64 (RFC 8215), refused whole since its IPv4 layout varies
	netip.MustParsePrefix("2001::/32"),        // Teredo, refused whole rather than unwrapping the two IPv4 addresses it embeds
	netip.MustParsePrefix("ff00::/8"),         // IPv6 multicast
}

// nat64Prefix is the well-known NAT64 prefix, 64:ff9b::/96.
var nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")

// ipv4TranslatedPrefix is the IPv4-translated (SIIT) prefix, ::ffff:0:0:0/96.
var ipv4TranslatedPrefix = netip.MustParsePrefix("::ffff:0:0:0/96")

// sixToFourPrefix is the 6to4 prefix, 2002::/16.
var sixToFourPrefix = netip.MustParsePrefix("2002::/16")

// IsPrivateNetworkAddr reports whether addr is a private network address:
// loopback, 0.0.0.0/8, RFC 1918, link-local, carrier-grade NAT, 192.0.0.0/24,
// benchmarking (198.18.0.0/15), Azure's WireServer (168.63.129.16),
// multicast, reserved (240.0.0.0/4), broadcast, unique local, site-local, or
// unspecified. An IPv4-mapped, IPv4-compatible, IPv4-translated
// (::ffff:0:0:0/96), well-known NAT64 (64:ff9b::/96), or 6to4 (2002::/16)
// IPv6 address is judged by the IPv4 address it embeds; the local-use NAT64
// block, 64:ff9b:1::/48, and Teredo, 2001::/32, are private as a whole.
func IsPrivateNetworkAddr(addr netip.Addr) bool {
	addr = addr.WithZone("")
	if v4, ok := embeddedIPv4(addr); ok {
		addr = v4
	}
	for _, prefix := range privatePrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// embeddedIPv4 returns the IPv4 address an IPv6 address carries: mapped
// (::ffff:a.b.c.d), compatible (::a.b.c.d, which takes in :: and ::1),
// translated (::ffff:0:a.b.c.d), well-known NAT64, or 6to4.
func embeddedIPv4(addr netip.Addr) (netip.Addr, bool) {
	if !addr.Is6() {
		return netip.Addr{}, false
	}
	if addr.Is4In6() {
		return addr.Unmap(), true
	}
	b := addr.As16()
	switch {
	case [12]byte(b[:12]) == [12]byte{}:
		return netip.AddrFrom4([4]byte(b[12:16])), true
	case ipv4TranslatedPrefix.Contains(addr), nat64Prefix.Contains(addr):
		return netip.AddrFrom4([4]byte(b[12:16])), true
	case sixToFourPrefix.Contains(addr):
		return netip.AddrFrom4([4]byte(b[2:6])), true
	}
	return netip.Addr{}, false
}

// parseHostAddr parses a URL host that is an IP literal: IPv6, bracketed or
// not, or IPv4 in any form the WHATWG URL standard accepts.
func parseHostAddr(host string) (netip.Addr, bool) {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr, true
	}
	return parseLegacyIPv4(host)
}

// parseLegacyIPv4 parses the IPv4 forms browsers accept beyond dotted
// decimal (WHATWG URL standard, "IPv4 parser"): one to four parts, each
// decimal, hex (0x), or octal (leading 0), the last filling the remaining
// bytes, so 2130706433, 0x7f.1, and 0177.0.0.1 are all 127.0.0.1.
func parseLegacyIPv4(host string) (netip.Addr, bool) {
	parts := strings.Split(host, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return netip.Addr{}, false
	}
	nums := make([]uint64, len(parts))
	for i, part := range parts {
		n, ok := parseIPv4Number(part)
		if !ok {
			return netip.Addr{}, false
		}
		nums[i] = n
	}
	last := len(nums) - 1
	for _, n := range nums[:last] {
		if n > 255 {
			return netip.Addr{}, false
		}
	}
	if nums[last] >= 1<<(8*(4-last)) {
		return netip.Addr{}, false
	}
	v := nums[last]
	for i, n := range nums[:last] {
		v += n << (8 * (3 - i))
	}
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), true
}

// parseIPv4Number parses one part of a legacy IPv4 address.
func parseIPv4Number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	base := 10
	switch {
	case len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X"):
		s, base = s[2:], 16
	case len(s) >= 2 && s[0] == '0':
		s, base = s[1:], 8
	}
	if s == "" {
		return 0, true
	}
	n, err := strconv.ParseUint(s, base, 32)
	return n, err == nil
}

// fetchTransport returns the transport a fetch handler sends its requests
// through. It requests gzip and decompresses it itself, so the body limit
// counts the decompressed bytes. When p refuses private network addresses,
// a direct request's dialer refuses to connect to one, so every redirect hop
// and every address a name resolves to is checked as the connection is made.
// A request the environment sends through a proxy, where the dialer sees only
// the proxy, is refused unless p.AllowUpstreamProxy is set; when it is, the
// request has its host looked up and refused by the same rule first, and is
// refused too when the lookup finds no such name, since the proxy's resolver
// may find it. The proxy's own address is not judged.
func (p *URLPolicy) fetchTransport() http.RoundTripper {
	base := http.DefaultTransport.(*http.Transport).Clone()
	if !p.RefusesPrivateNetwork() {
		return base
	}
	proxy := p.ProxyFunc
	if proxy == nil {
		proxy = http.ProxyFromEnvironment
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: p.dialControl}
	direct := base.Clone()
	direct.Proxy = nil
	direct.DialContext = dialer.DialContext
	proxied := base.Clone()
	proxied.Proxy = proxy
	return &policyTransport{policy: p, proxy: proxy, direct: direct, proxied: proxied}
}

// dialControl refuses a connection to a private network address. The dialer
// calls it with the resolved address before it connects.
func (p *URLPolicy) dialControl(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("cannot check the address %q against the URL policy: %w", address, err)
	}
	if p.isPrivate(addrPort.Addr(), int(addrPort.Port())) {
		return privateNetworkError()
	}
	return nil
}

// policyTransport sends a fetch request directly, through a dialer that
// refuses private network addresses, or, when the policy allows an upstream
// proxy, through the proxy after checking the request's host itself.
type policyTransport struct {
	policy  *URLPolicy
	proxy   func(*http.Request) (*url.URL, error)
	direct  *http.Transport
	proxied *http.Transport
}

// RoundTrip sends req. http.Client calls it for the first request and for
// each redirect hop, so each is checked.
func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyURL, err := t.proxy(req)
	if err != nil {
		return nil, err
	}
	if proxyURL == nil {
		return t.direct.RoundTrip(req)
	}
	if !t.policy.AllowUpstreamProxy {
		return nil, errors.NewInvalidParamsError("url", upstreamProxyReason)
	}
	refused, err := t.policy.RefusesHost(req.Context(), req.URL.Hostname(), session.URLPort(req.URL))
	if session.IsHostNotFound(err) {
		return nil, errors.NewInvalidParamsError("url", unresolvedProxyHostReason)
	}
	if err != nil {
		return nil, errors.NewNavigationError(req.URL.Redacted(), fmt.Sprintf("cannot resolve the host to check it against the URL policy: %v", err))
	}
	if refused {
		return nil, privateNetworkError()
	}
	return t.proxied.RoundTrip(req)
}

// urlUse is what a URL is requested for, which decides the schemes accepted.
type urlUse int

const (
	// useBrowser is a URL a browser page loads: navigate, get_links,
	// navigate_and_extract_text, and tab_new.
	useBrowser urlUse = iota
	// useFetch is a URL fetch downloads with Go's HTTP client.
	useFetch
)

// browserURLParamDescription describes the url parameter of navigate,
// get_links, navigate_and_extract_text, and tab_new: the URLs the policy
// accepts and how the rest are refused.
const browserURLParamDescription = "http or https URL, data: URL, or about:blank. Any other scheme, or a host that is a private network address (loopback, localhost, RFC 1918, link-local) while the server's tools.allowPrivateNetwork setting is off, returns [-32602] before the page is touched, and every connection the page makes to such an address, by redirect, script, WebSocket, service worker, or subresource, is refused"

// aboutBlank is the one about: URL the browser tools accept.
const aboutBlank = "about:blank"

// noSchemeReason is the refusal of a URL without a scheme.
const noSchemeReason = "URL has no scheme; start it with https://"

// checkURL parses rawURL and checks it against the rules for use. Its errors
// are [-32602]. It makes no request to the URL, so a tool calls it before it
// touches a page or creates a session; for a browser URL, while p refuses
// private network addresses, it may look the host up. A browser URL is parsed
// with session.ParseURLHost, so only its scheme and host are meaningful in
// the URL returned.
func (p *URLPolicy) checkURL(ctx context.Context, rawURL string, use urlUse) (*url.URL, error) {
	if use == useBrowser {
		rawURL = browserURLText(rawURL)
	}
	if use == useBrowser && rawURL == aboutBlank {
		return &url.URL{Scheme: "about", Opaque: "blank"}, nil
	}
	parse := url.Parse
	if use == useBrowser {
		// The browser escapes a stray "%" or other character Go rejects in
		// a path, query, or fragment; only the scheme and host are judged.
		parse = session.ParseURLHost
	}
	u, err := parse(rawURL)
	if err != nil {
		return nil, errors.NewInvalidParamsError("url", fmt.Sprintf("invalid URL: %v", err))
	}
	if u.Scheme == "" {
		return nil, errors.NewInvalidParamsError("url", noSchemeReason)
	}
	switch use {
	case useFetch:
		if err := checkFetchURL(u); err != nil {
			return nil, err
		}
	default:
		if err := checkBrowserURL(u); err != nil {
			return nil, err
		}
		// The session's egress proxy refuses every connection to a private
		// address; testing the host here too gives the common case a clear
		// [-32602]. A host that cannot be judged is left to the proxy, which
		// refuses the connection.
		if (u.Scheme == "http" || u.Scheme == "https") && p.RefusesPrivateNetwork() {
			if refused, err := p.RefusesHost(ctx, u.Hostname(), session.URLPort(u)); err == nil && refused {
				return nil, privateNetworkError()
			}
		}
	}
	return u, nil
}

// browserURLText returns rawURL as the browser reads it: the WHATWG URL
// parser drops leading and trailing C0 controls and spaces, and every tab,
// line feed, and carriage return. A data: URL written over several lines is
// therefore accepted, and "java\tscript:" is judged as the javascript: URL
// the browser would run.
func browserURLText(rawURL string) string {
	rawURL = strings.TrimFunc(rawURL, func(r rune) bool { return r <= ' ' })
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, rawURL)
}

// checkBrowserURL refuses a URL a browser tool must not load: one whose
// scheme is not http, https, or data, or an http or https URL with no host.
// url.Parse lowercases the scheme, so JAVASCRIPT: is refused as javascript:.
func checkBrowserURL(u *url.URL) error {
	switch u.Scheme {
	case "data":
		return nil
	case "http", "https":
		if u.Hostname() == "" {
			return errors.NewInvalidParamsError("url", "URL has no host")
		}
		return nil
	default:
		return errors.NewInvalidParamsError("url", fmt.Sprintf("scheme %q is not supported; use an http or https URL (data: URLs and about:blank are also accepted)", u.Scheme))
	}
}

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

// navigationRefusedResult returns the [-32004] error for a navigation of page
// that failed because the session's egress proxy refused its target or could
// not connect to it, and false when it did not. Call
// sess.TakeRefusedNavigation(page) before the navigation, so an earlier
// refusal is not read as this one's.
func navigationRefusedResult(sess *session.BrowserSession, page playwright.Page, target string) (*mcp.CallToolResult, bool) {
	refusal, detail := sess.TakeRefusedNavigation(page)
	result, ok := refusedNavigationError(target, refusal, detail)
	if ok {
		slog.Warn("navigation refused by the URL policy", "target", target, "reason", refusal.String(), "sessionID", session.LogID(sess.ID))
	}
	return result, ok
}

// refusedNavigationError returns the [-32004] error for a navigation of
// target the egress proxy refused for refusal, and false for
// egress.ReasonNone. detail is the reason for egress.ReasonConnect.
func refusedNavigationError(target string, refusal egress.Reason, detail string) (*mcp.CallToolResult, bool) {
	var reason string
	switch refusal {
	case egress.ReasonPrivate:
		reason = refusedNavigationReason
	case egress.ReasonUnresolved:
		reason = uncheckedNavigationReason
	case egress.ReasonUpstream:
		reason = upstreamProxyReason
	case egress.ReasonConnect:
		reason = detail
	default:
		return nil, false
	}
	return errorResult(errors.NewNavigationError(target, reason)), true
}
