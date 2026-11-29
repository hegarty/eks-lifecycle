// Package runx is the single seam between this program and the outside world:
// every terragrunt/terraform/aws/kubectl/helm invocation goes through a Runner,
// so tests can swap in a FakeRunner and never touch a real AWS account.
package runx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Cmd describes one subprocess invocation with an explicit argument array —
// never a shell string — and an explicit working directory.
type Cmd struct {
	Dir    string
	Env    []string // extra env vars (KEY=VALUE), appended to the current environment
	Name   string
	Args   []string
	Stream bool // tee stdout/stderr to the process's own stdout/stderr as it runs
	// Prefix, when set with Stream, is prepended to every streamed line
	// ("[us-east-1/eks/cluster] ...") so concurrent steps stay readable.
	Prefix string
}

func (c Cmd) String() string {
	return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " "))
}

// Result is what a Runner returns: exit code plus captured output, never a
// combined stream, so callers can grep stderr for known transient-error
// signatures without tripping over stdout noise.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

type Runner interface {
	Run(ctx context.Context, cmd Cmd) (Result, error)
}

// ExecRunner is the real implementation: os/exec, explicit args, explicit dir.
type ExecRunner struct{}

// WaitDelay bounds how long a subprocess gets to exit cleanly after a context
// cancellation (SIGINT forwarded) before it's force-killed.
const WaitDelay = 30 * time.Second

func (ExecRunner) Run(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}

	// On cancellation, forward SIGINT (let terraform/terragrunt finish writing
	// state) instead of the default SIGKILL; WaitDelay bounds how long we wait
	// before escalating to a hard kill.
	cmd.Cancel = func() error {
		return cmd.Process.Signal(syscall.SIGINT)
	}
	cmd.WaitDelay = WaitDelay

	var stdout, stderr bytes.Buffer
	if c.Stream {
		var outW, errW io.Writer = os.Stdout, os.Stderr
		if c.Prefix != "" {
			pw := NewPrefixWriter(os.Stdout, "["+c.Prefix+"] ")
			pe := NewPrefixWriter(os.Stderr, "["+c.Prefix+"] ")
			defer pw.Flush()
			defer pe.Flush()
			outW, errW = pw, pe
		}
		cmd.Stdout = io.MultiWriter(&stdout, outW)
		cmd.Stderr = io.MultiWriter(&stderr, errW)
	} else {
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
	}

	runErr := cmd.Run()

	res := Result{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if runErr == nil {
		res.ExitCode = 0
		return res, nil
	}

	var exitErr *exec.ExitError
	if ok := asExitError(runErr, &exitErr); ok {
		res.ExitCode = exitErr.ExitCode()
		return res, &ExitError{Cmd: c, Result: res}
	}

	// Not even an exit-code-bearing failure (binary missing, context cancelled
	// before start, etc.) — surface as-is.
	return res, fmt.Errorf("running %s: %w", c, runErr)
}

func asExitError(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	if ok {
		*target = ee
	}
	return ok
}

// ExitError wraps a nonzero exit so callers (and the retry classifier) can
// inspect Result without re-parsing error strings.
type ExitError struct {
	Cmd    Cmd
	Result Result
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("%s: exit code %d: %s", e.Cmd, e.Result.ExitCode, firstLine(e.Result.Stderr))
}

// CombinedOutput returns the failed command's full stdout and stderr, so
// callers (e.g. the retry classifier) can look past the first stderr line.
func (e *ExitError) CombinedOutput() string {
	return e.Result.Stdout + "\n" + e.Result.Stderr
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	if s == "" {
		return "(no stderr)"
	}
	return s
}
