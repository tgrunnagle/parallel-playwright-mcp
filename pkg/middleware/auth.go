package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
)

// TokenVerifier checks a bearer token and returns its principal.
// *auth.Verifier implements it.
type TokenVerifier interface {
	Verify(ctx context.Context, token string) (auth.Principal, error)
}

// Auth admits a request only when it carries a bearer token that verifier
// accepts, and puts the token's principal in the request context. It reads no
// MCP session state: every request is authenticated on its own.
//
// A request with no bearer token gets 401 with a challenge naming
// metadataURL, the server's protected resource metadata (RFC 9728). A rejected
// token gets the same challenge with error="invalid_token". A token whose
// issuer's keys cannot be obtained gets 503.
//
// No part of a token is ever logged. A rejected token logs one debug line with
// the reason and the token's claimed issuer.
func Auth(verifier TokenVerifier, metadataURL string, next http.Handler) http.Handler {
	challenge := `Bearer resource_metadata="` + metadataURL + `"`
	invalid := challenge + `, error="invalid_token"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		principal, err := verifier.Verify(r.Context(), token)
		if err != nil {
			var tokenErr *auth.TokenError
			claimedIssuer := ""
			if errors.As(err, &tokenErr) {
				claimedIssuer = tokenErr.Issuer
			}
			slog.Debug("auth: rejected bearer token", "reason", auth.Reason(err), "iss", claimedIssuer)
			if errors.Is(err, auth.ErrKeysUnavailable) {
				http.Error(w, "Service Unavailable: the token issuer's keys cannot be obtained", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("WWW-Authenticate", invalid)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), principal)))
	})
}

// bearerToken returns the token from an "Authorization: Bearer <token>"
// header, matching the scheme case-insensitively (RFC 9110 § 11.1). A missing
// header, another scheme, or an empty token is reported as no token.
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}
