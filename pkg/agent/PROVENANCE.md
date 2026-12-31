# Provenance

`pkg/agent` is vendored from the averios internal platform library
(`common/blueprint`, package `v3/agent`) at commit `cac946c7ed30`
(2026-12-20). The files are byte-identical to the source except for import
paths, where the library's private imports were rewritten to this module,
two test fixtures that named an internal service — the toolset of
`TestMCPToolsetBuilds` and the bucket of `TestEntriesOfTextCallAndResult` —
renamed here to neutral ones, and the changes described below.

magma carries three changes the source does not. The first is a context
trimmer (`context.go`, wired through `Config.MaxContextTokens` and the agent's
before-model callbacks) that keeps a model request within a token budget —
capping tool payloads first, then dropping the oldest turns whole — because
the library sends the whole conversation history to the model and a long
conversation outgrows the context window. The second changes the step cap:
the last model call a turn is allowed to make carries a nudge that the turn
ends after its reply, so the model offers to continue instead of the turn
dying mid-task, and the note past the cap points the same way. The third
lets a conversation be renamed and moved even when the session store
carries neither: the harness keeps the names and the folders in-process
(`metaStore`), for as long as it lives, like the conversations themselves,
so both work with the in-memory store too; the catalog grew `SetFolder`
beside `SetTitle`, and `NormalizeFolder` is the path rule the clients and
the harness share. Everything else in the package is as vendored.

The package carries no private dependencies: the agent harness runs on
Google's ADK (`google.golang.org/adk`), the Gemini SDK
(`google.golang.org/genai`), the MongoDB driver and the MCP Go SDK — all
public modules.