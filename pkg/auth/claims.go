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
// and each check decides which types it accepts.
type tokenClaims struct {
	jwt.RegisteredClaims

	// Client claims: client_id (RFC 9068), azp (OIDC, Entra v2.0, Auth0),
	// cid (Okta), appid (Entra v1.0).
	ClientID json.RawMessage `json:"client_id"`
	AZP      json.RawMessage `json:"azp"`
	CID      json.RawMessage `json:"cid"`
	AppID    json.RawMessage `json:"appid"`

	// Granted scopes: scope is a space-separated string (RFC 9068, Auth0);
	// scp is a space-separated string (Entra) or an array of strings (Okta).
	Scope json.RawMessage `json:"scope"`
	SCP   json.RawMessage `json:"scp"`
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
