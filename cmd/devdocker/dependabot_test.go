package main

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type dependabotConfig struct {
	Version int                `yaml:"version"`
	Updates []dependabotUpdate `yaml:"updates"`
}

type dependabotUpdate struct {
	Ecosystem string `yaml:"package-ecosystem"`
	Directory string `yaml:"directory"`
	Schedule  struct {
		Interval string `yaml:"interval"`
	} `yaml:"schedule"`
	Labels *[]string           `yaml:"labels"`
	Groups any                 `yaml:"groups"`
	Ignore []dependabotIgnored `yaml:"ignore"`
}

type dependabotIgnored struct {
	DependencyName string   `yaml:"dependency-name"`
	UpdateTypes    []string `yaml:"update-types"`
	Versions       []string `yaml:"versions"`
}

// wantDockerIgnores is the docker entry's whole ignore list: the Go version
// follows go.mod and the Ubuntu release follows Playwright's supported list,
// so only their digest and patch updates come from Dependabot.
var wantDockerIgnores = map[string][]string{
	"golang": {"version-update:semver-major", "version-update:semver-minor"},
	"ubuntu": {"version-update:semver-major", "version-update:semver-minor"},
}

func parseDependabotConfig(data []byte) (dependabotConfig, error) {
	var cfg dependabotConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("parse: %w", err)
	}
	return cfg, nil
}

// dockerIgnoreProblems compares an ignore list with wantDockerIgnores.
func dockerIgnoreProblems(ignore []dependabotIgnored) []string {
	var problems []string
	seen := map[string]bool{}
	for _, ig := range ignore {
		want, ok := wantDockerIgnores[ig.DependencyName]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("docker: unexpected ignore for %q", ig.DependencyName))
			continue
		case seen[ig.DependencyName]:
			problems = append(problems, fmt.Sprintf("docker: %q ignored twice", ig.DependencyName))
			continue
		}
		seen[ig.DependencyName] = true
		got := slices.Sorted(slices.Values(ig.UpdateTypes))
		if !slices.Equal(got, want) {
			problems = append(problems, fmt.Sprintf("docker: %q ignores update types %v, want %v", ig.DependencyName, got, want))
		}
		if len(ig.Versions) > 0 {
			problems = append(problems, fmt.Sprintf("docker: %q ignores versions %v, want none", ig.DependencyName, ig.Versions))
		}
	}
	for name := range wantDockerIgnores {
		if !seen[name] {
			problems = append(problems, fmt.Sprintf("docker: no ignore for %q", name))
		}
	}
	return problems
}

// dependabotProblems returns every way data departs from the agreed shape:
// version 2 and exactly one weekly gomod, docker and github-actions entry for
// directory /, each with an empty labels list and no groups, and ignores only
// on the docker entry.
func dependabotProblems(data []byte) []string {
	cfg, err := parseDependabotConfig(data)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	if cfg.Version != 2 {
		problems = append(problems, fmt.Sprintf("version = %d, want 2", cfg.Version))
	}
	want := []string{"docker", "github-actions", "gomod"}
	var got []string
	for _, u := range cfg.Updates {
		got = append(got, u.Ecosystem)
		if u.Directory != "/" {
			problems = append(problems, fmt.Sprintf("%s: directory = %q, want /", u.Ecosystem, u.Directory))
		}
		if u.Schedule.Interval != "weekly" {
			problems = append(problems, fmt.Sprintf("%s: interval = %q, want weekly", u.Ecosystem, u.Schedule.Interval))
		}
		if u.Labels == nil || len(*u.Labels) > 0 {
			problems = append(problems, fmt.Sprintf("%s: labels must be an empty list, so Dependabot adds none", u.Ecosystem))
		}
		if u.Groups != nil {
			problems = append(problems, fmt.Sprintf("%s: has groups; each module must be its own pull request", u.Ecosystem))
		}
		if u.Ecosystem == "docker" {
			problems = append(problems, dockerIgnoreProblems(u.Ignore)...)
		} else if len(u.Ignore) > 0 {
			problems = append(problems, fmt.Sprintf("%s: has ignores, want none", u.Ecosystem))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		problems = append(problems, fmt.Sprintf("ecosystems = %v, want exactly %v", got, want))
	}
	return problems
}

func TestDependabotConfig(t *testing.T) {
	data, err := os.ReadFile("../../.github/dependabot.yml")
	if err != nil {
		t.Fatalf("read .github/dependabot.yml: %v", err)
	}

	t.Run("repository file", func(t *testing.T) {
		for _, p := range dependabotProblems(data) {
			t.Error(p)
		}
	})

	t.Run("docker ignores", func(t *testing.T) {
		cfg, err := parseDependabotConfig(data)
		if err != nil {
			t.Fatal(err)
		}
		var docker *dependabotUpdate
		for i := range cfg.Updates {
			if cfg.Updates[i].Ecosystem == "docker" {
				docker = &cfg.Updates[i]
			}
		}
		if docker == nil {
			t.Fatal("no docker entry")
		}
		for _, p := range dockerIgnoreProblems(docker.Ignore) {
			t.Error(p)
		}
	})

	// A malformed file must fail the check, so task check catches it before
	// merge rather than Dependabot's page after it.
	valid := strings.ReplaceAll(string(data), "\r\n", "\n") // a Windows checkout may have CRLF
	malformed := []struct {
		name string
		file string
	}{
		{"does not parse", "version: 2\nupdates:\n  - package-ecosystem: gomod\n   directory: /\n"},
		{"not a mapping", "- version: 2\n"},
		{"unknown key", strings.Replace(valid, "    labels: []", "    lables: []", 1)},
		{"version 1", strings.Replace(valid, "version: 2", "version: 1", 1)},
		{"daily interval", strings.Replace(valid, "interval: weekly", "interval: daily", 1)},
		{"another directory", strings.Replace(valid, "directory: /", "directory: /docs", 1)},
		{"labels missing", strings.Replace(valid, "    labels: []\n", "", 1)},
		{"a label", strings.Replace(valid, "    labels: []", "    labels: [dependencies]", 1)},
		{"groups", strings.Replace(valid, "    labels: []", "    labels: []\n    groups:\n      all:\n        patterns: [\"*\"]", 1)},
		{"ecosystem missing", strings.Replace(valid, "package-ecosystem: github-actions", "package-ecosystem: npm", 1)},
		{"ecosystem twice", valid + "  - package-ecosystem: gomod\n    directory: /\n    schedule:\n      interval: weekly\n    labels: []\n"},
		{"docker ignores patch", strings.Replace(valid, "update-types: [version-update:semver-minor, version-update:semver-major]", "update-types: [version-update:semver-patch]", 1)},
		{"docker ignores another image", strings.Replace(valid, "dependency-name: ubuntu", "dependency-name: debian", 1)},
		{"docker ignores a version range", strings.Replace(valid, "      - dependency-name: golang\n", "      - dependency-name: golang\n        versions: [\">= 2\"]\n", 1)},
		{"gomod ignores", strings.Replace(valid, "  - package-ecosystem: gomod\n", "  - package-ecosystem: gomod\n    ignore:\n      - dependency-name: \"*\"\n", 1)},
	}
	for _, tt := range malformed {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			if tt.file == valid {
				t.Fatal("the mutation did not apply; the repository file changed shape")
			}
			if problems := dependabotProblems([]byte(tt.file)); len(problems) == 0 {
				t.Error("dependabotProblems found nothing wrong")
			}
		})
	}
}
