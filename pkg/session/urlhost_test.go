package session

import (
	"net/url"
	"testing"
)

// TestParseURLHost checks the scheme, host, and port ParseURLHost reads,
// whether Go parses the whole URL or only its head.
func TestParseURLHost(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		scheme string
		host   string
		port   int
	}{
		{"https://example.com/sale-50%", "https", "example.com", 443},
		{"https://example.com/a?q=50%&b=%zz", "https", "example.com", 443},
		{"https://example.com/#50%", "https", "example.com", 443},
		{"http://example.com:8080/a%zz", "http", "example.com", 8080},
		{`http://host\x%zz`, "http", "host", 80},
		{"http://127.0.0.1?q=%zz#50%", "http", "127.0.0.1", 80},
		{"http://[::1]:9000#50%", "http", "::1", 9000},
		{"data:text/html,50%#50%", "data", "", 80},
		{"data:text/html,a%zz?x#y%", "data", "", 80},
		{"HTTPS://Example.com/%", "https", "Example.com", 443},
		{"http://example.com:99999999999999999999/", "http", "example.com", -1},
	} {
		u, err := ParseURLHost(tc.raw)
		if err != nil {
			t.Errorf("ParseURLHost(%q): %v", tc.raw, err)
			continue
		}
		if u.Scheme != tc.scheme || u.Hostname() != tc.host || URLPort(u) != tc.port {
			t.Errorf("ParseURLHost(%q) = scheme %q host %q port %d; want %q %q %d", tc.raw, u.Scheme, u.Hostname(), URLPort(u), tc.scheme, tc.host, tc.port)
		}
	}

	// A head Go cannot parse either returns the error for the whole URL.
	for _, raw := range []string{"http://[::1/", "http://[::1/%zz", "http://exa mple.com/%zz", "%zz"} {
		_, err := ParseURLHost(raw)
		_, want := url.Parse(raw)
		if err == nil || want == nil || err.Error() != want.Error() {
			t.Errorf("ParseURLHost(%q) error = %v, want %v", raw, err, want)
		}
	}
}
