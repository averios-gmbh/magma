# The executor split on one host

This directory is a **docker-compose simulation of the executor split** — the
production target where the agent's tool code runs in dedicated executor pods
that hold no service secrets and are reached from the service over RPC (see
*The executor split* in the main README). It stands in for the k8s deployment
until that lands: no Helm chart, no namespaces, no NetworkPolicies.

## What runs

| Service | Role | Secrets | Network |
|---|---|---|---|
| `service` | `magma serve`, `backend=pod` — chat + file API, routes tool calls over RPC | mongo, model endpoint | egress + quarantine |
| `exec-0` | `magma _runner` — jailed exec, hardening knobs | none | egress (`split-net`) |
| `quarantine` | `magma _runner` — jailed exec, Landlock `net=deny` override | none | internal only — zero egress |

All three share one workspace volume, standing in for the RWX PVC. The
`mapping.yaml` next to the compose file routes users to executors; unmapped
users land in the quarantine executor.

## What it proves — and what it cannot

It reproduces the service/executor split and the RPC path, the structural
"no secrets" on the executors, the shared workspace coherence, the quarantine
routing with zero egress, and the executor hardening knobs. It cannot
reproduce NetworkPolicy egress walls: Docker has no per-port egress
filtering, so exec-0's restricted egress is instead enforced by the Landlock
TCP allowlist inside the jail, and UDP/DNS egress is not walled here. The
quarantine's zero-egress (internal network) transfers cleanly.

## Running it

```bash
# From the repository root: build the image the stack runs.
make docker-build

# Point the service at a model (the chat turns that drive the executors are
# model-driven). The default reaches the docker host on port 8080.
export AGENT_BASE_URL="http://host.docker.internal:8080/v1"
export AGENT_MODEL="..."

# Optional: a persistent session store; unset, sessions live in memory.
export SESSIONS_MONGO_URI="mongodb://user:password@host:27017/..."

docker compose up -d          # chat UI + API on http://localhost:8084
docker compose down -v        # tear down, drop the volume
```

In the UI (or via the API), a request as `test-user` (or the open-mode
`default`) runs its tool commands on **exec-0**; any other `user_id` is routed
to the **quarantine** executor, whose TCP egress is denied.
`test/smoke/split_smoke.sh` drives the whole thing and checks the properties
above.