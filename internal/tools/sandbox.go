package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/averios-gmbh/magma/internal/log"
	"github.com/averios-gmbh/magma/internal/sandbox"
)

// tmpDirName is the per-user temporary directory below the workspace: the
// jail does not grant /tmp, so TMPDIR points here instead.
const tmpDirName = ".tmp"

// warnUnjailedOnce makes the auto-mode fallback loud exactly once per
// process: a service that cannot jail should not whisper about it.
var warnUnjailedOnce sync.Once

// sandboxDirs prepares the directories the scrubbed environment points at:
// HOME is the workspace directory itself (created by Workspace.Dir) and
// TMPDIR is a .tmp directory below it.
func sandboxDirs(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, tmpDirName), 0o755); err != nil {
		return fmt.Errorf("tools: create tool tmpdir: %w", err)
	}
	return nil
}

// buildPolicy resolves the jail for one command. It returns nil when the
// command runs unjailed: mode off, or mode auto on a kernel without
// Landlock (warned once). Mode enforce fails instead of degrading.
func buildPolicy(cfg Config, dir, root string) (*sandbox.Policy, error) {
	sbx := cfg.Sandbox
	switch sbx.Mode {
	case sandbox.ModeOff:
		return nil, nil
	case sandbox.ModeAuto, sandbox.ModeEnforce:
	default:
		return nil, fmt.Errorf("tools: unknown sandbox mode %q (want auto, enforce or off)", sbx.Mode)
	}
	if !sandbox.Available() {
		if sbx.Mode == sandbox.ModeEnforce {
			return nil, fmt.Errorf("tools: sandbox mode is enforce but Landlock is unavailable on this kernel")
		}
		warnUnjailedOnce.Do(func() {
			log.Warn("magma: Landlock is unavailable (kernel without it, not enabled at boot, " +
				"or the syscalls are blocked); tool commands run unjailed — set sandbox.mode=enforce " +
				"to fail closed instead")
		})
		return nil, nil
	}
	// The shared samples directory is part of the tool contract (the
	// WORKSPACE_ROOT env names it) but not of the user's hierarchy: it joins
	// the read-only tree. A machine without it simply skips the rule.
	return sbx.Policy(dir, filepath.Join(root, "samples"))
}
