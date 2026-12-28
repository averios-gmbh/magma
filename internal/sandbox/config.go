package sandbox

import "fmt"

// HelperName is the argv[1] that routes a run into the sandbox helper. The
// parent (tools) spawns the service binary itself with this argument; the
// dispatch lives in the binary's main, outside cobra.
const HelperName = "_sandbox"

// Sandbox modes.
const (
	// ModeAuto jails when the kernel supports Landlock and runs unjailed
	// (with a warning) when it does not.
	ModeAuto = "auto"
	// ModeEnforce fails a tool call when Landlock is unavailable.
	ModeEnforce = "enforce"
	// ModeOff runs commands directly, without the jail.
	ModeOff = "off"
)

// DefaultFSizeBytes bounds a single file a tool command writes when the
// configuration names none: generous for data work, enough to stop a runaway
// loop from filling the disk.
const DefaultFSizeBytes = 512 * 1024 * 1024

// Config is the configurable part of a policy. It decodes from the top-level
// sandbox block; the service renders one Policy per tool call from it.
type Config struct {
	// Mode is auto, enforce or off.
	Mode string `mapstructure:"mode"`
	// Net is the TCP posture: unrestricted, allowlist or deny.
	Net string `mapstructure:"net"`
	// NetAllowPorts is the TCP port allow-list of allowlist mode.
	NetAllowPorts []int `mapstructure:"net_allow_ports"`
	// RoPaths extends the curated read-only system tree.
	RoPaths []string `mapstructure:"ro_paths"`
	// RLimits bounds each tool command.
	RLimits RLimitsConfig `mapstructure:"rlimits"`
}

// RLimitsConfig is the resource-bound part of the configuration.
type RLimitsConfig struct {
	// CPUSeconds bounds cumulative CPU time in seconds; zero disables.
	CPUSeconds int64 `mapstructure:"cpu_seconds"`
	// AsBytes bounds the virtual address space; zero disables.
	AsBytes int64 `mapstructure:"as_bytes"`
	// NProc bounds the process count for the uid; zero disables. It counts
	// per uid, so it is only safe where the uid runs nothing but tool
	// children (an executor pod).
	NProc int64 `mapstructure:"nproc"`
	// FSizeBytes bounds the size of a single written file; zero disables.
	FSizeBytes int64 `mapstructure:"fsize_bytes"`
}

// WithDefaults fills every unset field with its safe default.
func (c Config) WithDefaults() Config {
	if c.Mode == "" {
		c.Mode = ModeAuto
	}
	if c.Net == "" {
		c.Net = string(NetUnrestricted)
	}
	if c.RLimits.FSizeBytes == 0 {
		c.RLimits.FSizeBytes = DefaultFSizeBytes
	}
	return c
}

// ParseNetMode turns the configured string into a NetMode.
func ParseNetMode(s string) (NetMode, error) {
	switch NetMode(s) {
	case NetUnrestricted, "":
		return NetUnrestricted, nil
	case NetAllowlist:
		return NetAllowlist, nil
	case NetDeny:
		return NetDeny, nil
	default:
		return "", fmt.Errorf("sandbox: unknown net mode %q (want unrestricted, allowlist or deny)", s)
	}
}

// Policy renders the policy for one workspace directory. The read-write
// hierarchy is the user's directory alone — not the workspace root: a
// command must not reach a sibling's files. extraRo names deployment
// hierarchies that belong in the read-only tree beyond the curated system
// list (the shared samples directory, for instance); paths that do not
// exist on the machine are skipped when the rules are built. It is pure
// rendering: the mode and availability decisions live with the caller, which
// also owns the logging around them.
func (c Config) Policy(dir string, extraRo ...string) (*Policy, error) {
	net, err := ParseNetMode(c.Net)
	if err != nil {
		return nil, err
	}
	ro := append(append([]string{}, DefaultRoPaths...), c.RoPaths...)
	ro = append(ro, extraRo...)
	return &Policy{
		Workspace: dir,
		RoPaths:   ro,
		DevNodes:  DefaultDevNodes,
		Net:       net,
		NetPorts:  c.NetAllowPorts,
		RLimits: RLimits{
			CPUSeconds: c.RLimits.CPUSeconds,
			AsBytes:    c.RLimits.AsBytes,
			NProc:      c.RLimits.NProc,
			FSizeBytes: c.RLimits.FSizeBytes,
		},
	}, nil
}
