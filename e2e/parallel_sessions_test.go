//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
)

// allBrowserTypes enables every engine; a server enables only Chromium by
// default.
const allBrowserTypes = "MCP_ENABLED_BROWSER_TYPES=chromium,firefox,webkit"

// TestParallelSessionsWithDifferentBrowsers validates that multiple browser sessions
// can run concurrently across Chromium, Firefox, and WebKit while maintaining isolation.
func TestParallelSessionsWithDifferentBrowsers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Start test server
	server := helpers.NewTestServer(t, helpers.WithEnv(allBrowserTypes))
	require.NoError(t, server.Start(ctx), "failed to start test server")
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Logf("warning: failed to stop test server: %v", err)
		}
	})

	// Start fixture server
	fixtures := helpers.NewFixtureServer(t)
	t.Cleanup(func() { fixtures.Close() })

	// Create and initialize MCP client
	client := helpers.NewMCPClient(server.MCPURL())
	_, err := client.Initialize(ctx)
	require.NoError(t, err, "failed to initialize MCP client")
	t.Cleanup(func() {
		if err := client.Close(ctx); err != nil {
			t.Logf("warning: failed to close MCP client: %v", err)
		}
	})

	// Define browser types to test
	browserTypes := []string{"chromium", "firefox", "webkit"}
	sessions := make(map[string]string) // browserType -> sessionID

	// Step 1: Create sessions for all browser types
	t.Log("Creating browser sessions for all browser types...")
	for _, browserType := range browserTypes {
		sessionID, err := client.CreateSession(ctx, browserType, true)
		require.NoError(t, err, "failed to create %s session", browserType)
		require.NotEmpty(t, sessionID, "%s session ID should not be empty", browserType)
		sessions[browserType] = sessionID
		t.Logf("Created %s session: %s", browserType, sessionID)
	}

	// Register cleanup for all sessions
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		for browserType, sessionID := range sessions {
			if err := client.CloseSession(cleanupCtx, sessionID); err != nil {
				t.Logf("warning: failed to close %s session %s: %v", browserType, sessionID, err)
			}
		}
	})

	// Step 1b: Verify each session reports the correct browser type
	t.Log("Verifying browser types for all sessions...")
	for expectedBrowser, sessionID := range sessions {
		result, err := client.CallTool(ctx, "evaluate", map[string]any{
			"sessionId":  sessionID,
			"expression": "navigator.userAgent",
		})
		require.NoError(t, err, "evaluate failed for %s session", expectedBrowser)
		require.False(t, result.IsError, "evaluate returned error for %s session", expectedBrowser)
		ua := extractTextContent(result)
		switch expectedBrowser {
		case "chromium":
			assert.Contains(t, ua, "Chrome", "chromium session %s user agent", sessionID)
		case "firefox":
			assert.Contains(t, ua, "Firefox", "firefox session %s user agent", sessionID)
		case "webkit":
			assert.Contains(t, ua, "AppleWebKit", "webkit session %s user agent", sessionID)
			assert.NotContains(t, ua, "Chrome", "webkit session %s user agent", sessionID)
		}
		t.Logf("Verified %s session %s reports a matching user agent", expectedBrowser, sessionID)
	}

	// Step 2: Run parallel workflows on all sessions
	t.Log("Running parallel workflows on all browser sessions...")
	var wg sync.WaitGroup
	errCh := make(chan error, len(browserTypes))

	for browserType, sessionID := range sessions {
		wg.Add(1)
		go func(bt, sid string) {
			defer wg.Done()
			if err := runBrowserWorkflow(ctx, client, fixtures, bt, sid); err != nil {
				errCh <- fmt.Errorf("%s session %s: %w", bt, sid, err)
			}
		}(browserType, sessionID)
	}

	// Wait for all workflows to complete
	wg.Wait()
	close(errCh)

	// Collect and report all errors
	var workflowErrors []error
	for err := range errCh {
		workflowErrors = append(workflowErrors, err)
		t.Errorf("parallel workflow failed: %v", err)
	}

	// Step 3: Verify session isolation (only if workflows succeeded)
	// Use evaluate to read input values because extract_text returns DOM text content
	// which does not include form input values.
	if len(workflowErrors) == 0 {
		t.Log("Verifying session isolation...")
		for browserType, sessionID := range sessions {
			result, err := client.CallTool(ctx, "evaluate", map[string]any{
				"sessionId":  sessionID,
				"expression": "document.querySelector('#username').value",
			})
			require.NoError(t, err, "failed to evaluate in %s session", browserType)
			require.False(t, result.IsError, "evaluate returned error for %s session", browserType)

			inputValue := extractTextContent(result)
			expectedText := fmt.Sprintf("parallel_test_%s", browserType)
			assert.Contains(t, inputValue, expectedText,
				"%s session should contain its unique typed text in input value", browserType)
			t.Logf("%s session contains expected text", browserType)
		}
	}

	// Step 4: Close all sessions explicitly
	t.Log("Closing all browser sessions...")
	closedIDs := make([]string, 0, len(sessions))
	for browserType, sessionID := range sessions {
		err := client.CloseSession(ctx, sessionID)
		require.NoError(t, err, "failed to close %s session", browserType)
		closedIDs = append(closedIDs, sessionID)
		t.Logf("Closed %s session: %s", browserType, sessionID)
	}

	// Clear sessions map to prevent double-close in cleanup
	for k := range sessions {
		delete(sessions, k)
	}

	// Step 5: Verify all sessions are cleaned up
	t.Log("Verifying session cleanup...")
	for _, sid := range closedIDs {
		alive, err := client.SessionAlive(ctx, sid)
		require.NoError(t, err)
		assert.False(t, alive, "closed session %s should not be found", sid)
	}

	if len(workflowErrors) == 0 {
		t.Log("Parallel sessions with different browsers test completed successfully!")
	}
}

// runBrowserWorkflow executes a standard automation workflow on a single browser session.
// It navigates to a page, interacts with form elements, and types browser-specific text.
func runBrowserWorkflow(ctx context.Context, client *helpers.MCPClient, fixtures *helpers.FixtureServer, browserType, sessionID string) error {
	// Navigate to test fixture
	formURL := fixtures.URL("form.html")
	result, err := client.CallTool(ctx, "navigate", map[string]any{
		"sessionId": sessionID,
		"url":       formURL,
		"waitUntil": "load",
	})
	if err != nil {
		return fmt.Errorf("navigate failed: %w", err)
	}
	if result.IsError {
		return fmt.Errorf("navigate returned error: %s", extractTextContent(result))
	}

	// Click on username input field
	result, err = client.CallTool(ctx, "click", map[string]any{
		"sessionId": sessionID,
		"selector":  "#username",
	})
	if err != nil {
		return fmt.Errorf("click failed: %w", err)
	}
	if result.IsError {
		return fmt.Errorf("click returned error: %s", extractTextContent(result))
	}

	// Type browser-specific text to verify isolation
	uniqueText := fmt.Sprintf("parallel_test_%s", browserType)
	result, err = client.CallTool(ctx, "type", map[string]any{
		"sessionId": sessionID,
		"selector":  "#username",
		"text":      uniqueText,
	})
	if err != nil {
		return fmt.Errorf("type failed: %w", err)
	}
	if result.IsError {
		return fmt.Errorf("type returned error: %s", extractTextContent(result))
	}

	// Extract text to verify the operation succeeded
	result, err = client.CallTool(ctx, "extract_text", map[string]any{
		"sessionId": sessionID,
	})
	if err != nil {
		return fmt.Errorf("extract_text failed: %w", err)
	}
	if result.IsError {
		return fmt.Errorf("extract_text returned error: %s", extractTextContent(result))
	}

	return nil
}

// TestParallelSessionsIsolation verifies that ten concurrent modern (2026-07-28)
// clients, with no MCP session between them, each create, use, and close their
// own browser session: every result names the client's own session, each
// session keeps its own form state, and no client's close reaches another's
// session.
func TestParallelSessionsIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	server := helpers.NewTestServer(t)
	require.NoError(t, server.Start(ctx))
	t.Cleanup(func() { server.Stop() })

	fixtures := helpers.NewFixtureServer(t)
	t.Cleanup(func() { fixtures.Close() })
	formURL := fixtures.URL("form.html")

	const clients = 10
	sessionIDs := make([]string, clients)
	modern := make([]*helpers.MCPClient, clients)
	for i := range modern {
		modern[i] = helpers.NewMCPClient(server.MCPURL(), helpers.WithModernProtocol())
	}

	// run runs step for every client at once and fails the test on any error.
	run := func(step string, fn func(i int, client *helpers.MCPClient) error) {
		t.Helper()
		var wg sync.WaitGroup
		errs := make(chan error, clients)
		for i, client := range modern {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := fn(i, client); err != nil {
					errs <- fmt.Errorf("client %d: %s: %w", i, step, err)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		if t.Failed() {
			t.FailNow()
		}
	}

	// Each client creates its own session and fills in its own value.
	run("create and fill", func(i int, client *helpers.MCPClient) error {
		sessionID, err := client.CreateSession(ctx, "chromium", true)
		if err != nil {
			return err
		}
		sessionIDs[i] = sessionID
		if err := client.Navigate(ctx, sessionID, formURL); err != nil {
			return err
		}
		result, err := client.CallTool(ctx, "fill", map[string]any{
			"sessionId": sessionID,
			"selector":  "#username",
			"value":     fmt.Sprintf("user_client_%d", i),
		})
		if err != nil {
			return err
		}
		if result.IsError {
			return fmt.Errorf("fill failed: %s", extractTextContent(result))
		}
		return nil
	})
	require.Len(t, slices.Compact(slices.Sorted(slices.Values(sessionIDs))), clients, "every client should get its own session ID")

	// Each session still holds its own client's value.
	run("read back", func(i int, client *helpers.MCPClient) error {
		result, err := client.CallTool(ctx, "evaluate", map[string]any{
			"sessionId":  sessionIDs[i],
			"expression": "document.getElementById('username').value",
		})
		if err != nil {
			return err
		}
		if want := fmt.Sprintf("\"user_client_%d\"", i); result.IsError || extractTextContent(result) != want {
			return fmt.Errorf("value = %s, want %s", extractTextContent(result), want)
		}
		return nil
	})

	// Half the clients close their sessions; the other half's stay open.
	run("close even", func(i int, client *helpers.MCPClient) error {
		if i%2 != 0 {
			return nil
		}
		result, err := client.CallTool(ctx, "session_close", map[string]any{"sessionId": sessionIDs[i]})
		if err != nil {
			return err
		}
		if want := "Closed session: " + sessionIDs[i]; result.IsError || extractTextContent(result) != want {
			return fmt.Errorf("session_close = %q, want %q", extractTextContent(result), want)
		}
		return nil
	})
	run("odd sessions survive", func(i int, client *helpers.MCPClient) error {
		alive, err := client.SessionAlive(ctx, sessionIDs[i])
		if err != nil {
			return err
		}
		if alive != (i%2 != 0) {
			return fmt.Errorf("session %s alive = %v, want %v", sessionIDs[i], alive, i%2 != 0)
		}
		return nil
	})
	run("close odd", func(i int, client *helpers.MCPClient) error {
		if i%2 == 0 {
			return nil
		}
		return client.CloseSession(ctx, sessionIDs[i])
	})

	for i, client := range modern {
		if client.SawSessionHeader() {
			t.Errorf("client %d: a response carried Mcp-Session-Id", i)
		}
	}
}

// TestParallelSessionsConcurrentCreation tests creating multiple sessions concurrently.
func TestParallelSessionsConcurrentCreation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	server := helpers.NewTestServer(t, helpers.WithEnv(allBrowserTypes))
	require.NoError(t, server.Start(ctx))
	t.Cleanup(func() { server.Stop() })

	client := helpers.NewMCPClient(server.MCPURL())
	_, err := client.Initialize(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { client.Close(ctx) })

	// Create 5 sessions concurrently (mix of browser types)
	browserTypes := []string{"chromium", "firefox", "webkit", "chromium", "firefox"}

	type sessionResult struct {
		browserType string
		sessionID   string
		err         error
	}

	var wg sync.WaitGroup
	resultCh := make(chan sessionResult, len(browserTypes))

	for _, bt := range browserTypes {
		wg.Add(1)
		go func(browserType string) {
			defer wg.Done()
			sessionID, err := client.CreateSession(ctx, browserType, true)
			resultCh <- sessionResult{browserType, sessionID, err}
		}(bt)
	}

	wg.Wait()
	close(resultCh)

	// Collect results
	var createdSessions []string
	for res := range resultCh {
		if res.err != nil {
			t.Errorf("failed to create %s session: %v", res.browserType, res.err)
			continue
		}
		require.NotEmpty(t, res.sessionID, "%s session ID should not be empty", res.browserType)
		createdSessions = append(createdSessions, res.sessionID)
		t.Logf("Concurrently created %s session: %s", res.browserType, res.sessionID)
	}

	// Cleanup all created sessions
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		for _, sessionID := range createdSessions {
			client.CloseSession(cleanupCtx, sessionID)
		}
	})

	// Verify every created session answers by its handle
	assert.Len(t, slices.Compact(slices.Sorted(slices.Values(createdSessions))), len(createdSessions), "session IDs should be unique")
	for _, sessionID := range createdSessions {
		alive, err := client.SessionAlive(ctx, sessionID)
		require.NoError(t, err)
		assert.True(t, alive, "created session %s should answer", sessionID)
	}

	t.Logf("Successfully created %d sessions concurrently", len(createdSessions))
}

// TestParallelSessionsResourceCleanup verifies that closing sessions releases resources properly.
func TestParallelSessionsResourceCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	server := helpers.NewTestServer(t, helpers.WithEnv(allBrowserTypes))
	require.NoError(t, server.Start(ctx))
	t.Cleanup(func() { server.Stop() })

	client := helpers.NewMCPClient(server.MCPURL())
	_, err := client.Initialize(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { client.Close(ctx) })

	// Create sessions
	browserTypes := []string{"chromium", "firefox", "webkit"}
	sessions := make([]string, 0, len(browserTypes))

	for _, bt := range browserTypes {
		sessionID, err := client.CreateSession(ctx, bt, true)
		require.NoError(t, err)
		sessions = append(sessions, sessionID)
	}

	// Verify all sessions answer before close
	for _, sessionID := range sessions {
		alive, err := client.SessionAlive(ctx, sessionID)
		require.NoError(t, err)
		require.True(t, alive, "session %s should answer before close", sessionID)
	}

	// Close all sessions in parallel
	var wg sync.WaitGroup
	closeErrors := make(chan error, len(sessions))

	for _, sessionID := range sessions {
		wg.Add(1)
		go func(sid string) {
			defer wg.Done()
			if err := client.CloseSession(ctx, sid); err != nil {
				closeErrors <- fmt.Errorf("failed to close session %s: %w", sid, err)
			}
		}(sessionID)
	}

	wg.Wait()
	close(closeErrors)

	// Check for close errors
	for err := range closeErrors {
		t.Errorf("session close error: %v", err)
	}

	// Verify all closed handles are not found
	for _, sessionID := range sessions {
		alive, err := client.SessionAlive(ctx, sessionID)
		require.NoError(t, err)
		assert.False(t, alive, "closed session %s should not be found", sessionID)
	}

	t.Log("Resource cleanup verified: all sessions removed after parallel close")
}

// TestParallelWorkflowsPartialFailure verifies that if one session's workflow fails,
// other sessions continue unaffected.
func TestParallelWorkflowsPartialFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	server := helpers.NewTestServer(t)
	require.NoError(t, server.Start(ctx))
	t.Cleanup(func() { server.Stop() })

	fixtures := helpers.NewFixtureServer(t)
	t.Cleanup(func() { fixtures.Close() })

	client := helpers.NewMCPClient(server.MCPURL())
	_, err := client.Initialize(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { client.Close(ctx) })

	// Create two sessions
	goodSession, err := client.CreateSession(ctx, "chromium", true)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		client.CloseSession(cleanupCtx, goodSession)
	})

	otherSession, err := client.CreateSession(ctx, "chromium", true)
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		client.CloseSession(cleanupCtx, otherSession)
	})

	// Navigate good session to fixture
	require.NoError(t, client.Navigate(ctx, goodSession, fixtures.URL("form.html")))

	// Navigate other session to fixture too
	require.NoError(t, client.Navigate(ctx, otherSession, fixtures.URL("form.html")))

	// Run parallel operations: good session fills form, other session clicks nonexistent element
	var wg sync.WaitGroup
	goodErrCh := make(chan error, 1)
	badFailed := make(chan bool, 1)

	wg.Add(2)
	go func() {
		defer wg.Done()
		// This should succeed
		result, err := client.CallTool(ctx, "fill", map[string]any{
			"sessionId": goodSession,
			"selector":  "#username",
			"value":     "success_test",
		})
		if err != nil {
			goodErrCh <- fmt.Errorf("good session fill error: %w", err)
			return
		}
		if result.IsError {
			goodErrCh <- fmt.Errorf("good session fill returned error: %s", extractTextContent(result))
		}
	}()

	go func() {
		defer wg.Done()
		// This should fail - clicking a nonexistent element
		result, err := client.CallTool(ctx, "click", map[string]any{
			"sessionId": otherSession,
			"selector":  "#nonexistent-element-that-does-not-exist",
		})
		if err != nil {
			t.Logf("Expected failure on other session (transport error): %v", err)
			badFailed <- true
		} else if result.IsError {
			t.Logf("Expected failure on other session (tool error): %s", extractTextContent(result))
			badFailed <- true
		} else {
			badFailed <- false
		}
	}()

	wg.Wait()
	close(goodErrCh)
	close(badFailed)

	// Verify good session was unaffected by the failure
	for err := range goodErrCh {
		t.Fatalf("good session should have succeeded: %v", err)
	}

	// Verify the bad session actually failed
	if failed := <-badFailed; !failed {
		t.Error("expected click on nonexistent element to fail, but it succeeded")
	}

	// Verify good session still works and has correct value
	result, err := client.CallTool(ctx, "evaluate", map[string]any{
		"sessionId":  goodSession,
		"expression": "document.getElementById('username').value",
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	value := extractTextContent(result)
	assert.Contains(t, value, "success_test",
		"good session should retain its value despite other session's failure")

	t.Log("Partial failure test passed: good session unaffected by other session's error")
}
