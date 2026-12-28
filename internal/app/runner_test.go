package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/averios-gmbh/magma/internal/tools"
)

// The runner tests drive the handler directly (no port bound). They send an
// empty jail: the test binary has no _sandbox helper dispatch (that lives in
// the service's main), so a jailed request here would fail to find the helper.
// The jail-through-runner path is exercised by the local integration smoke
// against the real binary; here the protocol, the token and the Result
// semantics are what is under test.

func postExecReq(t *testing.T, h http.Handler, token string, req tools.ExecRequest) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(req); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/exec", &body)
	if token != "" {
		r.Header.Set(tools.RunnerTokenHeader, token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRunnerHealthz(t *testing.T) {
	h := runnerHandler("", "test")
	r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("healthz = %d, want 200", w.Code)
	}
}

func TestRunnerExecTokenEnforced(t *testing.T) {
	h := runnerHandler("secret", "test")
	req := tools.ExecRequest{Cmd: "/bin/sh", Args: []string{"-c", "true"}, Cwd: t.TempDir()}

	if w := postExecReq(t, h, "", req); w.Code != http.StatusUnauthorized {
		t.Errorf("no token = %d, want 401", w.Code)
	}
	if w := postExecReq(t, h, "wrong", req); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong token = %d, want 401", w.Code)
	}
	if w := postExecReq(t, h, "secret", req); w.Code != http.StatusOK {
		t.Errorf("right token = %d, want 200 (body %s)", w.Code, w.Body)
	}
}

func TestRunnerExecRunsCommand(t *testing.T) {
	h := runnerHandler("", "test")
	req := tools.ExecRequest{
		UserID: "u", Cmd: "/bin/sh", Args: []string{"-c", "echo hello; exit 3"},
		Cwd: t.TempDir(), TimeoutMS: 10000, MaxOutput: 4096,
	}
	w := postExecReq(t, h, "", req)
	if w.Code != http.StatusOK {
		t.Fatalf("= %d: %s", w.Code, w.Body)
	}
	var resp tools.ExecResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.ExitCode != 3 {
		t.Errorf("exit_code = %d, want 3", resp.ExitCode)
	}
	if strings.TrimSpace(resp.Stdout) != "hello" {
		t.Errorf("stdout = %q", resp.Stdout)
	}
}

func TestRunnerExecTimeout(t *testing.T) {
	h := runnerHandler("", "test")
	req := tools.ExecRequest{
		Cmd: "/bin/sh", Args: []string{"-c", "sleep 5"},
		Cwd: t.TempDir(), TimeoutMS: 200, MaxOutput: 1024,
	}
	w := postExecReq(t, h, "", req)
	if w.Code != http.StatusOK {
		t.Fatalf("a timeout is a normal Result, not an HTTP error: %d %s", w.Code, w.Body)
	}
	var resp tools.ExecResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.ExitCode != 124 {
		t.Errorf("exit_code = %d, want 124 (timeout)", resp.ExitCode)
	}
	if !strings.Contains(resp.Stderr, "timed out") {
		t.Errorf("stderr = %q, want a timeout note", resp.Stderr)
	}
}

func TestRunnerExecOutputCap(t *testing.T) {
	h := runnerHandler("", "test")
	req := tools.ExecRequest{
		Cmd: "/bin/sh", Args: []string{"-c", "i=0; while [ $i -lt 5000 ]; do printf 'AAAAAAAAAA'; i=$((i+1)); done"},
		Cwd: t.TempDir(), TimeoutMS: 20000, MaxOutput: 1024,
	}
	w := postExecReq(t, h, "", req)
	if w.Code != http.StatusOK {
		t.Fatalf("= %d", w.Code)
	}
	var resp tools.ExecResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if !resp.Truncated {
		t.Error("truncated should be true when output exceeds the cap")
	}
}

func TestRunnerExecBadRequest(t *testing.T) {
	h := runnerHandler("", "test")

	// A request with no command is a 400, not a run.
	if w := postExecReq(t, h, "", tools.ExecRequest{Cmd: ""}); w.Code != http.StatusBadRequest {
		t.Errorf("missing cmd = %d, want 400", w.Code)
	}
	// Malformed JSON is a 400.
	r := httptest.NewRequest(http.MethodPost, "/exec", strings.NewReader("{oops"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("malformed json = %d, want 400", w.Code)
	}
}

func TestRunnerExecCreatesMissingCwd(t *testing.T) {
	h := runnerHandler("", "test")
	// The workspace directory may not be visible to the executor yet (a shared
	// RWX mount propagating); the runner creates it rather than failing the exec.
	cwd := t.TempDir() + string(os.PathSeparator) + "not-yet"
	req := tools.ExecRequest{
		Cmd: "/bin/sh", Args: []string{"-c", "pwd"},
		Cwd: cwd, TimeoutMS: 10000, MaxOutput: 4096,
	}
	w := postExecReq(t, h, "", req)
	if w.Code != http.StatusOK {
		t.Fatalf("= %d: %s", w.Code, w.Body)
	}
	var resp tools.ExecResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.ExitCode != 0 || !strings.Contains(resp.Stdout, "not-yet") {
		t.Errorf("pwd = %q (exit %d), want the created cwd", resp.Stdout, resp.ExitCode)
	}
}

func TestRunnerConfigFromEnv(t *testing.T) {
	t.Setenv("RUNNER_PORT", "9100")
	t.Setenv("RUNNER_TOKEN", "tok")
	t.Setenv("EXECUTOR_NAME", "exec-0")
	t.Setenv("LOG_LEVEL", "DEBUG")
	cfg := runnerConfigFromEnv()
	if cfg.port != 9100 {
		t.Errorf("port = %d, want 9100", cfg.port)
	}
	if cfg.token != "tok" {
		t.Errorf("token = %q", cfg.token)
	}
	if cfg.name != "exec-0" {
		t.Errorf("name = %q", cfg.name)
	}
	if cfg.logLevel != "debug" {
		t.Errorf("logLevel = %q, want debug", cfg.logLevel)
	}
}
