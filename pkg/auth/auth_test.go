package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth/authtest"
)

func TestPrincipalContext(t *testing.T) {
	if _, ok := PrincipalFromContext(context.Background()); ok {
		t.Error("PrincipalFromContext on an empty context reported a principal")
	}
	want := Principal{Issuer: "https://idp.example", Subject: "alice"}
	got, ok := PrincipalFromContext(WithPrincipal(context.Background(), want))
	if !ok || got != want {
		t.Errorf("PrincipalFromContext = %+v, %v; want %+v, true", got, ok, want)
	}
}

func TestDiscoveryURLs(t *testing.T) {
	tests := []struct {
		issuer string
		want   []string
	}{
		{"https://idp.example", []string{
			"https://idp.example/.well-known/openid-configuration",
			"https://idp.example/.well-known/oauth-authorization-server",
		}},
		{"https://idp.example/realms/agents", []string{
			"https://idp.example/realms/agents/.well-known/openid-configuration",
			"https://idp.example/.well-known/oauth-authorization-server/realms/agents",
		}},
		{"https://idp.example/tenant/", []string{
			"https://idp.example/tenant/.well-known/openid-configuration",
			"https://idp.example/.well-known/oauth-authorization-server/tenant",
		}},
	}
	for _, tt := range tests {
		got := discoveryURLs(tt.issuer)
		if len(got) != len(tt.want) || got[0] != tt.want[0] || got[1] != tt.want[1] {
			t.Errorf("discoveryURLs(%q) = %v, want %v", tt.issuer, got, tt.want)
		}
	}
}

// TestVerifierRFC8414Fallback checks that an issuer serving only RFC 8414
// metadata, at the well-known path inserted before its own path, is found.
func TestVerifierRFC8414Fallback(t *testing.T) {
	keys := authtest.NewIssuer(t) // serves the key set and signs tokens
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	issuer := srv.URL + "/tenant"
	mux.HandleFunc("/.well-known/oauth-authorization-server/tenant", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": keys.JWKSURL()})
	})

	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: issuer, Audiences: []string{"aud"}}}, Options{})
	claims := keys.Claims("alice", "aud")
	claims["iss"] = issuer
	p, err := v.Verify(t.Context(), keys.Sign(t, claims))
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if p != (Principal{Issuer: issuer, Subject: "alice"}) {
		t.Errorf("principal = %+v", p)
	}
}

func TestVerifierJWKSURISkipsDiscovery(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}, JWKSURI: iss.JWKSURL()}}, Options{})
	if _, err := v.Verify(t.Context(), iss.Token(t, "alice", "aud")); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if iss.DiscoveryHits() != 0 {
		t.Errorf("discovery requests = %d, want 0 with jwksURI set", iss.DiscoveryHits())
	}
}

func TestVerifierIssuerWithoutAudiencesAcceptsNothing(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL()}}, Options{})
	_, err := v.Verify(t.Context(), iss.Token(t, "alice", "anything"))
	var tokenErr *TokenError
	if !errors.As(err, &tokenErr) || tokenErr.Issuer != iss.URL() {
		t.Fatalf("Verify() error = %v, want a *TokenError naming the issuer", err)
	}
}

// TestVerifierWaitersBoundedByContext checks that while one attempt to obtain
// an issuer's keys hangs, another request for that issuer stops waiting when
// its own context ends, and that once the attempt succeeds every request is
// served from it without a second attempt.
func TestVerifierWaitersBoundedByContext(t *testing.T) {
	keys := authtest.NewIssuer(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var hits atomic.Int64
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		started <- struct{}{}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "jwks_uri": keys.JWKSURL()})
	})

	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: srv.URL, Audiences: []string{"aud"}}}, Options{})
	claims := keys.Claims("alice", "aud")
	claims["iss"] = srv.URL
	token := keys.Sign(t, claims)

	first := make(chan error, 1)
	go func() {
		_, err := v.Verify(t.Context(), token)
		first <- err
	}()
	<-started

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_, err := v.Verify(ctx, token)
	if !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("Verify() while an attempt hangs: error = %v, want ErrKeysUnavailable", err)
	}
	if waited := time.Since(begin); waited > 2*time.Second {
		t.Errorf("Verify() waited %v after its context ended", waited)
	}

	close(release)
	if err := <-first; err != nil {
		t.Fatalf("Verify() that started the attempt: error = %v", err)
	}
	if _, err := v.Verify(t.Context(), token); err != nil {
		t.Fatalf("Verify() after the attempt: error = %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("discovery requests = %d, want 1", n)
	}
}

// TestVerifierRejectsInsecureJWKSURI checks that a discovered jwks_uri on
// plain http to a remote host is refused by the https rule before any fetch.
// The host is under .invalid (RFC 6761), so a regression that fetched it
// still could not reach a real server, and the error would name a failed
// fetch rather than the rule.
func TestVerifierRejectsInsecureJWKSURI(t *testing.T) {
	const insecure = "http://jwks.invalid/jwks"
	keys := authtest.NewIssuer(t)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "jwks_uri": insecure})
	})

	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: srv.URL, Audiences: []string{"aud"}}}, Options{})
	claims := keys.Claims("alice", "aud")
	claims["iss"] = srv.URL
	_, err := v.Verify(t.Context(), keys.Sign(t, claims))
	if !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("Verify() error = %v, want ErrKeysUnavailable", err)
	}
	if want := `jwks_uri "` + insecure + `" must use https`; !strings.Contains(err.Error(), want) {
		t.Errorf("Verify() error = %v, want it to say %s", err, want)
	}
	if strings.Contains(err.Error(), "fetching keys") {
		t.Errorf("Verify() fetched the insecure jwks_uri: %v", err)
	}
}

func TestCheckRedirect(t *testing.T) {
	req := func(raw string) *http.Request {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	via := []*http.Request{req("https://idp.example/jwks")}
	tests := []struct {
		to      string
		wantErr bool
	}{
		{"https://cdn.idp.example/jwks", false},
		{"http://127.0.0.1:8080/jwks", false},
		{"http://cdn.idp.example/jwks", true},
		{"ftp://idp.example/jwks", true},
	}
	for _, tt := range tests {
		if err := checkRedirect(req(tt.to), via); (err != nil) != tt.wantErr {
			t.Errorf("checkRedirect(%s) error = %v, wantErr %v", tt.to, err, tt.wantErr)
		}
	}
}

func TestSecureTransport(t *testing.T) {
	tests := map[string]bool{
		"https://idp.example":       true,
		"http://localhost:9000":     true,
		"http://127.0.0.1":          true,
		"http://[::1]:8080":         true,
		"http://idp.example":        false,
		"http://localhost.evil.com": false,
		"ws://127.0.0.1":            false,
	}
	for raw, want := range tests {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := SecureTransport(u); got != want {
			t.Errorf("SecureTransport(%s) = %v, want %v", raw, got, want)
		}
	}
}

// TestVerifierJWKSBodyCap checks that a key set larger than maxResponseBytes
// is a failed load, read no further than the cap, and that a large key set
// under the cap still loads.
func TestVerifierJWKSBodyCap(t *testing.T) {
	t.Run("over the cap", func(t *testing.T) {
		iss := authtest.NewIssuer(t)
		iss.SetJWKSPadding(2 << 20)
		v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}}}, Options{})
		read := countBodies(t, v)

		_, err := v.Verify(t.Context(), iss.Token(t, "alice", "aud"))
		if !errors.Is(err, ErrKeysUnavailable) {
			t.Fatalf("Verify() error = %v, want ErrKeysUnavailable", err)
		}
		if want := "exceeds the 1048576-byte limit"; !strings.Contains(err.Error(), want) {
			t.Errorf("Verify() error = %v, want it to say %q", err, want)
		}
		if iss.JWKSHits() != 1 {
			t.Errorf("key set requests = %d, want 1", iss.JWKSHits())
		}
		// The discovery document is small; the key set is read to the cap and
		// one byte past it, and no further.
		if n := read.Load(); n > maxResponseBytes+4096 {
			t.Errorf("read %d bytes of response bodies, want no more than the %d-byte cap plus the discovery document", n, maxResponseBytes)
		}
	})

	t.Run("under the cap", func(t *testing.T) {
		iss := authtest.NewIssuer(t)
		iss.SetJWKSPadding(maxResponseBytes / 2)
		v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}}}, Options{})
		if _, err := v.Verify(t.Context(), iss.Token(t, "alice", "aud")); err != nil {
			t.Fatalf("Verify() error = %v", err)
		}
	})
}

// claimCase is a token built from an issuer's valid claims for alice and
// "aud", changed by mutate, and whether Verify should accept it.
type claimCase struct {
	name   string
	mutate func(jwt.MapClaims)
	accept bool
}

// runClaimCases verifies each case against v and checks that every refusal
// is a *TokenError wrapping want.
func runClaimCases(t *testing.T, v *Verifier, iss *authtest.Issuer, want error, cases []claimCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := iss.Claims("alice", "aud")
			tc.mutate(claims)
			p, err := v.Verify(t.Context(), iss.Sign(t, claims))
			if tc.accept {
				if err != nil {
					t.Fatalf("Verify() error = %v, want it accepted", err)
				}
				if p != (Principal{Issuer: iss.URL(), Subject: "alice"}) {
					t.Errorf("principal = %+v", p)
				}
				return
			}
			var tokenErr *TokenError
			if !errors.Is(err, want) || !errors.As(err, &tokenErr) || tokenErr.Issuer != iss.URL() {
				t.Fatalf("Verify() error = %v, want a *TokenError naming the issuer and wrapping %v", err, want)
			}
		})
	}
}

func set(kv ...any) func(jwt.MapClaims) {
	return func(c jwt.MapClaims) {
		for i := 0; i < len(kv); i += 2 {
			c[kv[i].(string)] = kv[i+1]
		}
	}
}

func TestVerifierAllowedClients(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}, AllowedClients: []string{"a"}}}, Options{})
	runClaimCases(t, v, iss, ErrClientNotAllowed, []claimCase{
		{name: "azp a", mutate: set("azp", "a"), accept: true},
		{name: "client_id a", mutate: set("client_id", "a"), accept: true},
		{name: "cid a", mutate: set("cid", "a"), accept: true},
		{name: "appid a", mutate: set("appid", "a"), accept: true},
		{name: "client_id a and azp a", mutate: set("client_id", "a", "azp", "a"), accept: true},
		{name: "azp b", mutate: set("azp", "b")},
		{name: "client_id a with azp b", mutate: set("client_id", "a", "azp", "b")},
		{name: "non-string azp", mutate: set("azp", 7)},
		{name: "array azp", mutate: set("azp", []string{"a"})},
		{name: "null azp", mutate: set("azp", nil)},
		{name: "no client claim", mutate: set()},
		{name: "CID a is not cid", mutate: set("CID", "a")},
		{name: "azp a with CID b", mutate: set("azp", "a", "CID", "b"), accept: true},
	})

	t.Run("no allowedClients", func(t *testing.T) {
		open := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}}}, Options{})
		runClaimCases(t, open, iss, nil, []claimCase{
			{name: "no client claim", mutate: set(), accept: true},
			{name: "azp b", mutate: set("azp", "b"), accept: true},
		})
	})
}

func TestVerifierRequiredScopes(t *testing.T) {
	iss := authtest.NewIssuer(t)
	required := []string{"mcp:use", "x"}
	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}, RequiredScopes: required}}, Options{})
	runClaimCases(t, v, iss, ErrInsufficientScope, []claimCase{
		{name: "scope string", mutate: set("scope", "x mcp:use y"), accept: true},
		{name: "scp string", mutate: set("scp", "mcp:use x"), accept: true},
		{name: "scp array", mutate: set("scp", []string{"x", "mcp:use"}), accept: true},
		{name: "split across scope and scp", mutate: set("scope", "mcp:use", "scp", []string{"x"}), accept: true},
		{name: "one of two", mutate: set("scope", "mcp:use")},
		{name: "prefix is not the scope", mutate: set("scope", "mcp:useful x")},
		{name: "numeric scope", mutate: set("scope", 7)},
		{name: "scope array", mutate: set("scope", []string{"x", "mcp:use"})},
		{name: "scp array with a non-string", mutate: set("scp", []any{"x", "mcp:use", 7})},
		{name: "no scope claim", mutate: set()},
		{name: "roles only", mutate: set("roles", []string{"mcp:use", "x"})},
		{name: "Scope is not scope", mutate: set("Scope", "mcp:use x")},
		{name: "SCP is not scp", mutate: set("SCP", []string{"mcp:use", "x"})},
	})

	t.Run("error carries the required scopes", func(t *testing.T) {
		_, err := v.Verify(t.Context(), iss.Token(t, "alice", "aud"))
		var tokenErr *TokenError
		if !errors.As(err, &tokenErr) || !slices.Equal(tokenErr.RequiredScopes, required) {
			t.Fatalf("Verify() error = %#v, want a *TokenError with RequiredScopes %v", err, required)
		}
		if got := Reason(err); got != "insufficient scope" {
			t.Errorf("Reason() = %q, want %q", got, "insufficient scope")
		}
	})
}

// TestVerifierCheckOrder checks that the token type is judged first, then the
// client, the scope, and sub, so each refusal names the first check a token
// fails.
func TestVerifierCheckOrder(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := NewVerifier(t.Context(), []IssuerConfig{{
		Issuer: iss.URL(), Audiences: []string{"aud"},
		AllowedClients: []string{"a"}, RequiredScopes: []string{"mcp:use"},
	}}, Options{})
	tests := []struct {
		name   string
		mutate func(jwt.MapClaims)
		want   string
	}{
		{"ID token, bad client, no scope, no sub", func(c jwt.MapClaims) { c["nonce"] = "n"; c["azp"] = "b"; delete(c, "sub") }, "not an access token"},
		{"bad client, no scope, no sub", func(c jwt.MapClaims) { c["azp"] = "b"; delete(c, "sub") }, "client not allowed"},
		{"no scope, no sub", func(c jwt.MapClaims) { c["azp"] = "a"; delete(c, "sub") }, "insufficient scope"},
		{"no sub", func(c jwt.MapClaims) { c["azp"] = "a"; c["scope"] = "mcp:use"; delete(c, "sub") }, "missing sub claim"},
	}
	for _, tt := range tests {
		claims := iss.Claims("alice", "aud")
		tt.mutate(claims)
		_, err := v.Verify(t.Context(), iss.Sign(t, claims))
		if got := Reason(err); got != tt.want {
			t.Errorf("%s: Reason() = %q, want %q (error %v)", tt.name, got, tt.want, err)
		}
	}
}

// TestVerifierPrincipalIgnoresClient checks that the principal is (iss, sub)
// whichever allowed client the token came from and whatever it was granted.
func TestVerifierPrincipalIgnoresClient(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := NewVerifier(t.Context(), []IssuerConfig{{
		Issuer: iss.URL(), Audiences: []string{"aud"}, AllowedClients: []string{"a", "b"},
	}}, Options{})

	var principals []Principal
	for _, mutate := range []func(jwt.MapClaims){
		set("azp", "a", "scope", "mcp:use"),
		set("client_id", "b", "scope", "other"),
	} {
		claims := iss.Claims("alice", "aud")
		mutate(claims)
		p, err := v.Verify(t.Context(), iss.Sign(t, claims))
		if err != nil {
			t.Fatalf("Verify() error = %v", err)
		}
		principals = append(principals, p)
	}
	if principals[0] != principals[1] || principals[0] != (Principal{Issuer: iss.URL(), Subject: "alice"}) {
		t.Errorf("principals = %+v, want both {%s alice}", principals, iss.URL())
	}
}

// TestVerifierTokenType checks the token-type rule: a typ header that is
// present must name a JWT or an RFC 9068 access token, and a token carrying
// an ID-token marker is refused whatever its typ.
func TestVerifierTokenType(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}}}, Options{})

	tests := []struct {
		name   string
		typ    any // nil removes typ
		marker string
		accept bool
	}{
		{name: "JWT", typ: "JWT", accept: true},
		{name: "at+jwt", typ: "at+jwt", accept: true},
		{name: "at+JWT", typ: "at+JWT", accept: true},
		{name: "application/at+jwt", typ: "application/at+jwt", accept: true},
		{name: "Application/JWT", typ: "Application/JWT", accept: true},
		{name: "no typ", typ: nil, accept: true},
		{name: "logout+jwt", typ: "logout+jwt"},
		{name: "dpop+jwt", typ: "dpop+jwt"},
		{name: "secevent+jwt", typ: "secevent+jwt"},
		{name: "application/logout+jwt", typ: "application/logout+jwt"},
		{name: "empty typ", typ: ""},
		{name: "numeric typ", typ: 1},
		{name: "array typ", typ: []string{"at+jwt"}},
		{name: "ID-token markers/nonce", typ: "JWT", marker: "nonce"},
		{name: "ID-token markers/at_hash", typ: "JWT", marker: "at_hash"},
		{name: "ID-token markers/c_hash", typ: "JWT", marker: "c_hash"},
		{name: "ID-token markers/nonce with at+jwt", typ: "at+jwt", marker: "nonce"},
		{name: "ID-token markers/at_hash with at+jwt", typ: "at+jwt", marker: "at_hash"},
		{name: "ID-token markers/c_hash with at+jwt", typ: "at+jwt", marker: "c_hash"},
		{name: "ID-token markers/nonce with no typ", typ: nil, marker: "nonce"},
		{name: "Nonce is not a marker", typ: "JWT", marker: "Nonce", accept: true},
		{name: "AT_HASH is not a marker", typ: "JWT", marker: "AT_HASH", accept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := iss.Claims("alice", "aud")
			if tt.marker != "" {
				claims[tt.marker] = "n-0S6_WzA2Mj"
			}
			_, err := v.Verify(t.Context(), iss.SignWithHeader(t, map[string]any{"typ": tt.typ}, claims))
			if tt.accept {
				if err != nil {
					t.Fatalf("Verify() error = %v, want it accepted", err)
				}
				return
			}
			var tokenErr *TokenError
			if !errors.As(err, &tokenErr) || tokenErr.Issuer != iss.URL() {
				t.Fatalf("Verify() error = %v, want a *TokenError naming the issuer", err)
			}
			if got := Reason(err); got != "not an access token" {
				t.Errorf("Reason() = %q, want %q", got, "not an access token")
			}
		})
	}
}

// TestVerifierRequireAccessTokenType checks that requireAccessTokenType
// admits only typ at+jwt, for its own issuer alone.
func TestVerifierRequireAccessTokenType(t *testing.T) {
	strict, lenient := authtest.NewIssuer(t), authtest.NewIssuer(t)
	v := NewVerifier(t.Context(), []IssuerConfig{
		{Issuer: strict.URL(), Audiences: []string{"aud"}, RequireAccessTokenType: true},
		{Issuer: lenient.URL(), Audiences: []string{"aud"}},
	}, Options{})

	tests := []struct {
		name   string
		iss    *authtest.Issuer
		typ    any
		accept bool
	}{
		{"strict, at+jwt", strict, "at+jwt", true},
		{"strict, application/AT+JWT", strict, "application/AT+JWT", true},
		{"strict, JWT", strict, "JWT", false},
		{"strict, no typ", strict, nil, false},
		{"lenient, JWT", lenient, "JWT", true},
		{"lenient, no typ", lenient, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := v.Verify(t.Context(), tt.iss.SignWithHeader(t, map[string]any{"typ": tt.typ}, tt.iss.Claims("alice", "aud")))
			if tt.accept != (err == nil) {
				t.Fatalf("Verify() error = %v, want accepted = %v", err, tt.accept)
			}
			if !tt.accept && Reason(err) != "not an access token" {
				t.Errorf("Reason() = %q, want %q", Reason(err), "not an access token")
			}
		})
	}
}
