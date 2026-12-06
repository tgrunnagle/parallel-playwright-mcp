package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeContainer is a container in fakeDocker's state.
type fakeContainer struct {
	ID       string
	Name     string
	Image    string // the reference it was run from
	ImageID  string
	Labels   map[string]string
	HostPort string // "" while it publishes nothing
	Pinned   bool   // whether -p named the host port
	Running  bool
}

// fakeDocker is an in-memory Docker daemon covering the commands devdocker
// issues. It binds no real ports.
type fakeDocker struct {
	t          *testing.T
	containers []*fakeContainer
	images     map[string]string // tag -> image ID
	imageIDs   map[string]bool   // every image ID the daemon holds
	volumes    map[string]bool   // every named volume the daemon holds
	calls      [][]string
	nextID     int
	nextPort   int
	// failAll, when set, fails every command with it.
	failAll error
	// fail, when set, is asked about every command before it runs; a non-nil
	// result fails that command without effect.
	fail func(args []string) error
	// buildID, when set, is the image ID every build produces, as an
	// unchanged rebuild does.
	buildID string
	// bindError, when set, is the message docker run fails with whenever it
	// publishes a host port another running container holds.
	bindError string
	// failRun, when set, fails the next docker run with it after the
	// container is created.
	failRun error
	// ncpu is the CPU count docker info reports for the host.
	ncpu int
	// info, when set, is what docker info prints in place of ncpu.
	info *string
}

func newFakeDocker(t *testing.T) *fakeDocker {
	return &fakeDocker{
		t:         t,
		images:    map[string]string{},
		imageIDs:  map[string]bool{},
		volumes:   map[string]bool{},
		nextPort:  49199,
		ncpu:      8,
		bindError: "Bind for 127.0.0.1:%s failed: port is already allocated",
	}
}

// add puts a container into the fake's state and returns it.
func (f *fakeDocker) add(c *fakeContainer) *fakeContainer {
	f.nextID++
	if c.ID == "" {
		c.ID = fmt.Sprintf("%064d", f.nextID)
	}
	if c.ImageID == "" {
		c.ImageID = "sha256:pre" + strconv.Itoa(f.nextID)
	}
	f.imageIDs[c.ImageID] = true
	if c.Labels == nil {
		c.Labels = map[string]string{}
	}
	f.containers = append(f.containers, c)
	return c
}

// addDeployment adds a running labelled deployment for checkout as seen on
// goos, with its image tag.
func (f *fakeDocker) addDeployment(checkout, goos, hostPort string, created time.Time) *fakeContainer {
	name := DeploymentName(checkout, goos)
	c := f.add(&fakeContainer{
		Name:  name,
		Image: ImageTag(name),
		Labels: map[string]string{
			LabelCheckout: checkout,
			LabelOS:       goos,
			LabelCreated:  strconv.FormatInt(created.Unix(), 10),
		},
		HostPort: hostPort,
		Running:  true,
	})
	f.images[ImageTag(name)] = c.ImageID
	return c
}

func (f *fakeDocker) find(name string) *fakeContainer {
	for _, c := range f.containers {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// commands returns the calls as space-joined strings.
func (f *fakeDocker) commands() []string {
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = strings.Join(c, " ")
	}
	return out
}

// mutating returns the calls that change a container: rm, stop, kill,
// rename, and run.
func (f *fakeDocker) mutating() [][]string {
	var out [][]string
	for _, c := range f.calls {
		switch c[0] {
		case "rm", "stop", "kill", "rename", "run":
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeDocker) Stream(ctx context.Context, args ...string) error {
	_, err := f.Output(ctx, args...)
	return err
}

func (f *fakeDocker) Output(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	if f.failAll != nil {
		return "", f.failAll
	}
	if f.fail != nil {
		if err := f.fail(args); err != nil {
			return "", err
		}
	}
	switch args[0] {
	case "ps":
		return f.ps(args[1:])
	case "inspect":
		return f.inspect(args[1:])
	case "image":
		if args[1] == "inspect" {
			ref := args[len(args)-1]
			if id, ok := f.images[ref]; ok {
				return id + "\n", nil
			}
			return "", fmt.Errorf("docker image inspect: Error response from daemon: No such image: %s", ref)
		}
	case "build":
		tag := flagValue(args, "-t")
		f.nextID++
		id := f.buildID
		if id == "" {
			id = "sha256:built" + strconv.Itoa(f.nextID)
		}
		f.images[tag] = id
		f.imageIDs[id] = true
		return "", nil
	case "run":
		return f.run(args[1:])
	case "rm":
		name := args[len(args)-1]
		for i, c := range f.containers {
			if c.Name == name || c.ID == name {
				f.containers = append(f.containers[:i], f.containers[i+1:]...)
				return name + "\n", nil
			}
		}
		return "", fmt.Errorf("docker rm: Error response from daemon: No such container: %s", name)
	case "rmi":
		ref := args[1]
		if id, ok := f.images[ref]; ok {
			delete(f.images, ref)
			for _, other := range f.images {
				if other == id {
					return "Untagged: " + ref + "\n", nil
				}
			}
			delete(f.imageIDs, id)
			return "Untagged: " + ref + "\nDeleted: " + id + "\n", nil
		}
		if !f.imageIDs[ref] {
			return "", fmt.Errorf("docker rmi: Error response from daemon: No such image: %s", ref)
		}
		for tag, id := range f.images {
			if id == ref {
				delete(f.images, tag)
			}
		}
		delete(f.imageIDs, ref)
		return "Deleted: " + ref + "\n", nil
	case "port":
		c := f.find(args[1])
		if c == nil || c.HostPort == "" {
			return "", fmt.Errorf("docker port: no public port '3000/tcp' published for %s", args[1])
		}
		return "127.0.0.1:" + c.HostPort + "\n", nil
	case "logs":
		return "server log line\n", nil
	case "info":
		if f.info != nil {
			return *f.info, nil
		}
		return strconv.Itoa(f.ncpu) + "\n", nil
	case "volume":
		if args[1] == "ls" {
			// --filter name= matches a part of the name, as Docker's does.
			part := strings.TrimPrefix(flagValue(args, "--filter"), "name=")
			var b strings.Builder
			for v := range f.volumes {
				if strings.Contains(v, part) {
					b.WriteString(v + "\n")
				}
			}
			return b.String(), nil
		}
	}
	f.t.Fatalf("fakeDocker: unexpected command %q", strings.Join(args, " "))
	return "", nil
}

func (f *fakeDocker) ps(args []string) (string, error) {
	all := false
	var filters []string
	format := "{{.ID}}"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-a":
			all = true
		case "-q":
			format = "{{.ID}}"
		case "--no-trunc":
		case "--filter":
			i++
			filters = append(filters, args[i])
		case "--format":
			i++
			format = args[i]
		}
	}
	var b strings.Builder
	for _, c := range f.containers {
		if !all && !c.Running {
			continue
		}
		match := true
		for _, flt := range filters {
			key, val, _ := strings.Cut(flt, "=")
			switch key {
			case "label":
				_, match = c.Labels[val]
			case "publish":
				match = c.Running && c.HostPort == val
			case "ancestor":
				match = c.ImageID == val || c.Image == val
			default:
				f.t.Fatalf("fakeDocker: unexpected ps filter %q", flt)
			}
			if !match {
				break
			}
		}
		if !match {
			continue
		}
		line := strings.NewReplacer("{{.ID}}", c.ID, "{{.Names}}", c.Name, "{{.Image}}", c.Image).Replace(format)
		b.WriteString(line + "\n")
	}
	return b.String(), nil
}

func (f *fakeDocker) inspect(ids []string) (string, error) {
	var out []map[string]any
	for _, id := range ids {
		var c *fakeContainer
		for _, x := range f.containers {
			if x.ID == id {
				c = x
			}
		}
		if c == nil {
			return "", fmt.Errorf("docker inspect: Error: No such object: %s", id)
		}
		ports := map[string]any{}
		if c.Running && c.HostPort != "" {
			ports["3000/tcp"] = []map[string]string{{"HostIp": "127.0.0.1", "HostPort": c.HostPort}}
		}
		binding := ""
		if c.Pinned {
			binding = c.HostPort
		}
		out = append(out, map[string]any{
			"Id":     c.ID,
			"Name":   "/" + c.Name,
			"Image":  c.ImageID,
			"Config": map[string]any{"Labels": c.Labels, "Image": c.Image},
			"State":  map[string]any{"Running": c.Running},
			"HostConfig": map[string]any{"PortBindings": map[string]any{
				"3000/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": binding}},
			}},
			"NetworkSettings": map[string]any{"Ports": ports},
		})
	}
	data, err := json.Marshal(out)
	return string(data), err
}

func (f *fakeDocker) run(args []string) (string, error) {
	c := &fakeContainer{Labels: map[string]string{}}
	publish := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-d", "--init", "--read-only":
		case "--name":
			i++
			c.Name = args[i]
		case "--restart", "-e", "--cap-drop", "--security-opt", "--tmpfs", "--memory", "--memory-swap", "--cpus", "--pids-limit":
			i++
		case "-v":
			i++
			// A source that is a name rather than a path is a named volume,
			// which docker run creates when it is missing.
			if src, _, _ := strings.Cut(args[i], ":"); volumeName.MatchString(src) {
				f.volumes[src] = true
			}
		case "--label":
			i++
			k, v, _ := strings.Cut(args[i], "=")
			c.Labels[k] = v
		case "-p":
			i++
			publish = args[i]
		default:
			c.Image = args[i]
		}
	}
	if f.find(c.Name) != nil {
		return "", fmt.Errorf(`docker run: Error response from daemon: Conflict. The container name "/%s" is already in use`, c.Name)
	}
	c.ImageID = f.images[c.Image]
	f.add(c)
	if f.failRun != nil {
		err := f.failRun
		f.failRun = nil
		return "", err
	}
	parts := strings.Split(publish, ":")
	if len(parts) != 3 || parts[0] != "127.0.0.1" || parts[2] != "3000" {
		f.t.Fatalf("fakeDocker: unexpected -p %q", publish)
	}
	if parts[1] == "" {
		f.nextPort++
		c.HostPort = strconv.Itoa(f.nextPort)
	} else {
		for _, other := range f.containers {
			if other != c && other.Running && other.HostPort == parts[1] {
				return "", fmt.Errorf("docker run: Error response from daemon: "+f.bindError, parts[1])
			}
		}
		c.HostPort = parts[1]
		c.Pinned = true
	}
	c.Running = true
	return c.ID + "\n", nil
}

// volumeName is the form of a Docker named volume.
var volumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`)

// flagValue returns the value after flag in args, or "".
func flagValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

// flagValues returns every value after flag in args.
func flagValues(args []string, flag string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			out = append(out, args[i+1])
		}
	}
	return out
}

// lastCall returns the last call whose first argument is sub, or nil.
func (f *fakeDocker) lastCall(sub string) []string {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i][0] == sub {
			return f.calls[i]
		}
	}
	return nil
}

// fakeClock is a clock that moves only when sleep is called.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	return nil
}

// testEnv returns an env on f for goos, with a fake clock, a probe that
// answers 200, and output captured in the returned buffers.
func testEnv(f *fakeDocker, goos string) (*env, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	return &env{
		docker: f,
		stdout: &stdout,
		stderr: &stderr,
		goos:   goos,
		now:    clock.now,
		sleep:  clock.sleep,
		probe:  func(context.Context, string) (int, error) { return 200, nil },
		stat: func(path string) (os.FileInfo, error) {
			if strings.HasSuffix(filepath.ToSlash(path), "/"+seccompProfile) {
				return fakeFile{name: filepath.Base(path)}, nil
			}
			return nil, errors.New("stat not expected in this test")
		},
	}, &stdout, &stderr
}

// fakeFile is the FileInfo testEnv's stat returns for a checkout's seccomp
// profile.
type fakeFile struct{ name string }

func (f fakeFile) Name() string       { return f.name }
func (f fakeFile) Size() int64        { return 1 }
func (f fakeFile) Mode() fs.FileMode  { return 0o644 }
func (f fakeFile) ModTime() time.Time { return time.Time{} }
func (f fakeFile) IsDir() bool        { return false }
func (f fakeFile) Sys() any           { return nil }

// checkoutRoot returns a new checkout directory holding a seccomp profile,
// for tests that stat with os.Stat.
func checkoutRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(seccompProfile))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}
