package tools

import (
	"context"
	stderrors "errors"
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

// errGotoTimeout is the error a navigation that waited out its timeout returns.
var errGotoTimeout = stderrors.New("playwright: Timeout 30000ms exceeded.")

// arrivalEval returns a page Evaluate that answers the document mark with
// markErr, the arrival check with arrived, and any other script as an
// ordinary page would, with text.
func arrivalEval(markErr error, arrived bool) func(string, ...any) (any, error) {
	return func(expression string, arg ...any) (any, error) {
		switch expression {
		case markDocumentJS:
			return nil, markErr
		case documentArrivedJS:
			return arrived, nil
		case documentInfoJS:
			return map[string]any{"contentType": "text/html", "hasBody": true}, nil
		case detectSuspectedBlockJS:
			return map[string]any{"reason": ""}, nil
		}
		return "Article text", nil
	}
}

// timeoutNavPage is a mockNavPage whose navigation times out.
type timeoutNavPage struct {
	mockNavPage
}

func (p *timeoutNavPage) Goto(string, ...playwright.PageGotoOptions) (playwright.Response, error) {
	return nil, errGotoTimeout
}

// TestNavigationLoadTimeout checks what navigate and navigate_and_extract_text
// return when the navigation times out: the readable-page hint, or the page's
// text with loadTimedOut, only when a new document arrived.
func TestNavigationLoadTimeout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		markErr  error
		arrived  bool
		readable bool
	}{
		{"document arrived", nil, true, true},
		{"no new document", nil, false, false},
		{"mark failed", stderrors.New("page closed"), true, false},
	} {
		t.Run("navigate "+tc.name, func(t *testing.T) {
			page := &documentNavPage{
				mockPage: mockPage{gotoFunc: func(string, playwright.PageGotoOptions) (playwright.Response, error) { return nil, errGotoTimeout }},
				eval:     arrivalEval(tc.markErr, tc.arrived),
			}
			handler := NavigateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
			result := callTool(t, handler, "navigate", map[string]any{"sessionId": "sess-test", "url": "https://example.com"})
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32003]") {
				t.Fatalf("result = %q, want [-32003]", text)
			}
			if got := strings.Contains(text, "loaded far enough to read"); got != tc.readable {
				t.Errorf("result = %q, readable-page hint present = %v, want %v", text, got, tc.readable)
			}
			if !tc.readable && !strings.Contains(text, errors.SuggestTimeout) {
				t.Errorf("result = %q, want the default suggestion", text)
			}
		})

		t.Run("navigate_and_extract_text "+tc.name, func(t *testing.T) {
			page := &timeoutNavPage{mockNavPage{mockContentPage: mockContentPage{evaluateFunc: arrivalEval(tc.markErr, tc.arrived), url: "https://example.com"}}}
			mgr := &mockSessionManager{
				createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
					return &session.BrowserSession{ID: "sess-temp", Pages: map[string]playwright.Page{"tab-1": page}, ActiveTabID: "tab-1"}, nil
				},
				closeSessionFunc: func(context.Context, string) error { return nil },
			}
			handler := NavigateAndExtractTextHandler(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
			result := callTool(t, handler, "navigate_and_extract_text", map[string]any{"url": "https://example.com"})
			if !tc.readable {
				if text := extractTextContent(result.Content); !result.IsError || !strings.HasPrefix(text, "[-32003]") {
					t.Errorf("result = %q, want [-32003]", text)
				}
				return
			}
			blocks := textBlocks(t, result)
			if result.IsError || blocks[0] != "Article text" {
				t.Fatalf("blocks = %q, want the page text", blocks)
			}
			if src := decodeSourceBlock(t, blocks[len(blocks)-1]); !src.LoadTimedOut {
				t.Errorf("source block = %+v, want loadTimedOut", src)
			}
		})
	}
}

// TestNavigateMarkDoesNotBlock checks that navigate still navigates when the
// shown page does not answer the document mark, giving up on the mark after
// documentCheckTimeout.
func TestNavigateMarkDoesNotBlock(t *testing.T) {
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	navigated := false
	page := &documentNavPage{
		mockPage: mockPage{gotoFunc: func(string, playwright.PageGotoOptions) (playwright.Response, error) {
			navigated = true
			return nil, nil
		}},
		eval: func(expression string, arg ...any) (any, error) {
			if expression == markDocumentJS {
				<-hung
				return nil, nil
			}
			return map[string]any{"reason": ""}, nil
		},
	}
	handler := NavigateHandler(sessionWithPage(page), DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
	start := time.Now()
	result := callTool(t, handler, "navigate", map[string]any{"sessionId": "sess-test", "url": "https://example.com", "timeout": float64(10000)})
	elapsed := time.Since(start)
	if result.IsError || !navigated {
		t.Fatalf("result = %q (navigated %v), want a navigation", extractTextContent(result.Content), navigated)
	}
	if elapsed > documentCheckTimeout+2*time.Second {
		t.Errorf("navigate took %v, want the mark abandoned after about %v", elapsed, documentCheckTimeout)
	}
}
