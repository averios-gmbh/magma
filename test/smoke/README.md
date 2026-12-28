# Smoke checks

Shell checks that drive the running service — the ones `go test` cannot make,
because they exercise the process tree, the jail and the wire, not the unit.

| Script | What it checks | Needs |
|---|---|---|
| `jail_check.sh` | every Landlock jail boundary of the `_sandbox` helper: workspace rw, system tree ro, `/proc` and `/tmp` denied, samples ro, device nodes, the scrubbed environment, the fsize rlimit, the TCP posture | the binary; a reachable probe address for the unrestricted-TCP check (`NET_PROBE_HOST`/`NET_PROBE_PORT`, default `1.1.1.1:443`) |
| `runner_smoke.sh` | the `_runner` protocol (healthz, token, jailed exec, env pass-through, timeout 124, quarantine `net=deny`, cwd auto-creation), the pod-mode service boot and the mapping fail-fast | the binary; no model, no docker |
| `split_smoke.sh` | the executor split on one docker host through `deploy/compose`: routing, shared workspace, structural no-secrets, egress vs. quarantine zero-egress | docker, `magma:latest` (`make docker-build`), a reachable model endpoint (`AGENT_BASE_URL`/`AGENT_MODEL`); egress probes hit `EGRESS_HOST`/`EGRESS_PORT` (default `1.1.1.1:443`) |

Each script exits non-zero when any check fails and prints a pass/fail
summary. The two local ones run from a fresh checkout:

```bash
make build-cli
test/smoke/jail_check.sh bin/magma
test/smoke/runner_smoke.sh          # defaults to bin/magma
```

`split_smoke.sh` leaves the compose stack running afterwards for manual
testing at http://localhost:8084 (`docker compose down -v` in
`deploy/compose` tears it down).

The Kratos auth mode has no shell smoke by design: the provider and the
session wiring are covered by `go test` — `internal/auth` drives a stand-in
Kratos (whoami, the session guard, the logout flow), `internal/api/rest`
covers the effective-user and signed-in-credential paths — and the sign-in
dance itself is browser behaviour the shell scripts cannot reach.