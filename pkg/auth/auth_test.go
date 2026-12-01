package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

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
