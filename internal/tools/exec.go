package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/averios-gmbh/magma/internal/sandbox"
)

// Result is the structured outcome of running a command. It is what the model
// sees back from run_shell and run_python.
type Result struct {
	// ExitCode is the process exit code; 124 means the timeout fired and the
	// process was killed.
	ExitCode int `json:"exit_code"`
	// Stdout is the captured standard output, capped.
	Stdout string `json:"stdout"`
	// Stderr is the captured standard error, capped.
	Stderr string `json:"stderr"`
	// Truncated reports whether stdout or stderr hit the output cap.
	Truncated bool `json:"truncated"`
}

// Options carries the bounds shared by run_shell and run_python. It is the
// single description of one command execution, and the _runner daemon and the
// PodBackend speak it too: the same Options run locally become the fields of
// an exec request, so a command means the same thing on the executor as here.
type Options struct {
	// Dir is the working directory the command runs in.
	Dir string
	// Env is the environment the command runs with.
	Env []string
	// Timeout bounds the command; zero means no timeout.
	Timeout time.Duration
	// MaxOutput caps stdout and stderr each.
	MaxOutput int
	// Sandbox, when non-nil, confines the command through the _sandbox
	// helper: the same process tree, timeout and output semantics, with a
	// Landlock jail, rlimits and a scrubbed environment applied before the
	// command execs.
	Sandbox *sandbox.Policy
}

// Run executes name with args and collects its output under the bounds. A
// non-zero exit or a timeout is a normal Result, not a Go error: only a command
// that fails to start (a missing binary, say) is returned as an error.
func Run(ctx context.Context, name string, args []string, opt Options) (Result, error) {
	maxOutput := opt.MaxOutput
	if maxOutput <= 0 {
		maxOutput = DefaultMaxOutputBytes
	}

	if opt.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opt.Timeout)
		defer cancel()
	}

	// The jail runs through the service binary's own _sandbox helper: it
	// applies the Landlock policy and rlimits to a child of this process and
	// then execs the command, so everything below keeps its semantics — the
	// timeout kills the helper's process group, which after the exec is the
	// command's. Under `go test` the executable is the test binary, which
	// has no helper; the tool tests run with the sandbox off.
	if opt.Sandbox != nil {
		helper, err := os.Executable()
		if err != nil {
			return Result{}, fmt.Errorf("tools: locate the sandbox helper: %w", err)
		}
		wrapped := make([]string, 0, len(args)+3)
		wrapped = append(wrapped, sandbox.HelperName, "--", name)
		wrapped = append(wrapped, args...)
		name = helper
		args = wrapped
		env := make([]string, 0, len(opt.Env)+8)
		env = append(env, opt.Env...)
		env = append(env, opt.Sandbox.Env()...)
		opt.Env = env
	}

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = opt.Dir
	cmd.Env = opt.Env

	// Run in a new process group so a timeout can kill the whole tree, not just
	// the direct child. A shell that forks a long-running grandchild would
	// otherwise keep the output pipes open after the child is killed, and Wait
	// would hang until the grandchild exits on its own.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		// The negative pid targets the whole process group.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	stdout := &capped{max: maxOutput}
	stderr := &capped{max: maxOutput}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()

	res := Result{
		Stdout:    stdout.text(),
		Stderr:    stderr.text(),
		Truncated: stdout.truncated || stderr.truncated,
	}
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}

	// The deadline fired: the process was killed. Report it as a result with the
	// conventional timeout exit code and a note, not as a Go error.
	if ctx.Err() == context.DeadlineExceeded {
		res.ExitCode = 124
		res.Stderr = appendNote(res.Stderr,
			fmt.Sprintf("[command timed out after %s and was killed]", opt.Timeout))
		return res, nil
	}

	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			// The command could not start at all.
			return Result{}, fmt.Errorf("start %s: %w", name, err)
		}
		// A non-zero exit is already carried by ExitCode and Stderr.
	}
	return res, nil
}

// appendNote adds a line to a captured stream, keeping it readable.
func appendNote(existing, note string) string {
	if existing == "" {
		return note
	}
	return existing + "\n" + note
}

// capped is an io.Writer that keeps at most max bytes and reports whether it
// dropped any. It always accepts the write (so the command never sees a broken
// pipe) but stops storing once the cap is reached.
type capped struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int
	truncated bool
}

// Write stores p up to the cap and marks the buffer truncated if anything was
// dropped. It returns len(p) so the writer upstream is never told to stop.
func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	room := c.max - c.buf.Len()
	if room <= 0 {
		c.truncated = true
		return len(p), nil
	}
	if len(p) > room {
		c.buf.Write(p[:room])
		c.truncated = true
	} else {
		c.buf.Write(p)
	}
	return len(p), nil
}

// text returns the kept bytes, with a truncation marker when output was
// dropped.
func (c *capped) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.buf.String()
	if c.truncated {
		s = appendNote(s, "… [output truncated]")
	}
	return s
}
