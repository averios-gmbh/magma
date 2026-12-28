package app

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/averios-gmbh/magma/internal/sandbox"
)

// SandboxHelperName is the argv[1] that routes a run into the sandbox
// helper. It is dispatched before cobra ever sees the arguments: the
// cli root prints a banner and config lines on stdout, which would
// pollute the captured output of the command the helper execs.
const SandboxHelperName = sandbox.HelperName

// RunSandbox is the sandbox helper: it reads the jail policy from the
// environment, applies it to this process, strips the policy variables and
// execs the command given as arguments. It never returns once the exec
// succeeds; the return code carries helper failures.
//
//	magma _sandbox -- /bin/sh -c "..."
//
// The leading "--" is optional and ignored.
func RunSandbox(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "sandbox: no command given")
		return 125
	}
	policy, err := sandbox.PolicyFromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 125
	}
	if err := sandbox.Apply(policy); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 125
	}
	// The command must not see the handoff variables.
	cleanEnv := sandbox.StripEnv(os.Environ())
	path, err := exec.LookPath(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandbox: "+err.Error())
		return 125
	}
	if err := syscall.Exec(path, args, cleanEnv); err != nil {
		fmt.Fprintln(os.Stderr, "sandbox: exec "+args[0]+": "+err.Error())
		return 125
	}
	return 125 // unreachable: Exec only returns on failure
}
