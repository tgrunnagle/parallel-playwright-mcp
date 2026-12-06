# E2E Test Infrastructure

This directory contains end-to-end tests for the Playwright MCP Server. Each test starts the real server binary as a subprocess, talks to it over HTTP as an MCP client, drives browser sessions, and checks cleanup.

## Directory Structure

```
e2e/
├── README.md                   # This file
├── e2e_test.go                 # Server, protocol, session, tool, and transport-security tests
├── auth_test.go                # Bearer-token auth, protected resource metadata, per-principal ownership and profiles
├── container_test.go           # Container tests against the image (build tag container; see below)
├── error_handling_test.go      # Error codes, error response structure, hints and tool descriptions naming only enabled tools
├── multitab_test.go            # Multi-tab workflows: opening, switching, per-tab state, closing
├── parallel_sessions_test.go   # Concurrent sessions across browsers, isolation, cleanup
├── workflow_test.go            # Multi-step automation workflows, screenshots, new tabs
├── helpers/
│   ├── server.go               # Test server lifecycle management
│   ├── client.go               # MCP client for test interactions
│   └── fixtures.go             # Test fixture servers
└── fixtures/
    ├── simple.html             # Basic HTML page for interaction tests
    ├── form.html               # Form elements for fill/submit tests
    ├── navigation.html         # Multi-page navigation test fixture
    └── data.json               # JSON body for fetch tests
```

## Running E2E Tests

### Prerequisites

Install Playwright browsers (if not already installed):

```bash
task setup
```

### Running Tests

Run all E2E tests:

```bash
task test:e2e
```

`task test:e2e` rebuilds the server binary first. When running `go test` by hand, rebuild after every code change:

```bash
task build
go test -v -tags=e2e ./e2e/...
```

The test helper looks for `bin/playwright-mcp-server` (`.exe` on Windows) and builds it only when it is **missing**; it never rebuilds an existing binary, so without `task build` a manual run silently tests the old server. To test a different binary, pass `helpers.WithBinaryPath(path)` to `NewTestServer`.

Run a specific test:

```bash
go test -v -tags=e2e -run TestServerStartsAndAcceptsConnections ./e2e/...
```

### Running Tests in Parallel

Each `NewTestServer` runs its own server process on a free port, so tests that call `t.Parallel()` can run at once; `-parallel` limits how many do:

```bash
go test -v -tags=e2e -parallel=4 ./e2e/...
```

Tests that don't call `t.Parallel()` still run one at a time. The free port is chosen by briefly listening on port 0, so another process can occasionally take it before the server starts.

### Container Tests

`container_test.go` carries the build tag `container`, not `e2e`, and tests the Docker image rather than the binary. It needs a Docker daemon (no Playwright install):

```bash
task test:container
```

`TestContainerHardening` runs `go run ./cmd/devdocker up --memory 1g` from the repository root, which builds this checkout's image and **replaces this checkout's deployment** (the one `task docker:up` manages), and removes the deployment with `devdocker down` when it ends. It also starts and removes one container of its own, `<deployment name>-no-seccomp`, run without the [hardened run flags](../README.md#hardened-run-flags). Its subtests drive the deployment's `/mcp` with `helpers.MCPClient` and inspect it with `docker exec`.

## Test Server Environment

`Start` runs the server with these environment variables, on top of the test process's own environment:

| Variable | Value | Why |
|----------|-------|-----|
| `MCP_HOST` | `127.0.0.1` | Local only |
| `MCP_PORT` | a free port | One server per test |
| `MCP_BROWSER_HEADLESS` | `true` | No browser windows |
| `MCP_LOG_LEVEL` | `info` | Quieter test output |
| `MCP_ALLOW_PRIVATE_NETWORK` | `true` | The fixture servers listen on `127.0.0.1`, which the [URL policy](../README.md#url-policy) refuses by default |

Add or override variables with `helpers.WithEnv("KEY=value", ...)`, such as `MCP_LOG_LEVEL=debug`, `MCP_PROFILE_DIR`, or `MCP_CONFIG_PATH` pointing at a config file written in `t.TempDir()` (see `startAuthServer` in [auth_test.go](auth_test.go)).

The server runs from the test's directory, which has no `config.yaml`, so it uses the built-in defaults: only Chromium is enabled, with its sandbox on. A test that creates Firefox or WebKit sessions passes `MCP_ENABLED_BROWSER_TYPES=chromium,firefox,webkit` (`allBrowserTypes` in [parallel_sessions_test.go](parallel_sessions_test.go)).

`Start(ctx)` runs the server with `exec.CommandContext(ctx, ...)`, so the server is killed when `ctx` ends: the test's context bounds the server's whole life, not just its startup.

## Writing E2E Tests

### Basic Test Structure

```go
//go:build e2e

package e2e

import (
    "context"
    "testing"
    "time"

    "github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
)

func TestMyFeature(t *testing.T) {
    ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
    defer cancel()

    // Start test server (it lives until Stop or until ctx ends)
    server := helpers.NewTestServer(t)
    if err := server.Start(ctx); err != nil {
        t.Fatalf("failed to start server: %v", err)
    }
    defer server.Stop()

    // Create MCP client
    client := helpers.NewMCPClient(server.MCPURL())
    if _, err := client.Initialize(ctx); err != nil {
        t.Fatalf("failed to initialize MCP client: %v", err)
    }

    // Create browser session
    sessionID, err := client.CreateSessionWithArgs(ctx, map[string]any{"browserType": "chromium"})
    if err != nil {
        t.Fatalf("failed to create session: %v", err)
    }
    defer client.CloseSession(ctx, sessionID)

    // ... your test logic ...
}
```

`CreateSession(ctx, browserType, headless)` also works, but `session_create` returns `[-32602]` for a `headless` that differs from the server's `browser.headless` setting. The test server always runs headless, so pass `true`, or use `CreateSessionWithArgs` and leave `headless` out.

### Protocol Versions and Auth

By default the client speaks the legacy protocol (`2025-11-25`): `Initialize` performs the handshake and the client carries `Mcp-Session-Id`; `Close` ends the MCP session with `DELETE /mcp`, which leaves browser sessions open.

- `helpers.WithModernProtocol()` makes the client speak the sessionless 2026-07-28 protocol. Skip `Initialize` (it returns an error for a modern client); probe with `Discover` instead. `Close` does nothing. See `TestModernClientWorkflow` in [e2e_test.go](e2e_test.go).
- `helpers.WithBearerToken(token)` sends `Authorization: Bearer <token>` on every request. The auth tests in [auth_test.go](auth_test.go) mint tokens with the in-process issuer in `pkg/auth/authtest` and enable auth through a config file passed with `WithEnv("MCP_CONFIG_PATH=...")`.

### Using Test Fixtures

The fixture servers register no `t.Cleanup`, so always `defer Close()`.

#### Static Fixtures

Use the `FixtureServer` to serve files from the `fixtures/` directory:

```go
fixtures := helpers.NewFixtureServer(t)
defer fixtures.Close()

url := fixtures.URL("simple.html")
client.Navigate(ctx, sessionID, url)
```

#### Inline Fixtures

For tests that need specific HTML content without creating files:

```go
html := `<!DOCTYPE html>
<html>
<body><h1 id="title">Test Page</h1></body>
</html>`

fixtures := helpers.NewInlineFixtureServer(html)
defer fixtures.Close()

client.Navigate(ctx, sessionID, fixtures.URL())
```

#### Multi-Page Fixtures

For tests that need multiple pages with different content:

```go
pages := map[string]string{
    "/page1": `<html><body>Page 1</body></html>`,
    "/page2": `<html><body>Page 2</body></html>`,
}

fixtures := helpers.NewMultiPageFixtureServer(pages)
defer fixtures.Close()

client.Navigate(ctx, sessionID, fixtures.URL("/page1"))
```

### Calling MCP Tools

Use the `MCPClient` to call MCP tools:

```go
// Convenience methods
sessionID, err := client.CreateSessionWithArgs(ctx, map[string]any{"browserType": "chromium"})
err = client.Navigate(ctx, sessionID, fixtures.URL("simple.html"))
alive, err := client.SessionAlive(ctx, sessionID)

// Generic tool call
result, err := client.CallTool(ctx, "extract_text", map[string]any{
    "sessionId": sessionID,
})
if err != nil {
    t.Fatalf("tool call failed: %v", err)
}
if result.IsError {
    t.Fatalf("extract_text returned an error: %v", result.Content)
}

err = client.CloseSession(ctx, sessionID)
```

`CallTool` returns an error only for a transport or JSON-RPC failure; a tool error comes back as a result with `IsError` set and the `[<code>] message` text in `Content`.

### Test Timeouts

Set appropriate timeouts for your tests:

```go
// Per-test timeout; it also bounds the server's life
ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
defer cancel()

// Custom HTTP client timeout for slow operations
client := helpers.NewMCPClient(server.MCPURL(),
    helpers.WithTimeout(2*time.Minute))
```

## Component Reference

### TestServer

Manages the MCP server lifecycle:

| Function or method | Description |
|--------------------|-------------|
| `NewTestServer(t, opts...)` | Creates a test server on a free port |
| `WithBinaryPath(path)` | Option: run this server binary instead of `bin/playwright-mcp-server` |
| `WithEnv(kv...)` | Option: add `KEY=value` environment variables for the server |
| `Start(ctx)` | Starts the server and waits for `/health`; the server is killed when `ctx` ends |
| `Stop()` | Stops the server and removes its captured output |
| `MCPURL()` | Returns the MCP endpoint URL |
| `HealthURL()` | Returns the health check URL |
| `Host()`, `Port()`, `Addr()` | Return the server host, port, and `host:port` |

### MCPClient

Interacts with the MCP server:

| Function or method | Description |
|--------------------|-------------|
| `NewMCPClient(baseURL, opts...)` | Creates a new MCP client |
| `WithTimeout(d)`, `WithHTTPClient(c)` | Options: HTTP timeout, or a custom `*http.Client` |
| `WithModernProtocol()` | Option: speak the sessionless 2026-07-28 protocol |
| `WithBearerToken(token)` | Option: send a bearer token on every request |
| `Initialize(ctx)` | Performs the legacy MCP initialization handshake |
| `Discover(ctx)` | Sends `server/discover` (modern clients only) |
| `CallTool(ctx, name, args)` | Calls an MCP tool |
| `ListTools(ctx)` | Lists available tools |
| `CreateSession(ctx, browserType, headless)` | Creates a browser session |
| `CreateSessionWithArgs(ctx, args)` | Calls `session_create` with any arguments and returns the session ID |
| `SessionAlive(ctx, sessionID)` | Reports whether a browser session still answers (this resets its idle timer) |
| `Navigate(ctx, sessionID, url)` | Navigates to a URL |
| `CloseSession(ctx, sessionID)` | Closes a browser session |
| `SessionID()`, `SawSessionHeader()` | The MCP session ID, and whether any response carried `Mcp-Session-Id` |
| `Close(ctx)` | Ends the legacy MCP session (no-op for a modern client) |

### Fixture servers

| Function or method | Description |
|--------------------|-------------|
| `NewFixtureServer(t)` | Serves `fixtures/`; `URL(name)` and `BaseURL()` |
| `NewInlineFixtureServer(html)` | Serves one HTML document; `URL()` |
| `NewMultiPageFixtureServer(pages)` | Serves a path-to-HTML map; `URL(path)` and `BaseURL()` |
| `Close()` | Stops the fixture server |

## Best Practices

1. **Always use `defer` for cleanup**: Ensure servers, sessions, and fixture servers are closed:
   ```go
   defer server.Stop()
   defer client.CloseSession(ctx, sessionID)
   defer fixtures.Close()
   ```

2. **Set appropriate timeouts**: Browser operations can be slow, use generous timeouts.

3. **Use parallel tests carefully**: Mark parallel-safe tests with `t.Parallel()`.

4. **Check for errors**: Check both the returned error and `result.IsError` from tool calls.

5. **Keep tests offline**: Serve pages from the fixture servers rather than the internet.

## Troubleshooting

### Server fails to start

- Run `task test:e2e`, or `task build` before `go test`, so the binary is current
- Check that Playwright browsers are installed: `task setup`
- Look for port conflicts in the error message

### Tests timeout

- Increase the test timeout (it also bounds the server's life)
- Check that the fixture server is accessible

### Browser session creation fails

- Ensure Playwright browsers are installed
- Don't pass `headless: false`; the test server runs headless and `session_create` refuses a `headless` that differs from it
- Look at server logs for detailed error messages

### Server logs

The server's stdout and stderr are captured to temporary files, printed when the test fails, and deleted when the server stops. For more detail, run the server at debug level:

```go
server := helpers.NewTestServer(t, helpers.WithEnv("MCP_LOG_LEVEL=debug"))
```
