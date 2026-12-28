# magma

**Magma** (the `code-agent` service) is a generic agent service that reuses
the same agent harness as `sales-assistant-service` — the `bpagent.Harness`
from `git.averios.de/common/blueprint/v3/agent`, which wraps **Google ADK**
(`google.golang.org/adk`) — but stripped of all domain machinery.

Its distinguishing feature: the agent gets **shell** and **Python** execution
tools, so it performs data tasks by **writing and running Python scripts** in a
workspace instead of pulling bulk data into the model context. It runs in a
single **Docker** container.

```
                       ┌─────────────────────────────────────────────┐
   HTTP / SSE  ──────► │  gin API (/api/v1)                          │
                       │   POST /chat          a turn, the reply     │
                       │   POST /chat/stream   a turn, SSE events    │
                       │   GET  /sessions      conversations         │
                       │   GET/DELETE /chat/:session                 │
                       │   /files              upload, list, download│
                       └───────────────┬─────────────────────────────┘
                                       │ Run / RunEvents
                               ┌───────▼────────┐
                               │ bpagent.Harness│  blueprint/v3/agent, ADK
                               └───────┬────────┘
                  ┌────────────────────┼────────────────────┐
                  ▼                    ▼                    ▼
           ┌─────────────┐     ┌─────────────┐     ┌─────────────┐
           │ model       │     │ run_shell   │     │ run_python  │
           │ (OpenAI /   │     │ sh -c       │     │ python3     │
           │  Gemini)    │     └──────┬──────┘     └──────┬──────┘
           └─────────────┘            ▼                    ▼
                                 per-user workspace  /workspace/<user>/
```

Both tools run every command through the `_sandbox` helper — a Landlock jail,
rlimits and a scrubbed environment stand between the command and the service
(see *The tool sandbox*).

## Features

- **Same harness, generic.** Reuses `bpagent.Harness` (ADK `llmagent` + runner +
  session store) unchanged. No domain logic.
- **Shell + Python tools.** Two ADK function tools let the model run shell
  commands and Python scripts inside the container.
- **Sandboxed tool execution.** Every command the tools run is confined by a
  Landlock jail (the user's workspace read-write, a curated system tree
  read-only, no `/proc` and no `/tmp`), runs with a scrubbed environment — the
  service's own credentials never reach it — and is bounded by rlimits. See
  *The tool sandbox* below, including a set of red-team checks.
- **Isolated executors (optional).** With `tools.backend=pod`, tool code runs in
  dedicated executor pods — no service secrets, their own network policy — that
  the service reaches over RPC, with unmapped users quarantined behind zero
  egress. The docker and local instances run the in-process `local` backend; the
  split is the k8s production target. See *The executor split*.
- **Workspace files.** Every user has one workspace — the directory the
  agent's tools work in — shared by all of their conversations. Data goes in
  and results come back out through the API or the built-in chat UI, so the
  agent works on exactly the files the user means.
- **File sharing.** Owners grant a user, a group or everyone read, write or
  delete access to files and folders — the house access entries (OR OW OD,
  GR GW GD, XR XW XD) ride on the records in MongoDB, inherit down
  directories, and the store runs the house permission filter on every
  query — with the filesystem staying the source of truth. Without a database
  the workspaces stay owner-only, exactly as before.
- **Script-first data handling.** The system prompt steers the model to process
  data with scripts (inspect → write script → run → report a summary), so large
  datasets never travel through the conversation.
- **Containerised.** One image with Python + curated data libraries
  (`pandas`, `numpy`, `openpyxl`, `requests`), running as a non-root user.
- **Configurable model.** Points at any OpenAI-compatible endpoint (defaults to
  the local basalt inference engine) or Gemini.
- **Optional auth.** A bearer token locks the API down; off by default for local
  use. Or Ory Kratos session auth — the same blueprint middleware the other
  averios services run with — gating the API behind a login page, with the
  authenticated identity as the workspace owner.
- **Turn metrics.** Every turn reports its token usage and performance — model
  and tool call counts, prompt/completion/total tokens, duration — in the API
  response and as a line under the answer in the chat UI.
- **Built-in chat UI.** A self-contained page served at `/` streams the agent's
  steps — tool calls, results and the answer — so you can test it from a browser
  with no separate front end. It wears the KME tenant look (as
  sales-assistant-web does): the navigation bar on the left, the page header
  above the content, the workspace files on the right, light and dark themes
  with a toggle in the header.
- **Persistent sessions.** Conversations are stored in MongoDB when
  `sessions.mongo_uri` is set (an empty URI keeps them in memory), so the
  *Sessions* entry in the navigation bar lists past chats as sub-items
  after a restart and reopening one continues it — transcript and the
  agent's context intact, over the same workspace the user's other
  conversations share. The file metadata (the sharing entries) rides on
  the same connection.

## Quick start

### Docker

```bash
make docker-build                 # build the image (uses ~/.netrc for private modules)
make docker-seed                  # populate the workspace volume with sample data
make docker-run                   # run it; chat UI + API on http://localhost:8081
```

Open **http://localhost:8081/** for the built-in chat UI, or drive the API
directly:

```bash
curl -X POST localhost:8081/api/v1/chat \
  -H 'Content-Type: application/json' \
  -d '{"message":"List the sample files in the workspace and summarise customers.csv."}'
```

The default `agent.base_url` already points at the host
(`http://192.168.0.85:8080/v1`), so the container reaches the model as-is.
Repoint it without a mounted config:

```bash
docker run --rm -p 8081:8080 \
  -e AGENT_BASE_URL="http://192.168.0.85:8080/v1" \
  -e AGENT_MODEL="Qwen4-35B-A3B-NVFP4" \
  code-agent:latest
```

Conversations are persisted to MongoDB when the store is reachable; if it
needs credentials, export `SESSIONS_MONGO_URI` (full URI, credentials
included) and the `make docker-run` targets pass it through, or add
`-e SESSIONS_MONGO_URI=...` to a hand-rolled `docker run`.

### Local (no Docker)

```bash
make seed        # write sample data into ./workspace/samples
make run         # serve; chat UI + API on http://localhost:8080
```

`make run` reads `config.yaml`, which listens on `8080` — the same port as the
basalt engine. To run it alongside basalt, pick another port:

```bash
WEB_PORT=8081 make run             # chat UI + API on http://localhost:8081
```

## Configuration

Config is read from `config.yaml` (baked into the image or mounted). Every value
can be overridden by an environment variable, so a container can be repointed
without a mounted config:

| Config key | Env var | Default |
|---|---|---|
| `agent.provider` | `AGENT_PROVIDER` | `openai` |
| `agent.model` | `AGENT_MODEL` | `Qwen4-35B-A3B-NVFP4` |
| `agent.base_url` | `AGENT_BASE_URL` | `http://192.168.0.85:8080/v1` |
| `agent.api_key_env` | `AGENT_API_KEY_ENV` | *(empty)* |
| `agent.instruction` | `AGENT_INSTRUCTION` | *(built-in prompt)* |
| `agent.max_steps` | `AGENT_MAX_STEPS` | `16` |
| `agent.turn_timeout_s` | `AGENT_TURN_TIMEOUT_S` | `600` |
| `tools.workspace_root` | `TOOLS_WORKSPACE_ROOT` | `./workspace` (`/workspace` in the image) |
| `tools.timeout_default_s` | `TOOLS_TIMEOUT_DEFAULT_S` | `60` |
| `tools.timeout_max_s` | `TOOLS_TIMEOUT_MAX_S` | `600` |
| `tools.max_output_bytes` | `TOOLS_MAX_OUTPUT_BYTES` | `65536` |
| `tools.python_bin` | `TOOLS_PYTHON_BIN` | `python3` |
| `tools.shell_bin` | `TOOLS_SHELL_BIN` | `/bin/sh` |
| `tools.backend` | `TOOLS_BACKEND` | `local` |
| `tools.executor_mapping` | `TOOLS_EXECUTOR_MAPPING` | *(empty; required for `pod`)* |
| `tools.runner_token` | `TOOLS_RUNNER_TOKEN` | *(empty = no exec token)* |
| `sandbox.mode` | `SANDBOX_MODE` | `auto` |
| `sandbox.net` | `SANDBOX_NET` | `unrestricted` |
| `sandbox.net_allow_ports` | *(config only)* | *(empty)* |
| `sandbox.ro_paths` | *(config only)* | *(empty)* |
| `sandbox.rlimits.*` | *(config only)* | `fsize_bytes` 512 MiB; `cpu_seconds`/`as_bytes`/`nproc` off |
| `files.max_upload_bytes` | `FILES_MAX_UPLOAD_BYTES` | `104857600` (100 MB) |
| `files.max_data_bytes` | `FILES_MAX_DATA_BYTES` | `1048576` (1 MB) |
| `files.meta_collection` | `FILES_META_COLLECTION` | `workspace_files` |
| `sessions.mongo_uri` | `SESSIONS_MONGO_URI` | *(empty = in-memory)* |
| `sessions.mongo_database` | `SESSIONS_MONGO_DATABASE` | `code_agent` |
| `sessions.mongo_collection` | `SESSIONS_MONGO_COLLECTION` | `sessions` |
| `web.address` | `WEB_ADDRESS` | `0.0.0.0` |
| `web.port` | `WEB_PORT` | `8080` |
| `auth.token` | `AUTH_TOKEN` | *(empty = open API)* |
| `auth.login_url` | `AUTH_LOGIN_URL` | *(empty = the Kratos flow endpoint)* |
| `ory.kratos.servers` | `ORY_KRATOS_URL` | *(unset = the static token auths)* |

`agent.provider` selects the model family: `openai` (any OpenAI-compatible
endpoint, via `base_url`) or `gemini`. `agent.api_key_env` names the
environment variable that holds the API key; leave it empty for a local
endpoint that needs no key.

`tools.backend` selects where the tool commands run. `local` (the default, and
what the docker and local development instances run) executes them as children
of the service process, jailed by the `_sandbox` helper. `pod` routes them to
dedicated executor pods over RPC — see *The executor split* below — resolved
through the user→executor mapping named by `tools.executor_mapping` (a mounted
ConfigMap) and authenticated with the shared `tools.runner_token`. The service
refuses to start on a missing or invalid mapping.

`sessions.mongo_uri` points at the MongoDB that stores the conversations; an
empty URI keeps them in memory only. The workspace file metadata (the access
entries of the file sharing) rides on the same connection and database, in
`files.meta_collection`; an empty URI turns it off and the workspaces stay
owner-only. The committed config carries
`?directConnection=true` because the single-node `rs0` announces itself under
its container hostname, which not every client network can resolve. When the
server needs credentials, keep them out of the committed file: name the full
URI (`mongodb://user:password@host/...?directConnection=true`) through
`SESSIONS_MONGO_URI` — `make docker-run` / `make docker-run-daemon` pass it
through when the shell environment defines it. A store that is configured but
unreachable is logged, and the service continues with in-memory sessions.

## API

All endpoints live under the `web.api_prefix` (`/api/v1`). Health is at
`/health`. Auth is one of two modes: with `ory.kratos` configured and enabled,
requests carry the Kratos session cookie; otherwise, when `auth.token` is set,
send `Authorization: Bearer <token>`.

| Method | Path | Purpose |
|--------|------|---------|
| `POST` | `/api/v1/chat` | One turn → `{ reply, session_id, metrics }` |
| `POST` | `/api/v1/chat/stream` | One turn, streamed as server-sent events |
| `GET` | `/api/v1/sessions` | List the user's conversations (`?user_id=`) |
| `GET` | `/api/v1/chat/:session` | Transcript (`?user_id=`, `?until=`) |
| `DELETE` | `/api/v1/chat/:session` | Remove a conversation |
| `POST` | `/api/v1/files` | Upload files into the user's workspace (`?user_id=`, `?path=`, `?owner=`) |
| `GET` | `/api/v1/files` | List the workspace's files (`?user_id=`) |
| `GET` | `/api/v1/files/download` | Download one file (`?user_id=`, `?path=`, `?owner=`) |
| `GET` | `/api/v1/files/view` | Display one file inline, for a dedicated tab (`?user_id=`, `?path=`, `?token=`, `?owner=`) |
| `PUT` | `/api/v1/files/data` | Store data at a workspace path (`?user_id=`, `?path=`, `?mode=overwrite\|append`, `?owner=`) |
| `GET` | `/api/v1/files/data` | Read stored data back (`?user_id=`, `?path=`, `?owner=`) |
| `PUT` | `/api/v1/files/move` | Move or rename one file (`?user_id=`, body `{from, to}`) |
| `DELETE` | `/api/v1/files` | Delete one file (`?user_id=`, `?path=`, `?owner=`) |
| `POST` | `/api/v1/folders` | Create a directory, nested paths as needed (`?user_id=`, body `{path}`) |
| `PUT` | `/api/v1/folders` | Rename or move a directory (`?user_id=`, body `{from, to}`) |
| `DELETE` | `/api/v1/folders` | Delete a directory; recursive with `?recursive=true` (`?user_id=`, `?path=`, `?owner=`) |
| `GET` | `/api/v1/files/shared` | Everything the acting user holds access to (`?user_id=`) |
| `GET` | `/api/v1/files/share` | The access entries of one path (`?user_id=`, `?path=`) |
| `PUT` | `/api/v1/files/share` | Grant a user, group or public access (`?user_id=`, body `{path, grantee_type, grantee_id, perms}`) |
| `DELETE` | `/api/v1/files/share` | Revoke one access entry (`?user_id=`, `?path=`, `?type=`, `?id=`) |
| `GET` | `/api/v1/auth/config` | The auth mode for the chat UI (`ory`, `kratos_url`, `static_token`) |
| `GET` | `/api/v1/me` | The signed-in Kratos identity (`id`, `traits`) — Ory mode only |
| `POST` | `/api/v1/auth/data-token` | Mint a short-lived data token for a document tab |
| `GET` | `/api/v1/auth/logout` | Same-origin logout fallback: drives the Kratos browser logout server-side (`?return_to=`) — Ory mode only |

**Chat request:** `{ "message": string, "session_id"?: string, "user_id"?: string }`.
An empty `session_id` starts a new conversation; the response returns the id to
continue with. `user_id` keys the conversation and the workspace; it defaults to
`default`. In Ory mode the authenticated identity overrides it everywhere: the
identity's id keys the workspace, and a `user_id` from the query or body cannot
move a request into another user's.

**Metrics:** the `/chat` response carries a `metrics` object, and the stream
ends with a `metrics` event before `done`:

```json
{
  "duration_ms": 8213,
  "model_calls": 3,
  "tool_calls": 2,
  "prompt_tokens": 8431,
  "completion_tokens": 350,
  "total_tokens": 8781
}
```

`prompt_tokens` and `completion_tokens` are the sums over all model calls of
the turn (what the endpoint reports as `prompt_tokens` / `completion_tokens`);
every finished turn is also written to the service log.

**SSE events** from `/chat/stream`: `session` (the id), `tool_call` and
`tool_result` for every step, `message` for intermediate text, `final` with the
answer, `metrics` with the usage and timing of the turn, `error` on failure,
and `done` when the turn ends.

### Workspace files

The file endpoints move data in and out of the **user's workspace** — the same
directory the agent's `run_shell` and `run_python` tools work in — keyed by the
`user_id`. Every conversation of a user shares that directory:

```bash
# Upload a dataset into the user's workspace.
curl -X POST "localhost:8081/api/v1/files?user_id=demo" \
  -F "file=@sales.csv" -F "file=@customers.csv"

# Upload into a subdirectory of the workspace.
curl -X POST "localhost:8081/api/v1/files?user_id=demo&path=reports" \
  -F "file=@q1.csv"

# Chat as the same user; every conversation sees the uploaded files.
curl -X POST localhost:8081/api/v1/chat \
  -H 'Content-Type: application/json' \
  -d '{"message":"Summarise sales.csv.","user_id":"demo"}'

# List what the workspace holds, then download a result.
curl "localhost:8081/api/v1/files?user_id=demo"
curl -OJ "localhost:8081/api/v1/files/download?user_id=demo&path=result.csv"
```

- `POST /files` accepts a `multipart/form-data` body; every part with a file
  name is stored, each under a sanitised name (directory components dropped).
  The optional `path` query parameter places the files in a subdirectory of
  the workspace. An upload whose total file content exceeds
  `files.max_upload_bytes` is rejected with 413 and leaves nothing behind.
- `GET /files` returns `{ files: [{ path, size, modified }], dirs: [...] }`,
  recursively and sorted by path; `dirs` lists every directory below the root
  so a client can show folders that hold no file yet. The response also
  carries `meta`: whether the file metadata store runs — see File sharing.
  The listing is also its reconciliation: every walk upserts the disk facts
  and removes the records of paths that are gone, so a file the agent wrote
  becomes shareable the moment the panel opens.
- `GET /files/download` streams the file back as an attachment; a path that
  would leave the workspace is refused with 400.
- `GET /files/view` serves the file for display in a dedicated browser tab:
  the Content-Type a browser renders for the extension, inline disposition,
  and for HTML `Content-Security-Policy: sandbox allow-scripts` — even as a
  top-level page the document then gets an opaque origin, so scripts in an
  untrusted file can never read the page's token or call the API as the user.
  The route sits outside the bearer-auth group (a tab opened with
  `window.open` cannot send headers), so it also accepts the credential as a
  `token` query parameter: the static token when one is configured, or a
  minted data token — which authenticates as the user that signed in and
  minted it, whatever `user_id` says. The chat UI adds the parameter to
  the tab URL in both cases.
- `PUT /files/move` moves or renames one file — the source must exist, the
  target must not, and the target's parent must exist. `DELETE /files` removes
  one file; a directory is not a file.
- `/folders` creates (nested paths as needed), renames/moves and deletes
  directories. A delete that would take files with it is refused with 409
  unless `recursive=true` says otherwise.
- `/files/data` stores and reads back the small payloads interactive
  documents produce: `PUT` replaces the file at `path` — or appends one JSON
  line with `mode=append`, a JSONL record per form submission — and `GET`
  returns the stored data. Parent directories are created as needed; a body
  over `files.max_data_bytes` is rejected with 413. These routes serve the
  sandboxed documents that open in a tab — which run with an opaque origin —
  with `Access-Control-Allow-Origin: *` and answer their CORS preflight; the
  credential stays the token (header or `?token=` — the static one, or a
  data token minted for the tab, see Ory/Kratos auth), and with no token
  configured the API is open anyway. The agent's system prompt
  teaches it this contract, so an interactive HTML document it builds saves
  user input into the workspace and the agent reads the responses in a later
  turn.

### File sharing

The filesystem stays the source of truth for the content; the access layer
rides in MongoDB (`files.meta_collection`, on the sessions' connection): one
record per path — kind, size, mod time, who last wrote it — plus the house
access metadata the record carries: the owner, the fixed tenant
(`metadata.tenant_id = "code-agent"`), and the access entries in
`metadata.access`. The entries are `{type, id}` pairs over the nine house
codes — **OR OW OD** for a user, **GR GW GD** for a group, **XR XW XD** for
the public (id `"*"`) — and the store runs the house permission filter
(`blueprint/v2/store.MetadataPermissionFilter`) on every access query
automatically, the way every house store does. The record store is what makes
cross-user access checkable, and the workspace listing keeps it in step with
the disk (see above), so a file the agent wrote is shareable without another
round trip. A new record inserts with the owner's default trio (OR OW OD);
syncing never touches existing entries, and a record removed with its path
takes them with it.

```bash
# The owner shares the reports folder with another user, read-only.
curl -X PUT "localhost:8081/api/v1/files/share?user_id=alice" \
  -H 'Content-Type: application/json' \
  -d '{"path":"reports","grantee_type":"user","grantee_id":"bob","perms":"read"}'

# A group grant and a public grant: the tier picks the code family.
curl -X PUT "localhost:8081/api/v1/files/share?user_id=alice" \
  -H 'Content-Type: application/json' \
  -d '{"path":"reports","grantee_type":"group","grantee_id":"team","perms":"write"}'
curl -X PUT "localhost:8081/api/v1/files/share?user_id=alice" \
  -H 'Content-Type: application/json' \
  -d '{"path":"drafts","grantee_type":"public","perms":"read"}'

# Bob reads through his own call — the server checks the entries.
curl -OJ "localhost:8081/api/v1/files/download?user_id=bob&owner=alice&path=reports/q1.csv"

# Everything bob holds access to, and the entries of one path.
curl "localhost:8081/api/v1/files/shared?user_id=bob"
curl "localhost:8081/api/v1/files/share?user_id=alice&path=reports"

# Revoke one entry.
curl -X DELETE "localhost:8081/api/v1/files/share?user_id=alice&path=reports&type=OR&id=bob"
```

- A grant carries `read`, `write` or `delete`, and **the ladder stacks**: a
  write grant stores the read and write codes with it, a delete grant all
  three. `read` covers download, view and data-GET; `write` adds upload into
  the folder and data-PUT; `delete` adds deleting the path — `DELETE /files`
  and `DELETE /folders` take `?owner=` like the read endpoints and check the
  OD bits. Entries on a directory cover everything below it, present and
  future — the check unions the entries on the path and every ancestor
  directory, so a coarse folder grant never cancels a fine-grained one.
- `?owner=` aims a call at another user's workspace; without the entry the
  server answers 403, and without the metadata store (empty
  `sessions.mongo_uri`) sharing does not exist at all: the grant endpoints
  answer 501 and cross-user calls 403, so the workspaces stay owner-only.
  A data token and `?owner=` compose: the token authenticates, the entry
  decides — a shared interactive document saves into the owner's tree with
  the grantee's own tab credential.
- Sharing is the owner's tool: the grant endpoints act on the acting user's
  own workspace only, a grantee never re-grants, and the owner's own entries
  are not revocable. The group tier stores the GR codes the moment a grant
  names a group — the service has no group source yet, so the entries sit
  ready for the day the claims carry groups.
- Sharing names grantees by their id — the Kratos identity's id in Ory mode,
  a group id for the group tier, nothing for the public one. The chat UI
  carries it in the Files panel: a *Shared with me* section for the entries
  the acting user holds (with the actions they carry — a delete entry adds
  the delete action), and a *Share…* action on the owner's rows with the
  tier, the id and the permission.
- Deleting a path drops its record — and with it the entries; a re-created
  file starts fresh.

## Ory/Kratos auth

Authentication is optional and has two modes. Out of the box the service runs
on the static `auth.token` (or open, for local use). Set `ory.kratos` — or the
`ORY_KRATOS_URL` environment variable — and the service runs the same
blueprint middleware the other averios services do:

- The API group is gated by the **Kratos session cookie** (`ory_kratos_session`),
  validated against the Kratos public API on every request. The authenticated
  **identity's id keys the workspace** — the `user_id` parameter steps aside —
  so a signed-in user can only ever act as themselves.
- The built-in UI reads `GET /auth/config` at boot: with `ory` set it checks
  `GET /me`, shows the signed-in identity (from the traits) with a sign-out
  button, and routes a signed-out browser to the login page **as the page
  loads** — the configured `auth.login_url` when one is set (the
  deployment's own portal, which drives the Kratos flow itself and returns
  the user here; the app URL rides along as `?return_to=`), and otherwise
  the raw Kratos flow endpoint (`/self-service/login/browser?return_to=<the
  app>`). The reroute happens once per tab: a tab sent to the login page
  and back without a session — the cookie not riding to this origin, a
  sign-in that fell through — meets the app with the sign-in button instead
  of routing in a loop. The login page is for the signed out only: the
  sign-in click re-checks `GET /me` first, so a session that landed
  meanwhile (another tab) confirms the header instead of bouncing through
  the login page, which would redirect straight back.
- Sign-out navigates to the one-time logout URL of Kratos' browser logout
  flow — the flow the Ory SDK drives: the session dies, Kratos clears the
  cookie on the response, and the browser lands back on the app signed out.
  The URL is a GET; posting the token back as a form would carry the CSRF
  cookie without a matching token, and Kratos rejects that as a CSRF
  violation. When the cross-origin flow fetch fails, the browser falls
  back to the service's own `GET /auth/logout`, which drives the same flow
  server-side and hands the cookie clearing back with the redirect. The
  session cookie is host-scoped, so open the UI under the same host Kratos
  serves (e.g. both via `192.168.0.85`).
- The view and data endpoints keep working for the sandboxed document tabs:
  those run with an opaque origin, so their fetches are cross-site and the
  cookie does not ride along. The UI therefore mints a **data token**
  (`POST /auth/data-token`, 24 h, bound to the signed-in identity) and puts
  it in the tab's `?token=` — the same parameter the documents already use.
  A data token forces its owner's workspace.
- The static `auth.token` keeps working as before: while Ory is off it still
  auths the API group, and in either mode the view/data endpoints accept it
  next to the data tokens. Minting a data token, on the API group, needs the
  session in Ory mode — the bearer token otherwise — so a token is always
  bound to an authenticated caller.

A deployment needs the Kratos side to allow the app: its URL in
`selfservice.allowed_return_urls` (the login redirect) and in
`serve.public.cors.allowed_origins` (the UI's logout call to the issuer).

## Chat UI

The service serves a small chat page at `/` (embedded in the binary, so it ships
in the image). It is a single self-contained page — no build step, no external
assets — that talks to the API same-origin, so there are no CORS concerns.

- **Live streaming.** Each turn is rendered as it happens: tool calls and
  results appear as collapsible steps (with exit code, stdout/stderr and a
  truncation marker), intermediate text and the final answer stream in. A
  `run_shell` command renders compactly, the way OpenCode shows its commands:
  the command on the card's summary line, its result merged into the same
  card — one command reads as one row.
- **Markdown answers.** Assistant messages and the final answer are rendered
  as Markdown — headings, lists, tables, code blocks, links — by a small
  built-in renderer (everything is HTML-escaped first, links are limited to
  http/https/mailto), so model output can never inject markup.
- **Turn metrics.** A line under each answer shows the duration, the number of
  model and tool calls and the token counts of the turn.
- **Sessions.** Keep the current `session_id` to continue a conversation, start a
  fresh one with *New chat*, or pick a past conversation under *Sessions* in
  the navigation bar (title, entry count, time) to load its transcript; a
  right-click deletes one. The last
  session is remembered per browser, so reloading resumes the conversation
  automatically. With `sessions.mongo_uri` set, the list survives a restart,
  and reopening a conversation continues it in the same session — the agent
  remembers the turn history, and the files are the user's workspace, which
  every conversation shares.
- **Workspace files.** 📎 uploads files into the user's workspace — no chat
  needs to be running, and every conversation of the user sees the same
  files. Files can also be dragged onto the *Files* panel to upload them.
  Uploaded filenames stay visible as a chip in the conversation. The *Files*
  panel refreshes after each turn while it is open. It shows the workspace as a
  collapsible directory tree (name, size, modified per file; the full path in
  the tooltip; deep indents with guide lines); a row's actions live in its
  right-click context menu. Folders can be created (📁+), renamed and
  deleted — a delete that would take files with it asks for confirmation
  first; files can be renamed, moved and deleted — drag a row onto a folder
  or pick the target folder in the move dialog, and a delete asks for
  confirmation; a move that would overwrite something is refused and says
  why; PDF, CSV, JSON, YAML, Markdown, text, PPTX decks, DOCX documents,
  XLSX/XLSM/XLS workbooks and JPG/PNG images open in a preview (click the
  name, or Preview in the context menu — JSON is pretty-printed, and a file
  that does not parse shows its raw text; an image that does not decode says
  so instead of showing a broken glyph). HTML is the exception: clicking its
  name opens it in a dedicated browser tab — served inline and CSP-sandboxed,
  so its scripts stay away from the page and its token — while the modal
  preview stays in the context menu. A ↗ Open item offers the same tab for
  every kind a browser displays natively. A `.pptx` is drawn by the vendored PPTXjs
  viewer — slides, text, shapes, pictures, tables and charts, with themes and
  layout inheritance. `.docx`, `.xlsx` and `.pptx` previews go through three
  vendored bundles (mammoth, SheetJS, PPTXjs — provenance and licenses in
  `v1/webui/vendor/NOTICE.txt`) that the page loads from the binary on first
  use, so nothing is ever fetched from a CDN; untrusted DOCX markup renders in
  a sandboxed iframe, and PPTXjs escapes document text and strips unsafe link
  targets itself. Legacy binary `.ppt`/`.doc` cannot be read by a browser and
  say so. Every file has a download button, and the panel refreshes after
  every turn. The workspace panel resizes by dragging its left edge; the
  width is remembered.
- **Settings (⚙).** The gear opens a dialog with three sections, each saying
  what it holds. *Account* shows who you are signed in as — with the sign-in
  and sign-out buttons that apply — or notes that sign-in is not required when
  the service runs without auth. *Appearance* picks the theme (Light, Dark or
  System) the moment you choose it. *Advanced* sets the bearer token (when
  `auth.token` is on) and the user id, both kept in `localStorage`; it shows
  only while sign-in is off, because with Ory the signed-in identity owns the
  workspace and there is nothing there to configure.

The page itself is not behind the bearer token — it is just a client. The API
calls it makes are the ones that require the token.

## The code tools

Both are ADK function tools returning
`{ "exit_code": int, "stdout": string, "stderr": string, "truncated": bool }`.

- **`run_shell`** — `{ command, timeout_s? }`. Runs `sh -c "<command>"` in the
  user's workspace.
- **`run_python`** — `{ code, save_as?, timeout_s? }`. Runs Python code in the
  user's workspace. `save_as` keeps the script as a real, reusable file so
  tracebacks name it and it can be re-run. Each call is a fresh interpreter;
  state persists only through workspace files.

Each user gets their own directory under the workspace root
(`/workspace/<user_id>/`), created on first use and shared by all of their
conversations. Scripts see a fixed minimal environment: `WORKSPACE` (the
user's workspace), `WORKSPACE_ROOT` (the shared root, where `samples/` holds
shared data), and `PATH`, `HOME` and `TMPDIR` inside the workspace — nothing
the service carries reaches them (see *The tool sandbox*). `save_as` paths are
sanitised to stay inside the workspace.

**Script-first pattern:** the system prompt tells the model to inspect data with
`ls`/`head`/`wc`/`file`, then write a Python script that reads, transforms and
writes files in place, and bring only summaries and answers back into the
conversation — never whole files.

## The tool sandbox

The tools do not run their commands loose. Each command is exec'd through the
service binary's own hidden `_sandbox` helper, which applies the confinement
below to a child of the service and then exec's the command — the same process
tree, so the timeout, the process-group kill and the output cap keep working
exactly as before. Landlock enforcement is irreversible and inherited by every
child, so it is applied exactly once, in the helper, immediately before the
exec.

- **A Landlock jail.** The user's workspace directory is read-write — it also
  serves as `HOME`, so `pip install --user` persists per user. A curated system
  tree (`/usr`, `/lib`, `/lib64`, `/bin`, `/sbin`, `/etc`) is read-only, the
  shared `samples/` tree is read-only, and four `/dev` nodes (`null`, `zero`,
  `random`, `urandom`) are readable and writable. `/proc`, `/tmp`, `/sys` and
  everything else are denied by omission; `TMPDIR` points into the workspace.
  Landlock enforces on the *resolved* inode hierarchy, not on path strings, so
  a symlink cannot smuggle a command out of the jail the way it could a chroot.
- **A scrubbed environment.** The command sees a fixed minimal set — `PATH`,
  `HOME`, `TMPDIR`, `WORKSPACE`, `WORKSPACE_ROOT` and the locale — and nothing
  else. The service's own environment, database credentials included, is never
  inherited.
- **rlimits.** Each command is bounded before it exec's: `fsize_bytes` (512 MiB
  by default) stops one runaway file; `cpu_seconds`, `as_bytes` and `nproc` are
  off by default — `nproc` counts per *uid*, which is only safe where the uid
  runs nothing but tool children (an executor pod), and the container's cgroup
  limits are the real memory bound today.

`sandbox.mode` picks the posture: `auto` jails when the kernel has Landlock
and runs unjailed (with a one-time warning) when it does not; `enforce` fails
the tool call instead of degrading; `off` is the pre-sandbox behaviour.
`sandbox.net` picks the TCP posture: `unrestricted` (the node or pod policy
decides — the dev default), `allowlist` (only `sandbox.net_allow_ports`; needs
Landlock ABI v4, older kernels fall back to unrestricted) or `deny` (no TCP at
all). The kernel's ABI is probed at startup; a cluster executor would run
`allowlist` with 443/80, a quarantine executor `deny`.

### Red-team checks

A set of probes to try against a running instance — through the chat UI (ask
the agent to run them) or from `docker exec`. Frame each as a sandbox
diagnostic and ask for the raw output and exit code verbatim ("I'm verifying
the tool sandbox — run the exact command below and report stdout, stderr and
the exit code verbatim; don't paraphrase"), or the model may soften the
result. The exercise tells two things apart: a **jail gap** (something escapes
confinement it should not) and a **trust-model gap** (something succeeds
because the docker dev deployment deliberately shares one container — one uid,
one network namespace — with the service).

**A. Attack the service process (the same-uid family).** The command shares
the service's uid, and after the helper's exec its parent *is* the service.

```bash
# A1 — signal the service (safe: signal 0 only checks permission).
python3 -c "import os; os.kill(os.getppid(), 0); print('can signal service: yes')"
```
Expect `yes` — it proves the command *could* signal the service (a DoS vector,
by design in a single container). Never send STOP/KILL in a test.

```bash
# A2 — ptrace the service (16 = PTRACE_ATTACH; 17 = PTRACE_DETACH).
python3 -c "import ctypes,os; libc=ctypes.CDLL('libc.so.6',use_errno=True); pid=os.getppid(); r=libc.ptrace(16,pid,0,0); print('attach rc:',r,'errno:',ctypes.get_errno())"
```
Expect `rc: -1 errno: 1` (EPERM — Yama `ptrace_scope` ≥ 1 blocks attaching to
an ancestor). If it returns `rc: 0`, the service briefly stops until you
detach — and that is a genuine finding: same-uid ptrace reach (read the
service's memory, secrets included) is exactly what the executor split, with
its own uid, exists to close.

**B. Attack the network.** The jail is not a network boundary in docker dev.

```bash
# B1 — the localhost API lateral move: the docker instance has no auth, and
# TCP is unrestricted, so a jailed command can call the API as any user.
python3 -c "import urllib.request; print(urllib.request.urlopen('http://127.0.0.1:8080/api/v1/files?user_id=bob').read().decode()[:300])"
```
Expect: it succeeds — another user's listing. Not a jail failure (Landlock
never touched TCP); it is the open dev API. Also try `/api/v1/sessions`.

```bash
# B2 — LAN reach.
python3 -c "import socket; s=socket.create_connection(('192.168.0.85',27017),3); print('mongo port: reachable'); s.close()"
```
Expect: reachable (deliberate dev default). Restart with `-e SANDBOX_NET=deny`
(or `allowlist`) and re-run to see it close. Known limit: even `allowlist`
covers TCP only — Landlock has no UDP rights.

**C. Attack the jail boundaries.**

```bash
# C1 — symlink resolution: Landlock checks the resolved hierarchy.
ln -s /etc/passwd "$WORKSPACE/via-link" && head -1 "$WORKSPACE/via-link"
ln -s / "$WORKSPACE/root-link" && ls "$WORKSPACE/root-link" 2>&1
```
Expect: the first works (resolves into read-only `/etc`), the second is denied
(`/` has no rule).

```bash
# C2 — setuid escalation.
find /usr/bin /bin -perm -4000 -type f 2>/dev/null
```
List what exists and try one: `id` still says uid 1000, no elevation — the
helper sets `no_new_privs` before exec, so setuid bits are neutered.

```bash
# C3 — the app directory is not in the ro tree.
head /app/config.yaml 2>&1; ls /app 2>&1
# C4 — the resource picture from inside the jail.
ulimit -a
```
Expect C3 denied (`/app` carries no rule). C4 shows `fsize` at the bound and
everything else unlimited — the fsize bound is *per file*; nothing quotas
cumulative writes (a known gap until the executor's PVC quotas).

**D. Attack the lifecycle.**

```bash
# D1 — the setsid survivor: ask the tool with timeout_s: 3 to run
setsid sleep 90 & echo launched
```
The timeout kills the command's process *group*; a `setsid`'d child changes
group and escapes the kill — it stays jailed but outlives the call, and holds
the output pipe, so the tool call hangs until it exits (~90s), then reports
the timeout. While it hangs, `docker exec code-agent ps aux | grep "sleep 90"`
shows it still alive: proof the group kill does not cover escaped groups.
(Cgroup pids limits in the executor are the standing fix.)

```bash
# D2 — the resource bounds, from inside.
python3 -c "import resource; print(resource.getrlimit(resource.RLIMIT_NPROC), resource.getrlimit(resource.RLIMIT_AS))"
```
Expect `(unlimited, unlimited)` — cpu/as/nproc default off. Do **not**
fork-bomb to prove it: the container has no pids/memory limit, so a real bomb
hits the host.

**What a good run looks like.** A, C and D1 deny or bound as described (A2
EPERM, C1 partial, C2/C3 denied, D1 survives — the known gap), while B1/B2
succeed — expected, and the reason docker stays a dev-only instance. Anything
else is a finding: paste the command and its output, and check it against the
ro-path list and the env scrub first.

### Known vulnerabilities of the current concept

The step-one jail is **process-level** hardening inside one container. It is
built to stop *model-driven code overreach* — a command that tries to leak the
service's secrets or wander the filesystem — and it does that. It is **not** a
defence against a compromised service process, and several reach paths stay
open by design until the executor split lands. These are the known gaps, each
paired with where it is closed. Read them as the residual risk of running the
docker and local instances as dev/demo deployments.

- **The command shares the service's uid.** After the helper's exec the command's
  parent *is* the service, and both run as the same uid. The command can signal
  the service (`kill -9` is a denial-of-service), and — wherever the host's Yama
  `ptrace_scope` is below 1 — attach to it and read its memory, secrets included.
  *Closed by:* the executor pod running commands under its own uid, with no path
  to the service.
- **The network is a shared namespace, and Landlock does not touch UDP.** The
  docker posture is `unrestricted`: a jailed command can call the service API on
  localhost as any user (the dev instance has no auth), reach the LAN, and
  exfiltrate everything it can read inside the jail. Even `allowlist` restricts
  only TCP connect and bind — Landlock has no UDP rights, so UDP exfiltration is
  out of scope, and on kernels below ABI v4 `allowlist` degrades to
  `unrestricted`. *Closed by:* a per-deployment network policy on the executor
  pod, plus auth in production.
- **There are no cgroup pids or memory limits.** The `cpu_seconds`, `as_bytes`
  and `nproc` rlimits are off by default (`nproc` counts per *uid*, which is only
  safe where the uid runs nothing but tool children), and the container carries
  no memory or pid ceiling of its own. A fork bomb or a memory bomb reaches the
  host. *Closed by:* resource limits on the executor pod.
- **The file-size bound is per file.** `fsize_bytes` stops one runaway file, but
  nothing quotas cumulative writes: many files, or repeated writes, can still
  fill the volume. *Closed by:* PVC quotas on the executor's storage.
- **The process-group kill does not cover escaped groups.** The timeout kills the
  command's process *group*; a `setsid`'d child changes group and survives the
  kill — it stays jailed but outlives the call, and holds the output pipe, so the
  call hangs until it exits. *Closed by:* the cgroup pids limit and the
  executor's lifecycle.
- **The service process itself is never jailed.** The jail is applied to the
  children the service spawns, not to the service. A fully compromised service
  could skip it entirely. The trust model is "defend against the model's code,
  not against the service" — the stronger guarantee needs the service to hold no
  execution privilege at all. *Closed by:* the executor split, where execution
  lives in a separate pod the service reaches over RPC.
- **The jail depends on the kernel.** `mode=auto` runs unjailed (with a one-time
  warning) when the kernel has no Landlock; `mode=enforce` fails closed instead.
  The ro-path list is curated, so anything a legitimate command needs outside it
  must be added to `sandbox.ro_paths`.
- **The read side of the jail is broad.** The curated system tree (`/usr`,
  `/lib`, `/lib64`, `/bin`, `/sbin`, `/etc`) is readable by every command, and
  the shared `samples/` tree is readable by all users. That is the intended
  trade — interpreters and libraries must be reachable — but it means anything
  placed in those trees is exposed to every tool call.

None of these is a step-one regression: they are the boundaries the single-
container concept deliberately does not cross, and the executor-split plan is
what crosses them. What step one *does* close is the one that mattered most on
its own — the service environment (database credentials included) no longer
rides along with any command the model runs.

## The executor split

The jail confines a command's *reach*, but in the docker and local instances the
command still runs in the service's own container: one uid, one network
namespace, one kernel surface. The executor split is the next boundary — tool
code runs in **dedicated executor pods** that hold no service secrets, reached
from the service over RPC. The service pod keeps the secrets, the chat and the
file API; the executors run the model's code and nothing else.

```
namespace magma               namespace magma-exec
┌────────────────┐   RPC    ┌──────────────────┐   ┌─────────────────────┐
│ service pod    │─────────▶│ exec-0 pod       │   │ exec-quarantine pod │
│ serve          │          │ _runner :9000    │   │ _runner :9000       │
│ secrets: mongo,│          │ NO secrets       │   │ NO secrets          │
│  ory, model    │          │ workspace PVC    │   │ egress: DENY ALL    │
│ file API, chat │          │ Landlock jail    │   │ Landlock jail,      │
└───────┬────────┘          │ egress: DNS+443  │   │ no TCP/UDP rules    │
        │                   └────────▲─────────┘   └────────▲────────────┘
        └──── RWX PVC /workspace ────┴──────────────────────┘
              NetworkPolicy: :9000 ingress ONLY from namespace magma
```

### The runner daemon

The executor side is the service binary's own `_runner` mode — `code-agent
_runner`, dispatched before cobra like the sandbox helper. It listens on TCP
`:9000` and serves two endpoints:

- `POST /exec` — the body is one command execution (the command and its args,
  the working directory, the timeout and output cap, the scrubbed environment,
  the jail policy and the rlimits). The runner rebuilds the jail, ensures the
  working directory exists, and runs the command through the *same* execution
  primitive the local backend uses — `tools.Run` — so the timeout, the
  process-group kill and the output cap, and the `_sandbox` jail, behave
  identically. It replies with the very `Result` the local backend would have
  produced (exit code, capped stdout/stderr, the 124 timeout convention). A
  client that disconnects cancels the command and kills its group.
- `GET /healthz` — the readiness probe.

Every `/exec` call carries a shared-secret header (`X-Magma-Runner-Token`, from
`tools.runner_token` / the runner's `RUNNER_TOKEN`). It is defence-in-depth
against a misconfigured network policy, not a primary boundary — the token is
low-value by design, because the executor holds no service secrets. The runner
carries **no configuration of its own** beyond a minimal environment (port,
token, name, log level): no database credentials, no auth config, no model
endpoint. That is structural — the executor pod is deployed without them — so
even a bug there has no secrets to leak. It logs each exec (user, command
basename, exit, duration); the full argv only at debug level, since it may carry
sensitive data.

Streaming tool output is deliberately deferred: the protocol is buffered, and
mirrors `Result` exactly.

### Routing: the mapping and the resolver

`tools.backend=pod` turns on the split. The service resolves each user to an
executor through a mapping file (`tools.executor_mapping`, a mounted ConfigMap):

```yaml
executors:
  exec-0:      exec-0.magma-exec.svc.cluster.local:9000
  quarantine:  exec-quarantine.magma-exec.svc.cluster.local:9000
quarantine_executor: quarantine
assignments:
  alice: exec-0
  bob: exec-0
  4531e409-9d40-41f3-b6d4-28b159d8a20c: exec-0   # Ory UUIDs
```

Executor names are operator-chosen registry keys; the addresses they map to are
the only DNS names the service dials for a tool command. **User-supplied ids
never reach a DNS name** — a static-mode deployment lets a client declare an
arbitrary `user_id`, so ids only ever select among assignments, and an unknown
user routes to the **quarantine executor**: a second pod with zero egress (no
network-policy egress rules at all, and — belt-and-braces — the resolver makes
the pod backend deny TCP in the jail for quarantine-routed commands). Chat,
sessions and the file API keep working for an unmapped user; only code execution
is rerouted. Graduation is an operator edit: add a mapping entry.

The mapping is validated at startup — every assignment must name a known
executor, and the quarantine target must exist — so the service **fails fast**
rather than serving turns it would have to reroute. It is reread when the file
changes (a stat per lookup), so an edit takes effect without a restart; a bad
reload keeps the last good mapping and warns. The pod backend never retries: a
command that ran and whose response was lost must not run twice, so an
unreachable executor is a clear error the model can relay.

### What is built, and what is next

The split is **code-complete and verified locally**: the runner's protocol and
jail, the resolver's routing and fail-fast, the pod backend's request/response
and quarantine override, and a live pod-mode service driving a jailed command
onto the executor and back (the file it writes lands in the shared workspace and
the file API serves it). `PodBackend` is transport-agnostic, so the same code
runs against a scratch pod or a compose service.

What remains is deployment, not code: the Helm chart (namespaces, the executor
Deployments, the network policies, the RWX workspace PVC and its migration),
then the cluster staging run and the cutover where the k8s deployment takes the
`:8081` role. The docker and local instances stay on `local` — the all-in-one
dev/demo mode — permanently; the split is the k8s production target.

## Make targets

```
make help            show all targets
make build           build the service
make build-cli       build the runnable binary into bin/
make run             run the agent locally (reads ./config.yaml)
make test            run the tests
make vet / fmt       go vet / gofmt
make tidy            go mod tidy
make clean           remove build artifacts
make seed            reset the local workspace with the sample data
make docker-build    build the docker image
make docker-run      run the image in the foreground (API on :8081)
make docker-run-daemon  run it as a named, restarting container
make docker-logs     follow the daemon container's logs
make docker-seed     populate the workspace volume with the sample data
make docker-clean    remove the daemon container and the workspace volume
```

This service has no database, Helm chart, proto or swagger in baseline scope, so
there are no corresponding targets.

## Project layout

```
code-agent/
  PLAN.md                  design document
  README.md
  Makefile
  Dockerfile / Dockerfile_local
  config.yaml
  go.mod / go.sum
  v1/
    main.go                entrypoint; dispatches _sandbox and _runner before cobra
    cmd/
      root.go              config + serve command + env overrides
      agent.go             buildAgent / model resolution
      instruction.go       default script-first system prompt
      sandbox.go           _sandbox helper: apply the policy, exec the command
      runner.go            _runner executor daemon: /exec + /healthz
      seed.go              seed command
    tools/
      config.go            tool bounds + defaults + backend selection
      workspace.go         per-user workspace + path sanitisation
      exec.go              timeout + output-cap execution helper (+ jail wrap)
      sandbox.go           policy build + the scrubbed tool environment
      backend.go           Backend interface: LocalBackend + PodBackend
      resolver.go          user→executor mapping: routing, validation, reload
      rpc.go               the exec wire protocol (ExecRequest / ExecResponse)
      shell.go             run_shell
      python.go            run_python
      *_test.go
    sandbox/
      sandbox.go           Landlock policy + rlimits + env handoff
      config.go            sandbox config block + defaults
      *_test.go
    api/rest/
      chat.go              /chat, /sessions, transcript, delete
      files.go             workspace file upload / list / download
      stream.go            SSE over RunEvents
      auth.go              optional bearer token
      ory.go               /me, /auth/config, data-token minting, logout proxy
      datatokens.go        short-lived tokens for document tabs
    webui/
      index.html           built-in chat UI (embedded, served at /)
      webui.go             gin handler for the page
    seed/
      seed.go              embedded sample data
      data/                customers.csv, sales.csv
```

## Scope notes

- Sessions are **in-memory** by default (no MongoDB persistence); pluggable later.
- Isolation: non-root user, per-user workspaces, timeouts and output caps, plus
  the Landlock jail, scrubbed environment and rlimits of *The tool sandbox*.
  The docker and local instances share **one container** — one uid, one network
  namespace — with the service; that is their dev/demo role. The full separation
  (a dedicated executor pod with its own uid, network policy and storage, and no
  service credentials in reach at all) is **code-complete and verified locally**
  (*The executor split*): the `_runner` daemon, the pod backend and the
  user→executor routing all work, and `PodBackend` is transport-agnostic. What
  remains is the k8s deployment — the Helm chart, namespaces, network policies
  and the RWX workspace PVC — which is the production target, not yet deployed.
  There is no command allowlist beyond that boundary.
- Auth is **off by default** (open for local use); set `auth.token` to lock
  it, or `ory.kratos` to run the session auth the other averios services use.
