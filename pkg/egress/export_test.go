package egress

import "time"

// SetHeaderTimeout sets how long p's listeners opened from now on wait for a
// request's header, so a test need not wait the full 10 seconds.
func SetHeaderTimeout(p *Proxy, d time.Duration) { p.headerTimeout = d }
