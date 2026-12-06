package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// TestParseExtraHeaders checks which extraHeaders session_create accepts and
// the reason it gives for each it refuses.
func TestParseExtraHeaders(t *testing.T) {
	// reason runs parseExtraHeaders on headers and returns its error text, or
	// "" when it accepted them.
	reason := func(t *testing.T, headers map[string]any) string {
		t.Helper()
		got, bad := parseExtraHeaders(map[string]any{"extraHeaders": headers})
		if bad == nil {
			if len(got) != len(headers) {
				t.Errorf("accepted %v, want every header of %v", got, headers)
			}
			return ""
		}
		if got != nil {
			t.Errorf("returned headers %v with an error", got)
		}
		return extractTextContent(bad.Content)
	}
	param := func(reason string) string {
		return "[-32602] Invalid parameters (parameter: extraHeaders) (reason: " + reason + ")"
	}
	refusedReason := func(name string) string {
		return param(fmt.Sprintf("extraHeaders may not set %q: the server refuses headers that route or frame a request", name))
	}

	t.Run("refused", func(t *testing.T) {
		names := []string{
			"Host", "Content-Length", "Transfer-Encoding", "Trailer", "TE", "Expect",
			"Connection", "Keep-Alive", "Upgrade", "Proxy-Authorization", "Proxy-Connection", "Proxy-",
		}
		for _, name := range names {
			for _, variant := range []string{name, strings.ToLower(name), strings.ToUpper(name)} {
				if got, want := reason(t, map[string]any{variant: "v"}), refusedReason(variant); !strings.HasPrefix(got, want) {
					t.Errorf("%s: got %q, want %q", variant, got, want)
				}
			}
		}
	})

	t.Run("syntax", func(t *testing.T) {
		for _, tt := range []struct {
			name    string
			headers map[string]any
			want    string
		}{
			{"value CR LF", map[string]any{"X-Test": "a\r\nX-Injected: 1"}, `extraHeaders value for "X-Test" contains a control character`},
			{"value bare LF", map[string]any{"X-Test": "a\nX-Injected: 1"}, `extraHeaders value for "X-Test" contains a control character`},
			{"value NUL", map[string]any{"X-Test": "a\x00b"}, `extraHeaders value for "X-Test" contains a control character`},
			{"value other control", map[string]any{"X-Test": "a\x1bb"}, `extraHeaders value for "X-Test" contains a control character`},
			{"name with a space", map[string]any{"Bad Name": "v"}, `extraHeaders name "Bad Name" is not a valid HTTP header name`},
			{"name with a colon", map[string]any{"X:Y": "v"}, `extraHeaders name "X:Y" is not a valid HTTP header name`},
			{"empty name", map[string]any{"": "v"}, `extraHeaders name "" is not a valid HTTP header name`},
			{"name with a line break", map[string]any{"X\r\nY": "v"}, `extraHeaders name "X\r\nY" is not a valid HTTP header name`},
			{"non-string value", map[string]any{"X-Test": float64(1)}, `extraHeaders value for "X-Test" must be a string`},
		} {
			t.Run(tt.name, func(t *testing.T) {
				got := reason(t, tt.headers)
				if want := param(tt.want); !strings.HasPrefix(got, want) {
					t.Errorf("got %q, want %q", got, want)
				}
				if strings.Contains(got, "X-Injected") {
					t.Errorf("error %q repeats the value", got)
				}
			})
		}
	})

	t.Run("name that sorts first is reported", func(t *testing.T) {
		got := reason(t, map[string]any{"X-Test": "a\nb", "Host": "h", "Bad Name": "v", "Accept": "ok"})
		if want := param(`extraHeaders name "Bad Name" is not a valid HTTP header name`); !strings.HasPrefix(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("long name is cut to 64 characters", func(t *testing.T) {
		refused := "Proxy-" + strings.Repeat("x", 100)
		if got, want := reason(t, map[string]any{refused: "v"}), refusedReason(refused[:64]); !strings.HasPrefix(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
		// Header names are ASCII, so this one is invalid; it is cut by
		// characters, never inside one.
		invalid := "X-" + strings.Repeat("é", 100)
		cut := string([]rune(invalid)[:64])
		if got, want := reason(t, map[string]any{invalid: "v"}), param(fmt.Sprintf("extraHeaders name %q is not a valid HTTP header name", cut)); !strings.HasPrefix(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("allowed", func(t *testing.T) {
		for _, headers := range []map[string]any{
			{"Authorization": "Bearer x"},
			{"Cookie": "a=b"},
			{"Origin": "https://example.com"},
			{"Referer": "https://example.com/"},
			{"X-Forwarded-For": "203.0.113.7"},
			{"X-Test": "naïve café ☕"},
			{"X-Tab": "a\tb"},
			{"Hostname": "h", "X-Proxy-Id": "1", "Te-Extra": "1"},
		} {
			if got := reason(t, headers); got != "" {
				t.Errorf("%v: refused with %q", headers, got)
			}
		}
	})

	t.Run("absent or empty", func(t *testing.T) {
		for _, args := range []map[string]any{{}, {"extraHeaders": nil}, {"extraHeaders": map[string]any{}}} {
			if got, bad := parseExtraHeaders(args); got != nil || bad != nil {
				t.Errorf("%v: got %v, %v; want nil, nil", args, got, bad)
			}
		}
	})
}

// TestHeaderValueString checks the control character check userAgent and
// locale pass.
func TestHeaderValueString(t *testing.T) {
	for _, name := range []string{"userAgent", "locale"} {
		if got, bad := headerValueString(map[string]any{name: "ResearchBot admin@example.com (naïve)"}, name); bad != nil || got == "" {
			t.Errorf("%s: plain value refused: %v", name, bad)
		}
		for _, value := range []string{"a\r\nX-Injected: 1", "a\nb", "a\x00"} {
			_, bad := headerValueString(map[string]any{name: value}, name)
			if bad == nil {
				t.Errorf("%s %q: accepted", name, value)
				continue
			}
			want := fmt.Sprintf("[-32602] Invalid parameters (parameter: %s) (reason: %s contains a control character)", name, name)
			if got := extractTextContent(bad.Content); !strings.HasPrefix(got, want) {
				t.Errorf("%s %q: got %q, want %q", name, value, got, want)
			}
		}
	}
}

// TestHeaderRefusalLogged checks that each refused header or header value logs
// one debug line naming the tool and the parameter or the name cut to
// maxReportedHeaderName characters, and never the value. It replaces
// slog.Default, so it does not run in parallel.
func TestHeaderRefusalLogged(t *testing.T) {
	// records runs refuse with a debug JSON handler as slog.Default and
	// returns the records it logged.
	records := func(t *testing.T, refuse func()) []map[string]any {
		t.Helper()
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		defer slog.SetDefault(prev)
		refuse()
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			if line == "" {
				continue
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("log line %q: %v", line, err)
			}
			out = append(out, rec)
		}
		return out
	}
	const value = "SECRET\r\nX-Injected: 1"

	t.Run("extraHeaders name", func(t *testing.T) {
		name := "Proxy-" + strings.Repeat("x", 100)
		recs := records(t, func() {
			if _, bad := parseExtraHeaders(map[string]any{"extraHeaders": map[string]any{name: value}}); bad == nil {
				t.Fatal("long Proxy- name accepted")
			}
		})
		if len(recs) != 1 {
			t.Fatalf("logged %d records, want 1: %v", len(recs), recs)
		}
		rec := recs[0]
		if rec["level"] != "DEBUG" || rec["tool"] != "session_create" || rec["header"] != name[:maxReportedHeaderName] {
			t.Errorf("record = %v, want DEBUG, tool session_create, header %q", rec, name[:maxReportedHeaderName])
		}
	})

	t.Run("extraHeaders value", func(t *testing.T) {
		recs := records(t, func() {
			if _, bad := parseExtraHeaders(map[string]any{"extraHeaders": map[string]any{"X-Test": value}}); bad == nil {
				t.Fatal("control character value accepted")
			}
		})
		if len(recs) != 1 || recs[0]["level"] != "DEBUG" || recs[0]["tool"] != "session_create" || recs[0]["header"] != "X-Test" {
			t.Errorf("records = %v, want one DEBUG record with tool session_create, header X-Test", recs)
		}
		if line, _ := json.Marshal(recs); bytes.Contains(line, []byte("SECRET")) || bytes.Contains(line, []byte("Injected")) {
			t.Errorf("records carry the value: %s", line)
		}
	})

	t.Run("userAgent", func(t *testing.T) {
		recs := records(t, func() {
			if _, bad := headerValueString(map[string]any{"userAgent": value}, "userAgent"); bad == nil {
				t.Fatal("control character userAgent accepted")
			}
		})
		if len(recs) != 1 || recs[0]["level"] != "DEBUG" || recs[0]["tool"] != "session_create" || recs[0]["parameter"] != "userAgent" {
			t.Errorf("records = %v, want one DEBUG record with tool session_create, parameter userAgent", recs)
		}
		if line, _ := json.Marshal(recs); bytes.Contains(line, []byte("SECRET")) || bytes.Contains(line, []byte("Injected")) {
			t.Errorf("records carry the value: %s", line)
		}
	})
}
