package tools

import (
	"context"
	stderrors "errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// TestURLPolicyCheck calls each browser tool that takes a URL with URLs the
// policy refuses, on a manager that fails the test if a session is created or
// looked up: the check runs before any browser call.
func TestURLPolicyCheck(t *testing.T) {
	tools := []struct {
		name    string
		handler func(session.BrowserSessionManager) server.ToolHandlerFunc
		args    map[string]any
	}{
		{"navigate", func(m session.BrowserSessionManager) server.ToolHandlerFunc {
			return NavigateHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		}, map[string]any{"sessionId": "sess-x"}},
		{"get_links", func(m session.BrowserSessionManager) server.ToolHandlerFunc {
			return GetLinksHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		}, map[string]any{"sessionId": "sess-x"}},
		{"navigate_and_extract_text", func(m session.BrowserSessionManager) server.ToolHandlerFunc {
			return NavigateAndExtractTextHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), nil)
		}, map[string]any{}},
	}
	urls := []struct {
		url  string
		want string
	}{
		{"file:///etc/passwd", `scheme "file"`},
		{"chrome://version", `scheme "chrome"`},
		{"view-source:https://example.com", `scheme "view-source"`},
		{"http:127.0.0.1/", "URL has no host"},
		{"javascript:document.title='x'", `scheme "javascript"`},
		{"JavaScript:alert(1)", `scheme "javascript"`},
		{"example.com/page", noSchemeReason},
		{"about:srcdoc", `scheme "about"`},
		{"https:///path", "URL has no host"},
		{"java\tscript:alert(1)", `scheme "javascript"`},
		{" \njavascript:alert(1)", `scheme "javascript"`},
	}
	for _, tool := range tools {
		for _, u := range urls {
			t.Run(tool.name+" "+u.url, func(t *testing.T) {
				mgr := &mockSessionManager{
					createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
						t.Error("a session was created for a refused URL")
						return nil, context.Canceled
					},
					getSessionFunc: func(string) (*session.BrowserSession, bool) {
						t.Error("a session was looked up for a refused URL")
						return nil, false
					},
				}
				args := map[string]any{"url": u.url}
				for k, v := range tool.args {
					args[k] = v
				}
				result, err := tool.handler(mgr)(context.Background(), mcp.CallToolRequest{
					Params: mcp.CallToolParams{Name: tool.name, Arguments: args},
				})
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				text := extractTextContent(result.Content)
				if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, u.want) {
					t.Errorf("want [-32602] containing %q, got %q", u.want, text)
				}
			})
		}
	}
}

// TestCheckURLAccepts checks the URLs each use accepts.
func TestCheckURLAccepts(t *testing.T) {
	var p *URLPolicy
	for _, tc := range []struct {
		url string
		use urlUse
		ok  bool
	}{
		{"about:blank", useBrowser, true},
		{"data:text/html,<p>hi</p>", useBrowser, true},
		{"data:text/html,<script>\n\tfetch('/x');\n</script>", useBrowser, true},
		{" about:blank\n", useBrowser, true},
		{"https://example.com/", useBrowser, true},
		{"http://example.com:8080/x?y=1", useBrowser, true},
		{"about:blank", useFetch, false},
		{"data:text/plain,hi", useFetch, false},
		{"https://example.com/", useFetch, true},
	} {
		_, err := p.checkURL(context.Background(), tc.url, tc.use)
		if (err == nil) != tc.ok {
			t.Errorf("checkURL(%q, %d) error = %v, want ok=%v", tc.url, tc.use, err, tc.ok)
		}
	}
}

// TestIsPrivateNetworkAddr checks the address ranges the policy treats as
// private, and the IPv4 addresses embedded in IPv6 forms.
func TestIsPrivateNetworkAddr(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1", true},
		{"127.255.0.9", true},
		{"0.0.0.0", true},
		{"0.1.2.3", true},
		{"10.0.0.1", true},
		{"172.16.0.1", true},
		{"172.31.255.255", true},
		{"172.32.0.1", false},
		{"192.168.1.1", true},
		{"169.254.169.254", true},
		{"100.64.0.1", true},
		{"100.127.255.255", true},
		{"100.128.0.1", false},
		{"8.8.8.8", false},
		{"93.184.216.34", false},
		{"::1", true},
		{"::", true},
		{"fe80::1", true},
		{"fe80::1%eth0", true},
		{"fc00::1", true},
		{"fd12:3456::1", true},
		{"2606:4700::1111", false},
		{"::ffff:127.0.0.1", true},
		{"::ffff:8.8.8.8", false},
		{"::127.0.0.1", true},
		{"::8.8.8.8", false},
		{"64:ff9b::7f00:1", true},
		{"64:ff9b::808:808", false},
		{"2002:7f00:1::", true},
		{"2002:a00:1::1", true},
		{"2002:808:808::", false},
	} {
		addr := netip.MustParseAddr(tc.addr)
		if got := IsPrivateNetworkAddr(addr); got != tc.want {
			t.Errorf("IsPrivateNetworkAddr(%s) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

// TestParseHostAddr checks the IP literal spellings browsers accept.
func TestParseHostAddr(t *testing.T) {
	for _, tc := range []struct {
		host string
		want string // "" when host is not an IP literal
	}{
		{"127.0.0.1", "127.0.0.1"},
		{"[::1]", "::1"},
		{"::1", "::1"},
		{"2130706433", "127.0.0.1"},
		{"0x7f000001", "127.0.0.1"},
		{"0x7f.1", "127.0.0.1"},
		{"0177.0.0.1", "127.0.0.1"},
		{"127.1", "127.0.0.1"},
		{"10.1.2", "10.1.0.2"},
		{"0", "0.0.0.0"},
		{"4294967296", ""},
		{"256.1.1.1", ""},
		{"example.com", ""},
		{"1.2.3.com", ""},
		{"0x7g.1", ""},
		{"09.0.0.1", ""},
	} {
		addr, ok := parseHostAddr(tc.host)
		if tc.want == "" {
			if ok {
				t.Errorf("parseHostAddr(%q) = %s, want not an address", tc.host, addr)
			}
			continue
		}
		if !ok || addr != netip.MustParseAddr(tc.want) {
			t.Errorf("parseHostAddr(%q) = %s, %v, want %s", tc.host, addr, ok, tc.want)
		}
	}
}

// TestRefusesHost checks how a host name is judged: literals and localhost
// names without a lookup, other names by every address they resolve to, and
// lookup failures.
func TestRefusesHost(t *testing.T) {
	lookupErr := stderrors.New("server misbehaving")
	p := NewURLPolicy(false)
	lookups := 0
	p.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		lookups++
		switch host {
		case "public.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "mixed.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")}, nil
		case "missing.test":
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		case "slow.test":
			return nil, &net.DNSError{Err: "i/o timeout", Name: host, IsTimeout: true}
		default:
			return nil, lookupErr
		}
	}
	for _, tc := range []struct {
		host    string
		refused bool
		err     bool
	}{
		{"127.0.0.1", true, false},
		{"[::1]", true, false},
		{"2130706433", true, false},
		{"localhost", true, false},
		{"LOCALHOST.", true, false},
		{"foo.localhost", true, false},
		{"8.8.8.8", false, false},
		{"public.test", false, false},
		{"mixed.test", true, false},
		{"missing.test", false, false},
		{"slow.test", false, true},
		{"broken.test", false, true},
	} {
		refused, err := p.RefusesHost(context.Background(), tc.host, 80)
		if refused != tc.refused || (err != nil) != tc.err {
			t.Errorf("RefusesHost(%q) = %v, %v; want refused=%v err=%v", tc.host, refused, err, tc.refused, tc.err)
		}
	}
	if lookups != 5 {
		t.Errorf("lookups = %d, want 5: literals and localhost names must not be looked up", lookups)
	}

	t.Run("allowed policy refuses nothing", func(t *testing.T) {
		for _, p := range []*URLPolicy{nil, NewURLPolicy(true)} {
			if refused, err := p.RefusesHost(context.Background(), "127.0.0.1", 80); refused || err != nil {
				t.Errorf("RefusesHost on %+v = %v, %v; want false, nil", p, refused, err)
			}
		}
	})

	t.Run("address test sees the port", func(t *testing.T) {
		p := NewURLPolicy(false)
		p.PrivateAddr = func(_ netip.Addr, port int) bool { return port == 8081 }
		if refused, _ := p.RefusesHost(context.Background(), "127.0.0.1", 8080); refused {
			t.Error("port 8080 refused, want allowed")
		}
		if refused, _ := p.RefusesHost(context.Background(), "127.0.0.1", 8081); !refused {
			t.Error("port 8081 allowed, want refused")
		}
	})
}
