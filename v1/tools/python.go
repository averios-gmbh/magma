package tools

import (
	"context"
	"os"
	"path/filepath"

	"google.golang.org/adk/agent"
	"google.golang.org/adk/tool"
	"google.golang.org/adk/tool/functiontool"
)

// inlineScript is the file the Python code runs from when no name is given. It
// is a real file in the workspace, so a traceback names it rather than stdin.
const inlineScript = "_inline.py"

// PythonArgs is the input of the run_python tool.
type PythonArgs struct {
	// Code is the Python source to run.
	Code string `json:"code" jsonschema:"The Python source code to run"`
	// SaveAs optionally names a file in the workspace to save the script as, so
	// it can be re-run or referenced later. It must stay inside the workspace.
	SaveAs string `json:"save_as,omitempty" jsonschema:"Optional file name to save the script as inside the workspace (for example clean.py) so it can be re-run; it must stay within the workspace"`
	// TimeoutS optionally bounds the run in seconds.
	TimeoutS int `json:"timeout_s,omitempty" jsonschema:"Optional timeout in seconds; it defaults to the configured default and is capped at the configured maximum"`
}

// executePython writes the code to a file in the user's workspace and runs it
// under the configured bounds. It is split from the tool handler so it can be
// tested without an agent context. The script is written by the service (the
// workspace is shared with the executors), but the backend decides where the
// interpreter runs.
func executePython(ctx context.Context, cfg Config, ws *Workspace, backend Backend, userID string, args PythonArgs) (Result, error) {
	dir, err := ws.Dir(userID)
	if err != nil {
		return Result{}, err
	}

	scriptPath := filepath.Join(dir, inlineScript)
	if args.SaveAs != "" {
		safe, err := resolvePath(dir, args.SaveAs)
		if err != nil {
			return Result{}, err
		}
		scriptPath = safe
	}
	// The script may name a nested directory ("scripts/clean.py"); make sure it
	// exists before writing.
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
		return Result{}, err
	}
	if err := os.WriteFile(scriptPath, []byte(args.Code), 0o644); err != nil {
		return Result{}, err
	}
	if err := sandboxDirs(dir); err != nil {
		return Result{}, err
	}
	policy, err := buildPolicy(cfg, dir, ws.Root())
	if err != nil {
		return Result{}, err
	}

	return backend.Run(ctx, userID, cfg.PythonBin, []string{scriptPath}, Options{
		Dir:       dir,
		Env:       toolEnv(dir, ws.Root()),
		Timeout:   resolveTimeout(cfg, args.TimeoutS),
		MaxOutput: cfg.MaxOutputBytes,
		Sandbox:   policy,
	})
}

// NewPythonTool builds the run_python function tool. It runs Python code in
// the user's workspace. Each call is a fresh interpreter; state persists
// only through files in the workspace, which is what lets the agent process
// bulk data with a script instead of through the model context.
func NewPythonTool(cfg Config, ws *Workspace, backend Backend) (tool.Tool, error) {
	handler := func(ctx agent.ToolContext, args PythonArgs) (Result, error) {
		return executePython(ctx, cfg, ws, backend, ctx.UserID(), args)
	}
	return functiontool.New(functiontool.Config{
		Name: "run_python",
		Description: "Run Python code in the workspace and return its exit code, stdout and stderr. " +
			"Prefer this for any data task: write a script that reads the files, does the work in place, and " +
			"prints only a short summary. Save a reusable script with save_as and re-run it with run_shell or " +
			"run_python. Do not print bulk data into the conversation. The working directory is the workspace; " +
			"WORKSPACE names it and WORKSPACE_ROOT the shared root (where samples/ holds shared data). " +
			"pandas, numpy, openpyxl and requests are available.",
	}, handler)
}
