package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/MicahParks/jwkset"
	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/time/rate"
)

// Defaults for the verifier's timing. They are constructor parameters, not
// configuration, so tests can shorten them.
const (
	DefaultRefreshInterval        = time.Hour
	DefaultUnknownKIDInterval     = 30 * time.Second
	DefaultDiscoveryRetryInterval = 30 * time.Second
	DefaultHTTPTimeout            = 10 * time.Second

	// Leeway is the clock skew allowed on exp and nbf.
	Leeway = 60 * time.Second
)

// ValidAlgorithms are the signing algorithms a token may use. none and the
// HMAC algorithms are absent, so a token signed with a public key as an HMAC
// secret is rejected before any key is looked up.
var ValidAlgorithms = []string{
	"RS256", "RS384", "RS512",
	"PS256", "PS384", "PS512",
	"ES256", "ES384", "ES512",
	"EdDSA",
}

// ErrKeysUnavailable reports that a token names a configured issuer whose
// signing keys could not be obtained, and none are cached. The caller is not
// at fault; the server cannot judge the token yet.
var ErrKeysUnavailable = errors.New("issuer signing keys unavailable")

// ErrClientNotAllowed reports a verified token from an issuer with
// AllowedClients that names no client, or a client not in the list. Another
// token from the same client would fare no better.
var ErrClientNotAllowed = errors.New("token client is not allowed")

// ErrInsufficientScope reports a verified token that lacks one of its issuer's
// RequiredScopes. The *TokenError carries them, so the caller can name them.
var ErrInsufficientScope = errors.New("token lacks a required scope")

var (
	errUnknownIssuer  = errors.New("token issuer is not configured")
	errMissingSubject = errors.New("token has no sub claim")
	errNotAccessToken = errors.New("token is not an access token")
	errNoAudiences    = errors.New("issuer has no accepted audiences")
)

// IssuerConfig is one issuer whose tokens the verifier accepts.
type IssuerConfig struct {
	// Issuer must equal a token's iss claim exactly.
	Issuer string
	// Audiences are the accepted aud values; a token must carry at least one.
	// An issuer with none accepts no tokens.
	Audiences []string
	// JWKSURI, when set, is used instead of discovery.
	JWKSURI string
	// AllowedClients, when set, are the only clients whose tokens are
	// accepted: a token must carry at least one client claim (client_id, azp,
	// cid, appid), and each it carries must be a string in the list.
	AllowedClients []string
	// RequiredScopes, when set, must all be among a token's granted scopes,
	// the union of its scope and scp claims.
	RequiredScopes []string
	// RequireAccessTokenType refuses a token whose typ header is not at+jwt
	// (RFC 9068), absent included. Without it, typ may also be JWT or absent.
	RequireAccessTokenType bool
}

// Options tune a Verifier. Zero values select the defaults.
type Options struct {
	// RefreshInterval is how often each issuer's keys are refetched, so a key
	// the issuer removes stops verifying within this interval.
	RefreshInterval time.Duration
	// UnknownKIDInterval bounds refetches triggered by a token whose kid is
	// not cached: at most one per interval per issuer.
	UnknownKIDInterval time.Duration
	// DiscoveryRetryInterval bounds attempts to discover an issuer and fetch
	// its keys while none are cached: at most one per interval per issuer.
	DiscoveryRetryInterval time.Duration
	// Now is the clock the discovery retry reads. Token times use the real
	// clock.
	Now func() time.Time
	// Logger receives the warnings for failed discovery and key fetches.
	Logger *slog.Logger
}

// TokenError is a rejected token. Issuer is the token's iss claim as sent,
// unverified, for logging; it is empty when the token could not be decoded.
// The error's message can quote values the caller chose, such as an unknown
// kid, so log Reason(err) rather than the message. When Err is
// ErrInsufficientScope, RequiredScopes are the issuer's required scopes.
type TokenError struct {
	Issuer         string
	Err            error
	RequiredScopes []string
}

func (e *TokenError) Error() string { return e.Err.Error() }
func (e *TokenError) Unwrap() error { return e.Err }

// Reason returns a fixed description of why Verify rejected a token, chosen
// from err's chain. It never includes anything the caller sent, so it is safe
// to log.
func Reason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrKeysUnavailable):
		return "issuer signing keys unavailable"
	case errors.Is(err, errUnknownIssuer):
		return "issuer not configured"
	case errors.Is(err, errNoAudiences):
		return "issuer has no accepted audiences"
	case errors.Is(err, errNotAccessToken):
		return "not an access token"
	case errors.Is(err, ErrClientNotAllowed):
		return "client not allowed"
	case errors.Is(err, ErrInsufficientScope):
		return "insufficient scope"
	case errors.Is(err, errMissingSubject):
		return "missing sub claim"
	case errors.Is(err, jwt.ErrTokenMalformed):
		return "malformed token"
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return "invalid signature or algorithm"
	case errors.Is(err, jwkset.ErrKeyNotFound):
		return "unknown signing key"
	case errors.Is(err, jwt.ErrTokenUnverifiable):
		return "token unverifiable"
	case errors.Is(err, jwt.ErrTokenExpired):
		return "token expired"
	case errors.Is(err, jwt.ErrTokenNotValidYet), errors.Is(err, jwt.ErrTokenUsedBeforeIssued):
		return "token not valid yet"
	case errors.Is(err, jwt.ErrTokenInvalidAudience):
		return "audience not accepted"
	case errors.Is(err, jwt.ErrTokenInvalidIssuer):
		return "issuer mismatch"
	case errors.Is(err, jwt.ErrTokenRequiredClaimMissing):
		return "required claim missing"
	case errors.Is(err, jwt.ErrTokenInvalidClaims):
		return "invalid claims"
	}
	return "token rejected"
}

// Verifier checks bearer JWTs against a fixed set of issuers. Each issuer's
// keys are discovered and fetched lazily, on the first token that names it, so
// an unreachable issuer never stops the server from starting.
type Verifier struct {
	ctx     context.Context
	opts    Options
	client  *http.Client
	issuers map[string]*issuerState
}

// issuerState is one issuer's parser and, once obtained, its keys. mu guards
// every field below it, and is never held across a network request.
type issuerState struct {
	cfg    IssuerConfig
	parser *jwt.Parser

	mu   sync.Mutex
	keys keyfunc.Keyfunc // nil until obtained
	// stopRefresh cancels the keys' refresh context. It is kept only so the
	// cancel func is not lost; nothing calls it, since the refresh runs for
	// the verifier's lifetime and ends when the context given to NewVerifier
	// is done.
	stopRefresh func()
	jwksURI     string        // discovered jwks_uri, kept across failed key fetches
	loading     chan struct{} // non-nil while an attempt runs; closed when it ends
	loadErr     error         // why the last attempt failed
	attempted   bool
	lastAttempt time.Time
}

// NewVerifier returns a verifier for issuers. Background key refreshes stop
// when ctx is done. It makes no network requests.
func NewVerifier(ctx context.Context, issuers []IssuerConfig, opts Options) *Verifier {
	if opts.RefreshInterval <= 0 {
		opts.RefreshInterval = DefaultRefreshInterval
	}
	if opts.UnknownKIDInterval <= 0 {
		opts.UnknownKIDInterval = DefaultUnknownKIDInterval
	}
	if opts.DiscoveryRetryInterval <= 0 {
		opts.DiscoveryRetryInterval = DefaultDiscoveryRetryInterval
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	v := &Verifier{
		ctx:  ctx,
		opts: opts,
		client: &http.Client{
			Transport:     &cappedTransport{base: http.DefaultTransport, limit: maxResponseBytes},
			Timeout:       DefaultHTTPTimeout,
			CheckRedirect: checkRedirect,
		},
		issuers: make(map[string]*issuerState, len(issuers)),
	}
	for _, iss := range issuers {
		v.issuers[iss.Issuer] = &issuerState{
			cfg: iss,
			parser: jwt.NewParser(
				jwt.WithValidMethods(ValidAlgorithms),
				jwt.WithIssuer(iss.Issuer),
				jwt.WithAudience(iss.Audiences...),
				jwt.WithExpirationRequired(),
				jwt.WithLeeway(Leeway),
			),
		}
	}
	return v
}

// Verify checks raw and returns its principal. A rejected token's error is a
// *TokenError; when the issuer's keys cannot be obtained it also wraps
// ErrKeysUnavailable.
func (v *Verifier) Verify(ctx context.Context, raw string) (Principal, error) {
	var unverified jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(raw, &unverified); err != nil {
		return Principal{}, &TokenError{Err: fmt.Errorf("malformed token: %w", err)}
	}
	st, ok := v.issuers[unverified.Issuer]
	if !ok {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: errUnknownIssuer}
	}
	if len(st.cfg.Audiences) == 0 {
		// The parser skips the aud check when given no audiences; an issuer
		// configured without any accepts nothing rather than everything.
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: errNoAudiences}
	}

	// Keys are looked up only after the parser has accepted the algorithm, so
	// a token signed with none or an HMAC algorithm never waits on the issuer.
	keyFunc := func(token *jwt.Token) (any, error) {
		kf, err := v.keysFor(ctx, st)
		if err != nil {
			return nil, err
		}
		return kf.KeyfuncCtx(ctx)(token)
	}

	// Every check below reads only the verified token and the issuer's
	// fixed configuration, in this order: token type, client, scope, sub.
	var claims tokenClaims
	token, err := st.parser.ParseWithClaims(raw, &claims, keyFunc)
	if err != nil {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: err}
	}
	if !claims.isAccessToken(token.Header, st.cfg.RequireAccessTokenType) {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: errNotAccessToken}
	}
	if len(st.cfg.AllowedClients) > 0 && !claims.clientAllowed(st.cfg.AllowedClients) {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: ErrClientNotAllowed}
	}
	if len(st.cfg.RequiredScopes) > 0 && !claims.hasScopes(st.cfg.RequiredScopes) {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: ErrInsufficientScope, RequiredScopes: st.cfg.RequiredScopes}
	}
	if claims.Subject == "" {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: errMissingSubject}
	}
	return Principal{Issuer: claims.Issuer, Subject: claims.Subject}, nil
}

// keysFor returns the issuer's keys. When none are cached and the retry
// interval since the last attempt has passed, it starts one attempt to
// discover and fetch them. Every caller, including the one that started it,
// waits for the attempt in flight until it ends or the caller's ctx is done.
// The attempt runs on the verifier's context, so a caller that gives up does
// not cancel it for the others.
func (v *Verifier) keysFor(ctx context.Context, st *issuerState) (keyfunc.Keyfunc, error) {
	st.mu.Lock()
	if st.keys != nil {
		kf := st.keys
		st.mu.Unlock()
		return kf, nil
	}
	done := st.loading
	if done == nil {
		now := v.opts.Now()
		if st.attempted && now.Sub(st.lastAttempt) < v.opts.DiscoveryRetryInterval {
			err := st.loadErr
			st.mu.Unlock()
			return nil, fmt.Errorf("%w: %v", ErrKeysUnavailable, err)
		}
		st.attempted = true
		st.lastAttempt = now
		done = make(chan struct{})
		st.loading = done
		go v.load(st, done)
	}
	st.mu.Unlock()

	select {
	case <-done:
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %v", ErrKeysUnavailable, ctx.Err())
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.keys != nil {
		return st.keys, nil
	}
	return nil, fmt.Errorf("%w: %v", ErrKeysUnavailable, st.loadErr)
}

// load runs one attempt to obtain the issuer's keys, records its outcome, and
// closes done.
func (v *Verifier) load(st *issuerState, done chan struct{}) {
	st.mu.Lock()
	jwksURI := st.cfg.JWKSURI
	if jwksURI == "" {
		jwksURI = st.jwksURI
	}
	st.mu.Unlock()

	if jwksURI == "" {
		u, err := discoverJWKSURI(v.ctx, v.client, st.cfg.Issuer)
		if err != nil {
			v.finishLoad(st, done, nil, nil, err)
			return
		}
		st.mu.Lock()
		st.jwksURI = u
		st.mu.Unlock()
		jwksURI = u
	}
	kf, cancel, err := v.loadKeys(st.cfg.Issuer, jwksURI)
	v.finishLoad(st, done, kf, cancel, err)
}

func (v *Verifier) finishLoad(st *issuerState, done chan struct{}, kf keyfunc.Keyfunc, cancel func(), err error) {
	if err != nil {
		v.opts.Logger.Warn("auth: could not obtain issuer signing keys",
			"issuer", st.cfg.Issuer, "error", err)
	}
	st.mu.Lock()
	st.keys, st.stopRefresh, st.loadErr = kf, cancel, err
	st.loading = nil
	st.mu.Unlock()
	close(done)
}

// loadKeys fetches the key set at jwksURI once, leaving a background refresh
// running until the returned cancel func is called or the verifier's context
// ends.
func (v *Verifier) loadKeys(issuer, jwksURI string) (keyfunc.Keyfunc, func(), error) {
	// The storage's refresh goroutine runs until ctx ends; a failed first
	// fetch cancels it so retries do not pile up goroutines.
	ctx, cancel := context.WithCancel(v.ctx)
	logger := v.opts.Logger
	cached, err := jwkset.NewStorageFromHTTP(jwksURI, jwkset.HTTPClientStorageOptions{
		Client:                    v.client,
		Ctx:                       ctx,
		HTTPTimeout:               DefaultHTTPTimeout,
		NoErrorReturnFirstHTTPReq: false,
		RefreshInterval:           v.opts.RefreshInterval,
		RefreshErrorHandler: func(_ context.Context, err error) {
			logger.Warn("auth: could not refresh issuer signing keys", "issuer", issuer, "error", err)
		},
	})
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("fetching keys from %s: %w", jwksURI, err)
	}

	// jwkset refreshes on an unknown kid when its limiter allows, but it waits
	// on the limiter, which would stall every caller behind a 30-second
	// bucket. Its limiter is left unbounded and gatedStorage decides, without
	// waiting, whether an unknown kid may trigger a refresh.
	client, err := jwkset.NewHTTPClient(jwkset.HTTPClientOptions{
		HTTPURLs:          map[string]jwkset.Storage{jwksURI: cached},
		RefreshUnknownKID: rate.NewLimiter(rate.Inf, 1),
	})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	storage := gatedStorage{
		Storage: client,
		cached:  cached,
		gate:    rate.NewLimiter(rate.Every(v.opts.UnknownKIDInterval), 1),
	}
	kf, err := keyfunc.New(keyfunc.Options{
		Ctx:          ctx,
		Storage:      storage,
		UseWhitelist: []jwkset.USE{jwkset.UseSig, ""},
	})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return kf, cancel, nil
}

// checkRedirect follows a redirect only to a URL SecureTransport accepts, so
// an https request for a discovery document or key set is never downgraded
// to cleartext.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if !SecureTransport(req.URL) {
		return fmt.Errorf("refusing redirect to %s: it must use https (http is allowed only on a loopback host)", req.URL.Redacted())
	}
	return nil
}

// gatedStorage reads keys from the cache, and lets a kid missing from the
// cache trigger a refetch only when gate allows one, never waiting for it.
type gatedStorage struct {
	jwkset.Storage                // refetches on an unknown kid
	cached         jwkset.Storage // the cached set, read without refetching
	gate           *rate.Limiter
}

func (g gatedStorage) KeyRead(ctx context.Context, keyID string) (jwkset.JWK, error) {
	jwk, err := g.cached.KeyRead(ctx, keyID)
	if !errors.Is(err, jwkset.ErrKeyNotFound) || !g.gate.Allow() {
		return jwk, err
	}
	return g.Storage.KeyRead(ctx, keyID)
}
