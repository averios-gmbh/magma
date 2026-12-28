package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Workspace maps an id — in practice a user id — to a directory below a
// root, creating it on demand. The id and any relative path are sanitised so
// they can never escape the root: the workspace is the boundary the agent's
// scripts run inside.
type Workspace struct {
	root string
}

// NewWorkspace returns a Workspace below root. The root is made absolute and
// created if it does not exist yet.
func NewWorkspace(root string) (*Workspace, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("tools: workspace root is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("tools: resolve workspace root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("tools: create workspace root: %w", err)
	}
	return &Workspace{root: abs}, nil
}

// Root returns the absolute workspace root.
func (w *Workspace) Root() string {
	return w.root
}

// Dir returns the directory for an id — in practice a user id, the workspace
// every conversation of that user shares — creating it. An empty id maps to a
// shared "default" workspace, so a headless run still has somewhere to work.
func (w *Workspace) Dir(id string) (string, error) {
	dir, err := resolvePath(w.root, sanitizeSegment(id))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("tools: create workspace: %w", err)
	}
	return dir, nil
}

// ResolveIn joins rel onto dir and checks the result stays inside dir. It backs
// run_python's save_as, so a script path can never escape the
// workspace. rel may name nested directories ("scripts/clean.py").
func (w *Workspace) ResolveIn(dir, rel string) (string, error) {
	return resolvePath(dir, rel)
}

// resolvePath joins rel onto base and refuses a path that climbs out of base.
func resolvePath(base, rel string) (string, error) {
	cleanBase := filepath.Clean(base)
	joined := filepath.Clean(filepath.Join(base, rel))
	if joined != cleanBase && !strings.HasPrefix(joined, cleanBase+string(os.PathSeparator)) {
		return "", fmt.Errorf("tools: path %q escapes the workspace", rel)
	}
	return joined, nil
}

// SanitizeFilename reduces an uploaded file name to a single safe path
// segment: directory components are dropped (a client may send a full path)
// and every character that is not unreserved becomes a dash. A name that is
// empty or dot-only falls back to "file".
func SanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if strings.Trim(name, ". \t") == "" {
		return "file"
	}
	return sanitizeSegment(name)
}

// sanitizeSegment reduces an id to a single safe path segment: only
// unreserved characters survive, everything else becomes a dash, and a value
// that would be empty or a bare dot falls back to "default".
func sanitizeSegment(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "default"
	}
	var b strings.Builder
	b.Grow(len(id))
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		out = "default"
	}
	if len(out) > 100 {
		out = out[:100]
	}
	return out
}
