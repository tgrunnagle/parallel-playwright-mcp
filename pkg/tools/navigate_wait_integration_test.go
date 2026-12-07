//go:build integration

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
)

// startNotReadyServer serves pages that are not ready when their load event
// fires:
//   - /late inserts <div id="late">Row 60</div> one second after load.
//   - /challenge-clears answers 403 with a "Just a moment..." challenge until
//     its cookie is set; the challenge sets it and reloads itself after one
//     second, and the page then answers 200 with "Real content".
//   - /challenge-stuck answers the same challenge and never clears.
//   - /never-loads answers at once with a page whose image never finishes, so
//     its load event never fires; /never-loads-403 does the same with 403.
//   - /no-headers never sends its response headers.
//   - /answers-once answers its first request with a page and never sends
//     response headers for any later one.
//   - /second is an ordinary page that loads at once.
//
// The requests that never finish end when the browser drops them or the
// test ends.
func startNotReadyServer(t *testing.T) *httptest.Server {
	t.Helper()
	const challenge = `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><p>Checking your browser</p>%s</body></html>`
	const neverLoads = `<!DOCTYPE html><html><head><title>Slow images</title></head><body><p>Article text</p><img src="/hang"></body></html>`
	hang := make(chan struct{})
	block := func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/hang", block)
	mux.HandleFunc("/no-headers", block)
	var answered atomic.Bool
	mux.HandleFunc("/answers-once", func(w http.ResponseWriter, r *http.Request) {
		if answered.Swap(true) {
			block(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Once</title></head><body><p>First answer</p></body></html>`)
	})
	mux.HandleFunc("/second", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Second</title></head><body><p>Second page</p></body></html>`)
	})
	mux.HandleFunc("/never-loads", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, neverLoads)
	})
	mux.HandleFunc("/never-loads-403", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, neverLoads)
	})
	mux.HandleFunc("/late", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Late</title></head><body><h1>Results</h1>
<script>addEventListener('load', () => setTimeout(() => {
	const d = document.createElement('div'); d.id = 'late'; d.textContent = 'Row 60'; document.body.appendChild(d);
}, 1000));</script></body></html>`)
	})
	mux.HandleFunc("/challenge-clears", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if c, err := r.Cookie("cleared"); err == nil && c.Value == "1" {
			fmt.Fprint(w, `<!DOCTYPE html><html><head><title>Article</title></head><body><p>Real content</p></body></html>`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, challenge, `<script>setTimeout(() => { document.cookie = 'cleared=1; path=/'; location.reload(); }, 1000);</script>`)
	})
	mux.HandleFunc("/challenge-stuck", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, challenge, "")
	})
	ts := httptest.NewServer(mux)
	// Cleanups run last first: the blocked handlers return before Close
	// waits for them.
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(hang) })
	return ts
}

// TestNavigateAndExtractTextWaitIntegration checks that navigate_and_extract_text
// waits for content named by waitForSelector before it checks the status and
// reads the page.
func TestNavigateAndExtractTextWaitIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startNotReadyServer(t)
	handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)

	call := func(t *testing.T, args map[string]any) (*mcp.CallToolResult, string) {
		t.Helper()
		result := callIntegrationTool(t, handler, "navigate_and_extract_text", args)
		return result, extractTextContent(result.Content)
	}

	// Launch the browser first, so the timed calls spend their budget on the page.
	if warm, text := call(t, map[string]any{"url": "data:text/html,<p>warm</p>"}); warm.IsError {
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(warm))
		t.Fatalf("warm-up call failed: %s", text)
	}

	t.Run("waits for text", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/late", "waitForSelector": "text=Row 60"})
		if result.IsError || !strings.Contains(text, "Row 60") {
			t.Errorf("result = %q (error %v), want the text inserted after load", text, result.IsError)
		}
	})

	t.Run("waits for selector", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/late", "waitForSelector": "#late"})
		if result.IsError || !strings.Contains(text, "Row 60") {
			t.Errorf("result = %q (error %v), want the late element's text", text, result.IsError)
		}
	})

	t.Run("wait times out", func(t *testing.T) {
		before := openContexts(pool)
		result, text := call(t, map[string]any{"url": ts.URL + "/late", "waitForSelector": "text=Never appears", "timeout": float64(1500)})
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "text=Never appears") {
			t.Errorf("result = %q (error %v), want [-32003] naming the selector", text, result.IsError)
		}
		waitForOpenContexts(t, pool, before)
	})

	t.Run("self-clearing challenge", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/challenge-clears", "waitForSelector": "text=Real content"})
		if result.IsError || !strings.Contains(text, "Real content") {
			t.Fatalf("result = %q (error %v), want the cleared page's text", text, result.IsError)
		}
		blocks := integrationTextBlocks(t, result)
		if src := blocks[len(blocks)-1]; !strings.Contains(src, `"httpStatus":200`) || strings.Contains(src, "suspectedBlock") {
			t.Errorf("source block = %s, want httpStatus 200 and no suspectedBlock", src)
		}
	})

	t.Run("wait times out on a challenge", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/challenge-stuck", "waitForSelector": "text=Real content", "timeout": float64(3000)})
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "bot challenge") {
			t.Errorf("result = %q (error %v), want [-32003] saying the page looks like a bot challenge", text, result.IsError)
		}
	})

	t.Run("challenge wait within the timeout", func(t *testing.T) {
		before := openContexts(pool)
		start := time.Now()
		result, text := call(t, map[string]any{"url": ts.URL + "/challenge-stuck", "timeout": float64(4000)})
		elapsed := time.Since(start)
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "HTTP 403") || !strings.Contains(text, "bot challenge") {
			t.Errorf("result = %q (error %v), want [-32004] naming 403 and the bot challenge", text, result.IsError)
		}
		if elapsed >= 4000*time.Millisecond {
			t.Errorf("call took %v, want it within its 4000ms timeout", elapsed)
		}
		waitForOpenContexts(t, pool, before)
	})

	t.Run("load never fires", func(t *testing.T) {
		start := time.Now()
		result, text := call(t, map[string]any{"url": ts.URL + "/never-loads", "timeout": float64(4000)})
		elapsed := time.Since(start)
		if result.IsError || !strings.Contains(text, "Article text") {
			t.Fatalf("result = %q (error %v), want the page text", text, result.IsError)
		}
		blocks := integrationTextBlocks(t, result)
		if src := blocks[len(blocks)-1]; !strings.Contains(src, `"loadTimedOut":true`) {
			t.Errorf("source block = %s, want loadTimedOut true", src)
		}
		if limit := 4500 * time.Millisecond; elapsed > limit {
			t.Errorf("call took %v, want at most %v", elapsed, limit)
		}
	})

	t.Run("load never fires on an error page", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/never-loads-403", "timeout": float64(4000)})
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "HTTP 403") || strings.Contains(text, "Article text") {
			t.Errorf("result = %q (error %v), want [-32004] naming 403 instead of the page text", text, result.IsError)
		}
	})

	t.Run("load never fires and the wait times out", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/never-loads", "waitForSelector": "text=Never appears", "timeout": float64(2000)})
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "text=Never appears") {
			t.Errorf("result = %q (error %v), want [-32003] naming the selector", text, result.IsError)
		}
	})

	t.Run("load never fires and the content is there", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/never-loads", "waitForSelector": "text=Article text", "timeout": float64(2000)})
		if result.IsError || !strings.Contains(text, "Article text") {
			t.Fatalf("result = %q (error %v), want the page text", text, result.IsError)
		}
		if blocks := integrationTextBlocks(t, result); !strings.Contains(blocks[len(blocks)-1], `"loadTimedOut":true`) {
			t.Errorf("source block = %s, want loadTimedOut true", blocks[len(blocks)-1])
		}
	})

	t.Run("malformed selector", func(t *testing.T) {
		result, text := call(t, map[string]any{"url": ts.URL + "/late", "waitForSelector": "div[[["})
		if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, "waitForSelector") {
			t.Errorf("result = %q (error %v), want [-32602] naming waitForSelector", text, result.IsError)
		}
	})
}

// TestHistoryToolsLoadTimeoutIntegration checks that go_back, go_forward, and
// reload, like navigate, say the page can be read when their load times out
// after its new document arrived, and give the usual hint when none did.
func TestHistoryToolsLoadTimeoutIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())
	ts := startNotReadyServer(t)
	timeouts := DefaultTimeoutConfig()
	navigate := NavigateHandler(mgr, timeouts, nil, nil)
	goBack := GoBackHandler(mgr, timeouts, nil)
	goForward := GoForwardHandler(mgr, timeouts, nil)
	reload := ReloadHandler(mgr, timeouts, nil)
	extract := ExtractTextHandler(mgr, timeouts, DefaultResponseConfig())

	// visit navigates the session to path; waitUntil domcontentloaded lets
	// it open /never-loads, whose load event never fires.
	visit := func(t *testing.T, sessionID, path string) {
		t.Helper()
		result := callIntegrationTool(t, navigate, "navigate", map[string]any{"sessionId": sessionID, "url": ts.URL + path, "waitUntil": "domcontentloaded"})
		if result.IsError {
			t.Fatalf("navigate to %s failed: %s", path, extractTextContent(result.Content))
		}
	}
	// open returns a new session showing path.
	open := func(t *testing.T, path string) string {
		t.Helper()
		sessionID := openSessionAt(t, mgr, "about:blank")
		visit(t, sessionID, path)
		return sessionID
	}
	wantReadable := func(t *testing.T, result *mcp.CallToolResult, readable bool) {
		t.Helper()
		text := extractTextContent(result.Content)
		if !result.IsError || !strings.HasPrefix(text, "[-32003]") {
			t.Fatalf("result = %q (error %v), want [-32003]", text, result.IsError)
		}
		if got := strings.Contains(text, "loaded far enough to read"); got != readable {
			t.Errorf("result = %q, readable-page hint present = %v, want %v", text, got, readable)
		}
	}
	timed := func(sessionID string) map[string]any {
		return map[string]any{"sessionId": sessionID, "timeout": float64(3000)}
	}

	t.Run("reload", func(t *testing.T) {
		sessionID := open(t, "/never-loads")
		wantReadable(t, callIntegrationTool(t, reload, "reload", timed(sessionID)), true)
		result := callIntegrationTool(t, extract, "extract_text", map[string]any{"sessionId": sessionID})
		if text := extractTextContent(result.Content); result.IsError || !strings.Contains(text, "Article text") {
			t.Errorf("extract_text = %q (error %v), want the page text", text, result.IsError)
		}
	})

	t.Run("go_back", func(t *testing.T) {
		sessionID := open(t, "/never-loads")
		visit(t, sessionID, "/second")
		wantReadable(t, callIntegrationTool(t, goBack, "go_back", timed(sessionID)), true)
	})

	t.Run("go_forward", func(t *testing.T) {
		sessionID := open(t, "/second")
		visit(t, sessionID, "/never-loads")
		if result := callIntegrationTool(t, goBack, "go_back", map[string]any{"sessionId": sessionID}); result.IsError {
			t.Fatalf("go_back failed: %s", extractTextContent(result.Content))
		}
		wantReadable(t, callIntegrationTool(t, goForward, "go_forward", timed(sessionID)), true)
	})

	t.Run("no new document", func(t *testing.T) {
		sessionID := open(t, "/answers-once")
		wantReadable(t, callIntegrationTool(t, reload, "reload", timed(sessionID)), false)
	})
}

// waitForOpenContexts fails the test unless the pool's open browser contexts
// return to want. A temporary session's close may finish in the background
// when the call's context ends during it, so it polls rather than checking once.
func waitForOpenContexts(t *testing.T, pool browser.BrowserPool, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for openContexts(pool) != want {
		if time.Now().After(deadline) {
			t.Fatalf("%d browser contexts open after the call, want %d", openContexts(pool), want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
