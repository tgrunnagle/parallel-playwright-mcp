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

var (
	errUnknownIssuer  = errors.New("token issuer is not configured")
	errMissingSubject = errors.New("token has no sub claim")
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
	// HTTPClient fetches discovery documents and key sets.
	HTTPClient *http.Client
	// Logger receives the warnings for failed discovery and key fetches.
	Logger *slog.Logger
}

// TokenError is a rejected token. Issuer is the token's iss claim as sent,
// unverified, for logging; it is empty when the token could not be decoded.
// The error never includes any part of the token.
type TokenError struct {
	Issuer string
	Err    error
}

func (e *TokenError) Error() string { return e.Err.Error() }
func (e *TokenError) Unwrap() error { return e.Err }

// Verifier checks bearer JWTs against a fixed set of issuers. Each issuer's
// keys are discovered and fetched lazily, on the first token that names it, so
// an unreachable issuer never stops the server from starting.
type Verifier struct {
	ctx     context.Context
	opts    Options
	issuers map[string]*issuerState
}

// issuerState is one issuer's parser and, once obtained, its keys.
type issuerState struct {
	cfg    IssuerConfig
	parser *jwt.Parser

	mu          sync.Mutex
	keys        keyfunc.Keyfunc // nil until obtained
	// stopRefresh cancels the keys' refresh context. It is kept only so the
	// cancel func is not lost; nothing calls it, since the refresh runs for
	// the verifier's lifetime and ends when the context given to NewVerifier
	// is done.
	stopRefresh func()
	jwksURI     string          // discovered jwks_uri, kept across failed key fetches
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
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: DefaultHTTPTimeout}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	v := &Verifier{ctx: ctx, opts: opts, issuers: make(map[string]*issuerState, len(issuers))}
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
	// a token the parser would reject never waits on the issuer.
	keyFunc := func(token *jwt.Token) (any, error) {
		kf, err := v.keysFor(st)
		if err != nil {
			return nil, err
		}
		return kf.KeyfuncCtx(ctx)(token)
	}

	var claims jwt.RegisteredClaims
	if _, err := st.parser.ParseWithClaims(raw, &claims, keyFunc); err != nil {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: err}
	}
	if claims.Subject == "" {
		return Principal{}, &TokenError{Issuer: unverified.Issuer, Err: errMissingSubject}
	}
	return Principal{Issuer: claims.Issuer, Subject: claims.Subject}, nil
}

// keysFor returns the issuer's keys, discovering and fetching them when none
// are cached and the retry interval since the last attempt has passed. The
// lock is held through an attempt, so concurrent requests make at most one.
func (v *Verifier) keysFor(st *issuerState) (keyfunc.Keyfunc, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.keys != nil {
		return st.keys, nil
	}
	now := v.opts.Now()
	if st.attempted && now.Sub(st.lastAttempt) < v.opts.DiscoveryRetryInterval {
		return nil, ErrKeysUnavailable
	}
	st.attempted = true
	st.lastAttempt = now

	kf, err := v.loadKeys(st)
	if err != nil {
		v.opts.Logger.Warn("auth: could not obtain issuer signing keys",
			"issuer", st.cfg.Issuer, "error", err)
		return nil, fmt.Errorf("%w: %v", ErrKeysUnavailable, err)
	}
	st.keys = kf
	return kf, nil
}

// loadKeys finds the issuer's jwks_uri and fetches its keys once, leaving a
// background refresh running. Caller holds st.mu.
func (v *Verifier) loadKeys(st *issuerState) (keyfunc.Keyfunc, error) {
	jwksURI := st.cfg.JWKSURI
	if jwksURI == "" {
		jwksURI = st.jwksURI
	}
	if jwksURI == "" {
		ctx, cancel := context.WithTimeout(v.ctx, v.opts.HTTPClient.Timeout+time.Second)
		u, err := discoverJWKSURI(ctx, v.opts.HTTPClient, st.cfg.Issuer)
		cancel()
		if err != nil {
			return nil, err
		}
		st.jwksURI = u
		jwksURI = u
	}

	// The storage's refresh goroutine runs until ctx ends; a failed first
	// fetch cancels it so retries do not pile up goroutines.
	ctx, cancel := context.WithCancel(v.ctx)
	issuer := st.cfg.Issuer
	logger := v.opts.Logger
	cached, err := jwkset.NewStorageFromHTTP(jwksURI, jwkset.HTTPClientStorageOptions{
		Client:                    v.opts.HTTPClient,
		Ctx:                       ctx,
		HTTPTimeout:               v.opts.HTTPClient.Timeout,
		NoErrorReturnFirstHTTPReq: false,
		RefreshInterval:           v.opts.RefreshInterval,
		RefreshErrorHandler: func(_ context.Context, err error) {
			logger.Warn("auth: could not refresh issuer signing keys", "issuer", issuer, "error", err)
		},
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("fetching keys from %s: %w", jwksURI, err)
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
		return nil, err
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
		return nil, err
	}
	st.stopRefresh = cancel
	return kf, nil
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
