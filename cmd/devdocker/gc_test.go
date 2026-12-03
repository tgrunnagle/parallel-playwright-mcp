package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// gcFixture is a daemon holding a live deployment, an orphan, an old live
// deployment, a foreign one, and an unmanaged container, as seen on the
// running OS.
type gcFixture struct {
	f                                  *fakeDocker
	e                                  *env
	live, orphan, old, foreign, legacy *fakeContainer
}

func newGCFixture(t *testing.T) *gcFixture {
	f := newFakeDocker(t)
	e, _, _ := testEnv(f, runtime.GOOS)
	e.stat = os.Stat
	now := e.now()

	gone := filepath.Join(t.TempDir(), "removed-worktree")
	foreignPath, foreignOS := "/home/u/repo", "linux"
	if runtime.GOOS != "windows" {
		foreignPath, foreignOS = `C:\work\repo`, "windows"
	}

	fx := &gcFixture{f: f, e: e}
	fx.live = f.addDeployment(t.TempDir(), runtime.GOOS, "49201", now.Add(-time.Hour))
	fx.orphan = f.addDeployment(gone, runtime.GOOS, "49202", now.Add(-time.Hour))
	fx.old = f.addDeployment(t.TempDir(), runtime.GOOS, "49203", now.Add(-72*time.Hour))
	fx.foreign = f.addDeployment(foreignPath, foreignOS, "49204", now.Add(-100*time.Hour))
	fx.legacy = f.add(&fakeContainer{Name: "playwright-mcp", Image: "playwright-mcp", HostPort: "3000", Running: true})
	f.add(&fakeContainer{Name: "unrelated", Image: "nginx:latest", Running: true})
	return fx
}

func (fx *gcFixture) gc(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out strings.Builder
	fx.e.stdout = &out
	var errOut strings.Builder
	fx.e.stderr = &errOut
	code := run(context.Background(), append([]string{"gc"}, args...), fx.e)
	if code != 0 {
		t.Logf("stderr: %s", errOut.String())
	}
	return code, out.String()
}

// removed returns the containers rm removed, by name.
func (fx *gcFixture) removed() []string {
	var names []string
	for _, c := range fx.f.calls {
		if c[0] == "rm" {
			names = append(names, c[len(c)-1])
		}
	}
	slices.Sort(names)
	return names
}

func TestGC(t *testing.T) {
	t.Run("without --yes removes nothing and lists every deployment", func(t *testing.T) {
		fx := newGCFixture(t)
		code, out := fx.gc(t, "--older-than", "24")
		if code != 0 {
			t.Fatalf("gc exit = %d, want 0", code)
		}
		if m := fx.f.mutating(); len(m) != 0 {
			t.Errorf("gc issued %q, want nothing", m)
		}
		for _, want := range []string{
			"live", fx.live.Name, "http://127.0.0.1:49201/mcp", "1h0m",
			"ORPHAN", fx.orphan.Name,
			"foreign", fx.foreign.Name,
			"unmanaged", "docker rm -f playwright-mcp",
			"--yes",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("gc output lacks %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "unrelated") {
			t.Errorf("gc listed a container from another image:\n%s", out)
		}
	})

	t.Run("--yes removes only orphans", func(t *testing.T) {
		fx := newGCFixture(t)
		if code, _ := fx.gc(t, "--yes"); code != 0 {
			t.Fatalf("gc exit = %d, want 0", code)
		}
		if got, want := fx.removed(), []string{fx.orphan.Name}; !slices.Equal(got, want) {
			t.Errorf("removed %q, want %q", got, want)
		}
		if _, ok := fx.f.images[ImageTag(fx.orphan.Name)]; ok {
			t.Error("the orphan's image tag was kept")
		}
	})

	t.Run("--yes --older-than also removes old live deployments", func(t *testing.T) {
		fx := newGCFixture(t)
		if code, _ := fx.gc(t, "--yes", "--older-than", "24"); code != 0 {
			t.Fatalf("gc exit = %d, want 0", code)
		}
		want := []string{fx.orphan.Name, fx.old.Name}
		slices.Sort(want)
		if got := fx.removed(); !slices.Equal(got, want) {
			t.Errorf("removed %q, want %q", got, want)
		}
	})

	t.Run("foreign", func(t *testing.T) {
		for _, tc := range []struct{ name, path, os, seenOn string }{
			{"linux path seen from windows", "/home/u/repo", "linux", "windows"},
			{"windows path seen from linux", `C:\work\repo`, "windows", "linux"},
			{"os label matches but the path is not absolute here", "/home/u/repo", "windows", "windows"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeDocker(t)
				e, stdout, _ := testEnv(f, tc.seenOn)
				// Every path is missing here, so only the foreign rule keeps it.
				e.stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
				dep := f.addDeployment(tc.path, tc.os, "49210", e.now().Add(-1000*time.Hour))

				if code := run(context.Background(), []string{"gc", "--yes", "--older-than", "1"}, e); code != 0 {
					t.Fatalf("gc exit = %d, want 0", code)
				}
				if m := f.mutating(); len(m) != 0 {
					t.Errorf("gc issued %q, want nothing", m)
				}
				if f.find(dep.Name) == nil {
					t.Error("the foreign deployment was removed")
				}
				if !strings.Contains(stdout.String(), "foreign") {
					t.Errorf("stdout = %q, want it marked foreign", stdout)
				}
			})
		}
	})

	t.Run("unmanaged", func(t *testing.T) {
		fx := newGCFixture(t)
		if code, _ := fx.gc(t, "--yes", "--older-than", "0.001"); code != 0 {
			t.Fatalf("gc exit = %d, want 0", code)
		}
		if got := fx.f.find(fx.legacy.Name); got == nil || !got.Running {
			t.Error("the unlabelled playwright-mcp container was removed or stopped")
		}
		if slices.Contains(fx.removed(), fx.foreign.Name) {
			t.Error("the foreign deployment was removed")
		}
	})
}

func TestIsServerImage(t *testing.T) {
	for image, want := range map[string]bool{
		"playwright-mcp":                                    true,
		"playwright-mcp:latest":                             true,
		"playwright-mcp:playwright-mcp-x-12345678":          true,
		"ghcr.io/tgrunnagle/parallel-playwright-mcp:v1.0.0": true,
		"localhost:5000/playwright-mcp@sha256:abc":          true,
		"nginx:latest":                                      false,
		"playwright-mcp-fork/other:latest":                  false,
		"localhost:5000/nginx":                              false,
	} {
		if got := isServerImage(image); got != want {
			t.Errorf("isServerImage(%q) = %v, want %v", image, got, want)
		}
	}
}

func TestGCEdgeCases(t *testing.T) {
	t.Run("a live deployment without a created label is kept under --older-than", func(t *testing.T) {
		f := newFakeDocker(t)
		e, stdout, _ := testEnv(f, runtime.GOOS)
		e.stat = os.Stat
		dep := f.addDeployment(t.TempDir(), runtime.GOOS, "49201", e.now().Add(-1000*time.Hour))
		delete(dep.Labels, LabelCreated)

		if code := run(context.Background(), []string{"gc", "--yes", "--older-than", "1"}, e); code != 0 {
			t.Fatalf("gc exit = %d, want 0", code)
		}
		if m := f.mutating(); len(m) != 0 {
			t.Errorf("gc issued %q, want nothing", m)
		}
		if !strings.Contains(stdout.String(), dep.Name) {
			t.Errorf("stdout = %q, want the deployment listed", stdout)
		}
	})

	t.Run("a failed removal does not stop the others and fails gc", func(t *testing.T) {
		f := newFakeDocker(t)
		e, stdout, stderr := testEnv(f, runtime.GOOS)
		e.stat = os.Stat
		base := t.TempDir()
		stuck := f.addDeployment(filepath.Join(base, "a-gone"), runtime.GOOS, "49201", e.now())
		other := f.addDeployment(filepath.Join(base, "b-gone"), runtime.GOOS, "49202", e.now())
		f.fail = func(args []string) error {
			if args[0] == "rm" && args[len(args)-1] == stuck.Name {
				return errors.New("docker rm: Error response from daemon: removal already in progress")
			}
			return nil
		}

		if code := run(context.Background(), []string{"gc", "--yes"}, e); code != 1 {
			t.Fatalf("gc exit = %d, want 1", code)
		}
		if f.find(other.Name) != nil {
			t.Errorf("orphan %s was not removed after the other removal failed", other.Name)
		}
		if f.find(stuck.Name) == nil {
			t.Fatalf("fake removed %s despite the injected failure", stuck.Name)
		}
		if !strings.Contains(stderr.String(), "removal already in progress") {
			t.Errorf("stderr = %q, want the failed removal", stderr)
		}
		if !strings.Contains(stdout.String(), "removed "+other.Name) {
			t.Errorf("stdout = %q, want %s reported removed", stdout, other.Name)
		}
	})
}

func TestFormatAge(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second:            "<1m",
		45 * time.Minute:            "45m",
		time.Hour:                   "1h0m",
		3*time.Hour + 7*time.Minute: "3h7m",
		24 * time.Hour:              "1d0h",
		2*24*time.Hour + 3*time.Hour + time.Minute: "2d3h",
	} {
		if got := formatAge(d); got != want {
			t.Errorf("formatAge(%v) = %q, want %q", d, got, want)
		}
	}
}
