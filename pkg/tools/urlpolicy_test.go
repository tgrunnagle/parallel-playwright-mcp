package tools

import (
	"context"
	stderrors "errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/egress"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// browserURLTools are the browser tools that take a URL, each with the other
// arguments it needs.
var browserURLTools = []struct {
	name    string
	handler func(session.BrowserSessionManager, *URLPolicy) server.ToolHandlerFunc
	args    map[string]any
}{
	{"navigate", func(m session.BrowserSessionManager, p *URLPolicy) server.ToolHandlerFunc {
		return NavigateHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), p)
	}, map[string]any{"sessionId": "sess-x"}},
	{"get_links", func(m session.BrowserSessionManager, p *URLPolicy) server.ToolHandlerFunc {
		return GetLinksHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), p)
	}, map[string]any{"sessionId": "sess-x"}},
	{"navigate_and_extract_text", func(m session.BrowserSessionManager, p *URLPolicy) server.ToolHandlerFunc {
		return NavigateAndExtractTextHandler(m, DefaultTimeoutConfig(), DefaultResponseConfig(), p, nil)
	}, map[string]any{}},
	{"tab_new", func(m session.BrowserSessionManager, p *URLPolicy) server.ToolHandlerFunc {
		return TabNewHandler(m, DefaultTimeoutConfig(), p)
	}, map[string]any{"sessionId": "sess-x"}},
}

// wantRefusedBeforeSession calls the tool at index i of browserURLTools with
// rawURL on a manager that fails the test if a session is created or looked
// up, and checks the result is [-32602] containing want.
func wantRefusedBeforeSession(t *testing.T, i int, policy *URLPolicy, rawURL, want string) {
	t.Helper()
	tool := browserURLTools[i]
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
	args := map[string]any{"url": rawURL}
	for k, v := range tool.args {
		args[k] = v
	}
	result, err := tool.handler(mgr, policy)(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: tool.name, Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	text := extractTextContent(result.Content)
	if !result.IsError || !strings.HasPrefix(text, "[-32602]") || !strings.Contains(text, want) {
		t.Errorf("want [-32602] containing %q, got %q", want, text)
	}
}

// TestURLPolicyCheck calls each browser tool that takes a URL with URLs the
// policy refuses, on a manager that fails the test if a session is created or
// looked up: the check runs before any browser call.
func TestURLPolicyCheck(t *testing.T) {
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
	for i, tool := range browserURLTools {
		for _, u := range urls {
			t.Run(tool.name+" "+u.url, func(t *testing.T) {
				wantRefusedBeforeSession(t, i, nil, u.url, u.want)
			})
		}
	}
}

// TestURLPolicyPrivateHost calls each browser tool that takes a URL with
// hosts that are private network addresses, while the policy refuses them:
// each is refused before a session is created or looked up. A host whose
// lookup fails, or that does not exist, passes the check and is left to the
// session's egress proxy, which judges it again when the browser connects.
func TestURLPolicyPrivateHost(t *testing.T) {
	policy := NewURLPolicy(false)
	policy.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "internal.test":
			return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
		case "missing.test":
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return nil, stderrors.New("server misbehaving")
	}
	for i, tool := range browserURLTools {
		for _, rawURL := range []string{
			"http://127.0.0.1/",
			"http://2130706433/",
			"http://foo.localhost/",
			"http://internal.test:8080/x",
			"http://192.0.0.192/latest/meta-data/",
			"http://[::1]/sale-50%",
		} {
			t.Run(tool.name+" "+rawURL, func(t *testing.T) {
				wantRefusedBeforeSession(t, i, policy, rawURL, privateNetworkReason)
			})
		}
	}
	for _, rawURL := range []string{"http://broken.test/", "http://missing.test/"} {
		if _, err := policy.checkURL(context.Background(), rawURL, useBrowser); err != nil {
			t.Errorf("checkURL(%q) = %v, want it left to the route", rawURL, err)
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
		{"https://example.com/sale-50%", useBrowser, true},
		{"https://example.com/#50%", useBrowser, true},
		{"https://example.com/a?q=50%&b=%zz", useBrowser, true},
		{"data:text/html,<a href='#x'>50%</a>#50%", useBrowser, true},
		{"javascript:alert('50%')#50%", useBrowser, false},
		{"https://example.com/sale-50%", useFetch, false},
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
		{"192.0.0.192", true},
		{"192.0.0.1", true},
		{"192.0.1.1", false},
		{"198.18.0.1", true},
		{"198.19.255.255", true},
		{"198.20.0.1", false},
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
		{"fec0::1", true},
		{"2606:4700::1111", false},
		{"::ffff:127.0.0.1", true},
		{"::ffff:8.8.8.8", false},
		{"::127.0.0.1", true},
		{"::8.8.8.8", false},
		{"64:ff9b::7f00:1", true},
		{"64:ff9b::808:808", false},
		{"64:ff9b:1::a9fe:a9fe", true},
		{"64:ff9b:1::808:808", true},
		{"64:ff9b:1:0:a9:fea9:fe00:0", true},
		{"2002:7f00:1::", true},
		{"2002:a00:1::1", true},
		{"2002:808:808::", false},
		// Azure WireServer, multicast, reserved, and broadcast.
		{"168.63.129.16", true},
		{"168.63.129.15", false},
		{"168.63.129.17", false},
		{"224.0.0.1", true},
		{"239.255.255.250", true},
		{"240.0.0.1", true},
		{"255.255.255.255", true},
		{"223.255.255.255", false},
		{"ff02::1", true},
		// Teredo is refused whole; its neighbours are not.
		{"2001::1", true},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", true},
		{"2001:4860:4860::8888", false},
		{"2001:1::1", false},
		// IPv4-translated (SIIT) is judged by the IPv4 address it carries.
		{"::ffff:0:127.0.0.1", true},
		{"::ffff:0:8.8.8.8", false},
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
// lookup failures, a name that does not exist included: the caller decides
// what to do with that one.
func TestRefusesHost(t *testing.T) {
	lookupErr := stderrors.New("server misbehaving")
	p := NewURLPolicy(false)
	lookups := 0
	p.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		lookups++
		switch host {
		case "public.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "mixed.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")}, nil
		case "wireserver.test":
			return []netip.Addr{netip.MustParseAddr("168.63.129.16")}, nil
		case "teredo.test":
			return []netip.Addr{netip.MustParseAddr("2606:4700::1111"), netip.MustParseAddr("2001:0:4136:e378:8000:63bf:3fff:fdd2")}, nil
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
		{"wireserver.test", true, false},
		{"teredo.test", true, false},
		{"168.63.129.16", true, false},
		{"missing.test", false, true},
		{"slow.test", false, true},
		{"broken.test", false, true},
	} {
		refused, err := p.RefusesHost(context.Background(), tc.host, 80)
		if refused != tc.refused || (err != nil) != tc.err {
			t.Errorf("RefusesHost(%q) = %v, %v; want refused=%v err=%v", tc.host, refused, err, tc.refused, tc.err)
		}
	}
	if lookups != 7 {
		t.Errorf("lookups = %d, want 7: literals and localhost names must not be looked up", lookups)
	}

	t.Run("allowed policy refuses nothing", func(t *testing.T) {
		for _, p := range []*URLPolicy{nil, NewURLPolicy(true)} {
			for _, host := range []string{"127.0.0.1", "168.63.129.16", "[2001::1]", "240.0.0.1", "[ff02::1]", "[::ffff:0:127.0.0.1]"} {
				if refused, err := p.RefusesHost(context.Background(), host, 80); refused || err != nil {
					t.Errorf("RefusesHost(%q) on %+v = %v, %v; want false, nil", host, p, refused, err)
				}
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

// TestConnectAddrs checks the addresses the egress proxy may connect to: one
// lookup per call, an IP literal or localhost with none, a refusal wrapping
// egress.ErrPrivate when any address is private, and one wrapping
// egress.ErrUnresolved for a failed lookup, a missing name included.
func TestConnectAddrs(t *testing.T) {
	p := NewURLPolicy(false)
	lookups := 0
	p.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		lookups++
		switch host {
		case "public.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		case "mixed.test":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")}, nil
		case "empty.test":
			return nil, nil
		case "missing.test":
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return nil, stderrors.New("server misbehaving")
	}
	for _, tc := range []struct {
		host    string
		want    string
		wantErr error
		lookups int
	}{
		{host: "public.test", want: "93.184.216.34", lookups: 1},
		{host: "Public.Test.", want: "93.184.216.34", lookups: 1},
		{host: "93.184.216.34", want: "93.184.216.34"},
		{host: "mixed.test", wantErr: egress.ErrPrivate, lookups: 1},
		{host: "2130706433", wantErr: egress.ErrPrivate},
		{host: "[::ffff:127.0.0.1]", wantErr: egress.ErrPrivate},
		{host: "localhost", wantErr: egress.ErrPrivate},
		{host: "app.localhost", wantErr: egress.ErrPrivate},
		{host: "missing.test", wantErr: egress.ErrUnresolved, lookups: 1},
		{host: "empty.test", wantErr: egress.ErrUnresolved, lookups: 1},
		{host: "flaky.test", wantErr: egress.ErrUnresolved, lookups: 1},
	} {
		lookups = 0
		addrs, err := p.ConnectAddrs(context.Background(), tc.host, 80)
		switch {
		case tc.wantErr != nil && !stderrors.Is(err, tc.wantErr):
			t.Errorf("ConnectAddrs(%q) = %v, %v; want an error wrapping %v", tc.host, addrs, err, tc.wantErr)
		case tc.wantErr == nil && (err != nil || len(addrs) != 1 || addrs[0].String() != tc.want):
			t.Errorf("ConnectAddrs(%q) = %v, %v; want [%s]", tc.host, addrs, err, tc.want)
		}
		if lookups != tc.lookups {
			t.Errorf("ConnectAddrs(%q) made %d lookups, want %d", tc.host, lookups, tc.lookups)
		}
	}

	allow := NewURLPolicy(true)
	allow.Lookup = p.Lookup
	if addrs, err := allow.ConnectAddrs(context.Background(), "mixed.test", 80); err != nil || len(addrs) != 2 {
		t.Errorf("ConnectAddrs with private addresses allowed = %v, %v; want both addresses", addrs, err)
	}
}

// TestUpstreamProxyAndDialControl checks the policy's answers to the egress
// proxy about upstream proxies and the addresses it dials.
func TestUpstreamProxyAndDialControl(t *testing.T) {
	upstream, _ := url.Parse("http://proxy.internal:3128")
	envProxy := func(r *http.Request) (*url.URL, error) {
		if r.URL.Hostname() == "direct.test" {
			return nil, nil
		}
		return upstream, nil
	}
	target := &url.URL{Scheme: "https", Host: "example.com:443"}
	for _, tc := range []struct {
		name    string
		policy  *URLPolicy
		want    *url.URL
		refused bool
	}{
		{name: "setting off", policy: &URLPolicy{ProxyFunc: envProxy}, refused: true},
		{name: "setting on", policy: &URLPolicy{AllowUpstreamProxy: true, ProxyFunc: envProxy}, want: upstream},
		{name: "private network allowed", policy: &URLPolicy{AllowPrivateNetwork: true, ProxyFunc: envProxy}, want: upstream},
	} {
		got, err := tc.policy.UpstreamProxy(target)
		if tc.refused {
			if !stderrors.Is(err, egress.ErrUpstreamNotAllowed) || !strings.Contains(err.Error(), "tools.allowUpstreamProxy") {
				t.Errorf("%s: UpstreamProxy = %v, %v; want a refusal naming tools.allowUpstreamProxy", tc.name, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: UpstreamProxy = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if got, err := (&URLPolicy{ProxyFunc: envProxy}).UpstreamProxy(&url.URL{Scheme: "http", Host: "direct.test:80"}); got != nil || err != nil {
		t.Errorf("UpstreamProxy for a direct target = %v, %v; want nil, nil", got, err)
	}

	p := NewURLPolicy(false)
	if err := p.DialControl("tcp4", "10.0.0.1:80", nil); !stderrors.Is(err, egress.ErrPrivate) {
		t.Errorf("DialControl(10.0.0.1) = %v, want egress.ErrPrivate", err)
	}
	if err := p.DialControl("tcp4", "93.184.216.34:80", nil); err != nil {
		t.Errorf("DialControl(93.184.216.34) = %v, want nil", err)
	}
	if err := NewURLPolicy(true).DialControl("tcp4", "10.0.0.1:80", nil); err != nil {
		t.Errorf("DialControl with private addresses allowed = %v, want nil", err)
	}
}

// TestRefusedNavigationError checks the [-32004] error a navigation gets for
// each reason the egress proxy records, and that a navigation it did not
// refuse gets none.
func TestRefusedNavigationError(t *testing.T) {
	const target = "http://example.com/"
	connectDetail := "could not connect to example.com:80: connection refused"
	for _, tc := range []struct {
		refusal egress.Reason
		want    string
	}{
		{egress.ReasonPrivate, refusedNavigationReason},
		{egress.ReasonUnresolved, uncheckedNavigationReason},
		{egress.ReasonUpstream, "tools.allowUpstreamProxy"},
		{egress.ReasonConnect, connectDetail},
	} {
		t.Run(tc.refusal.String(), func(t *testing.T) {
			result, ok := refusedNavigationError(target, tc.refusal, connectDetail)
			if !ok {
				t.Fatal("refusedNavigationError reported no refusal")
			}
			text := extractTextContent(result.Content)
			if !result.IsError || !strings.HasPrefix(text, "[-32004]") || !strings.Contains(text, tc.want) || !strings.Contains(text, target) {
				t.Errorf("result = %q, want [-32004] naming %s with %q", text, target, tc.want)
			}
		})
	}
	if result, ok := refusedNavigationError(target, egress.ReasonNone, ""); ok || result != nil {
		t.Errorf("refusedNavigationError(ReasonNone) = %v, %v; want nil, false", result, ok)
	}
}
