package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"text/template"

	"gopkg.in/yaml.v3"
)

// taskfile is the part of Taskfile.yml the docker:up test reads.
type taskfile struct {
	Vars  map[string]string `yaml:"vars"`
	Tasks map[string]struct {
		Cmds []any `yaml:"cmds"`
	} `yaml:"tasks"`
}

// renderDockerUp renders the Taskfile's docker:up command with its default
// variables, overridden by vars, and returns its words. shellQuote stands in
// for Task's own; the test's values need no quoting.
func renderDockerUp(t *testing.T, vars map[string]string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "Taskfile.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var tf taskfile
	if err := yaml.Unmarshal(data, &tf); err != nil {
		t.Fatal(err)
	}
	cmds := tf.Tasks["docker:up"].Cmds
	if len(cmds) != 1 {
		t.Fatalf("docker:up has %d commands, want 1", len(cmds))
	}
	cmd, ok := cmds[0].(string)
	if !ok {
		t.Fatalf("docker:up's command is %T, want a string", cmds[0])
	}
	tmpl, err := template.New("docker:up").Option("missingkey=error").
		Funcs(template.FuncMap{"shellQuote": func(s string) string { return s }}).
		Parse(cmd)
	if err != nil {
		t.Fatal(err)
	}
	values := maps.Clone(tf.Vars)
	values["ROOT_DIR"] = "/work/repo"
	maps.Copy(values, vars)
	var b strings.Builder
	if err := tmpl.Execute(&b, values); err != nil {
		t.Fatal(err)
	}
	return strings.Fields(b.String())
}

func TestTaskfileDockerUpLimits(t *testing.T) {
	limits := map[string]string{"--memory": "MCP_MEMORY", "--cpus": "MCP_CPUS", "--pids-limit": "MCP_PIDS_LIMIT"}

	t.Run("unset limits pass no flag, so up's defaults apply", func(t *testing.T) {
		words := renderDockerUp(t, nil)
		for flag := range limits {
			if slices.Contains(words, flag) {
				t.Errorf("docker:up passes %s with the default variables, want it left to up: %q", flag, words)
			}
		}
	})

	t.Run("a set limit is passed", func(t *testing.T) {
		vars := map[string]string{"MCP_MEMORY": "1g", "MCP_CPUS": "1", "MCP_PIDS_LIMIT": "512"}
		words := renderDockerUp(t, vars)
		for flag, name := range limits {
			i := slices.Index(words, flag)
			if i < 0 || i+1 >= len(words) || words[i+1] != vars[name] {
				t.Errorf("docker:up with %s=%s lacks %s %s: %q", name, vars[name], flag, vars[name], words)
			}
		}
	})
}
