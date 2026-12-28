// Command magma runs a general-purpose agent that performs tasks by
// executing shell commands and Python scripts in a workspace, rather than
// pulling bulk data into the model context. It reuses the agent harness
// (Google ADK) behind a small HTTP API.
package main

import (
	"os"

	"github.com/averios-gmbh/magma/internal/app"
	"github.com/spf13/cobra"
)

func main() {
	// The sandbox helper and the executor daemon run outside cobra: the
	// cli root would print a banner and config lines on stdout,
	// polluting the captured output of the command the helper execs (and the
	// daemon should not read the service's config at all).
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case app.SandboxHelperName:
			os.Exit(app.RunSandbox(os.Args[2:]))
		case app.RunnerName:
			os.Exit(app.RunRunner(os.Args[2:]))
		}
	}
	// A command that fails — an invalid config the service refuses to start
	// on, a seed that cannot write — exits non-zero, so a supervisor sees the
	// failure instead of a clean exit. Cobra has already printed the error.
	if err := app.RootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func init() {
	// Running the root command without a subcommand shows the usage.
	app.RootCmd.Run = func(c *cobra.Command, _ []string) {
		_ = c.Usage()
	}
}
