package middleware

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth/authtest"
)

const (
	testAudience    = "https://mcp.example.com/mcp"
	testMetadataURL = "https://mcp.example.com/.well-known/oauth-protected-resource/mcp"
	plainChallenge  = `Bearer resource_metadata="` + testMetadataURL + `"`
	invalidToken    = plainChallenge + `, error="invalid_token"`
)

// authHarness is the Auth middleware in front of a handler that records the
// principal it was called with.
type authHarness struct {
	handler   http.Handler
	principal atomic.Pointer[auth.Principal]
}

func newAuthHarness(t *testing.T, opts auth.Options, issuers ...*authtest.Issuer) *authHarness {
	t.Helper()
	cfgs := make([]auth.IssuerConfig, 0, len(issuers))
	for _, iss := range issuers {
		cfgs = append(cfgs, auth.IssuerConfig{Issuer: iss.URL(), Audiences: []string{testAudience}})
	}
	return newAuthHarnessConfigs(t, opts, cfgs...)
}

// newAuthHarnessConfigs is newAuthHarness with each issuer's configuration
// given in full.
func newAuthHarnessConfigs(t *testing.T, opts auth.Options, cfgs ...auth.IssuerConfig) *authHarness {
	t.Helper()
	h := &authHarness{}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.PrincipalFromContext(r.Context()); ok {
			h.principal.Store(&p)
		}
		w.WriteHeader(http.StatusOK)
	})
	h.handler = Auth(auth.NewVerifier(t.Context(), cfgs, opts), testMetadataURL, next)
	return h
}

// do sends a request with the given Authorization header ("" sends none).
func (h *authHarness) do(authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func (h *authHarness) bearer(token string) *httptest.ResponseRecorder {
	return h.do("Bearer " + token)
}

// tokenCase is one token and whether the middleware should accept it.
type tokenCase struct {
	name   string
	token  string
	accept bool
	// reason, when set, is the reason the rejection must log.
	reason string
}

// tokenCases are the AC1.5 cases against iss, with audience testAudience.
func tokenCases(t *testing.T, iss *authtest.Issuer) []tokenCase {
	t.Helper()
	now := time.Now()
	with := func(mutate func(jwt.MapClaims)) string {
		c := iss.Claims("alice", testAudience)
		mutate(c)
		return iss.Sign(t, c)
	}

	// Splice another token's payload under a valid token's signature.
	valid := iss.Token(t, "alice", testAudience)
	other := iss.Token(t, "mallory", testAudience)
	vp, op := strings.Split(valid, "."), strings.Split(other, ".")
	badSignature := vp[0] + "." + op[1] + "." + vp[2]

	// An ID token, by its nonce; and the same under another token's signature.
	idToken := with(func(c jwt.MapClaims) { c["nonce"] = "n-0S6_WzA2Mj" })
	ip := strings.Split(idToken, ".")
	idTokenBadSignature := ip[0] + "." + ip[1] + "." + vp[2]

	none, err := jwt.NewWithClaims(jwt.SigningMethodNone, iss.Claims("alice", testAudience)).
		SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}

	hs := jwt.NewWithClaims(jwt.SigningMethodHS256, iss.Claims("alice", testAudience))
	hs.Header["kid"] = iss.SigningKID()
	hmacWithPublicKey, err := hs.SignedString(iss.PublicKeyPEM(t))
	if err != nil {
		t.Fatal(err)
	}

	return []tokenCase{
		{name: "valid", token: valid, accept: true},
		{name: "30s past exp", token: with(func(c jwt.MapClaims) { c["exp"] = now.Add(-30 * time.Second).Unix() }), accept: true},
		{name: "bad signature", token: badSignature},
		{name: "exp more than 60s past", token: with(func(c jwt.MapClaims) { c["exp"] = now.Add(-90 * time.Second).Unix() })},
		{name: "nbf more than 60s ahead", token: with(func(c jwt.MapClaims) { c["nbf"] = now.Add(90 * time.Second).Unix() })},
		{name: "wrong aud", token: with(func(c jwt.MapClaims) { c["aud"] = "https://other.example/mcp" })},
		{name: "unconfigured iss", token: with(func(c jwt.MapClaims) { c["iss"] = "https://unknown.example" })},
		{name: "missing sub", token: with(func(c jwt.MapClaims) { delete(c, "sub") })},
		{name: "alg none", token: none},
		{name: "HS256 keyed with the public key", token: hmacWithPublicKey},
		{name: "no exp", token: with(func(c jwt.MapClaims) { delete(c, "exp") })},
		{name: "not a JWT", token: "not-a-jwt"},
		{name: "ID token", token: idToken, reason: "not an access token"},
		{name: "ID token with a bad signature", token: idTokenBadSignature, reason: "invalid signature or algorithm"},
		{name: "logout token type", reason: "not an access token",
			token: iss.SignWithHeader(t, map[string]any{"typ": "logout+jwt"}, iss.Claims("alice", testAudience))},
	}
}

func TestAuthMiddleware(t *testing.T) {
	iss := authtest.NewIssuer(t)
	h := newAuthHarness(t, auth.Options{}, iss)

	for _, tc := range tokenCases(t, iss) {
		t.Run(tc.name, func(t *testing.T) {
			h.principal.Store(nil)
			rec := h.bearer(tc.token)
			if tc.accept {
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200; WWW-Authenticate: %s", rec.Code, rec.Header().Get("WWW-Authenticate"))
				}
				if p := h.principal.Load(); p == nil || *p != (auth.Principal{Issuer: iss.URL(), Subject: "alice"}) {
					t.Errorf("principal = %+v, want {%s alice}", p, iss.URL())
				}
				return
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != invalidToken {
				t.Errorf("WWW-Authenticate = %q, want %q", got, invalidToken)
			}
			if h.principal.Load() != nil {
				t.Error("handler ran for a rejected token")
			}
		})
	}
}

func TestAuthMiddlewareNoCredentials(t *testing.T) {
	iss := authtest.NewIssuer(t)
	h := newAuthHarness(t, auth.Options{}, iss)

	for _, header := range []string{"", "Basic dXNlcjpwYXNz", "Bearer", "Bearer ", "Bearer    "} {
		rec := h.do(header)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Authorization %q: status = %d, want 401", header, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != plainChallenge {
			t.Errorf("Authorization %q: WWW-Authenticate = %q, want %q", header, got, plainChallenge)
		}
	}
	if iss.DiscoveryHits() != 0 {
		t.Errorf("requests without a token caused %d discovery requests, want 0", iss.DiscoveryHits())
	}

	if rec := h.do("bearer " + iss.Token(t, "alice", testAudience)); rec.Code != http.StatusOK {
		t.Errorf("lowercase bearer scheme: status = %d, want 200", rec.Code)
	}
}

func TestAuthMiddlewareMultipleIssuers(t *testing.T) {
	a, b := authtest.NewIssuer(t), authtest.NewIssuer(t)
	h := newAuthHarness(t, auth.Options{}, a, b)

	for _, iss := range []*authtest.Issuer{a, b} {
		h.principal.Store(nil)
		if rec := h.bearer(iss.Token(t, "alice", testAudience)); rec.Code != http.StatusOK {
			t.Fatalf("token from %s: status = %d, want 200", iss.URL(), rec.Code)
		}
		if p := h.principal.Load(); p == nil || p.Issuer != iss.URL() || p.Subject != "alice" {
			t.Errorf("principal = %+v, want {%s alice}", p, iss.URL())
		}
	}

	// Signed with A's key, claiming B's issuer.
	forged := a.Sign(t, b.Claims("alice", testAudience))
	if rec := h.bearer(forged); rec.Code != http.StatusUnauthorized {
		t.Errorf("A-signed token with B's iss: status = %d, want 401", rec.Code)
	}
}

// TestAuthMiddlewareForbidden checks the two 403 answers: a token that lacks a
// required scope gets a challenge naming the scopes, one from a client that is
// not allowed gets none, and neither reaches the handler. A bad signature on
// either token still gets 401.
func TestAuthMiddlewareForbidden(t *testing.T) {
	scoped, clients := authtest.NewIssuer(t), authtest.NewIssuer(t)
	h := newAuthHarnessConfigs(t, auth.Options{},
		auth.IssuerConfig{Issuer: scoped.URL(), Audiences: []string{testAudience}, RequiredScopes: []string{"mcp:use", "mcp:admin"}},
		auth.IssuerConfig{Issuer: clients.URL(), Audiences: []string{testAudience}, AllowedClients: []string{"agent"}},
	)
	sign := func(iss *authtest.Issuer, kv ...string) string {
		c := iss.Claims("alice", testAudience)
		for i := 0; i < len(kv); i += 2 {
			c[kv[i]] = kv[i+1]
		}
		return iss.Sign(t, c)
	}
	// resign keeps token's header and payload under another token's
	// signature, so the signature no longer verifies.
	resign := func(token, other string) string {
		tp, op := strings.Split(token, "."), strings.Split(other, ".")
		return tp[0] + "." + tp[1] + "." + op[2]
	}

	lacksScope := sign(scoped, "scope", "mcp:use")
	wrongClient := sign(clients, "azp", "other")
	tests := []struct {
		name          string
		token         string
		status        int
		challenge     string
		body          string
		reachesHandle bool
	}{
		{
			name: "insufficient scope", token: lacksScope, status: http.StatusForbidden,
			challenge: plainChallenge + `, error="insufficient_scope", scope="mcp:use mcp:admin"`,
			body:      "Forbidden: the token lacks a required scope\n",
		},
		{
			name: "client not allowed", token: wrongClient, status: http.StatusForbidden,
			body: "Forbidden: this client is not allowed\n",
		},
		{name: "insufficient scope, bad signature", token: resign(lacksScope, sign(scoped)), status: http.StatusUnauthorized, challenge: invalidToken, body: "Unauthorized\n"},
		{name: "client not allowed, bad signature", token: resign(wrongClient, sign(clients)), status: http.StatusUnauthorized, challenge: invalidToken, body: "Unauthorized\n"},
		{name: "every scope", token: sign(scoped, "scope", "mcp:admin mcp:use"), status: http.StatusOK, reachesHandle: true},
		{name: "allowed client", token: sign(clients, "azp", "agent"), status: http.StatusOK, reachesHandle: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h.principal.Store(nil)
			rec := h.bearer(tc.token)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %q", rec.Code, tc.status, rec.Body)
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != tc.challenge {
				t.Errorf("WWW-Authenticate = %q, want %q", got, tc.challenge)
			}
			if tc.body != "" && rec.Body.String() != tc.body {
				t.Errorf("body = %q, want %q", rec.Body, tc.body)
			}
			if reached := h.principal.Load() != nil; reached != tc.reachesHandle {
				t.Errorf("handler ran = %v, want %v", reached, tc.reachesHandle)
			}
		})
	}
}

// fakeClock is a settable clock for the discovery retry interval.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestAuthLazyDiscovery(t *testing.T) {
	iss := authtest.NewIssuer(t)
	iss.SetDown(true)
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	// Constructing the verifier while the issuer is down must not fail or
	// make a request: the server starts.
	h := newAuthHarness(t, auth.Options{Now: clock.Now}, iss)
	if iss.DiscoveryHits() != 0 {
		t.Fatalf("construction made %d discovery requests, want 0", iss.DiscoveryHits())
	}

	token := iss.Token(t, "alice", testAudience)
	if rec := h.bearer(token); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("token while issuer down: status = %d, want 503", rec.Code)
	}
	rec := h.do("")
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != plainChallenge {
		t.Fatalf("no token while issuer down: status = %d, WWW-Authenticate = %q; want 401 %q",
			rec.Code, rec.Header().Get("WWW-Authenticate"), plainChallenge)
	}

	var wg sync.WaitGroup
	var non503 atomic.Int64
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h.bearer(token).Code != http.StatusServiceUnavailable {
				non503.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := non503.Load(); n != 0 {
		t.Errorf("%d of 100 requests in the window did not get 503", n)
	}
	if hits := iss.DiscoveryHits(); hits != 1 {
		t.Errorf("discovery requests in one window = %d, want 1", hits)
	}

	iss.SetDown(false)
	if rec := h.bearer(token); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("issuer up, window not passed: status = %d, want 503", rec.Code)
	}
	clock.Advance(auth.DefaultDiscoveryRetryInterval)
	if rec := h.bearer(token); rec.Code != http.StatusOK {
		t.Errorf("issuer up, window passed: status = %d, want 200", rec.Code)
	}
	if hits := iss.DiscoveryHits(); hits != 2 {
		t.Errorf("discovery requests = %d, want 2", hits)
	}
}

func TestAuthDiscoveryIssuerMismatch(t *testing.T) {
	for _, claimed := range []func(*authtest.Issuer) string{
		func(i *authtest.Issuer) string { return i.URL() + "/" },
		func(i *authtest.Issuer) string { return "https://elsewhere.example" },
	} {
		iss := authtest.NewIssuer(t)
		iss.SetDiscoveryIssuer(claimed(iss))
		h := newAuthHarness(t, auth.Options{}, iss)
		if rec := h.bearer(iss.Token(t, "alice", testAudience)); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("discovery issuer %q: status = %d, want 503", claimed(iss), rec.Code)
		}
		if iss.JWKSHits() != 0 {
			t.Errorf("discovery issuer %q: the mismatched document's jwks_uri was fetched", claimed(iss))
		}
	}
}

func TestAuthJWKSRefetchBounded(t *testing.T) {
	iss := authtest.NewIssuer(t)
	h := newAuthHarness(t, auth.Options{}, iss)

	if rec := h.bearer(iss.Token(t, "alice", testAudience)); rec.Code != http.StatusOK {
		t.Fatalf("valid token: status = %d, want 200", rec.Code)
	}
	initial := iss.JWKSHits()
	if initial != 1 {
		t.Fatalf("initial key fetches = %d, want 1", initial)
	}

	tokens := make([]string, 100)
	for i := range tokens {
		tokens[i] = iss.SignWithKID(t, iss.SigningKID(), fmt.Sprintf("random-%d-%d", time.Now().UnixNano(), i),
			iss.Claims("alice", testAudience))
	}

	start := time.Now()
	var wg sync.WaitGroup
	var non401 atomic.Int64
	for _, tok := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if h.bearer(tok).Code != http.StatusUnauthorized {
				non401.Add(1)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("100 unknown-kid requests took %v, want under 1s", elapsed)
	}
	if n := non401.Load(); n != 0 {
		t.Errorf("%d unknown-kid requests did not get 401", n)
	}
	// The first unknown kid refetches; the gate holds the rest.
	if extra := iss.JWKSHits() - initial; extra != 1 {
		t.Errorf("key fetches beyond the initial one = %d, want exactly 1", extra)
	}
}

// TestAuthUnknownKIDPicksUpRotatedKey checks that a token signed with a key
// the issuer published after the last fetch triggers one refetch and verifies.
func TestAuthUnknownKIDPicksUpRotatedKey(t *testing.T) {
	iss := authtest.NewIssuer(t)
	h := newAuthHarness(t, auth.Options{}, iss)

	if rec := h.bearer(iss.Token(t, "alice", testAudience)); rec.Code != http.StatusOK {
		t.Fatalf("valid token: status = %d, want 200", rec.Code)
	}
	initial := iss.JWKSHits()

	newKID := iss.AddKey(t)
	token := iss.SignWithKID(t, newKID, newKID, iss.Claims("bob", testAudience))
	if rec := h.bearer(token); rec.Code != http.StatusOK {
		t.Fatalf("token signed with a rotated-in key: status = %d, want 200", rec.Code)
	}
	if p := h.principal.Load(); p == nil || p.Subject != "bob" {
		t.Errorf("principal = %+v, want subject bob", p)
	}
	if extra := iss.JWKSHits() - initial; extra != 1 {
		t.Errorf("key fetches for the rotated-in key = %d, want 1", extra)
	}
}

func TestAuthKeyRemovedAfterRefresh(t *testing.T) {
	iss := authtest.NewIssuer(t)
	h := newAuthHarness(t, auth.Options{RefreshInterval: 200 * time.Millisecond}, iss)

	token := iss.Token(t, "alice", testAudience)
	if rec := h.bearer(token); rec.Code != http.StatusOK {
		t.Fatalf("valid token: status = %d, want 200", rec.Code)
	}

	iss.RemoveKey(iss.SigningKID())
	deadline := time.Now().Add(time.Second)
	for {
		rec := h.bearer(token)
		if rec.Code == http.StatusUnauthorized {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("removed key still verifies after 1s: status = %d", rec.Code)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestAuthMiddlewareNeverLogsToken runs the AC1.5 cases, a token with a
// caller-chosen kid, and a token for an issuer that is down, with debug
// logging. It checks that no log line contains any segment of a token or the
// kid, that each rejection logs one debug line, and that only the failed key
// fetch logs above debug.
func TestAuthMiddlewareNeverLogsToken(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	prev := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(prev) })

	iss, down := authtest.NewIssuer(t), authtest.NewIssuer(t)
	down.SetDown(true)
	h := newAuthHarness(t, auth.Options{Logger: logger}, iss, down)

	const canaryKID = "kid-canary-7f3a91"
	cases := append(tokenCases(t, iss),
		tokenCase{name: "caller-chosen kid", token: iss.SignWithKID(t, iss.SigningKID(), canaryKID, iss.Claims("alice", testAudience))},
		tokenCase{name: "issuer down", token: down.Token(t, "alice", testAudience)},
	)
	rejected := 0
	for _, tc := range cases {
		before := buf.Len()
		h.bearer(tc.token)
		if !tc.accept {
			rejected++
		}
		if tc.reason != "" {
			checkRejectionReason(t, tc.name, buf.String()[before:], tc.reason)
		}
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	debugRejections, warnings := 0, 0
	for _, line := range lines {
		if strings.Contains(line, canaryKID) {
			t.Errorf("log line contains the caller-chosen kid: %s", line)
		}
		for _, tc := range cases {
			if strings.Contains(line, tc.token) {
				t.Errorf("log line contains the %q token: %s", tc.name, line)
			}
			for i, part := range strings.Split(tc.token, ".") {
				if len(part) >= 8 && strings.Contains(line, part) {
					t.Errorf("log line contains segment %d of the %q token: %s", i, tc.name, line)
				}
			}
		}
		var rec struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unparseable log line %q: %v", line, err)
		}
		switch {
		case rec.Msg == "auth: could not obtain issuer signing keys" && rec.Level == "WARN":
			warnings++
		case rec.Level != "DEBUG":
			t.Errorf("log line at %s, want DEBUG: %s", rec.Level, line)
		}
		if rec.Msg == "auth: rejected bearer token" {
			debugRejections++
		}
	}
	if debugRejections != rejected {
		t.Errorf("rejection log lines = %d, want one per rejected token (%d)", debugRejections, rejected)
	}
	if warnings != 1 {
		t.Errorf("key fetch warnings = %d, want 1 for the issuer that is down", warnings)
	}
}

// checkRejectionReason checks that logged, the log output of one rejected
// request, holds exactly one rejection line, and that it gives reason.
func checkRejectionReason(t *testing.T, name, logged, reason string) {
	t.Helper()
	var reasons []string
	for _, line := range strings.Split(strings.TrimSpace(logged), "\n") {
		var rec struct {
			Msg    string `json:"msg"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "auth: rejected bearer token" {
			reasons = append(reasons, rec.Reason)
		}
	}
	if len(reasons) != 1 || reasons[0] != reason {
		t.Errorf("%s: logged rejection reasons %q, want exactly [%q]", name, reasons, reason)
	}
}

// TestAuthMiddlewareAlgorithms checks that tokens signed with each family of
// accepted algorithm verify against keys published in the issuer's JWK set.
func TestAuthMiddlewareAlgorithms(t *testing.T) {
	iss := authtest.NewIssuer(t)
	kids := map[string]string{}
	for _, alg := range []string{"PS256", "ES256", "EdDSA"} {
		kids[alg] = iss.AddKeyAlg(t, alg)
	}
	h := newAuthHarness(t, auth.Options{}, iss)

	for alg, kid := range kids {
		t.Run(alg, func(t *testing.T) {
			token := iss.SignWithKID(t, kid, kid, iss.Claims("alice", testAudience))
			if rec := h.bearer(token); rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200; WWW-Authenticate: %s", rec.Code, rec.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

// TestAuthCachedKeysSurviveIssuerOutage checks that once an issuer's keys are
// cached, its tokens keep verifying while the issuer is down, or serves a key
// set over the size cap, including after background refreshes have failed.
func TestAuthCachedKeysSurviveIssuerOutage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*authtest.Issuer)
		// warning is text every failed refresh's warning carries.
		warning string
	}{
		{name: "issuer down", change: func(i *authtest.Issuer) { i.SetDown(true) }, warning: "503"},
		{name: "oversized refresh", change: func(i *authtest.Issuer) { i.SetJWKSPadding(2 << 20) }, warning: "exceeds the 1048576-byte limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf syncBuffer
			logger := slog.New(slog.NewJSONHandler(&buf, nil))
			iss := authtest.NewIssuer(t)
			h := newAuthHarness(t, auth.Options{RefreshInterval: 50 * time.Millisecond, Logger: logger}, iss)

			token := iss.Token(t, "alice", testAudience)
			if rec := h.bearer(token); rec.Code != http.StatusOK {
				t.Fatalf("before the change: status = %d, want 200", rec.Code)
			}

			tc.change(iss)
			if rec := h.bearer(token); rec.Code != http.StatusOK {
				t.Errorf("right after the change: status = %d, want 200", rec.Code)
			}

			// Wait for two refreshes to fail.
			deadline := time.Now().Add(2 * time.Second)
			for strings.Count(buf.String(), "auth: could not refresh issuer signing keys") < 2 {
				if time.Now().After(deadline) {
					t.Fatalf("no two failed refreshes within 2s (key set requests: %d); log:\n%s", iss.JWKSHits(), buf.String())
				}
				time.Sleep(20 * time.Millisecond)
			}
			if rec := h.bearer(token); rec.Code != http.StatusOK {
				t.Errorf("after failed refreshes: status = %d, want 200", rec.Code)
			}
			for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
				if strings.Contains(line, "could not refresh") && !strings.Contains(line, tc.warning) {
					t.Errorf("refresh warning does not say %q: %s", tc.warning, line)
				}
			}
		})
	}
}

// syncBuffer is a bytes.Buffer safe for the refresh goroutine to write while
// the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
