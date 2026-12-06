package auth

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

// tokenClaims are the claims Verify reads from a token whose signature and
// registered claims have verified. The claims beyond RegisteredClaims are kept
// raw: a claim is present when its raw value is non-empty, whatever its type,
// and each check decides which types it accepts. UnmarshalJSON reads them by
// exact name, since claim names are case-sensitive (RFC 7519 § 4).
type tokenClaims struct {
	jwt.RegisteredClaims

	// ID-token markers (OpenID Connect Core § 2, § 3.3.2.11): claims an ID
	// token can carry and an access token has no use for.
	Nonce  json.RawMessage
	ATHash json.RawMessage
	CHash  json.RawMessage

	// Client claims: client_id (RFC 9068), azp (OIDC, Entra v2.0, Auth0),
	// cid (Okta), appid (Entra v1.0).
	ClientID json.RawMessage
	AZP      json.RawMessage
	CID      json.RawMessage
	AppID    json.RawMessage

	// Granted scopes: scope is a space-separated string (RFC 9068, Auth0);
	// scp is a space-separated string (Entra) or an array of strings (Okta).
	Scope json.RawMessage
	SCP   json.RawMessage
}

// UnmarshalJSON fills RegisteredClaims as encoding/json does, and each other
// field from the claim of exactly its name. encoding/json matches object keys
// to struct fields without case, which would read an unrelated claim such as
// "Scope" or "CID" as a granted scope or a client.
func (c *tokenClaims) UnmarshalJSON(data []byte) error {
	var claims map[string]json.RawMessage
	if err := json.Unmarshal(data, &claims); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &c.RegisteredClaims); err != nil {
		return err
	}
	c.Nonce = claims["nonce"]
	c.ATHash = claims["at_hash"]
	c.CHash = claims["c_hash"]
	c.ClientID = claims["client_id"]
	c.AZP = claims["azp"]
	c.CID = claims["cid"]
	c.AppID = claims["appid"]
	c.Scope = claims["scope"]
	c.SCP = claims["scp"]
	return nil
}

// accessTokenTypePrefix is the media type prefix a typ header may carry
// (RFC 7515 § 4.1.9).
const accessTokenTypePrefix = "application/"

// isAccessToken reports whether a token with header and these claims may be an
// access token. It may not when it carries an ID-token marker, or when its typ
// header is present and, with a leading "application/" removed and compared
// without case, is neither "jwt" nor "at+jwt". With requireATJWT, typ must be
// "at+jwt" (RFC 9068 § 2.1).
func (c *tokenClaims) isAccessToken(header map[string]any, requireATJWT bool) bool {
	for _, marker := range []json.RawMessage{c.Nonce, c.ATHash, c.CHash} {
		if len(marker) > 0 {
			return false
		}
	}
	value, present := header["typ"]
	if !present {
		return !requireATJWT
	}
	typ, ok := value.(string)
	if !ok {
		return false
	}
	if len(typ) >= len(accessTokenTypePrefix) && strings.EqualFold(typ[:len(accessTokenTypePrefix)], accessTokenTypePrefix) {
		typ = typ[len(accessTokenTypePrefix):]
	}
	switch {
	case strings.EqualFold(typ, "at+jwt"):
		return true
	case strings.EqualFold(typ, "jwt"):
		return !requireATJWT
	}
	return false
}

// clientAllowed reports whether the token names an allowed client: it carries
// at least one client claim, and every client claim it carries is a string in
// allowed.
func (c *tokenClaims) clientAllowed(allowed []string) bool {
	found := false
	for _, raw := range []json.RawMessage{c.ClientID, c.AZP, c.CID, c.AppID} {
		if len(raw) == 0 {
			continue
		}
		found = true
		var client string
		if err := json.Unmarshal(raw, &client); err != nil || !slices.Contains(allowed, client) {
			return false
		}
	}
	return found
}

// hasScopes reports whether every entry of required is among the token's
// granted scopes, the union of scope and scp. A claim of any other type
// grants nothing.
func (c *tokenClaims) hasScopes(required []string) bool {
	granted := append(spaceSeparated(c.Scope), spaceSeparated(c.SCP)...)
	var array []string
	if len(c.SCP) > 0 && json.Unmarshal(c.SCP, &array) == nil {
		granted = append(granted, array...)
	}
	for _, s := range required {
		if !slices.Contains(granted, s) {
			return false
		}
	}
	return true
}

// spaceSeparated returns the scopes in raw when it is a JSON string, and
// nothing otherwise.
func spaceSeparated(raw json.RawMessage) []string {
	var list string
	if len(raw) == 0 || json.Unmarshal(raw, &list) != nil {
		return nil
	}
	return strings.Fields(list)
}
