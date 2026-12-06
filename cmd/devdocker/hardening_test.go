package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// wantHardened is every hardened run flag with the given limits, for the
// checkout winRoot.
func wantHardened(t *testing.T, memory, cpus, pids string) []string {
	t.Helper()
	// up resolves the profile with the running OS's filepath, as the Docker
	// CLI it runs reads it.
	seccomp, err := filepath.Abs(filepath.Join(winRoot, filepath.FromSlash(seccompProfile)))
	if err != nil {
		t.Fatal(err)
	}
	return []string{
		"--init",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--security-opt", "seccomp=" + seccomp,
		"--read-only",
		"--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=1g",
		"--tmpfs", "/home/mcpuser:rw,nosuid,nodev,noexec,size=64m,uid=10001,gid=10001,mode=0700",
		"--memory", memory,
		"--memory-swap", memory,
		"--cpus", cpus,
		"--pids-limit", pids,
	}
}

// hardenedOf returns the run call's arguments from --init through the value
// of --pids-limit, where up places the hardened run flags.
func hardenedOf(t *testing.T, runCall []string) []string {
	t.Helper()
	start := slices.Index(runCall, "--init")
	end := slices.Index(runCall, "--pids-limit")
	if start < 0 || end < 0 || end+1 >= len(runCall) {
		t.Fatalf("run call lacks --init or --pids-limit: %q", runCall)
	}
	return runCall[start : end+2]
}

func TestUpHardenedFlags(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
		want  []string
	}{
		{"default limits", nil, wantHardened(t, "4g", "2", "4096")},
		{"limits from flags", []string{"--memory", "1g", "--cpus", "1", "--pids-limit", "512"}, wantHardened(t, "1g", "1", "512")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, stderr := testEnv(f, "windows")

			if code := run(context.Background(), upArgs(winRoot, tc.extra...), e); code != 0 {
				t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
			}
			runCall := f.lastCall("run")
			if got := hardenedOf(t, runCall); !slices.Equal(got, tc.want) {
				t.Errorf("hardened run flags = %q, want %q", got, tc.want)
			}
			if got := flagValue(runCall, "--restart"); got != "unless-stopped" {
				t.Errorf("--restart = %q, want unless-stopped", got)
			}
		})
	}
}

// TestUpHardenedFlagsRealProfile checks the hardened run flags for a
// checkout whose seccomp profile os.Stat finds.
func TestUpHardenedFlagsRealProfile(t *testing.T) {
	f := newFakeDocker(t)
	e, _, stderr := testEnv(f, "windows")
	e.stat = os.Stat
	root := checkoutRoot(t)

	if code := run(context.Background(), []string{"up", "--root", root}, e); code != 0 {
		t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
	}
	runCall := f.lastCall("run")
	want := "seccomp=" + filepath.Join(root, filepath.FromSlash(seccompProfile))
	if got := flagValues(runCall, "--security-opt"); !slices.Equal(got, []string{"no-new-privileges", want}) {
		t.Errorf("--security-opt = %q, want no-new-privileges and %s", got, want)
	}
	for flag, want := range map[string]string{"--memory": "4g", "--memory-swap": "4g", "--cpus": "2", "--pids-limit": "4096", "--cap-drop": "ALL"} {
		if got := flagValue(runCall, flag); got != want {
			t.Errorf("%s = %q, want %q", flag, got, want)
		}
	}
	for _, flag := range []string{"--init", "--read-only"} {
		if !slices.Contains(runCall, flag) {
			t.Errorf("run call lacks %s: %q", flag, runCall)
		}
	}
}

func TestUpLimitUsageErrors(t *testing.T) {
	for _, extra := range [][]string{
		{"--memory", ""},
		{"--memory", "lots"},
		{"--memory", "4x"},
		{"--memory", "-1g"},
		{"--memory", "5m"},
		{"--memory", "4096"},
		{"--cpus", ""},
		{"--cpus", "two"},
		{"--cpus", "0"},
		{"--cpus", "0.001"},
		{"--cpus", "-1"},
		{"--cpus", "1.0000000001"},
		{"--pids-limit", ""},
		{"--pids-limit", "0"},
		{"--pids-limit", "-1"},
		{"--pids-limit", "1.5"},
		{"--profiles=maybe"},
	} {
		t.Run(strings.Join(extra, " "), func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, _ := testEnv(f, "windows")
			code := run(context.Background(), upArgs(winRoot, extra...), e)
			if code == 0 {
				t.Errorf("up %q exit = 0, want a usage error", extra)
			}
			if len(f.calls) != 0 {
				t.Errorf("up %q issued %q, want nothing", extra, f.commands())
			}
		})
	}

	for _, extra := range [][]string{
		{"--memory", "6m"},
		{"--memory", "1.5g"},
		{"--memory", "1536MiB"},
		{"--memory", "8G"},
		{"--memory", "1073741824"},
		{"--cpus", "0.01"},
		{"--cpus", "1.5"},
		{"--cpus", "1.123456789"},
		{"--pids-limit", "1"},
	} {
		t.Run("accepts "+strings.Join(extra, " "), func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, stderr := testEnv(f, "windows")
			if code := run(context.Background(), upArgs(winRoot, extra...), e); code != 0 {
				t.Errorf("up %q exit = %d, want 0; stderr: %s", extra, code, stderr)
			}
		})
	}
}

func TestUpCPUsHostCount(t *testing.T) {
	t.Run("a --cpus over the host's count fails before anything changes", func(t *testing.T) {
		f := newFakeDocker(t)
		f.ncpu = 1
		e, _, stderr := testEnv(f, "windows")
		own := f.addDeployment(winRoot, "windows", "49301", e.now())
		if code := run(context.Background(), upArgs(winRoot, "--cpus", "2"), e); code == 0 {
			t.Fatal("up exit = 0, want an error")
		}
		if !strings.Contains(stderr.String(), "--cpus 2 is over the Docker host's CPU count of 1") {
			t.Errorf("stderr = %q, want it to name the host's CPU count", stderr)
		}
		if got := f.mutating(); len(got) != 0 {
			t.Errorf("up issued %q, want no container changed", got)
		}
		if f.lastCall("build") != nil {
			t.Error("up built the image, want it to stop first")
		}
		if c := f.find(own.Name); c == nil || !c.Running {
			t.Errorf("the previous deployment %s is gone or stopped", own.Name)
		}
	})

	t.Run("the default is lowered to the host's count", func(t *testing.T) {
		f := newFakeDocker(t)
		f.ncpu = 1
		e, stdout, stderr := testEnv(f, "windows")
		if code := run(context.Background(), upArgs(winRoot), e); code != 0 {
			t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
		}
		if got := flagValue(f.lastCall("run"), "--cpus"); got != "1" {
			t.Errorf("--cpus = %q, want 1", got)
		}
		if !strings.Contains(stdout.String(), "the Docker host's CPU count is 1; limiting the deployment to 1") {
			t.Errorf("stdout = %q, want a note on the lowered limit", stdout)
		}
	})

	for _, cpus := range []string{"2", "1.5"} {
		t.Run("--cpus "+cpus+" on a 2-CPU host is kept", func(t *testing.T) {
			f := newFakeDocker(t)
			f.ncpu = 2
			e, _, stderr := testEnv(f, "windows")
			if code := run(context.Background(), upArgs(winRoot, "--cpus", cpus), e); code != 0 {
				t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
			}
			if got := flagValue(f.lastCall("run"), "--cpus"); got != cpus {
				t.Errorf("--cpus = %q, want %s", got, cpus)
			}
		})
	}

	for _, out := range []string{"0\n", "\n", "many\n"} {
		t.Run(fmt.Sprintf("docker info printing %q fails before anything changes", out), func(t *testing.T) {
			f := newFakeDocker(t)
			f.info = &out
			e, _, stderr := testEnv(f, "windows")
			if code := run(context.Background(), upArgs(winRoot), e); code == 0 {
				t.Fatal("up exit = 0, want an error")
			}
			if !strings.Contains(stderr.String(), "not a positive integer") {
				t.Errorf("stderr = %q, want the CPU count refused", stderr)
			}
			if f.lastCall("build") != nil || len(f.mutating()) != 0 {
				t.Errorf("up issued %q, want no build or container change", f.commands())
			}
		})
	}

	t.Run("a failed docker info fails before anything changes", func(t *testing.T) {
		f := newFakeDocker(t)
		f.fail = func(args []string) error {
			if args[0] == "info" {
				return errorString("docker info: Cannot connect to the Docker daemon")
			}
			return nil
		}
		e, _, stderr := testEnv(f, "windows")
		if code := run(context.Background(), upArgs(winRoot), e); code == 0 {
			t.Fatal("up exit = 0, want an error")
		}
		if !strings.Contains(stderr.String(), "reading the Docker host's CPU count") {
			t.Errorf("stderr = %q, want the docker info failure", stderr)
		}
		if f.lastCall("build") != nil || len(f.mutating()) != 0 {
			t.Errorf("up issued %q, want no build or container change", f.commands())
		}
	})
}

func TestUpProfilesVolume(t *testing.T) {
	name := DeploymentName(winRoot, "windows")
	volume := name + "-profiles"
	mount := volume + ":" + containerProfileDir
	env := "MCP_PROFILE_DIR=" + containerProfileDir

	t.Run("--profiles mounts the volume and sets MCP_PROFILE_DIR", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, "windows")
		if code := run(context.Background(), upArgs(winRoot, "--profiles"), e); code != 0 {
			t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
		}
		runCall := f.lastCall("run")
		if got := flagValues(runCall, "-v"); !slices.Equal(got, []string{mount}) {
			t.Errorf("-v = %q, want %q", got, mount)
		}
		if got := flagValues(runCall, "-e"); !slices.Contains(got, env) {
			t.Errorf("-e = %q, want %s", got, env)
		}
		if !f.volumes[volume] {
			t.Errorf("volume %s was not created", volume)
		}
	})

	t.Run("the Taskfile's --profiles=true does the same", func(t *testing.T) {
		f := newFakeDocker(t)
		e, _, stderr := testEnv(f, "windows")
		if code := run(context.Background(), upArgs(winRoot, "--profiles=true"), e); code != 0 {
			t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
		}
		if got := flagValues(f.lastCall("run"), "-v"); !slices.Equal(got, []string{mount}) {
			t.Errorf("-v = %q, want %q", got, mount)
		}
	})

	for _, extra := range [][]string{nil, {"--profiles=false"}} {
		t.Run("without it neither is present "+strings.Join(extra, " "), func(t *testing.T) {
			f := newFakeDocker(t)
			e, _, stderr := testEnv(f, "windows")
			if code := run(context.Background(), upArgs(winRoot, extra...), e); code != 0 {
				t.Fatalf("up exit = %d, want 0; stderr: %s", code, stderr)
			}
			runCall := f.lastCall("run")
			if got := flagValues(runCall, "-v"); len(got) != 0 {
				t.Errorf("-v = %q, want none", got)
			}
			for _, v := range flagValues(runCall, "-e") {
				if strings.HasPrefix(v, "MCP_PROFILE_DIR=") {
					t.Errorf("-e %q without --profiles", v)
				}
			}
		})
	}
}

func TestDownKeepsVolume(t *testing.T) {
	volumeCalls := func(f *fakeDocker) []string {
		var out []string
		for _, c := range f.calls {
			if c[0] == "volume" && c[1] != "ls" {
				out = append(out, strings.Join(c, " "))
			}
		}
		return out
	}

	t.Run("down removes no volume and names the kept one", func(t *testing.T) {
		f := newFakeDocker(t)
		e, stdout, stderr := testEnv(f, "windows")
		if code := run(context.Background(), upArgs(winRoot, "--profiles"), e); code != 0 {
			t.Fatalf("up exit = %d; stderr: %s", code, stderr)
		}
		volume := DeploymentName(winRoot, "windows") + "-profiles"

		if code := run(context.Background(), []string{"down", "--root", winRoot}, e); code != 0 {
			t.Fatalf("down exit = %d; stderr: %s", code, stderr)
		}
		if got := volumeCalls(f); len(got) != 0 {
			t.Errorf("down issued %q, want no volume removal", got)
		}
		if !f.volumes[volume] {
			t.Errorf("volume %s is gone", volume)
		}
		if !strings.Contains(stdout.String(), "kept the profile volume "+volume) {
			t.Errorf("stdout = %q, want it to name the kept volume %s", stdout, volume)
		}
	})

	t.Run("down names no volume when there is none", func(t *testing.T) {
		f := newFakeDocker(t)
		e, stdout, stderr := testEnv(f, "windows")
		f.addDeployment(winRoot, "windows", "49301", e.now())
		if code := run(context.Background(), []string{"down", "--root", winRoot}, e); code != 0 {
			t.Fatalf("down exit = %d; stderr: %s", code, stderr)
		}
		if strings.Contains(stdout.String(), "volume") {
			t.Errorf("stdout = %q, want no volume named", stdout)
		}
	})

	t.Run("a failed volume listing is only a warning", func(t *testing.T) {
		f := newFakeDocker(t)
		e, stdout, stderr := testEnv(f, "windows")
		own := f.addDeployment(winRoot, "windows", "49301", e.now())
		f.fail = func(args []string) error {
			if args[0] == "volume" {
				return errorString("docker volume: Error response from daemon: boom")
			}
			return nil
		}
		if code := run(context.Background(), []string{"down", "--root", winRoot}, e); code != 0 {
			t.Fatalf("down exit = %d; stderr: %s", code, stderr)
		}
		if !strings.Contains(stdout.String(), "removed "+own.Name) || !strings.Contains(stderr.String(), "could not check for the profile volume") {
			t.Errorf("stdout = %q, stderr = %q, want the removal and a warning", stdout, stderr)
		}
	})

	t.Run("gc --yes removes no volume and names the kept one", func(t *testing.T) {
		fx := newGCFixture(t)
		volume := fx.orphan.Name + "-profiles"
		fx.f.volumes[volume] = true

		code, out := fx.gc(t, "--yes")
		if code != 0 {
			t.Fatalf("gc exit = %d", code)
		}
		if got := volumeCalls(fx.f); len(got) != 0 {
			t.Errorf("gc issued %q, want no volume removal", got)
		}
		if !strings.Contains(out, "kept the profile volume "+volume) {
			t.Errorf("stdout = %q, want it to name the kept volume %s", out, volume)
		}
	})
}

// errorString is an error with a fixed message.
type errorString string

func (e errorString) Error() string { return string(e) }

// seccompRule is one rule of a seccomp profile.
type seccompRule struct {
	Names    []string        `json:"names"`
	Action   string          `json:"action"`
	Args     json.RawMessage `json:"args"`
	Includes json.RawMessage `json:"includes"`
	Excludes json.RawMessage `json:"excludes"`
}

func TestSeccompProfile(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(seccompProfile)))
	if err != nil {
		t.Fatal(err)
	}
	var profile struct {
		DefaultAction string        `json:"defaultAction"`
		Syscalls      []seccompRule `json:"syscalls"`
	}
	if err := json.Unmarshal(data, &profile); err != nil {
		t.Fatalf("parse %s: %v", seccompProfile, err)
	}
	if profile.DefaultAction != "SCMP_ACT_ERRNO" {
		t.Errorf("defaultAction = %q, want SCMP_ACT_ERRNO", profile.DefaultAction)
	}
	if len(profile.Syscalls) < 2 {
		t.Fatalf("%d rules, want Docker's default profile behind the first", len(profile.Syscalls))
	}
	first := profile.Syscalls[0]
	if want := []string{"clone", "unshare", "chroot"}; !slices.Equal(first.Names, want) {
		t.Errorf("first rule names = %q, want %q", first.Names, want)
	}
	if first.Action != "SCMP_ACT_ALLOW" {
		t.Errorf("first rule action = %q, want SCMP_ACT_ALLOW", first.Action)
	}
	for field, raw := range map[string]json.RawMessage{"args": first.Args, "includes": first.Includes, "excludes": first.Excludes} {
		if len(raw) != 0 {
			t.Errorf("first rule has %s %s, want none: it allows its calls without conditions", field, raw)
		}
	}
}

// readmeDockerRun returns the first docker run command in a bash block of
// readme that carries --security-opt, with continuation lines joined, split
// into words.
func readmeDockerRun(readme string) []string {
	readme = strings.ReplaceAll(readme, "\r\n", "\n")
	inBlock := false
	var cmd strings.Builder
	for _, line := range strings.Split(readme, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inBlock = !inBlock
			cmd.Reset()
			continue
		}
		if !inBlock {
			continue
		}
		if cmd.Len() == 0 && !strings.HasPrefix(trimmed, "docker run ") {
			continue
		}
		cmd.WriteString(strings.TrimSuffix(trimmed, `\`) + " ")
		if strings.HasSuffix(trimmed, `\`) {
			continue
		}
		if words := strings.Fields(cmd.String()); slices.Contains(words, "--security-opt") {
			return words
		}
		cmd.Reset()
	}
	return nil
}

// flagPair is a command-line flag and its value, "" for a flag that takes
// none.
type flagPair struct{ flag, value string }

// flagPairs reads words as flags, each followed by its value unless the next
// word is itself a flag. A word that is neither, such as the command or the
// image, is skipped.
func flagPairs(words []string) []flagPair {
	var pairs []flagPair
	for i := 0; i < len(words); i++ {
		if !strings.HasPrefix(words[i], "-") {
			continue
		}
		p := flagPair{flag: words[i]}
		if i+1 < len(words) && !strings.HasPrefix(words[i+1], "-") {
			p.value = words[i+1]
			i++
		}
		pairs = append(pairs, p)
	}
	return pairs
}

// anyProfilePath gives every seccomp= value that names the profile file, by
// whatever path, one form, so the README's relative path and up's absolute
// one compare equal.
func anyProfilePath(p flagPair) flagPair {
	if strings.HasPrefix(p.value, "seccomp=") && strings.HasSuffix(p.value, "/"+filepath.Base(seccompProfile)) {
		p.value = "seccomp=" + filepath.Base(seccompProfile)
	}
	return p
}

func TestReadmeRunFlags(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	words := readmeDockerRun(string(data))
	if words == nil {
		t.Fatal("README.md has no docker run example with --security-opt")
	}
	readme := map[flagPair]bool{}
	for _, p := range flagPairs(words) {
		readme[anyProfilePath(p)] = true
	}
	for _, want := range flagPairs(hardenedRunArgs(seccompProfile, defaultMemory, defaultCPUs, defaultPidsLimit)) {
		if !readme[anyProfilePath(want)] {
			t.Errorf("the README's docker run lacks %s %s", want.flag, want.value)
		}
	}
}

func TestFlagPairs(t *testing.T) {
	words := strings.Fields("docker run -d --init --cap-drop ALL --security-opt seccomp=a/seccomp-chromium.json -e X=1 image")
	want := []flagPair{{"-d", ""}, {"--init", ""}, {"--cap-drop", "ALL"}, {"--security-opt", "seccomp=a/seccomp-chromium.json"}, {"-e", "X=1"}}
	if got := flagPairs(words); !slices.Equal(got, want) {
		t.Errorf("flagPairs = %q, want %q", got, want)
	}
	if got, want := anyProfilePath(flagPair{"--security-opt", "seccomp=C:/x/docker/seccomp-chromium.json"}), (flagPair{"--security-opt", "seccomp=seccomp-chromium.json"}); got != want {
		t.Errorf("anyProfilePath = %q, want %q", got, want)
	}
	if got, want := anyProfilePath(flagPair{"--security-opt", "seccomp=other.json"}), (flagPair{"--security-opt", "seccomp=other.json"}); got != want {
		t.Errorf("anyProfilePath of another file = %q, want %q", got, want)
	}
}

func TestReadmeDockerRun(t *testing.T) {
	readme := "text\n```bash\ndocker run -d \\\n  --init --security-opt seccomp=x.json \\\n  image\n```\n"
	if got, want := readmeDockerRun(readme), []string{"docker", "run", "-d", "--init", "--security-opt", "seccomp=x.json", "image"}; !slices.Equal(got, want) {
		t.Errorf("readmeDockerRun = %q, want %q", got, want)
	}
	if got := readmeDockerRun("```bash\ndocker run -d image\n```\n"); got != nil {
		t.Errorf("readmeDockerRun without --security-opt = %q, want nil", got)
	}
}
