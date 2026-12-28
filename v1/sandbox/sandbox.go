// Package sandbox confines the magma's tool child processes with
// Landlock: a filesystem jail around the user's workspace directory plus a
// curated read-only system tree, an optional TCP port restriction and rlimit
// bounds. Landlock is irreversible for a process, so the policy is applied by
// a helper (the magma's hidden _sandbox mode) that sets it up and then
// execs the command — the parent spawns the helper like any other child and
// keeps its timeout, process-group kill and output-cap semantics.
//
// The handoff is environment-only: the parent renders the policy into
// MAGMA_JAIL_* / MAGMA_RLIMIT_* variables, the helper applies it, strips those
// variables from the environment and execs. Nothing sensitive rides in argv.
package sandbox

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Environment keys the helper and its parent exchange.
const (
	// EnvWorkspace names the read-write hierarchy: the user's workspace
	// directory, which the jail also serves as HOME.
	EnvWorkspace = "MAGMA_JAIL_WORKSPACE"
	// EnvRo is the colon-separated list of read-only system paths.
	EnvRo = "MAGMA_JAIL_RO"
	// EnvDevNodes is the colon-separated list of device files the command
	// may read and write (null, zero, random, urandom).
	EnvDevNodes = "MAGMA_JAIL_DEV_NODES"
	// EnvNet selects the TCP posture: unrestricted, allowlist or deny.
	EnvNet = "MAGMA_JAIL_NET"
	// EnvNetPorts is the comma-separated TCP port allow-list of allowlist
	// mode.
	EnvNetPorts = "MAGMA_JAIL_NET_PORTS"
	// EnvRlimitCPU bounds cumulative CPU seconds (0 disables).
	EnvRlimitCPU = "MAGMA_RLIMIT_CPU"
	// EnvRlimitAS bounds the virtual address space in bytes (0 disables).
	EnvRlimitAS = "MAGMA_RLIMIT_AS"
	// EnvRlimitNProc bounds the process count for the uid (0 disables).
	EnvRlimitNProc = "MAGMA_RLIMIT_NPROC"
	// EnvRlimitFSize bounds the size of a single written file in bytes
	// (0 disables).
	EnvRlimitFSize = "MAGMA_RLIMIT_FSIZE"
)

// NetMode is the TCP posture of a policy.
type NetMode string

const (
	// NetUnrestricted does not handle the network rights at all: TCP is
	// governed by nothing the jail adds (the node or pod policy decides).
	NetUnrestricted NetMode = "unrestricted"
	// NetAllowlist handles the TCP rights and allows only the configured
	// ports. Needs Landlock ABI v4; older kernels fall back to
	// unrestricted (the pod policy is the boundary there).
	NetAllowlist NetMode = "allowlist"
	// NetDeny handles the TCP rights and adds no rules: every TCP connect
	// and bind is denied.
	NetDeny NetMode = "deny"
)

// RLimits are the resource bounds applied to the command before the jail.
// Zero disables a bound. RLIMIT_NPROC counts per uid, which is only safe
// where the uid runs nothing but tool children (an executor pod), so it
// defaults to off.
type RLimits struct {
	// CPUSeconds bounds the cumulative CPU time in seconds.
	CPUSeconds int64
	// AsBytes bounds the virtual address space in bytes.
	AsBytes int64
	// NProc bounds the number of processes for the uid.
	NProc int64
	// FSizeBytes bounds the size of any single file written.
	FSizeBytes int64
}

// DefaultRoPaths is the curated read-only system tree the command may read
// and execute: interpreters, libraries, configuration. Deployment-specific
// locations extend it through the configuration.
var DefaultRoPaths = []string{
	"/usr", "/lib", "/lib64", "/bin", "/sbin", "/etc",
}

// DefaultDevNodes are the device files a command may read and write. The
// block and character devices that matter to a shell session and its data
// work — nothing else is exposed.
var DefaultDevNodes = []string{
	"/dev/null", "/dev/zero", "/dev/random", "/dev/urandom",
}

// Policy is the jail a single command runs under.
type Policy struct {
	// Workspace is the read-write hierarchy (the user's workspace
	// directory). It must exist.
	Workspace string
	// RoPaths are the read-only system paths.
	RoPaths []string
	// DevNodes are the read-write device files.
	DevNodes []string
	// Net is the TCP posture.
	Net NetMode
	// NetPorts is the allow-list of allowlist mode.
	NetPorts []int
	// RLimits bounds the command's resources.
	RLimits RLimits
}

// PolicyFromEnv reads the policy the parent rendered. It fails when the
// workspace is missing or a field is malformed — the helper must never run a
// command unjailed because its parameters did not decode.
func PolicyFromEnv() (Policy, error) {
	env := os.Environ()
	get := func(key string) string {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, key+"="); ok {
				return v
			}
		}
		return ""
	}
	ws := strings.TrimSpace(get(EnvWorkspace))
	if ws == "" {
		return Policy{}, errors.New("sandbox: " + EnvWorkspace + " is not set")
	}
	p := Policy{Workspace: ws}
	if v := get(EnvRo); v != "" {
		for _, part := range strings.Split(v, ":") {
			if part = strings.TrimSpace(part); part != "" {
				p.RoPaths = append(p.RoPaths, part)
			}
		}
	}
	if v := get(EnvDevNodes); v != "" {
		for _, part := range strings.Split(v, ":") {
			if part = strings.TrimSpace(part); part != "" {
				p.DevNodes = append(p.DevNodes, part)
			}
		}
	}
	switch NetMode(strings.TrimSpace(get(EnvNet))) {
	case NetUnrestricted, "":
		p.Net = NetUnrestricted
	case NetAllowlist:
		p.Net = NetAllowlist
	case NetDeny:
		p.Net = NetDeny
	default:
		return Policy{}, fmt.Errorf("sandbox: unknown %s value %q", EnvNet, get(EnvNet))
	}
	if v := strings.TrimSpace(get(EnvNetPorts)); v != "" {
		for _, part := range strings.Split(v, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || n <= 0 || n > 65535 {
				return Policy{}, fmt.Errorf("sandbox: bad port %q in %s", part, EnvNetPorts)
			}
			p.NetPorts = append(p.NetPorts, n)
		}
	}
	var err error
	if p.RLimits.CPUSeconds, err = int64FromEnv(get, EnvRlimitCPU); err != nil {
		return Policy{}, err
	}
	if p.RLimits.AsBytes, err = int64FromEnv(get, EnvRlimitAS); err != nil {
		return Policy{}, err
	}
	if p.RLimits.NProc, err = int64FromEnv(get, EnvRlimitNProc); err != nil {
		return Policy{}, err
	}
	if p.RLimits.FSizeBytes, err = int64FromEnv(get, EnvRlimitFSize); err != nil {
		return Policy{}, err
	}
	return p, nil
}

func int64FromEnv(get func(string) string, key string) (int64, error) {
	v := strings.TrimSpace(get(key))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("sandbox: bad %s value %q", key, v)
	}
	return n, nil
}

// Env renders the policy as the environment additions the helper reads.
func (p Policy) Env() []string {
	env := []string{EnvWorkspace + "=" + p.Workspace}
	if len(p.RoPaths) > 0 {
		env = append(env, EnvRo+"="+strings.Join(p.RoPaths, ":"))
	}
	if len(p.DevNodes) > 0 {
		env = append(env, EnvDevNodes+"="+strings.Join(p.DevNodes, ":"))
	}
	net := p.Net
	if net == "" {
		net = NetUnrestricted
	}
	env = append(env, EnvNet+"="+string(net))
	if len(p.NetPorts) > 0 {
		parts := make([]string, len(p.NetPorts))
		for i, n := range p.NetPorts {
			parts[i] = strconv.Itoa(n)
		}
		env = append(env, EnvNetPorts+"="+strings.Join(parts, ","))
	}
	env = append(env,
		EnvRlimitCPU+"="+strconv.FormatInt(p.RLimits.CPUSeconds, 10),
		EnvRlimitAS+"="+strconv.FormatInt(p.RLimits.AsBytes, 10),
		EnvRlimitNProc+"="+strconv.FormatInt(p.RLimits.NProc, 10),
		EnvRlimitFSize+"="+strconv.FormatInt(p.RLimits.FSizeBytes, 10),
	)
	return env
}

// StripEnv drops every jail variable from env, so the exec'd command never
// sees the handoff.
func StripEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "MAGMA_JAIL_") || strings.HasPrefix(kv, "MAGMA_RLIMIT_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// abi caches the Landlock ABI probe: the syscall query is stable for the
// life of the process.
var abi = func() int {
	r1, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET,
		0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(r1)
}()

// ABI reports the Landlock ABI version of the running kernel, or 0 when
// Landlock is unavailable (kernel without it, not enabled at boot, or the
// syscalls are blocked).
func ABI() int { return abi }

// Available reports whether the jail can be enforced on this kernel.
func Available() bool { return abi >= 1 }

// Kernel struct layouts. Landlock structs only grow: passing a smaller size
// than the running kernel knows is accepted (the kernel zero-fills the rest),
// so these minimal layouts work from ABI v1 up.
type rulesetAttr struct {
	handledAccessFS  uint64
	handledAccessNet uint64
}

type pathBeneathAttr struct {
	allowedAccess uint64
	parentFd      int32
}

type netPortAttr struct {
	allowedAccess uint64
	port          uint64
}

const (
	rulePathBeneath = 0x1
	ruleNetPort     = 0x2
)

// fsRights returns the filesystem rights the ruleset handles, masked to the
// running ABI: REFER needs v2, TRUNCATE v3.
func fsRights(abi int) uint64 {
	var handled uint64 = unix.LANDLOCK_ACCESS_FS_EXECUTE |
		unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
		unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
		unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM
	if abi >= 2 {
		handled |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		handled |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	return handled
}

// netRights returns the TCP rights the ruleset handles, or 0 when the policy
// leaves TCP alone or the ABI is too old to restrict it (v4 introduced the
// TCP rights; on older kernels the pod or node policy is the boundary).
func netRights(p Policy, abi int) uint64 {
	if p.Net == NetUnrestricted || abi < 4 {
		return 0
	}
	return unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
}

// Apply enforces the policy on the calling process: resource bounds first,
// then no-new-privileges, then the ruleset. The enforcement is irreversible
// and inherited by every child, so it runs exactly once — in the helper,
// immediately before the exec.
func Apply(p Policy) error {
	if err := applyRLimits(p.RLimits); err != nil {
		return err
	}
	if abi < 1 {
		return errors.New("sandbox: Landlock is not available on this kernel")
	}
	handledFS := fsRights(abi)
	handledNet := netRights(p, abi)

	attr := rulesetAttr{handledAccessFS: handledFS, handledAccessNet: handledNet}
	rulesetFd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return fmt.Errorf("sandbox: create ruleset: %w", errno)
	}
	defer unix.Close(int(rulesetFd))

	// The workspace: every right the ruleset handles.
	if err := addPathRule(int(rulesetFd), p.Workspace, handledFS); err != nil {
		return err
	}
	// The system tree: read and execute, never write.
	ro := handledFS & (unix.LANDLOCK_ACCESS_FS_EXECUTE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR)
	for _, path := range p.RoPaths {
		if err := addPathRule(int(rulesetFd), path, ro); err != nil {
			return err
		}
	}
	// The device files: read and write.
	dev := handledFS & (unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE)
	for _, path := range p.DevNodes {
		if err := addPathRule(int(rulesetFd), path, dev); err != nil {
			return err
		}
	}
	// TCP: allow-list the ports, or handle the rights without any rule,
	// which denies every connect and bind.
	if handledNet != 0 {
		for _, port := range p.NetPorts {
			rule := netPortAttr{allowedAccess: handledNet, port: uint64(port)}
			// landlock_add_rule takes a fourth flags argument; Syscall6
			// passes it (zero), the remaining slots are ignored.
			_, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE,
				uintptr(rulesetFd), uintptr(ruleNetPort),
				uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
			if errno != 0 {
				return fmt.Errorf("sandbox: allow TCP port %d: %w", port, errno)
			}
		}
	}

	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("sandbox: set no_new_privs: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF,
		uintptr(rulesetFd), 0, 0); errno != 0 {
		return fmt.Errorf("sandbox: restrict self: %w", errno)
	}
	return nil
}

// addPathRule grants rights on one path hierarchy.
func addPathRule(rulesetFd int, path string, rights uint64) error {
	if rights == 0 {
		return nil
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		// A curated path that does not exist on this machine (a deployment
		// may lack /lib64, say) is skipped, not fatal: the jail degrades to
		// the paths that are there.
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("sandbox: open %s: %w", path, err)
	}
	defer unix.Close(fd)
	rule := pathBeneathAttr{allowedAccess: rights, parentFd: int32(fd)}
	// landlock_add_rule takes a fourth flags argument; Syscall6 passes it
	// (zero), the remaining slots are ignored.
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE,
		uintptr(rulesetFd), uintptr(rulePathBeneath),
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("sandbox: rule on %s: %w", path, errno)
	}
	return nil
}

// applyRLimits sets the configured bounds. A bound above the current hard
// limit cannot be raised without privilege, which the kernel rejects; that
// surfaces as an error rather than a silently skipped bound.
func applyRLimits(l RLimits) error {
	set := func(res int, value int64, name string) error {
		if value <= 0 {
			return nil
		}
		lim := unix.Rlimit{Cur: uint64(value), Max: uint64(value)}
		if err := unix.Setrlimit(res, &lim); err != nil {
			return fmt.Errorf("sandbox: set %s: %w", name, err)
		}
		return nil
	}
	if err := set(unix.RLIMIT_CPU, l.CPUSeconds, "cpu"); err != nil {
		return err
	}
	if err := set(unix.RLIMIT_AS, l.AsBytes, "address space"); err != nil {
		return err
	}
	if err := set(unix.RLIMIT_NPROC, l.NProc, "process count"); err != nil {
		return err
	}
	return set(unix.RLIMIT_FSIZE, l.FSizeBytes, "file size")
}
