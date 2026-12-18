# witherDB agent integrations

This directory contains host-specific hook templates.

Each host adapter must:

1. Start or connect to local `witherd`.
2. Send pre-tool events to `POST /v1/hooks/pre-tool`.
3. Send post-tool events to `POST /v1/hooks/post-tool`.
4. Apply an explicit `hard_block` response before tool execution.
5. Continue the tool when witherDB times out or returns an error.

The first adapters target Claude Code, Codex CLI, Cursor, Gemini CLI, Devin,
OpenCode, Pi, and Windsurf. Their configuration formats differ, so each adapter
must preserve the host-specific hook contract.
