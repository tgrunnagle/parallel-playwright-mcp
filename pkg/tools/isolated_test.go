package tools

import (
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/mxschmitt/playwright-go"
	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// textLocator is a locator whose TextContent returns text and err at once and
// records the selector and timeout it was reached with.
type textLocator struct {
	mockLocator
	text     string
	err      error
	selector string
	timeout  *float64
}

func (l *textLocator) Locator(selectorOrLocator any, _ ...playwright.LocatorLocatorOptions) playwright.Locator {
	l.selector, _ = selectorOrLocator.(string)
	return l
}

func (l *textLocator) TextContent(options ...playwright.LocatorTextContentOptions) (string, error) {
	if len(options) > 0 {
		l.timeout = options[0].Timeout
	}
	return l.text, l.err
}

// TestIsolatedRead covers readIsolated's selector, its timeout, and how it
// maps each outcome to an error.
func TestIsolatedRead(t *testing.T) {
	t.Run("selector carries the script and arguments as base64url JSON", func(t *testing.T) {
		loc := &textLocator{text: `{"value":"=ok"}`}
		var out string
		args := map[string]any{"filter": `a >> b "c"`, "cap": 7}
		if err := readIsolated(onLocator(loc), scriptLinks, args, playwright.Float(1234), "listing links", &out); err != nil || out != "=ok" {
			t.Fatalf("readIsolated = %q, %v", out, err)
		}
		body, ok := strings.CutPrefix(loc.selector, readEngineName+"=")
		if !ok {
			t.Fatalf("selector = %q, want the read engine", loc.selector)
		}
		if strings.ContainsAny(body, `>"'= `) {
			t.Errorf("selector body %q holds selector syntax", body)
		}
		raw, err := base64.RawURLEncoding.DecodeString(body)
		if err != nil {
			t.Fatal(err)
		}
		var req struct {
			Script string         `json:"script"`
			Args   map[string]any `json:"args"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || req.Script != scriptLinks || req.Args["filter"] != `a >> b "c"` || req.Args["cap"] != float64(7) {
			t.Errorf("body = %s, %v", raw, err)
		}
		if loc.timeout == nil || *loc.timeout != 1234 {
			t.Errorf("timeout = %v, want 1234", loc.timeout)
		}
	})

	t.Run("a timeout is [-32003] and starts no goroutine", func(t *testing.T) {
		loc := &textLocator{err: fmt.Errorf("%w: Timeout 50ms exceeded.", playwright.ErrTimeout)}
		before := runtime.NumGoroutine()
		var out string
		err := readIsolated(onLocator(loc), scriptMarkdown, 10, playwright.Float(50), "reading the page", &out)
		if after := runtime.NumGoroutine(); after > before {
			t.Errorf("goroutines went from %d to %d", before, after)
		}
		var timeoutErr *errors.TimeoutError
		if !stderrors.As(err, &timeoutErr) {
			t.Fatalf("err = %v, want a *errors.TimeoutError", err)
		}
		if text := errorResultText(err); !strings.HasPrefix(text, "[-32003]") || !strings.Contains(text, "reading the page") {
			t.Errorf("result = %q, want [-32003] naming the operation", text)
		}
		if text := extractTextContent(readErrorResult(err, "Failed to extract text").Content); !strings.HasPrefix(text, "[-32003]") {
			t.Errorf("readErrorResult = %q, want [-32003]", text)
		}
	})

	for _, tc := range []struct {
		name, text string
		err        error
		want       string
	}{
		{"a failed call", "", stderrors.New("target closed"), "target closed"},
		{"a script error", `{"error":"TypeError: boom"}`, nil, "the read script failed: TypeError: boom"},
		{"an unknown script", `{"error":"unknown read script"}`, nil, "unknown read script"},
		{"text that is not JSON", "Balance: $5", nil, "not JSON"},
		{"no value", `{}`, nil, "returned no value"},
		{"a value of the wrong type", `{"value":42}`, nil, "unexpected result"},
	} {
		t.Run(tc.name+" is [-32603]", func(t *testing.T) {
			var out string
			err := readIsolated(onLocator(&textLocator{text: tc.text, err: tc.err}), scriptMarkdown, 10, nil, "reading the page", &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
			if text := errorResultText(err); !strings.HasPrefix(text, "[-32603]") {
				t.Errorf("result = %q, want [-32603]", text)
			}
		})
	}
}

// TestReadEngineScripts checks the engine holds every read script by name,
// in a stable order, and never evaluates its body.
func TestReadEngineScripts(t *testing.T) {
	src := readEngineJS()
	if src != readEngineJS() {
		t.Error("the engine's source differs between builds")
	}
	for name, script := range readScripts() {
		if !strings.Contains(src, fmt.Sprintf("scripts[%q] = %s;", name, script)) {
			t.Errorf("the engine does not hold %s", name)
		}
	}
	for _, banned := range []string{"eval(", "Function(", "import("} {
		if strings.Contains(src, banned) {
			t.Errorf("the engine's source contains %q", banned)
		}
	}
	if !strings.Contains(describeMatchJS, ".substring(0, "+strconv.Itoa(maxMatchReadChars)+")") {
		t.Errorf("describeMatchJS does not cut to maxMatchReadChars (%d)", maxMatchReadChars)
	}
	if !strings.Contains(src, ".slice(0, "+strconv.Itoa(maxThrownChars)+")") {
		t.Errorf("the engine does not cut an error's text to maxThrownChars (%d)", maxThrownChars)
	}
	if e := ReadEngine(); e.Name != readEngineName || e.Script != src {
		t.Errorf("ReadEngine() = %q, want the read engine", e.Name)
	}
	if !strings.Contains(src, "Object.prototype.hasOwnProperty.call(scripts, name)") || !strings.Contains(src, "Object.create(null)") {
		t.Error("the engine must look scripts up as own properties of a prototype-less object")
	}
}

// pageWorldScripts are the scripts allowed to run in the page's world:
// evaluate's, whose expression must see the page's globals; the scroll
// scripts and pdfExtractJS, which are asynchronous; and the document marks,
// which a page can forge only to harm its own read.
var pageWorldScripts = map[string]bool{
	"evaluateJS":         true,
	"scrollHeightScript": true,
	"scrollPageScript":   true,
	"scrollSettleScript": true,
	"pdfExtractJS":       true,
	"markDocumentJS":     true,
	"documentArrivedJS":  true,
}

// pageWorldWrappers are the functions that pass their script parameter on to
// Evaluate, by the index of that parameter.
var pageWorldWrappers = map[string]int{
	"evaluateWithContext": 2,
	"evaluateScroll":      2,
}

// TestServerScriptsRunIsolated scans the package's non-test source and
// checks every Evaluate, EvaluateAll, and EvaluateHandle call runs a script
// on the page-world allowlist, directly or through a wrapper.
func TestServerScriptsRunIsolated(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	calls := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			var params map[string]bool
			if ok {
				params = map[string]bool{}
				if idx, wrapper := pageWorldWrappers[fn.Name.Name]; wrapper {
					i := 0
					for _, field := range fn.Type.Params.List {
						for _, n := range field.Names {
							if i == idx {
								params[n.Name] = true
							}
							i++
						}
					}
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				argIndex := -1
				switch fun := call.Fun.(type) {
				case *ast.SelectorExpr:
					switch fun.Sel.Name {
					case "Evaluate", "EvaluateAll", "EvaluateHandle":
						argIndex = 0
					}
				case *ast.Ident:
					if idx, wrapper := pageWorldWrappers[fun.Name]; wrapper {
						argIndex = idx
					}
				}
				if argIndex < 0 {
					return true
				}
				calls++
				pos := fset.Position(call.Pos())
				if argIndex >= len(call.Args) {
					t.Errorf("%s: call with no script", pos)
					return true
				}
				ident, ok := call.Args[argIndex].(*ast.Ident)
				switch {
				case !ok:
					t.Errorf("%s: runs a script that is not a named constant in the page's world", pos)
				case pageWorldScripts[ident.Name], params[ident.Name]:
				default:
					t.Errorf("%s: runs %s in the page's world; read the page with readIsolated, or add the script to the allowlist", pos, ident.Name)
				}
				return true
			})
		}
	}
	if calls == 0 {
		t.Fatal("found no Evaluate calls; the scan is broken")
	}
}

// TestReadMockEngine checks the unit tests' read engine mock decodes what
// readSelector writes.
func TestReadMockEngine(t *testing.T) {
	script, args, ok := parseReadSelector(readSelector(scriptElementHTML, map[string]any{"cap": 5, "outer": true}))
	if !ok || script != scriptElementHTML {
		t.Fatalf("parseReadSelector = %q, %v", script, ok)
	}
	if raw, _ := json.Marshal(args); string(raw) != `{"cap":5,"outer":true}` {
		t.Errorf("args = %s", raw)
	}
	if m, _ := args.(map[string]any); m["cap"] != 5 {
		t.Errorf("cap = %T, want an int", m["cap"])
	}
}
