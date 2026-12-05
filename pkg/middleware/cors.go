package middleware

import (
	"net/http"
	"slices"
)

// mcpPath is the MCP endpoint. A browser request to it from an origin outside
// the allowlist is refused.
const mcpPath = "/mcp"

// CORS adds Cross-Origin Resource Sharing headers for browser-based clients,
// such as MCP Inspector, whose Origin is on the allowlist.
//
// allowedOrigins lists exact origins (scheme://host[:port]). Empty, the
// default, allows no browser origin.
//
// With auth off, a browser session ID is the only authority over a session,
// so a page from an origin outside the list must not reach the server, even
// one served from loopback:
//   - a request whose Origin is outside the allowlist gets no
//     Access-Control-* headers, and a request to /mcp with that Origin gets
//     403;
//   - a request with no Origin header comes from a non-browser client: it is
//     passed through with no Access-Control-* headers, and an OPTIONS request
//     without one reaches the wrapped handler.
//
// Every response carries Vary: Origin, since whether it carries CORS headers
// depends on the Origin header.
func CORS(allowedOrigins []string, next http.Handler) http.Handler {
	allowed := slices.Clone(allowedOrigins)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")

		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		if !slices.Contains(allowed, origin) {
			if r.URL.Path == mcpPath {
				http.Error(w, "Forbidden: origin not allowed; list it in server.allowedOrigins", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		// When credentials are allowed, the CORS spec requires a specific
		// origin, not a wildcard, so echo the allowed origin back.
		w.Header().Set("Access-Control-Allow-Origin", origin)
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
