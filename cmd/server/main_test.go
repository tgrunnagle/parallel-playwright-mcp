package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/shutdown"
)

func TestHealthHandler_ReturnsOKStatus(t *testing.T) {
	handler := healthHandler("0.1.0", nil)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, rec.Code)
	}
}

func TestHealthHandler_ReturnsJSONContentType(t *testing.T) {
	handler := healthHandler("0.1.0", nil)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	contentType := rec.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("expected Content-Type 'application/json', got '%s'", contentType)
	}
}

func TestHealthHandler_ReturnsCorrectStatusField(t *testing.T) {
	handler := healthHandler("0.1.0", nil)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	var response HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}

	if response.Status != "ok" {
		t.Errorf("expected status 'ok', got '%s'", response.Status)
	}
}

func TestHealthHandler_ReturnsCorrectVersion(t *testing.T) {
	testVersion := "1.2.3"
	handler := healthHandler(testVersion, nil)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	handler(rec, req)

	var response HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("failed to parse response: %v", err)
	}

	if response.Version != testVersion {
		t.Errorf("expected version '%s', got '%s'", testVersion, response.Version)
	}
}

func TestHealthHandler_RejectsNonGetMethods(t *testing.T) {
	handler := healthHandler("0.1.0", nil)

	methods := []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch}
	for _, method := range methods {
		t.Run(method, func(t *testing.T) {
			req := httptest.NewRequest(method, "/health", nil)
			rec := httptest.NewRecorder()

			handler(rec, req)

			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("expected status %d for %s, got %d", http.StatusMethodNotAllowed, method, rec.Code)
			}
		})
	}
}

// TestSignalNotifyContext_CancelledOnSIGINT verifies that signal.NotifyContext
// cancels the context when SIGINT is received.
// This test is skipped on Windows because SIGINT cannot be sent programmatically.
func TestSignalNotifyContext_CancelledOnSIGINT(t *testing.T) {
	// Skip on Windows - SIGINT cannot be sent programmatically
	if runtime.GOOS == "windows" {
		t.Skip("Skipping signal test on Windows - SIGINT not supported")
	}

	// Create a context with signal handling for SIGINT
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT)
	defer stop()

	// Send SIGINT to the current process
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("Failed to find current process: %v", err)
	}

	// Use a channel to verify context cancellation
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()

	// Send the signal
	if err := p.Signal(syscall.SIGINT); err != nil {
		t.Skipf("Signal not supported on this platform: %v", err)
	}

	// Wait for context cancellation with timeout
	select {
	case <-done:
		// Success - context was cancelled
	case <-time.After(2 * time.Second):
		t.Error("Context was not cancelled after SIGINT")
	}
}

// TestShutdownCoordinator_TriggeredByContextCancellation verifies that
// the shutdown coordinator can be triggered by context cancellation,
// which is how signal handling works in the main function.
func TestShutdownCoordinator_TriggeredByContextCancellation(t *testing.T) {
	// Create a cancellable context (simulates signal handling)
	ctx, cancel := context.WithCancel(context.Background())

	// Create a test HTTP server
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	httpServer := &http.Server{
		Addr:    "127.0.0.1:0",
		Handler: mux,
	}

	// Create shutdown coordinator
	config := shutdown.DefaultConfig().
		WithDrainTimeout(100 * time.Millisecond).
		WithPhaseTimeout(100 * time.Millisecond).
		WithTotalTimeout(500 * time.Millisecond)

	coordinator := shutdown.NewCoordinator(
		config,
		httpServer,
		nil, // No session manager
		nil, // No browser pool
		nil, // Will create its own request tracker
	)

	shutdownComplete := make(chan error, 1)

	// Simulate the main loop pattern
	go func() {
		select {
		case <-ctx.Done():
			shutdownComplete <- coordinator.Shutdown(context.Background())
		case <-time.After(5 * time.Second):
			shutdownComplete <- context.DeadlineExceeded
		}
	}()

	// Cancel the context (simulates receiving a signal)
	cancel()

	// Verify shutdown was triggered
	select {
	case err := <-shutdownComplete:
		if err != nil {
			t.Errorf("Shutdown returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("Shutdown was not triggered after context cancellation")
	}
}

// TestSignalHandling_ShutdownSequenceOrder verifies that when shutdown is
// triggered (via context cancellation), the shutdown phases execute in order.
func TestSignalHandling_ShutdownSequenceOrder(t *testing.T) {
	// This test verifies the integration between signal handling and shutdown sequencing
	// The actual phase ordering is tested in pkg/shutdown/shutdown_test.go
	// Here we just verify that context cancellation triggers the shutdown

	httpServer := &http.Server{
		Addr:    "127.0.0.1:0",
		Handler: http.NewServeMux(),
	}

	config := shutdown.DefaultConfig().
		WithDrainTimeout(50 * time.Millisecond).
		WithPhaseTimeout(50 * time.Millisecond).
		WithTotalTimeout(200 * time.Millisecond)

	coordinator := shutdown.NewCoordinator(
		config,
		httpServer,
		nil,
		nil,
		nil,
	)

	// Trigger shutdown
	err := coordinator.Shutdown(context.Background())

	// Shutdown should complete without error when there are no active resources
	if err != nil {
		t.Errorf("Shutdown returned error: %v", err)
	}
}

// TestSetupSignalHandler_CancelsContextOnFirstSignal verifies that
// setupSignalHandler cancels the context when the first signal is received.
// This test is skipped on Windows because SIGINT cannot be sent programmatically.
func TestSetupSignalHandler_CancelsContextOnFirstSignal(t *testing.T) {
	// Skip on Windows - signals cannot be sent programmatically in the same way
	if runtime.GOOS == "windows" {
		t.Skip("Skipping signal test on Windows - SIGINT not supported programmatically")
	}

	// Reset signal handlers to avoid interference from previous tests
	signal.Reset(syscall.SIGINT, syscall.SIGTERM)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Set up signal handler
	setupSignalHandler(cancel)

	// Give the goroutine time to set up the signal listener
	time.Sleep(10 * time.Millisecond)

	// Send SIGINT to the current process
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("Failed to find current process: %v", err)
	}

	// Use a channel to verify context cancellation
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()

	// Send the signal
	if err := p.Signal(syscall.SIGINT); err != nil {
		t.Skipf("Signal not supported on this platform: %v", err)
	}

	// Wait for context cancellation with timeout
	select {
	case <-done:
		// Success - context was cancelled
	case <-time.After(2 * time.Second):
		t.Error("Context was not cancelled after SIGINT")
	}
}

// TestSetupSignalHandler_RegistersForSIGTERMAndSIGINT verifies that
// the signal handler sets up notification for both SIGTERM and SIGINT.
// This is a structural test that verifies the handler uses both signals.
func TestSetupSignalHandler_RegistersForSIGTERMAndSIGINT(t *testing.T) {
	// Skip on Windows - SIGTERM is not natively supported
	if runtime.GOOS == "windows" {
		t.Skip("Skipping signal test on Windows - SIGTERM not supported")
	}

	// Reset signal handlers to avoid interference
	signal.Reset(syscall.SIGINT, syscall.SIGTERM)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Set up signal handler
	setupSignalHandler(cancel)

	// Give the goroutine time to set up
	time.Sleep(10 * time.Millisecond)

	// Test with SIGTERM
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("Failed to find current process: %v", err)
	}

	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()

	if err := p.Signal(syscall.SIGTERM); err != nil {
		t.Skipf("SIGTERM not supported on this platform: %v", err)
	}

	select {
	case <-done:
		// Success - context was cancelled by SIGTERM
	case <-time.After(2 * time.Second):
		t.Error("Context was not cancelled after SIGTERM")
	}
}

// TestSetupSignalHandler_ForcesExitOnSecondSignal verifies that a second signal
// causes immediate termination with exit code 1.
// This test uses subprocess execution to verify exit behavior.
// This test is skipped on Windows because signals cannot be sent programmatically.
func TestSetupSignalHandler_ForcesExitOnSecondSignal(t *testing.T) {
	// Skip on Windows - signals cannot be sent programmatically
	if runtime.GOOS == "windows" {
		t.Skip("Skipping signal test on Windows - signals not supported programmatically")
	}

	// When running as the subprocess, set up signal handler and wait for signals
	if os.Getenv("TEST_FORCE_QUIT_SUBPROCESS") == "1" {
		// Reset signal handlers to ensure clean state
		signal.Reset(syscall.SIGINT, syscall.SIGTERM)

		ctx, cancel := context.WithCancel(context.Background())
		setupSignalHandler(cancel)

		// Wait for context cancellation from first signal
		<-ctx.Done()

		// Block forever waiting for second signal to force exit
		// The second signal should call os.Exit(1)
		select {}
	}

	// Main test: run this test function as a subprocess
	cmd := exec.Command(os.Args[0], "-test.run=TestSetupSignalHandler_ForcesExitOnSecondSignal", "-test.v")
	cmd.Env = append(os.Environ(), "TEST_FORCE_QUIT_SUBPROCESS=1")

	// Start the subprocess
	if err := cmd.Start(); err != nil {
		t.Fatalf("Failed to start subprocess: %v", err)
	}

	// Give the subprocess time to set up signal handlers
	time.Sleep(100 * time.Millisecond)

	// Send first SIGINT - should trigger graceful shutdown
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("Failed to send first SIGINT: %v", err)
	}

	// Small delay to ensure first signal is processed
	time.Sleep(50 * time.Millisecond)

	// Send second SIGINT - should force immediate exit
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("Failed to send second SIGINT: %v", err)
	}

	// Wait for process to exit with timeout
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err := <-done:
		// Process exited - check exit code
		if exitErr, ok := err.(*exec.ExitError); ok {
			if exitErr.ExitCode() != 1 {
				t.Errorf("Expected exit code 1 on forced shutdown, got %d", exitErr.ExitCode())
			}
			// Success - process exited with code 1 as expected
		} else if err != nil {
			t.Errorf("Unexpected error type: %v", err)
		} else {
			t.Error("Expected non-zero exit code on forced shutdown")
		}
	case <-time.After(5 * time.Second):
		cmd.Process.Kill()
		t.Error("Subprocess did not exit within timeout after second signal")
	}
}

// TestHealthHandler_ReportsEngines checks the engines object and the status
// code: engines are named only to a loopback caller, judged by the
// connection's address and never by a header, while the status code and
// status follow the engines for every caller.
func TestHealthHandler_ReportsEngines(t *testing.T) {
	ok := map[browser.BrowserType]browser.EngineStatus{browser.BrowserChromium: browser.EngineOK}
	unresponsive := map[browser.BrowserType]browser.EngineStatus{browser.BrowserChromium: browser.EngineUnresponsive}
	tests := []struct {
		name       string
		remoteAddr string
		header     map[string]string
		engines    map[browser.BrowserType]browser.EngineStatus
		wantCode   int
		wantStatus string
		// wantBody is a fragment the body must contain; "" requires no
		// engines key at all.
		wantBody string
	}{
		{
			name:       "no engine launched",
			remoteAddr: "127.0.0.1:50000",
			engines:    map[browser.BrowserType]browser.EngineStatus{},
			wantCode:   http.StatusOK,
			wantStatus: "ok",
			wantBody:   `"engines":{}`,
		},
		{
			name:       "engine ok",
			remoteAddr: "127.0.0.1:50000",
			engines:    ok,
			wantCode:   http.StatusOK,
			wantStatus: "ok",
			wantBody:   `"engines":{"chromium":"ok"}`,
		},
		{
			name:       "engine unresponsive from 127.0.0.1",
			remoteAddr: "127.0.0.1:50000",
			engines:    unresponsive,
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "unhealthy",
			wantBody:   `"engines":{"chromium":"unresponsive"}`,
		},
		{
			name:       "engine unresponsive from [::1]",
			remoteAddr: "[::1]:50000",
			engines:    unresponsive,
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "unhealthy",
			wantBody:   `"engines":{"chromium":"unresponsive"}`,
		},
		{
			name:       "engine unresponsive from IPv4-mapped loopback",
			remoteAddr: "[::ffff:127.0.0.1]:50000",
			engines:    unresponsive,
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "unhealthy",
			wantBody:   `"engines":{"chromium":"unresponsive"}`,
		},
		{
			name:       "engine unresponsive from 192.0.2.1",
			remoteAddr: "192.0.2.1:50000",
			engines:    unresponsive,
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "unhealthy",
		},
		{
			name:       "engine unresponsive from 192.0.2.1 claiming loopback",
			remoteAddr: "192.0.2.1:50000",
			header:     map[string]string{"X-Forwarded-For": "127.0.0.1", "X-Real-IP": "127.0.0.1", "Forwarded": "for=127.0.0.1"},
			engines:    unresponsive,
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "unhealthy",
		},
		{
			name:       "engine ok from 192.0.2.1",
			remoteAddr: "192.0.2.1:50000",
			engines:    ok,
			wantCode:   http.StatusOK,
			wantStatus: "ok",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := healthHandler("0.1.0", func() map[browser.BrowserType]browser.EngineStatus { return tt.engines })
			req := httptest.NewRequest(http.MethodGet, "/health", nil)
			req.RemoteAddr = tt.remoteAddr
			for k, v := range tt.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler(rec, req)

			if rec.Code != tt.wantCode {
				t.Errorf("code = %d, want %d", rec.Code, tt.wantCode)
			}
			body := rec.Body.String()
			if !strings.Contains(body, `"status":"`+tt.wantStatus+`"`) || !strings.Contains(body, `"version":"0.1.0"`) {
				t.Errorf("body = %s, want status %q and the version", body, tt.wantStatus)
			}
			if tt.wantBody == "" {
				if strings.Contains(body, `"engines"`) {
					t.Errorf("body = %s, want no engines key for a remote caller", body)
				}
			} else if !strings.Contains(body, tt.wantBody) {
				t.Errorf("body = %s, want %s", body, tt.wantBody)
			}
		})
	}
}

// TestExitWhenUnresponsive checks that, with exitWhenUnresponsive on, an
// engine whose failed-probe streak is at least unresponsiveStreak probes long
// and began at least unresponsiveLimit ago calls the exit function once with
// status 1, that a shorter or younger streak does not, that a probe that
// answers starts over, and that with it off the exit function is never
// called.
func TestExitWhenUnresponsive(t *testing.T) {
	type watch struct {
		w        *unresponsiveExit
		now      time.Time
		failures map[browser.BrowserType]browser.ProbeFailure
		exits    []int
	}
	newWatch := func(enabled bool) *watch {
		wt := &watch{now: time.Unix(1_000_000, 0)}
		wt.w = newUnresponsiveExit(enabled,
			func() map[browser.BrowserType]browser.ProbeFailure { return wt.failures },
			func(code int) { wt.exits = append(wt.exits, code) })
		wt.w.now = func() time.Time { return wt.now }
		return wt
	}
	// fail sets Chromium's streak to streak probes, the first failed age ago.
	fail := func(wt *watch, streak int, age time.Duration) {
		wt.failures = map[browser.BrowserType]browser.ProbeFailure{
			browser.BrowserChromium: {Streak: streak, Since: wt.now.Add(-age)},
		}
	}
	// step advances the clock by d and checks.
	step := func(wt *watch, d time.Duration) {
		wt.now = wt.now.Add(d)
		wt.w.check()
	}

	t.Run("on", func(t *testing.T) {
		wt := newWatch(true)
		fail(wt, unresponsiveStreak, unresponsiveLimit)
		step(wt, 0)
		step(wt, 5*time.Second)
		if len(wt.exits) != 1 || wt.exits[0] != 1 {
			t.Errorf("exit calls = %v, want one with status 1", wt.exits)
		}
	})

	t.Run("one failed probe is not enough", func(t *testing.T) {
		tests := []struct {
			name   string
			streak int
			age    time.Duration
		}{
			{"streak of 1, 10 minutes old", 1, 10 * time.Minute},
			{"streak of 4, 10 minutes old", unresponsiveStreak - 1, 10 * time.Minute},
			{"streak of 5, 59 s old", unresponsiveStreak, unresponsiveLimit - time.Second},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				wt := newWatch(true)
				fail(wt, tt.streak, tt.age)
				step(wt, 0)
				if len(wt.exits) != 0 {
					t.Errorf("exit called %v for a streak of %d begun %v ago", wt.exits, tt.streak, tt.age)
				}
			})
		}
	})

	t.Run("recovery starts over", func(t *testing.T) {
		wt := newWatch(true)
		fail(wt, unresponsiveStreak, unresponsiveLimit-time.Second)
		step(wt, 0)
		// A probe answers: the pool reports no streak.
		wt.failures = nil
		step(wt, time.Second)
		if len(wt.exits) != 0 {
			t.Fatalf("exit called %v with no failed probes", wt.exits)
		}
		// A new streak counts from its own first failure.
		fail(wt, 1, 0)
		step(wt, unresponsiveLimit)
		if len(wt.exits) != 0 {
			t.Errorf("exit called %v for a new streak of 1", wt.exits)
		}
	})

	t.Run("off", func(t *testing.T) {
		wt := newWatch(false)
		fail(wt, 100, time.Hour)
		for range 5 {
			step(wt, unresponsiveLimit)
		}
		if len(wt.exits) != 0 {
			t.Errorf("exit called %v with exitWhenUnresponsive off", wt.exits)
		}
	})
}
