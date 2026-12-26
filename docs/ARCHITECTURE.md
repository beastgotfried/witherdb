# witherDB Architecture

**Status:** Architecture baseline
**Last updated:** 2026-12-17
**Canonical name:** witherDB

This document is the living architecture record for witherDB.
Update it when a product boundary or technology decision changes.

## 1. Product purpose

witherDB is a memory and dead-end prevention service for AI coding agents.

It helps agents:

- Reuse verified project knowledge.
- Separate memory between workflows and tasks.
- Detect stale memories after code changes.
- Avoid repeating verified failed actions.
- Promote useful subagent findings safely.

witherDB does not replace Git, CI, tests, or human review.

## 2. System boundary

```text
Agent host
  ├── Agent plugin, hook, or adapter
  ├── MCP connection
  └── Local witherDB runtime
          │
          ├── L1 memory cache
          ├── Pre-tool gate
          ├── Worktree watcher
          ├── File-hash cache
          └── Event queue
                  │
                  ▼
          Go witherDB service
                  │
                  ├── Workflow manager
                  ├── Branch manager
                  ├── Memory manager
                  ├── BM25 query engine
                  ├── Code index manager
                  ├── Dead-end gate
                  ├── Merge controller
                  ├── Background workers
                  └── REST, MCP, and telemetry endpoints
                          │
                          ▼
                      PostgreSQL
```

PostgreSQL is the durable source of truth.

The local runtime reduces latency.

The agent plugin is the user-facing integration.

## 3. Agent integration

witherDB uses a plugin and hook model.

It does not require users to route every tool manually through a proxy.

```text
Agent session starts
    ↓
Plugin ensures the local runtime is available
    ↓
Pre-tool hook checks side-effecting actions
    ↓
The agent tool runs when allowed
    ↓
Post-tool hook records the result
    ↓
Session hook flushes events at shutdown
```

### Integration components

- **MCP server:** Provides explicit memory, branch, query, and reporting tools.
- **Pre-tool hook:** Checks actions before execution.
- **Post-tool hook:** Records successful and failed actions.
- **Subagent hooks:** Create and close child memory branches.
- **Skill:** Teaches the agent when and how to use witherDB.
- **Wrapper:** Supports hosts without usable hooks.

MCP provides explicit access.

Hooks provide automatic enforcement.

A skill alone cannot enforce a hard block.

## 4. Runtime lifecycle

### Local process contract

`witherdb daemon start` starts the same executable in `daemon run` mode.
Each OS user shares one listener across projects and worktrees by default.
An absolute `WITHERDB_RUNTIME_DIR` selects a separate private directory for tests.
Use a dedicated local directory, not a checkout or a network share.

- The bootstrap lock serializes start and stop. The daemon holds a separate owner lock for its lifetime.
- The daemon binds to `127.0.0.1` on a free port and publishes `instance.json` by atomic rename.
- The CLI checks the owner lock and probes the control endpoint. It never trusts a PID or a port alone.
- Start and stop use a 10-second coordination deadline. A probe waits at most 400 ms. A canceled start allows another 400 ms for child exit.
- An authenticated stop or OS signal starts a graceful shutdown with a 5-second deadline.
- The OS releases locks on process exit. The next start or stop removes abandoned discovery files under the owner lock.
- Keep both lock files. Deletion could give two processes different locks for the same path.

These deadlines apply to process management, not to per-tool checks. The daemon does not install a login service.
A live control endpoint does not imply database access, active host hooks, or action enforcement.

### Temporary session leases

The [daemon API](../integrations/README.md) identifies an agent run by host, project, worktree, host session, and run ID.
A mutex protects the in-memory registry. No session owns an OS process or an expiry worker.
A duplicate start renews the same lease. A delayed end cannot remove its replacement.
The registry holds at most 1,024 leases. A lease expires five minutes after the last start or renewal.
The registry reclaims expired slots on demand. A daemon restart clears the registry.

A nonblocking semaphore admits up to 32 simultaneous hook and session handlers.
The daemon leaves health and lifecycle controls outside this limit.
A saturated pre-tool request returns a degraded allow. Post-tool and session requests return HTTP 503 on overload.
These limits are configuration choices, not throughput measurements.

### Target agent lifecycle

```text
SessionStart
    ↓
Register project, workflow, task, agent, and worktree
    ↓
Load the local cache
    ↓
Process agent requests
    ├── Query memory
    ├── Check tool action
    ├── Record tool result
    └── Record verified failure
    ↓
SubagentStart → fork child branch
SubagentStop  → close, merge, or drop child branch
    ↓
SessionEnd
    ↓
Flush important events
    ↓
Stop after the idle policy expires
```

The local runtime remains available during an active session.

During idle time, it waits without a busy loop.

Background workers drain durable event work.

## 5. Memory and workflow model

```text
Project
└── Workflow
    ├── Parent task branch
    │   ├── Subagent branch A
    │   └── Subagent branch B
    └── Promoted verified memories
```

A branch belongs to a task run, not to a permanent agent identity.

Each branch stores:

- `branch_id`
- `parent_branch_id`
- `workflow_id`
- `task_id`
- `agent_id`
- `worktree_id`
- `fork_seq`
- `head_seq`
- `git_commit_sha`
- `state`

Recommended states are:

```text
ACTIVE → MERGED
ACTIVE → DROPPED
ACTIVE → CANCELLED
```

A child reads its own records, its parent snapshot, and verified global records.

A child writes only to its own branch.

Only verified records move toward the project branch.

## 6. Memory records

The first record types are:

```text
EPISODE
INVARIANT
SYMBOL_FACT
FAILURE_RECEIPT
```

Records may reference:

- Files.
- Symbols.
- Imports.
- Git commits.
- Content hashes.
- Action fingerprints.
- Test results.
- Verification status.

A failure receipt requires evidence from a failed build, test, linter, reverted edit, or explicit review rejection.

## 7. Code index and AST model

The [code scope and BM25 contract](SEARCH.md) defines the language parsers and the search rules.
An AST describes one source file. It does not store agent memory.

A repository index is a graph of files, symbols, imports, and references.

```text
Repository
  ↓
Language parser
  ↓
Code facts
  ├── Files
  ├── Symbols
  ├── Definitions
  ├── Imports
  └── References
```

The system uses a shared immutable base index and worktree overlays.

```text
Shared base index at commit A
  ├── Worktree A overlay: changed files
  ├── Worktree B overlay: changed files
  └── Worktree C overlay: changed files
```

Worktrees can reuse syntax facts for the same repository, content hash, language, and parser version.
Each worktree resolves paths and imports against its own snapshot.

The system does not parse the entire repository for every subagent.

### AST update flow

```text
Edit, shell write, checkout, rebase, or merge
    ↓
Hook or periodic scan requests a refresh
    ↓
Compute file hash
    ↓
Reuse cached parse or parse the changed file
    ↓
Replace the worktree overlay
    ↓
Publish a new code-index version
```

A bounded FIFO queue combines pending requests for the same worktree. A change during a scan requests another pass.
The daemon requests a refresh after Pi Bash results, including failures without file arguments.
It checks active worktrees every minute for changes outside Pi. The code index does not require a Git commit.

PostgreSQL publishes content changes with the overlay in one transaction. Schema 17 retains up to 100 revisions per worktree.
A revision records counts and at most 64 hashed relative paths with old and new content hashes. It stores no source text.
An unchanged scan can advance the generation without a new history row. A failed scan publishes neither.
AST refresh is asynchronous.

The action gate does not depend on a fresh AST parse.

## 8. Search pipeline

witherDB uses code-aware BM25.

It does not use vector search, SPLADE, embeddings, or HNSW.

```text
Query + optional path and source position
    ↓
Select visible memory versions at one branch snapshot
    ↓
Resolve worktree scope, or use explicit paths and text if syntax facts are unavailable
    ↓
Match query tokens against memory postings and score with BM25
    ↓
Check current dependencies and trust before the result limit
    ↓
Return ranked memories with evidence and scope details
```

The tokenizer splits paths and qualified names into terms. The scope filter uses their exact forms.
The tokenizer keeps compound identifiers and error codes such as `TS2345`.

Go calculates BM25 scores.

PostgreSQL stores durable records and rebuildable search data.

## 9. Action gate

```text
Proposed tool action
    ↓
Local action-cache lookup
    ↓
Check action fingerprint and dependency hashes
    ├── ALLOW
    ├── SOFT_WARN
    └── HARD_BLOCK
```

A `HARD_BLOCK` prevents the proposed tool action from executing.

The agent receives evidence and must choose another action.

An explicit non-empty override reason can bypass one block.

The gate does not block from uncertain AST data.

A cache miss may query the PostgreSQL primary.

A stale or uncertain cache entry cannot produce a confident block.

## 10. Latency model

The common path stays local.

```text
Agent
  ↓
Pre-tool hook
  ↓
Local witherDB runtime
  ↓
L1 cache
  ↓
ALLOW, SOFT_WARN, or HARD_BLOCK
```

PostgreSQL is used for:

- Cache misses.
- Durable writes.
- Branch operations.
- Merge operations.
- Read-your-writes queries.

Memory writes return after the required PostgreSQL transaction commits.

Telemetry and enrichment can run asynchronously.

Redis is not part of the architecture.

## 11. PostgreSQL read and write model

The first deployment uses one PostgreSQL instance.

The later scaling model supports a primary and read replicas.

```text
Writes and safety decisions → Primary
Search and dashboard reads  → Read replicas when safe
```

Hard-block checks use the local cache or the primary.

A replica cannot issue a hard block from stale data.

Read-your-writes queries use the primary or a replica that has reached the required position.

## 12. Concurrency model

Go handles concurrent requests with goroutines.

PostgreSQL connection pools apply bounded database concurrency.

Independent search scoring can run in parallel after candidate retrieval.

Each logical operation uses one database snapshot or transaction.

```text
Search:
  One PostgreSQL snapshot → parallel Go scoring → deterministic ranking

Write:
  Validate → one PostgreSQL transaction → cache update

Merge:
  Target-branch lock → conflict check → one PostgreSQL transaction

Background work:
  Bounded queues → workers → durable updates
```

The system limits:

- Active requests.
- Database connections.
- File-hash workers.
- AST parse workers.
- Background queue size.
- Concurrent merges.

## 13. Durable data groups

The initial PostgreSQL model contains these logical groups:

```text
projects
repositories
workflows
branches
worktrees
memories
failure_receipts
files
symbols
code_edges
memory_scopes
warning_outcomes
audit_events
```

Exact table names remain an implementation decision.

The ownership rules do not change:

- PostgreSQL owns durable state.
- The local runtime owns temporary acceleration state.
- The agent owns the final code decision.

### Personal data and diagnostic evidence

`internal/privacy` applies fixed Go regular expressions. It does not call a model or a network service.
The same input produces the same category labels. The labels do not identify an individual.

- The filter masks common email addresses, phone numbers, and IPv4 and IPv6 addresses. It validates IP candidates before replacement.
- It masks common home directory prefixes, US SSN formats, and card-like digit sequences.
- It recognizes labels for names, dates of birth, addresses, and selected government IDs. It does not infer a name from prose.
- Credential patterns replace the whole excerpt with `[redacted]`. Memory writes reject credential text.

The gate masks evidence before the 512-byte limit. The service masks notes and override reasons before storage.
BM25 indexes the masked text. The CLI and MCP also mask historical text and metadata on output.
The gate fingerprints the original action, not the masked text. A privacy match never supplies evidence for a block.

The service rejects detected personal data in new keys, symbols, and branch names instead of combining unrelated records.
An unsafe hook file list loses its entire dependency scope. The gate cannot issue a hard block from that incomplete scope.
The code index skips matching paths and omits matching module or import names.

PostgreSQL stores SHA-256 IDs for absolute repository and worktree paths. These IDs are pseudonyms, not encryption.
The daemon tracks actual roots in local leases. After a restart, the next hook supplies the root for background checks.
Local processes still need the original action and file paths. The filter does not change child process output.

Regex detection can miss personal data or mask technical values. It cannot guarantee anonymity.
Migration 15 converts path columns, not historical text, search postings, backups, or arbitrary identifiers.
Restrict direct database access. See the [upgrade procedure](CLI.md#privacy-and-upgrades).

## 14. Benchmark architecture

The benchmark compares the same agent and task in controlled conditions.

```text
Public benchmark task
    ├── Raw agent baseline
    └── Agent with complete witherDB workflow
            ├── Memory retrieval
            ├── Branch isolation
            ├── Pre-tool gate
            ├── Failure recording
            └── Verified merge
                    ↓
             Official evaluator
```

Priority benchmarks are:

- LongMemCode for BM25 retrieval quality and latency.
- MemDev-Bench for memory benefit and memory harm.
- DreamBench-SWE for memory hygiene.
- CHAINSWE for sequential repository maintenance.
- SWE-Milestone for persistent workflow DAGs.
- SWE-EVO for external long-horizon validation.

## 15. Current implementation status

Implemented now:

- Go CLI, PostgreSQL migrations, project registration, and durable memory branches.
- Authenticated loopback daemon with bounded concurrency, lifecycle leases, expiry, and restart recovery.
- Native host installers and codecs for Claude, Codex, Cursor, Grok, Gemini, Devin, Windsurf, Pi, and OpenCode.
- Automatic pre-tool checks, post-tool observations, objective failure receipts, dependency freshness, and exact hard blocks.
- Session-scoped MCP operations, branch isolation, one-time overrides, branch merges, and conflict reporting.
- Content-addressed Go, Python and TypeScript AST indexes, scoped BM25 retrieval, bounded LRU caches, retention cleanup, and benchmark drivers.
- Fail-open degraded behavior for unavailable databases, malformed responses, overload, and timeout.
- [Native Pi checks](../integrations/HOSTS.md#native-pi-1100-retry-checks-schema-18) for verified local pytest assertions and selected Go, Python and TypeScript compiler failures.
- Durable replay of Pi tool results. The daemon keeps replay separate from verified gate evidence.

Not implemented:

1. Web control plane.
2. Live enforcement tests against each external host release.
3. A trusted reviewer authentication service. The CLI reject operation therefore requires a future trusted caller and is not an agent-facing capability.
4. Outage replay for other hosts or for session lifecycle events.
5. Production throughput guarantees. Local load exercises report observed overload and correctness results only.

## 16. Architecture invariants

- PostgreSQL is the durable source of truth.
- A branch belongs to a task run.
- Child branches write privately.
- Only verified memories move upward.
- A hard block prevents tool execution.
- A stale memory cannot create a hard block.
- AST facts improve scope but do not define memory truth.
- Local caches can disappear and rebuild.
- Background workers never block the action gate.
- Every reported benchmark number has a reproducible run record.

## 17. Open decisions

These decisions remain open:

- Exact PostgreSQL schema.
- Exact MCP transport configuration.
- Supported agent hook adapters.
- Parser coverage beyond the initial Go adapter.
- Memory promotion policy.
- Branch merge conflict policy.
- Cache invalidation protocol.
- Read-replica rollout.
- Container deployment format.

Record each decision in this document before implementation changes the boundary.
