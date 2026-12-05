package tools

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"
	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// registeredTools returns the tools the server registers. Handlers are built
// without dependencies; the tests only read the definitions.
func registeredTools() []string {
	var names []string
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil) {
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
		"get_console_logs":          readOnlyLocal,
		"get_network_logs":          readOnlyLocal,
		"session_list":              readOnlyLocal,
		"tab_list":                  readOnlyLocal,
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
		"tab_switch":                {idempotent: true},
		"tab_close":                 {destructive: true, idempotent: true},
		"click":                     pageAction,
		"type":                      pageAction,
		"fill":                      pageAction,
		"select_option":             pageAction,
		"press_key":                 pageAction,
		"session_close":             {destructive: true, idempotent: true},
		"session_save_profile":      {destructive: true, idempotent: true},
		"evaluate":                  pageAction,
	}

	tools := Registry(nil, nil, nil, nil, true, nil, nil)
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
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil) {
		t.Run(st.Tool.Name, func(t *testing.T) {
			desc := st.Tool.Description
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
		"get_console_logs":     {"[-32001]", "[-32602]"},
		"get_network_logs":     {"[-32001]", "[-32602]"},
		"evaluate":             {"[-32602]", "[-32603]", "[-32003]"},
		"session_create":       {"[-32602]", "[-32603]", "[-32003]"},
		"session_close":        {"[-32001]"},
		"session_save_profile": {"[-32001]", "[-32602]", "[-32603]"},
		"screenshot":           {"[-32001]", "[-32602]", "[-32002]", "[-32003]", "[-32603]"},
		// The page readers name the PDF refusal and the page fields they report.
		"get_html":               {"[-32004]", "httpStatus", "suspectedBlock"},
		"get_accessibility_tree": {"[-32004]", "httpStatus", "suspectedBlock"},
		"query_selector":         {"httpStatus", "suspectedBlock"},
	}
	descriptions := map[string]string{}
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil) {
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
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil) {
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
	got := descriptionTexts(Registry(nil, nil, nil, nil, true, nil, nil))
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
	for _, st := range Registry(nil, nil, nil, nil, true, nil, nil) {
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
				desc := st.Tool.Description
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
