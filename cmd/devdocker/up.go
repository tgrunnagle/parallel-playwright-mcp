package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// healthTimeout bounds the wait for a new deployment's /health.
	healthTimeout = 90 * time.Second
	// healthInterval is the pause between /health probes.
	healthInterval = time.Second
	// logTail is how many log lines up prints when /health never answers.
	logTail = 50
	// containerConfigPath is where --config is mounted in the container.
	containerConfigPath = "/app/custom-config.yaml"
	// containerProfileDir is the image's directory for saved profiles, owned
	// by mcpuser; --profiles mounts a named volume over it.
	containerProfileDir = "/var/lib/playwright-mcp/profiles"
	// seccompProfile is the seccomp profile Chromium's sandbox needs, relative
	// to the checkout root.
	seccompProfile = "docker/seccomp-chromium.json"
	// The default limits of a deployment.
	defaultMemory    = "4g"
	defaultCPUs      = "2"
	defaultPidsLimit = "4096"
	// minMemoryBytes is the smallest --memory docker run accepts.
	minMemoryBytes = 6 << 20
)

// hardenedRunArgs returns the docker run flags every deployment carries:
// a reaper as PID 1, no capabilities and no privilege gain, the seccomp
// profile at seccompPath, a read-only root with tmpfs for /tmp and the home
// directory, and the memory (with no swap), CPU, and pid limits.
func hardenedRunArgs(seccompPath, memory, cpus, pidsLimit string) []string {
	return []string{
		"--init",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--security-opt", "seccomp=" + seccompPath,
		"--read-only",
		"--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=1g",
		"--tmpfs", "/home/mcpuser:rw,nosuid,nodev,noexec,size=64m,uid=10001,gid=10001,mode=0700",
		"--memory", memory,
		"--memory-swap", memory,
		"--cpus", cpus,
		"--pids-limit", pidsLimit,
	}
}

// profilesVolume returns the name of the deployment name's profile volume.
func profilesVolume(name string) string {
	return name + "-profiles"
}

// upOptions are up's flags.
type upOptions struct {
	Root string
	// Port is the pinned host port, or 0 to keep this checkout's port or
	// have Docker assign one.
	Port         int
	Config       string
	EnabledTools string
	AllowedHosts string
	// Memory, CPUs, and PidsLimit are the container's limits, as docker run
	// takes them.
	Memory    string
	CPUs      string
	PidsLimit string
	// CPUsSet reports whether --cpus was given. A given CPU limit over the
	// Docker host's count is refused; the default is lowered to that count.
	CPUsSet bool
	// cpuLimit is CPUs as a number, as checkLimits parsed it.
	cpuLimit float64
	// Profiles mounts the deployment's profile volume and sets
	// MCP_PROFILE_DIR.
	Profiles bool
}

func runUp(ctx context.Context, args []string, e *env) error {
	fs := newFlagSet("up", e)
	var o upOptions
	var port string
	fs.StringVar(&o.Root, "root", "", "checkout root (required)")
	fs.StringVar(&port, "port", "", "host port to publish on 127.0.0.1; empty keeps this checkout's port or has Docker assign one")
	fs.StringVar(&o.Config, "config", "", "config file to mount as MCP_CONFIG_PATH")
	fs.StringVar(&o.EnabledTools, "enabled-tools", "", "comma-separated tools to serve (MCP_ENABLED_TOOLS); empty serves every tool")
	fs.StringVar(&o.AllowedHosts, "allowed-hosts", "", "comma-separated Host allowlist (MCP_ALLOWED_HOSTS)")
	fs.StringVar(&o.Memory, "memory", defaultMemory, "container memory limit, also its memory-plus-swap limit, such as 4g or 1536m")
	fs.StringVar(&o.CPUs, "cpus", defaultCPUs, "container CPU limit, such as 2 or 1.5")
	fs.StringVar(&o.PidsLimit, "pids-limit", defaultPidsLimit, "container process and thread limit")
	fs.BoolVar(&o.Profiles, "profiles", false, "mount the volume <deployment name>-profiles for saved profiles and set MCP_PROFILE_DIR")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "cpus" {
			o.CPUsSet = true
		}
	})
	if o.Root == "" {
		fmt.Fprintln(e.stderr, "devdocker up: --root is required")
		return errUsage
	}
	cpuLimit, err := checkLimits(o)
	if err != nil {
		fmt.Fprintf(e.stderr, "devdocker up: %v\n", err)
		return errUsage
	}
	o.cpuLimit = cpuLimit
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			fmt.Fprintf(e.stderr, "devdocker up: --port %q must be a number from 1 to 65535\n", port)
			return errUsage
		}
		o.Port = p
	}
	return up(ctx, e, o)
}

// up builds and runs this checkout's deployment, replacing its previous
// container, and waits for /health to answer 200. It never removes or stops
// a container that is not this checkout's.
func up(ctx context.Context, e *env, o upOptions) error {
	d := e.docker
	name := DeploymentName(o.Root, e.goos)
	image := ImageTag(name)

	deps, err := listDeployments(ctx, d)
	if err != nil {
		return err
	}
	own, err := findOwn(deps, name, o.Root, e.goos)
	if err != nil {
		return err
	}

	if o.Port != 0 {
		holders, err := portHolders(ctx, d, o.Port, name)
		if err != nil {
			return err
		}
		if len(holders) > 0 {
			return fmt.Errorf("port %d is published by %s; choose another --port or stop it", o.Port, strings.Join(holders, ", "))
		}
	}

	configPath, err := resolveConfig(e, o.Config)
	if err != nil {
		return err
	}
	seccompPath, err := resolveSeccomp(e, o.Root)
	if err != nil {
		return err
	}
	// docker run refuses a CPU limit over the host's count, and by then the
	// previous container is gone, so check it before anything changes.
	if o.CPUs, err = fitCPUs(ctx, e, o); err != nil {
		return err
	}

	fmt.Fprintf(e.stdout, "building %s\n", image)
	if err := d.Stream(ctx, "build", "-t", image, o.Root); err != nil {
		return fmt.Errorf("building %s: %w", image, err)
	}

	hostPort := ""
	reused := false
	switch {
	case o.Port != 0:
		hostPort = strconv.Itoa(o.Port)
	case own != nil && own.HostPort != "":
		hostPort = own.HostPort
		reused = true
	}

	if own != nil {
		fmt.Fprintf(e.stdout, "replacing %s\n", name)
		if _, err := d.Output(ctx, "rm", "-f", name); err != nil {
			return fmt.Errorf("removing previous container %s: %w", name, err)
		}
		// The build moved the tag, so once the old container is gone its image
		// is unused whether or not the new deployment comes up.
		defer removeUnusedImage(ctx, e, own.ImageID, image)
	}

	runArgs := func(hostPort string) []string {
		args := []string{"run", "-d",
			"--name", name,
			"--restart", "unless-stopped",
		}
		args = append(args, hardenedRunArgs(seccompPath, o.Memory, o.CPUs, o.PidsLimit)...)
		args = append(args,
			"--label", LabelCheckout+"="+cleanPath(o.Root, e.goos),
			"--label", LabelOS+"="+e.goos,
			"--label", LabelCreated+"="+strconv.FormatInt(e.now().Unix(), 10),
			"-p", "127.0.0.1:"+hostPort+":3000",
			// The image binds 0.0.0.0 in the container, which the server
			// refuses with auth off unless told its callers are trusted.
			// The port is published on 127.0.0.1 only, so they are.
			"-e", "MCP_ALLOW_UNAUTHENTICATED=true",
		)
		if o.AllowedHosts != "" {
			args = append(args, "-e", "MCP_ALLOWED_HOSTS="+o.AllowedHosts)
		}
		if o.EnabledTools != "" {
			args = append(args, "-e", "MCP_ENABLED_TOOLS="+o.EnabledTools)
		}
		if configPath != "" {
			args = append(args, "-v", configPath+":"+containerConfigPath+":ro", "-e", "MCP_CONFIG_PATH="+containerConfigPath)
		}
		if o.Profiles {
			args = append(args, "-v", profilesVolume(name)+":"+containerProfileDir, "-e", "MCP_PROFILE_DIR="+containerProfileDir)
		}
		return append(args, image)
	}

	if err := startContainer(ctx, e, name, runArgs, hostPort, reused); err != nil {
		return fmt.Errorf("starting %s: %w", name, err)
	}

	port, err := publishedPort(ctx, d, name)
	if err != nil {
		// The server most likely exited at startup; its logs say why.
		printLogs(ctx, e, name)
		return fmt.Errorf("%w; container %s is kept for inspection (task docker:down removes it)", err, name)
	}

	healthURL := "http://127.0.0.1:" + port + "/health"
	fmt.Fprintf(e.stdout, "waiting for %s\n", healthURL)
	if err := waitHealthy(ctx, e, healthURL); err != nil {
		printLogs(ctx, e, name)
		return fmt.Errorf("%w; container %s is kept for inspection (task docker:down removes it)", err, name)
	}

	fmt.Fprintf(e.stdout, "deployment %s is up\nMCP endpoint: http://127.0.0.1:%s/mcp\n", name, port)
	return nil
}

// resolveConfig returns the absolute path of the file --config names, or ""
// when it names none. A missing file or a directory is an error.
func resolveConfig(e *env, config string) (string, error) {
	if config == "" {
		return "", nil
	}
	abs, err := filepath.Abs(config)
	if err != nil {
		return "", fmt.Errorf("config %s: %w", config, err)
	}
	info, err := e.stat(abs)
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("config %s is a directory, not a file", abs)
	}
	return abs, nil
}

// resolveSeccomp returns the absolute path of the checkout's seccomp profile.
// A missing file or a directory is an error naming the path: without the
// profile Chromium's sandbox cannot start in the container.
func resolveSeccomp(e *env, root string) (string, error) {
	abs, err := filepath.Abs(filepath.Join(root, seccompProfile))
	if err != nil {
		return "", fmt.Errorf("seccomp profile %s: %w", seccompProfile, err)
	}
	info, err := e.stat(abs)
	if err != nil {
		return "", fmt.Errorf("seccomp profile %s, which Chromium's sandbox needs in the container: %w", abs, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("seccomp profile %s is a directory, not a file", abs)
	}
	return abs, nil
}

// memoryPattern is a size as docker run's --memory reads it: a number,
// optionally with a fraction, and an optional unit (b, k, m, g, t, p, with
// an optional i and b after it), case-insensitive.
var memoryPattern = regexp.MustCompile(`^(\d+(?:\.\d+)?) ?([kKmMgGtTpP])?[iI]?[bB]?$`)

// cpusPattern is a non-negative decimal with at most nine fractional
// digits, the precision docker run's --cpus keeps.
var cpusPattern = regexp.MustCompile(`^\d+(?:\.\d{1,9})?$`)

// checkLimits reports the first of o's limits docker run would refuse, or
// that would leave the container without the limit: a memory under 6 MiB or
// in no unit Docker reads, CPUs under 0.01, or a pid limit that is not a
// positive integer. It returns the CPU limit as a number. The upper bound on
// CPUs depends on the Docker host, so fitCPUs checks it.
func checkLimits(o upOptions) (float64, error) {
	m := memoryPattern.FindStringSubmatch(o.Memory)
	if m == nil {
		return 0, fmt.Errorf("--memory %q must be a size such as 4g, 1536m, or 1073741824", o.Memory)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("--memory %q must be a size such as 4g, 1536m, or 1073741824", o.Memory)
	}
	unit := map[string]float64{"": 1, "k": 1 << 10, "m": 1 << 20, "g": 1 << 30, "t": 1 << 40, "p": 1 << 50}[strings.ToLower(m[2])]
	if n*unit < minMemoryBytes {
		return 0, fmt.Errorf("--memory %q is under Docker's minimum of 6m", o.Memory)
	}
	if !cpusPattern.MatchString(o.CPUs) {
		return 0, fmt.Errorf("--cpus %q must be a number such as 2 or 1.5", o.CPUs)
	}
	cpus, err := strconv.ParseFloat(o.CPUs, 64)
	if err != nil || cpus < 0.01 {
		return 0, fmt.Errorf("--cpus %q must be at least 0.01", o.CPUs)
	}
	if p, err := strconv.Atoi(o.PidsLimit); err != nil || p < 1 {
		return 0, fmt.Errorf("--pids-limit %q must be a positive integer", o.PidsLimit)
	}
	return cpus, nil
}

// hostCPUs returns the number of CPUs the Docker daemon's host has, the most
// docker run accepts for --cpus.
func hostCPUs(ctx context.Context, d Docker) (int, error) {
	out, err := d.Output(ctx, "info", "--format", "{{.NCPU}}")
	if err != nil {
		return 0, fmt.Errorf("reading the Docker host's CPU count: %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("docker info reported the CPU count %q, not a positive integer", strings.TrimSpace(out))
	}
	return n, nil
}

// fitCPUs returns the CPU limit to run the deployment with. A --cpus over the
// Docker host's CPU count is an error, since docker run would refuse it; the
// default is lowered to the host's count, with a note.
func fitCPUs(ctx context.Context, e *env, o upOptions) (string, error) {
	n, err := hostCPUs(ctx, e.docker)
	if err != nil {
		return "", err
	}
	if o.cpuLimit <= float64(n) {
		return o.CPUs, nil
	}
	if o.CPUsSet {
		return "", fmt.Errorf("--cpus %s is over the Docker host's CPU count of %d, which docker run refuses; pass --cpus %d or less", o.CPUs, n, n)
	}
	fmt.Fprintf(e.stdout, "the Docker host's CPU count is %d; limiting the deployment to %d rather than the default %s\n", n, n, o.CPUs)
	return strconv.Itoa(n), nil
}

// startContainer runs the container name with runArgs(hostPort). When the
// port cannot be bound it removes the container docker run created, and when
// hostPort was reused rather than pinned it tries once more on an assigned
// port.
func startContainer(ctx context.Context, e *env, name string, runArgs func(hostPort string) []string, hostPort string, reused bool) error {
	for {
		_, err := e.docker.Output(ctx, runArgs(hostPort)...)
		if err == nil || !isBindError(err) {
			return err
		}
		// docker run created the container before the bind failed; remove it
		// so nothing is left holding the name.
		if _, rmErr := e.docker.Output(ctx, "rm", "-f", name); rmErr != nil {
			fmt.Fprintf(e.stderr, "warning: could not remove %s after the bind failure: %v\n", name, rmErr)
		}
		if !reused || hostPort == "" {
			return err
		}
		fmt.Fprintf(e.stdout, "port %s is no longer free; publishing on an assigned port\n", hostPort)
		hostPort = ""
	}
}

// printLogs prints the last logTail log lines of the container name.
func printLogs(ctx context.Context, e *env, name string) {
	logs, err := e.docker.Output(ctx, "logs", "--tail", strconv.Itoa(logTail), name)
	if err != nil {
		fmt.Fprintf(e.stderr, "could not read the logs of %s: %v\n", name, err)
		return
	}
	fmt.Fprintf(e.stderr, "last %d log lines of %s:\n%s", logTail, name, logs)
}

// findOwn returns this checkout's deployment from deps, or nil for none. A
// labelled container with this checkout's name but another checkout's path
// is an error, since up must not replace it.
func findOwn(deps []deployment, name, root, goos string) (*deployment, error) {
	for i := range deps {
		dep := &deps[i]
		if dep.Name != name {
			continue
		}
		if !samePath(dep.Checkout, root, goos) {
			return nil, fmt.Errorf("container %s belongs to checkout %s, not %s; leaving it alone", name, dep.Checkout, root)
		}
		return dep, nil
	}
	return nil, nil
}

// portHolders returns the running containers, other than name, that publish
// host port port.
func portHolders(ctx context.Context, d Docker, port int, name string) ([]string, error) {
	out, err := d.Output(ctx, "ps", "--filter", "publish="+strconv.Itoa(port), "--format", "{{.Names}}")
	if err != nil {
		return nil, fmt.Errorf("checking port %d: %w", port, err)
	}
	var holders []string
	for _, n := range strings.Fields(out) {
		if n != name {
			holders = append(holders, n)
		}
	}
	return holders, nil
}

// bindErrors are the messages docker run fails with when it cannot publish a
// port: another container holds it, a host process holds it (Linux and WSL
// engines), or Docker Desktop cannot expose it.
var bindErrors = []string{"port is already allocated", "address already in use", "Ports are not available"}

// isBindError reports whether err is docker run failing to publish a port.
func isBindError(err error) bool {
	msg := err.Error()
	for _, m := range bindErrors {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// publishedPort returns the host port the container name publishes for the
// server's port, as docker port reports it.
func publishedPort(ctx context.Context, d Docker, name string) (string, error) {
	out, err := d.Output(ctx, "port", name, containerPort)
	if err != nil {
		return "", fmt.Errorf("reading the published port of %s: %w", name, err)
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		i := strings.LastIndex(line, ":")
		if i < 0 {
			continue
		}
		if p, err := strconv.Atoi(line[i+1:]); err == nil && p > 0 {
			return line[i+1:], nil
		}
	}
	return "", fmt.Errorf("docker port %s %s reported no host port: %q", name, containerPort, strings.TrimSpace(out))
}

// errUnhealthy reports that /health did not answer 200 in time.
var errUnhealthy = errors.New("health check timed out")

// waitHealthy probes url until it answers 200, for up to healthTimeout.
func waitHealthy(ctx context.Context, e *env, url string) error {
	deadline := e.now().Add(healthTimeout)
	var last string
	for {
		code, err := e.probe(ctx, url)
		if err == nil && code == 200 {
			return nil
		}
		if err != nil {
			last = err.Error()
		} else {
			last = "status " + strconv.Itoa(code)
		}
		if !e.now().Before(deadline) {
			return fmt.Errorf("%w: %s did not answer 200 within %s (last: %s)", errUnhealthy, url, healthTimeout, last)
		}
		if err := e.sleep(ctx, healthInterval); err != nil {
			return err
		}
	}
}

// removeUnusedImage removes imageID, the image a replaced container ran,
// unless tag still names it (an unchanged rebuild) or a container still uses
// it. A failure is only reported.
func removeUnusedImage(ctx context.Context, e *env, imageID, tag string) {
	if imageID == "" {
		return
	}
	if current, err := e.docker.Output(ctx, "image", "inspect", "--format", "{{.Id}}", tag); err == nil && strings.TrimSpace(current) == imageID {
		return
	}
	out, err := e.docker.Output(ctx, "ps", "-a", "-q", "--filter", "ancestor="+imageID)
	if err != nil {
		fmt.Fprintf(e.stderr, "warning: could not check whether the previous image is in use: %v\n", err)
		return
	}
	if strings.TrimSpace(out) != "" {
		return
	}
	if _, err := e.docker.Output(ctx, "rmi", imageID); err != nil {
		fmt.Fprintf(e.stderr, "warning: could not remove the previous image %s: %v\n", imageID, err)
	}
}
