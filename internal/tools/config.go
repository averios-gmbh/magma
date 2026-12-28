// Package tools provides the code-execution tools the magma runs with:
// a shell tool and a Python tool, both bounded by a per-session workspace, a
// timeout and an output cap. They are what let the agent perform a task by
// writing and running a script rather than pulling bulk data into the model
// context.
package tools

import (
	"time"

	"github.com/averios-gmbh/magma/internal/sandbox"
)

// Defaults for the bounds when the configuration leaves them unset.
const (
	// DefaultTimeoutSeconds bounds a command that names no timeout.
	DefaultTimeoutSeconds = 60
	// DefaultMaxTimeoutSeconds caps the timeout a command may ask for.
	DefaultMaxTimeoutSeconds = 600
	// DefaultMaxOutputBytes caps stdout and stderr each.
	DefaultMaxOutputBytes = 64 * 1024
	// DefaultPythonBin is the interpreter run_python invokes.
	DefaultPythonBin = "python3"
	// DefaultShellBin is the interpreter run_shell invokes.
	DefaultShellBin = "/bin/sh"
	// DefaultWorkspaceRoot is where the per-session workspaces live when the
	// configuration names none.
	DefaultWorkspaceRoot = "./workspace"
)

// The tool backends: where the commands run.
const (
	// BackendLocal runs commands as children of the service process (the
	// default; what the local and docker development instances run).
	BackendLocal = "local"
	// BackendPod routes commands to dedicated executor pods over RPC.
	BackendPod = "pod"
)

// Config bounds the code-execution tools. The timeouts are seconds in the
// configuration file and are converted to durations in code.
type Config struct {
	// Backend selects where the commands run: "local" (children of the
	// service process, the default) or "pod" (dedicated executor pods over
	// RPC, resolved through the mapping).
	Backend string `mapstructure:"backend"`
	// ExecutorMapping is the path of the user→executor mapping file — a
	// mounted ConfigMap — required when Backend is "pod".
	ExecutorMapping string `mapstructure:"executor_mapping"`
	// RunnerToken is the shared secret the PodBackend sends on every exec
	// call and the _runner daemon checks. Defence-in-depth against a
	// misconfigured network policy; empty disables the header.
	RunnerToken string `mapstructure:"runner_token"`
	// WorkspaceRoot is the directory the per-session workspaces live below.
	WorkspaceRoot string `mapstructure:"workspace_root"`
	// TimeoutDefaultS bounds a command that names no timeout.
	TimeoutDefaultS int `mapstructure:"timeout_default_s"`
	// TimeoutMaxS caps the timeout a command may ask for.
	TimeoutMaxS int `mapstructure:"timeout_max_s"`
	// MaxOutputBytes caps stdout and stderr each.
	MaxOutputBytes int `mapstructure:"max_output_bytes"`
	// PythonBin is the interpreter run_python invokes. Empty means python3.
	PythonBin string `mapstructure:"python_bin"`
	// ShellBin is the interpreter run_shell invokes. Empty means /bin/sh.
	ShellBin string `mapstructure:"shell_bin"`
	// Sandbox configures the Landlock jail the tool commands run under. The
	// service assigns it from the top-level sandbox config block; it is not
	// decoded from the tools block itself.
	Sandbox sandbox.Config `mapstructure:"-"`
}

// WithDefaults fills every unset field with its safe default, so a tool never
// runs without a bound.
func (c Config) WithDefaults() Config {
	if c.Backend == "" {
		c.Backend = BackendLocal
	}
	if c.WorkspaceRoot == "" {
		c.WorkspaceRoot = DefaultWorkspaceRoot
	}
	if c.TimeoutDefaultS <= 0 {
		c.TimeoutDefaultS = DefaultTimeoutSeconds
	}
	if c.TimeoutMaxS <= 0 {
		c.TimeoutMaxS = DefaultMaxTimeoutSeconds
	}
	if c.TimeoutDefaultS > c.TimeoutMaxS {
		c.TimeoutDefaultS = c.TimeoutMaxS
	}
	if c.MaxOutputBytes <= 0 {
		c.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if c.PythonBin == "" {
		c.PythonBin = DefaultPythonBin
	}
	if c.ShellBin == "" {
		c.ShellBin = DefaultShellBin
	}
	return c
}

// resolveTimeout turns the seconds a command asked for into a bounded
// duration: the requested timeout, clamped to the configured maximum, falling
// back to the default when none was asked for.
func resolveTimeout(cfg Config, requestedS int) time.Duration {
	def := time.Duration(cfg.TimeoutDefaultS) * time.Second
	max := time.Duration(cfg.TimeoutMaxS) * time.Second
	timeout := def
	if requestedS > 0 {
		timeout = time.Duration(requestedS) * time.Second
	}
	if timeout > max {
		timeout = max
	}
	if timeout <= 0 {
		timeout = def
	}
	return timeout
}
