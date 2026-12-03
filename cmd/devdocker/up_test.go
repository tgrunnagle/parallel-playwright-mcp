package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	winRoot     = `C:\work\repo\worktrees\My Feature!`
	winSibling  = `C:\work\repo\worktrees\other`
	allowedHost = "localhost"
)

// upArgs is the command line the Taskfile's docker:up passes with the
// default variables.
func upArgs(root string, extra ...string) []string {
	return append([]string{"up", "--root", root, "--port", "", "--config", "", "--enabled-tools", "", "--allowed-hosts", allowedHost}, extra...)
}

func TestUpRunsLabelledContainer(t *testing.T) {
	f := newFakeDocker(t)
	e, stdout, stderr := testEnv(f, "windows")
	name := DeploymentName(winRoot, "windows")

	if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
		t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
	}

	build := f.lastCall("build")
	if want := []string{"build", "-t", "playwright-mcp:" + name, winRoot}; !slices.Equal(build, want) {
		t.Errorf("build = %q, want %q", build, want)
	}

	runCall := f.lastCall("run")
	if runCall == nil {
		t.Fatal("no docker run")
	}
	if got := flagValue(runCall, "--name"); got != name {
		t.Errorf("--name = %q, want %q", got, name)
	}
	if got := flagValue(runCall, "--restart"); got != "unless-stopped" {
		t.Errorf("--restart = %q, want unless-stopped", got)
	}
	if slices.Contains(runCall, "--rm") {
		t.Error("docker run has --rm")
	}
	wantLabels := []string{
		LabelCheckout + "=" + winRoot,
		LabelOS + "=windows",
		LabelCreated + "=" + strconv.FormatInt(e.now().Unix(), 10),
	}
	if got := flagValues(runCall, "--label"); !slices.Equal(got, wantLabels) {
		t.Errorf("labels = %q, want %q", got, wantLabels)
	}
	if got := flagValue(runCall, "-p"); got != "127.0.0.1::3000" {
		t.Errorf("-p = %q, want 127.0.0.1::3000", got)
	}
	envs := flagValues(runCall, "-e")
	if !slices.Contains(envs, "MCP_ALLOWED_HOSTS=localhost") {
		t.Errorf("-e = %q, want MCP_ALLOWED_HOSTS=localhost", envs)
	}
	for _, v := range envs {
		if strings.HasPrefix(v, "MCP_ENABLED_TOOLS=") {
			t.Errorf("-e %q: every tool should be enabled", v)
		}
	}
	if got := runCall[len(runCall)-1]; got != "playwright-mcp:"+name {
		t.Errorf("image = %q, want playwright-mcp:%s", got, name)
	}
	if !strings.Contains(stdout.String(), name) || !strings.Contains(stdout.String(), "http://127.0.0.1:49200/mcp") {
		t.Errorf("stdout = %q, want the name and http://127.0.0.1:49200/mcp", stdout)
	}
}

func TestUpPassesToolsAndConfig(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "custom.yaml")
	if err := os.WriteFile(cfgFile, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeDocker(t)
	e, _, stderr := testEnv(f, runtime.GOOS)
	e.stat = os.Stat
	root := t.TempDir()

	args := []string{"up", "--root", root, "--config", cfgFile, "--enabled-tools", "navigate,fetch", "--allowed-hosts", "localhost,mcp.internal"}
	if code := run(context.Background(), args, e); code != 0 {
		t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
	}
	runCall := f.lastCall("run")
	envs := flagValues(runCall, "-e")
	for _, want := range []string{"MCP_ENABLED_TOOLS=navigate,fetch", "MCP_ALLOWED_HOSTS=localhost,mcp.internal", "MCP_CONFIG_PATH=" + containerConfigPath} {
		if !slices.Contains(envs, want) {
			t.Errorf("-e = %q, want %s", envs, want)
		}
	}
	if got, want := flagValue(runCall, "-v"), cfgFile+":"+containerConfigPath+":ro"; got != want {
		t.Errorf("-v = %q, want %q", got, want)
	}
}

func TestUpLeavesForeignContainers(t *testing.T) {
	t.Run("replaces only its own container", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, "windows")
		legacy := f.add(&fakeContainer{Name: "playwright-mcp", Image: "playwright-mcp", HostPort: "3000", Running: true})
		sibling := f.addDeployment(winSibling, "windows", "49300", e.now())
		own := f.addDeployment(winRoot, "windows", "49301", e.now().Add(-time.Hour))

		if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
			t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
		}
		for _, c := range f.mutating() {
			if c[0] != "run" && c[len(c)-1] != own.Name {
				t.Errorf("up issued %q, which does not target its own container %s", strings.Join(c, " "), own.Name)
			}
		}
		for _, c := range []*fakeContainer{legacy, sibling} {
			if got := f.find(c.Name); got == nil || !got.Running {
				t.Errorf("container %s was removed or stopped", c.Name)
			}
		}
	})

	t.Run("refuses a container with its name from another checkout", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, "windows")
		impostor := f.addDeployment(winSibling, "windows", "49300", e.now())
		impostor.Name = DeploymentName(winRoot, "windows")

		if code := run(context.Background(), upArgs(winRoot), e); code != 1 {
			t.Fatalf("up exit = %d, want 1", code)
		}
		if m := f.mutating(); len(m) != 0 {
			t.Errorf("up issued %q, want nothing", m)
		}
		if !strings.Contains(stderr.String(), winSibling) {
			t.Errorf("stderr = %q, want it to name the other checkout", stderr)
		}
	})
}

func TestUpHealthTimeout(t *testing.T) {
	f := newFakeDocker(t)
	e, _, stderr := testEnv(f, "windows")
	start := e.now()
	probes := 0
	e.probe = func(context.Context, string) (int, error) {
		probes++
		return 0, errors.New("connection refused")
	}
	name := DeploymentName(winRoot, "windows")

	if code := run(context.Background(), upArgs(winRoot), e); code == 0 {
		t.Fatal("up exit = 0, want non-zero")
	}
	if waited := e.now().Sub(start); waited < healthTimeout || waited > healthTimeout+healthInterval {
		t.Errorf("waited %v, want %v", waited, healthTimeout)
	}
	if probes < 2 {
		t.Errorf("probed %d times, want repeated probes", probes)
	}
	if got, want := f.lastCall("logs"), []string{"logs", "--tail", "50", name}; !slices.Equal(got, want) {
		t.Errorf("logs call = %q, want %q", got, want)
	}
	if !strings.Contains(stderr.String(), "server log line") {
		t.Errorf("stderr = %q, want the container's logs", stderr)
	}
	if f.find(name) == nil {
		t.Error("the container was removed; up must keep it")
	}
}

func TestUpAssignsPort(t *testing.T) {
	f := newFakeDocker(t)
	e, stdout, stderr := testEnv(f, "windows")

	if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
		t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
	}
	if got := flagValue(f.lastCall("run"), "-p"); got != "127.0.0.1::3000" {
		t.Errorf("-p = %q, want 127.0.0.1::3000", got)
	}
	if got := f.lastCall("port"); !slices.Equal(got, []string{"port", DeploymentName(winRoot, "windows"), "3000/tcp"}) {
		t.Errorf("port call = %q", got)
	}
	if !strings.Contains(stdout.String(), "http://127.0.0.1:49200/mcp") {
		t.Errorf("stdout = %q, want http://127.0.0.1:49200/mcp", stdout)
	}
}

func TestUpKeepsPort(t *testing.T) {
	f := newFakeDocker(t)
	e, stdout, stderr := testEnv(f, "windows")
	name := DeploymentName(winRoot, "windows")

	if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
		t.Fatalf("first up exit = %d; stderr: %s", code, stderr)
	}
	firstImage := f.find(name).ImageID
	stdout.Reset()

	if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
		t.Fatalf("second up exit = %d; stderr: %s", code, stderr)
	}
	if got := flagValue(f.lastCall("run"), "-p"); got != "127.0.0.1:49200:3000" {
		t.Errorf("second -p = %q, want 127.0.0.1:49200:3000", got)
	}
	if !strings.Contains(stdout.String(), "http://127.0.0.1:49200/mcp") {
		t.Errorf("stdout = %q, want http://127.0.0.1:49200/mcp", stdout)
	}
	if got := f.lastCall("rmi"); !slices.Equal(got, []string{"rmi", firstImage}) {
		t.Errorf("rmi = %q, want the replaced image %s removed", got, firstImage)
	}
}

func TestUpPinnedPortTaken(t *testing.T) {
	f := newFakeDocker(t)
	e, _, stderr := testEnv(f, "windows")
	f.add(&fakeContainer{Name: "playwright-mcp", Image: "playwright-mcp", HostPort: "3000", Running: true})

	if code := run(context.Background(), upArgs(winRoot, "--port", "3000"), e); code == 0 {
		t.Fatal("up exit = 0, want non-zero")
	}
	if !strings.Contains(stderr.String(), "playwright-mcp") || !strings.Contains(stderr.String(), "3000") {
		t.Errorf("stderr = %q, want it to name the container and port", stderr)
	}
	for _, c := range f.calls {
		if c[0] == "build" || c[0] == "run" || c[0] == "rm" {
			t.Errorf("up issued %q after finding the port taken", strings.Join(c, " "))
		}
	}
}

func TestUpPinnedPortHeldByItself(t *testing.T) {
	f := newFakeDocker(t)
	e, _, stderr := testEnv(f, "windows")
	own := f.addDeployment(winRoot, "windows", "3000", e.now())
	own.Pinned = true

	if code := run(context.Background(), upArgs(winRoot, "--port", "3000"), e); code != 0 {
		t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
	}
	if got := flagValue(f.lastCall("run"), "-p"); got != "127.0.0.1:3000:3000" {
		t.Errorf("-p = %q, want 127.0.0.1:3000:3000", got)
	}
}

func TestUpBindFailure(t *testing.T) {
	messages := []string{
		"driver failed programming external connectivity on endpoint x: Bind for 127.0.0.1:%s failed: port is already allocated",
		"ports are not available: exposing port TCP 127.0.0.1:%s -> 127.0.0.1:0: listen tcp 127.0.0.1:%[1]s: bind: Ports are not available",
	}
	for _, msg := range messages {
		t.Run("pinned: "+msg[:30], func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, _ := testEnv(f, "windows")
			f.failRun = errors.New("docker run: Error response from daemon: " + strings.ReplaceAll(msg, "%[1]s", "4000"))
			name := DeploymentName(winRoot, "windows")

			if code := run(context.Background(), upArgs(winRoot, "--port", "4000"), e); code == 0 {
				t.Fatal("up exit = 0, want non-zero")
			}
			if f.find(name) != nil {
				t.Error("a container still holds the name after the bind failure")
			}
			if got := f.lastCall("rm"); !slices.Equal(got, []string{"rm", "-f", name}) {
				t.Errorf("rm = %q, want rm -f %s", got, name)
			}
		})

		t.Run("reused falls back once: "+msg[:30], func(t *testing.T) {
			f := newFakeDocker(t)
			f.bindError = msg
			e, stdout, stderr := testEnv(f, "windows")
			own := f.addDeployment(winRoot, "windows", "49250", e.now())
			own.Running = false
			own.Pinned = true
			// Something else took the port while the deployment was stopped.
			f.add(&fakeContainer{Name: "squatter", Image: "nginx", HostPort: "49250", Running: true})

			if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
				t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
			}
			var publishes []string
			for _, c := range f.calls {
				if c[0] == "run" {
					publishes = append(publishes, flagValue(c, "-p"))
				}
			}
			if want := []string{"127.0.0.1:49250:3000", "127.0.0.1::3000"}; !slices.Equal(publishes, want) {
				t.Errorf("published %q, want %q", publishes, want)
			}
			if !strings.Contains(stdout.String(), "http://127.0.0.1:49200/mcp") {
				t.Errorf("stdout = %q, want the assigned port", stdout)
			}
			if f.find("squatter") == nil {
				t.Error("the container holding the port was removed")
			}
		})
	}
}
