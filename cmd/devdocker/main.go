// Command devdocker manages one Docker deployment of the server per checkout
// (the main clone or a git worktree), so several checkouts run the server at
// once without touching each other. The Taskfile's docker:up, docker:down,
// and docker:gc targets call it with the checkout root and the Task
// variables as flags; it reads no MCP_* variables from its own environment.
//
//	devdocker up --root <dir> [--port <n>] [--config <file>] [--enabled-tools <list>] [--allowed-hosts <list>]
//	             [--memory <size>] [--cpus <n>] [--pids-limit <n>] [--profiles]
//	devdocker down --root <dir>
//	devdocker gc [--yes] [--older-than <hours>]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"time"
)

// env holds what the commands reach outside the process, so tests can
// substitute each part.
type env struct {
	docker Docker
	stdout io.Writer
	stderr io.Writer
	// goos is the operating system the checkout paths are read in.
	goos string
	now  func() time.Time
	// sleep waits for d or until ctx is done.
	sleep func(ctx context.Context, d time.Duration) error
	// probe requests url and returns the response status.
	probe func(ctx context.Context, url string) (int, error)
	// stat reports whether a checkout path exists, as os.Stat does.
	stat func(path string) (os.FileInfo, error)
}

func defaultEnv() *env {
	return &env{
		docker: execDocker{stdout: os.Stdout, stderr: os.Stderr},
		stdout: os.Stdout,
		stderr: os.Stderr,
		goos:   runtime.GOOS,
		now:    time.Now,
		sleep:  sleepContext,
		probe:  httpProbe,
		stat:   os.Stat,
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], defaultEnv())
	stop()
	os.Exit(code)
}

// errUsage marks a command line devdocker cannot parse.
var errUsage = errors.New("usage")

// run runs the command in args and returns the exit status: 0 on success, 1
// when the command fails, and 2 for a bad command line.
func run(ctx context.Context, args []string, e *env) int {
	if len(args) == 0 {
		fmt.Fprintln(e.stderr, "usage: devdocker up|down|gc [flags]")
		return 2
	}
	var err error
	switch cmd, rest := args[0], args[1:]; cmd {
	case "up":
		err = runUp(ctx, rest, e)
	case "down":
		err = runDown(ctx, rest, e)
	case "gc":
		err = runGC(ctx, rest, e)
	default:
		fmt.Fprintf(e.stderr, "devdocker: unknown command %q; want up, down, or gc\n", cmd)
		return 2
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage), errors.Is(err, flag.ErrHelp):
		return 2
	default:
		fmt.Fprintf(e.stderr, "devdocker %s: %v\n", args[0], err)
		return 1
	}
}

// newFlagSet returns a flag set for the named command that reports parse
// errors to e.stderr and returns them rather than exiting.
func newFlagSet(name string, e *env) *flag.FlagSet {
	fs := flag.NewFlagSet("devdocker "+name, flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	return fs
}

// parseFlags parses args into fs, refusing positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "%s: unexpected argument %q\n", fs.Name(), fs.Arg(0))
		return errUsage
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func httpProbe(ctx context.Context, url string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}
