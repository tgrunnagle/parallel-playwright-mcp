package main

import (
	"context"
	"fmt"
)

func runDown(ctx context.Context, args []string, e *env) error {
	fs := newFlagSet("down", e)
	root := fs.String("root", "", "checkout root (required)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *root == "" {
		fmt.Fprintln(e.stderr, "devdocker down: --root is required")
		return errUsage
	}
	return down(ctx, e, *root)
}

// down removes this checkout's container and image tag, and keeps its
// profile volume, naming it. With no deployment it says so and succeeds.
func down(ctx context.Context, e *env, root string) error {
	name := DeploymentName(root, e.goos)
	deps, err := listDeployments(ctx, e.docker)
	if err != nil {
		return err
	}
	own, err := findOwn(deps, name, root, e.goos)
	if err != nil {
		return err
	}
	if own == nil {
		fmt.Fprintf(e.stdout, "no deployment for %s\n", root)
		return nil
	}
	if err := removeDeployment(ctx, e.docker, e.stderr, name); err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "removed %s\n", name)
	reportKeptVolume(ctx, e, name)
	return nil
}
