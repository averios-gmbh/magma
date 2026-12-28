package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/averios-gmbh/magma/internal/sandbox"
)

func TestToolEnvScrubbed(t *testing.T) {
	// Secrets the service process carries must not reach the command.
	t.Setenv("SESSIONS_MONGO_URI", "mongodb://user:s3cret@db:27017")
	t.Setenv("AGENT_API_KEY", "sk-live-xyz")
	t.Setenv("LANG", "C.UTF-8")

	dir := t.TempDir()
	env := toolEnv(dir, "/srv/workspace")

	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "s3cret") || strings.Contains(joined, "sk-live-xyz") {
		t.Errorf("toolEnv leaks the service environment:\n%s", joined)
	}
	// The workspace pointers, the fixed PATH and the jail homes are there.
	for _, want := range []string{
		"WORKSPACE=" + dir,
		"WORKSPACE_ROOT=/srv/workspace",
		"HOME=" + dir,
		"TMPDIR=" + dir + "/" + tmpDirName,
		"PATH=" + toolPath,
		"LANG=C.UTF-8",
	} {
		if !contains(env, want) {
			t.Errorf("toolEnv missing %q (got %q)", want, joined)
		}
	}
}

func TestBuildPolicyModes(t *testing.T) {
	root := t.TempDir()
	dir := root + string(os.PathSeparator) + "user-1"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Off never renders a policy.
	off, err := buildPolicy(Config{Sandbox: sandbox.Config{Mode: sandbox.ModeOff}}, dir, root)
	if err != nil || off != nil {
		t.Errorf("mode off = (%v, %v), want (nil, nil)", off, err)
	}

	// An unknown mode is an error, not a silent fallback.
	if _, err := buildPolicy(Config{Sandbox: sandbox.Config{Mode: "nope"}}, dir, root); err == nil {
		t.Error("an unknown mode should be an error")
	}

	if !sandbox.Available() {
		t.Skip("Landlock is unavailable on this kernel; the enforce path cannot be checked")
	}
	for _, mode := range []string{sandbox.ModeAuto, sandbox.ModeEnforce} {
		p, err := buildPolicy(Config{Sandbox: sandbox.Config{Mode: mode}}, dir, root)
		if err != nil {
			t.Fatalf("mode %s: %v", mode, err)
		}
		if p == nil || p.Workspace != dir {
			t.Errorf("mode %s: policy = %+v, want workspace %q", mode, p, dir)
		}
		// The shared samples tree rides along as read-only.
		if !contains(p.RoPaths, filepath.Join(root, "samples")) {
			t.Errorf("mode %s: RoPaths %v missing the shared samples dir", mode, p.RoPaths)
		}
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
