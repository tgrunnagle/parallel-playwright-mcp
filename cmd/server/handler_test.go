package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth/authtest"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/tools"
)

// TestHTTPHandlerUsesConfiguredAllowedOrigins checks that server.allowedOrigins
// reaches the CORS middleware: with a configured list, a loopback origin the
// default list would admit is refused, and the configured origin is served.
func TestHTTPHandlerUsesConfiguredAllowedOrigins(t *testing.T) {
	cfg := config.LoadWithDefaults()
	cfg.Server.AllowedOrigins = []string{"https://app.example"}
	// The requests never create a browser session, so no pool is needed.
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

	post := func(origin string) *httptest.ResponseRecorder {
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
			`"capabilities":{},"clientInfo":{"name":"handler-test","version":"1.0.0"}}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if rec := post("http://localhost:6274"); rec.Code != http.StatusForbidden {
		t.Errorf("Origin http://localhost:6274: status = %d, want 403", rec.Code)
	}

	rec := post("https://app.example")
	if rec.Code != http.StatusOK {
		t.Errorf("Origin https://app.example: status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Errorf("Access-Control-Allow-Origin = %q, want https://app.example", got)
	}
}

// TestAllowedHostsOffLoopback checks that server.allowedHosts reaches the
// transport: with a list, a /mcp request arriving on a non-loopback address,
// as through a container's published port, is refused for a foreign Host and
// served for a listed one; with the default empty list it is served.
func TestAllowedHostsOffLoopback(t *testing.T) {
	initialize := func(handler http.Handler, host string) *httptest.ResponseRecorder {
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
			`"capabilities":{},"clientInfo":{"name":"handler-test","version":"1.0.0"}}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Host = host
		containerAddr := &net.TCPAddr{IP: net.ParseIP("172.17.0.2"), Port: 3000}
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, containerAddr))
		return serve(handler, req)
	}
	newHandler := func(hosts []string) http.Handler {
		cfg := config.LoadWithDefaults()
		cfg.Server.AllowedHosts = hosts
		return newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)
	}

	listed := newHandler([]string{"localhost"})
	if rec := initialize(listed, "evil.example"); rec.Code != http.StatusForbidden {
		t.Errorf("allowedHosts [localhost], Host evil.example: status = %d, want 403", rec.Code)
	}
	if rec := initialize(listed, "localhost:49200"); rec.Code != http.StatusOK {
		t.Errorf("allowedHosts [localhost], Host localhost:49200: status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	if rec := serve(listed, func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		req.Host = "evil.example"
		return req
	}()); rec.Code != http.StatusOK {
		t.Errorf("allowedHosts [localhost], GET /health with Host evil.example: status = %d, want 200", rec.Code)
	}

	if rec := initialize(newHandler(nil), "evil.example"); rec.Code != http.StatusOK {
		t.Errorf("default allowedHosts, Host evil.example off loopback: status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
}

const handlerTestResource = "https://mcp.example.com/mcp"

// authConfig returns a default configuration with auth enabled for resource,
// trusting each issuer with the default audience.
func authConfig(resource string, issuers ...*authtest.Issuer) *config.Config {
	cfg := config.LoadWithDefaults()
	cfg.Auth.Enabled = true
	cfg.Auth.Resource = resource
	for _, iss := range issuers {
		cfg.Auth.Issuers = append(cfg.Auth.Issuers, config.AuthIssuerConfig{Issuer: iss.URL()})
	}
	return cfg
}

// modernToolCall is a sessionless 2026-07-28 tools/call request for name.
func modernToolCall(name, token string) *http.Request {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{},` +
		`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientInfo":{"name":"handler-test","version":"1.0.0"},` +
		`"io.modelcontextprotocol/clientCapabilities":{}}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", name)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestAuthDisabledPassesThrough checks that with auth off, a request with no
// Authorization header is served as before and no metadata is published.
func TestAuthDisabledPassesThrough(t *testing.T) {
	cfg := config.LoadWithDefaults()
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
		`"capabilities":{},"clientInfo":{"name":"handler-test","version":"1.0.0"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if rec := serve(handler, req); rec.Code != http.StatusOK {
		t.Errorf("initialize without a token: status = %d, want 200; body: %s", rec.Code, rec.Body)
	}

	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		if rec := serve(handler, httptest.NewRequest(http.MethodGet, path, nil)); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 404", path, rec.Code)
		}
	}
}

// TestPrincipalReachesToolHandler checks that a tool behind newHTTPHandler
// sees the calling token's principal, for a sessionless modern request.
func TestPrincipalReachesToolHandler(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := authConfig(handlerTestResource, iss)

	var (
		mu   sync.Mutex
		seen *auth.Principal
	)
	mcpServer := server.NewMCPServer("handler-test", "1.0.0", server.WithToolCapabilities(true))
	mcpServer.AddTool(mcp.NewTool("whoami"), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if p, ok := auth.PrincipalFromContext(ctx); ok {
			mu.Lock()
			seen = &p
			mu.Unlock()
		}
		return mcp.NewToolResultText("ok"), nil
	})
	handler := newHTTPHandler(t.Context(), cfg, mcpServer, shutdown.NewRequestTracker(), nil)

	req := modernToolCall("whoami", iss.Token(t, "alice", handlerTestResource))
	rec := serve(handler, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Mcp-Session-Id") != "" {
		t.Errorf("modern request got Mcp-Session-Id %q", rec.Header().Get("Mcp-Session-Id"))
	}
	mu.Lock()
	defer mu.Unlock()
	if seen == nil || *seen != (auth.Principal{Issuer: iss.URL(), Subject: "alice"}) {
		t.Errorf("tool saw principal %+v, want {%s alice}; body: %s", seen, iss.URL(), rec.Body)
	}
}

// TestProtectedResourceMetadataMount checks where the metadata is served and
// that the challenge names the same URL, for a path-qualified and a bare
// resource.
func TestProtectedResourceMetadataMount(t *testing.T) {
	iss := authtest.NewIssuer(t)
	tests := []struct {
		resource, path, other string
	}{
		{"https://h/prefix/mcp", "/.well-known/oauth-protected-resource/prefix/mcp", "/.well-known/oauth-protected-resource"},
		{"https://h", "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"},
	}
	for _, tt := range tests {
		t.Run(tt.resource, func(t *testing.T) {
			cfg := authConfig(tt.resource, iss)
			handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

			rec := serve(handler, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status = %d, want 200", tt.path, rec.Code)
			}
			var doc struct {
				Resource             string   `json:"resource"`
				AuthorizationServers []string `json:"authorization_servers"`
				BearerMethods        []string `json:"bearer_methods_supported"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("decoding metadata: %v", err)
			}
			if doc.Resource != tt.resource || len(doc.AuthorizationServers) != 1 || doc.AuthorizationServers[0] != iss.URL() ||
				len(doc.BearerMethods) != 1 || doc.BearerMethods[0] != "header" {
				t.Errorf("metadata = %+v", doc)
			}
			if rec := serve(handler, httptest.NewRequest(http.MethodGet, tt.other, nil)); rec.Code != http.StatusNotFound {
				t.Errorf("GET %s: status = %d, want 404", tt.other, rec.Code)
			}

			rec = serve(handler, modernToolCall("session_create", ""))
			want := `Bearer resource_metadata="https://h` + tt.path + `"`
			if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != want {
				t.Errorf("no token: status = %d, WWW-Authenticate = %q; want 401 %q",
					rec.Code, rec.Header().Get("WWW-Authenticate"), want)
			}
		})
	}
}

// TestProtectedResourceMetadataScopes checks that scopes_supported is the
// union of the issuers' required scopes in config order, and is left out when
// no issuer requires one.
func TestProtectedResourceMetadataScopes(t *testing.T) {
	a, b := authtest.NewIssuer(t), authtest.NewIssuer(t)
	tests := []struct {
		name   string
		scopes [2][]string
		want   []string
	}{
		{"none", [2][]string{nil, nil}, nil},
		{"union in config order", [2][]string{{"mcp:use", "x"}, {"y", "x"}}, []string{"mcp:use", "x", "y"}},
		{"second issuer only", [2][]string{nil, {"mcp:use"}}, []string{"mcp:use"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := authConfig(handlerTestResource, a, b)
			cfg.Auth.Issuers[0].RequiredScopes = tt.scopes[0]
			cfg.Auth.Issuers[1].RequiredScopes = tt.scopes[1]
			handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

			rec := serve(handler, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			var doc map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("decoding metadata: %v", err)
			}
			got, present := doc["scopes_supported"]
			if tt.want == nil {
				if present {
					t.Errorf("scopes_supported = %v, want it left out", got)
				}
				return
			}
			list, _ := got.([]any)
			if len(list) != len(tt.want) {
				t.Fatalf("scopes_supported = %v, want %v", got, tt.want)
			}
			for i, s := range tt.want {
				if list[i] != s {
					t.Errorf("scopes_supported = %v, want %v", got, tt.want)
					break
				}
			}
		})
	}
}

// TestAuthIssuerPolicyReachesVerifier checks that an issuer's allowedClients,
// requiredScopes, and requireAccessTokenType reach the verifier through
// newHTTPHandler: each token below fails exactly one of them.
func TestAuthIssuerPolicyReachesVerifier(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := authConfig(handlerTestResource, iss)
	cfg.Auth.Issuers[0].AllowedClients = []string{"agent-client"}
	cfg.Auth.Issuers[0].RequiredScopes = []string{"mcp:use"}
	cfg.Auth.Issuers[0].RequireAccessTokenType = true
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

	tests := []struct {
		name      string
		typ       string
		client    string
		scope     string
		status    int
		challenge string // a substring of WWW-Authenticate, or "" for none
	}{
		{"meets every rule", "at+jwt", "agent-client", "mcp:use", http.StatusOK, ""},
		{"client not allowed", "at+jwt", "other-client", "mcp:use", http.StatusForbidden, ""},
		{"scope missing", "at+jwt", "agent-client", "other", http.StatusForbidden, `error="insufficient_scope"`},
		{"typ JWT", "JWT", "agent-client", "mcp:use", http.StatusUnauthorized, `error="invalid_token"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := iss.Claims("alice", handlerTestResource)
			claims["azp"] = tt.client
			claims["scope"] = tt.scope
			token := iss.SignWithHeader(t, map[string]any{"typ": tt.typ}, claims)
			rec := serve(handler, modernToolsList(token))
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d; body: %s", rec.Code, tt.status, rec.Body)
			}
			got := rec.Header().Get("WWW-Authenticate")
			if tt.challenge == "" && got != "" {
				t.Errorf("WWW-Authenticate = %q, want none", got)
			}
			if !strings.Contains(got, tt.challenge) {
				t.Errorf("WWW-Authenticate = %q, want it to contain %q", got, tt.challenge)
			}
		})
	}
}

// TestAuthChallengeIgnoresHost checks that the challenge names the metadata
// under auth.resource's host, whatever Host the request carries.
func TestAuthChallengeIgnoresHost(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := authConfig(handlerTestResource, iss)
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

	for _, token := range []string{"", "not-a-jwt"} {
		req := modernToolCall("session_create", token)
		req.Host = "evil.example"
		rec := serve(handler, req)
		got := rec.Header().Get("WWW-Authenticate")
		if rec.Code != http.StatusUnauthorized ||
			!strings.HasPrefix(got, `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`) {
			t.Errorf("token %q: status = %d, WWW-Authenticate = %q", token, rec.Code, got)
		}
		if strings.Contains(got, "evil.example") {
			t.Errorf("challenge names the request Host: %q", got)
		}
	}
}

// TestAuthCoversEveryMethod checks that auth wraps /mcp for every method, not
// only POST.
func TestAuthCoversEveryMethod(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := authConfig(handlerTestResource, iss)
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)

	want := `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		req := httptest.NewRequest(method, "/mcp", nil)
		req.Header.Set("Mcp-Session-Id", "mcp-session-without-a-token")
		rec := serve(handler, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s /mcp without a token: status = %d, want 401", method, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != want {
			t.Errorf("%s /mcp without a token: WWW-Authenticate = %q, want %q", method, got, want)
		}
	}
}

// modernToolsList is a sessionless 2026-07-28 tools/list request.
func modernToolsList(token string) *http.Request {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` +
		`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientInfo":{"name":"handler-test","version":"1.0.0"},` +
		`"io.modelcontextprotocol/clientCapabilities":{}}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/list")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

// TestSessionListRegistration checks that newHTTPHandler serves session_list
// with auth enabled, even when enabled_tools names it, and not with auth off.
func TestSessionListRegistration(t *testing.T) {
	listed := func(t *testing.T, cfg *config.Config, token string) bool {
		t.Helper()
		handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)
		rec := serve(handler, modernToolsList(token))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_create"`) {
			t.Fatalf("tools/list: status = %d, body: %s", rec.Code, rec.Body)
		}
		return strings.Contains(rec.Body.String(), `"session_list"`)
	}

	t.Run("auth enabled", func(t *testing.T) {
		iss := authtest.NewIssuer(t)
		cfg := authConfig(handlerTestResource, iss)
		if !listed(t, cfg, iss.Token(t, "alice", handlerTestResource)) {
			t.Error("tools/list with auth enabled does not include session_list")
		}
	})

	t.Run("auth enabled, named in enabled_tools", func(t *testing.T) {
		iss := authtest.NewIssuer(t)
		cfg := authConfig(handlerTestResource, iss)
		cfg.EnabledTools = []string{"session_create", "session_list"}
		if !listed(t, cfg, iss.Token(t, "alice", handlerTestResource)) {
			t.Error("tools/list does not include session_list named in enabled_tools")
		}
	})

	t.Run("auth disabled", func(t *testing.T) {
		if listed(t, config.LoadWithDefaults(), "") {
			t.Error("tools/list with auth disabled includes session_list")
		}
	})
}

// TestNewMCPServerSetsEnabledTools checks that error hints learn which tools
// the server registered: the configured list, without the auth-only tools when
// auth is off.
func TestNewMCPServerSetsEnabledTools(t *testing.T) {
	t.Cleanup(func() { mcperrors.SetEnabledTools(nil) })

	cfg := config.LoadWithDefaults()
	cfg.EnabledTools = []string{"session_create", "session_close", "navigate", "click", "session_list"}
	newMCPServer(cfg, session.NewManager(nil), nil)
	for name, want := range map[string]bool{
		"click":                  true,
		"session_create":         true,
		"get_accessibility_tree": false,
		"fetch":                  false,
		"session_list":           false, // auth-only, and auth is off
	} {
		if got := mcperrors.ToolEnabled(name); got != want {
			t.Errorf("ToolEnabled(%q) = %v, want %v", name, got, want)
		}
	}
	if s := mcperrors.MultipleMatchSuggestion(); s != "Use a more specific selector" {
		t.Errorf("MultipleMatchSuggestion() = %q, want the base sentence", s)
	}

	cfg.EnabledTools = nil
	newMCPServer(cfg, session.NewManager(nil), nil)
	if !mcperrors.ToolEnabled("get_accessibility_tree") || mcperrors.ToolEnabled("session_list") {
		t.Error("with every tool enabled and auth off, hints should name every tool but session_list")
	}
}

// warnCounter is a slog.Handler that counts the warnings whose message
// contains substr.
type warnCounter struct {
	substr string
	mu     *sync.Mutex
	n      *int
}

func (w warnCounter) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (w warnCounter) WithAttrs([]slog.Attr) slog.Handler           { return w }
func (w warnCounter) WithGroup(string) slog.Handler                { return w }
func (w warnCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn && strings.Contains(r.Message, w.substr) {
		w.mu.Lock()
		*w.n++
		w.mu.Unlock()
	}
	return nil
}

// TestSessionListSkippedFromDescriptions checks that with auth off and
// session_list named in MCP_ENABLED_TOOLS, startup logs one warning for it,
// tools/list leaves it out, and no tool or parameter description names it or
// another tool with an underscore in its name that the server does not serve
// (single-word names such as click are also English words, so the pkg/tools
// tests check them where the descriptions name them as tools).
func TestSessionListSkippedFromDescriptions(t *testing.T) {
	t.Cleanup(func() { mcperrors.SetEnabledTools(nil) })
	var (
		mu    sync.Mutex
		warns int
	)
	prev := slog.Default()
	slog.SetDefault(slog.New(warnCounter{substr: "session_list", mu: &mu, n: &warns}))
	t.Cleanup(func() { slog.SetDefault(prev) })

	t.Setenv("MCP_ENABLED_TOOLS", "session_create,session_close,session_list,navigate,navigate_and_extract_text,fetch")
	cfg, err := config.Load(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)
	rec := serve(handler, modernToolsList(""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_create"`) {
		t.Fatalf("tools/list: status = %d, body: %s", rec.Code, rec.Body)
	}
	var list struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decoding tools/list: %v", err)
	}
	var served, descriptions []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, child := range v {
				if text, ok := child.(string); ok && key == "description" {
					descriptions = append(descriptions, text)
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	for _, tool := range list.Result.Tools {
		served = append(served, tool["name"].(string))
		walk(tool)
	}
	if len(descriptions) == 0 {
		t.Fatalf("tools/list has no descriptions: %s", rec.Body)
	}
	if slices.Contains(served, "session_list") {
		t.Errorf("tools/list serves session_list with auth off: %v", served)
	}
	// navigate's description names go_back, for one, unless the enabled set is
	// recorded before Registry builds the descriptions.
	for _, name := range tools.AllToolNames {
		if !strings.Contains(name, "_") || slices.Contains(served, name) {
			continue
		}
		re := regexp.MustCompile(`\b` + name + `\b`)
		for _, text := range descriptions {
			if re.MatchString(text) {
				t.Errorf("a description names %s, which is not served: %q", name, text)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if warns != 1 {
		t.Errorf("startup logged %d warnings naming session_list, want 1", warns)
	}
}

// legacyRequest is a legacy (2025-11-25) request to /mcp: method with body,
// carrying token and the MCP session ID sid when they are set.
func legacyRequest(method, body, token, sid string) *http.Request {
	req := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

// legacyInitialize runs a legacy initialize on handler with token and
// returns the MCP session ID and the response.
func legacyInitialize(t *testing.T, handler http.Handler, token string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
		`"capabilities":{},"clientInfo":{"name":"handler-test","version":"1.0.0"}}}`
	rec := serve(handler, legacyRequest(http.MethodPost, body, token, ""))
	sid := rec.Header().Get("Mcp-Session-Id")
	if rec.Code != http.StatusOK || sid == "" {
		t.Fatalf("initialize: status = %d, Mcp-Session-Id = %q; body: %s", rec.Code, sid, rec.Body)
	}
	return sid, rec
}

// TestLegacyStreamDisabled checks that a legacy GET /mcp, the standalone
// stream, answers 405 for a well-formed Mcp-Session-Id: with auth off, and
// with auth on for the ID's creator and for another principal. It also checks
// that another principal's DELETE of the ID leaves its creator's tools/list
// working.
func TestLegacyStreamDisabled(t *testing.T) {
	// get sends a legacy GET. A stream that opens is ended after a second, so
	// the test fails rather than waits.
	get := func(handler http.Handler, token, sid string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		req := legacyRequest(http.MethodGet, "", token, sid).WithContext(ctx)
		req.Header.Set("Accept", "text/event-stream")
		return serve(handler, req)
	}

	t.Run("auth off", func(t *testing.T) {
		cfg := config.LoadWithDefaults()
		handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)
		sid, _ := legacyInitialize(t, handler, "")
		if rec := get(handler, "", sid); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET /mcp: status = %d, want 405; body: %s", rec.Code, rec.Body)
		}
	})

	iss := authtest.NewIssuer(t)
	cfg := authConfig(handlerTestResource, iss)
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)
	alice := iss.Token(t, "alice", handlerTestResource)
	bob := iss.Token(t, "bob", handlerTestResource)
	sid, _ := legacyInitialize(t, handler, alice)

	t.Run("auth on, creator", func(t *testing.T) {
		if rec := get(handler, alice, sid); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET /mcp: status = %d, want 405; body: %s", rec.Code, rec.Body)
		}
	})

	t.Run("auth on, another principal", func(t *testing.T) {
		if rec := get(handler, bob, sid); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET /mcp: status = %d, want 405; body: %s", rec.Code, rec.Body)
		}
	})

	t.Run("foreign DELETE is inert", func(t *testing.T) {
		if rec := serve(handler, legacyRequest(http.MethodDelete, "", bob, sid)); rec.Code != http.StatusOK {
			t.Errorf("bob's DELETE: status = %d, want 200; body: %s", rec.Code, rec.Body)
		}
		list := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
		rec := serve(handler, legacyRequest(http.MethodPost, list, alice, sid))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"session_create"`) {
			t.Errorf("alice's tools/list after bob's DELETE: status = %d, body: %s", rec.Code, rec.Body)
		}
	})
}

// TestServerDeclaresOnlyTools checks that a legacy initialize result declares
// the tools capability and no other. A capability that sends on streams, such
// as logging or resources with subscriptions, would need the standalone stream
// TestLegacyStreamDisabled turns off, and an Mcp-Session-Id bound to its
// principal.
func TestServerDeclaresOnlyTools(t *testing.T) {
	cfg := config.LoadWithDefaults()
	handler := newHTTPHandler(t.Context(), cfg, newMCPServer(cfg, session.NewManager(nil), nil), shutdown.NewRequestTracker(), nil)
	_, rec := legacyInitialize(t, handler, "")
	var resp struct {
		Result struct {
			Capabilities map[string]json.RawMessage `json:"capabilities"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decoding initialize: %v; body: %s", err, rec.Body)
	}
	var names []string
	for name := range resp.Result.Capabilities {
		names = append(names, name)
	}
	if len(names) != 1 || names[0] != "tools" {
		t.Errorf("capabilities = %v, want only tools; body: %s", names, rec.Body)
	}
}
