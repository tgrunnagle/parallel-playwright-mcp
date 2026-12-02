// Package auth verifies bearer JWTs from configured OAuth and OIDC issuers and
// carries the verified caller, the principal, through request contexts.
package auth

import "context"

// Principal identifies a verified caller: the iss and sub claims of its token.
// The same subject from two issuers is two principals.
type Principal struct {
	Issuer  string
	Subject string
}

type principalKey struct{}

// WithPrincipal returns a copy of ctx carrying p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFromContext returns the principal in ctx, and false when the
// request was not authenticated (for example, auth is off).
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
