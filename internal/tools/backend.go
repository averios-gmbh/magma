package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/averios-gmbh/magma/internal/log"
	"github.com/averios-gmbh/magma/internal/sandbox"
)

// Backend runs one tool command for a user and returns the structured result.
// It is the seam between the code tools and where the command actually runs:
// LocalBackend executes it as a child of the service process, PodBackend
// routes it to the executor pod the resolver assigns the user to. The tools
// build the Options (the command, its bounds, the scrubbed environment, the
// jail) once; the backend decides how — and only how — they are carried out.
type Backend interface {
	Run(ctx context.Context, userID string, name string, args []string, opt Options) (Result, error)
}

// LocalBackend is the Backend that runs commands as children of the service
// process: the original in-process execution, with the _sandbox jail applied
// by the service binary's own helper. It is the default and what the local and
// docker development instances run.
type LocalBackend struct{}

// Run executes the command as a child of this process.
func (LocalBackend) Run(ctx context.Context, _ string, name string, args []string, opt Options) (Result, error) {
	return Run(ctx, name, args, opt)
}

// clientTimeoutSlack is how far above the command's own bound the PodBackend's
// HTTP client waits. The executor enforces timeout_ms itself and returns the
// 124 convention; this only fires when the executor is hung or the response is
// lost, so it is a safety net, not the bound.
const clientTimeoutSlack = 10 * time.Second

// dialTimeout bounds connecting to an executor that is not there.
const dialTimeout = 5 * time.Second

// PodBackend is the Backend that routes each command to the executor the
// resolver assigns the user to, over HTTP. It never retries: a command that
// ran and whose response was lost must not run twice, so an unreachable
// executor is a clear error the model can relay, not a reason to double-execute.
type PodBackend struct {
	resolver *Resolver
	token    string
	client   *http.Client
}

// NewPodBackend returns a PodBackend that resolves users through the resolver
// and authenticates with the shared runner token (empty disables the header —
// the network policy is then the only wall, which suits a local test).
func NewPodBackend(resolver *Resolver, token string) *PodBackend {
	return &PodBackend{
		resolver: resolver,
		token:    strings.TrimSpace(token),
		client: &http.Client{
			Transport: &http.Transport{
				DialContext: (&net.Dialer{Timeout: dialTimeout}).DialContext,
			},
		},
	}
}

// Run routes the command to the user's executor and returns its result.
func (b *PodBackend) Run(ctx context.Context, userID string, name string, args []string, opt Options) (Result, error) {
	addr, executor, err := b.resolver.Resolve(userID)
	if err != nil {
		return Result{}, err
	}
	req := ExecRequest{
		UserID:    userID,
		Cmd:       name,
		Args:      args,
		Cwd:       opt.Dir,
		TimeoutMS: opt.Timeout.Milliseconds(),
		MaxOutput: opt.MaxOutput,
		Env:       opt.Env,
	}
	if opt.Sandbox != nil {
		req.Jail, req.RLimit = jailFromPolicy(*opt.Sandbox)
		// The quarantine executor is the zero-egress wall. Belt-and-braces:
		// the network policy has no egress rules, and the jail denies TCP on
		// top — even when the service's own posture is open. (With the sandbox
		// mode off there is no jail to reinforce; the network policy stands
		// alone, which is the mode's documented trade.)
		if b.resolver.IsQuarantine(executor) {
			log.Infof("magma: user %q is unmapped — routing to the quarantine executor %s", userID, executor)
			if req.Jail.Workspace != "" {
				req.Jail.Net = string(sandbox.NetDeny)
			}
		}
	}

	body, err := json.Marshal(req)
	if err != nil {
		return Result{}, fmt.Errorf("tools: encode the exec request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/exec", bytes.NewReader(body))
	if err != nil {
		return Result{}, fmt.Errorf("tools: build the exec request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if b.token != "" {
		httpReq.Header.Set(RunnerTokenHeader, b.token)
	}
	// The client timeout is a safety net slightly above the command's own
	// bound; see clientTimeoutSlack.
	if opt.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opt.Timeout+clientTimeoutSlack)
		defer cancel()
		httpReq = httpReq.WithContext(ctx)
	}

	resp, err := b.client.Do(httpReq)
	if err != nil {
		return Result{}, fmt.Errorf("executor %s (%s): %w", executor, addr, err)
	}
	defer resp.Body.Close()

	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return Result{}, fmt.Errorf("executor %s (%s): read the response: %w", executor, addr, readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("executor %s (%s): HTTP %d: %s",
			executor, addr, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var er ExecResponse
	if err := json.Unmarshal(respBody, &er); err != nil {
		return Result{}, fmt.Errorf("executor %s (%s): decode the response: %w", executor, addr, err)
	}
	return er.ToResult(), nil
}

// jailFromPolicy splits a policy into the wire fields.
func jailFromPolicy(p sandbox.Policy) (ExecJail, ExecRLimits) {
	return ExecJail{
		Workspace: p.Workspace,
		Net:       string(p.Net),
		NetPorts:  p.NetPorts,
		RoPaths:   p.RoPaths,
		DevNodes:  p.DevNodes,
	}, ExecRLimits{
		CPUSeconds: p.RLimits.CPUSeconds,
		AsBytes:    p.RLimits.AsBytes,
		NProc:      p.RLimits.NProc,
		FSizeBytes: p.RLimits.FSizeBytes,
	}
}
