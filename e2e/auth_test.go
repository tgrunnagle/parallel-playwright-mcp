//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth/authtest"
)

// startAuthServer starts a server with auth enabled, its resource set to its
// own MCP URL, trusting issuers. It returns the server and the resource.
func startAuthServer(ctx context.Context, t *testing.T, issuers ...*authtest.Issuer) (*helpers.TestServer, string) {
	t.Helper()
	return startAuthServerWithEnv(ctx, t, nil, issuers...)
}

// startAuthServerWithEnv is startAuthServer with extra environment variables
// for the server, such as MCP_PROFILE_DIR.
func startAuthServerWithEnv(ctx context.Context, t *testing.T, env []string, issuers ...*authtest.Issuer) (*helpers.TestServer, string) {
	t.Helper()
	return startAuthServerWithConfig(ctx, t, env, "", issuers...)
}

// startAuthServerWithConfig is startAuthServerWithEnv with extraYAML appended
// to the config file it writes, for sections other than auth, such as tools.
func startAuthServerWithConfig(ctx context.Context, t *testing.T, env []string, extraYAML string, issuers ...*authtest.Issuer) (*helpers.TestServer, string) {
	t.Helper()
	entries := make([]authIssuer, 0, len(issuers))
	for _, iss := range issuers {
		entries = append(entries, authIssuer{Issuer: iss})
	}
	return startAuthServerWithIssuers(ctx, t, env, extraYAML, entries...)
}

// authIssuer is a trusted issuer and its per-issuer keys, such as
// requiredScopes, written under its entry in the auth config.
type authIssuer struct {
	*authtest.Issuer
	// keys maps each key to its YAML flow value, such as `["mcp:use"]`.
	keys map[string]string
}

// startAuthServerWithIssuers is startAuthServerWithConfig with per-issuer
// keys.
func startAuthServerWithIssuers(ctx context.Context, t *testing.T, env []string, extraYAML string, issuers ...authIssuer) (*helpers.TestServer, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	server := helpers.NewTestServer(t, helpers.WithEnv(append([]string{"MCP_CONFIG_PATH=" + cfgPath}, env...)...))
	resource := server.MCPURL()

	var b strings.Builder
	fmt.Fprintf(&b, "auth:\n  enabled: true\n  resource: %q\n  issuers:\n", resource)
	for _, iss := range issuers {
		fmt.Fprintf(&b, "    - issuer: %q\n", iss.URL())
		for _, key := range slices.Sorted(maps.Keys(iss.keys)) {
			fmt.Fprintf(&b, "      %s: %s\n", key, iss.keys[key])
		}
	}
	b.WriteString(extraYAML)
	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("writing config: %v", err)
	}

	if err := server.Start(ctx); err != nil {
		t.Fatalf("failed to start server: %v", err)
	}
	t.Cleanup(func() { server.Stop() })
	return server, resource
}

// rawPost sends an initialize request to the MCP endpoint with the given
// headers, set verbatim (not canonicalized), and returns the response.
func rawPost(ctx context.Context, t *testing.T, url string, headers map[string]string) *http.Response {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
		`"capabilities":{},"clientInfo":{"name":"e2e-auth","version":"1.0.0"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header[k] = []string{v}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

// TestAuthRequiredForMCP verifies that with auth enabled, /mcp requires a
// valid bearer token from modern and legacy clients alike, while /health and
// CORS preflight do not.
func TestAuthRequiredForMCP(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	iss := authtest.NewIssuer(t)
	// The preflight check below comes from MCP Inspector's origin, which
	// must be listed to be served.
	server, resource := startAuthServerWithEnv(ctx, t, []string{"MCP_ALLOWED_ORIGINS=" + inspectorOrigin}, iss)
	token := iss.Token(t, "alice", resource)
	wantChallenge := fmt.Sprintf(`Bearer resource_metadata="http://127.0.0.1:%d/.well-known/oauth-protected-resource/mcp"`, server.Port())

	const fixtureText = "auth fixture"
	fixture := helpers.NewInlineFixtureServer("<html><body><p>" + fixtureText + "</p></body></html>")
	defer fixture.Close()

	t.Run("no token", func(t *testing.T) {
		for name, headers := range map[string]map[string]string{
			"no Authorization": {},
			"Basic":            {"Authorization": "Basic dXNlcjpwYXNz"},
			"empty Bearer":     {"Authorization": "Bearer "},
		} {
			resp := rawPost(ctx, t, server.MCPURL(), headers)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s: status = %d, want 401", name, resp.StatusCode)
			}
			if got := resp.Header.Get("WWW-Authenticate"); got != wantChallenge {
				t.Errorf("%s: WWW-Authenticate = %q, want %q", name, got, wantChallenge)
			}
		}

		resp := rawPost(ctx, t, server.MCPURL(), map[string]string{"authorization": "bearer " + token})
		if resp.StatusCode != http.StatusOK {
			t.Errorf("lowercase authorization: bearer: status = %d, want 200", resp.StatusCode)
		}

		// A legacy client's valid MCP session does not stand in for a token.
		legacy := helpers.NewMCPClient(server.MCPURL(), helpers.WithBearerToken(token))
		if _, err := legacy.Initialize(ctx); err != nil {
			t.Fatalf("initialize with a token: %v", err)
		}
		defer legacy.Close(ctx)
		resp = rawPost(ctx, t, server.MCPURL(), map[string]string{"Mcp-Session-Id": legacy.SessionID()})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("valid Mcp-Session-Id, no token: status = %d, want 401", resp.StatusCode)
		}
		if got := resp.Header.Get("WWW-Authenticate"); got != wantChallenge {
			t.Errorf("valid Mcp-Session-Id, no token: WWW-Authenticate = %q, want %q", got, wantChallenge)
		}
	})

	t.Run("modern client", func(t *testing.T) {
		client := helpers.NewMCPClient(server.MCPURL(), helpers.WithModernProtocol(), helpers.WithBearerToken(token))
		if _, err := client.Discover(ctx); err != nil {
			t.Fatalf("server/discover: %v", err)
		}
		if err := runSessionWorkflow(ctx, client, fixture.URL(), fixtureText); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("legacy client", func(t *testing.T) {
		client := helpers.NewMCPClient(server.MCPURL(), helpers.WithBearerToken(token))
		if _, err := client.Initialize(ctx); err != nil {
			t.Fatalf("initialize: %v", err)
		}
		defer client.Close(ctx)
		if err := runSessionWorkflow(ctx, client, fixture.URL(), fixtureText); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("health and preflight", func(t *testing.T) {
		resp, err := http.Get(server.HealthURL())
		if err != nil {
			t.Fatalf("GET /health: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /health: status = %d, want 200", resp.StatusCode)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodOptions, server.MCPURL(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", inspectorOrigin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("OPTIONS /mcp: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("OPTIONS /mcp: status = %d, want 204", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != inspectorOrigin {
			t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, inspectorOrigin)
		}
		if got := resp.Header.Get("Access-Control-Expose-Headers"); !strings.Contains(got, "WWW-Authenticate") {
			t.Errorf("Access-Control-Expose-Headers = %q, want it to list WWW-Authenticate", got)
		}
	})
}

// TestProtectedResourceMetadata verifies the RFC 9728 document a client
// discovers from the challenge.
func TestProtectedResourceMetadata(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	a, b := authtest.NewIssuer(t), authtest.NewIssuer(t)
	server, resource := startAuthServer(ctx, t, a, b)

	url := fmt.Sprintf("http://%s/.well-known/oauth-protected-resource/mcp", server.Addr())
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d, want 200", url, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var doc struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatalf("decoding metadata: %v", err)
	}
	if doc.Resource != resource {
		t.Errorf("resource = %q, want %q", doc.Resource, resource)
	}
	if len(doc.AuthorizationServers) != 2 || doc.AuthorizationServers[0] != a.URL() || doc.AuthorizationServers[1] != b.URL() {
		t.Errorf("authorization_servers = %v, want [%s %s]", doc.AuthorizationServers, a.URL(), b.URL())
	}
}

// TestIDTokenRefused verifies that with a client ID listed in audiences, an
// ID token for that client, marked by its nonce, gets 401, while the same
// token without the nonce is admitted.
func TestIDTokenRefused(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	const clientID = "e2e-agent-client"
	iss := authtest.NewIssuer(t)
	server, _ := startAuthServerWithIssuers(ctx, t, nil, "",
		authIssuer{Issuer: iss, keys: map[string]string{"audiences": `["` + clientID + `"]`}})

	idToken := iss.Claims("alice", clientID)
	idToken["nonce"] = "n-0S6_WzA2Mj"
	resp := rawPost(ctx, t, server.MCPURL(), map[string]string{"Authorization": "Bearer " + iss.Sign(t, idToken)})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("token with nonce: status = %d, want 401", resp.StatusCode)
	}
	want := fmt.Sprintf(`Bearer resource_metadata="http://127.0.0.1:%d/.well-known/oauth-protected-resource/mcp", error="invalid_token"`, server.Port())
	if got := resp.Header.Get("WWW-Authenticate"); got != want {
		t.Errorf("token with nonce: WWW-Authenticate = %q, want %q", got, want)
	}

	delete(idToken, "nonce")
	resp = rawPost(ctx, t, server.MCPURL(), map[string]string{"Authorization": "Bearer " + iss.Sign(t, idToken)})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("same token without nonce: status = %d, want 200", resp.StatusCode)
	}
}

// TestRequiredScopes verifies an issuer's requiredScopes end to end: a token
// without the scope gets 403 with a challenge naming it, a token with it
// creates a session, and the metadata lists it.
func TestRequiredScopes(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	iss := authtest.NewIssuer(t)
	server, resource := startAuthServerWithIssuers(ctx, t, nil, "",
		authIssuer{Issuer: iss, keys: map[string]string{"requiredScopes": `["mcp:use"]`}})
	metadataURL := fmt.Sprintf("http://127.0.0.1:%d/.well-known/oauth-protected-resource/mcp", server.Port())

	t.Run("without the scope", func(t *testing.T) {
		claims := iss.Claims("alice", resource)
		claims["scope"] = "openid profile"
		resp := rawPost(ctx, t, server.MCPURL(), map[string]string{"Authorization": "Bearer " + iss.Sign(t, claims)})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d, want 403", resp.StatusCode)
		}
		want := `Bearer resource_metadata="` + metadataURL + `", error="insufficient_scope", scope="mcp:use"`
		if got := resp.Header.Get("WWW-Authenticate"); got != want {
			t.Errorf("WWW-Authenticate = %q, want %q", got, want)
		}
	})

	t.Run("with the scope", func(t *testing.T) {
		claims := iss.Claims("alice", resource)
		claims["scope"] = "openid mcp:use"
		client := modernAuthClient(ctx, t, server, iss.Sign(t, claims))
		sessionID, err := client.CreateSession(ctx, "chromium", true)
		if err != nil {
			t.Fatalf("session_create: %v", err)
		}
		if err := client.CloseSession(ctx, sessionID); err != nil {
			t.Errorf("session_close: %v", err)
		}
	})

	t.Run("metadata", func(t *testing.T) {
		resp, err := http.Get(metadataURL)
		if err != nil {
			t.Fatalf("GET %s: %v", metadataURL, err)
		}
		defer resp.Body.Close()
		var doc map[string]json.RawMessage
		if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
			t.Fatalf("decoding metadata: %v", err)
		}
		if got := string(doc["scopes_supported"]); got != `["mcp:use"]` {
			t.Errorf("scopes_supported = %s, want [\"mcp:use\"]", got)
		}
	})
}

// modernAuthClient returns a 2026-07-28 client presenting token, after
// server/discover.
func modernAuthClient(ctx context.Context, t *testing.T, server *helpers.TestServer, token string) *helpers.MCPClient {
	t.Helper()
	client := helpers.NewMCPClient(server.MCPURL(), helpers.WithModernProtocol(), helpers.WithBearerToken(token))
	if _, err := client.Discover(ctx); err != nil {
		t.Fatalf("server/discover: %v", err)
	}
	return client
}

// callText calls tool and returns its text and whether it is an error result.
func callText(ctx context.Context, t *testing.T, client *helpers.MCPClient, tool string, args map[string]any) (string, bool) {
	t.Helper()
	result, err := client.CallTool(ctx, tool, args)
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return extractTextContent(result), result.IsError
}

// listSessionIDs calls session_list and returns the listed session IDs.
func listSessionIDs(ctx context.Context, t *testing.T, client *helpers.MCPClient) []string {
	t.Helper()
	text, isErr := callText(ctx, t, client, "session_list", map[string]any{})
	if isErr {
		t.Fatalf("session_list returned an error: %s", text)
	}
	var list struct {
		Sessions []struct {
			SessionID string `json:"sessionId"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		t.Fatalf("decoding session_list %q: %v", text, err)
	}
	ids := make([]string, 0, len(list.Sessions))
	for _, s := range list.Sessions {
		ids = append(ids, s.SessionID)
	}
	slices.Sort(ids)
	return ids
}

// TestPrincipalOwnership verifies that with auth enabled a session handle
// works only for the principal (iss, sub) that created it: another subject
// presenting it gets exactly the error an unknown handle gets, and the owner
// still drives it from a new client with a new token.
func TestPrincipalOwnership(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	iss := authtest.NewIssuer(t)
	profileDir := filepath.Join(t.TempDir(), "profiles")
	server, resource := startAuthServerWithEnv(ctx, t, []string{"MCP_PROFILE_DIR=" + profileDir}, iss)

	const fixtureText = "ownership fixture"
	fixture := helpers.NewInlineFixtureServer("<html><head><title>Owned</title></head><body><p>" + fixtureText + "</p></body></html>")
	defer fixture.Close()

	alice := modernAuthClient(ctx, t, server, iss.Token(t, "alice", resource))
	bob := modernAuthClient(ctx, t, server, iss.Token(t, "bob", resource))

	owned, err := alice.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("alice's session_create: %v", err)
	}
	if err := alice.Navigate(ctx, owned, fixture.URL()); err != nil {
		t.Fatalf("alice's navigate: %v", err)
	}

	// A random handle, the baseline every foreign handle must match.
	unknown := "sess-0f1e2d3c-4b5a-4968-8776-655443322110"
	calls := []struct {
		tool string
		args func(id string) map[string]any
	}{
		{"navigate", func(id string) map[string]any { return map[string]any{"sessionId": id, "url": fixture.URL()} }},
		{"screenshot", func(id string) map[string]any { return map[string]any{"sessionId": id} }},
		{"tab_new", func(id string) map[string]any { return map[string]any{"sessionId": id} }},
		{"tab_list", func(id string) map[string]any { return map[string]any{"sessionId": id} }},
		{"tab_switch", func(id string) map[string]any { return map[string]any{"sessionId": id, "tabId": "tab-1"} }},
		{"tab_close", func(id string) map[string]any { return map[string]any{"sessionId": id, "tabId": "tab-1"} }},
		{"fetch", func(id string) map[string]any { return map[string]any{"sessionId": id, "url": fixture.URL()} }},
		{"session_save_profile", func(id string) map[string]any { return map[string]any{"sessionId": id, "profile": "probe"} }},
		{"session_close", func(id string) map[string]any { return map[string]any{"sessionId": id} }},
	}
	for _, c := range calls {
		foreign, foreignErr := callText(ctx, t, bob, c.tool, c.args(owned))
		random, randomErr := callText(ctx, t, bob, c.tool, c.args(unknown))
		if !foreignErr || !randomErr {
			t.Errorf("%s: foreign handle error = %v, unknown handle error = %v; want both errors (foreign: %q)", c.tool, foreignErr, randomErr, foreign)
			continue
		}
		if got, want := strings.ReplaceAll(foreign, owned, "<handle>"), strings.ReplaceAll(random, unknown, "<handle>"); got != want {
			t.Errorf("%s: foreign handle error %q differs from unknown handle error %q", c.tool, got, want)
		}
	}

	// bob's session_save_profile wrote nothing.
	_ = filepath.WalkDir(profileDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("session_save_profile on a foreign handle wrote %s", path)
		}
		return nil
	})

	// alice, from a new client with a new token, still drives and closes it.
	again := modernAuthClient(ctx, t, server, iss.Token(t, "alice", resource))
	text, isErr := callText(ctx, t, again, "extract_text", map[string]any{"sessionId": owned})
	if isErr || !strings.Contains(text, fixtureText) {
		t.Errorf("alice's extract_text from a new client = %q (error %v), want the fixture text", text, isErr)
	}
	if err := again.CloseSession(ctx, owned); err != nil {
		t.Errorf("alice's session_close from a new client: %v", err)
	}

	t.Run("session_list", func(t *testing.T) {
		var aliceIDs []string
		for i := 0; i < 2; i++ {
			id, err := alice.CreateSession(ctx, "chromium", true)
			if err != nil {
				t.Fatalf("alice's session_create: %v", err)
			}
			aliceIDs = append(aliceIDs, id)
		}
		bobID, err := bob.CreateSession(ctx, "chromium", true)
		if err != nil {
			t.Fatalf("bob's session_create: %v", err)
		}
		slices.Sort(aliceIDs)

		// Hold a temporary session open while alice lists: the slow page
		// keeps navigate_and_extract_text's session alive until released.
		// Release runs before Close, so a failing assertion below cannot leave
		// the handler parked and Close waiting on it.
		reached := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseSlow := func() { releaseOnce.Do(func() { close(release) }) }
		slowServer := newBlockingServer(reached, release)
		defer slowServer.Close()
		defer releaseSlow()
		// The client and token are built here: they can call t.Fatalf, which
		// must run on the test goroutine.
		temp := modernAuthClient(ctx, t, server, iss.Token(t, "alice", resource))
		tempDone := make(chan struct{})
		go func() {
			defer close(tempDone)
			_, _ = temp.CallTool(ctx, "navigate_and_extract_text", map[string]any{"url": slowServer.URL})
		}()
		select {
		case <-reached:
		case <-time.After(60 * time.Second):
			t.Fatal("navigate_and_extract_text never reached the slow page")
		}

		if got := listSessionIDs(ctx, t, alice); !slices.Equal(got, aliceIDs) {
			t.Errorf("alice's session_list = %v, want %v", got, aliceIDs)
		}
		if got := listSessionIDs(ctx, t, bob); !slices.Equal(got, []string{bobID}) {
			t.Errorf("bob's session_list = %v, want [%s]", got, bobID)
		}
		releaseSlow()
		<-tempDone
	})
}

// TestProfilePerPrincipal verifies that with auth enabled each principal's
// profiles are its own: bob loading alice's profile name starts clean, bob
// saving it leaves alice's file alone, and each deletes only its own. carol,
// who saves nothing, lists no profiles at any point, and her delete of alice's
// name finds nothing and leaves alice's file alone.
func TestProfilePerPrincipal(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	cookies := make(chan string, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: r.URL.Query().Get("who"), Path: "/", Expires: time.Now().Add(time.Hour)})
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><body>Signed in</body></html>")
	})
	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		select {
		case cookies <- r.Header.Get("Cookie"):
		default:
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><body>Account</body></html>")
	})
	fixture := httptest.NewServer(mux)
	defer fixture.Close()

	iss := authtest.NewIssuer(t)
	profileDir := filepath.Join(t.TempDir(), "profiles")
	server, resource := startAuthServerWithEnv(ctx, t, []string{"MCP_PROFILE_DIR=" + profileDir}, iss)
	alice := modernAuthClient(ctx, t, server, iss.Token(t, "alice", resource))
	bob := modernAuthClient(ctx, t, server, iss.Token(t, "bob", resource))
	carol := modernAuthClient(ctx, t, server, iss.Token(t, "carol", resource))

	signInAndSave := func(client *helpers.MCPClient, who string) {
		t.Helper()
		id, err := client.CreateSession(ctx, "chromium", true)
		if err != nil {
			t.Fatalf("%s session_create: %v", who, err)
		}
		if err := client.Navigate(ctx, id, fixture.URL+"/login?who="+who); err != nil {
			t.Fatalf("%s navigate /login: %v", who, err)
		}
		if text, isErr := callText(ctx, t, client, "session_save_profile", map[string]any{"sessionId": id, "profile": "shop"}); isErr {
			t.Fatalf("%s session_save_profile: %s", who, text)
		}
		_ = client.CloseSession(ctx, id)
	}
	accountCookie := func(client *helpers.MCPClient, who string) string {
		t.Helper()
		id, err := client.CreateSessionWithArgs(ctx, map[string]any{"profile": "shop"})
		if err != nil {
			t.Fatalf("%s session_create with profile: %v", who, err)
		}
		defer client.CloseSession(ctx, id)
		if err := client.Navigate(ctx, id, fixture.URL+"/account"); err != nil {
			t.Fatalf("%s navigate /account: %v", who, err)
		}
		select {
		case c := <-cookies:
			return c
		case <-ctx.Done():
			t.Fatal("no /account request seen")
			return ""
		}
	}
	profileFiles := func() []string {
		matches, err := filepath.Glob(filepath.Join(profileDir, "*", "shop.json"))
		if err != nil {
			t.Fatal(err)
		}
		return matches
	}

	listNames := func(client *helpers.MCPClient, who string) []string {
		t.Helper()
		text, isErr := callText(ctx, t, client, "session_list_profiles", map[string]any{})
		if isErr {
			t.Fatalf("%s session_list_profiles: %s", who, text)
		}
		var list struct {
			Profiles []struct {
				Name  string `json:"name"`
				Bytes int64  `json:"bytes"`
			} `json:"profiles"`
			Limit int `json:"limit"`
		}
		if err := json.Unmarshal([]byte(text), &list); err != nil {
			t.Fatalf("%s session_list_profiles is not JSON: %v: %s", who, err, text)
		}
		if list.Profiles == nil || list.Limit != 20 {
			t.Errorf("%s session_list_profiles = %s, want a profiles array and limit 20", who, text)
		}
		names := []string{}
		for _, p := range list.Profiles {
			if p.Bytes <= 0 {
				t.Errorf("%s profile %s has %d bytes", who, p.Name, p.Bytes)
			}
			names = append(names, p.Name)
		}
		return names
	}

	carolEmpty := func(when string) {
		t.Helper()
		if got := listNames(carol, "carol"); len(got) != 0 {
			t.Errorf("carol's profiles %s = %v, want none", when, got)
		}
	}

	carolEmpty("before any save")
	signInAndSave(alice, "alice")
	if got := listNames(alice, "alice"); len(got) != 1 || got[0] != "shop" {
		t.Errorf("alice's profiles = %v, want [shop]", got)
	}
	carolEmpty("after alice's save")
	files := profileFiles()
	if len(files) != 1 {
		t.Fatalf("profile files after alice's save = %v, want one in a per-principal directory", files)
	}
	aliceFile := files[0]
	aliceBytes, err := os.ReadFile(aliceFile)
	if err != nil {
		t.Fatal(err)
	}

	if text, isErr := callText(ctx, t, carol, "session_delete_profile", map[string]any{"profile": "shop"}); isErr || text != "No profile saved as shop" {
		t.Errorf("carol's delete of shop = %q (error %v), want No profile saved as shop", text, isErr)
	}
	if after, err := os.ReadFile(aliceFile); err != nil || string(after) != string(aliceBytes) {
		t.Errorf("alice's profile changed after carol's delete (err %v)", err)
	}
	carolEmpty("after her delete")

	if got := accountCookie(bob, "bob"); got != "" {
		t.Errorf("bob's session from profile shop sent Cookie %q, want a clean session", got)
	}

	signInAndSave(bob, "bob")
	if after, err := os.ReadFile(aliceFile); err != nil || string(after) != string(aliceBytes) {
		t.Errorf("alice's profile changed after bob saved shop (err %v)", err)
	}
	if files := profileFiles(); len(files) != 2 {
		t.Errorf("profile files after both saves = %v, want two", files)
	}

	if got := accountCookie(alice, "alice"); got != "sid=alice" {
		t.Errorf("alice's session from profile shop sent Cookie %q, want sid=alice", got)
	}

	// bob deletes his own shop; alice's stays, then alice deletes hers.
	if text, isErr := callText(ctx, t, bob, "session_delete_profile", map[string]any{"profile": "shop"}); isErr || text != "Deleted profile: shop" {
		t.Errorf("bob's delete of his shop = %q (error %v), want Deleted profile: shop", text, isErr)
	}
	if got := listNames(bob, "bob"); len(got) != 0 {
		t.Errorf("bob's profiles after his delete = %v, want none", got)
	}
	if _, err := os.Stat(aliceFile); err != nil {
		t.Errorf("alice's profile after bob's delete: %v", err)
	}
	if text, isErr := callText(ctx, t, alice, "session_delete_profile", map[string]any{"profile": "shop"}); isErr || text != "Deleted profile: shop" {
		t.Errorf("alice's delete of shop = %q (error %v), want Deleted profile: shop", text, isErr)
	}
	if got := listNames(alice, "alice"); len(got) != 0 {
		t.Errorf("alice's profiles after her delete = %v, want none", got)
	}
	carolEmpty("at the end")
}

// TestCallLimitPerPrincipal verifies tools.maxConcurrentCallsPerPrincipal
// against the real server: while alice holds two wait_for calls on a selector
// that never appears, her third call is refused with the per-principal text,
// and bob's session_create succeeds meanwhile.
func TestCallLimitPerPrincipal(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	iss := authtest.NewIssuer(t)
	server, resource := startAuthServerWithConfig(ctx, t, nil, "tools:\n  maxConcurrentCallsPerPrincipal: 2\n", iss)

	fixture := helpers.NewInlineFixtureServer("<html><head><title>Call limit</title></head><body><p>nothing to wait for</p></body></html>")
	defer fixture.Close()

	aliceToken := iss.Token(t, "alice", resource)
	alice := modernAuthClient(ctx, t, server, aliceToken)
	bob := modernAuthClient(ctx, t, server, iss.Token(t, "bob", resource))

	sessionID, err := alice.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("alice's session_create: %v", err)
	}
	if err := alice.Navigate(ctx, sessionID, fixture.URL()); err != nil {
		t.Fatalf("alice's navigate: %v", err)
	}

	// Two wait_for calls that run to their timeout, each on its own client.
	// The clients are built here: they can call t.Fatalf, which must run on
	// the test goroutine.
	const want = "[-32603] Call limit reached: you have your limit of tools.maxConcurrentCallsPerPrincipal (2) tool calls in flight. Wait for one to finish, then retry."
	const holdMs = 15000
	var held sync.WaitGroup
	for i := range 2 {
		client := modernAuthClient(ctx, t, server, aliceToken)
		held.Add(1)
		go func() {
			defer held.Done()
			for {
				text, isErr := callTextNoFatal(ctx, client, "wait_for", map[string]any{
					"sessionId": sessionID, "selector": "#never-appears", "timeout": float64(holdMs),
				})
				// The probe below may hold alice's other slot for a moment;
				// a wait_for refused then tries again.
				if isErr && text == want && ctx.Err() == nil {
					time.Sleep(20 * time.Millisecond)
					continue
				}
				if !isErr || !strings.HasPrefix(text, "[-32003]") {
					t.Errorf("held wait_for %d = %q (error %v), want its [-32003] timeout", i, text, isErr)
				}
				return
			}
		}()
	}
	defer held.Wait()

	// The held calls reach the server in their own time, so alice's third
	// call is retried until it is refused. The probes run one at a time, so
	// a refused probe means both wait_for calls are in flight.
	deadline := time.Now().Add(holdMs / 2 * time.Millisecond)
	var text string
	var isErr bool
	for time.Now().Before(deadline) {
		text, isErr = callText(ctx, t, alice, "tab_list", map[string]any{"sessionId": sessionID})
		if isErr {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !isErr || text != want {
		t.Fatalf("alice's third call = %q (error %v), want %q", text, isErr, want)
	}

	// bob is not held up by alice's calls.
	bobSession, err := bob.CreateSession(ctx, "chromium", true)
	if err != nil {
		t.Fatalf("bob's session_create while alice is at her limit: %v", err)
	}
	if err := bob.CloseSession(ctx, bobSession); err != nil {
		t.Errorf("bob's session_close: %v", err)
	}
}

// callTextNoFatal is callText for goroutines other than the test's: a
// transport error is returned as error text rather than failing the test.
func callTextNoFatal(ctx context.Context, client *helpers.MCPClient, tool string, args map[string]any) (string, bool) {
	result, err := client.CallTool(ctx, tool, args)
	if err != nil {
		return tool + ": " + err.Error(), false
	}
	return extractTextContent(result), result.IsError
}

// newBlockingServer serves a page that signals reached on its first request,
// then holds the response until release is closed or the request ends.
func newBlockingServer(reached, release chan struct{}) *httptest.Server {
	var once sync.Once
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(reached) })
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><body>slow</body></html>")
	}))
}

// TestBrowserPerPrincipal verifies that with auth on each principal has its
// own browser process: text alice copies is pasted in her second session but
// not in bob's.
func TestBrowserPerPrincipal(t *testing.T) {
	skipClipboardOffLinux(t)
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), defaultTimeout)
	defer cancel()

	iss := authtest.NewIssuer(t)
	server, resource := startAuthServer(ctx, t, iss)
	alice := modernAuthClient(ctx, t, server, iss.Token(t, "alice", resource))
	bob := modernAuthClient(ctx, t, server, iss.Token(t, "bob", resource))

	create := func(client *helpers.MCPClient) string {
		t.Helper()
		id, err := client.CreateSession(ctx, "chromium", true)
		if err != nil {
			t.Fatalf("session_create: %v", err)
		}
		t.Cleanup(func() { client.CloseSession(context.Background(), id) })
		return id
	}
	aliceFirst, aliceSecond, bobSession := create(alice), create(alice), create(bob)

	const text = "copied by alice"
	copyInSession(ctx, t, alice, aliceFirst, text)
	if got := pasteInSession(ctx, t, alice, aliceSecond); got != text {
		t.Errorf("alice's second session pasted %q, want %q: a principal's sessions share one browser", got, text)
	}
	if got := pasteInSession(ctx, t, bob, bobSession); got != "" {
		t.Errorf("bob's session pasted %q, want nothing: alice's copy reached another principal", got)
	}
}
