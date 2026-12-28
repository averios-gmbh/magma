# Contributing

Thanks for your interest in improving Magma! This document covers the
development loop and what a change should carry with it.

## Development setup

- **Go** — the version in `go.mod` (the module declares it).
- **Python 3** — the agent's tools run Python scripts; `python3` on the `PATH`
  is what the `run_python` tool uses by default.
- **Docker** (optional) — for the image and the executor-split simulation.

The loop is the Makefile:

```bash
make build        # go build ./...
make run          # serve locally, reads ./config.yaml (WEB_PORT to move it)
make test         # go test ./...
make vet          # go vet ./...
make fmt          # gofmt -w
```

## Tests

`make test` runs the unit tests; they need no database, no model and no
network — a configured-but-unreachable session store is skipped, not failed.

The integration checks live in `test/smoke/` (see its README):

```bash
make smoke                 # jail_check + runner_smoke, no docker needed
test/smoke/split_smoke.sh  # the compose simulation; needs docker + a model endpoint
```

The jail checks exercise Landlock, so they need a kernel with it (`auto` mode
degrades to unjailed below ABI v1; the TCP-posture checks need ABI v4, Linux
6.7+ — the script skips them with a note on older kernels).

A change to the tool execution, the jail, the runner or the file endpoints is
expected to keep the relevant smoke green — run it before you open the PR.

## Layout

The README's *Project layout* section maps the tree: `cmd/magma` (the
entrypoint), `internal/` (the service: app wiring, API, tools, sandbox,
filemeta, webserver, webui, and the localized platform pieces — cli, log,
share), `pkg/` (the vendored harness and permission model), `deploy/compose`
(the executor-split simulation) and `test/smoke` (the integration checks).

## Conventions

- `gofmt` without discussion; `make fmt` before you push.
- Comments say *why*, in prose — the codebase reads like its comments are
  part of the design record; match the register of the file you touch.
- One concern per change. A refactor and a behaviour change do not ride in the
  same PR unless the refactor exists to serve the change.
- The vendored packages (`pkg/agent`, `pkg/perm`) are copies of internal
  platform libraries — see their `PROVENANCE.md`. Prefer not to modify them
  here; a fix belongs in the source library, and if you must diverge, say so
  in the PROVENANCE note and the PR description.

## Opening a PR

- The base is `main`; `make test` and the relevant smokes must be green.
- Describe what the change does and why; for security-relevant changes, note
  the boundary it touches.
- Keep the README and the config comments in step with behaviour changes —
  the documentation is part of the deliverable.