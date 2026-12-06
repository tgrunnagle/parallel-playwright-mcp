//go:build integration

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestNonHTMLDocumentIntegration checks that the text tools point a document
// the browser does not render as HTML to fetch, and still read JSON, which
// the browser wraps in a body.
func TestNonHTMLDocumentIntegration(t *testing.T) {
	pool, mgr := setupPoolAndManager(t)
	defer pool.Stop(context.Background())

	// Firefox shows a document served as application/xml, as many feeds are,
	// as an XML document with no body. It downloads one served as
	// application/rss+xml, as every engine does, which points to fetch through
	// the download error.
	const rss = `<?xml version="1.0"?><rss version="2.0"><channel><title>Feed</title><item><title>First item</title></item></channel></rss>`
	mux := http.NewServeMux()
	mux.HandleFunc("/feed", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		fmt.Fprint(w, rss)
	})
	mux.HandleFunc("/feed.rss", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprint(w, rss)
	})
	mux.HandleFunc("/data.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"quote": "JSON value"}`)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	navigateAndExtract := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, nil)
	wantRefused := func(t *testing.T, text string, isError bool) {
		t.Helper()
		const want = "(reason: the document is application/xml, not an HTML page; use fetch to read it)"
		if !isError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, want) {
			t.Errorf("result = %q (error %v), want [-32004] with %q", text, isError, want)
		}
	}

	t.Run("xml in firefox", func(t *testing.T) {
		result := callIntegrationTool(t, navigateAndExtract, "navigate_and_extract_text", map[string]any{"url": ts.URL + "/feed", "browserType": "firefox"})
		text := extractTextContent(result.Content)
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
		wantRefused(t, text, result.IsError)
	})

	t.Run("extract_text on xml", func(t *testing.T) {
		sess, err := mgr.CreateSession(context.Background(), session.SessionOptions{BrowserType: browser.BrowserFirefox})
		if err != nil {
			skipIfPlaywrightNotInstalled(t, err)
			t.Fatalf("CreateSession failed: %v", err)
		}
		defer mgr.CloseSession(context.Background(), sess.ID)

		navigate := NavigateHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		if result := callIntegrationTool(t, navigate, "navigate", map[string]any{"sessionId": sess.ID, "url": ts.URL + "/feed"}); result.IsError {
			t.Fatalf("navigate failed: %s", extractTextContent(result.Content))
		}
		extract := ExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig())
		result := callIntegrationTool(t, extract, "extract_text", map[string]any{"sessionId": sess.ID})
		wantRefused(t, extractTextContent(result.Content), result.IsError)
	})

	t.Run("rss in firefox is a download", func(t *testing.T) {
		result := callIntegrationTool(t, navigateAndExtract, "navigate_and_extract_text", map[string]any{"url": ts.URL + "/feed.rss", "browserType": "firefox"})
		text := extractTextContent(result.Content)
		skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, "use fetch to read it") {
			t.Errorf("result = %q (error %v), want [-32004] naming fetch", text, result.IsError)
		}
	})

	t.Run("json is read", func(t *testing.T) {
		result := callIntegrationTool(t, navigateAndExtract, "navigate_and_extract_text", map[string]any{"url": ts.URL + "/data.json"})
		text := extractTextContent(result.Content)
		if result.IsError || !strings.Contains(text, "JSON value") {
			skipIfPlaywrightNotInstalled(t, extractErrorFromResult(result))
			t.Errorf("result = %q (error %v), want the JSON text", text, result.IsError)
		}
	})
}
