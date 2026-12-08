package tools

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/browser"
	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/session"
)

// registeredTools returns the tools the server registers. Handlers are built
// without dependencies; the tests only read the definitions.
func registeredTools() []string {
	var names []string
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil, nil, nil) {
		names = append(names, st.Tool.Name)
	}
	return names
}

// TestAllToolNamesMatchesRegistry checks that AllToolNames, which config
// validation uses, names exactly the tools the server registers.
func TestAllToolNamesMatchesRegistry(t *testing.T) {
	registered := registeredTools()
	if len(registered) != len(AllToolNames) {
		t.Errorf("Registry has %d tools, AllToolNames has %d", len(registered), len(AllToolNames))
	}
	seen := make(map[string]bool, len(registered))
	for _, name := range registered {
		if seen[name] {
			t.Errorf("tool %q is registered twice", name)
		}
		seen[name] = true
		if !slices.Contains(AllToolNames, name) {
			t.Errorf("registered tool %q is missing from AllToolNames", name)
		}
	}
	for _, name := range AllToolNames {
		if !seen[name] {
			t.Errorf("AllToolNames lists %q, which is not registered", name)
		}
	}
}

// TestRegistryPassesBrowserTypes checks that Registry hands its BrowserTypes
// to the three tools that start sessions: each, called through the handler
// Registry returns without a browserType, asks the manager for the
// firefox-only server's default engine rather than Chromium.
func TestRegistryPassesBrowserTypes(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		fmt.Fprint(w, "%PDF-1.4\n")
	}))
	defer ts.Close()

	engines := &BrowserTypes{Enabled: []browser.BrowserType{browser.BrowserFirefox}, Default: browser.BrowserFirefox}
	calls := map[string]map[string]any{
		"session_create":            {},
		"navigate_and_extract_text": {"url": "https://example.com"},
		"fetch":                     {"url": ts.URL + "/doc.pdf"},
	}
	for name, args := range calls {
		t.Run(name, func(t *testing.T) {
			created := 0
			mgr := &mockSessionManager{createSessionFunc: func(context.Context, session.SessionOptions) (*session.BrowserSession, error) {
				created++
				return nil, &session.LimitError{Limit: session.LimitMaxTotal, Value: 1}
			}}
			var handler server.ToolHandlerFunc
			for _, st := range Registry(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, true, nil, nil, nil, engines) {
				if st.Tool.Name == name {
					handler = st.Handler
				}
			}
			if handler == nil {
				t.Fatalf("Registry does not register %s", name)
			}
			if _, err := handler(context.Background(), mcp.CallToolRequest{
				Params: mcp.CallToolParams{Name: name, Arguments: args},
			}); err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if created != 1 {
				t.Fatalf("CreateSession called %d times, want once", created)
			}
			if got := mgr.lastCreateOpts.BrowserType; got != browser.BrowserFirefox {
				t.Errorf("BrowserType = %q, want the server's default firefox", got)
			}
		})
	}
}

// TestToolAnnotations checks every tool's four annotation hints against the
// annotation table in docs/design/architecture.md section 5. mcp.NewTool
// defaults to destructive and open-world, so every hint, false ones included,
// must be set explicitly.
func TestToolAnnotations(t *testing.T) {
	type hints struct{ readOnly, destructive, idempotent, openWorld bool }
	var (
		readOnlyLocal = hints{readOnly: true}
		readOnlyPage  = hints{readOnly: true, openWorld: true}
		pageChange    = hints{openWorld: true}
		pageAction    = hints{destructive: true, openWorld: true}
	)
	want := map[string]hints{
		"get_console_logs":          readOnlyPage,
		"get_network_logs":          readOnlyPage,
		"session_list":              readOnlyPage,
		"tab_list":                  readOnlyPage,
		"screenshot":                readOnlyPage,
		"extract_text":              readOnlyPage,
		"get_html":                  readOnlyPage,
		"query_selector":            readOnlyPage,
		"get_accessibility_tree":    readOnlyPage,
		"wait_for":                  readOnlyPage,
		"fetch":                     readOnlyPage,
		"session_create":            {},
		"navigate":                  pageChange,
		"go_back":                   pageChange,
		"go_forward":                pageChange,
		"reload":                    pageChange,
		"navigate_and_extract_text": pageChange,
		"get_links":                 pageChange,
		"hover":                     pageChange,
		"scroll":                    pageChange,
		"tab_new":                   pageChange,
		"tab_switch":                {idempotent: true, openWorld: true},
		"tab_close":                 {destructive: true, idempotent: true},
		"click":                     pageAction,
		"type":                      pageAction,
		"fill":                      pageAction,
		"select_option":             pageAction,
		"press_key":                 pageAction,
		"mouse_click":               pageAction,
		"mouse_move":                pageAction,
		"mouse_drag":                pageAction,
		"session_close":             {destructive: true, idempotent: true},
		"session_save_profile":      {destructive: true, idempotent: true},
		"session_delete_profile":    {destructive: true, idempotent: true},
		"session_list_profiles":     readOnlyLocal,
		"evaluate":                  pageAction,
	}

	tools := Registry(nil, nil, nil, nil, true, nil, nil, nil, nil)
	if len(tools) != len(want) {
		t.Errorf("Registry has %d tools, table has %d", len(tools), len(want))
	}
	for _, st := range tools {
		name := st.Tool.Name
		t.Run(name, func(t *testing.T) {
			w, ok := want[name]
			if !ok {
				t.Fatalf("tool %q has no row in the annotation table", name)
			}
			a := st.Tool.Annotations
			for _, h := range []struct {
				hint string
				got  *bool
				want bool
			}{
				{"readOnlyHint", a.ReadOnlyHint, w.readOnly},
				{"destructiveHint", a.DestructiveHint, w.destructive},
				{"idempotentHint", a.IdempotentHint, w.idempotent},
				{"openWorldHint", a.OpenWorldHint, w.openWorld},
			} {
				if h.got == nil {
					t.Errorf("%s is unset, want %v", h.hint, h.want)
				} else if *h.got != h.want {
					t.Errorf("%s = %v, want %v", h.hint, *h.got, h.want)
				}
			}
		})
	}
}

// TestPageContentNotice checks that every tool whose openWorld hint is true
// ends its description with pageContentNotice, and no other tool has it.
func TestPageContentNotice(t *testing.T) {
	openWorld := 0
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil, nil, nil) {
		hint := st.Tool.Annotations.OpenWorldHint
		desc := st.Tool.Description
		switch {
		case hint == nil:
			t.Errorf("%s has no openWorldHint", st.Tool.Name)
		case *hint:
			openWorld++
			if !strings.HasSuffix(desc, ". "+pageContentNotice) {
				t.Errorf("%s is open-world but its description does not end with the notice: %q", st.Tool.Name, desc)
			}
			if strings.Count(desc, pageContentNotice) != 1 {
				t.Errorf("%s has the notice %d times", st.Tool.Name, strings.Count(desc, pageContentNotice))
			}
		default:
			if strings.Contains(desc, pageContentNotice) {
				t.Errorf("%s is not open-world but its description has the notice: %q", st.Tool.Name, desc)
			}
		}
	}
	if openWorld == 0 {
		t.Error("no tool is open-world")
	}
}

// sentenceBreak matches the end of one sentence and the start of the next,
// whatever the next one starts with: a capital, a tool name, or a backtick.
var sentenceBreak = regexp.MustCompile(`[.!?]\s+\S`)

// abbreviation matches the abbreviations that end in a period without ending
// a sentence.
var abbreviation = regexp.MustCompile(`\b(e\.g|i\.e|etc|vs)\.`)

// countSentences returns the number of sentences in s.
func countSentences(s string) int {
	return len(sentenceBreak.FindAllStringIndex(abbreviation.ReplaceAllString(s, ""), -1)) + 1
}

func TestCountSentences(t *testing.T) {
	for _, tc := range []struct {
		text string
		want int
	}{
		{"One sentence.", 1},
		{"One. Two.", 2},
		{"Use it first. navigate_and_extract_text does both.", 2},
		{"Returns refs. `ref` names one element.", 2},
		{"Done? Yes! Next.", 3},
		{"Press a key, e.g. Enter, or i.e. Tab.", 1},
	} {
		if got := countSentences(tc.text); got != tc.want {
			t.Errorf("countSentences(%q) = %d, want %d", tc.text, got, tc.want)
		}
	}
}

// TestToolDescriptions checks that every description is two to four sentences
// and that every selector parameter documents the shared selector syntax.
func TestToolDescriptions(t *testing.T) {
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil, nil, nil) {
		t.Run(st.Tool.Name, func(t *testing.T) {
			// pageContentNotice is a fixed suffix, not part of the tool's
			// own description.
			desc := strings.TrimSuffix(st.Tool.Description, " "+pageContentNotice)
			sentences := countSentences(desc)
			if sentences < 2 || sentences > 4 || strings.TrimRight(desc, ".!?") == desc {
				t.Errorf("description is %d sentences, want two to four: %q", sentences, desc)
			}
			prop, ok := st.Tool.InputSchema.Properties["selector"].(map[string]any)
			if !ok {
				return
			}
			if desc, _ := prop["description"].(string); !strings.HasSuffix(desc, selectorSyntaxDescription) {
				t.Errorf("selector description %q does not end with the shared selector syntax", desc)
			}
		})
	}
}

// TestToolErrorCodesDescribed checks that each tool description names the
// error codes its failures return.
func TestToolErrorCodesDescribed(t *testing.T) {
	want := map[string][]string{
		"get_console_logs":       {"[-32001]", "[-32602]"},
		"get_network_logs":       {"[-32001]", "[-32602]"},
		"evaluate":               {"[-32602]", "[-32603]", "[-32003]"},
		"session_create":         {"[-32602]", "[-32603]", "[-32003]"},
		"session_close":          {"[-32001]"},
		"session_save_profile":   {"[-32001]", "[-32602]", "[-32603]"},
		"session_delete_profile": {"[-32602]", "[-32603]"},
		"session_list_profiles":  {"[-32603]"},
		"screenshot":             {"[-32001]", "[-32602]", "[-32002]", "[-32003]", "[-32603]"},
		// The page readers name the PDF refusal and the page fields they report.
		"get_html":               {"[-32004]", "httpStatus", "suspectedBlock"},
		"get_accessibility_tree": {"[-32004]", "httpStatus", "suspectedBlock"},
		"query_selector":         {"httpStatus", "suspectedBlock"},
	}
	descriptions := map[string]string{}
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil, nil, nil) {
		descriptions[st.Tool.Name] = st.Tool.Description
	}
	for name, codes := range want {
		desc, ok := descriptions[name]
		if !ok {
			t.Errorf("%s is not registered", name)
			continue
		}
		for _, code := range codes {
			if !strings.Contains(desc, code) {
				t.Errorf("%s description does not name %s: %q", name, code, desc)
			}
		}
	}
}

// TestToolsDeclareTimeout checks that every tool declares the timeout number
// parameter. Every handler calls ApplyTimeout, which reads timeout from the
// arguments, so a tool added without it accepts an argument it does not declare.
func TestToolsDeclareTimeout(t *testing.T) {
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil, nil, nil) {
		t.Run(st.Tool.Name, func(t *testing.T) {
			prop, ok := st.Tool.InputSchema.Properties["timeout"].(map[string]any)
			if !ok {
				t.Fatal("tool does not declare timeout")
			}
			if prop["type"] != "number" {
				t.Errorf("timeout type = %v, want number", prop["type"])
			}
			desc, _ := prop["description"].(string)
			if !strings.Contains(desc, "or the server's configured") {
				t.Errorf("timeout description %q does not name the category default", desc)
			}
		})
	}
}

// updateGolden rewrites the golden files the tests compare against.
var updateGolden = flag.Bool("update", false, "rewrite golden files")

// descriptionTexts returns every description in the tool definitions st, the
// tool's own and each in its input schema, keyed by the tool name and the
// path to it, such as "navigate" or "navigate.inputSchema.properties.url".
func descriptionTexts(st []server.ServerTool) map[string]string {
	texts := map[string]string{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, child := range v {
				if desc, ok := child.(string); ok && key == "description" {
					texts[path] = desc
					continue
				}
				walk(path+"."+key, child)
			}
		case []any:
			for i, child := range v {
				walk(fmt.Sprintf("%s[%d]", path, i), child)
			}
		}
	}
	for _, tool := range st {
		raw, err := json.Marshal(tool.Tool)
		if err != nil {
			panic(err)
		}
		var def map[string]any
		if err := json.Unmarshal(raw, &def); err != nil {
			panic(err)
		}
		delete(def, "name")
		walk(tool.Tool.Name, def)
	}
	return texts
}

// TestDescriptionsUnchangedWithAllTools checks that, with every tool enabled,
// each tool and parameter description is the text in the golden file. Run
// with -update to rewrite it after a deliberate description change.
func TestDescriptionsUnchangedWithAllTools(t *testing.T) {
	mcperrors.SetEnabledTools(nil)
	got := descriptionTexts(Registry(nil, nil, nil, nil, true, nil, nil, nil, nil))
	const golden = "testdata/descriptions_all_tools.golden.json"
	if *updateGolden {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(got); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	for key, text := range want {
		if got[key] != text {
			t.Errorf("%s changed:\n got: %q\nwant: %q", key, got[key], text)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("%s is not in %s", key, golden)
		}
	}
}

// minTools reads the min-tools list, the tools task docker:up:min-tools
// serves, from MIN_TOOLS in the Taskfile. TestToolDescriptionsNameEnabledTools
// in e2e/error_handling_test.go parses it the same way; a change to how the
// Taskfile writes MIN_TOOLS has to be made in both.
func minTools(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*MIN_TOOLS:\s*'([^']+)'`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("Taskfile.yml does not set MIN_TOOLS")
	}
	return strings.Split(string(m[1]), ",")
}

// servedTools returns the tools in Registry that enabled names, built after
// the enabled set is recorded, as the server builds them.
func servedTools(enabled []string) []server.ServerTool {
	mcperrors.SetEnabledTools(enabled)
	var served []server.ServerTool
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil, nil, nil) {
		if slices.Contains(enabled, st.Tool.Name) {
			served = append(served, st)
		}
	}
	return served
}

// spaceBeforeStop matches a period that ends a sentence after a space, as a
// dropped clause can leave, but not a period that starts a word such as .pdf.
var spaceBeforeStop = regexp.MustCompile(` \.(\s|$)`)

// namesTool reports whether text names tool as a whole word.
func namesTool(text, tool string) bool {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(tool) + `\b`).MatchString(text)
}

// TestDescriptionsNameOnlyEnabledTools checks that, for the min-tools set and
// for each tool alone, no served description or parameter description names a
// tool the server does not serve, and every description keeps the sentence
// rule of TestToolDescriptions. Names with an underscore are checked
// everywhere; single-word names that are also English words are checked
// where the descriptions name them as tools.
func TestDescriptionsNameOnlyEnabledTools(t *testing.T) {
	t.Cleanup(func() { mcperrors.SetEnabledTools(nil) })

	sets := map[string][]string{"min-tools": minTools(t)}
	for _, name := range AllToolNames {
		sets[name] = []string{name}
	}
	for setName, enabled := range sets {
		t.Run(setName, func(t *testing.T) {
			served := servedTools(enabled)
			if len(served) != len(enabled) {
				t.Fatalf("served %d tools, want %d", len(served), len(enabled))
			}
			for key, text := range descriptionTexts(served) {
				for _, broken := range []string{"  ", " ,", " ;", " :", "()", ",,", ";;"} {
					if strings.Contains(text, broken) {
						t.Errorf("%s has %q left from a dropped clause: %q", key, broken, text)
					}
				}
				if spaceBeforeStop.MatchString(text) {
					t.Errorf("%s has a space before a sentence's period: %q", key, text)
				}
				if trimmed := strings.TrimRight(text, ".!?"); strings.HasSuffix(trimmed, " and") || strings.HasSuffix(trimmed, " or") || strings.HasSuffix(trimmed, ",") {
					t.Errorf("%s ends with a dangling conjunction or comma: %q", key, text)
				}
				for _, name := range AllToolNames {
					if strings.Contains(name, "_") && !slices.Contains(enabled, name) && namesTool(text, name) {
						t.Errorf("%s names %s, which is not enabled: %q", key, name, text)
					}
				}
			}
			for _, st := range served {
				desc := strings.TrimSuffix(st.Tool.Description, " "+pageContentNotice)
				if n := countSentences(desc); n < 2 || n > 4 || strings.TrimRight(desc, ".!?") == desc {
					t.Errorf("%s description is %d sentences, want two to four: %q", st.Tool.Name, n, desc)
				}
			}
		})
	}

	t.Run("single-word names", func(t *testing.T) {
		texts := descriptionTexts(servedTools(minTools(t)))
		for _, tc := range []struct{ key, tool string }{
			{"navigate", "reload"},
			{"get_links", "click"},
		} {
			text, ok := texts[tc.key]
			if !ok {
				t.Fatalf("%s is not served under min-tools", tc.key)
			}
			if namesTool(text, tc.tool) {
				t.Errorf("%s names %s, which min-tools does not serve: %q", tc.key, tc.tool, text)
			}
		}
	})
}

// blockingTool is a stub tool handler for the call limit tests. Each call
// reports on started, then waits for a value on release or for its context
// to end; ran counts the calls that reached it.
type blockingTool struct {
	started chan struct{}
	release chan struct{}
	ran     atomic.Int64
}

func newBlockingTool() *blockingTool {
	return &blockingTool{started: make(chan struct{}, 100), release: make(chan struct{}, 100)}
}

func (b *blockingTool) handle(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	b.ran.Add(1)
	b.started <- struct{}{}
	select {
	case <-b.release:
		return mcp.NewToolResultText("done"), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestCallLimit checks the call limit Registry wraps every handler with: a
// call over a principal's share or over the server-wide limit is refused at
// once without running the handler, another principal still runs, and a slot
// is given back however the handler ends.
func TestCallLimit(t *testing.T) {
	alice := auth.WithPrincipal(context.Background(), auth.Principal{Issuer: "https://idp.example", Subject: "alice"})
	bob := auth.WithPrincipal(context.Background(), auth.Principal{Issuer: "https://idp.example", Subject: "bob"})

	const shareText = "[-32603] Call limit reached: you have your limit of tools.maxConcurrentCallsPerPrincipal (2) tool calls in flight. Wait for one to finish, then retry."
	const totalText = "[-32603] Call limit reached: the server-wide limit of tools.maxConcurrentCalls (3) tool calls is in flight. Retry shortly; the calls may belong to other clients."

	// wrapped returns handler wrapped as Registry wraps it.
	wrapped := func(c *callLimiter, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return withTimeoutCheck(c.wrap(handler))
	}
	request := func(args map[string]any) mcp.CallToolRequest {
		return mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "wait_for", Arguments: args}}
	}
	// hold starts a call in the background and waits until its handler runs.
	hold := func(t *testing.T, ctx context.Context, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), b *blockingTool) chan *mcp.CallToolResult {
		t.Helper()
		done := make(chan *mcp.CallToolResult, 1)
		go func() {
			r, _ := handler(ctx, request(nil))
			done <- r
		}()
		select {
		case <-b.started:
		case <-time.After(5 * time.Second):
			t.Fatal("held call did not reach its handler")
		}
		return done
	}
	wantRefused := func(t *testing.T, r *mcp.CallToolResult, err error, want string) {
		t.Helper()
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		if got := extractTextContent(r.Content); !r.IsError || got != want {
			t.Fatalf("result = %q (error %v), want %q", got, r.IsError, want)
		}
	}
	wantDone := func(t *testing.T, done chan *mcp.CallToolResult) {
		t.Helper()
		select {
		case r := <-done:
			if r == nil || r.IsError {
				t.Fatalf("held call result = %+v, want done", r)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("held call did not return")
		}
	}

	t.Run("over the share", func(t *testing.T) {
		c := newCallLimiter(&CallLimits{Total: 10, PerPrincipal: 2})
		b := newBlockingTool()
		h := wrapped(c, b.handle)
		d1 := hold(t, alice, h, b)
		d2 := hold(t, alice, h, b)
		r, err := h(alice, request(nil))
		wantRefused(t, r, err, shareText)
		if n := b.ran.Load(); n != 2 {
			t.Errorf("handler ran %d times, want 2: the refused call must not run it", n)
		}
		b.release <- struct{}{}
		b.release <- struct{}{}
		wantDone(t, d1)
		wantDone(t, d2)
	})

	t.Run("another principal is not refused", func(t *testing.T) {
		// Two tools behind one limiter, so each principal's calls can be
		// released on their own.
		c := newCallLimiter(&CallLimits{Total: 10, PerPrincipal: 2})
		aliceTool, bobTool := newBlockingTool(), newBlockingTool()
		hAlice, hBob := wrapped(c, aliceTool.handle), wrapped(c, bobTool.handle)
		d1 := hold(t, alice, hAlice, aliceTool)
		d2 := hold(t, alice, hAlice, aliceTool)
		dBob := hold(t, bob, hBob, bobTool)

		aliceTool.release <- struct{}{}
		var rest chan *mcp.CallToolResult
		select {
		case r := <-d1:
			if r == nil || r.IsError {
				t.Fatalf("alice's call result = %+v, want done", r)
			}
			rest = d2
		case r := <-d2:
			if r == nil || r.IsError {
				t.Fatalf("alice's call result = %+v, want done", r)
			}
			rest = d1
		case <-time.After(5 * time.Second):
			t.Fatal("alice's released call did not return")
		}
		d3 := hold(t, alice, hAlice, aliceTool)

		aliceTool.release <- struct{}{}
		aliceTool.release <- struct{}{}
		bobTool.release <- struct{}{}
		wantDone(t, rest)
		wantDone(t, d3)
		wantDone(t, dBob)
	})

	t.Run("server-wide", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			share int
		}{{"no share", 0}, {"with a share", 2}} {
			t.Run(tc.name, func(t *testing.T) {
				c := newCallLimiter(&CallLimits{Total: 3, PerPrincipal: tc.share})
				b := newBlockingTool()
				h := wrapped(c, b.handle)
				carol := auth.WithPrincipal(context.Background(), auth.Principal{Issuer: "https://idp.example", Subject: "carol"})
				var held []chan *mcp.CallToolResult
				held = append(held, hold(t, alice, h, b), hold(t, bob, h, b), hold(t, context.Background(), h, b))
				for _, ctx := range []context.Context{alice, carol, context.Background()} {
					r, err := h(ctx, request(nil))
					wantRefused(t, r, err, totalText)
				}
				if n := b.ran.Load(); n != 3 {
					t.Errorf("handler ran %d times, want 3", n)
				}
				// carol, refused by the total, holds no share.
				if total, n, _ := c.slots.counts(principalOf(carol)); total != 3 || n != 0 {
					t.Errorf("after the refusals: total %d, carol %d; want 3 and 0", total, n)
				}
				for range held {
					b.release <- struct{}{}
				}
				for _, d := range held {
					wantDone(t, d)
				}
				if total, _, entries := c.slots.counts(principalOf(carol)); total != 0 || entries != 0 {
					t.Errorf("after every call: total %d, entries %d; want 0 and 0", total, entries)
				}
			})
		}
	})

	t.Run("released on every exit", func(t *testing.T) {
		c := newCallLimiter(&CallLimits{Total: 1, PerPrincipal: 1})
		var mode atomic.Value
		h := wrapped(c, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			switch mode.Load() {
			case "error":
				return nil, stderrors.New("handler failed")
			case "cancelled":
				<-ctx.Done()
				return nil, ctx.Err()
			case "panic":
				panic("handler panicked")
			}
			return mcp.NewToolResultText("ok"), nil
		})
		// call runs one call, recovering a panic the handler raises.
		call := func(ctx context.Context, args map[string]any) (r *mcp.CallToolResult, err error) {
			defer func() {
				if v := recover(); v != nil {
					err = fmt.Errorf("panic: %v", v)
				}
			}()
			return h(ctx, request(args))
		}
		wantFree := func(t *testing.T) {
			t.Helper()
			mode.Store("ok")
			r, err := call(alice, nil)
			if err != nil || r.IsError {
				t.Fatalf("next call = %+v, %v; want it admitted", r, err)
			}
		}

		mode.Store("error")
		if _, err := call(alice, nil); err == nil {
			t.Fatal("want the handler's error")
		}
		wantFree(t)

		mode.Store("cancelled")
		ctx, cancel := context.WithCancel(alice)
		cancel()
		if _, err := call(ctx, nil); !stderrors.Is(err, context.Canceled) {
			t.Fatalf("cancelled call error = %v, want context.Canceled", err)
		}
		wantFree(t)

		mode.Store("panic")
		if _, err := call(alice, nil); err == nil || !strings.Contains(err.Error(), "panic") {
			t.Fatalf("panicking call error = %v, want the recovered panic", err)
		}
		wantFree(t)
	})

	t.Run("through Registry", func(t *testing.T) {
		// tab_list on sess-hold holds the only call slot, parked in
		// GetSession, while other tools are called.
		entered := make(chan struct{}, 1)
		unblock := make(chan struct{})
		mgr := &mockSessionManager{getSessionFunc: func(id string) (*session.BrowserSession, bool) {
			if id == "sess-hold" {
				entered <- struct{}{}
				<-unblock
			}
			return nil, false
		}}
		handlers := map[string]func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error){}
		for _, st := range Registry(mgr, DefaultTimeoutConfig(), DefaultResponseConfig(), nil, true, nil, nil, &CallLimits{Total: 1}, nil) {
			handlers[st.Tool.Name] = st.Handler
		}
		// callTool returns a handler error as error text, so it can run off
		// the test goroutine.
		callTool := func(name string, args map[string]any) (string, bool) {
			r, err := handlers[name](context.Background(), mcp.CallToolRequest{Params: mcp.CallToolParams{Name: name, Arguments: args}})
			if err != nil {
				return "handler error: " + err.Error(), true
			}
			return extractTextContent(r.Content), r.IsError
		}
		held := make(chan string, 1)
		go func() {
			text, _ := callTool("tab_list", map[string]any{"sessionId": "sess-hold"})
			held <- text
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("tab_list did not reach GetSession")
		}

		// One limiter serves every tool: another tool is refused.
		const oneText = "[-32603] Call limit reached: the server-wide limit of tools.maxConcurrentCalls (1) tool calls is in flight. Retry shortly; the calls may belong to other clients."
		if text, isErr := callTool("click", map[string]any{"sessionId": "sess-other", "selector": "#x"}); !isErr || text != oneText {
			t.Fatalf("click while the slot is held = %q (error %v), want %q", text, isErr, oneText)
		}
		// The timeout check is outside the call limit: with the only slot
		// held, a bad timeout still gets [-32602], not the refusal.
		if text, isErr := callTool("get_html", map[string]any{"sessionId": "sess-other", "timeout": float64(0)}); !isErr || !strings.HasPrefix(text, "[-32602]") {
			t.Fatalf("timeout 0 while the slot is held = %q (error %v), want [-32602]", text, isErr)
		}

		close(unblock)
		select {
		case text := <-held:
			if strings.Contains(text, "Call limit reached") {
				t.Fatalf("held tab_list = %q, want it admitted", text)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("held tab_list did not return")
		}
		// The slot is free again.
		if text, _ := callTool("click", map[string]any{"sessionId": "sess-other", "selector": "#x"}); strings.Contains(text, "Call limit reached") {
			t.Fatalf("click after the slot was freed = %q, want it admitted", text)
		}
	})

	t.Run("warning is rate limited", func(t *testing.T) {
		var mu sync.Mutex
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&lockedWriter{mu: &mu, w: &logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		c := newCallLimiter(&CallLimits{Total: 2, PerPrincipal: 1})
		c.warner.logger = logger
		c.warner.now = func() time.Time { return now }
		b := newBlockingTool()
		h := wrapped(c, b.handle)
		dAlice := hold(t, alice, h, b)
		dBob := hold(t, bob, h, b)
		carol := auth.WithPrincipal(context.Background(), auth.Principal{Issuer: "https://idp.example", Subject: "carol"})

		// 50 refusals in 9.8 seconds: 25 by alice's share, 25 by the total.
		for i := range 50 {
			ctx := alice
			if i%2 == 1 {
				ctx = carol
			}
			if r, _ := h(ctx, request(nil)); !r.IsError {
				t.Fatalf("call %d was admitted", i)
			}
			now = now.Add(200 * time.Millisecond)
		}
		mu.Lock()
		out := logs.String()
		mu.Unlock()
		warnings := 0
		for line := range strings.Lines(out) {
			if strings.Contains(line, "level=WARN") {
				warnings++
			}
		}
		if warnings != 2 {
			t.Errorf("warnings = %d, want one per limit (2):\n%s", warnings, out)
		}
		if n := strings.Count(out, "level=DEBUG"); n != 50 {
			t.Errorf("debug lines = %d, want one per refusal (50)", n)
		}
		for _, want := range []string{
			"limit=tools.maxConcurrentCallsPerPrincipal value=1 refused=1 ownerIssuer=https://idp.example ownerSubject=alice",
			"limit=tools.maxConcurrentCalls value=2 refused=1 ownerIssuer=https://idp.example ownerSubject=carol",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("logs lack %q:\n%s", want, out)
			}
		}

		// Past 10 seconds, the next refusal warns with the count since the
		// last warning.
		now = now.Add(time.Second)
		h(alice, request(nil))
		mu.Lock()
		out = logs.String()
		mu.Unlock()
		if want := "limit=tools.maxConcurrentCallsPerPrincipal value=1 refused=25"; !strings.Contains(out, want) {
			t.Errorf("logs lack %q:\n%s", want, out)
		}

		b.release <- struct{}{}
		b.release <- struct{}{}
		wantDone(t, dAlice)
		wantDone(t, dBob)
	})
}

// lockedWriter serializes writes to w.
type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// TestRegistryRecoversPanic checks that a panic in a handler, or in a wrapper
// inside the recovery, returns the fixed [-32603] result without the panic
// value, logs it once with the tool, the value, and the stack, and frees the
// call slot it held.
func TestRegistryRecoversPanic(t *testing.T) {
	const secret = "page says: Balance $5,000,000"
	var logs syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	defer slog.SetDefault(prev)

	panicking := func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) { panic(secret) }
	fine := func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("ok"), nil
	}
	panickingWrapper := func(server.ToolHandlerFunc) server.ToolHandlerFunc { return panicking }

	calls := newCallLimiter(&CallLimits{Total: 1})
	for _, tc := range []struct {
		name    string
		handler server.ToolHandlerFunc
	}{
		{"handler", wrapHandler("extract_text", panicking, withTimeoutCheck, calls.wrap)},
		{"wrapper inside the recovery", wrapHandler("extract_text", fine, panickingWrapper, withTimeoutCheck, calls.wrap)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			result, err := tc.handler(context.Background(), mcp.CallToolRequest{})
			if err != nil {
				t.Fatalf("handler error = %v, want a tool result", err)
			}
			text := extractTextContent(result.Content)
			if !result.IsError || text != panicResultText {
				t.Errorf("result = %q (isError %v), want %q", text, result.IsError, panicResultText)
			}
			if strings.Contains(text, secret) {
				t.Errorf("result quotes the panic value: %q", text)
			}
			var entries []map[string]any
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("log line %q: %v", line, err)
				}
				entries = append(entries, entry)
			}
			if len(entries) != 1 {
				t.Fatalf("logged %d entries, want one: %s", len(entries), logs.String())
			}
			if e := entries[0]; e["tool"] != "extract_text" || e["panic"] != secret || !strings.Contains(fmt.Sprint(e["stack"]), "TestRegistryRecoversPanic") {
				t.Errorf("log entry = %v, want tool, panic, and stack", e)
			}
		})
	}

	// The handler's panic unwound through the call limit, so its slot is free.
	result, err := wrapHandler("extract_text", fine, withTimeoutCheck, calls.wrap)(context.Background(), mcp.CallToolRequest{})
	if err != nil || result.IsError {
		t.Errorf("call after the panics = %v, %v, want success: the panic kept its call slot", extractTextContent(result.Content), err)
	}

	t.Run("Registry wraps session_close", func(t *testing.T) {
		// Registry wraps every handler in one loop, so one tool shows the
		// wiring. A nil manager makes session_close panic on its first use of
		// it; the recovery turns that into the fixed result.
		for _, st := range Registry(nil, nil, nil, nil, true, nil, nil, nil, nil) {
			if st.Tool.Name != "session_close" {
				continue
			}
			req := mcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"sessionId": "sess-x"}
			result, err := st.Handler(context.Background(), req)
			if err != nil || !result.IsError || extractTextContent(result.Content) != panicResultText {
				t.Errorf("session_close with a nil manager = %v, %v, want %q", result, err, panicResultText)
			}
		}
	})
}

// syncBuffer is a bytes.Buffer safe for the concurrent writes of a logger.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}
