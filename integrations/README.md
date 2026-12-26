# witherDB agent integrations

Use the [native host installers](HOSTS.md#cli-contract) to connect a host to the daemon.
The Pi extension uses `POST /v1/agent` for native checks, not the standalone test hooks below.
See [Pi retry checks](HOSTS.md#native-pi-1100-retry-checks-schema-18) for the supported compiler commands and pytest limits.
An adapter runs next to the agent in the same OS account and runtime directory.

1. At session start, call `witherdb daemon start` once. Concurrent clients can reuse the same daemon.
2. Read the local discovery record from `witherdb/runtime/instance.json` under the OS user configuration directory, or from `WITHERDB_RUNTIME_DIR/instance.json`.
3. Send requests only to the loopback address in that private record. Disable proxies and redirects. Send the secret as a bearer token. Never print it.
4. Register the task and retain its lease. Do not start a new daemon for each tool call.
5. On session end, release only the matching lease. Do not stop a daemon that other agents use.

## Local session leases

A daemon process and an agent session have different lifetimes. Multiple agents share the process. A session does not start another listener or worker.

An adapter sends a JSON object to `POST /v1/sessions/start` on the local daemon. It uses the same private bearer credential as the control client.
Each identity field is a nonblank UTF-8 string of at most 256 bytes. The adapter supplies the stable IDs. Do not send prompts, command arguments, or full paths.

```json
{"host":"pi","session_id":"s1","project_id":"p1","worktree_id":"w1","run_id":"r1"}
```

- First registration returns `started` and a new `lease_id`.
- Concurrent retries with the same identity return `reused` and the same lease. This also renews the lease.
- Distinct subagents use different run IDs, even when the host reuses a session ID.
- At session end, send the same fields plus `lease_id` to `POST /v1/sessions/end`. A stale end cannot close a new lease.
- A restart clears temporary leases. Active adapters register again. These leases do not replace durable memory branches.

The daemon accepts up to 1,024 concurrent leases. Each session request has a 4 KiB limit.
Send the same start request before five minutes elapse to renew an active lease. Tool calls alone do not renew it.
After expiry, the next start issues a new lease. Stats and capacity checks reclaim abandoned slots.
Use the latest lease ID for teardown. An end request returns HTTP 204 even if the lease already expired.

The daemon does not spawn agent processes. It can deduplicate notifications, not a second agent that the host already started.

## Tool checks

Use `POST /v1/hooks/pre-tool` before an action and `POST /v1/hooks/post-tool` after execution.
Send a JSON object with a nonempty `tool_name`. A post-tool observation does not prove a durable write.

```json
{"session_id":"s1","tool_name":"read_file","tool_input":{"path":"README.md"}}
```

The daemon accepts at most 32 concurrent session and hook handlers. Each hook body has a 1 MiB limit.

- Pre-tool checks currently return HTTP 200 with `decision: "allow"` and `degraded: true`, including at capacity.
- A valid post-tool request returns HTTP 202 with `status: "observed"`. Each accepted request increments an in-memory counter, including retries.
- At capacity, session and post-tool requests return HTTP 503 with `status: "overloaded"`. Do not wait for a free slot on the tool path.
- Invalid session or post-tool requests return HTTP 400. Oversized bodies on these routes return HTTP 413.
- Requests to the daemon API without a valid credential return HTTP 401. Only `GET /healthz` is public.

`GET /_witherd/stats` returns leases, observed events, degraded responses, hard blocks, warnings, cache counts, and pool pressure.
It requires the daemon bearer token. A restart resets in-memory counters and caches.
Post-tool results, failure receipts, session branches, and memory records persist in PostgreSQL.
The standalone `serve` command exposes health and test hooks without daemon authentication.
Use `serve --address 127.0.0.1:8080` only for local tests.

Only an explicit `hard_block` from the daemon can request a denial.
Timeouts, overload, malformed replies, and database errors return a degraded allow.
On timeout, overload, malformed output, or daemon failure, let the host apply its normal permissions. Never grant extra permissions.
Report degraded checks separately from successful checks. Do not send secrets, full output, or transcripts.

## Pi observations during an outage

On a degraded post or failure, the Pi hook queues a normalized observation in the private runtime directory.
It stores hashed identities, typed status and bounded diagnostic labels. It does not store raw commands, tool output or session IDs.
The queue accepts up to 256 records of at most 4 KiB each. An unsafe or full queue reports an error without a veto.
Use a separate runtime directory for each database.

The daemon tries up to 16 records at startup and every two seconds. Each batch has a one-second deadline.
A database error leaves the record in the queue. A successful transaction permits removal.
The event ID prevents duplicate attempts after an interrupted acknowledgement. Conflicts remain pending.
If no run branch exists, replay uses a separate `offline-run-…` branch in the registered project.
The event payload includes `observed_at` and `replayed: true`. Replay never creates a shared verdict or changes current memory.
Use `daemon stats` to check `pi_replayed` and `pi_replay_errors`. These count removals and batches with errors.
Queue recovery requires the private runtime directory. The hook cannot preserve an event if Pi cannot start the hook process.

## Host support

The integration targets are Claude Code, Codex CLI, Cursor, Gemini CLI, Devin, OpenCode, Pi, and Windsurf.
See [native host checks](HOSTS.md#native-host-checks-at-e9f37d1) for actual Pi, Claude Code, and Codex results.
Installer and codec tests alone do not prove enforcement.
OpenCode and Pi use plugin callbacks for lifecycle and tool events.
MCP session scoping requires the host launcher to provide `WITHERDB_HOST`, `WITHERDB_SESSION_ID`, and `WITHERDB_RUN_ID`.
Without those variables, MCP uses the selected `WITHERDB_BRANCH`.
