package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// maxDiscoveryBytes bounds the discovery document read from an issuer.
const maxDiscoveryBytes = 1 << 20

// discoveryDocument holds the fields of an OIDC discovery or RFC 8414
// authorization server metadata document that the verifier uses.
type discoveryDocument struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
}

// discoveryURLs returns the metadata URLs tried for issuer, in order: OIDC
// Discovery (the well-known path appended to the issuer), then RFC 8414 (the
// well-known path inserted between the host and the issuer's path).
func discoveryURLs(issuer string) []string {
	urls := []string{strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"}
	if u, err := url.Parse(issuer); err == nil {
		urls = append(urls, u.Scheme+"://"+u.Host+"/.well-known/oauth-authorization-server"+strings.TrimSuffix(u.EscapedPath(), "/"))
	}
	return urls
}

// discoverJWKSURI returns the issuer's jwks_uri from the first metadata
// document that can be read and names exactly this issuer (OIDC Discovery
// § 4.3, RFC 8414 § 3.3). A jwks_uri that SecureTransport rejects is not
// used, so keys are never fetched in cleartext from a remote host. Each
// document is fetched under the client's own timeout.
func discoverJWKSURI(ctx context.Context, client *http.Client, issuer string) (string, error) {
	var errs []error
	for _, u := range discoveryURLs(issuer) {
		doc, err := fetchDiscoveryDocument(ctx, client, u)
		switch {
		case err != nil:
			errs = append(errs, err)
		case doc.Issuer != issuer:
			errs = append(errs, fmt.Errorf("%s: document issuer %q does not match the configured issuer", u, doc.Issuer))
		case doc.JWKSURI == "":
			errs = append(errs, fmt.Errorf("%s: document has no jwks_uri", u))
		default:
			if j, err := url.Parse(doc.JWKSURI); err != nil || !j.IsAbs() || !SecureTransport(j) {
				errs = append(errs, fmt.Errorf("%s: jwks_uri %q must use https (http is allowed only on a loopback host)", u, doc.JWKSURI))
				continue
			}
			return doc.JWKSURI, nil
		}
	}
	return "", fmt.Errorf("discovery failed: %w", errors.Join(errs...))
}

func fetchDiscoveryDocument(ctx context.Context, client *http.Client, u string) (*discoveryDocument, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: status %d", u, resp.StatusCode)
	}
	var doc discoveryDocument
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDiscoveryBytes)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: decoding: %w", u, err)
	}
	return &doc, nil
}
