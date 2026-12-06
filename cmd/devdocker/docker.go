package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// containerPort is the port the server listens on inside the container.
const containerPort = "3000/tcp"

// Docker runs docker CLI commands. Tests substitute a fake.
type Docker interface {
	// Output runs docker with args and returns its standard output. A
	// non-zero exit returns an error carrying the command's standard error.
	Output(ctx context.Context, args ...string) (string, error)
	// Stream runs docker with args, passing its output through, for long
	// commands such as build.
	Stream(ctx context.Context, args ...string) error
}

// execDocker runs the docker CLI found on PATH.
type execDocker struct {
	stdout, stderr io.Writer
}

func (d execDocker) Output(ctx context.Context, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), commandError(args, stderr.String(), err)
	}
	return stdout.String(), nil
}

func (d execDocker) Stream(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout = d.stdout
	cmd.Stderr = d.stderr
	if err := cmd.Run(); err != nil {
		return commandError(args, "", err)
	}
	return nil
}

// commandError describes a failed docker command with its standard error.
func commandError(args []string, stderr string, err error) error {
	sub := "docker"
	if len(args) > 0 {
		sub += " " + args[0]
	}
	if msg := strings.TrimSpace(stderr); msg != "" {
		return fmt.Errorf("%s: %s (%w)", sub, msg, err)
	}
	return fmt.Errorf("%s: %w", sub, err)
}

// deployment is a container that carries the checkout label.
type deployment struct {
	ID       string
	Name     string
	ImageID  string
	Checkout string
	OS       string
	// Created is zero when the created label is missing or unreadable.
	Created  time.Time
	HostPort string
	Running  bool
}

// inspectResult is the part of docker inspect's output devdocker reads.
type inspectResult struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
	HostConfig struct {
		PortBindings map[string][]portBinding `json:"PortBindings"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]portBinding `json:"Ports"`
	} `json:"NetworkSettings"`
}

type portBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// listDeployments returns every container, running or not, that carries the
// checkout label. A docker failure is returned, never read as no deployments.
func listDeployments(ctx context.Context, d Docker) ([]deployment, error) {
	out, err := d.Output(ctx, "ps", "-a", "--no-trunc", "--filter", "label="+LabelCheckout, "--format", "{{.ID}}")
	if err != nil {
		return nil, fmt.Errorf("listing deployments: %w", err)
	}
	ids := strings.Fields(out)
	if len(ids) == 0 {
		return nil, nil
	}
	out, err = d.Output(ctx, append([]string{"inspect"}, ids...)...)
	if err != nil {
		return nil, fmt.Errorf("inspecting deployments: %w", err)
	}
	var results []inspectResult
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		return nil, fmt.Errorf("reading docker inspect output: %w", err)
	}
	deps := make([]deployment, 0, len(results))
	for _, r := range results {
		dep := deployment{
			ID:       r.ID,
			Name:     strings.TrimPrefix(r.Name, "/"),
			ImageID:  r.Image,
			Checkout: r.Config.Labels[LabelCheckout],
			OS:       r.Config.Labels[LabelOS],
			HostPort: hostPort(r.NetworkSettings.Ports[containerPort]),
			Running:  r.State.Running,
		}
		if dep.HostPort == "" {
			// A stopped container publishes nothing, but its binding
			// still names a pinned or reused port.
			dep.HostPort = hostPort(r.HostConfig.PortBindings[containerPort])
		}
		if secs, err := strconv.ParseInt(r.Config.Labels[LabelCreated], 10, 64); err == nil {
			dep.Created = time.Unix(secs, 0)
		}
		deps = append(deps, dep)
	}
	return deps, nil
}

// hostPort returns the first host port in bindings, or "" for none.
func hostPort(bindings []portBinding) string {
	for _, b := range bindings {
		if b.HostPort != "" {
			return b.HostPort
		}
	}
	return ""
}

// removeDeployment removes the container named name and its image tag. A
// missing tag is reported to warn but is not an error.
func removeDeployment(ctx context.Context, d Docker, warn io.Writer, name string) error {
	if _, err := d.Output(ctx, "rm", "-f", name); err != nil {
		return fmt.Errorf("removing container %s: %w", name, err)
	}
	if _, err := d.Output(ctx, "rmi", ImageTag(name)); err != nil {
		fmt.Fprintf(warn, "warning: could not remove image %s: %v\n", ImageTag(name), err)
	}
	return nil
}

// reportKeptVolume prints the name of the deployment name's profile volume
// when it exists. down and gc never remove it, since it holds saved
// sign-ins; a failure to list volumes is only a warning.
func reportKeptVolume(ctx context.Context, e *env, name string) {
	vol := profilesVolume(name)
	out, err := e.docker.Output(ctx, "volume", "ls", "-q", "--filter", "name="+vol)
	if err != nil {
		fmt.Fprintf(e.stderr, "warning: could not check for the profile volume %s: %v\n", vol, err)
		return
	}
	for _, v := range strings.Fields(out) {
		if v == vol {
			fmt.Fprintf(e.stdout, "kept the profile volume %s; remove it with: docker volume rm %s\n", vol, vol)
			return
		}
	}
}
