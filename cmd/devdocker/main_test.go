package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDockerUnavailable(t *testing.T) {
	const daemonErr = "Cannot connect to the Docker daemon at unix:///var/run/docker.sock"
	for _, args := range [][]string{
		upArgs(winRoot),
		{"down", "--root", winRoot},
		{"gc"},
		{"gc", "--yes"},
	} {
		t.Run(args[0]+" "+strings.Join(args[1:], " "), func(t *testing.T) {
			f := newFakeDocker(t)
			f.failAll = errors.New("docker ps: " + daemonErr)
			e, stdout, stderr := testEnv(f, "windows")

			if code := run(context.Background(), args, e); code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			if !strings.Contains(stderr.String(), daemonErr) {
				t.Errorf("stderr = %q, want the docker error", stderr)
			}
			if strings.Contains(stdout.String(), "no deployment") {
				t.Errorf("stdout = %q: a docker failure must not read as no deployments", stdout)
			}
			if len(f.calls) != 1 {
				t.Errorf("issued %d commands, want to stop after the failed listing", len(f.calls))
			}
		})
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"start"},
		{"up"},
		{"up", "--root", winRoot, "--port", "http"},
		{"up", "--root", winRoot, "--port", "70000"},
		{"down"},
		{"down", "--root", winRoot, "extra"},
		{"gc", "--older-than", "-1"},
	} {
		f := newFakeDocker(t)
		e, _, _ := testEnv(f, "windows")
		if code := run(context.Background(), args, e); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
		if len(f.calls) != 0 {
			t.Errorf("run(%q) issued %q, want nothing", args, f.commands())
		}
	}
}
