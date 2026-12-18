# witherDB

witherDB is a PostgreSQL-backed memory and dead-end prevention service for AI coding agents.

## Architecture

The canonical living architecture document is [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).
Update that document when a boundary or technology decision changes.

```text
AI agents and subagents
          │ MCP, hooks, or local API
          ▼
Local witherDB gateway
  ├── Tool interception
  ├── Local in-memory cache
  ├── Action fingerprinting
  └── File-hash cache
          │
          ▼
witherDB Go service
  ├── Workflow manager
  ├── Branch manager
  ├── Code-aware BM25 search
  ├── Dead-end gate
  ├── Merge controller
  └── REST, MCP, and telemetry endpoints
          │
          ▼
PostgreSQL
  ├── Workflows and branches
  ├── Memories and failure receipts
  ├── Files, symbols, and hashes
  └── Audit events
```

## Language decision

The backend and gateway use Go. PostgreSQL provides durable storage and concurrency.
The web control plane uses React, TypeScript, and Vite. Benchmark orchestration uses Python.

BM25 is not tied to C++. witherDB uses a small pure-Go code-aware BM25 implementation.
It splits paths, snake_case, camelCase, and exact error codes such as `TS2345`.
PostgreSQL remains authoritative. The Go BM25 index is a rebuildable read accelerator.

## Workflow

```text
fork → query → check action → allow, warn, or block → execute → verify → merge or drop
```

A hard block rejects the proposed tool action before execution. The agent receives evidence
and must choose another action or provide an explicit override reason.

## Development

```bash
go test ./...
go run ./cmd/witherdb
```

The service currently exposes `GET /healthz`, pre-tool and post-tool hook endpoints, and an MCP stdio server.

## Setup skill

The OS-neutral setup skill is [skills/witherdb-setup/SKILL.md](skills/witherdb-setup/SKILL.md).
It covers new and old laptops, macOS, Linux, Windows, VMs, containers, local agents, and cloud agents.

## MCP stdio

```bash
go run ./cmd/witherdb mcp
```

The MCP server exposes the first `wither_query` and `wither_check_action` tool definitions.
Persistence and gate decisions follow in later milestones.
