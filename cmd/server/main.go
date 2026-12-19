// Package main is the entry point for the Playwright MCP Server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"

	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/config"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/middleware"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/tools"
)

// HealthResponse represents the health check response structure.
type HealthResponse struct {
	// Status is "ok", or "unhealthy" while any engine is unresponsive.
	Status  string `json:"status"`
	Version string `json:"version"`
	// Engines holds one entry per launched browser engine, "ok" or
	// "unresponsive". It is empty before the first session, and absent
	// unless the request came from a loopback address.
	Engines map[browser.BrowserType]browser.EngineStatus `json:"engines,omitzero"`
}

// healthHandler returns an HTTP handler function for the /health endpoint.
// engines reports the launched browser engines; nil reports none. While any
// engine is unresponsive the endpoint answers 503 with status "unhealthy", so
// a container health check sees the server as unhealthy. The endpoint needs
// no token, so it names the engines only to a caller on the same host: one
// whose connection comes from a loopback address. No header is consulted.
func healthHandler(version string, engines enginesFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		response := HealthResponse{
			Status:  "ok",
			Version: version,
		}
		reported := map[browser.BrowserType]browser.EngineStatus{}
		if engines != nil {
			for browserType, status := range engines() {
				reported[browserType] = status
			}
		}
		code := http.StatusOK
		for _, status := range reported {
			if status == browser.EngineUnresponsive {
				response.Status = "unhealthy"
				code = http.StatusServiceUnavailable
			}
		}
		if fromLoopback(r) {
			response.Engines = reported
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(response)
	}
}

// fromLoopback reports whether r's connection comes from a loopback address,
// IPv4-mapped IPv6 included, judged by the connection's remote address alone.
func fromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

const serverName = "playwright-mcp"

// serverVersion is reported in the MCP serverInfo, on /health, and in the
// startup log. Release builds set it to the released version, without a "v"
// (-ldflags "-X main.serverVersion=1.2.3"; see release-artifacts.yml and the
// Dockerfile's VERSION argument); other builds report "dev".
var serverVersion = "dev"

func main() {
	// Exit code to use after panic cleanup
	exitCode := 0

	// Set up emergency cleanup (will be populated in run())
	var emergencyCleanup *shutdown.EmergencyCleanup

	defer func() {
		if r := recover(); r != nil {
			if emergencyCleanup != nil {
				emergencyCleanup.Execute(r)
			} else {
				slog.Error("panic before emergency cleanup was initialized",
					"panic", r,
				)
			}
			exitCode = 1
		}
		os.Exit(exitCode)
	}()

	// Create root context with cancellation for graceful shutdown.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Set up signal handling for graceful shutdown.
	// First SIGTERM/SIGINT triggers graceful shutdown via context cancellation.
	// Second signal forces immediate termination.
	// Note: On Windows, SIGTERM is not natively supported. Only SIGINT (Ctrl+C) will
	// trigger graceful shutdown. On Unix-like systems, both SIGTERM and SIGINT work.
	setupSignalHandler(cancel)

	err := run(ctx, &emergencyCleanup)
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("server error", "error", err)
	}
	exitCode = exitStatus(err)
}

// exitStatus is the status the process exits with after run returns err: 0
// when run ended cleanly or by cancellation, the code an exitStatusError
// carries, and 1 for any other error.
func exitStatus(err error) int {
	if err == nil || errors.Is(err, context.Canceled) {
		return 0
	}
	var exitErr *exitStatusError
	if errors.As(err, &exitErr) {
		return exitErr.code
	}
	return 1
}

func run(parent context.Context, emergencyCleanup **shutdown.EmergencyCleanup) error {
	// The unresponsive-engine watch ends the server through this context's
	// cause; a signal ends it through parent.
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)

	// Load configuration from file and environment
	cfg, err := config.Load("")
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	// Log at the configured level and format through the log redaction rule.
	// This runs before anything that keeps slog.Default, mcp-go's transport
	// among them, so every line passes through the rule.
	slog.SetDefault(slog.New(newLogHandler(os.Stderr, cfg.Logging.Format, cfg.Logging.Level)))

	// Headed browsers on Linux with DISPLAY unset each run on an Xvfb display
	// of their own; without Xvfb every launch would fail.
	if err := cfg.ValidateHeadedDisplay(runtime.GOOS, os.Getenv("DISPLAY"), exec.LookPath); err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	if warning, ok := upstreamProxyWarning(cfg, os.Getenv); ok {
		slog.Warn(warning, "setting", "tools.allowUpstreamProxy")
	}
	addr := cfg.Server.ListenAddr()
	logStartupNotices(slog.Default(), cfg, addr)
	logLaunchNotices(slog.Default(), cfg)
	logProcessNotices(slog.Default(), cfg, runtime.GOOS, os.Getenv("DISPLAY"))

	// While private network addresses are refused, every browser connection
	// goes through the egress proxy: each launch gets its sink listener,
	// which refuses everything, and each session its own listener.
	urlPolicy := cfg.Tools.ToURLPolicy()
	var egressProxy *egress.Proxy
	var egressSink string
	if urlPolicy.RefusesPrivateNetwork() {
		egressProxy = egress.New(urlPolicy)
		defer egressProxy.Close()
		sink, err := egressProxy.ListenSink()
		if err != nil {
			return fmt.Errorf("failed to start the egress proxy: %w", err)
		}
		egressSink = sink.URL()
		slog.Info("egress proxy started: browser sessions connect only where the URL policy allows", "sink", sink.Addr(), "allowUpstreamProxy", cfg.Tools.AllowUpstreamProxy)
	}

	// Create and start browser pool with configured launch options
	pool := browser.NewBrowserPoolWithOptions(newPoolOptions(cfg, egressSink))

	if err := pool.Start(ctx); err != nil {
		return fmt.Errorf("failed to start browser pool: %w", err)
	}

	// Create the session manager with the configured session limit. With auth
	// on, each session belongs to the principal that created it.
	managerOpts := session.ManagerOptions{
		MaxTotal:         cfg.Session.MaxTotal,
		EnforceOwnership: cfg.Auth.Enabled,
		MaxPerPrincipal:  cfg.Session.MaxPerPrincipal,
	}
	if egressProxy != nil {
		managerOpts.Egress = egressProxy
	}
	sessionMgr := session.NewManagerWithOptions(pool, managerOpts)

	// Create request tracker for connection draining
	requestTracker := shutdown.NewRequestTracker()

	handler := newHTTPHandler(ctx, cfg, newMCPServer(cfg, sessionMgr, pool), requestTracker, pool.Engines)

	// Create the HTTP server with its time and size limits
	httpServer := newHTTPServer(addr, handler, defaultHTTPLimits)

	// Create shutdown coordinator
	shutdownCoord := shutdown.NewCoordinator(
		shutdown.DefaultConfig(),
		httpServer,
		sessionMgr,
		pool,
		requestTracker,
	)

	// Close idle sessions in the background. The coordinator stops the sweeper
	// before it closes all sessions on shutdown.
	idleSweeper := shutdown.NewIdleSweeper(sessionMgr, cfg.Session.IdleTimeout)
	shutdownCoord.SetIdleSweeper(idleSweeper)
	idleSweeper.Start()

	// Set up emergency cleanup now that we have the coordinator
	*emergencyCleanup = shutdown.NewEmergencyCleanup(shutdownCoord, pool)

	// With browser.exitWhenUnresponsive, exit once a browser type is reported
	// unresponsive (see BrowserPool.ProbeFailures) with a failed-probe streak
	// of at least unresponsiveStreak probes that began at least
	// unresponsiveLimit ago, so a supervisor restarts the server and with it
	// the engines.
	unresponsive := newUnresponsiveExit(cfg.Browser.ExitWhenUnresponsive, pool.ProbeFailures, func(code int) {
		cancel(&exitStatusError{code: code, reason: "a browser engine stayed unresponsive"})
	})
	go unresponsive.run(ctx, unresponsiveCheckInterval)

	// Listen, holding at most server.maxConnections connections at once
	listener, err := listen(addr, cfg.Server.MaxConnections)
	if err != nil {
		return err
	}

	// Start HTTP server in goroutine
	errChan := make(chan error, 1)
	go func() {
		slog.Info("server starting", "name", serverName, "version", serverVersion, "addr", addr)
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errChan <- err
		}
		close(errChan)
	}()

	// Wait for shutdown signal or error
	select {
	case <-ctx.Done():
		var exitErr *exitStatusError
		if errors.As(context.Cause(ctx), &exitErr) {
			// A hung engine may never answer the pool's close, so bound
			// the wait and exit regardless.
			if err := shutdownWithin(shutdownCoord, shutdown.DefaultConfig().TotalTimeout); err != nil {
				slog.Error("shutdown after an unresponsive engine did not complete cleanly", "error", err)
			}
			return exitErr
		}
		// Note: The actual signal type is logged by setupSignalHandler.
		// Use context.Background() instead of the cancelled ctx to allow the shutdown
		// sequence to complete without immediate cancellation. The coordinator has its
		// own timeouts (TotalTimeout, DrainTimeout, PhaseTimeout) to prevent hanging.
		return shutdownCoord.Shutdown(context.Background())
	case err := <-errChan:
		if err != nil {
			return err
		}
		return nil
	}
}

// newPoolOptions builds the browser pool's options from cfg. sink is the
// egress proxy's sink listener every browser is launched with; "" for none.
// The pool serves only browser.enabledTypes and runs at most
// browser.maxProcesses browser processes. Chromium's options are built
// whenever its sandbox is on, so the launch asks for the sandbox.
func newPoolOptions(cfg *config.Config, sink string) browser.PoolOptions {
	poolOpts := browser.PoolOptions{
		DefaultHeadless: cfg.Browser.Headless,
		Proxy:           sink,
		EnabledTypes:    cfg.Browser.ToBrowserTypes().Enabled,
		MaxProcesses:    cfg.Browser.MaxProcesses,
		Locale:          cfg.Browser.Locale,
		TimezoneID:      cfg.Browser.TimezoneID,
	}

	// Pass browser-specific launch options from config
	sandbox := cfg.Browser.ChromiumSandboxEnabled()
	hideAutomationFlag := cfg.Browser.HideAutomationFlagEnabled()
	if sandbox || hideAutomationFlag || len(cfg.Browser.Chromium.Args) > 0 || cfg.Browser.Chromium.Channel != "" || cfg.Browser.Chromium.UserAgent != "" {
		poolOpts.ChromiumOptions = &browser.BrowserLaunchOptions{
			Args:               cfg.Browser.Chromium.Args,
			Channel:            cfg.Browser.Chromium.Channel,
			UserAgent:          cfg.Browser.Chromium.UserAgent,
			Sandbox:            sandbox,
			HideAutomationFlag: hideAutomationFlag,
		}
	}
	if len(cfg.Browser.Firefox.Args) > 0 || cfg.Browser.Firefox.Channel != "" || cfg.Browser.Firefox.UserAgent != "" {
		poolOpts.FirefoxOptions = &browser.BrowserLaunchOptions{
			Args:      cfg.Browser.Firefox.Args,
			Channel:   cfg.Browser.Firefox.Channel,
			UserAgent: cfg.Browser.Firefox.UserAgent,
		}
	}
	if len(cfg.Browser.WebKit.Args) > 0 || cfg.Browser.WebKit.Channel != "" || cfg.Browser.WebKit.UserAgent != "" {
		poolOpts.WebKitOptions = &browser.BrowserLaunchOptions{
			Args:      cfg.Browser.WebKit.Args,
			Channel:   cfg.Browser.WebKit.Channel,
			UserAgent: cfg.Browser.WebKit.UserAgent,
		}
	}

	// Pass slowMo if configured
	if cfg.Browser.SlowMo > 0 {
		slowMo := float64(cfg.Browser.SlowMo)
		if poolOpts.ChromiumOptions == nil {
			poolOpts.ChromiumOptions = &browser.BrowserLaunchOptions{}
		}
		poolOpts.ChromiumOptions.SlowMo = &slowMo
		if poolOpts.FirefoxOptions == nil {
			poolOpts.FirefoxOptions = &browser.BrowserLaunchOptions{}
		}
		poolOpts.FirefoxOptions.SlowMo = &slowMo
		if poolOpts.WebKitOptions == nil {
			poolOpts.WebKitOptions = &browser.BrowserLaunchOptions{}
		}
		poolOpts.WebKitOptions.SlowMo = &slowMo
	}
	return poolOpts
}

// newFetchOptions configures fetch from cfg: the user agent of session-less
// requests and the fetch slots. pool supplies the user agent Chromium was
// launched with; nil leaves the configured or built-in one.
func newFetchOptions(cfg *config.Config, pool browser.BrowserPool) *tools.FetchOptions {
	opts := &tools.FetchOptions{
		// The user agent a new Chromium session would send, found without
		// launching Chromium.
		UserAgent: browser.UserAgentFunc(pool, browser.BrowserChromium, cfg.Browser.Chromium.UserAgent),
		// Each fetch may hold a body and its text up to the fetch limits, so
		// session.maxTotal bounds how many run at once.
		MaxConcurrent: cfg.Session.MaxTotal,
	}
	// With auth on, a principal's share is session.maxPerPrincipal; with auth
	// off there is no principal to count by.
	if cfg.Auth.Enabled {
		opts.MaxConcurrentPerPrincipal = cfg.Session.MaxPerPrincipal
	}
	return opts
}

// newCallLimits builds the tool call limits from cfg: tools.maxConcurrentCalls
// server-wide and, with auth on, tools.maxConcurrentCallsPerPrincipal per
// principal. With auth off there is no principal to count by, so the share is
// 0 and every caller shares the server-wide limit.
func newCallLimits(cfg *config.Config) *tools.CallLimits {
	limits := &tools.CallLimits{Total: cfg.Tools.MaxConcurrentCalls}
	if cfg.Auth.Enabled {
		limits.PerPrincipal = cfg.Tools.MaxConcurrentCallsPerPrincipal
	}
	return limits
}

// proxyVariables are the environment variables http.ProxyFromEnvironment
// reads a proxy from, one pair per scheme, each tried uppercase first.
var proxyVariables = [][2]string{{"HTTPS_PROXY", "https_proxy"}, {"HTTP_PROXY", "http_proxy"}}

// upstreamProxyWarning returns the startup warning for a server whose browser
// sessions and fetch tool will refuse every connection the environment sends
// through an upstream proxy: the URL policy refuses private network
// addresses, tools.allowUpstreamProxy is off, and a proxy variable is set.
// The warning names the variables set, never their values, which may hold
// credentials. getenv reads the environment.
func upstreamProxyWarning(cfg *config.Config, getenv func(string) string) (string, bool) {
	if cfg.Tools.AllowPrivateNetwork || cfg.Tools.AllowUpstreamProxy {
		return "", false
	}
	var set []string
	for _, pair := range proxyVariables {
		// Name the variable Go reads; on Windows, where names ignore case,
		// both spellings return the same value.
		for _, name := range pair {
			if getenv(name) != "" {
				set = append(set, name)
				break
			}
		}
	}
	if len(set) == 0 {
		return "", false
	}
	return fmt.Sprintf("%s set, but browser sessions and fetch refuse connections sent through a proxy while tools.allowUpstreamProxy is off, since the proxy resolves the host again; "+
		"set tools.allowUpstreamProxy: true or MCP_ALLOW_UPSTREAM_PROXY=true if the proxy denies private destinations", strings.Join(set, ", ")), true
}

// newMCPServer builds the MCP server with the tools the configuration enables.
// pool supplies the user agent of session-less fetches; nil sends the
// built-in one.
func newMCPServer(cfg *config.Config, sessionMgr session.BrowserSessionManager, pool browser.BrowserPool) *server.MCPServer {
	// Create timeout config from loaded configuration
	timeoutConfig := cfg.Session.Timeout.ToTimeoutConfig()

	// Create response budget config for content tools
	responseConfig := cfg.Tools.ToResponseConfig()

	// Create MCP server with tool capabilities
	mcpServer := server.NewMCPServer(
		serverName,
		serverVersion,
		server.WithToolCapabilities(true),
		server.WithInstructions(tools.ServerInstructions),
	)

	// Error hints and tool descriptions name only the tools served, so the
	// enabled set is recorded before Registry builds the descriptions. This
	// runs before the server accepts requests. enabled must stay non-nil:
	// SetEnabledTools(nil) counts every tool as enabled, and the list is empty
	// when the config names only auth-only tools. ToolEnabled also leaves out
	// the auth-only tools, such as session_list, when auth is off.
	enabled := []string{}
	for _, name := range tools.AllToolNames {
		if cfg.ToolEnabled(name) {
			enabled = append(enabled, name)
		} else {
			slog.Debug("tool disabled by configuration", "tool", name)
		}
	}
	mcperrors.SetEnabledTools(enabled)

	for _, st := range tools.Registry(sessionMgr, timeoutConfig, responseConfig, cfg.ToProfileConfig(), cfg.Browser.Headless, cfg.Tools.ToURLPolicy(), newFetchOptions(cfg, pool), newCallLimits(cfg), cfg.Browser.ToBrowserTypes()) {
		if cfg.ToolEnabled(st.Tool.Name) {
			mcpServer.AddTool(st.Tool, st.Handler)
		}
	}
	return mcpServer
}

// newHTTPHandler builds the server's HTTP handler: mcpServer at /mcp and the
// health endpoint at /health, which reports engines, behind CORS, panic
// recovery, and request tracking. With auth enabled, /mcp also requires a
// bearer token and the protected resource metadata is served; the verifier's
// background key refreshes stop when ctx is done.
func newHTTPHandler(ctx context.Context, cfg *config.Config, mcpServer *server.MCPServer, requestTracker *shutdown.RequestTracker, engines enginesFunc) http.Handler {
	// Create the MCP transport. mcp-go decides each request's protocol era:
	// a legacy client initializes and carries Mcp-Session-Id; a 2026-07-28
	// client sends neither, and GET and DELETE answer it with 405. Both eras
	// are served together, since no tool depends on an MCP session: a browser
	// session's ID is its only handle. mcp-go builds each tool handler's
	// context from the request's, so the auth principal reaches the tools.
	// mcp-go refuses a non-loopback Host on loopback connections; with
	// server.allowedHosts set it refuses any Host that is neither a loopback
	// name nor listed, whatever address the request arrived on.
	//
	// A legacy GET, the standalone stream, answers 405. mcp-go hands that
	// stream to anyone who presents its Mcp-Session-Id, which is tied to no
	// principal, and the server sends nothing on it, since it declares only
	// the tools capability. A legacy DELETE still answers 200 for any caller
	// and drops mcp-go's per-MCP-session bookkeeping for the ID, which the
	// server does not use; no browser session or stream is affected.
	// Per-MCP-session state or session hooks would need a session ID manager
	// bound to the principal first.
	var mcpHandler http.Handler = server.NewStreamableHTTPServer(mcpServer,
		server.WithAllowedHosts(cfg.Server.AllowedHosts...),
		server.WithDisableStreaming(true),
	)

	// Create custom HTTP mux with health endpoint and MCP handler
	mux := http.NewServeMux()
	mux.HandleFunc("/health", healthHandler(serverVersion, engines))

	if cfg.Auth.Enabled {
		metadataPath, metadataURL := protectedResourceMetadataLocation(cfg.Auth.Resource)
		issuers := make([]auth.IssuerConfig, 0, len(cfg.Auth.Issuers))
		servers := make([]string, 0, len(cfg.Auth.Issuers))
		for _, iss := range cfg.Auth.Issuers {
			issuers = append(issuers, auth.IssuerConfig{
				Issuer:                 iss.Issuer,
				Audiences:              cfg.Auth.EffectiveAudiences(iss),
				JWKSURI:                iss.JWKSURI,
				AllowedClients:         iss.AllowedClients,
				RequiredScopes:         iss.RequiredScopes,
				RequireAccessTokenType: iss.RequireAccessTokenType,
			})
			servers = append(servers, iss.Issuer)
		}
		verifier := auth.NewVerifier(ctx, issuers, auth.Options{})
		mcpHandler = middleware.Auth(verifier, metadataURL, mcpHandler)

		mux.Handle(metadataPath, server.NewProtectedResourceMetadataHandler(server.ProtectedResourceMetadataConfig{
			Resource:               cfg.Auth.Resource,
			AuthorizationServers:   servers,
			ScopesSupported:        cfg.Auth.ScopesSupported(),
			BearerMethodsSupported: []string{"header"},
		}))
	}
	mux.Handle("/mcp", mcpHandler)

	// Wrap with middleware: CORS -> panic recovery -> request tracking -> mux.
	// CORS refuses browser requests to /mcp from origins outside the allowlist
	// and answers preflight before the mux, so preflight needs no token.
	return middleware.CORS(cfg.Server.AllowedOrigins, middleware.PanicRecovery(requestTracker.Middleware(mux)))
}

// protectedResourceMetadataLocation returns the mux path that serves the
// protected resource metadata for resource (RFC 9728 § 3.1), and its full URL,
// which the auth challenge names. The URL is built from resource's scheme and
// host, never from a request's Host header. Validate has already checked that
// resource is an absolute URL.
func protectedResourceMetadataLocation(resource string) (path, metadataURL string) {
	path = server.ProtectedResourceMetadataPath(resource)
	u, err := url.Parse(resource)
	if err != nil {
		return path, path
	}
	return path, u.Scheme + "://" + u.Host + path
}

// setupSignalHandler configures OS signal handling for graceful shutdown.
// First SIGTERM/SIGINT triggers graceful shutdown via context cancellation.
// Second signal forces immediate termination with exit code 1.
func setupSignalHandler(cancel context.CancelFunc) {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		// Wait for first signal
		sig := <-sigChan
		slog.Info("received shutdown signal, initiating graceful shutdown", "signal", sig)
		cancel()

		// Wait for second signal (force quit)
		sig = <-sigChan
		slog.Warn("received second signal, forcing immediate shutdown", "signal", sig)
		os.Exit(1)
	}()
}
