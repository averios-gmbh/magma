package app

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/averios-gmbh/magma/internal/log"
	"github.com/averios-gmbh/magma/internal/tools"
)

// RunnerName is the argv[1] that routes the process into the executor daemon.
// Like the sandbox helper it is dispatched before cobra ever sees the
// arguments: the runner is a service of its own, not a subcommand of the CLI.
const RunnerName = "_runner"

// defaultRunnerPort is the port the executor daemon listens on when the
// environment names none. In a pod the network policy admits :9000 only from
// the service namespace.
const defaultRunnerPort = 9000

// RunRunner is the executor daemon: the _runner mode of the service binary. It
// listens on TCP :9000, runs each exec request through the _sandbox helper and
// returns the Result. It is the far side of the PodBackend: the service sends
// it a command, its bounds, the scrubbed environment and the jail policy, and
// it spawns the command — jailed, bounded, with nothing of its own leaking in.
//
// The runner carries no configuration of its own beyond a minimal environment
// (port, token, name, log level): no database credentials, no auth config, no
// model endpoint. That is structural — the executor pod is deployed without
// them — so even a bug here has no secrets to leak.
func RunRunner(args []string) int {
	cfg := runnerConfigFromEnv()
	log.SetLogging(cfg.logLevel)
	if cfg.token == "" {
		log.Warn("magma executor: no token configured — /exec is open to anything " +
			"that reaches the port; the network policy is the only boundary")
	}

	handler := runnerHandler(cfg.token, cfg.name)
	srv := &http.Server{
		Addr:              ":" + strconv.Itoa(cfg.port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errChan := make(chan error, 1)
	go func() { errChan <- srv.ListenAndServe() }()

	log.Infof("magma executor %q listening on :%d", cfg.name, cfg.port)
	select {
	case err := <-errChan:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Errorf(err, "magma executor: the server")
			return 1
		}
		return 0
	case <-ctx.Done():
		log.Info("magma executor shutting down")
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shCtx); err != nil {
			log.Errorf(err, "magma executor: the shutdown")
			return 1
		}
		return 0
	}
}

// runnerConfig is the executor daemon's configuration, read from the
// environment. It is deliberately minimal: the runner has no config file and
// no secrets.
type runnerConfig struct {
	// port is the TCP port the daemon listens on.
	port int
	// token is the shared secret checked on every /exec call; empty disables
	// the check (the network policy is then the only boundary).
	token string
	// name identifies this executor in the logs.
	name string
	// logLevel is the logging level.
	logLevel string
}

func runnerConfigFromEnv() runnerConfig {
	cfg := runnerConfig{
		port:     defaultRunnerPort,
		name:     "executor",
		logLevel: "info",
	}
	if v := os.Getenv("RUNNER_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 65535 {
			cfg.port = n
		}
	}
	// The token rides as an environment variable or, in a pod, as a mounted
	// secret file. The environment variable wins when both are set, so a local
	// run can override a stale mount.
	if f := strings.TrimSpace(os.Getenv("RUNNER_TOKEN_FILE")); f != "" {
		if data, err := os.ReadFile(f); err == nil {
			cfg.token = strings.TrimSpace(string(data))
		} else {
			log.Warnf("magma executor: the token file %s could not be read (%v)", f, err)
		}
	}
	if v := strings.TrimSpace(os.Getenv("RUNNER_TOKEN")); v != "" {
		cfg.token = v
	}
	if v := strings.TrimSpace(os.Getenv("EXECUTOR_NAME")); v != "" {
		cfg.name = v
	}
	if v := strings.TrimSpace(os.Getenv("LOG_LEVEL")); v != "" {
		cfg.logLevel = strings.ToLower(v)
	}
	return cfg
}

// runnerHandler builds the executor's HTTP handler: a readiness probe and the
// exec endpoint. It is split from RunRunner so the protocol can be tested
// without binding a port.
func runnerHandler(token, name string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /exec", func(w http.ResponseWriter, r *http.Request) {
		handleExec(w, r, token, name)
	})
	return mux
}

// handleExec runs one exec request and replies with the Result. A malformed or
// unauthorised request is a 4xx; a command that fails to start is a 500. A
// non-zero exit or a timeout is a normal Result, never an HTTP error — the
// model sees the exit code and the captured output, exactly as it would from
// the local backend.
func handleExec(w http.ResponseWriter, r *http.Request, token, name string) {
	if token != "" {
		got := r.Header.Get(tools.RunnerTokenHeader)
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	var req tools.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := req.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	res, err := runExec(r.Context(), req, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(tools.NewExecResponse(res))
}

// runExec carries one request out: it rebuilds the jail the service rendered,
// runs the command through the shared execution primitive (the same timeout,
// process-group kill and output cap as the local backend), and logs the call.
// The full argv is logged only at debug level — it may carry sensitive data.
func runExec(ctx context.Context, req tools.ExecRequest, executor string) (tools.Result, error) {
	policy, err := req.Jail.ToPolicy(req.RLimit)
	if err != nil {
		return tools.Result{}, err
	}
	// The service created the workspace directory (it owns the file API), but
	// the executor sees it through a shared RWX mount, whose metadata can
	// propagate a moment late. Ensuring the working directory exists here keeps
	// a slow propagation from surfacing as a confusing exec failure. The path
	// is the service's own ws.Dir output; the runner runs as the workspace uid
	// and can only create what that uid may.
	if cwd := strings.TrimSpace(req.Cwd); cwd != "" {
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			return tools.Result{}, fmt.Errorf("executor: create the working directory %s: %w", cwd, err)
		}
	}
	opt := tools.Options{
		Dir:       req.Cwd,
		Env:       req.Env,
		Timeout:   time.Duration(req.TimeoutMS) * time.Millisecond,
		MaxOutput: req.MaxOutput,
		Sandbox:   policy,
	}

	basename := filepath.Base(req.Cmd)
	log.Infof("exec user=%s executor=%s cmd=%s", req.UserID, executor, basename)
	log.Debugf("exec argv: %s %s", req.Cmd, strings.Join(req.Args, " "))
	start := time.Now()
	res, err := tools.Run(ctx, req.Cmd, req.Args, opt)
	log.Infof("exec user=%s executor=%s cmd=%s exit=%d duration=%s truncated=%v",
		req.UserID, executor, basename, res.ExitCode,
		time.Since(start).Round(time.Millisecond), res.Truncated)
	return res, err
}
