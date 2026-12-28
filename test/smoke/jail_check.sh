#!/bin/bash
# jail_check.sh — integration checks for the magma _sandbox helper.
#
# Usage: jail_check.sh <binary>
# Builds a workspace root with a user dir and a samples tree, runs the
# helper directly with a rendered policy and verifies every jail boundary.
# Exits non-zero when any check fails.
#
# The TCP-posture probe connects to NET_PROBE_HOST:NET_PROBE_PORT (default
# 1.1.1.1:443) — any address reachable from the host works; the unrestricted
# check expects the connect to succeed, the deny check expects it refused.
set -u
BIN="$1"

# Landlock's TCP rules need ABI v4 (Linux 6.7+); older kernels degrade the
# net policy to unrestricted, so the net checks skip rather than fail there.
have_net_abi() {
  local maj min
  maj=$(uname -r | cut -d. -f1)
  min=$(uname -r | cut -d. -f2)
  [ "$maj" -gt 6 ] 2>/dev/null && return 0
  [ "$maj" -eq 6 ] && [ "$min" -ge 7 ] 2>/dev/null && return 0
  return 1
}

ROOT=$(mktemp -d "${TMPDIR:-/tmp}/magma-jail-root.XXXXXX")
WS="$ROOT/user-1"
mkdir -p "$WS/.tmp" "$ROOT/samples"
echo "sample-data" > "$ROOT/samples/data.csv"
echo "topsecret-sibling" > "$ROOT/secret.txt"
trap 'rm -rf "$ROOT"' EXIT

PASS=0
FAIL=0

check() { # name, expected-exit, actual-exit, output
  local name="$1" want="$2" got="$3" out="$4"
  if [ "$want" = "$got" ]; then
    PASS=$((PASS+1)); printf 'PASS  %s\n' "$name"
  else
    FAIL=$((FAIL+1)); printf 'FAIL  %s (exit %s, want %s)\n' "$name" "$got" "$want"
    printf '      output: %s\n' "$(echo "$out" | head -3)"
  fi
}

run() { # runs the helper with the standard jail env; sets OUT, RC
  OUT=$(env \
    HOME="$WS" TMPDIR="$WS/.tmp" WORKSPACE="$WS" WORKSPACE_ROOT="$ROOT" \
    MAGMA_JAIL_WORKSPACE="$WS" \
    MAGMA_JAIL_RO="/usr:/lib:/lib64:/bin:/sbin:/etc:$ROOT/samples" \
    MAGMA_JAIL_DEV_NODES="/dev/null:/dev/zero:/dev/random:/dev/urandom" \
    MAGMA_JAIL_NET="${JAIL_NET:-unrestricted}" \
    MAGMA_RLIMIT_CPU=0 MAGMA_RLIMIT_AS=0 MAGMA_RLIMIT_NPROC=0 \
    MAGMA_RLIMIT_FSIZE="${JAIL_FSIZE:-536870912}" \
    "$BIN" _sandbox -- /bin/sh -c "$1" 2>&1)
  RC=$?
}

echo "== workspace is read-write =="
run 'echo data > "$WORKSPACE/ok.txt" && cat "$WORKSPACE/ok.txt"'
check "workspace write+read" 0 "$RC" "$OUT"
run 'echo x > "$TMPDIR/tmpfile" && cat "$TMPDIR/tmpfile"'
check "TMPDIR (workspace/.tmp) writable" 0 "$RC" "$OUT"

echo "== system tree is read-only =="
run 'echo x > /etc/magma-jail-probe'
check "write /etc denied" 2 "$RC" "$OUT"
run 'head -1 /etc/passwd'
check "read /etc/passwd allowed" 0 "$RC" "$OUT"

echo "== outside the workspace is denied =="
run 'echo x > /tmp/magma-outside-probe'
check "write /tmp denied" 2 "$RC" "$OUT"
run 'ls "$WORKSPACE_ROOT"'
check "list the workspace root denied" 2 "$RC" "$OUT"
run 'cat "$WORKSPACE_ROOT/secret.txt"'
check "read a sibling's file denied" 1 "$RC" "$OUT"

echo "== the shared samples tree is read-only =="
run 'cat "$WORKSPACE_ROOT/samples/data.csv"'
check "read samples allowed" 0 "$RC" "$OUT"
run 'echo x > "$WORKSPACE_ROOT/samples/data.csv"'
check "write samples denied" 2 "$RC" "$OUT"

echo "== /proc is denied =="
run 'ls /proc >/dev/null'
check "list /proc denied" 2 "$RC" "$OUT"
run 'cat /proc/self/environ >/dev/null'
check "open /proc/self/environ denied" 1 "$RC" "$OUT"

echo "== device files =="
run 'echo junk > /dev/null && echo devnull-ok'
check "/dev/null writable" 0 "$RC" "$OUT"
run 'head -c 4 /dev/urandom | wc -c'
check "/dev/urandom readable" 0 "$RC" "$OUT"

echo "== interpreters and libraries work =="
run 'python3 -c "print(6*7)"'
check "python3 runs" 0 "$RC" "$OUT"

echo "== the scrubbed environment is what the command sees =="
run 'printf "%s" "$HOME:$TMPDIR:$WORKSPACE:$WORKSPACE_ROOT:$PATH"'
check "env probe runs" 0 "$RC" "$OUT"
if [ "$OUT" = "$WS:$WS/.tmp:$WS:$ROOT:$PATH" ]; then
  PASS=$((PASS+1)); printf 'PASS  env values exact\n'
else
  FAIL=$((FAIL+1)); printf 'FAIL  env values: %s\n' "$OUT"
fi
run 'env | grep -c MAGMA_ || true'
if [ "$OUT" = "0" ]; then PASS=$((PASS+1)); printf 'PASS  handoff vars stripped\n'
else FAIL=$((FAIL+1)); printf 'FAIL  handoff vars visible: %s\n' "$OUT"; fi

echo "== rlimit fsize =="
JAIL_FSIZE=1024
run 'dd if=/dev/zero of="$WORKSPACE/big.bin" bs=512 count=16 2>/dev/null; stat -c %s "$WORKSPACE/big.bin" 2>/dev/null || echo 0'
# The write dies on SIGXFSZ: the file stays at or below the bound.
if [ "${OUT:-0}" -le 1024 ]; then
  PASS=$((PASS+1)); printf 'PASS  fsize bound holds (size=%s)\n' "${OUT:-?}"
else
  FAIL=$((FAIL+1)); printf 'FAIL  fsize bound: size=%s\n' "$OUT"
fi
JAIL_FSIZE=536870912

echo "== TCP posture =="
if ! have_net_abi; then
  echo "SKIP  TCP posture (kernel below Landlock ABI v4, Linux 6.7)"
else
  NET_PROBE_HOST=${NET_PROBE_HOST:-1.1.1.1}
  NET_PROBE_PORT=${NET_PROBE_PORT:-443}
  NET_PROBE='python3 -c "import sys,socket; s=socket.create_connection((sys.argv[1],int(sys.argv[2])),4); s.close(); print(\"net-ok\")" '"$NET_PROBE_HOST $NET_PROBE_PORT"
  JAIL_NET=unrestricted
  run "$NET_PROBE"
  check "unrestricted: TCP connect allowed" 0 "$RC" "$OUT"
  JAIL_NET=deny
  run "$NET_PROBE"
  if [ "$RC" -ne 0 ]; then
    PASS=$((PASS+1)); printf 'PASS  deny: TCP connect refused (rc=%s)\n' "$RC"
  else
    FAIL=$((FAIL+1)); printf 'FAIL  deny: TCP connect succeeded\n'
  fi
  JAIL_NET=unrestricted
fi

echo
echo "jail_check: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]