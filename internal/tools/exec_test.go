package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/averios-gmbh/magma/internal/sandbox"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	cfg := Config{
		TimeoutDefaultS: 10,
		TimeoutMaxS:     30,
		MaxOutputBytes:  4096,
		ShellBin:        "/bin/sh",
		PythonBin:       "python3",
		// The test binary has no _sandbox helper dispatch (that lives in
		// the service's main), so the tool tests run unjailed.
		Sandbox: sandbox.Config{Mode: sandbox.ModeOff},
	}.WithDefaults()
	if _, err := exec.LookPath(cfg.ShellBin); err != nil {
		t.Skipf("shell %q not available: %v", cfg.ShellBin, err)
	}
	return cfg
}

func TestRunCapturesOutputAndExitCode(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()

	res, err := Run(context.Background(), cfg.ShellBin, []string{"-c", "echo out; echo err >&2; exit 3"},
		Options{Dir: dir, Timeout: 10 * time.Second, MaxOutput: cfg.MaxOutputBytes})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.ExitCode != 3 {
		t.Errorf("ExitCode = %d, want 3", res.ExitCode)
	}
	if strings.TrimSpace(res.Stdout) != "out" {
		t.Errorf("Stdout = %q, want %q", res.Stdout, "out")
	}
	if strings.TrimSpace(res.Stderr) != "err" {
		t.Errorf("Stderr = %q, want %q", res.Stderr, "err")
	}
	if res.Truncated {
		t.Error("Truncated should be false for small output")
	}
}

func TestRunExposesWorkspaceEnv(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()

	res, err := Run(context.Background(), cfg.ShellBin, []string{"-c", "printf %s \"$WORKSPACE\""},
		Options{Dir: dir, Env: append([]string{}, "WORKSPACE="+dir), Timeout: 10 * time.Second, MaxOutput: cfg.MaxOutputBytes})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Stdout != dir {
		t.Errorf("WORKSPACE = %q, want %q", res.Stdout, dir)
	}
}

func TestRunTimeout(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()

	start := time.Now()
	res, err := Run(context.Background(), cfg.ShellBin, []string{"-c", "sleep 5"},
		Options{Dir: dir, Timeout: 200 * time.Millisecond, MaxOutput: cfg.MaxOutputBytes})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.ExitCode != 124 {
		t.Errorf("ExitCode = %d, want 124 (timeout)", res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "timed out") {
		t.Errorf("Stderr = %q, want a timeout note", res.Stderr)
	}
	if elapsed > 3*time.Second {
		t.Errorf("run did not return promptly after the timeout: %v", elapsed)
	}
}

func TestRunOutputCap(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()
	const max = 1024

	// Produce far more than the cap.
	res, err := Run(context.Background(), cfg.ShellBin,
		[]string{"-c", "i=0; while [ $i -lt 5000 ]; do printf 'AAAAAAAAAA'; i=$((i+1)); done"},
		Options{Dir: dir, Timeout: 20 * time.Second, MaxOutput: max})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !res.Truncated {
		t.Error("Truncated should be true when output exceeds the cap")
	}
	// The kept body plus the marker must not exceed the cap by much.
	if len(res.Stdout) > max+64 {
		t.Errorf("Stdout length %d exceeds the cap %d (+marker)", len(res.Stdout), max)
	}
	if !strings.Contains(res.Stdout, "truncated") {
		t.Errorf("Stdout should carry a truncation marker, got %q", tail(res.Stdout, 80))
	}
}

func TestRunMissingBinaryIsError(t *testing.T) {
	dir := t.TempDir()
	_, err := Run(context.Background(), "/nonexistent/binary-xyz", nil,
		Options{Dir: dir, Timeout: 5 * time.Second, MaxOutput: 1024})
	if err == nil {
		t.Error("run of a missing binary should return an error")
	}
}

func TestExecuteShell(t *testing.T) {
	cfg := testConfig(t)
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	res, err := executeShell(context.Background(), cfg, ws, LocalBackend{}, "test-user", ShellArgs{Command: "echo hello-shell"})
	if err != nil {
		t.Fatalf("executeShell: %v", err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "hello-shell" {
		t.Errorf("executeShell = %+v", res)
	}

	// The workspace and the shared root are both exposed.
	dir, _ := ws.Dir("test-user")
	res, err = executeShell(context.Background(), cfg, ws, LocalBackend{}, "test-user",
		ShellArgs{Command: "printf %s \"$WORKSPACE:$WORKSPACE_ROOT\""})
	if err != nil {
		t.Fatalf("executeShell env: %v", err)
	}
	if got, want := res.Stdout, dir+":"+ws.Root(); got != want {
		t.Errorf("WORKSPACE/WORKSPACE_ROOT = %q, want %q", got, want)
	}
}

func TestExecutePython(t *testing.T) {
	cfg := testConfig(t)
	if _, err := exec.LookPath(cfg.PythonBin); err != nil {
		t.Skipf("python not available: %v", err)
	}
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	res, err := executePython(context.Background(), cfg, ws, LocalBackend{}, "test-user", PythonArgs{Code: "print('hello-py')"})
	if err != nil {
		t.Fatalf("executePython: %v", err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "hello-py" {
		t.Errorf("executePython = %+v", res)
	}
	// The inline script is a real file in the workspace.
	dir, _ := ws.Dir("test-user")
	if _, err := os.Stat(filepath.Join(dir, inlineScript)); err != nil {
		t.Errorf("inline script not written: %v", err)
	}
}

func TestExecutePythonSaveAs(t *testing.T) {
	cfg := testConfig(t)
	if _, err := exec.LookPath(cfg.PythonBin); err != nil {
		t.Skipf("python not available: %v", err)
	}
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	res, err := executePython(context.Background(), cfg, ws, LocalBackend{}, "test-user", PythonArgs{
		Code:   "print('saved')",
		SaveAs: "scripts/clean.py",
	})
	if err != nil {
		t.Fatalf("executePython save_as: %v", err)
	}
	if strings.TrimSpace(res.Stdout) != "saved" {
		t.Errorf("executePython save_as = %+v", res)
	}
	dir, _ := ws.Dir("test-user")
	if _, err := os.Stat(filepath.Join(dir, "scripts", "clean.py")); err != nil {
		t.Errorf("saved script not written: %v", err)
	}
}

func TestExecutePythonSaveAsEscapes(t *testing.T) {
	cfg := testConfig(t)
	if _, err := exec.LookPath(cfg.PythonBin); err != nil {
		t.Skipf("python not available: %v", err)
	}
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	if _, err := executePython(context.Background(), cfg, ws, LocalBackend{}, "test-user", PythonArgs{
		Code:   "print('nope')",
		SaveAs: "../evil.py",
	}); err == nil {
		t.Error("executePython should refuse a save_as that escapes the workspace")
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// captureBackend records what the tools hand to the backend and returns a
// fixed result, so the wiring (userID, command, args, options) can be asserted
// without actually running anything.
type captureBackend struct {
	gotUser  string
	gotName  string
	gotArgs  []string
	gotOpt   Options
	called   bool
	returned Result
}

func (b *captureBackend) Run(_ context.Context, userID string, name string, args []string, opt Options) (Result, error) {
	b.called = true
	b.gotUser, b.gotName, b.gotArgs, b.gotOpt = userID, name, args, opt
	return b.returned, nil
}

func TestExecuteShellRoutesThroughBackend(t *testing.T) {
	cfg := testConfig(t)
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &captureBackend{returned: Result{ExitCode: 0, Stdout: "from-backend"}}

	res, err := executeShell(context.Background(), cfg, ws, b, "user-42", ShellArgs{Command: "echo hi", TimeoutS: 5})
	if err != nil {
		t.Fatalf("executeShell: %v", err)
	}
	if !b.called {
		t.Fatal("executeShell did not call the backend")
	}
	// The backend's result is what the tool returns.
	if res.Stdout != "from-backend" {
		t.Errorf("result = %q, want the backend's", res.Stdout)
	}
	if b.gotUser != "user-42" {
		t.Errorf("userID = %q", b.gotUser)
	}
	if b.gotName != cfg.ShellBin {
		t.Errorf("cmd = %q, want %q", b.gotName, cfg.ShellBin)
	}
	if len(b.gotArgs) != 2 || b.gotArgs[0] != "-c" || b.gotArgs[1] != "echo hi" {
		t.Errorf("args = %v", b.gotArgs)
	}
	dir, _ := ws.Dir("user-42")
	if b.gotOpt.Dir != dir {
		t.Errorf("opt.Dir = %q, want %q", b.gotOpt.Dir, dir)
	}
	if b.gotOpt.Timeout != 5*time.Second {
		t.Errorf("opt.Timeout = %v, want 5s", b.gotOpt.Timeout)
	}
	// The scrubbed environment carries the workspace pointers.
	joined := strings.Join(b.gotOpt.Env, "\n")
	if !strings.Contains(joined, "WORKSPACE="+dir) || !strings.Contains(joined, "WORKSPACE_ROOT="+ws.Root()) {
		t.Errorf("opt.Env missing workspace pointers:\n%s", joined)
	}
}

func TestExecutePythonRoutesThroughBackend(t *testing.T) {
	cfg := testConfig(t)
	ws, err := NewWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &captureBackend{returned: Result{ExitCode: 0}}

	if _, err := executePython(context.Background(), cfg, ws, b, "user-7", PythonArgs{Code: "print(1)", SaveAs: "s.py"}); err != nil {
		t.Fatalf("executePython: %v", err)
	}
	if !b.called {
		t.Fatal("executePython did not call the backend")
	}
	if b.gotUser != "user-7" {
		t.Errorf("userID = %q", b.gotUser)
	}
	if b.gotName != cfg.PythonBin {
		t.Errorf("cmd = %q, want %q", b.gotName, cfg.PythonBin)
	}
	// The script was written service-side and its path is the argument.
	dir, _ := ws.Dir("user-7")
	if len(b.gotArgs) != 1 || b.gotArgs[0] != dir+"/s.py" {
		t.Errorf("args = %v, want the saved script path", b.gotArgs)
	}
	if _, err := os.Stat(filepath.Join(dir, "s.py")); err != nil {
		t.Errorf("script not written service-side: %v", err)
	}
}
