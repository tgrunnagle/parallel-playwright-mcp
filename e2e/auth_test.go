//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth/authtest"
)

// startAuthServer starts a server with auth enabled, its resource set to its
// own MCP URL, trusting issuers. It returns the server and the resource.
func startAuthServer(ctx context.Context, t *testing.T, issuers ...*authtest.Issuer) (*helpers.TestServer, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	server := helpers.NewTestServer(t, helpers.WithEnv("MCP_CONFIG_PATH="+cfgPath))
	resource := server.MCPURL()

	var b strings.Builder
	fmt.Fprintf(&b, "auth:\n  enabled: true\n  resource: %q\n  issuers:\n", resource)
	for _, iss := range issuers {
		fmt.Fprintf(&b, "    - issuer: %q\n", iss.URL())
	}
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
	server, resource := startAuthServer(ctx, t, iss)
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
		req.Header.Set("Origin", "http://localhost:6274")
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
