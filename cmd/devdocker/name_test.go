package main

import (
	"fmt"
	"hash/crc32"
	"regexp"
	"testing"
)

var namePattern = regexp.MustCompile(`^playwright-mcp-(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?-)?[0-9a-f]{8}$`)

func TestDeploymentName(t *testing.T) {
	crc := func(s string) string { return fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(s))) }

	tests := []struct {
		name string
		root string
		goos string
		want string
	}{
		{
			name: "spec example",
			root: `C:\work\repo\worktrees\My Feature!`,
			goos: "windows",
			want: "playwright-mcp-my-feature-" + crc(`c:\work\repo\worktrees\my feature!`),
		},
		{
			name: "forward slashes and a trailing separator on Windows clean to one path",
			root: `C:/work/repo/worktrees/My Feature!/`,
			goos: "windows",
			want: "playwright-mcp-my-feature-" + crc(`c:\work\repo\worktrees\my feature!`),
		},
		{
			name: "unix path keeps its case",
			root: "/home/u/src/Parallel-Playwright-MCP",
			goos: "linux",
			want: "playwright-mcp-parallel-playwright-" + crc("/home/u/src/Parallel-Playwright-MCP"),
		},
		{
			name: "cut to 20 characters and trimmed again",
			root: "/w/abcdefghijklmnopqrs--tail",
			goos: "linux",
			want: "playwright-mcp-abcdefghijklmnopqrs-" + crc("/w/abcdefghijklmnopqrs--tail"),
		},
		{
			name: "runs of other characters become one dash",
			root: "/w/__a..b  c__",
			goos: "darwin",
			want: "playwright-mcp-a-b-c-" + crc("/w/__a..b  c__"),
		},
		{
			name: "UNC path keeps its prefix",
			root: `\\Server\Share\Repo`,
			goos: "windows",
			want: "playwright-mcp-repo-" + crc(`\\server\share\repo`),
		},
		{
			name: "drive root has no dir part",
			root: `C:\`,
			goos: "windows",
			want: "playwright-mcp-" + crc(`c:\`),
		},
		{
			name: "bare drive cleans to the drive root",
			root: `C:`,
			goos: "windows",
			want: "playwright-mcp-" + crc(`c:\`),
		},
		{
			name: "a base name with nothing left drops the dir part",
			root: "/w/!!!",
			goos: "linux",
			want: "playwright-mcp-" + crc("/w/!!!"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DeploymentName(tt.root, tt.goos)
			if got != tt.want {
				t.Errorf("DeploymentName(%q, %s) = %q, want %q", tt.root, tt.goos, got, tt.want)
			}
			if !namePattern.MatchString(got) {
				t.Errorf("DeploymentName(%q) = %q is not a valid deployment name", tt.root, got)
			}
		})
	}

	t.Run("one base name in two paths gives two names", func(t *testing.T) {
		a := DeploymentName(`C:\work\repo\worktrees\feature`, "windows")
		b := DeploymentName(`C:\work\other\worktrees\feature`, "windows")
		if a == b {
			t.Errorf("both paths named %q", a)
		}
	})

	t.Run("one path in two letter cases on Windows gives one name", func(t *testing.T) {
		a := DeploymentName(`C:\Work\Repo\worktrees\Feature`, "windows")
		b := DeploymentName(`c:\work\repo\WORKTREES\feature`, "windows")
		if a != b {
			t.Errorf("names differ: %q and %q", a, b)
		}
	})

	t.Run("letter case matters off Windows", func(t *testing.T) {
		if DeploymentName("/w/Feature", "linux") == DeploymentName("/w/feature", "linux") {
			t.Error("two paths differing in case share a name on linux")
		}
	})
}

func TestIsAbsFor(t *testing.T) {
	tests := []struct {
		path string
		goos string
		want bool
	}{
		{`C:\repo`, "windows", true},
		{`c:/repo`, "windows", true},
		{`\\server\share\repo`, "windows", true},
		{"/home/u/repo", "windows", false},
		{`repo\sub`, "windows", false},
		{"/home/u/repo", "linux", true},
		{`C:\repo`, "linux", false},
		{"repo", "darwin", false},
	}
	for _, tt := range tests {
		if got := isAbsFor(tt.path, tt.goos); got != tt.want {
			t.Errorf("isAbsFor(%q, %s) = %v, want %v", tt.path, tt.goos, got, tt.want)
		}
	}
}
