package tools

import (
	"strings"
	"testing"

	mcperrors "github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

func TestJoinList(t *testing.T) {
	for _, tc := range []struct {
		items []string
		want  string
	}{
		{nil, ""},
		{[]string{"a"}, "a"},
		{[]string{"a", "b"}, "a or b"},
		{[]string{"a", "b", "c"}, "a, b, or c"},
	} {
		if got := joinList("or", tc.items); got != tc.want {
			t.Errorf("joinList(%q) = %q, want %q", tc.items, got, tc.want)
		}
	}
}

func TestDescriptionHelpers(t *testing.T) {
	mcperrors.SetEnabledTools([]string{"go_back", "reload", "navigate"})
	t.Cleanup(func() { mcperrors.SetEnabledTools(nil) })

	for _, tc := range []struct {
		name, got, want string
	}{
		{"toolList keeps enabled names", toolList("or", "go_back", "go_forward", "reload"), "go_back or reload"},
		{"toolList with none enabled", toolList("or", "click", "hover"), ""},
		{"workflowList with all enabled", workflowList("and", "navigate", "reload"), "navigate and reload"},
		{"workflowList with one left out", workflowList("and", "navigate", "extract_text"), ""},
		{"agreeingToolList plural", agreeingToolList("and", "read", "reads", "go_back", "reload"), "go_back and reload read"},
		{"agreeingToolList singular", agreeingToolList("and", "read", "reads", "go_back", "go_forward"), "go_back reads"},
		{"agreeingToolList with none enabled", agreeingToolList("and", "read", "reads", "click"), ""},
		{"joinClauses skips empty parts", joinClauses(", or ", "", "a", "", "b"), "a, or b"},
		{"joinClauses with all empty", joinClauses(", or ", "", ""), ""},
		{"wrapClause", wrapClause("Use ", "x", ". "), "Use x. "},
		{"wrapClause with empty clause", wrapClause("Use ", "", ". "), ""},
		{"toolClauseOr enabled", toolClauseOr("navigate", "yes", "no"), "yes"},
		{"toolClauseOr disabled", toolClauseOr("click", "yes", "no"), "no"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

// TestReducedDescriptionsStayTrue checks reduced forms whose wording the name
// and sentence checks cannot judge: advice that needs several tools together
// is left out when any of them is not served, and reload alone is not offered
// as a way to move through history.
func TestReducedDescriptionsStayTrue(t *testing.T) {
	t.Cleanup(func() { mcperrors.SetEnabledTools(nil) })

	for _, tc := range []struct {
		enabled []string
		tool    string
		absent  string
	}{
		{[]string{"navigate", "reload"}, "navigate", "reload"},
		{[]string{"navigate", "reload"}, "navigate", "move through history"},
		{[]string{"navigate_and_extract_text", "extract_text"}, "navigate_and_extract_text", "to interact with a page"},
		{[]string{"navigate_and_extract_text", "session_create", "navigate"}, "navigate_and_extract_text", "to interact with a page"},
		{[]string{"fetch", "navigate"}, "fetch", "to read a rendered web page"},
		{[]string{"fetch", "extract_text"}, "fetch", "to read a rendered web page"},
	} {
		texts := descriptionTexts(servedTools(tc.enabled))
		if strings.Contains(texts[tc.tool], tc.absent) {
			t.Errorf("with %v, %s says %q: %q", tc.enabled, tc.tool, tc.absent, texts[tc.tool])
		}
	}

	all := descriptionTexts(servedTools(AllToolNames))
	for _, tc := range []struct{ tool, want string }{
		{"navigate", "go_back, go_forward, or reload to move through history instead"},
		{"navigate_and_extract_text", "session_create, navigate, and extract_text to interact with a page"},
		{"fetch", "use navigate and extract_text to read a rendered web page"},
	} {
		if !strings.Contains(all[tc.tool], tc.want) {
			t.Errorf("with every tool, %s does not say %q: %q", tc.tool, tc.want, all[tc.tool])
		}
	}
}
