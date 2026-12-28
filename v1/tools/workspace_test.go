package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeSegment(t *testing.T) {
	// Values that must pass through untouched.
	for _, id := range []string{
		"user-123",
		"550e8400-e29b-41d4-a716-446655440000",
		"user_1",
	} {
		if got := sanitizeSegment(id); got != id {
			t.Errorf("sanitizeSegment(%q) = %q, want it unchanged", id, got)
		}
	}

	// Empty and dot-only values fall back to a safe name.
	for _, id := range []string{"", "   ", ".", "..", "..."} {
		got := sanitizeSegment(id)
		if got != "default" {
			t.Errorf("sanitizeSegment(%q) = %q, want %q", id, got, "default")
		}
	}

	// A traversal attempt never yields a separator or a bare dot segment.
	got := sanitizeSegment("../../etc/passwd")
	if strings.ContainsAny(got, "/\\") {
		t.Errorf("sanitizeSegment kept a separator: %q", got)
	}
	if got == "." || got == ".." {
		t.Errorf("sanitizeSegment yielded a bare dot segment: %q", got)
	}
}

func TestSanitizeFilename(t *testing.T) {
	// A plain name passes through untouched.
	if got := SanitizeFilename("report.csv"); got != "report.csv" {
		t.Errorf("SanitizeFilename(plain) = %q, want it unchanged", got)
	}

	// Directory components are dropped, however they are written.
	for _, in := range []string{"../../etc/passwd", "/tmp/x/report.csv", `C:\Users\me\data.csv`} {
		want := map[string]string{
			"../../etc/passwd":     "passwd",
			"/tmp/x/report.csv":    "report.csv",
			`C:\Users\me\data.csv`: "data.csv",
		}[in]
		if got := SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}

	// A sanitised name never carries a separator.
	if got := SanitizeFilename("../../evil.csv"); strings.ContainsAny(got, "/\\") {
		t.Errorf("SanitizeFilename kept a separator: %q", got)
	}

	// Characters outside the unreserved set become dashes.
	if got := SanitizeFilename("my report (final).csv"); got != "my-report--final-.csv" {
		t.Errorf("SanitizeFilename(spaces) = %q, want %q", got, "my-report--final-.csv")
	}

	// Empty and dot-only names fall back to a safe name.
	for _, name := range []string{"", "   ", ".", "...", "/"} {
		if got := SanitizeFilename(name); got != "file" {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", name, got, "file")
		}
	}

	// A very long name is capped like an id is.
	long := strings.Repeat("a", 200) + ".csv"
	if got := SanitizeFilename(long); len(got) > 100 {
		t.Errorf("SanitizeFilename(long) = %d chars, want at most 100", len(got))
	}
}

func TestResolvePath(t *testing.T) {
	base := filepath.Join(string(os.PathSeparator), "base")

	// A nested relative path stays inside.
	got, err := resolvePath(base, "scripts/clean.py")
	if err != nil {
		t.Fatalf("resolvePath nested: %v", err)
	}
	if want := filepath.Join(base, "scripts", "clean.py"); got != want {
		t.Errorf("resolvePath nested = %q, want %q", got, want)
	}

	// An absolute save_as is treated as relative to the base, so it stays in.
	got, err = resolvePath(base, "/etc/passwd")
	if err != nil {
		t.Fatalf("resolvePath absolute: %v", err)
	}
	if !strings.HasPrefix(got, base+string(os.PathSeparator)) {
		t.Errorf("resolvePath absolute escaped the base: %q", got)
	}

	// Climbing out is refused.
	if _, err := resolvePath(base, "../evil.py"); err == nil {
		t.Error("resolvePath(..) should refuse a path that escapes the base")
	}
	if _, err := resolvePath(base, "a/../../evil"); err == nil {
		t.Error("resolvePath(a/../../evil) should refuse a path that escapes the base")
	}
}

func TestWorkspaceDir(t *testing.T) {
	root := t.TempDir()
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatalf("NewWorkspace: %v", err)
	}

	a, err := ws.Dir("user-a")
	if err != nil {
		t.Fatalf("Dir(user-a): %v", err)
	}
	b, err := ws.Dir("user-b")
	if err != nil {
		t.Fatalf("Dir(user-b): %v", err)
	}
	if a == b {
		t.Errorf("distinct ids share a directory: %q", a)
	}
	for _, dir := range []string{a, b} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("workspace dir not created: %v", err)
		}
		if !info.IsDir() {
			t.Errorf("workspace path is not a directory: %q", dir)
		}
		if !strings.HasPrefix(dir, ws.Root()+string(os.PathSeparator)) {
			t.Errorf("workspace dir %q escaped the root %q", dir, ws.Root())
		}
	}

	// An empty id lands in a shared default directory under the root.
	def, err := ws.Dir("")
	if err != nil {
		t.Fatalf("Dir(empty): %v", err)
	}
	if filepath.Base(def) != "default" {
		t.Errorf("empty id dir = %q, want it under a 'default' segment", def)
	}

	// A traversal id cannot escape the root.
	evil, err := ws.Dir("../../etc")
	if err != nil {
		t.Fatalf("Dir(traversal): %v", err)
	}
	if !strings.HasPrefix(evil, ws.Root()+string(os.PathSeparator)) {
		t.Errorf("traversal id dir %q escaped the root", evil)
	}
}

func TestNewWorkspaceRejectsEmptyRoot(t *testing.T) {
	if _, err := NewWorkspace("  "); err == nil {
		t.Error("NewWorkspace should reject an empty root")
	}
}

func TestResolveTimeout(t *testing.T) {
	cfg := Config{TimeoutDefaultS: 60, TimeoutMaxS: 600}.WithDefaults()

	if got := resolveTimeout(cfg, 0); got.Seconds() != 60 {
		t.Errorf("resolveTimeout(0) = %v, want 60s", got)
	}
	if got := resolveTimeout(cfg, 30); got.Seconds() != 30 {
		t.Errorf("resolveTimeout(30) = %v, want 30s", got)
	}
	// A request above the maximum is clamped.
	if got := resolveTimeout(cfg, 9999); got.Seconds() != 600 {
		t.Errorf("resolveTimeout(9999) = %v, want the 600s cap", got)
	}
}

func TestWithDefaults(t *testing.T) {
	cfg := Config{}.WithDefaults()
	if cfg.WorkspaceRoot != DefaultWorkspaceRoot {
		t.Errorf("WorkspaceRoot default = %q", cfg.WorkspaceRoot)
	}
	if cfg.TimeoutDefaultS != DefaultTimeoutSeconds || cfg.TimeoutMaxS != DefaultMaxTimeoutSeconds {
		t.Errorf("timeout defaults = %d/%d", cfg.TimeoutDefaultS, cfg.TimeoutMaxS)
	}
	if cfg.MaxOutputBytes != DefaultMaxOutputBytes {
		t.Errorf("MaxOutputBytes default = %d", cfg.MaxOutputBytes)
	}
	if cfg.PythonBin != DefaultPythonBin || cfg.ShellBin != DefaultShellBin {
		t.Errorf("bin defaults = %q/%q", cfg.PythonBin, cfg.ShellBin)
	}
}
