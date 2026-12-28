package tools

import (
	"fmt"
	"strings"

	"github.com/averios-gmbh/magma/internal/sandbox"
)

// The exec wire protocol. The service (PodBackend) and the executor daemon
// (_runner) speak it over HTTP: the service renders one command execution —
// the command, its bounds, the scrubbed environment and the jail policy — and
// the executor spawns it through the _sandbox helper and returns the very
// Result the local backend would have produced. The protocol is buffered by
// design (streaming tool output is deferred); it mirrors Result exactly, so a
// command means the same thing on the executor as in the service.
//
// The jail rides as structured fields, not as pre-rendered environment: the
// executor rebuilds the sandbox.Policy and renders the handoff itself, so the
// MAGMA_JAIL_* variable names stay an internal detail of the two halves of the
// same binary.

// RunnerTokenHeader is the shared-secret header on every /exec call. It is
// defence-in-depth against a misconfigured network policy, not a primary
// boundary: the token is low-value by design (the executor holds no service
// secrets), and the network policy is the real wall.
const RunnerTokenHeader = "X-Magma-Runner-Token"

// ExecRequest is the /exec body: everything the executor needs to run one
// command and return the Result.
type ExecRequest struct {
	// UserID is who the command runs for. The executor logs it; it never
	// influences routing (that happened service-side, and user-supplied ids
	// never reach a DNS name).
	UserID string `json:"user_id"`
	// Cmd is the binary to run (an interpreter for the code tools).
	Cmd string `json:"cmd"`
	// Args are the arguments to Cmd.
	Args []string `json:"args,omitempty"`
	// Cwd is the working directory — the user's workspace directory.
	Cwd string `json:"cwd"`
	// TimeoutMS bounds the command in milliseconds; zero means no timeout.
	TimeoutMS int64 `json:"timeout_ms"`
	// MaxOutput caps stdout and stderr each; zero means the executor default.
	MaxOutput int `json:"max_output"`
	// Env is the scrubbed environment the command runs with (the service
	// renders it; the executor passes it through, adding nothing of its own).
	Env []string `json:"env,omitempty"`
	// Jail confines the command. An empty Workspace means "run unjailed"
	// (the service's sandbox mode is off, or the kernel cannot jail and the
	// mode is auto): the executor then spawns the command directly.
	Jail ExecJail `json:"jail"`
	// RLimit bounds the command's resources; zero disables each bound.
	RLimit ExecRLimits `json:"rlimit"`
}

// ExecJail is the jail half of an exec request: the read-write hierarchy, the
// TCP posture and the read-only tree. HOME is not here — it rides in Env (the
// service renders HOME into the scrubbed environment), so there is one place
// the command's HOME is decided.
type ExecJail struct {
	// Workspace is the read-write hierarchy (the user's workspace directory).
	// Empty means run unjailed.
	Workspace string `json:"workspace"`
	// Net is the TCP posture: unrestricted, allowlist or deny.
	Net string `json:"net,omitempty"`
	// NetPorts is the TCP port allow-list of allowlist mode.
	NetPorts []int `json:"net_ports,omitempty"`
	// RoPaths is the read-only system tree. Empty means the executor's
	// curated defaults; the service sends the full list it rendered, so the
	// defaults are only a fallback.
	RoPaths []string `json:"ro_paths,omitempty"`
	// DevNodes are the read-write device files. Empty means the executor's
	// curated defaults.
	DevNodes []string `json:"dev_nodes,omitempty"`
}

// ExecRLimits is the resource-bound half of an exec request.
type ExecRLimits struct {
	// CPUSeconds bounds cumulative CPU time in seconds; zero disables.
	CPUSeconds int64 `json:"cpu_seconds"`
	// AsBytes bounds the virtual address space; zero disables.
	AsBytes int64 `json:"as_bytes"`
	// NProc bounds the process count for the uid; zero disables.
	NProc int64 `json:"nproc"`
	// FSizeBytes bounds the size of a single written file; zero disables.
	FSizeBytes int64 `json:"fsize_bytes"`
}

// ToPolicy rebuilds the sandbox policy the service rendered. It is the
// executor's side of the Policy round-trip: the fields go over the wire as
// they came, so the jail the command runs under is exactly the one the service
// decided. An empty Workspace yields no policy (run unjailed).
func (j ExecJail) ToPolicy(r ExecRLimits) (*sandbox.Policy, error) {
	if strings.TrimSpace(j.Workspace) == "" {
		return nil, nil
	}
	net, err := sandbox.ParseNetMode(j.Net)
	if err != nil {
		return nil, err
	}
	ro := j.RoPaths
	if len(ro) == 0 {
		ro = sandbox.DefaultRoPaths
	}
	dev := j.DevNodes
	if len(dev) == 0 {
		dev = sandbox.DefaultDevNodes
	}
	return &sandbox.Policy{
		Workspace: j.Workspace,
		RoPaths:   ro,
		DevNodes:  dev,
		Net:       net,
		NetPorts:  j.NetPorts,
		RLimits: sandbox.RLimits{
			CPUSeconds: r.CPUSeconds,
			AsBytes:    r.AsBytes,
			NProc:      r.NProc,
			FSizeBytes: r.FSizeBytes,
		},
	}, nil
}

// Validate checks the request the executor is willing to run: a command is
// required, and the timeout and output bounds, if given, are sane. The
// executor trusts the service for the rest — it is the same team's code behind
// the network policy and the token, and a compromised service is already past
// the boundary this protocol guards.
func (r ExecRequest) Validate() error {
	if strings.TrimSpace(r.Cmd) == "" {
		return fmt.Errorf("exec request: cmd is required")
	}
	if r.TimeoutMS < 0 {
		return fmt.Errorf("exec request: negative timeout_ms %d", r.TimeoutMS)
	}
	if r.MaxOutput < 0 {
		return fmt.Errorf("exec request: negative max_output %d", r.MaxOutput)
	}
	return nil
}

// ExecResponse is the /exec reply. It mirrors Result field for field, so the
// service can hand it back to the model unchanged.
type ExecResponse struct {
	// ExitCode is the process exit code; 124 means the timeout fired.
	ExitCode int `json:"exit_code"`
	// Stdout is the captured standard output, capped.
	Stdout string `json:"stdout"`
	// Stderr is the captured standard error, capped.
	Stderr string `json:"stderr"`
	// Truncated reports whether stdout or stderr hit the output cap.
	Truncated bool `json:"truncated"`
}

// NewExecResponse renders a Result as the /exec reply.
func NewExecResponse(res Result) ExecResponse {
	return ExecResponse{
		ExitCode:  res.ExitCode,
		Stdout:    res.Stdout,
		Stderr:    res.Stderr,
		Truncated: res.Truncated,
	}
}

// ToResult turns the /exec reply back into the Result the model sees.
func (e ExecResponse) ToResult() Result {
	return Result{
		ExitCode:  e.ExitCode,
		Stdout:    e.Stdout,
		Stderr:    e.Stderr,
		Truncated: e.Truncated,
	}
}
