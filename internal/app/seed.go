package app

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/averios-gmbh/magma/internal/log"
	"github.com/averios-gmbh/magma/internal/seed"
	"github.com/spf13/cobra"
)

// samplesDir is the directory below the workspace root that the seed command
// fills. The agent reaches the shared data through WORKSPACE_ROOT.
const samplesDir = "samples"

// SeedCmd populates the workspace with the embedded sample datasets, so there
// is data to run the agent against without supplying any. It writes them below
// <workspace>/samples; existing files are kept unless --force is given.
var SeedCmd = &cobra.Command{
	Use:   "seed",
	Short: "Populate the workspace with sample data for testing",
	RunE: func(runCmd *cobra.Command, args []string) error {
		var cfg Configuration
		if err := decodeConfiguration(&cfg); err != nil {
			return err
		}
		applyEnvOverrides(&cfg)
		log.SetLogging(cfg.LogLevel)

		workspace := cfg.Tools.WithDefaults().WorkspaceRoot
		if flag, _ := runCmd.Flags().GetString("workspace"); flag != "" {
			workspace = flag
		}
		force, _ := runCmd.Flags().GetBool("force")

		dir := filepath.Join(workspace, samplesDir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("seed: create %s: %w", dir, err)
		}
		files, err := seed.Files()
		if err != nil {
			return fmt.Errorf("seed: read the sample data: %w", err)
		}
		if len(files) == 0 {
			return fmt.Errorf("seed: no sample data is embedded")
		}

		written := 0
		for name, content := range files {
			target := filepath.Join(dir, name)
			if !force {
				if _, err := os.Stat(target); err == nil {
					log.Infof("seed: keeping the existing %s (use --force to overwrite)", target)
					continue
				}
			}
			if err := os.WriteFile(target, content, 0o644); err != nil {
				return fmt.Errorf("seed: write %s: %w", target, err)
			}
			written++
			log.Infof("seed: wrote %s (%d bytes)", target, len(content))
		}
		log.Infof("seed: %d sample file(s) in %s; the agent reaches them through WORKSPACE_ROOT/%s",
			written, dir, samplesDir)
		return nil
	},
}

func init() {
	SeedCmd.Flags().String("workspace", "",
		"workspace root to seed into (defaults to tools.workspace_root)")
	SeedCmd.Flags().Bool("force", false, "overwrite existing sample files")
}
