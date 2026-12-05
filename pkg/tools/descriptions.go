package tools

import (
	"strings"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/errors"
)

// Tool and parameter descriptions follow the rule error hints follow: a part
// of a sentence that names another tool is built with errors.ToolClause, or
// with the helpers below, which build on errors.ToolEnabled, so a description
// names only the tools the server serves. The server sets the enabled set
// before it calls Registry, which builds every description.

// enabledTools returns the tools in names that are enabled, in order.
func enabledTools(names ...string) []string {
	var enabled []string
	for _, name := range names {
		if errors.ToolEnabled(name) {
			enabled = append(enabled, name)
		}
	}
	return enabled
}

// joinList joins items as an English list with conj before the last one: "a",
// "a or b", or "a, b, or c". It returns "" for no items.
func joinList(conj string, items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " " + conj + " " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + ", " + conj + " " + items[len(items)-1]
}

// toolList returns the enabled tools in names as an English list joined with
// conj, or "" when none is enabled.
func toolList(conj string, names ...string) string {
	return joinList(conj, enabledTools(names...))
}

// workflowList returns names as an English list joined with conj when every
// one is enabled, or "" otherwise, for advice that needs all of the tools
// together: a list reduced to some of them would recommend a tool that cannot
// do the job alone.
func workflowList(conj string, names ...string) string {
	if len(enabledTools(names...)) != len(names) {
		return ""
	}
	return joinList(conj, names)
}

// agreeingToolList returns the enabled tools in names as an English list
// joined with conj, followed by plural, or by singular when only one tool is
// enabled, so the verb agrees with the list. It returns "" when none is
// enabled.
func agreeingToolList(conj, plural, singular string, names ...string) string {
	enabled := enabledTools(names...)
	verb := plural
	if len(enabled) == 1 {
		verb = singular
	}
	return wrapClause("", joinList(conj, enabled), " "+verb)
}

// joinClauses joins the parts that are not empty with sep.
func joinClauses(sep string, parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, sep)
}

// wrapClause returns prefix + clause + suffix, or "" when clause is empty, so
// a sentence or clause built from tool clauses is left out with them.
func wrapClause(prefix, clause, suffix string) string {
	if clause == "" {
		return ""
	}
	return prefix + clause + suffix
}

// toolClauseOr returns clause when tool is enabled and otherwise instead, for
// a sentence whose wording without the tool differs by more than a left-out
// clause.
func toolClauseOr(tool, clause, otherwise string) string {
	if errors.ToolEnabled(tool) {
		return clause
	}
	return otherwise
}
