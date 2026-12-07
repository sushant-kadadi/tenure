// Package sandbox runs build, test and gate commands for agents. Agents never
// run commands with the operator's ambient privileges: the Docker runner
// isolates the work tree with no network by default.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// Result of running a command.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
	Err      error // set when the command could not run at all
}

// OK reports a clean exit.
func (r Result) OK() bool { return r.Err == nil && r.ExitCode == 0 }

// Combined returns stdout+stderr, trimmed to the last n bytes.
func (r Result) Combined(n int) string {
	s := r.Stdout + r.Stderr
	if r.Err != nil {
		s += "\n" + r.Err.Error()
	}
	if n > 0 && len(s) > n {
		s = "...(truncated)...\n" + s[len(s)-n:]
	}
	return s
}

// Runner executes a command in a directory.
type Runner interface {
	Run(ctx context.Context, dir string, cmd []string) Result
}

// Local runs commands directly on the host. Use for trusted, local dev only.
type Local struct {
	Timeout time.Duration
	Env     []string
}

// Run implements Runner.
func (l Local) Run(ctx context.Context, dir string, cmd []string) Result {
	if len(cmd) == 0 {
		return Result{Err: errors.New("sandbox: empty command")}
	}
	if l.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.Timeout)
		defer cancel()
	}
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), l.Env...)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	start := time.Now()
	err := c.Run()
	r := Result{Stdout: out.String(), Stderr: errb.String(), Duration: time.Since(start)}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.ExitCode = ee.ExitCode()
	case err != nil:
		r.Err = err
		r.ExitCode = -1
	}
	return r
}

// Docker runs each command in a throwaway container with the work tree
// mounted. Network defaults to "none"; give Bazel a pre-warmed repository
// cache or a remote cache instead of open egress.
type Docker struct {
	Image   string
	Network string   // "none" (default) or a named network with an egress allowlist proxy
	Mounts  []string // extra -v specs, e.g. a Bazel repository cache
	Env     []string
	Timeout time.Duration
	CPUs    string
	Memory  string
}

// Run implements Runner.
func (d Docker) Run(ctx context.Context, dir string, cmd []string) Result {
	network := d.Network
	if network == "" {
		network = "none"
	}
	args := []string{"run", "--rm", "--network", network, "--read-only=false",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-v", dir + ":/work", "-w", "/work"}
	if d.CPUs != "" {
		args = append(args, "--cpus", d.CPUs)
	}
	if d.Memory != "" {
		args = append(args, "--memory", d.Memory)
	}
	for _, m := range d.Mounts {
		args = append(args, "-v", m)
	}
	for _, e := range d.Env {
		args = append(args, "-e", e)
	}
	args = append(args, d.Image)
	args = append(args, cmd...)
	return Local{Timeout: d.Timeout}.Run(ctx, dir, append([]string{"docker"}, args...))
}
