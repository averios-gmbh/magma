package tools

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeMapping writes a mapping file and returns its path.
func writeMapping(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "executors.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const validMapping = `
executors:
  exec-0: exec-0.magma-exec.svc.cluster.local:9000
  quarantine: exec-quarantine.magma-exec.svc.cluster.local:9000
quarantine_executor: quarantine
assignments:
  alice: exec-0
  bob: exec-0
`

func TestResolverResolve(t *testing.T) {
	path := writeMapping(t, validMapping)
	r, err := NewResolver(path)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}

	// A mapped user lands on their assigned executor.
	for _, user := range []string{"alice", "bob"} {
		addr, exec, err := r.Resolve(user)
		if err != nil {
			t.Fatalf("Resolve(%s): %v", user, err)
		}
		if exec != "exec-0" {
			t.Errorf("Resolve(%s) executor = %q, want exec-0", user, exec)
		}
		if want := "exec-0.magma-exec.svc.cluster.local:9000"; addr != want {
			t.Errorf("Resolve(%s) addr = %q, want %q", user, addr, want)
		}
	}

	// An unmapped user lands on the quarantine executor, never on a real one.
	addr, exec, err := r.Resolve("someone-unknown")
	if err != nil {
		t.Fatalf("Resolve(unknown): %v", err)
	}
	if exec != "quarantine" {
		t.Errorf("Resolve(unknown) executor = %q, want quarantine", exec)
	}
	if want := "exec-quarantine.magma-exec.svc.cluster.local:9000"; addr != want {
		t.Errorf("Resolve(unknown) addr = %q, want %q", addr, want)
	}

	// The empty id (the shared "default" workspace) is just another unmapped
	// user: quarantine.
	if _, exec, _ := r.Resolve(""); exec != "quarantine" {
		t.Errorf("Resolve(\"\") executor = %q, want quarantine", exec)
	}

	if !r.IsQuarantine("quarantine") {
		t.Error("IsQuarantine(quarantine) = false, want true")
	}
	if r.IsQuarantine("exec-0") {
		t.Error("IsQuarantine(exec-0) = true, want false")
	}
}

func TestResolverValidation(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"no executors", "quarantine_executor: q\nassignments: {}\n"},
		{"empty address", "executors:\n  e: \"\"\nquarantine_executor: e\n"},
		{"quarantine not set", "executors:\n  e: h:9000\n"},
		{"quarantine unknown", "executors:\n  e: h:9000\nquarantine_executor: nope\n"},
		{"assignment unknown executor", "executors:\n  e: h:9000\nquarantine_executor: e\nassignments:\n  u: ghost\n"},
		{"malformed yaml", "executors: [oops\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeMapping(t, tc.content)
			if _, err := NewResolver(path); err == nil {
				t.Error("NewResolver should reject an invalid mapping")
			}
		})
	}
}

func TestResolverMissingPath(t *testing.T) {
	if _, err := NewResolver(""); err == nil {
		t.Error("an empty mapping path should be an error")
	}
	if _, err := NewResolver(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("a missing mapping file should be an error")
	}
}

func TestResolverHotReload(t *testing.T) {
	path := writeMapping(t, validMapping)
	r, err := NewResolver(path)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if _, exec, _ := r.Resolve("carol"); exec != "quarantine" {
		t.Fatalf("carol should start unmapped, got %q", exec)
	}

	// An operator adds carol to exec-0; the next lookup must see it without a
	// restart. The mtime granularity is coarse, so nudge the file forward.
	updated := validMapping + "  carol: exec-0\n"
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	forceNewerMTime(t, path)
	if _, exec, _ := r.Resolve("carol"); exec != "exec-0" {
		t.Errorf("after reload carol = %q, want exec-0", exec)
	}
}

func TestResolverBadReloadKeepsLastGood(t *testing.T) {
	path := writeMapping(t, validMapping)
	r, err := NewResolver(path)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}

	// A bad edit must not take the resolver down: it keeps the last good
	// mapping and keeps resolving.
	if err := os.WriteFile(path, []byte("executors: [oops\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	forceNewerMTime(t, path)
	if _, exec, err := r.Resolve("alice"); err != nil {
		t.Fatalf("Resolve after a bad reload: %v", err)
	} else if exec != "exec-0" {
		t.Errorf("alice = %q after a bad reload, want exec-0 (last good mapping)", exec)
	}
}

// forceNewerMTime bumps a file's mtime a second into the future so a stat-based
// reload sees a change even when the writes land within one timestamp tick.
func forceNewerMTime(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	future := fi.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}
