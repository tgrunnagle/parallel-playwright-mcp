package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
