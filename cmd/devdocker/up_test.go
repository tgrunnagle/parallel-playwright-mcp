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
	// The port is published on 127.0.0.1 only, so the server may run with
	// auth off on the container's 0.0.0.0.
	if !slices.Contains(envs, "MCP_ALLOW_UNAUTHENTICATED=true") {
		t.Errorf("-e = %q, want MCP_ALLOW_UNAUTHENTICATED=true beside -p 127.0.0.1:...", envs)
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
	root := checkoutRoot(t)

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
		"driver failed programming external connectivity on endpoint x: Error starting userland proxy: listen tcp4 127.0.0.1:%s: bind: address already in use",
	}
	for _, msg := range messages {
		label := msg[strings.LastIndex(msg, ": ")+2:]
		t.Run("pinned: "+label, func(t *testing.T) {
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
			if runs := runCalls(f); len(runs) != 1 {
				t.Errorf("issued %d docker run, want 1: a pinned port has no fallback", len(runs))
			}
		})

		t.Run("reused falls back once: "+label, func(t *testing.T) {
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

// runCalls returns the docker run calls f received.
func runCalls(f *fakeDocker) [][]string {
	var runs [][]string
	for _, c := range f.calls {
		if c[0] == "run" {
			runs = append(runs, c)
		}
	}
	return runs
}

func TestUpRunFailures(t *testing.T) {
	t.Run("the fallback failing to bind too leaves nothing behind", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, _ := testEnv(f, "windows")
		own := f.addDeployment(winRoot, "windows", "49250", e.now())
		own.Running = false
		own.Pinned = true
		f.add(&fakeContainer{Name: "squatter", Image: "nginx", HostPort: "49250", Running: true})
		runs := 0
		f.fail = func(args []string) error {
			if args[0] == "run" {
				runs++
				if runs == 2 {
					f.failRun = errors.New("docker run: Error response from daemon: listen tcp4 127.0.0.1:49200: bind: address already in use")
				}
			}
			return nil
		}

		if code := run(context.Background(), upArgs(winRoot), e); code != 1 {
			t.Fatalf("up exit = %d, want 1", code)
		}
		if got := len(runCalls(f)); got != 2 {
			t.Errorf("issued %d docker run, want 2", got)
		}
		if f.find(own.Name) != nil {
			t.Error("a container still holds the name after the fallback failed")
		}
		if f.find("squatter") == nil {
			t.Error("the container holding the port was removed")
		}
	})

	t.Run("a failure that is not a bind failure is reported without a retry", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, "windows")
		own := f.addDeployment(winRoot, "windows", "49250", e.now())
		f.failRun = errors.New("docker run: Error response from daemon: invalid mount config")

		if code := run(context.Background(), upArgs(winRoot), e); code != 1 {
			t.Fatalf("up exit = %d, want 1", code)
		}
		if got := len(runCalls(f)); got != 1 {
			t.Errorf("issued %d docker run, want 1", got)
		}
		if !strings.Contains(stderr.String(), "invalid mount config") {
			t.Errorf("stderr = %q, want the docker run error", stderr)
		}
		var rms []string
		for _, c := range f.calls {
			if c[0] == "rm" {
				rms = append(rms, strings.Join(c, " "))
			}
		}
		if want := []string{"rm -f " + own.Name}; !slices.Equal(rms, want) {
			t.Errorf("rm calls = %q, want only the replacement %q", rms, want)
		}
	})

	t.Run("a server that exits at startup has its logs printed", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, "windows")
		name := DeploymentName(winRoot, "windows")
		f.fail = func(args []string) error {
			if args[0] == "port" {
				return errors.New("docker port: no public port '3000/tcp' published for " + name)
			}
			return nil
		}

		if code := run(context.Background(), upArgs(winRoot), e); code != 1 {
			t.Fatalf("up exit = %d, want 1", code)
		}
		if got, want := f.lastCall("logs"), []string{"logs", "--tail", "50", name}; !slices.Equal(got, want) {
			t.Errorf("logs call = %q, want %q", got, want)
		}
		for _, want := range []string{"server log line", "kept for inspection"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}
		}
		if f.find(name) == nil {
			t.Error("the container was removed; up must keep it")
		}
	})
}

func TestUpConfigErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config func(dir string) string
	}{
		{"a missing file", func(dir string) string { return filepath.Join(dir, "missing.yaml") }},
		{"a directory", func(dir string) string { return dir }},
	} {
		t.Run(tc.name+" fails before the build", func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, stderr := testEnv(f, runtime.GOOS)
			e.stat = os.Stat
			args := []string{"up", "--root", t.TempDir(), "--config", tc.config(t.TempDir())}

			if code := run(context.Background(), args, e); code != 1 {
				t.Fatalf("up exit = %d, want 1", code)
			}
			if !strings.Contains(stderr.String(), "config") {
				t.Errorf("stderr = %q, want a config error", stderr)
			}
			for _, c := range f.calls {
				if c[0] == "build" || c[0] == "run" || c[0] == "rm" {
					t.Errorf("up issued %q after a bad --config", strings.Join(c, " "))
				}
			}
		})
	}

	for _, tc := range []struct {
		name string
		root func(t *testing.T) string
	}{
		{"a missing seccomp profile", func(t *testing.T) string { return t.TempDir() }},
		{"a seccomp profile that is a directory", func(t *testing.T) string {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(seccompProfile)), 0o755); err != nil {
				t.Fatal(err)
			}
			return root
		}},
	} {
		t.Run(tc.name+" fails before the build, naming the path", func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, stderr := testEnv(f, runtime.GOOS)
			e.stat = os.Stat
			root := tc.root(t)

			if code := run(context.Background(), []string{"up", "--root", root}, e); code != 1 {
				t.Fatalf("up exit = %d, want 1", code)
			}
			if want := filepath.Join(root, filepath.FromSlash(seccompProfile)); !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr = %q, want it to name %s", stderr, want)
			}
			for _, c := range f.calls {
				if c[0] == "build" || c[0] == "run" || c[0] == "rm" {
					t.Errorf("up issued %q without the seccomp profile", strings.Join(c, " "))
				}
			}
		})
	}

	t.Run("a relative path is mounted as an absolute one", func(t *testing.T) {
		t.Chdir(t.TempDir())
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("custom.yaml", []byte("server: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, runtime.GOOS)
		e.stat = os.Stat

		if code := run(context.Background(), []string{"up", "--root", checkoutRoot(t), "--config", "custom.yaml"}, e); code != 0 {
			t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
		}
		if got, want := flagValue(f.lastCall("run"), "-v"), filepath.Join(cwd, "custom.yaml")+":"+containerConfigPath+":ro"; got != want {
			t.Errorf("-v = %q, want %q", got, want)
		}
	})
}

func TestUpPreviousImage(t *testing.T) {
	rmis := func(f *fakeDocker) [][]string {
		var out [][]string
		for _, c := range f.calls {
			if c[0] == "rmi" {
				out = append(out, c)
			}
		}
		return out
	}

	t.Run("is removed when the new deployment fails", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, _ := testEnv(f, "windows")
		e.probe = func(context.Context, string) (int, error) { return 0, errors.New("connection refused") }
		own := f.addDeployment(winRoot, "windows", "49250", e.now())

		if code := run(context.Background(), upArgs(winRoot), e); code != 1 {
			t.Fatalf("up exit = %d, want 1", code)
		}
		if f.imageIDs[own.ImageID] {
			t.Errorf("the previous image %s was kept", own.ImageID)
		}
	})

	t.Run("is kept while another container uses it", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, "windows")
		own := f.addDeployment(winRoot, "windows", "49250", e.now())
		f.add(&fakeContainer{Name: "copy", Image: own.ImageID, ImageID: own.ImageID})

		if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
			t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
		}
		if got := rmis(f); len(got) != 0 {
			t.Errorf("up issued %q, want no rmi", got)
		}
	})

	t.Run("is kept after an unchanged rebuild that failed to start", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, _ := testEnv(f, "windows")
		own := f.addDeployment(winRoot, "windows", "49250", e.now())
		f.buildID = own.ImageID
		f.failRun = errors.New("docker run: Error response from daemon: Bind for 127.0.0.1:4000 failed: port is already allocated")

		if code := run(context.Background(), upArgs(winRoot, "--port", "4000"), e); code != 1 {
			t.Fatalf("up exit = %d, want 1", code)
		}
		if got := rmis(f); len(got) != 0 {
			t.Errorf("up issued %q, want no rmi: the tag still names the image", got)
		}
	})

	for _, tc := range []struct{ name, cmd, want string }{
		{"a failed in-use check is only a warning", "ps", "could not check whether the previous image is in use"},
		{"a failed removal is only a warning", "rmi", "could not remove the previous image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, stderr := testEnv(f, "windows")
			own := f.addDeployment(winRoot, "windows", "49250", e.now())
			f.fail = func(args []string) error {
				if args[0] == tc.cmd && slices.Contains(args, "ancestor="+own.ImageID) || args[0] == tc.cmd && tc.cmd == "rmi" {
					return errors.New("docker " + tc.cmd + ": Error response from daemon: boom")
				}
				return nil
			}

			if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
				t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want %q", stderr, tc.want)
			}
		})
	}
}
