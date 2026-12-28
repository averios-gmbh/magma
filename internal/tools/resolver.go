package tools

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/averios-gmbh/magma/internal/log"
	"gopkg.in/yaml.v3"
)

// ExecutorMapping is the user→executor mapping: the content of the ConfigMap
// mounted in the service. Executor names are operator-chosen registry keys;
// the addresses they map to are the only DNS names the service ever dials for
// a tool command. User-supplied ids (which a static-mode deployment lets a
// client declare arbitrarily) only ever select among assignments, so they
// never reach a DNS name: an unknown user routes to the quarantine executor,
// a fixed registry key.
type ExecutorMapping struct {
	// Executors maps a registry key to the executor's address (host:port).
	Executors map[string]string `yaml:"executors"`
	// QuarantineExecutor is the registry key of the zero-egress executor
	// unmapped users are routed to. It must name a known executor.
	QuarantineExecutor string `yaml:"quarantine_executor"`
	// Assignments maps a user id to the registry key of its executor. Every
	// value must name a known executor.
	Assignments map[string]string `yaml:"assignments"`
}

// validate checks the mapping is coherent: at least one executor, a quarantine
// target that exists, and every assignment pointing at a known executor. A
// mapping that fails here is a configuration error the service must not start
// on (or, on a reload, must not adopt).
func (m ExecutorMapping) validate() error {
	if len(m.Executors) == 0 {
		return errors.New("the mapping lists no executors")
	}
	for name, addr := range m.Executors {
		if strings.TrimSpace(addr) == "" {
			return fmt.Errorf("executor %q has an empty address", name)
		}
	}
	if strings.TrimSpace(m.QuarantineExecutor) == "" {
		return errors.New("quarantine_executor is not set")
	}
	if _, ok := m.Executors[m.QuarantineExecutor]; !ok {
		return fmt.Errorf("quarantine_executor %q is not a known executor", m.QuarantineExecutor)
	}
	for user, exec := range m.Assignments {
		if _, ok := m.Executors[exec]; !ok {
			return fmt.Errorf("assignment %q points at %q, which is not a known executor", user, exec)
		}
	}
	return nil
}

// Resolver answers which executor a user's commands run on. It reads the
// mapping from a file — a mounted ConfigMap — validates it at load, and
// rereads it when the file changes (a stat per lookup), so an operator edit
// takes effect without a restart. A reload that fails (a bad edit) keeps the
// last good mapping and warns: the service must not die on a ConfigMap change.
type Resolver struct {
	path string

	mu      sync.RWMutex
	mapping ExecutorMapping
	// modTime is the file's mtime as of the last read or attempt, so a bad
	// edit is not retried on every lookup until the file changes again.
	modTime time.Time
}

// NewResolver loads and validates the mapping at path. It fails when the file
// is missing, unreadable, malformed or invalid — at startup that is fatal,
// which is the point: a service that cannot resolve its executors should not
// serve turns it would have to reroute.
func NewResolver(path string) (*Resolver, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("tools: the executor mapping path is required (tools.executor_mapping)")
	}
	r := &Resolver{path: path}
	if err := r.read(); err != nil {
		return nil, err
	}
	return r, nil
}

// read loads the mapping from the file, validates it, and records the file's
// mtime — even on failure, so a broken edit is not retried until it changes.
func (r *Resolver) read() error {
	fi, err := os.Stat(r.path)
	if err != nil {
		return fmt.Errorf("tools: stat the executor mapping %s: %w", r.path, err)
	}
	m, err := readMapping(r.path)
	r.mu.Lock()
	r.modTime = fi.ModTime()
	if err == nil {
		r.mapping = m
	}
	r.mu.Unlock()
	return err
}

func readMapping(path string) (ExecutorMapping, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ExecutorMapping{}, fmt.Errorf("tools: read the executor mapping %s: %w", path, err)
	}
	var m ExecutorMapping
	if err := yaml.Unmarshal(data, &m); err != nil {
		return ExecutorMapping{}, fmt.Errorf("tools: parse the executor mapping %s: %w", path, err)
	}
	if err := m.validate(); err != nil {
		return ExecutorMapping{}, fmt.Errorf("tools: the executor mapping %s: %w", path, err)
	}
	return m, nil
}

// Resolve returns the address and registry key of the executor a user's
// commands run on: the assignment when the user has one, the quarantine
// executor otherwise. It rereads the mapping when the file changed since the
// last lookup.
func (r *Resolver) Resolve(userID string) (addr string, executor string, err error) {
	r.refresh()
	r.mu.RLock()
	m := r.mapping
	r.mu.RUnlock()
	if len(m.Executors) == 0 {
		return "", "", errors.New("tools: the executor mapping is empty")
	}
	if exec, ok := m.Assignments[userID]; ok {
		return m.Executors[exec], exec, nil
	}
	return m.Executors[m.QuarantineExecutor], m.QuarantineExecutor, nil
}

// IsQuarantine reports whether a registry key names the quarantine executor.
func (r *Resolver) IsQuarantine(executor string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.mapping.QuarantineExecutor == executor
}

// refresh rereads the mapping when the file changed since the last read. A
// stat that fails (the file is briefly gone, say) keeps serving the last good
// mapping; so does a read that fails, with a warning.
func (r *Resolver) refresh() {
	fi, err := os.Stat(r.path)
	if err != nil {
		return
	}
	r.mu.RLock()
	seen := r.modTime
	r.mu.RUnlock()
	if fi.ModTime().Equal(seen) {
		return
	}
	if err := r.read(); err != nil {
		log.Warnf("magma: the executor mapping reload failed (%v); keeping the last good mapping", err)
	}
}
