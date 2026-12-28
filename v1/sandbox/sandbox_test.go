package sandbox

import (
	"strings"
	"testing"
)

func TestPolicyEnvRoundTrip(t *testing.T) {
	p := Policy{
		Workspace: "/srv/workspace/user-1",
		RoPaths:   []string{"/usr", "/lib", "/etc"},
		DevNodes:  []string{"/dev/null", "/dev/urandom"},
		Net:       NetAllowlist,
		NetPorts:  []int{443, 80},
		RLimits: RLimits{
			CPUSeconds: 30,
			AsBytes:    2 * 1024 * 1024 * 1024,
			NProc:      64,
			FSizeBytes: 512 * 1024 * 1024,
		},
	}
	for _, kv := range p.Env() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("Env entry %q is not K=V", kv)
		}
		t.Setenv(k, v)
	}

	got, err := PolicyFromEnv()
	if err != nil {
		t.Fatalf("PolicyFromEnv: %v", err)
	}
	if got.Workspace != p.Workspace {
		t.Errorf("Workspace = %q, want %q", got.Workspace, p.Workspace)
	}
	if strings.Join(got.RoPaths, ",") != strings.Join(p.RoPaths, ",") {
		t.Errorf("RoPaths = %v, want %v", got.RoPaths, p.RoPaths)
	}
	if strings.Join(got.DevNodes, ",") != strings.Join(p.DevNodes, ",") {
		t.Errorf("DevNodes = %v, want %v", got.DevNodes, p.DevNodes)
	}
	if got.Net != p.Net {
		t.Errorf("Net = %q, want %q", got.Net, p.Net)
	}
	if len(got.NetPorts) != len(p.NetPorts) {
		t.Errorf("NetPorts = %v, want %v", got.NetPorts, p.NetPorts)
	}
	if got.RLimits != p.RLimits {
		t.Errorf("RLimits = %+v, want %+v", got.RLimits, p.RLimits)
	}
}

func TestPolicyFromEnvRejectsBadInput(t *testing.T) {
	// No workspace: the helper must not run anything.
	t.Setenv(EnvWorkspace, "  ")
	if _, err := PolicyFromEnv(); err == nil {
		t.Error("a missing workspace should fail")
	}

	t.Setenv(EnvWorkspace, "/srv/ws")
	t.Setenv(EnvNet, "sideways")
	if _, err := PolicyFromEnv(); err == nil {
		t.Error("an unknown net mode should fail")
	}

	t.Setenv(EnvNet, string(NetAllowlist))
	t.Setenv(EnvNetPorts, "443,99999")
	if _, err := PolicyFromEnv(); err == nil {
		t.Error("an out-of-range port should fail")
	}

	t.Setenv(EnvNetPorts, "443")
	t.Setenv(EnvRlimitAS, "-1")
	if _, err := PolicyFromEnv(); err == nil {
		t.Error("a negative rlimit should fail")
	}
}

func TestStripEnv(t *testing.T) {
	env := []string{
		"PATH=/bin",
		"MAGMA_JAIL_WORKSPACE=/srv/ws",
		"MAGMA_JAIL_RO=/usr",
		"MAGMA_JAIL_NET=deny",
		"MAGMA_RLIMIT_CPU=30",
		"HOME=/srv/ws",
		"MAGMA_KEEPME=not-a-jail-var",
	}
	got := strings.Join(StripEnv(env), ",")
	for _, banned := range []string{"MAGMA_JAIL_", "MAGMA_RLIMIT_"} {
		if strings.Contains(got, banned) {
			t.Errorf("StripEnv kept a %s* variable: %s", banned, got)
		}
	}
	if !strings.Contains(got, "MAGMA_KEEPME") || !strings.Contains(got, "PATH=/bin") {
		t.Errorf("StripEnv dropped a non-jail variable: %s", got)
	}
}

func TestConfigWithDefaults(t *testing.T) {
	c := Config{}.WithDefaults()
	if c.Mode != ModeAuto {
		t.Errorf("Mode default = %q, want %q", c.Mode, ModeAuto)
	}
	if c.Net != string(NetUnrestricted) {
		t.Errorf("Net default = %q, want %q", c.Net, NetUnrestricted)
	}
	if c.RLimits.FSizeBytes != DefaultFSizeBytes {
		t.Errorf("FSizeBytes default = %d, want %d", c.RLimits.FSizeBytes, DefaultFSizeBytes)
	}
	// An explicit value survives.
	c = Config{Mode: ModeOff, RLimits: RLimitsConfig{FSizeBytes: 1}}.WithDefaults()
	if c.Mode != ModeOff || c.RLimits.FSizeBytes != 1 {
		t.Errorf("explicit values were overwritten: %+v", c)
	}
}

func TestConfigPolicy(t *testing.T) {
	c := Config{
		Mode:          ModeEnforce,
		Net:           string(NetDeny),
		RoPaths:       []string{"/opt"},
		NetAllowPorts: []int{8080},
	}.WithDefaults()
	p, err := c.Policy("/srv/ws/user-1")
	if err != nil {
		t.Fatalf("Policy: %v", err)
	}
	if p.Workspace != "/srv/ws/user-1" {
		t.Errorf("Workspace = %q", p.Workspace)
	}
	if p.Net != NetDeny {
		t.Errorf("Net = %q, want %q", p.Net, NetDeny)
	}
	// The curated tree plus the configured extension.
	joined := strings.Join(p.RoPaths, ",")
	for _, want := range []string{"/usr", "/etc", "/opt"} {
		if !strings.Contains(joined, want) {
			t.Errorf("RoPaths %v missing %q", p.RoPaths, want)
		}
	}
	if len(p.DevNodes) == 0 {
		t.Error("DevNodes should carry the defaults")
	}
}

func TestParseNetMode(t *testing.T) {
	for _, s := range []string{"unrestricted", "allowlist", "deny", ""} {
		if _, err := ParseNetMode(s); err != nil {
			t.Errorf("ParseNetMode(%q): %v", s, err)
		}
	}
	if _, err := ParseNetMode("block-everything"); err == nil {
		t.Error("ParseNetMode should reject an unknown mode")
	}
}
