package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestWithReadReserve checks that the navigation context ends the smaller of
// five seconds and a quarter of the timeout before the call's deadline.
func TestWithReadReserve(t *testing.T) {
	for _, tc := range []struct {
		timeout, wantReserve time.Duration
	}{
		{4 * time.Second, time.Second},
		{1500 * time.Millisecond, 375 * time.Millisecond},
		{20 * time.Second, 5 * time.Second},
		{30 * time.Second, 5 * time.Second},
	} {
		t.Run(tc.timeout.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			navCtx, navCancel := withReadReserve(ctx)
			defer navCancel()

			deadline, _ := ctx.Deadline()
			navDeadline, ok := navCtx.Deadline()
			if !ok {
				t.Fatal("navigation context has no deadline")
			}
			// Allow for the time between creating the two contexts.
			if got := deadline.Sub(navDeadline); got > tc.wantReserve || got < tc.wantReserve-50*time.Millisecond {
				t.Errorf("reserve = %v, want %v", got, tc.wantReserve)
			}
		})
	}

	t.Run("no deadline keeps no reserve", func(t *testing.T) {
		navCtx, cancel := withReadReserve(context.Background())
		defer cancel()
		if _, ok := navCtx.Deadline(); ok {
			t.Error("navigation context has a deadline its parent lacks")
		}
	})
}

// documentEval returns a page Evaluate that answers the document type check
// with contentType and hasBody, the suspected-block check with no match, and
// any other script, such as the extraction, with text.
func documentEval(contentType string, hasBody bool) func(string, ...any) (any, error) {
	return func(expression string, arg ...any) (any, error) {
		switch expression {
		case documentInfoJS:
			return map[string]any{"contentType": contentType, "hasBody": hasBody}, nil
		case detectSuspectedBlockJS:
			return map[string]any{"reason": ""}, nil
		}
		return "viewer text", nil
	}
}

// documentNavPage is a mockPage, as navigate uses it, whose Evaluate is eval.
type documentNavPage struct {
	mockPage
	eval func(string, ...any) (any, error)
}

func (p *documentNavPage) Evaluate(expression string, arg ...any) (any, error) {
	return p.eval(expression, arg...)
}

// TestNonHTMLDocument checks that navigate, extract_text, and
// navigate_and_extract_text point a PDF shown in the browser's viewer to
// fetch, and that the text tools do the same for a document with no body
// unless a selector names what to read.
func TestNonHTMLDocument(t *testing.T) {
	navigate := func(contentType string, hasBody bool) *mcp.CallToolResult {
		page := &documentNavPage{eval: documentEval(contentType, hasBody)}
		handler := NavigateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		return callTool(t, handler, "navigate", map[string]any{"sessionId": "sess-test", "url": "https://example.com/report.pdf"})
	}
	extractText := func(contentType string, hasBody bool, args map[string]any) *mcp.CallToolResult {
		page := &mockContentPage{evaluateFunc: documentEval(contentType, hasBody), url: "https://example.com/report.pdf"}
		handler := ExtractTextHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig())
		args["sessionId"] = "sess-test"
		return callTool(t, handler, "extract_text", args)
	}
	navigateAndExtract := func(contentType string, hasBody bool, args map[string]any) (*mcp.CallToolResult, bool) {
		page := &mockNavPage{mockContentPage: mockContentPage{evaluateFunc: documentEval(contentType, hasBody), url: "https://example.com/report.pdf"}}
		closed := false
		mgr := &mockSessionManager{
			createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
				return &session.BrowserSession{ID: "sess-temp", Pages: map[string]playwright.Page{"tab-1": page}, ActiveTabID: "tab-1"}, nil
			},
			closeSessionFunc: func(context.Context, string) error {
				closed = true
				return nil
			},
		}
		handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		args["url"] = "https://example.com/report.pdf"
		return callTool(t, handler, "navigate_and_extract_text", args), closed
	}
	wantRefused := func(t *testing.T, result *mcp.CallToolResult, contentType string) {
		t.Helper()
		text := extractTextContent(result.Content)
		want := "the document is " + contentType + ", not an HTML page; use fetch to read it"
		if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, want) {
			t.Errorf("result = %q, want [-32004] with %q", text, want)
		}
	}
	wantRead := func(t *testing.T, result *mcp.CallToolResult) {
		t.Helper()
		if result.IsError {
			t.Errorf("result = %q, want the page read", extractTextContent(result.Content))
		}
	}

	t.Run("pdf", func(t *testing.T) {
		wantRefused(t, navigate(pdfContentType, true), pdfContentType)
		wantRefused(t, extractText(pdfContentType, true, map[string]any{}), pdfContentType)
		result, closed := navigateAndExtract(pdfContentType, true, map[string]any{})
		wantRefused(t, result, pdfContentType)
		if !closed {
			t.Error("temporary session was not closed")
		}
	})

	t.Run("document with no body", func(t *testing.T) {
		const rss = "application/rss+xml"
		wantRead(t, navigate(rss, false))
		wantRefused(t, extractText(rss, false, map[string]any{}), rss)
		result, _ := navigateAndExtract(rss, false, map[string]any{})
		wantRefused(t, result, rss)
	})

	t.Run("a selector reads the element", func(t *testing.T) {
		wantRead(t, extractText(pdfContentType, true, map[string]any{"selector": "embed"}))
		result, _ := navigateAndExtract(pdfContentType, true, map[string]any{"selector": "embed"})
		wantRead(t, result)
	})

	t.Run("html and json are read", func(t *testing.T) {
		for _, contentType := range []string{"text/html", "application/json"} {
			wantRead(t, navigate(contentType, true))
			wantRead(t, extractText(contentType, true, map[string]any{}))
			result, _ := navigateAndExtract(contentType, true, map[string]any{})
			wantRead(t, result)
		}
	})

	t.Run("fetch disabled", func(t *testing.T) {
		errors.SetEnabledTools([]string{"navigate", "extract_text"})
		t.Cleanup(func() { errors.SetEnabledTools(nil) })
		for _, result := range []*mcp.CallToolResult{navigate(pdfContentType, true), extractText(pdfContentType, true, map[string]any{})} {
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.Contains(text, "not an HTML page") || strings.Contains(text, "fetch") {
				t.Errorf("result = %q, want [-32004] without naming fetch", text)
			}
		}
	})
}
