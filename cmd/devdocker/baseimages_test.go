package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// pinnedRef is a registry image named by tag and multi-platform digest, such
// as ubuntu:24.04@sha256:<64 hex>. Dependabot's docker entry proposes each
// new digest, so a patched base raises a pull request.
var pinnedRef = regexp.MustCompile(`^[^@\s]*:[^/@:\s]+@sha256:[0-9a-f]{64}$`)

// unpinnedBaseImages returns each FROM line of a Dockerfile that names a
// registry image without both a tag and a sha256 digest. A FROM that names an
// earlier stage, or scratch, names no registry image and is skipped.
func unpinnedBaseImages(dockerfile string) []string {
	var bad []string
	stages := map[string]bool{"scratch": true}
	for _, line := range strings.Split(dockerfile, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		args := fields[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			args = args[1:]
		}
		if len(args) == 0 {
			bad = append(bad, strings.TrimSpace(line))
			continue
		}
		if !stages[strings.ToLower(args[0])] && !pinnedRef.MatchString(args[0]) {
			bad = append(bad, strings.TrimSpace(line))
		}
		if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
			stages[strings.ToLower(args[2])] = true
		}
	}
	return bad
}

func TestBaseImagesPinned(t *testing.T) {
	data, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatalf("read Dockerfile: %v", err)
	}
	if bad := unpinnedBaseImages(string(data)); len(bad) > 0 {
		t.Errorf("FROM lines without a tag and @sha256: digest: %q", bad)
	}
	if !strings.Contains(string(data), "FROM --platform=$BUILDPLATFORM ") {
		t.Error("the build stage must keep --platform=$BUILDPLATFORM so a multi-arch build cross-compiles")
	}
}

func TestUnpinnedBaseImages(t *testing.T) {
	const digest = "@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391"
	tests := []struct {
		name       string
		dockerfile string
		wantBad    int
	}{
		{"tag and digest", "FROM ubuntu:24.04" + digest + "\n", 0},
		{"platform flag and stage name", "FROM --platform=$BUILDPLATFORM golang:1.26-bookworm" + digest + " AS builder\r\n", 0},
		{"registry with port", "FROM registry.example.com:5000/team/img:1.0" + digest + "\n", 0},
		{"lowercase from and CRLF", "from ubuntu:24.04" + digest + "\r\n", 0},
		{"earlier stage and scratch", "FROM ubuntu:24.04" + digest + " AS base\nFROM base\nFROM scratch\n", 0},
		{"tag only", "FROM ubuntu:24.04\n", 1},
		{"digest only", "FROM ubuntu" + digest + "\n", 1},
		{"registry port is not a tag", "FROM registry.example.com:5000/team/img" + digest + "\n", 1},
		{"short digest", "FROM ubuntu:24.04@sha256:168a88cc\n", 1},
		{"uppercase digest", "FROM ubuntu:24.04@sha256:" + strings.ToUpper(digest[len("@sha256:"):]) + "\n", 1},
		{"stage used before it is defined", "FROM base\nFROM ubuntu:24.04" + digest + " AS base\n", 1},
		{"FROM without an image", "FROM --platform=linux/amd64\n", 1},
		{"one of two unpinned", "FROM golang:1.26" + digest + " AS b\nFROM ubuntu:24.04\n", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := unpinnedBaseImages(tt.dockerfile); len(got) != tt.wantBad {
				t.Errorf("unpinnedBaseImages() = %q, want %d bad lines", got, tt.wantBad)
			}
		})
	}
}
