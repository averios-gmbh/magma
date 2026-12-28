# Security policy

## Reporting a vulnerability

Please report security vulnerabilities through GitHub's **private vulnerability
reporting**: open the [Security tab](../../security/policies), click *Report a
vulnerability*, and fill in the form. That keeps the report private between you
and the maintainers until a fix is ready.

If you cannot use the form, open a regular issue **without** the details and
ask for a private contact — do not post exploit details in a public issue.

Please include:

- a description of the issue and its impact;
- reproduction steps or a proof of concept, against a stated version or commit;
- what you expected to happen instead.

We acknowledge reports as quickly as we can and coordinate the disclosure
timeline with the reporter. Please give us a reasonable window to ship a fix
before publishing details.

## Scope

This service executes model-driven code — the whole point of it — so the
security story is a boundary story, and the boundaries are documented. In scope:

- **Sandbox escape**: a tool command that escapes the Landlock jail, the
  scrubbed environment or the rlimits of *The tool sandbox* in the README, on
  a kernel that supports the policy it was given.
- **Executor separation breach**: a tool command running on an executor pod
  reaching service secrets, the service itself, or off-box networks the
  deployment policy does not allow — including the quarantine executor's
  zero-egress guarantee.
- **AuthN/AuthZ bypass**: reaching another user's workspace, sessions or
  shares without the grant the access layer requires; bypassing the bearer
  token or the data-token binding.
- **Path traversal / workspace escape** in any file endpoint.
- **Secret leakage**: the service's environment (database credentials, API
  keys) reaching a tool command, a log line, or an executor.

## Out of scope — documented, by design

The README's *Known vulnerabilities of the current concept* lists the gaps the
single-container deployment deliberately carries (shared uid with the service,
unrestricted network in the dev posture, no cgroup limits, per-file size bound,
escaped process groups) and where each is closed (the executor split). Those
are accepted design boundaries of the documented deployment shapes, not
findings — unless a deployment shape claims a stronger boundary than it
documents. Also out of scope: denial of service against a dev instance, social
engineering, and attacks against the model's own output that do not cross a
documented boundary.

## Supported versions

The `main` branch is the supported development line; there are no tagged
releases yet.