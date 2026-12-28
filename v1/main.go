// Command magma runs a general-purpose agent that performs tasks by
// executing shell commands and Python scripts in a workspace, rather than
// pulling bulk data into the model context. It reuses the agent harness
// (Google ADK) behind a small HTTP API.
package main

import (
	"os"

	"github.com/averios-gmbh/magma/v1/cmd"
	"github.com/spf13/cobra"
)

func main() {
	// The sandbox helper and the executor daemon run outside cobra: the
	// cli root would print a banner and config lines on stdout,
	// polluting the captured output of the command the helper execs (and the
	// daemon should not read the service's config at all).
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case cmd.SandboxHelperName:
			os.Exit(cmd.RunSandbox(os.Args[2:]))
		case cmd.RunnerName:
			os.Exit(cmd.RunRunner(os.Args[2:]))
		}
	}
	_ = cmd.RootCmd.Execute()
}

func init() {
	// Running the root command without a subcommand shows the usage.
	cmd.RootCmd.Run = func(c *cobra.Command, _ []string) {
		_ = c.Usage()
	}
}
