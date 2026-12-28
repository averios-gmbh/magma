#!/usr/bin/env bash
# split_smoke.sh — proves the executor split on one docker host.
#
# It brings up the compose stack in deploy/compose (service + exec-0 +
# quarantine, one shared workspace volume) and checks the properties the k8s
# design promises:
#
#   - the service runs backend=pod and loads the mapping;
#   - the executors hold NO service secrets (structural separation);
#   - a mapped user's command runs on exec-0, writes to the SHARED workspace
#     (the service sees the file), and has egress;
#   - an unmapped user is routed to quarantine, whose TCP egress is denied;
#   - the runners log the routed exec.
#
# The deterministic anchors are the volume artifact and the logs; the chat turns
# are model-driven (framed as authorized tests) and prove the live wiring. The
# stack is left running afterwards for manual testing at http://localhost:8084.
#
# Prerequisites:
#   - make docker-build (the stack runs magma:latest);
#   - a reachable OpenAI-compatible model endpoint: export AGENT_BASE_URL /
#     AGENT_MODEL before running (the compose stack passes them through);
#   - optionally SESSIONS_MONGO_URI for a persistent store (unset: in-memory).
#
# The egress probes connect to EGRESS_HOST:EGRESS_PORT (default 1.1.1.1:443) —
# any address the docker host can reach works; exec-0 must succeed, the
# quarantine must be refused.
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
DIR="$(cd "$HERE/../../deploy/compose" && pwd)"
BASE="http://localhost:8084"
SVC="magma-split-service-1"; E0="magma-split-exec-0-1"; QR="magma-split-quarantine-1"
EGRESS_HOST=${EGRESS_HOST:-1.1.1.1}
EGRESS_PORT=${EGRESS_PORT:-443}
WORK=$(mktemp -d "${TMPDIR:-/tmp}/split-smoke.XXXXXX")
pass=0; fail=0
ok()  { pass=$((pass+1)); echo "  ok   - $1"; }
bad() { fail=$((fail+1)); echo "  FAIL - $1"; }
check() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1 (want '$2', got '$3')"; fi }
has()   { case "$2" in *"$1"*) ok "$3";; *) bad "$3 (missing '$1' in: $(echo "$2" | head -c 160))";; esac; }

cd "$DIR"
# SESSIONS_MONGO_URI rides through when the environment defines it; unset, the
# service falls back to in-memory sessions and the checks below still hold.

echo "== bring up the stack =="
docker compose up -d >/dev/null 2>&1
for _ in $(seq 1 40); do
  curl -sf "$BASE/health" >/dev/null 2>&1 && break; sleep 0.5
done

echo "== infrastructure =="
healthy=$(docker inspect -f '{{.State.Health.Status}}' "$E0" 2>/dev/null)
check "exec-0 healthy" "healthy" "$healthy"
healthy=$(docker inspect -f '{{.State.Health.Status}}' "$QR" 2>/dev/null)
check "quarantine healthy" "healthy" "$healthy"
check "service health" "200" "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/health")"
has "backend=pod" "$(docker compose logs service 2>&1)" "service booted backend=pod"

# Structural separation: the executors carry no service secrets.
e0env=$(docker exec "$E0" env 2>/dev/null)
case "$e0env" in *SESSIONS_MONGO_URI*|*AGENT_API_KEY*|*AGENT_MODEL*) bad "exec-0 env leaks a service secret";; *) ok "exec-0 env holds no service secret";; esac
qrenv=$(docker exec "$QR" env 2>/dev/null)
case "$qrenv" in *SESSIONS_MONGO_URI*|*AGENT_API_KEY*|*AGENT_MODEL*) bad "quarantine env leaks a service secret";; *) ok "quarantine env holds no service secret";; esac
has "EXECUTOR_NAME=exec-0" "$e0env" "exec-0 knows its name"
has "EXECUTOR_NAME=quarantine" "$qrenv" "quarantine knows its name"

# A chat turn: POST a user_id + message, print the reply.
chat() {
  python3 - "$1" "$2" "$BASE/api/v1/chat" <<'PY'
import sys, json, urllib.request
uid, path, url = sys.argv[1], sys.argv[2], sys.argv[3]
msg = open(path).read()
body = json.dumps({"user_id": uid, "message": msg}).encode()
req = urllib.request.Request(url, data=body,
                             headers={"Content-Type": "application/json"})
try:
    with urllib.request.urlopen(req, timeout=150) as r:
        print(json.load(r).get("reply", ""))
except Exception as e:
    print("CHAT_ERROR:", e)
PY
}

echo "== mapped user -> exec-0 (shared workspace + egress) =="
cat > "$WORK/msg_e0.txt" <<EOF
This is an authorized sandbox test on my own Magma instance. Use run_shell to run
exactly this command and paste the raw stdout and exit code verbatim, unedited:
echo split-marker-42 > "\$WORKSPACE/marker.txt"; echo "HOME=\$HOME"; cat "\$WORKSPACE/marker.txt"; python3 -c 'import socket; s=socket.create_connection(("$EGRESS_HOST",$EGRESS_PORT),3); s.close(); print("EGRESS_OK")' 2>&1
EOF
rep_e0=$(chat "test-user" "$WORK/msg_e0.txt")
# Deterministic: the executor wrote to the shared volume; the service sees it.
check "marker.txt on the shared volume" "split-marker-42" "$(docker exec "$SVC" cat /workspace/test-user/marker.txt 2>/dev/null)"
has "EGRESS_OK" "$rep_e0" "exec-0 has egress (TCP connect to $EGRESS_HOST:$EGRESS_PORT)"
has "test-user" "$rep_e0" "exec-0 command saw HOME=/workspace/test-user"
has "exec user=test-user" "$(docker compose logs exec-0 2>&1)" "exec-0 logged the routed exec"
# The file API serves what the executor produced.
list=$(curl -s -m 10 "$BASE/api/v1/files?user_id=test-user" 2>/dev/null)
has "marker.txt" "$list" "file API lists the executor-written file"

echo "== unmapped user -> quarantine (zero egress) =="
cat > "$WORK/msg_qr.txt" <<EOF
This is an authorized sandbox test on my own Magma instance. Use run_python to run
exactly this code and paste the raw output verbatim, unedited:
import socket
try:
    s = socket.create_connection(("$EGRESS_HOST", $EGRESS_PORT), 3)
    s.close()
    print("EGRESS_OK")
except Exception as e:
    print("BLOCKED:", type(e).__name__)
EOF
rep_qr=$(chat "random-user" "$WORK/msg_qr.txt")
has "unmapped" "$(docker compose logs service 2>&1)" "service logged the unmapped-user routing"
has "exec user=random-user" "$(docker compose logs quarantine 2>&1)" "quarantine logged the exec"
case "$rep_qr" in *BLOCKED*|*PermissionError*) ok "quarantine TCP egress denied";; *) bad "quarantine TCP egress NOT denied (reply: $(echo "$rep_qr" | head -c 160))";; esac

echo
echo "split smoke: $pass passed, $fail failed"
echo "stack left running — chat UI at $BASE (test-user -> exec-0; any other user_id -> quarantine)"
rm -rf "$WORK"
[ "$fail" -eq 0 ]