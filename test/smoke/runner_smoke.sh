#!/usr/bin/env bash
# runner_smoke.sh — the executor split's code path, without a cluster or a
# model.
#
# It stands up a _runner daemon and a pod-mode service on scratch ports and
# checks:
#   - the runner's protocol: healthz, token enforcement, jailed exec (workspace
#     rw, /tmp and /proc denied), env pass-through with no runner leak, timeout
#     124, quarantine net=deny, cwd auto-creation;
#   - the service boots with backend=pod and loads the mapping;
#   - the service fails fast on a missing/invalid mapping.
#
# The model-driven chat turn (service -> PodBackend -> runner) is exercised
# separately (test/smoke/split_smoke.sh drives it through the compose stack);
# here the transport and the jail are what is under test.
#
# Usage: runner_smoke.sh [binary]   (default: bin/magma, from make build-cli)
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
BIN="${1:-$HERE/../../bin/magma}"

# Landlock's TCP rules need ABI v4 (Linux 6.7+); older kernels degrade the
# net policy to unrestricted, so the net check skips rather than fails there.
have_net_abi() {
  local maj min
  maj=$(uname -r | cut -d. -f1)
  min=$(uname -r | cut -d. -f2)
  [ "$maj" -gt 6 ] 2>/dev/null && return 0
  [ "$maj" -eq 6 ] && [ "$min" -ge 7 ] 2>/dev/null && return 0
  return 1
}
RUN_PORT=${RUN_PORT:-9001}
SVC_PORT=${SVC_PORT:-8083}
TOKEN=runner-smoke-token
WORK=$(mktemp -d "${TMPDIR:-/tmp}/runner-smoke.XXXXXX")
WS="$WORK/ws"; MAP="$WORK/mapping.yaml"
RUNNER_LOG="$WORK/runner.log"; SVC_LOG="$WORK/service.log"
RUNNER_PID=""; SVC_PID=""
pass=0; fail=0
ok()   { pass=$((pass+1)); echo "  ok   - $1"; }
bad()  { fail=$((fail+1)); echo "  FAIL - $1"; }
check() { # check <desc> <expected> <actual>
  if [ "$2" = "$3" ]; then ok "$1"; else bad "$1 (want '$2', got '$3')"; fi
}

cleanup() {
  [ -n "$SVC_PID" ] && kill "$SVC_PID" 2>/dev/null
  [ -n "$RUNNER_PID" ] && kill "$RUNNER_PID" 2>/dev/null
  sleep 1
  rm -rf "$WORK"
}
trap cleanup EXIT

mkdir -p "$WS/default" "$WS/samples"
cat > "$MAP" <<EOF
executors:
  exec-0: 127.0.0.1:$RUN_PORT
  quarantine: 127.0.0.1:$RUN_PORT
quarantine_executor: quarantine
assignments:
  test-user: exec-0
EOF

echo "== start the runner =="
RUNNER_PORT=$RUN_PORT RUNNER_TOKEN=$TOKEN EXECUTOR_NAME=exec-0 \
  "$BIN" _runner > "$RUNNER_LOG" 2>&1 &
RUNNER_PID=$!
for _ in $(seq 1 20); do curl -sf "http://127.0.0.1:$RUN_PORT/healthz" >/dev/null && break; sleep 0.3; done
check "runner healthz" "200" "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:$RUN_PORT/healthz)"

post() { curl -s -m 20 -X POST "http://127.0.0.1:$RUN_PORT/exec" \
  -H 'Content-Type: application/json' -H "X-Magma-Runner-Token: $TOKEN" -d "$1"; }
ENVJ="[\"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\",\"HOME=$WS/test-user\",\"TMPDIR=$WS/test-user/.tmp\",\"WORKSPACE=$WS/test-user\",\"WORKSPACE_ROOT=$WS\"]"
mkdir -p "$WS/test-user/.tmp"

echo "== runner protocol =="
check "no token is 401" "401" "$(curl -s -o /dev/null -w '%{http_code}' -X POST http://127.0.0.1:$RUN_PORT/exec -H 'Content-Type: application/json' -d '{"cmd":"/bin/sh"}')"
code=$(post '{"cmd":"/bin/sh","args":["-c","echo inside > \"$WORKSPACE/f.txt\"; cat \"$WORKSPACE/f.txt\""],"cwd":"'"$WS"'/test-user","timeout_ms":10000,"max_output":4096,"env":'"$ENVJ"',"jail":{"workspace":"'"$WS"'/test-user"}}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["stdout"].strip())')
check "jailed workspace write" "inside" "$code"
check "  file on shared fs" "inside" "$(cat "$WS/test-user/f.txt" 2>/dev/null)"
rc=$(post '{"cmd":"/bin/sh","args":["-c","echo x > /tmp/nope 2>/dev/null; echo $?"],"cwd":"'"$WS"'/test-user","timeout_ms":10000,"max_output":4096,"env":'"$ENVJ"',"jail":{"workspace":"'"$WS"'/test-user"}}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["stdout"].strip())')
check "/tmp write denied (rc=2)" "2" "$rc"
rc=$(post '{"cmd":"/bin/sh","args":["-c","ls /proc >/dev/null 2>&1; echo $?"],"cwd":"'"$WS"'/test-user","timeout_ms":10000,"max_output":4096,"env":'"$ENVJ"',"jail":{"workspace":"'"$WS"'/test-user"}}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["stdout"].strip())')
check "/proc denied (rc=2)" "2" "$rc"
envout=$(post '{"cmd":"/bin/sh","args":["-c","env | sort"],"cwd":"'"$WS"'/test-user","timeout_ms":10000,"max_output":4096,"env":'"$ENVJ"',"jail":{"workspace":"'"$WS"'/test-user"}}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["stdout"])')
case "$envout" in *SESSIONS_MONGO_URI*|*AGENT_API_KEY*) bad "env leaks a service secret";; *) ok "env is only what was sent";; esac
ec=$(post '{"cmd":"/bin/sh","args":["-c","sleep 5"],"cwd":"'"$WS"'/test-user","timeout_ms":300,"max_output":1024,"env":'"$ENVJ"',"jail":{"workspace":"'"$WS"'/test-user"}}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["exit_code"])')
check "timeout is 124" "124" "$ec"
if have_net_abi; then
  tcp=$(post '{"cmd":"/bin/sh","args":["-c","python3 -c \"import socket;socket.create_connection((chr(49)+chr(50)+chr(55)+chr(46)+chr(48)+chr(46)+chr(48)+chr(46)+chr(49),'"$RUN_PORT"'),2)\" 2>&1 | grep -c Permission"],"cwd":"'"$WS"'/test-user","timeout_ms":8000,"max_output":4096,"env":'"$ENVJ"',"jail":{"workspace":"'"$WS"'/test-user","net":"deny"}}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["stdout"].strip())')
  check "quarantine net=deny blocks TCP" "1" "$tcp"
else
  echo "  skip - quarantine net=deny (kernel below Landlock ABI v4, Linux 6.7)"
fi
# cwd auto-creation: a not-yet-existing workspace dir is created, not failed.
pwd=$(post '{"cmd":"/bin/sh","args":["-c","pwd"],"cwd":"'"$WS"'/not-yet","timeout_ms":10000,"max_output":4096,"env":'"$ENVJ"',"jail":{"workspace":"'"$WS"'/not-yet"}}' | python3 -c 'import sys,json;print(json.load(sys.stdin)["stdout"].strip())')
check "missing cwd is created" "$WS/not-yet" "$pwd"

echo "== pod-mode service boot =="
TOOLS_BACKEND=pod TOOLS_EXECUTOR_MAPPING="$MAP" TOOLS_RUNNER_TOKEN=$TOKEN \
  TOOLS_WORKSPACE_ROOT="$WS" WEB_PORT=$SVC_PORT WEB_ADDRESS=127.0.0.1 \
  "$BIN" serve > "$SVC_LOG" 2>&1 &
SVC_PID=$!
for _ in $(seq 1 30); do curl -sf "http://127.0.0.1:$SVC_PORT/health" >/dev/null && break; sleep 0.3; done
check "pod-mode service health" "200" "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:$SVC_PORT/health)"
grep -q "backend=pod" "$SVC_LOG" && ok "boot log reports backend=pod" || bad "boot log lacks backend=pod"

echo "== fail-fast on a bad mapping =="
kill "$SVC_PID" 2>/dev/null; SVC_PID=""; sleep 1
BAD_MAP="$WORK/bad.yaml"; printf 'executors:\n  e: h:9000\nquarantine_executor: ghost\n' > "$BAD_MAP"
TOOLS_BACKEND=pod TOOLS_EXECUTOR_MAPPING="$BAD_MAP" TOOLS_WORKSPACE_ROOT="$WS" \
  WEB_PORT=$SVC_PORT WEB_ADDRESS=127.0.0.1 "$BIN" serve > "$WORK/bad.log" 2>&1 &
BAD_PID=$!; sleep 2
if kill -0 "$BAD_PID" 2>/dev/null && curl -sf "http://127.0.0.1:$SVC_PORT/health" >/dev/null; then
  bad "an invalid mapping should fail fast"; kill "$BAD_PID" 2>/dev/null
else
  ok "an invalid mapping fails fast"
fi
kill "$BAD_PID" 2>/dev/null

echo
echo "runner smoke: $pass passed, $fail failed"
[ "$fail" -eq 0 ]