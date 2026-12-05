package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

// boundedText is what a script ending with boundedReturnJS returns for text it
// read whole, for the mock pages of unit tests.
func boundedText(s string) string {
	return string(boundedWhole) + s
}

// documentInfo is what documentInfoJS returns for a document of contentType
// that has a body or not.
func documentInfo(contentType string, hasBody bool) string {
	body := "0"
	if hasBody {
		body = "1"
	}
	return boundedText(body + contentType)
}

// boundedLinks is what collectLinksJS returns for links, flagged as cut
// when truncated is set.
func boundedLinks(t *testing.T, links []any, truncated bool) string {
	t.Helper()
	raw, err := json.Marshal(links)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		return string(boundedCut) + string(raw)
	}
	return boundedText(string(raw))
}

// textEval is a mock page's Evaluate for the text tools: an HTML document
// with a body, no suspected block, and text from every other script, flagged
// as cut by the page when cut is set.
func textEval(text string, cut bool) func(string, ...any) (any, error) {
	return func(expression string, _ ...any) (any, error) {
		switch expression {
		case documentInfoJS:
			return documentInfo("text/html", true), nil
		case detectSuspectedBlockJS:
			return map[string]any{"reason": ""}, nil
		}
		if cut {
			return string(boundedCut) + text, nil
		}
		return boundedText(text), nil
	}
}

// TestDecodeBounded covers each result a bounded script can return.
func TestDecodeBounded(t *testing.T) {
	tests := []struct {
		name    string
		value   any
		text    string
		cut     bool
		wantErr string
	}{
		{"whole text", "=hello", "hello", false, ""},
		{"whole empty text", "=", "", false, ""},
		{"cut text", "+hel", "hel", true, ""},
		{"text that is itself the marker", "=!", "!", false, ""},
		{"marker", "!", "", false, errPageAltered.Error()},
		{"no flag", "hello", "", false, "without a flag"},
		{"empty", "", "", false, "empty"},
		{"not a string", 42, "", false, "unexpected result type int"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, cut, err := decodeBounded(tt.value)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || text != tt.text || cut != tt.cut {
				t.Errorf("decodeBounded = %q, %v, %v; want %q, %v, nil", text, cut, err, tt.text, tt.cut)
			}
		})
	}
}

// TestTextTransitCap checks the cap is 1 MiB of code units, or twice the
// budget when that is larger.
func TestTextTransitCap(t *testing.T) {
	for _, tc := range []struct{ budget, want int }{
		{40000, 1048576},
		{524288, 1048576},
		{1000000, 2000000},
	} {
		if got := textTransitCap(tc.budget); got != tc.want {
			t.Errorf("textTransitCap(%d) = %d, want %d", tc.budget, got, tc.want)
		}
	}
}

// TestBoundedScripts checks every script that returns page-controlled text
// ends with the bounded return.
func TestBoundedScripts(t *testing.T) {
	for name, script := range map[string]string{
		"extractTextAsMarkdownJS": extractTextAsMarkdownJS,
		"pageHTMLJS":              pageHTMLJS,
		"elementHTMLJS":           elementHTMLJS,
		"collectLinksJS":          collectLinksJS,
		"getLinksJS":              getLinksJS,
		"documentInfoJS":          documentInfoJS,
		"sessionUserAgentJS":      sessionUserAgentJS,
	} {
		if !strings.Contains(script, boundedReturnJS) {
			t.Errorf("%s does not use boundedReturnJS", name)
		}
	}
}
