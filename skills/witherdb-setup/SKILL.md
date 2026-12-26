---
name: witherdb-setup
description: Set up witherDB for an AI coding agent host, verify the local runtime, connect PostgreSQL when available, and install the correct pre-tool and post-tool hooks. Use on new machines, old machines, macOS, Linux, Windows, containers, VMs, local agents, and cloud agent hosts.
---

# witherDB setup

Use this skill when a user wants to install or connect witherDB.

The current CLI supports a per-user daemon without PostgreSQL and a PostgreSQL-backed durable runtime.
Steps 4 and 6 verify the daemon. Steps 5, 7, and 8 verify database persistence and host hooks.
The installer writes native hooks or plugins, but live host enforcement still requires a host-specific test.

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

The planned host adapters include:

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
go build -o ./bin/witherdb ./cmd/witherdb
```

On Windows PowerShell, use:

```powershell
go build -o .\bin\witherdb.exe ./cmd/witherdb
```

Use the absolute binary path if the shell cannot find `witherdb`.
Inside the repository, use `./bin/witherdb` on POSIX or `.\bin\witherdb.exe` on Windows.

Do not use `sudo` unless the user explicitly authorizes it.

## Step 5: Initialize the project

Skip this step for the daemon. Only the standalone HTTP service reads the project config.
Check for an existing `.witherdb/config.json` before initialization. Do not overwrite an existing file.
For a new project, run this command from its root:

```sh
witherdb init
```

This creates:

```text
.witherdb/config.json
```

The initial config stores non-secret local settings.

Set `WITHERDB_DATABASE_URL` through a secret manager or private process environment.
Never commit this value.
Use `.env.example` only as a dummy local template.
Run `witherdb migrate` before `witherdb project add .`.
Check for schema 18 or later before you test Pi compiler failures.

For code search, use the same trusted parser paths for the CLI, daemon and MCP.
Set these paths before the daemon starts. Do not select tools from the project under analysis.

- Go uses the built-in parser.
- Python uses `/usr/bin/python3` unless you set `WITHERDB_CODEINDEX_PYTHON` to an absolute path.
- TypeScript and TSX require absolute paths to Node and `typescript.js`. Set `WITHERDB_CODEINDEX_NODE` and `WITHERDB_CODEINDEX_TYPESCRIPT`.

Run `witherdb index sync` in the registered worktree. Check `witherdb index history --limit 5` after a source edit and another sync.
No Git commit is necessary. A search result cannot authorize a hard block.

## Step 6: Start witherd

Use the same account as the agent. Run these commands inside the VM or container if the agent runs there.

```text
witherdb daemon status
witherdb daemon start
witherdb daemon status
```

A successful start and status show the same loopback URL. A second start reuses that daemon.
A stopped instance prints `witherd stopped`. Check the output, not just the exit code.
Do not start a separate process for each subagent.

For a new isolated test instance, set `WITHERDB_RUNTIME_DIR` to a new absolute path before the first command.
Use a private local directory outside the checkout. Use that same value for every command in the test.
Do not print or copy `instance.json`; it contains a control secret.
If your supervisor requires a foreground process, use `witherdb daemon run` instead of `start`.

Replace `PORT` with the port from `daemon status`. Test health with one of these commands:

```sh
curl --noproxy '*' -fsS http://127.0.0.1:PORT/healthz
```

```powershell
Invoke-RestMethod 'http://127.0.0.1:PORT/healthz'
```

Expected response:

```json
{"status":"ok"}
```

Do not stop a shared daemon when one agent exits. Use `witherdb daemon stop` only for your own test or an approved shutdown.

## Step 7: Check the hook protocol

For a separate HTTP smoke test, run `witherdb serve --address 127.0.0.1:8080` in another terminal.
This command does not control the daemon. Stop this test service with Ctrl+C after the checks.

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

Expect a degraded allow before the tool call and `observed` after the call.
This standalone test does not verify durable events or action enforcement.
For durable mode, install a host hook and test a temporary failure, an unchanged retry, a changed dependency, and database outage.
The separate daemon requires authentication for hooks, session leases, and statistics. Its health endpoint needs no credential.
A runtime error must not block the tool. The adapter must preserve the host's own permission checks.

## Step 8: Configure the host integration

Continue only if an actual adapter exists for the selected host. Otherwise, report a daemon-only setup.
Do not install a hypothetical package or change a host config to reference a missing command.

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

Install the current extension in a private Pi agent directory. Use the same runtime directory as the daemon.
For Pi 1.10.0, use the following command with the actual test directory:

```sh
witherdb integration install pi --dir /absolute/sandbox/pi --host-version 1.10.0
```

Start a new Pi session with that agent directory. Use native Bash without a wrapper.
For a Go syntax check, create a temporary `broken.go` with an incomplete function declaration.
Run `gofmt -l broken.go` twice. Confirm exit 2 on the first attempt.
Check the receipt ID and the absence of a second Bash process.
Repair the declaration without a commit. Confirm that the same command runs and returns zero.
If the scope is incomplete, expect normal execution instead of a hard block.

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

### Daemon does not start

Check the account and the runtime directory. Use a private, local filesystem.
Do not remove the lock files. The OS releases the locks automatically on exit.
If the process crashes, use `daemon start` again. The new owner clears stale discovery data.
Use `daemon run` to see startup errors when no instance runs.

### Port occupied

The daemon selects a free loopback port. For the separate HTTP test, select an unused port explicitly.
Use that port in both test requests.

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
3. Run `witherdb daemon stop` only after all users of the instance finish.
4. Keep `.witherdb` and PostgreSQL data unless the user requests deletion.

Never delete project memory without explicit user approval.
