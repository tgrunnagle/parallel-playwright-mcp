package middleware

import (
	"net/http"
	"net/url"
	"slices"
)

// mcpPath is the MCP endpoint. A browser request to it from an origin outside
// the allowlist is refused.
const mcpPath = "/mcp"

// loopbackHosts are the host names whose http origins, on any port, the
// default allowlist admits.
var loopbackHosts = []string{"localhost", "127.0.0.1", "::1"}

// CORS adds Cross-Origin Resource Sharing headers for browser-based clients,
// such as MCP Inspector, whose Origin is on the allowlist.
//
// allowedOrigins lists exact origins (scheme://host[:port]). When it is empty,
// the allowlist is the loopback origins http://localhost, http://127.0.0.1,
// and http://[::1], on any port.
//
// Until principal ownership (#154) lands, a browser session ID is the only
// authority over a session beyond any bearer token auth requires, so a page
// from any other origin must not reach the server:
//   - a request whose Origin is outside the allowlist gets no
//     Access-Control-Allow-* headers, and a request to /mcp with that Origin
//     gets 403;
//   - a request with no Origin header comes from a non-browser client and is
//     not subject to the allowlist.
func CORS(allowedOrigins []string, next http.Handler) http.Handler {
	allowed := slices.Clone(allowedOrigins)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		switch {
		case origin == "":
			// A non-browser client sends no Origin and is not subject to the
			// allowlist.
			w.Header().Set("Access-Control-Allow-Origin", "*")
		case originAllowed(origin, allowed):
			// When credentials are allowed, the CORS spec requires a specific
			// origin, not a wildcard, so echo the allowed origin back.
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		default:
			if r.URL.Path == mcpPath {
				http.Error(w, "Forbidden: origin not allowed", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Credentials", "true")

		// MCP 2026-07-28 clients send MCP-Protocol-Version, Mcp-Method, and
		// Mcp-Name on every POST. Mcp-Session-Id stays for legacy clients.
		w.Header().Set("Access-Control-Allow-Headers",
			"Content-Type, Authorization, Mcp-Session-Id, MCP-Protocol-Version, Mcp-Method, Mcp-Name")

		// Expose the MCP session header so legacy clients can read it, and the
		// auth challenge so browser clients can find the resource metadata.
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, WWW-Authenticate")

		// Cache preflight requests for 1 hour
		w.Header().Set("Access-Control-Max-Age", "3600")

		// Handle preflight OPTIONS requests
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// originAllowed reports whether origin is on the allowlist: an exact match in
// allowed, or, when allowed is empty, an http loopback origin on any port.
func originAllowed(origin string, allowed []string) bool {
	if len(allowed) > 0 {
		return slices.Contains(allowed, origin)
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return slices.Contains(loopbackHosts, u.Hostname())
}
