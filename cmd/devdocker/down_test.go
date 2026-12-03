package main

import (
	"context"
	"strings"
	"testing"
)

func TestDown(t *testing.T) {
	t.Run("removes its own container and tag and leaves a sibling", func(t *testing.T) {
		f := newFakeDocker(t)
		e, stdout, stderr := testEnv(f, "windows")
		legacy := f.add(&fakeContainer{Name: "playwright-mcp", Image: "playwright-mcp", HostPort: "3000", Running: true})
		sibling := f.addDeployment(winSibling, "windows", "49300", e.now())
		own := f.addDeployment(winRoot, "windows", "49301", e.now())

		if code := run(context.Background(), []string{"down", "--root", winRoot}, e); code != 0 {
			t.Fatalf("down exit = %d, want 0; stderr: %s", code, stderr)
		}
		if f.find(own.Name) != nil {
			t.Errorf("container %s still exists", own.Name)
		}
		if _, ok := f.images[ImageTag(own.Name)]; ok {
			t.Errorf("image %s still exists", ImageTag(own.Name))
		}
		for _, c := range []*fakeContainer{legacy, sibling} {
			if got := f.find(c.Name); got == nil || !got.Running {
				t.Errorf("container %s was removed or stopped", c.Name)
			}
		}
		if _, ok := f.images[ImageTag(sibling.Name)]; !ok {
			t.Errorf("sibling image %s was removed", ImageTag(sibling.Name))
		}
		if !strings.Contains(stdout.String(), "removed "+own.Name) {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("with no deployment says so and succeeds", func(t *testing.T) {
		f := newFakeDocker(t)
		e, stdout, _ := testEnv(f, "windows")
		f.addDeployment(winSibling, "windows", "49300", e.now())

		if code := run(context.Background(), []string{"down", "--root", winRoot}, e); code != 0 {
			t.Fatalf("down exit = %d, want 0", code)
		}
		if m := f.mutating(); len(m) != 0 {
			t.Errorf("down issued %q, want nothing", m)
		}
		if !strings.Contains(stdout.String(), "no deployment") {
			t.Errorf("stdout = %q, want it to say there is no deployment", stdout)
		}
	})
}
