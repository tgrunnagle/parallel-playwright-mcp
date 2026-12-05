package egress

import (
	"crypto/x509"
	"time"
)

// SetHeaderTimeout sets how long p's listeners opened from now on wait for a
// request's header, so a test need not wait the full 10 seconds.
func SetHeaderTimeout(p *Proxy, d time.Duration) { p.headerTimeout = d }

// SetUpstreamRoots sets the roots p verifies an https upstream proxy's
// certificate against.
func SetUpstreamRoots(p *Proxy, roots *x509.CertPool) { p.upstreamRoots = roots }

// TunnelCount returns how many tunnel connections l holds open, two per
// tunnel.
func TunnelCount(l *Listener) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.tunnels)
}
