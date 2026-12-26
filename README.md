# witherDB

witherDB is a PostgreSQL-backed memory and dead-end prevention service for AI coding agents.

[React Lead Form: 20 Sol writers](docs/reports/harbor-react-lead-form-eaebe72/README.md) · [Go-zero M008: 20 concurrent Sol writers](docs/reports/harbor-go-zero-m008-53be4ef/README.md) · [Pi trace dashboard](docs/reports/pi-luna-20-f7f6ade/dashboard.html) · [Pi retry test: 20 Luna agents](docs/reports/pi-luna-20-f7f6ade/README.md) · [Pi scope and setup](integrations/HOSTS.md#native-pi-1100-retry-checks-schema-18) · [Three benchmark source trees](docs/PI-LANGUAGES.md)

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

See [code scope and parser setup](docs/SEARCH.md#parser-setup) for Go, Python and TypeScript/TSX.
Use [index history](docs/CLI.md#query-and-code-scope) to inspect uncommitted changes.

The service exposes `GET /healthz`, authenticated daemon hooks, durable session branches, action checks, event recording, AST indexing, cleanup, and an MCP stdio server.

## Local daemon

Build the CLI from the repository root:

```sh
go build -o ./bin/witherdb ./cmd/witherdb
./bin/witherdb daemon start
./bin/witherdb daemon status
./bin/witherdb daemon stop
```

On Windows, use `go build -o .\bin\witherdb.exe ./cmd/witherdb` and run `.\bin\witherdb.exe`.

- `start` starts the local Go process or reuses the active instance.
- `status` checks the live instance. It does not check PostgreSQL or agent hook installation.
- `stop` requests a graceful shutdown. It affects all sessions that use this instance.
- `run` keeps the daemon in the foreground for a process supervisor.

The same binary provides the CLI and the `witherd` runtime. Use one instance per user, not one per agent.
The daemon uses loopback HTTP. It does not install a login service or edit agent configuration.
Use an absolute, private `WITHERDB_RUNTIME_DIR` to isolate a test instance. Set the same value for each command.
Keep the runtime files out of the repository.

For local development, copy `.env.example` to a private `.env` file and replace the dummy database URL.
Never commit real credentials.

witherDB masks common personal data in diagnostic evidence and memory text without a model call.
**Before an upgrade**, read the [migration 15 instructions](docs/CLI.md#privacy-and-upgrades).
The migration replaces absolute path columns with irreversible path IDs.

See the [daemon API](integrations/README.md) for session leases, authentication, overload behavior, and host limitations.
The daemon persists lifecycle and tool events when PostgreSQL is configured.
It returns a degraded allow when PostgreSQL is unavailable.

The `serve` command starts a separate HTTP service without daemon authentication. For local tests, use `serve --address 127.0.0.1:8080`.
The `mcp` command uses standard input and output.

## Setup skill

The OS-neutral setup skill is [skills/witherdb-setup/SKILL.md](skills/witherdb-setup/SKILL.md).
It covers new and old laptops, macOS, Linux, Windows, VMs, containers, local agents, and cloud agents.

## MCP stdio

```bash
go run ./cmd/witherdb mcp
```

The MCP server exposes memory, branch, session, query, action, and reporting tools.
An unavailable MCP action check returns a successful degraded allow.
