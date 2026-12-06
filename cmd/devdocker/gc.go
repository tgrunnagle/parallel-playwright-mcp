package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// Deployment states gc reports.
const (
	stateLive    = "live"
	stateOrphan  = "ORPHAN"
	stateForeign = "foreign"
)

func runGC(ctx context.Context, args []string, e *env) error {
	flags := newFlagSet("gc", e)
	yes := flags.Bool("yes", false, "remove the deployments marked for removal")
	olderThan := flags.Float64("older-than", 0, "also remove live deployments created more than this many hours ago")
	if err := parseFlags(flags, args); err != nil {
		return err
	}
	if *olderThan < 0 {
		fmt.Fprintln(e.stderr, "devdocker gc: --older-than must not be negative")
		return errUsage
	}
	return gc(ctx, e, *yes, time.Duration(*olderThan*float64(time.Hour)))
}

// gc lists every deployment and the unmanaged containers. With yes it
// removes orphans and, with olderThan > 0, live deployments created earlier
// than that. It never removes a foreign deployment, an unmanaged container,
// or a profile volume; it names each removed deployment's volume it keeps.
func gc(ctx context.Context, e *env, yes bool, olderThan time.Duration) error {
	deps, err := listDeployments(ctx, e.docker)
	if err != nil {
		return err
	}
	unmanaged, err := listUnmanaged(ctx, e.docker, deps)
	if err != nil {
		return err
	}

	sort.Slice(deps, func(i, j int) bool { return deps[i].Name < deps[j].Name })
	now := e.now()
	var remove []string
	tw := tabwriter.NewWriter(e.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATE\tNAME\tURL\tAGE\tCHECKOUT\tACTION")
	for _, dep := range deps {
		state := deploymentState(e, dep)
		action := "keep"
		switch {
		case state == stateOrphan:
			action = "remove"
		case state == stateLive && olderThan > 0 && !dep.Created.IsZero() && now.Sub(dep.Created) > olderThan:
			action = "remove (older than " + formatAge(olderThan) + ")"
		}
		if action != "keep" {
			remove = append(remove, dep.Name)
		}
		url := "-"
		if dep.Running && dep.HostPort != "" {
			url = "http://127.0.0.1:" + dep.HostPort + "/mcp"
		}
		age := "-"
		if !dep.Created.IsZero() {
			age = formatAge(now.Sub(dep.Created))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", state, dep.Name, url, age, dep.Checkout, action)
	}
	for _, c := range unmanaged {
		fmt.Fprintf(tw, "unmanaged\t%s\t-\t-\t(image %s)\tkeep; remove by hand: docker rm -f %s\n", c.name, c.image, c.name)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(deps) == 0 && len(unmanaged) == 0 {
		fmt.Fprintln(e.stdout, "no deployments")
	}

	if len(remove) == 0 {
		return nil
	}
	if !yes {
		fmt.Fprintf(e.stdout, "%d to remove; run task docker:gc -- --yes to remove them\n", len(remove))
		return nil
	}
	var errs []error
	for _, name := range remove {
		if err := removeDeployment(ctx, e.docker, e.stderr, name); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(e.stdout, "removed %s\n", name)
		reportKeptVolume(ctx, e, name)
	}
	return errors.Join(errs...)
}

// deploymentState classifies dep. It is foreign when another OS view of the
// daemon recorded it: its os label differs from e.goos, or its checkout path
// is not absolute in e.goos's form. Otherwise it is an orphan when its
// checkout no longer exists, and live in every other case, including when
// the path cannot be checked.
func deploymentState(e *env, dep deployment) string {
	if dep.OS != e.goos || !isAbsFor(dep.Checkout, e.goos) {
		return stateForeign
	}
	if _, err := e.stat(dep.Checkout); errors.Is(err, fs.ErrNotExist) {
		return stateOrphan
	}
	return stateLive
}

// unmanagedContainer is a container from a playwright-mcp image without the
// checkout label.
type unmanagedContainer struct {
	name, image string
}

// listUnmanaged returns the containers from a playwright-mcp image that are
// not among deps.
func listUnmanaged(ctx context.Context, d Docker, deps []deployment) ([]unmanagedContainer, error) {
	out, err := d.Output(ctx, "ps", "-a", "--no-trunc", "--format", "{{.ID}}\t{{.Names}}\t{{.Image}}")
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	managed := make(map[string]bool, len(deps))
	for _, dep := range deps {
		managed[dep.ID] = true
	}
	var found []unmanagedContainer
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) != 3 || managed[fields[0]] || !isServerImage(fields[2]) {
			continue
		}
		found = append(found, unmanagedContainer{name: fields[1], image: fields[2]})
	}
	return found, nil
}

// isServerImage reports whether image names a playwright-mcp repository,
// such as playwright-mcp or ghcr.io/owner/parallel-playwright-mcp, with any
// tag or digest.
func isServerImage(image string) bool {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return strings.HasSuffix(image[strings.LastIndex(image, "/")+1:], imageRepo)
}

// formatAge renders d in days, hours, and minutes, such as 2d3h or 45m.
func formatAge(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d%(24*time.Hour)) / int(time.Hour)
	minutes := int(d%time.Hour) / int(time.Minute)
	switch {
	case days > 0:
		return fmt.Sprintf("%dd%dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh%dm", hours, minutes)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
