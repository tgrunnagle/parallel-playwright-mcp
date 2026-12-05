package auth

import (
	"net/netip"
	"net/url"
	"strings"
)

// SecureTransport reports whether u may be used to reach an issuer: it uses
// https, or http on a loopback host so tests can run locally. Configuration
// holds issuer and jwksURI values to it, and the verifier holds a discovered
// jwks_uri and every redirect to it.
func SecureTransport(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return IsLoopbackHost(u.Hostname())
	}
	return false
}

// IsLoopbackHost reports whether host is localhost or a loopback IP address:
// one in 127.0.0.0/8, or ::1.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
