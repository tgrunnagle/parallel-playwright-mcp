package tools

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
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
}

// NewURLPolicy returns the policy for the tools.allowPrivateNetwork setting.
func NewURLPolicy(allowPrivateNetwork bool) *URLPolicy {
	return &URLPolicy{AllowPrivateNetwork: allowPrivateNetwork}
}

// urlUse is what a URL is requested for, which decides the schemes accepted.
type urlUse int

const (
	// useBrowser is a URL a browser page loads: navigate, get_links, and
	// navigate_and_extract_text.
	useBrowser urlUse = iota
	// useFetch is a URL fetch downloads with Go's HTTP client.
	useFetch
)

// aboutBlank is the one about: URL the browser tools accept.
const aboutBlank = "about:blank"

// noSchemeReason is the refusal of a URL without a scheme.
const noSchemeReason = "URL has no scheme; start it with https://"

// checkURL parses rawURL and checks it against the rules for use. Its errors
// are [-32602], and it makes no request, so a tool calls it before it touches
// a page or creates a session.
func (p *URLPolicy) checkURL(_ context.Context, rawURL string, use urlUse) (*url.URL, error) {
	if use == useBrowser && rawURL == aboutBlank {
		return &url.URL{Scheme: "about", Opaque: "blank"}, nil
	}
	u, err := url.Parse(rawURL)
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
	}
	return u, nil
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

// parseFetchURL parses rawURL and checks it against checkFetchURL.
func parseFetchURL(rawURL string) (*url.URL, error) {
	var p *URLPolicy
	return p.checkURL(context.Background(), rawURL, useFetch)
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
