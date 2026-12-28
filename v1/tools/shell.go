package tools

import (
	"context"
	"os"
	"path/filepath"

	"google.golang.org/adk/agent"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// ShellArgs is the input of the run_shell tool.
type ShellArgs struct {
	// Command is the shell command to run, executed with sh -c.
	Command string `json:"command" jsonschema:"The shell command to run, executed with sh -c inside the workspace"`
	// TimeoutS optionally bounds the command in seconds.
	TimeoutS int `json:"timeout_s,omitempty" jsonschema:"Optional timeout in seconds; it defaults to the configured default and is capped at the configured maximum"`
}

// toolPath is the fixed PATH a tool command sees. It is not inherited: the
// service's own PATH may name directories that have no business reaching
// model-driven code.
const toolPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// localeKeys pass through when the service itself carries them.
var localeKeys = []string{"LANG", "LC_ALL", "LC_CTYPE", "LC_COLLATE",
	"LC_MESSAGES", "LC_NUMERIC", "LC_TIME"}

// toolEnv builds the environment a tool runs with — deliberately not the
// process environment. The service carries the database credentials and the
// auth config; inheriting them would hand them to every command the model
// runs, and the jail's /proc denial only covers the helper path. What the
// command gets instead: a fixed PATH, HOME and TMPDIR inside its own
// workspace directory, the workspace pointers, and the locale when the
// service has one.
func toolEnv(dir, root string) []string {
	env := []string{
		"PATH=" + toolPath,
		"HOME=" + dir,
		"TMPDIR=" + filepath.Join(dir, tmpDirName),
		"WORKSPACE=" + dir,
		"WORKSPACE_ROOT=" + root,
	}
	for _, key := range localeKeys {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	return env
}

// executeShell runs the command in the user's workspace under the configured
// bounds. It is split from the tool handler so it can be tested without an
// agent context. The backend decides where the command runs — as a child of
// the service process, or on the executor pod the user is assigned to.
func executeShell(ctx context.Context, cfg Config, ws *Workspace, backend Backend, userID string, args ShellArgs) (Result, error) {
	dir, err := ws.Dir(userID)
	if err != nil {
		return Result{}, err
	}
	if err := sandboxDirs(dir); err != nil {
		return Result{}, err
	}
	policy, err := buildPolicy(cfg, dir, ws.Root())
	if err != nil {
		return Result{}, err
	}
	return backend.Run(ctx, userID, cfg.ShellBin, []string{"-c", args.Command}, Options{
		Dir:       dir,
		Env:       toolEnv(dir, ws.Root()),
		Timeout:   resolveTimeout(cfg, args.TimeoutS),
		MaxOutput: cfg.MaxOutputBytes,
		Sandbox:   policy,
	})
}

// NewShellTool builds the run_shell function tool. It runs a command in the
// user's workspace and returns its exit code, stdout and stderr.
func NewShellTool(cfg Config, ws *Workspace, backend Backend) (tool.Tool, error) {
	handler := func(ctx agent.ToolContext, args ShellArgs) (Result, error) {
		return executeShell(ctx, cfg, ws, backend, ctx.UserID(), args)
	}
	return functiontool.New(functiontool.Config{
		Name: "run_shell",
		Description: "Run a shell command in the workspace and return its exit code, stdout and stderr. " +
			"Use it to inspect files (ls, head, wc, file), move data around, and run programs. " +
			"The working directory is the workspace, shared by all of the user's conversations; " +
			"WORKSPACE names it and WORKSPACE_ROOT the shared " +
			"root (where samples/ holds shared data). Keep output small: inspect a sample first, then " +
			"process the rest with a script.",
	}, handler)
}
