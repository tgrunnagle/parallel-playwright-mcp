//go:build container

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tgrunnagle/parallel-playwright-mcp/e2e/helpers"
)

// The container tests run against the image this checkout builds. They need
// a Docker daemon, and run with: task test:container.

// containerDeployment is this checkout's deployment, started by
// cmd/devdocker up.
type containerDeployment struct {
	// name is the container's name; image is its image tag.
	name, image string
	// baseURL is http://127.0.0.1:<port>, the published server port.
	baseURL string
}

var (
	deploymentUpLine  = regexp.MustCompile(`deployment (\S+) is up`)
	deploymentMCPLine = regexp.MustCompile(`MCP endpoint: (http://127\.0\.0\.1:\d+)/mcp`)
)

// TestContainerHardening replaces this checkout's deployment with one at
// --memory 1g, checks the image's files, the hardened run flags, Chromium's
// sandbox, and the memory limit in it, checks that the image run without the
// seccomp profile fails closed, and removes the deployment.
func TestContainerHardening(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("the container tests need the docker CLI: %v", err)
	}

	out, err := devdocker(root, "up", "--root", root, "--memory", "1g", "--allowed-hosts", "localhost")
	t.Cleanup(func() {
		if out, err := devdocker(root, "down", "--root", root); err != nil {
			t.Errorf("devdocker down: %v\n%s", err, out)
		}
	})
	if err != nil {
		t.Fatalf("devdocker up: %v\n%s", err, out)
	}
	name := deploymentUpLine.FindStringSubmatch(out)
	endpoint := deploymentMCPLine.FindStringSubmatch(out)
	if name == nil || endpoint == nil {
		t.Fatalf("devdocker up printed no deployment name or MCP endpoint:\n%s", out)
	}
	dep := containerDeployment{name: name[1], image: "playwright-mcp:" + name[1], baseURL: endpoint[1]}

	t.Run("image files", func(t *testing.T) {
		// The image's user is mcpuser, uid 10001.
		if got := dockerOK(t, "run", "--rm", "--entrypoint", "id", dep.image, "-u"); strings.TrimSpace(got) != "10001" {
			t.Errorf("id -u in the image = %q, want 10001", got)
		}
		if got := dockerOK(t, "run", "--rm", "--entrypoint", "find", dep.image, "/app", "/opt", "-writable"); strings.TrimSpace(got) != "" {
			t.Errorf("files mcpuser can write under /app or /opt:\n%s", got)
		}
		if code := healthStatus(t, dep.baseURL); code != http.StatusOK {
			t.Errorf("/health = %d, want 200", code)
		}
	})

	t.Run("session works", func(t *testing.T) {
		client, sessionID := newContainerSession(t, dep.baseURL)
		if err := client.Navigate(context.Background(), sessionID, "data:text/html,<h1>container</h1>"); err != nil {
			t.Fatalf("navigate: %v", err)
		}
		result := callContainerTool(t, client, "screenshot", map[string]any{"sessionId": sessionID})
		if result.IsError || !slices.ContainsFunc(result.Content, func(c helpers.ContentBlock) bool { return c.Type == "image" && c.Data != "" }) {
			t.Fatalf("screenshot = %+v, want an image", result.Content)
		}
	})

	t.Run("read-only and unprivileged", func(t *testing.T) {
		for _, path := range []string{"/app/x", "/opt/playwright/x", "/opt/playwright/driver/node"} {
			if out, err := docker("exec", dep.name, "touch", path); err == nil {
				t.Errorf("touch %s succeeded in the deployment; want a read-only root\n%s", path, out)
			}
		}
		status := dockerOK(t, "exec", dep.name, "cat", "/proc/1/status")
		for _, want := range []string{"CapBnd:\t0000000000000000", "NoNewPrivs:\t1"} {
			if !strings.Contains(status, want) {
				t.Errorf("/proc/1/status lacks %q:\n%s", want, status)
			}
		}
		if got, want := writableMounts(t, dep.name), []string{"/dev/shm", "/home/mcpuser", "/tmp"}; !slices.Equal(got, want) {
			t.Errorf("writable mounts = %q, want %q", got, want)
		}
	})

	t.Run("chromium is sandboxed", func(t *testing.T) {
		client, sessionID := newContainerSession(t, dep.baseURL)
		if err := client.Navigate(context.Background(), sessionID, "data:text/html,<p>sandbox</p>"); err != nil {
			t.Fatalf("navigate: %v", err)
		}
		procs := processes(t, dep.name)
		var renderers []process
		for _, p := range procs {
			if strings.Contains(p.cmdline, "--no-sandbox") {
				t.Errorf("process %d runs with --no-sandbox: %s", p.pid, p.cmdline)
			}
			if strings.Contains(p.cmdline, "--type=renderer") {
				renderers = append(renderers, p)
			}
		}
		if len(renderers) == 0 {
			t.Fatalf("no Chromium renderer among the deployment's processes:\n%s", formatProcesses(procs))
		}
		t.Logf("%d processes, %d renderers", len(procs), len(renderers))
		// Every process in the container is under Docker's seccomp filter, so
		// filter mode alone proves nothing. Chromium's sandbox installs its own
		// filter on top, so a sandboxed renderer carries more filters than
		// PID 1, which has Docker's alone.
		base := seccompFilters(t, dep.name, 1)
		for _, r := range renderers {
			if n := seccompFilters(t, dep.name, r.pid); n <= base {
				t.Errorf("renderer %d carries %d seccomp filters, want more than PID 1's %d (Chromium's sandbox filter on top of Docker's)", r.pid, n, base)
			}
		}
	})

	t.Run("memory limit kills the page", func(t *testing.T) {
		client, hog := newContainerSession(t, dep.baseURL)
		_, other := newContainerSession(t, dep.baseURL)

		// 4 GiB of touched memory in a container limited to 1 GiB.
		const allocate = `(() => { const a = []; for (let i = 0; i < 64; i++) { a.push(new Uint8Array(64 * 1024 * 1024).fill(1)); } return a.length; })()`
		result := callContainerTool(t, client, "evaluate", map[string]any{"sessionId": hog, "expression": allocate, "timeout": 120000})
		// The kernel kills the renderer, and the page's crash is the error.
		if !result.IsError || len(result.Content) == 0 || !strings.HasPrefix(result.Content[0].Text, "[-32603] ") || !strings.Contains(strings.ToLower(result.Content[0].Text), "crash") {
			t.Fatalf("allocating 4 GiB in a 1 GiB container returned %+v, want [-32603] naming the crash", result.Content)
		}
		t.Logf("allocation result: %s", result.Content[0].Text)
		if got := strings.TrimSpace(dockerOK(t, "inspect", "-f", "{{.State.OOMKilled}}", dep.name)); got != "true" {
			t.Errorf("docker inspect OOMKilled = %s, want true: the memory limit did not kill the page", got)
		}

		result = callContainerTool(t, client, "evaluate", map[string]any{"sessionId": other, "expression": "1 + 1"})
		if result.IsError || len(result.Content) == 0 || strings.TrimSpace(result.Content[0].Text) != "2" {
			t.Errorf("evaluate in the other session = %+v, want 2", result.Content)
		}
		if code := healthStatus(t, dep.baseURL); code != http.StatusOK {
			t.Errorf("/health = %d after the page was killed, want 200", code)
		}
	})

	t.Run("no profile fails closed", func(t *testing.T) {
		// The image run with Docker's default seccomp profile and none of the
		// hardened run flags, as a docker run line written before the profile
		// existed would run it.
		plain := dep.name + "-no-seccomp"
		_, _ = docker("rm", "-f", plain)
		// Registered first: docker run can create the container and then fail.
		t.Cleanup(func() { _, _ = docker("rm", "-f", plain) })
		dockerOK(t, "run", "-d", "--name", plain, "-p", "127.0.0.1::3000",
			"-e", "MCP_ALLOW_UNAUTHENTICATED=true", "-e", "MCP_ALLOWED_HOSTS=localhost", dep.image)
		baseURL := "http://" + strings.TrimSpace(strings.Split(dockerOK(t, "port", plain, "3000/tcp"), "\n")[0])
		waitHealthy(t, baseURL)

		client := helpers.NewMCPClient(baseURL+"/mcp", helpers.WithModernProtocol())
		const attempts = 2
		for i := 0; i < attempts; i++ {
			result, err := client.CallTool(context.Background(), "session_create", map[string]any{})
			if err != nil {
				t.Fatalf("session_create: %v", err)
			}
			if !result.IsError || len(result.Content) == 0 || !strings.HasPrefix(result.Content[0].Text, "[-32603] ") || !strings.Contains(result.Content[0].Text, "Failed to create session") {
				t.Fatalf("session_create = %+v, want [-32603] ... Failed to create session", result.Content)
			}
		}
		if code := healthStatus(t, baseURL); code != http.StatusOK {
			t.Errorf("/health = %d after the failed launches, want 200", code)
		}
		// The server logs to standard error, which docker logs passes through
		// as its own.
		logsOut, err := exec.Command("docker", "logs", plain).CombinedOutput()
		if err != nil {
			t.Fatalf("docker logs %s: %v\n%s", plain, err, logsOut)
		}
		logs := string(logsOut)
		// Each launch logs one error line carrying the setting as a key. The
		// browser's own message, which other lines repeat, also mentions
		// chromiumSandbox, so the key is what is counted.
		var lines []string
		for _, line := range strings.Split(logs, "\n") {
			if strings.Contains(line, `"level":"ERROR"`) && strings.Contains(line, `"chromiumSandbox":true`) {
				lines = append(lines, line)
			}
		}
		if len(lines) != attempts {
			t.Errorf("%d error lines carry chromiumSandbox, want one per launch (%d):\n%s", len(lines), attempts, logs)
		}
		for _, line := range lines {
			if !strings.Contains(line, `"msg":"failed to launch browser engine"`) {
				t.Errorf("error line carrying chromiumSandbox is not the launch failure: %s", line)
			}
		}
	})
}

// TestContainerHeaded replaces this checkout's deployment with one that runs
// browsers headed, from the image's config.yaml with browser.headless false,
// under the hardened run flags. It checks that a session navigates, that its
// Chromium runs without --headless on a DISPLAY an Xvfb serves as mcpuser,
// and that Chromium's sandbox holds as in TestContainerHardening; then it
// removes the deployment.
func TestContainerHeaded(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("the container tests need the docker CLI: %v", err)
	}
	// The image's own config with only browser.headless changed, as
	// MCP_BROWSER_HEADLESS=false would set it.
	shipped, err := os.ReadFile(filepath.Join(root, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	headed := regexp.MustCompile(`(?m)^(\s+headless:\s*)true\b`).ReplaceAll(shipped, []byte("${1}false"))
	if bytes.Equal(headed, shipped) {
		t.Fatal("config.yaml has no browser.headless: true to turn off")
	}
	configPath := filepath.Join(t.TempDir(), "headed.yaml")
	if err := os.WriteFile(configPath, headed, 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := devdocker(root, "up", "--root", root, "--config", configPath, "--allowed-hosts", "localhost")
	t.Cleanup(func() {
		if out, err := devdocker(root, "down", "--root", root); err != nil {
			t.Errorf("devdocker down: %v\n%s", err, out)
		}
	})
	if err != nil {
		t.Fatalf("devdocker up: %v\n%s", err, out)
	}
	name := deploymentUpLine.FindStringSubmatch(out)
	endpoint := deploymentMCPLine.FindStringSubmatch(out)
	if name == nil || endpoint == nil {
		t.Fatalf("devdocker up printed no deployment name or MCP endpoint:\n%s", out)
	}
	dep := containerDeployment{name: name[1], image: "playwright-mcp:" + name[1], baseURL: endpoint[1]}

	client, sessionID := newContainerSession(t, dep.baseURL)
	if err := client.Navigate(context.Background(), sessionID, "data:text/html,<h1>headed</h1>"); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	result := callContainerTool(t, client, "extract_text", map[string]any{"sessionId": sessionID})
	if result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "headed") {
		t.Fatalf("extract_text = %+v, want the fixture's heading", result.Content)
	}

	procs := processes(t, dep.name)
	// Playwright launches the browser process with --remote-debugging-pipe;
	// its children carry --type.
	var browserProcs []process
	var renderers []process
	for _, p := range procs {
		if strings.Contains(p.cmdline, "--no-sandbox") {
			t.Errorf("process %d runs with --no-sandbox: %s", p.pid, p.cmdline)
		}
		switch {
		case strings.Contains(p.cmdline, "--type=renderer"):
			renderers = append(renderers, p)
		case strings.Contains(p.cmdline, "--remote-debugging-pipe") && !strings.Contains(p.cmdline, "--type="):
			browserProcs = append(browserProcs, p)
		}
	}
	if len(browserProcs) != 1 || len(renderers) == 0 {
		t.Fatalf("%d Chromium browser processes and %d renderers, want one and at least one:\n%s", len(browserProcs), len(renderers), formatProcesses(procs))
	}
	browserProc := browserProcs[0]
	for _, arg := range strings.Fields(browserProc.cmdline) {
		if arg == "--headless" || strings.HasPrefix(arg, "--headless=") {
			t.Errorf("the Chromium browser process runs with %s: %s", arg, browserProc.cmdline)
		}
	}

	// The browser's DISPLAY names a display whose listening sockets belong to
	// an Xvfb. With -displayfd Xvfb writes no lock file, so the sockets name
	// it: each listening socket for display N in /proc/net/unix (flag
	// __SO_ACCEPTCON, 00010000) is matched to the process holding its inode.
	environ := dockerOK(t, "exec", dep.name, "cat", "/proc/"+strconv.Itoa(browserProc.pid)+"/environ")
	var display string
	for _, kv := range strings.Split(environ, "\x00") {
		if v, ok := strings.CutPrefix(kv, "DISPLAY="); ok {
			display = v
		}
	}
	number, ok := strings.CutPrefix(display, ":")
	if !ok || number == "" {
		t.Fatalf("the Chromium browser process's DISPLAY = %q, want :<n>", display)
	}
	const listenersScript = `for inode in $(awk -v a="/tmp/.X11-unix/X$1" -v b="@/tmp/.X11-unix/X$1" '$4 == "00010000" && ($8 == a || $8 == b) {print $7}' /proc/net/unix); do
  for f in /proc/[0-9]*/fd/*; do
    [ "$(readlink "$f" 2>/dev/null)" = "socket:[$inode]" ] && echo "${f#/proc/}"
  done
done | cut -d/ -f1 | sort -u`
	owners := strings.Fields(dockerOK(t, "exec", dep.name, "sh", "-c", listenersScript, "sh", number))
	if len(owners) != 1 {
		t.Fatalf("display %s's listening sockets are held by processes %q, want one X server", display, owners)
	}
	xvfbPID, err := strconv.Atoi(owners[0])
	if err != nil {
		t.Fatal(err)
	}
	if cmdline := dockerOK(t, "exec", dep.name, "cat", "/proc/"+strconv.Itoa(xvfbPID)+"/cmdline"); !strings.HasPrefix(cmdline, "Xvfb\x00") {
		t.Errorf("display %s is served by process %d running %q, want Xvfb", display, xvfbPID, strings.ReplaceAll(cmdline, "\x00", " "))
	}
	status := dockerOK(t, "exec", dep.name, "cat", "/proc/"+strconv.Itoa(xvfbPID)+"/status")
	if uid := regexp.MustCompile(`(?m)^Uid:\s+(\d+)`).FindStringSubmatch(status); uid == nil || uid[1] != "10001" {
		t.Errorf("Xvfb %d runs as uid %v, want 10001:\n%s", xvfbPID, uid, status)
	}
	t.Logf("Chromium %d on display %s, served by Xvfb %d; %d renderers", browserProc.pid, display, xvfbPID, len(renderers))

	// Chromium's sandbox filter sits on top of Docker's, so a sandboxed
	// renderer carries more filters than PID 1.
	base := seccompFilters(t, dep.name, 1)
	for _, r := range renderers {
		if n := seccompFilters(t, dep.name, r.pid); n <= base {
			t.Errorf("renderer %d carries %d seccomp filters, want more than PID 1's %d (Chromium's sandbox filter on top of Docker's)", r.pid, n, base)
		}
	}
}

// devdocker runs cmd/devdocker with args from the checkout root and returns
// its combined output.
func devdocker(root string, args ...string) (string, error) {
	cmd := exec.Command("go", append([]string{"run", "./cmd/devdocker"}, args...)...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// docker runs the docker CLI and returns its standard output, or an error
// carrying its standard error.
func docker(args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String(), nil
}

// dockerOK runs docker and fails the test when it fails.
func dockerOK(t *testing.T, args ...string) string {
	t.Helper()
	out, err := docker(args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// healthStatus returns the status /health answers at baseURL.
func healthStatus(t *testing.T, baseURL string) int {
	t.Helper()
	resp, err := http.Get(baseURL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// waitHealthy waits up to 90 seconds for /health at baseURL to answer 200.
func waitHealthy(t *testing.T, baseURL string) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		resp, err := http.Get(baseURL + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s/health did not answer 200 within 90s (last error: %v)", baseURL, err)
		}
		time.Sleep(time.Second)
	}
}

// newContainerSession creates a Chromium session in the server at baseURL
// and closes it when the test ends.
func newContainerSession(t *testing.T, baseURL string) (*helpers.MCPClient, string) {
	t.Helper()
	client := helpers.NewMCPClient(baseURL+"/mcp", helpers.WithModernProtocol())
	sessionID, err := client.CreateSessionWithArgs(context.Background(), map[string]any{"browserType": "chromium"})
	if err != nil {
		t.Fatalf("session_create: %v", err)
	}
	t.Cleanup(func() { _ = client.CloseSession(context.Background(), sessionID) })
	return client, sessionID
}

// callContainerTool calls a tool and fails the test when the call itself
// fails.
func callContainerTool(t *testing.T, client *helpers.MCPClient, name string, args map[string]any) *helpers.ToolResult {
	t.Helper()
	result, err := client.CallTool(context.Background(), name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}

// writableMounts returns, sorted, the mount points in the container that
// hold files and that its user can create a file in: a directory mounted
// read-write, on a file system other than proc, sysfs, cgroup, devpts, or
// mqueue (which holds POSIX message queues, not files).
func writableMounts(t *testing.T, container string) []string {
	t.Helper()
	const script = `while read -r dev mnt fstype opts rest; do
  case "$fstype" in proc|sysfs|cgroup|cgroup2|devpts|mqueue) continue;; esac
  case ",$opts," in *,rw,*) ;; *) continue;; esac
  [ -d "$mnt" ] || continue
  probe="$mnt/.write-probe-$$"
  if (: > "$probe") 2>/dev/null; then rm -f "$probe"; echo "$mnt"; fi
done < /proc/self/mounts`
	var mounts []string
	for _, line := range strings.Split(dockerOK(t, "exec", container, "sh", "-c", script), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			mounts = append(mounts, line)
		}
	}
	slices.Sort(mounts)
	return slices.Compact(mounts)
}

// seccompFiltersLine is the count of seccomp filters in /proc/<pid>/status
// (Linux 5.9 and later).
var seccompFiltersLine = regexp.MustCompile(`(?m)^Seccomp_filters:\s+(\d+)$`)

// seccompFilters returns how many seccomp filters the process pid in the
// container carries.
func seccompFilters(t *testing.T, container string, pid int) int {
	t.Helper()
	status := dockerOK(t, "exec", container, "cat", "/proc/"+strconv.Itoa(pid)+"/status")
	m := seccompFiltersLine.FindStringSubmatch(status)
	if m == nil {
		t.Fatalf("/proc/%d/status has no Seccomp_filters line (it needs Linux 5.9 or later):\n%s", pid, status)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// process is a process in a container.
type process struct {
	pid     int
	cmdline string
}

// processes returns every process in the container with its command line,
// arguments separated by spaces.
func processes(t *testing.T, container string) []process {
	t.Helper()
	const script = `for d in /proc/[0-9]*; do printf '%s ' "${d#/proc/}"; tr '\0' ' ' < "$d/cmdline" 2>/dev/null; echo; done`
	var procs []process
	for _, line := range strings.Split(dockerOK(t, "exec", container, "sh", "-c", script), "\n") {
		pid, cmdline, _ := strings.Cut(strings.TrimSpace(line), " ")
		n, err := strconv.Atoi(pid)
		if err != nil || strings.TrimSpace(cmdline) == "" {
			continue
		}
		procs = append(procs, process{pid: n, cmdline: cmdline})
	}
	return procs
}

func formatProcesses(procs []process) string {
	var b strings.Builder
	for _, p := range procs {
		fmt.Fprintf(&b, "%d %s\n", p.pid, p.cmdline)
	}
	return b.String()
}
