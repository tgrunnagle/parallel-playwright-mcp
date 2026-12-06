// Package authtest provides an in-process OIDC issuer for tests: it serves a
// discovery document and a JWK set over httptest, and signs tokens.
package authtest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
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
	"strings"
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
	keys            map[string]signingKey // keys by kid
	order           []string              // published kids, in publication order
	signingKID      string
	discoveryIssuer *string // overrides the document's issuer when set

	down          atomic.Bool
	jwksPadding   atomic.Int64
	discoveryHits atomic.Int64
	jwksHits      atomic.Int64
}

// signingKey is a private key and the algorithm it signs with.
type signingKey struct {
	key crypto.Signer
	alg jwt.SigningMethod
}

// NewIssuer starts an issuer with one RS256 signing key. It is closed when tb
// ends.
func NewIssuer(tb testing.TB) *Issuer {
	tb.Helper()
	i := &Issuer{keys: make(map[string]signingKey)}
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

// SetJWKSPadding makes the key set carry an extra member, "padding", whose
// string value is n bytes long, so the document grows without changing its
// keys. Zero removes it.
func (i *Issuer) SetJWKSPadding(n int) { i.jwksPadding.Store(int64(n)) }

// SetDiscoveryIssuer makes the discovery document claim issuer instead of the
// issuer's own URL.
func (i *Issuer) SetDiscoveryIssuer(issuer string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.discoveryIssuer = &issuer
}

// AddKey generates and publishes a new RS256 key and returns its kid. It does
// not change the signing key.
func (i *Issuer) AddKey(tb testing.TB) string {
	tb.Helper()
	return i.AddKeyAlg(tb, "RS256")
}

// AddKeyAlg generates and publishes a new key for alg, one of RS256, PS256,
// ES256 or EdDSA, and returns its kid. It does not change the signing key;
// sign with it through SignWithKID.
func (i *Issuer) AddKeyAlg(tb testing.TB, alg string) string {
	tb.Helper()
	var (
		key crypto.Signer
		err error
	)
	switch alg {
	case "RS256", "PS256":
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	case "ES256":
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "EdDSA":
		_, key, err = ed25519.GenerateKey(rand.Reader)
	default:
		tb.Fatalf("unsupported algorithm %q", alg)
	}
	if err != nil {
		tb.Fatalf("generating %s key: %v", alg, err)
	}
	kid := fmt.Sprintf("key-%d", kidCounter.Add(1))
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys[kid] = signingKey{key: key, alg: jwt.GetSigningMethod(alg)}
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
	der, err := x509.MarshalPKIXPublicKey(key.key.Public())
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

// SignWithKID signs claims with the key keyKID, in that key's algorithm,
// writing headerKID in the header.
func (i *Issuer) SignWithKID(tb testing.TB, keyKID, headerKID string, claims jwt.MapClaims) string {
	tb.Helper()
	return i.sign(tb, keyKID, map[string]any{"kid": headerKID}, claims)
}

// SignWithHeader signs claims with the signing key, setting kid and then each
// field of header in the token's header. A field whose value is nil is
// removed, so map[string]any{"typ": nil} signs a token with no typ. Without
// it, typ is "JWT".
func (i *Issuer) SignWithHeader(tb testing.TB, header map[string]any, claims jwt.MapClaims) string {
	tb.Helper()
	fields := map[string]any{"kid": i.SigningKID()}
	for k, v := range header {
		fields[k] = v
	}
	return i.sign(tb, i.SigningKID(), fields, claims)
}

// sign signs claims with the key keyKID, in that key's algorithm, setting
// each of header's fields in the token's header and removing those whose
// value is nil.
func (i *Issuer) sign(tb testing.TB, keyKID string, header map[string]any, claims jwt.MapClaims) string {
	tb.Helper()
	i.mu.Lock()
	key, ok := i.keys[keyKID]
	i.mu.Unlock()
	if !ok {
		tb.Fatalf("no key %q", keyKID)
	}
	tok := jwt.NewWithClaims(key.alg, claims)
	for k, v := range header {
		if v == nil {
			delete(tok.Header, k)
			continue
		}
		tok.Header[k] = v
	}
	s, err := tok.SignedString(key.key)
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
		keys = append(keys, publicJWK(kid, i.keys[kid]))
	}
	i.mu.Unlock()
	doc := map[string]any{"keys": keys}
	if n := i.jwksPadding.Load(); n > 0 {
		doc["padding"] = strings.Repeat("x", int(n))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

// publicJWK is the public half of k as a JWK (RFC 7517, RFC 7518 § 6,
// RFC 8037 § 2).
func publicJWK(kid string, k signingKey) map[string]string {
	b64 := base64.RawURLEncoding.EncodeToString
	jwk := map[string]string{"use": "sig", "alg": k.alg.Alg(), "kid": kid}
	switch pub := k.key.Public().(type) {
	case *rsa.PublicKey:
		jwk["kty"] = "RSA"
		jwk["n"] = b64(pub.N.Bytes())
		jwk["e"] = b64(big.NewInt(int64(pub.E)).Bytes())
	case *ecdsa.PublicKey:
		ecdhPub, err := pub.ECDH()
		if err != nil {
			panic(err)
		}
		point := ecdhPub.Bytes() // 0x04 || X || Y
		size := (len(point) - 1) / 2
		jwk["kty"] = "EC"
		jwk["crv"] = pub.Curve.Params().Name
		jwk["x"] = b64(point[1 : 1+size])
		jwk["y"] = b64(point[1+size:])
	case ed25519.PublicKey:
		jwk["kty"] = "OKP"
		jwk["crv"] = "Ed25519"
		jwk["x"] = b64(pub)
	}
	return jwk
}
