---
name: witherdb-setup
description: Set up witherDB for an AI coding agent host, verify the local runtime, connect PostgreSQL when available, and install the correct pre-tool and post-tool hooks. Use on new machines, old machines, macOS, Linux, Windows, containers, VMs, local agents, and cloud agent hosts.
---

# witherDB setup

Use this skill when a user wants to install or connect witherDB.

## Safety rules

- Do not print secrets.
- Do not write database passwords into project files.
- Do not edit an agent host configuration without a backup.
- Do not claim that a host has hard-block support before a live test.
- Do not block a tool when witherDB times out or returns an error.
- Do not delete existing hook entries.
- Do not overwrite an existing plugin configuration.

## Product model

witherDB has three setup parts:

```text
Agent plugin or hook
    ↓
Local or cloud witherd runtime
    ↓
PostgreSQL authority
```

The agent host invokes the pre-tool hook automatically.
The hook sends the tool event to witherd.
The host executes or rejects the tool from the explicit response.

MCP provides explicit memory tools.
Hooks provide automatic action checks.
Post-tool hooks record results.

## Supported setup modes

Choose one mode before setup.

### Local host

Use this mode when the agent and worktree run on the same laptop, desktop, VM, or development container.

```text
Agent host → local witherd → PostgreSQL
```

The PostgreSQL URL can point to the same machine or a reachable database host.

### Cloud agent host

Use this mode when the agent runs in a cloud VM or managed agent service.

```text
Cloud agent → cloud witherd service → cloud PostgreSQL
```

A cloud agent does not connect to a user's computer `localhost`.

### Split mode

Use this mode when the agent runs locally and PostgreSQL runs on a private server.

```text
Local agent → local witherd → private PostgreSQL
```

Use TLS and authentication for the database connection.

## Step 1: Identify the host

Identify the agent host before editing files.

Supported host names include:

```text
claude
codex
cursor
gemini
devin
opencode
pi
windsurf
```

If the host is unknown, stop before configuration changes.

Ask the user to name the host and its execution mode.

## Step 2: Check the operating system

Use the host shell to identify the system.

### POSIX systems

Use:

```sh
uname -s
uname -m
command -v witherdb
command -v go
command -v curl
```

This covers macOS, Linux, BSD, and most Unix-like VMs.

### Windows

Use PowerShell:

```powershell
$PSVersionTable.OS
Get-Command witherdb -ErrorAction SilentlyContinue
Get-Command go -ErrorAction SilentlyContinue
Get-Command curl.exe -ErrorAction SilentlyContinue
```

Do not assume that `bash` exists on Windows.

Use PowerShell paths when the host uses PowerShell.

### Container or VM

Check both the guest and the host boundary.

```text
Guest agent → guest witherd → configured database
```

Do not use a host-only path unless the VM exposes it.

## Step 3: Check prerequisites

The setup needs:

- A supported agent host.
- A witherDB binary or Go source checkout.
- A writable project directory.
- A reachable runtime address.
- PostgreSQL for durable service mode.

The first hook test can run without PostgreSQL.
The hook returns `ALLOW` while persistence is unavailable.

### If Go is missing

Use a release binary when available.

If no release binary exists, install Go through the operating system package manager.

If the user cannot install Go, stop and report the missing prerequisite.

### If PostgreSQL is missing

Offer these choices:

```text
1. Start PostgreSQL locally.
2. Use a configured private PostgreSQL URL.
3. Run the hook protocol without persistence for a smoke test.
```

Do not silently use SQLite.

## Step 4: Install or build witherDB

Prefer a release binary.

If the user has a source checkout, use:

```sh
go build -o witherdb ./cmd/witherdb
```

On Windows PowerShell, use:

```powershell
go build -o witherdb.exe ./cmd/witherdb
```

Place the binary in a user-owned executable directory.

Do not use `sudo` unless the user explicitly authorizes it.

## Step 5: Initialize the project

From the repository root, run:

```sh
witherdb init
```

This creates:

```text
.witherdb/config.json
```

The initial config stores non-secret local settings.

Set the database URL through the environment:

```sh
export WITHERDB_DATABASE_URL='postgresql://user:password@host:5432/dbname?sslmode=require'
```

Use the platform equivalent on Windows.

Never commit this value.

## Step 6: Start witherd

Start the local runtime:

```sh
witherdb serve
```

The default address is:

```text
http://127.0.0.1:8080
```

Check health:

```sh
curl -fsS http://127.0.0.1:8080/healthz
```

Expected response:

```json
{"status":"ok"}
```

If `curl` is missing, use PowerShell or another HTTP client.

## Step 7: Check the hook protocol

Send a harmless pre-tool event:

```sh
curl -fsS http://127.0.0.1:8080/v1/hooks/pre-tool \
  -H 'content-type: application/json' \
  -d '{"session_id":"setup-check","tool_name":"read_file","tool_input":{"path":"README.md"}}'
```

Send a harmless post-tool event:

```sh
curl -fsS -X POST http://127.0.0.1:8080/v1/hooks/post-tool \
  -H 'content-type: application/json' \
  -d '{"session_id":"setup-check","tool_name":"read_file","success":true}'
```

A runtime error must not block the tool.

The adapter must return `ALLOW` with `degraded: true` when it cannot reach witherd.

## Step 8: Configure the host integration

Install the host integration through its native mechanism.

### Claude Code

Install the witherDB plugin or add `PreToolUse` and `PostToolUse` entries to the appropriate settings file.

Back up the settings file first.

Match the host's shell, edit, write, MCP, and task tools.

### Codex CLI

Install the witherDB plugin or add managed hook entries to `hooks.json` or the managed requirements configuration.

Use `PreToolUse` for the action check.

Use `PostToolUse` for result capture.

Review and trust the hook when Codex requests trust.

### Cursor

Use native `preToolUse` and `postToolUse` hooks when available.

Claude hook compatibility can be used as a fallback.

Verify the hook on the exact Cursor surface.

Desktop, terminal, and cloud surfaces can differ.

### Gemini CLI

Install an extension or configure `BeforeTool` and `AfterTool` hooks.

Return JSON only on stdout.

Send logs to stderr.

Use `decision: deny` only for an explicit witherd `HARD_BLOCK`.

### Devin

Install the repository or organization plugin.

Use `PreToolUse` and `PostToolUse` lifecycle events.

Cloud sessions require a reachable cloud witherd service.

### OpenCode

Install a witherDB OpenCode plugin.

Use its plugin hook API for pre-tool and post-tool events.

Validate the exact event names before enabling blocking.

### Pi

Install the witherDB Pi extension.

Connect the extension to the local witherd endpoint.

Validate the host's actual pre-tool callback before enabling the gate.

### Windsurf

Install the Windsurf integration.

Use Cascade lifecycle hooks.

Validate whether the selected surface supports a blocking pre-tool response.

Use a wrapper fallback when it does not.

## Step 9: Verify automatic blocking

Do not test with a destructive command.

Use a test-only fake action or a temporary project.

The verification sequence is:

```text
1. Start witherd.
2. Install the host integration.
3. Send a known test event.
4. Return an explicit HARD_BLOCK from a test mode.
5. Confirm the host does not execute the fake action.
6. Test a normal ALLOW action.
7. Stop witherd.
8. Confirm the action continues when the service is unavailable.
```

Only claim hard-block support after step five passes on the target host.

## Failure fallbacks

### Hook configuration conflict

Back up the host configuration.

Add a separate witherDB entry.

Do not replace unrelated hooks.

### Hook trust prompt

Review the exact command and path.

Trust only the expected witherDB hook.

### Missing local socket

Use loopback HTTP.

Use a random local port if port 8080 is occupied.

Store the selected port in the local config.

### Port occupied

Run:

```sh
witherdb serve --address 127.0.0.1:0
```

The service must later report the selected port.

If dynamic ports are not supported yet, choose an unused port explicitly.

### PostgreSQL unavailable

Start the agent in degraded mode.

Record `GATE_UNAVAILABLE`.

Allow the tool to run.

Do not claim durable memory persistence.

### Host lacks blocking support

Use an adapter wrapper for side-effecting commands.

If no wrapper boundary exists, provide observation only.

Do not claim guaranteed hard blocking.

### Cloud agent cannot reach the service

Deploy witherd beside the cloud agent.

Use a private service URL.

Use TLS and authentication.

Do not point the cloud agent at a laptop loopback address.

## Step 10: Confirm the setup

Report:

```text
Operating system and architecture
Agent host and surface
witherDB binary version
witherd address
PostgreSQL status
Hook configuration path
Pre-tool test result
Post-tool test result
Hard-block test result
Degraded-mode test result
```

Do not report success when a required test did not run.

## Uninstall

Provide a reversible uninstall path.

1. Disable the witherDB integration.
2. Remove only witherDB hook entries.
3. Stop witherd.
4. Keep `.witherdb` and PostgreSQL data unless the user requests deletion.

Never delete project memory without explicit user approval.
