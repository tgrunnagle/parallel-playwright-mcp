package session

import (
	"net/url"
	"strconv"
	"strings"
)

// ParseURLHost parses rawURL far enough to read its scheme, host, and port.
// It parses the whole URL when Go can. Otherwise it parses only the scheme and
// authority, or for a URL without "//" the part before any query or fragment:
// a path, query, or fragment Go rejects, such as one with a stray "%", is one
// a browser loads as it is. Only the scheme, host, and port of a URL parsed
// that way are meaningful.
func ParseURLHost(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err == nil {
		return u, nil
	}
	head := rawURL
	colon := strings.IndexByte(rawURL, ':')
	if colon > 0 && strings.HasPrefix(rawURL[colon:], "://") {
		start := colon + len("://")
		if end := strings.IndexAny(rawURL[start:], "/?#\\"); end >= 0 {
			head = rawURL[:start+end]
		}
	} else if end := strings.IndexAny(rawURL, "?#"); end >= 0 {
		head = rawURL[:end]
	}
	if head == rawURL {
		return nil, err
	}
	u, headErr := url.Parse(head)
	if headErr != nil {
		return nil, err
	}
	return u, nil
}

// URLPort returns u's port, or the default port of its scheme: 443 for https
// and 80 for any other. It returns -1 for a port too large for an int, the one
// port url.Parse accepts that cannot be read.
func URLPort(u *url.URL) int {
	if p := u.Port(); p != "" {
		if port, err := strconv.Atoi(p); err == nil {
			return port
		}
		return -1
	}
	if u.Scheme == "https" {
		return 443
	}
	return 80
}
