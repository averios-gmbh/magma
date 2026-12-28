# Provenance

`pkg/agent` is vendored from the averios internal platform library
(`common/blueprint`, package `v3/agent`) at commit `cac946c7ed30`
(2026-12-20). The files are byte-identical to the source except for import
paths, where the library's private imports were rewritten to this module,
and two test fixtures that named an internal service — the toolset of
`TestMCPToolsetBuilds` and the bucket of `TestEntriesOfTextCallAndResult` —
renamed here to neutral ones.

The package carries no private dependencies: the agent harness runs on
Google's ADK (`google.golang.org/adk`), the Gemini SDK
(`google.golang.org/genai`), the MongoDB driver and the MCP Go SDK — all
public modules.