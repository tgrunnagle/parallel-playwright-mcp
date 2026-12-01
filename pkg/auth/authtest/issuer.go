// Package authtest provides an in-process OIDC issuer for tests: it serves a
// discovery document and a JWK set over httptest, and signs tokens.
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// kidCounter numbers keys across all issuers, so no two share a kid.
var kidCounter atomic.Int64

// Issuer is a test OIDC issuer. Its issuer identifier is its server URL.
type Issuer struct {
	server *httptest.Server

	mu              sync.Mutex
	keys            map[string]*rsa.PrivateKey // published keys by kid
	order           []string                   // kids in publication order
	signingKID      string
	discoveryIssuer *string // overrides the document's issuer when set

	down          atomic.Bool
	discoveryHits atomic.Int64
	jwksHits      atomic.Int64
}

// NewIssuer starts an issuer with one signing key. It is closed when tb ends.
func NewIssuer(tb testing.TB) *Issuer {
	tb.Helper()
	i := &Issuer{keys: make(map[string]*rsa.PrivateKey)}
	i.signingKID = i.AddKey(tb)

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", i.serveDiscovery)
	mux.HandleFunc("/jwks", i.serveJWKS)
	i.server = httptest.NewServer(mux)
	tb.Cleanup(i.server.Close)
	return i
}

// URL is the issuer identifier, the server's base URL.
func (i *Issuer) URL() string { return i.server.URL }

// JWKSURL is the URL of the issuer's key set.
func (i *Issuer) JWKSURL() string { return i.server.URL + "/jwks" }

// DiscoveryHits counts requests for the OIDC discovery document.
func (i *Issuer) DiscoveryHits() int64 { return i.discoveryHits.Load() }

// JWKSHits counts requests for the key set.
func (i *Issuer) JWKSHits() int64 { return i.jwksHits.Load() }

// SetDown makes every endpoint answer 503 while down is true.
func (i *Issuer) SetDown(down bool) { i.down.Store(down) }

// SetDiscoveryIssuer makes the discovery document claim issuer instead of the
// issuer's own URL.
func (i *Issuer) SetDiscoveryIssuer(issuer string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discoveryIssuer = &issuer
}

// AddKey generates and publishes a new key and returns its kid. It does not
// change the signing key.
func (i *Issuer) AddKey(tb testing.TB) string {
	tb.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		tb.Fatalf("generating key: %v", err)
	}
	kid := fmt.Sprintf("key-%d", kidCounter.Add(1))
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys[kid] = key
	i.order = append(i.order, kid)
	return kid
}

// RemoveKey stops publishing kid. Tokens it signs can still be minted.
func (i *Issuer) RemoveKey(kid string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for j, k := range i.order {
		if k == kid {
			i.order = append(i.order[:j], i.order[j+1:]...)
			break
		}
	}
}

// SigningKID is the kid of the key Sign uses.
func (i *Issuer) SigningKID() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.signingKID
}

// PublicKeyPEM returns the signing key's public key, PEM-encoded.
func (i *Issuer) PublicKeyPEM(tb testing.TB) []byte {
	tb.Helper()
	i.mu.Lock()
	key := i.keys[i.signingKID]
	i.mu.Unlock()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		tb.Fatalf("marshaling public key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

// Claims returns valid claims for subject and audience from this issuer,
// expiring in five minutes.
func (i *Issuer) Claims(subject, audience string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss": i.URL(),
		"sub": subject,
		"aud": audience,
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	}
}

// Token returns a valid RS256 token for subject and audience.
func (i *Issuer) Token(tb testing.TB, subject, audience string) string {
	tb.Helper()
	return i.Sign(tb, i.Claims(subject, audience))
}

// Sign signs claims with the signing key, setting kid in the header.
func (i *Issuer) Sign(tb testing.TB, claims jwt.MapClaims) string {
	tb.Helper()
	return i.SignWithKID(tb, i.SigningKID(), i.SigningKID(), claims)
}

// SignWithKID signs claims with the key keyKID, writing headerKID in the
// header.
func (i *Issuer) SignWithKID(tb testing.TB, keyKID, headerKID string, claims jwt.MapClaims) string {
	tb.Helper()
	i.mu.Lock()
	key := i.keys[keyKID]
	i.mu.Unlock()
	if key == nil {
		tb.Fatalf("no key %q", keyKID)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = headerKID
	s, err := tok.SignedString(key)
	if err != nil {
		tb.Fatalf("signing token: %v", err)
	}
	return s
}

func (i *Issuer) serveDiscovery(w http.ResponseWriter, r *http.Request) {
	i.discoveryHits.Add(1)
	if i.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	i.mu.Lock()
	issuer := i.URL()
	if i.discoveryIssuer != nil {
		issuer = *i.discoveryIssuer
	}
	i.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": i.JWKSURL()})
}

func (i *Issuer) serveJWKS(w http.ResponseWriter, r *http.Request) {
	i.jwksHits.Add(1)
	if i.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	i.mu.Lock()
	keys := make([]map[string]string, 0, len(i.order))
	for _, kid := range i.order {
		pub := i.keys[kid].PublicKey
		keys = append(keys, map[string]string{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": kid,
			"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		})
	}
	i.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
}
