package tools

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/averios-gmbh/magma/internal/sandbox"
)

func TestLocalBackendRuns(t *testing.T) {
	dir := t.TempDir()
	res, err := LocalBackend{}.Run(context.Background(), "u", "/bin/sh",
		[]string{"-c", "echo hi"}, Options{Dir: dir, Timeout: 10 * time.Second, MaxOutput: 1024})
	if err != nil {
		t.Fatalf("LocalBackend.Run: %v", err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "hi" {
		t.Errorf("LocalBackend.Run = %+v", res)
	}
}

// testExecutor starts an httptest server that captures the exec request and
// replies with a fixed Result. It returns the server and a pointer to the
// captured request and token.
func testExecutor(t *testing.T) (*httptest.Server, *ExecRequest, *string) {
	t.Helper()
	var got ExecRequest
	var token string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/exec" {
			http.NotFound(w, r)
			return
		}
		token = r.Header.Get(RunnerTokenHeader)
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ExecResponse{ExitCode: 7, Stdout: "out7", Stderr: "err7", Truncated: true})
	}))
	t.Cleanup(srv.Close)
	return srv, &got, &token
}

// mappingFor writes a mapping whose exec-0 and quarantine both point at the
// test server, so either route reaches it.
func mappingFor(t *testing.T, addr string) *Resolver {
	t.Helper()
	content := "executors:\n  exec-0: " + addr + "\n  quarantine: " + addr +
		"\nquarantine_executor: quarantine\nassignments:\n  alice: exec-0\n"
	r, err := NewResolver(writeMapping(t, content))
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	return r
}

func TestPodBackendSendsRequestAndReturnsResult(t *testing.T) {
	srv, got, gotToken := testExecutor(t)
	addr := strings.TrimPrefix(srv.URL, "http://")
	b := NewPodBackend(mappingFor(t, addr), "secret-token")

	policy := &sandbox.Policy{
		Workspace: "/workspace/alice",
		Net:       sandbox.NetAllowlist,
		NetPorts:  []int{443},
		RoPaths:   []string{"/usr"},
		DevNodes:  []string{"/dev/null"},
		RLimits:   sandbox.RLimits{FSizeBytes: 512, NProc: 64},
	}
	res, err := b.Run(context.Background(), "alice", "/bin/sh", []string{"-c", "echo hi"}, Options{
		Dir: "/workspace/alice", Env: []string{"PATH=/bin"}, Timeout: 30 * time.Second,
		MaxOutput: 4096, Sandbox: policy,
	})
	if err != nil {
		t.Fatalf("PodBackend.Run: %v", err)
	}

	// The Result round-trips exactly.
	if res.ExitCode != 7 || res.Stdout != "out7" || res.Stderr != "err7" || !res.Truncated {
		t.Errorf("Result = %+v, want the executor's reply", res)
	}
	// The command and its bounds ride as sent.
	if got.Cmd != "/bin/sh" || len(got.Args) != 2 || got.Args[0] != "-c" {
		t.Errorf("cmd/args = %q %v", got.Cmd, got.Args)
	}
	if got.Cwd != "/workspace/alice" {
		t.Errorf("cwd = %q", got.Cwd)
	}
	if got.TimeoutMS != 30000 {
		t.Errorf("timeout_ms = %d, want 30000", got.TimeoutMS)
	}
	if got.MaxOutput != 4096 {
		t.Errorf("max_output = %d", got.MaxOutput)
	}
	if got.UserID != "alice" {
		t.Errorf("user_id = %q", got.UserID)
	}
	// The jail and rlimits ride as the policy rendered them.
	if got.Jail.Workspace != "/workspace/alice" || got.Jail.Net != "allowlist" {
		t.Errorf("jail = %+v", got.Jail)
	}
	if len(got.Jail.NetPorts) != 1 || got.Jail.NetPorts[0] != 443 {
		t.Errorf("net_ports = %v", got.Jail.NetPorts)
	}
	if got.RLimit.FSizeBytes != 512 || got.RLimit.NProc != 64 {
		t.Errorf("rlimit = %+v", got.RLimit)
	}
	// The token rode as the shared-secret header.
	if *gotToken != "secret-token" {
		t.Errorf("token header = %q", *gotToken)
	}
}

func TestPodBackendQuarantineDeniesNet(t *testing.T) {
	srv, got, _ := testExecutor(t)
	addr := strings.TrimPrefix(srv.URL, "http://")
	b := NewPodBackend(mappingFor(t, addr), "")

	// An unmapped user routes to quarantine; even with an open service
	// posture, the quarantine jail denies TCP (belt-and-braces with the egress
	// wall). The service's net here is unrestricted, so the override is the
	// only thing standing between the command and the network.
	policy := &sandbox.Policy{Workspace: "/workspace/x", Net: sandbox.NetUnrestricted}
	if _, err := b.Run(context.Background(), "nobody", "/bin/sh", []string{"-c", "true"}, Options{
		Dir: "/workspace/x", Timeout: 5 * time.Second, MaxOutput: 1024, Sandbox: policy,
	}); err != nil {
		t.Fatalf("PodBackend.Run: %v", err)
	}
	if got.Jail.Net != string(sandbox.NetDeny) {
		t.Errorf("quarantine jail net = %q, want deny", got.Jail.Net)
	}
}

func TestPodBackendNoTokenOmitsHeader(t *testing.T) {
	srv, _, gotToken := testExecutor(t)
	addr := strings.TrimPrefix(srv.URL, "http://")
	b := NewPodBackend(mappingFor(t, addr), "")
	if _, err := b.Run(context.Background(), "alice", "/bin/sh", []string{"-c", "true"}, Options{
		Dir: t.TempDir(), Timeout: 5 * time.Second, MaxOutput: 1024,
	}); err != nil {
		t.Fatalf("PodBackend.Run: %v", err)
	}
	if *gotToken != "" {
		t.Errorf("token header = %q, want empty when no token is configured", *gotToken)
	}
}

func TestPodBackendExecutorDownIsError(t *testing.T) {
	// Point the resolver at a port nothing listens on.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // now nothing is there

	b := NewPodBackend(mappingFor(t, addr), "")
	_, err = b.Run(context.Background(), "alice", "/bin/sh", []string{"-c", "true"}, Options{
		Dir: t.TempDir(), Timeout: 2 * time.Second, MaxOutput: 1024,
	})
	if err == nil {
		t.Fatal("an unreachable executor should be an error, not a silent Result")
	}
	if !strings.Contains(err.Error(), "executor") {
		t.Errorf("error %q should name the executor", err)
	}
}

func TestExecJailPolicyRoundTrip(t *testing.T) {
	// What jailFromPolicy sends, ToPolicy must rebuild — the jail the command
	// runs under is the one the service decided.
	orig := sandbox.Policy{
		Workspace: "/workspace/alice",
		RoPaths:   []string{"/usr", "/etc", "/workspace/samples"},
		DevNodes:  []string{"/dev/null"},
		Net:       sandbox.NetAllowlist,
		NetPorts:  []int{443, 80},
		RLimits:   sandbox.RLimits{CPUSeconds: 30, AsBytes: 1 << 30, NProc: 64, FSizeBytes: 512},
	}
	j, r := jailFromPolicy(orig)
	got, err := j.ToPolicy(r)
	if err != nil {
		t.Fatalf("ToPolicy: %v", err)
	}
	if got.Workspace != orig.Workspace || got.Net != orig.Net {
		t.Errorf("round-trip = %+v, want %+v", got, orig)
	}
	if strings.Join(got.RoPaths, ",") != strings.Join(orig.RoPaths, ",") {
		t.Errorf("ro_paths = %v, want %v", got.RoPaths, orig.RoPaths)
	}
	if len(got.NetPorts) != 2 || got.NetPorts[1] != 80 {
		t.Errorf("net_ports = %v", got.NetPorts)
	}
	if got.RLimits != orig.RLimits {
		t.Errorf("rlimits = %+v, want %+v", got.RLimits, orig.RLimits)
	}
}

func TestExecJailEmptyWorkspaceIsNoJail(t *testing.T) {
	p, err := ExecJail{}.ToPolicy(ExecRLimits{})
	if err != nil || p != nil {
		t.Errorf("an empty jail should render no policy, got (%v, %v)", p, err)
	}
}
