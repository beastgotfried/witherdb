# Native host adapters

`internal/integration` installs native command hooks, a Pi extension, or an
OpenCode plugin. Installation configures callbacks; it does not prove that the
host loaded them, trusted them, or enforced a denial. No installer runs a model,
starts a host, alters its permission settings, or grants hook trust.

## CLI contract

```text
witherdb integration list
witherdb integration install <host> [--dir ABSOLUTE_DIRECTORY] [--dry-run] [--host-version VERSION]
witherdb integration status <host> [--dir ABSOLUTE_DIRECTORY]
witherdb integration uninstall <host> [--dir ABSOLUTE_DIRECTORY] [--dry-run]
```

The Go entry point is:

```go
func Run(args []string, in io.Reader, out io.Writer, executable string) error
```

Pass arguments after `integration`, the process stdin/stdout, and the absolute
path of the current witherDB executable. `in` is reserved; installation never
prompts or consumes stdin. Options follow the host name. `list` takes no options.
`--dir` names the **host configuration directory**, not a home directory or the
config file. It must be absolute. No files are written by `--dry-run`, including
locks, parent directories, manifests, or backups. Dry runs validate the existing
config and ownership before reporting the proposed destination.

```sh
# Configure only an isolated directory; no real Claude settings are changed.
witherdb integration install claude --dir /absolute/sandbox/claude --dry-run
witherdb integration install claude --dir /absolute/sandbox/claude
witherdb integration status claude --dir /absolute/sandbox/claude
witherdb integration uninstall claude --dir /absolute/sandbox/claude

# These extension/plugin contracts require an explicit compatibility selection.
witherdb integration install pi --dir /absolute/sandbox/pi --host-version 1.10.0
witherdb integration install opencode --dir /absolute/sandbox/opencode --host-version 1.2.27
```

`status` emits one JSON object. Its state is `not installed`, `configured`,
`modified`, or `incomplete`. It includes supported phases, protocol, limitations,
`pending_transaction`, `host_version_verified: false`, and
`enforcement_verified: false`. A missing artifact, pending transaction, or changed
owned entry does not count as a working installation. Unowned hooks are never
reported as installed by witherDB.

## Files and compatibility

All paths below are defaults. `~` means the OS user home. Devin uses the current
project directory. `--dir` replaces the directory shown in the second column.

| Host | Default directory | File within directory | Supported phases |
| --- | --- | --- | --- |
| `claude` | `~/.claude` | `settings.json` | start, end, pre, post, failure, substart, subend |
| `codex` | `~/.codex` | `hooks.json` | start, end, pre, post, substart, subend |
| `cursor` | `~/.cursor` | `hooks.json` | start, end, pre, post, failure, substart, subend |
| `grok` | `~/.grok/hooks` | `witherdb.json` | start, end, pre, post, failure, substart, subend |
| `gemini` | `~/.gemini` | `settings.json` | start, end, pre, post |
| `devin` | `<cwd>/.devin` | `hooks.v1.json` | start, end, pre, post |
| `windsurf` | `~/.codeium/windsurf` | `hooks.json` | pre, post |
| `pi` | `~/.pi/agent` | `extensions/witherdb.ts` | start, end, pre, post, failure |
| `opencode` | `~/.config/opencode` | `plugins/witherdb.js` | start, end, pre, post, failure, substart, subend |

Installers target documented schemas. They do not inspect or run installed host
binaries to identify versions. Only the Pi `1.10.0` and OpenCode `1.2.27` plugin
contracts are pinned; other releases are rejected for those adapters. OpenCode
v2 is explicitly unsupported. For other hosts, `--host-version` is rejected
because no release compatibility assertion has been established. Installing
without it selects the documented schema, with the host version still reported
as unverified. Older hosts missing the listed native events are unsupported.
Windows installation is unsupported; command quoting targets POSIX shells.
Existing symlinked configuration paths are refused, except standard macOS
`/tmp`, `/var`, and `/etc` system aliases. Use a real directory with `--dir`.
Custom host configuration environment variables are not inferred: supply
`--dir` for `CODEX_HOME`, alternative Pi directories, XDG overrides, or project
configurations.

Every command hook invokes the supplied absolute executable as:

```text
/absolute/path/witherdb hook <host> <phase>
```

Shell metacharacters in the executable path are quoted as one POSIX argument.
Pi and OpenCode spawn that executable directly with an argument array and
`shell: false`. They bound input/output to 1 MiB and wait at most five seconds.
The parent CLI owns `hook`: it decodes the host input, starts the daemon at
session start, maintains leases and memory branches, and sends the normalized
event to the daemon. This package never implements a second daemon or transport.

## Native event mappings

| Host | Native events and response |
| --- | --- |
| Claude | `SessionStart`, `SessionEnd`, `PreToolUse`, `PostToolUse`, `PostToolUseFailure`, `SubagentStart`, `SubagentStop`; grouped `hooks` entries in settings. Pre denial uses `hookSpecificOutput` with `hookEventName: "PreToolUse"`, `permissionDecision: "deny"`, and reason. |
| Codex | The same lifecycle names except no dedicated failure event. Local command hooks live in `hooks.json`. Pre denial uses the Claude-shaped `permissionDecision: "deny"` response. `/hooks` review/trust and enabled hooks remain necessary. Local command hooks do not cover cloud orchestration. |
| Cursor | `sessionStart`, `sessionEnd`, `preToolUse`, `postToolUse`, `postToolUseFailure`, `subagentStart`, `subagentStop`; top-level `version: 1`. Pre denial uses `permission: "deny"` plus user/agent messages. Allow/warn emits no stdout rather than a permission grant. Older shell-only APIs are unsupported. The former Cursor docs currently redirect to Grok Agents Window; compatibility with an installed Cursor release requires a live test. |
| Grok | Terminal UI PascalCase lifecycle/tool events in `~/.grok/hooks/*.json`; grouped command hooks. Inputs use `sessionId`, `toolName`, and `toolInput`, not Claude's snake_case fields. Pre denial uses `decision: "deny"`. Project trust remains `/hooks-trust`. The Agents Window has a separate schema and is not installed by `integration install grok`. |
| Gemini | `SessionStart`, `SessionEnd`, `BeforeTool`, `AfterTool`; grouped settings hooks. Pre denial uses `decision: "deny"`. No dedicated failure/subagent hooks are claimed. Typed errors in `AfterTool` can still record failures. |
| Devin | `SessionStart`, `SessionEnd`, `PreToolUse`, `PostToolUse`; the standalone `hooks.v1.json` contains the event map at its root. Pre denial uses `decision: "block"`. No subagent lifecycle or dedicated failure hook is documented. Cloud sessions do not fire `SessionEnd`. |
| Windsurf | Pre/post pairs for `run_command`, `read_code`, `write_code`, and `mcp_tool_use`. Pre denial returns `ErrBlocked`; the CLI must map it to exit code 2. Passive/allow responses emit no stdout. There are no native session/subagent start/end hooks in this schema. Start the daemon explicitly before using these hooks; automatic session registration cannot be promised. |
| Pi | Extension registers `session_start`, `session_shutdown`, `tool_call`, `tool_result`. Explicit pre denial returns `{block: true, reason}`; all other responses leave the tool call unchanged. `tool_result.isError` chooses failure/post, and the typed `structuredContent.exit_code` supplies shell status when present. No native subagent lifecycle callback is synthesized. |
| OpenCode | Plugin uses `session.created`, `session.deleted`, `tool.execute.before`, `tool.execute.after`, and error `message.part.updated` events. It looks up actual session parent IDs via the host client. Throwing on an explicit block in `tool.execute.before` prevents tool execution in the pinned host implementation. Idle is not session end. Session deletion ends the lease; process death still needs lease expiry. No plugin modifies permission configuration or tool arguments. |

Pi uses the installed `@earendil-works/pi-coding-agent` 1.10.0 extension docs and
`examples/extensions/permission-gate.ts`. The generated file uses only Node's
built-in child process module and the extension factory context, so it does not
import a particular host package name. OpenCode targets the `@opencode-ai/plugin`
API at v1.2.27, rather than the current incompatible `@opencode/plugin` v2 API.

## Decoder and output contract

```go
type Event struct {
    SessionID, RunID, ParentID, ToolID, ToolName, Action, CWD string
    Files []string
    ExitCode *int
    Evidence string
    Failed bool
}

func Decode(host, phase string, input []byte) (Event, error)
func Respond(host, phase string, decision hooks.Response, out io.Writer) error
var ErrBlocked error
```

`Decode` accepts exactly one UTF-8 JSON object, up to 1 MiB, and rejects duplicate
keys and unsupported host/phase combinations. Unknown fields are ignored.
`SessionID` is the available host session/parent identifier. `RunID` is an actual
subagent ID when supplied; ordinary runs use `SessionID`. On subagent events
with no child ID, `RunID` stays empty. Missing explicit parent IDs also stay empty; a shared host session is not
assumed to identify the direct parent of a nested subagent. No process-wide or
fabricated fallback identities exist. Missing CWD and tool-call IDs stay missing. Windsurf's
`execution_id` is a turn ID, so it is never used as a subagent run ID.

For recognized shell tools, `Action` is the exact supplied shell command.
Other tools use `toolName + " " + canonical JSON arguments`, with sorted object
keys and unchanged array order. Patch text is not mistaken for a shell command.
`Files` contains sorted, deduplicated explicit `path`, `file_path`, `filePath`,
`files`, or `paths` arguments. It does not parse commands, patch hunks, or output
text to invent dependency paths. Missing file scope stays empty.

Only post/failure events establish an outcome. Typed integer `exit_code` or
`exitCode` fields, Pi's structured status, OpenCode's `metadata.exit`, explicit
error fields, boolean error flags, and a dedicated failure event constitute
host evidence. A plain stdout string saying `exit 0`, `failed`, or `error` proves
nothing. Successful post events without a typed status leave `ExitCode == nil`;
there is no inferred zero. A known nonzero exit implies `Failed`. Evidence is
limited to the explicit error field or a short status description; full output
and transcripts are not copied into evidence. Callers remain responsible for
redacting/capping explicit error text before durable storage.

For example:

```json
{"session_id":"s1","tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_response":{"exit_code":1}}
```

Decoded as Claude `post`, this has `SessionID == RunID == "s1"`, the exact action
`go test ./...`, `Failed == true`, `*ExitCode == 1`, and no invented paths.

Only `hooks.HardBlock` in phase `pre` produces a native denial. Hard blocks on
post/lifecycle events do not retroactively block execution or end an agent.
`Allow`, unknown decisions, and `SoftWarn` do not issue host permission grants,
change tool input, or bypass the host's normal controls. Supported warning
channels are Claude/Codex/Gemini system messages, Pi results and notifications, and OpenCode
host logs. Other adapters continue without a warning payload. A host error is
handled by the parent CLI; it must call `Respond` with an allow/degraded response
or otherwise preserve native permissions. Do not translate arbitrary errors to
exit code 2. Windsurf uses that code only for `errors.Is(err, ErrBlocked)`.

Pi and OpenCode parse only a successful child process's JSON object. A literal
`block: true` requests their native veto. Malformed JSON, timeout, oversized
output, or a child process error continues under host permissions. Their
wrappers forward IDs, tool inputs, and typed status, excluding full tool output
and session transcripts. These protections do not replace the parent CLI's
own input bounds or daemon failure handling.

## Ownership, preservation, and recovery

The installer merges event arrays and preserves other JSON values, existing
hooks, permission settings, trust settings, and file modes. JSON formatting is
normalized; large numbers retain their original JSON number representation.
Original empty hook objects/arrays and Cursor version ownership are retained
for uninstall. Existing directories keep their permissions. New private
configuration/backup directories use mode 0700 and new files use 0600.

Each host has a private `.witherdb-<host>.state` ownership manifest containing JSON. Sidecars use non-JSON filename extensions so
Grok's `hooks/*.json` discovery cannot load them as hooks. Installation
refuses matching unowned hook entries, an unowned plugin at the destination,
malformed JSON, duplicate keys, incompatible Cursor schema versions, and
symlinked targets. Repeat installation is idempotent. Installing with a new
absolute executable replaces only exactly matching owned hooks. Uninstall
removes only those entries or the unchanged owned plugin. Modified owned hooks
cause an explicit error and are preserved for review. Unrelated later edits
survive uninstall. Uninstall does not recreate a config that the user deleted.

Before replacing or removing an existing artifact, the installer writes an
exclusive timestamped copy under its sibling `.witherdb-backups/`, retaining
file mode. Backups remain after uninstall; they may contain the original user
config and should be handled as private data. Writes use same-directory temp
files and atomic rename. A per-host lock prevents concurrent installers for
that host/config directory. Hosts writing different configurations should use
different directories; concurrent external editors are not coordinated by this
lock.

A `.witherdb-<host>.pending` journal records before/after content digests
and the intended ownership update. After an interrupted operation, the next
non-dry-run operation completes it if the artifact matches the after-state,
or discards the journal if the before-state is intact. Other content produces
an explicit conflict; preserve the journal and backups for manual recovery.
Status and dry runs never repair writes. An abandoned `.witherdb-<host>.lock`
must be removed manually after confirming that no installer is running. Atomic
renames protect individual writes; this is not a power-loss durability guarantee
for an entire directory.

## Optional Pi approach notices

Use a dedicated daemon for one cooperating group. Set these variables before daemon startup:

- `WITHERDB_SWARM_DIR`: canonical absolute parent of the group’s sibling worktrees
- `WITHERDB_SWARM_MODE`: `explore`, `early`, or `verify`

The default is off. Do not include unrelated worktrees under this parent.
The daemon compares active Pi worktrees with the same project and Git base.
It uses recent TypeScript call patterns that the base lacks.
It counts each peer worktree once. It does not share paths, code, identifiers, commands, receipts or notes.
The signal describes a previous scan. It does not establish semantic equivalence or failure.

`explore` needs three peers with the same pair of calls. `early` needs one.
`verify` uses three peers and suggests an independent boundary check.
The daemon can append one notice per lease to a later tool result without other feedback.
The decision stays `allow`. The next model request can see the notice.
`daemon stats` counts notices as `approach_notices`, not as vetoes or proof of model delivery.
The daemon discards samples after two minutes or a new potential edit.
Missing syntax facts and incomplete scans do not authorize a notice.

<a id="native-pi-1100-retry-checks-schema-16"></a>
## Native Pi 1.10.0 retry checks (schema 18)

Run `witherdb migrate` before the daemon starts. Install the updated extension in the Pi agent directory.
Pi sends the original Bash arguments. It requires no command wrapper or extra `files` field.
The extension appends feedback to the tool result, including in headless mode. It preserves structured status.
Pi sends a session generation and returns the last lease ID at shutdown. SDK clients must await `AgentSessionRuntime.dispose()`.
Raw `AgentSession.dispose()` alone does not emit the shutdown event.

| Native command family | Evidence required for a repeat veto |
| --- | --- |
| Local pytest or `python -m pytest` | Exit 1, an assertion and a failure summary. Only independent pytest options can change order. |
| `python3 -I -S -B -m py_compile file.py` | Exit 1 and a syntax diagnostic for a named input. Ordinary Python requires a clean supported virtual environment. |
| `go build ./...` | Exit 1 and a recognized source compiler diagnostic, not a linker or runtime failure. |
| `go test ./...` | Exit 1, a compiler diagnostic and a build failure. Plain text cannot prove the phase if the tree has test files. |
| `go test -json ./...` | Exit 1 and matching structured build output, build failure and failed package. Mixed test execution or incomplete frames prevent a veto. |
| `gofmt -l file.go` | Exit 2 and a syntax diagnostic for that file. A style difference is not a failure. No write mode qualifies. |
| `tsc --noEmit` | Exit 1 or 2 and a source diagnostic. Local JSONC projects, TSX, explicit files and npm's local tsc launcher have bounded support. |

A pre-hook and a result must agree on the exact action, worktree and state. A paired zero exit clears the shared verdict.
The extension sends fixed diagnostic indicators. Raw output and transcripts do not enter the receipt.
The gate uses local bytes, not a Git commit or a cached AST. It checks tracked, staged, untracked and ignored inputs.
A change to the worktree, command, directory, executable, dependencies or environment can permit a new attempt.
Root Git metadata is outside this scope. The gate assumes a standard shell and trusted toolchains.
A change after the last sample can escape detection. A timeout, missing evidence or overload never authorizes denial.

- **Compiler checks:** Two worktree passes share one second. Each pass allows 32,768 entries, 32 MiB per file and 128 MiB total. Tool discovery and the initial scan share 1.4 seconds. The daemon checks the local tree again. Unsupported links and special files prevent a veto.
- **Go:** The hook checks the installed toolchain and supported local, vendored or cached modules. Missing modules, unsupported replacements, Go workspaces and uncertain external C dependencies prevent a veto.
- **Python:** For one isolated `py_compile` target with `-I -S`, generated target bytecode is output, not input. The scanner still inspects other directory entries. Pytest uses separate limits of 4,096 entries, 32 MiB per pass and 200 ms. The daemon checks a restricted assertion syntax with isolated `/usr/bin/python3`. Dynamic inputs or external configuration prevent a pytest veto.
- **TypeScript:** The snapshot includes configuration, dependencies and package metadata. Local executable and documentation links must resolve to regular files inside the tree. The gate accepts local declaration references under `node_modules` only when it can identify a matching declaration in the snapshot. External declaration paths, unsupported source directives, plugins and JavaScript checks prevent a veto. Direct `tsc --noEmit` also accepts `--skipLibCheck` and `--allowImportingTsExtensions`. The gate does not treat `npx` or npm scripts as direct compiler calls.
- **Coordination:** A shared verdict lasts at most five minutes. A concurrent caller can wait up to 1.6 seconds for an outcome. An active command alone cannot justify denial. Use `witherdb override` on the active branch for one intentional retry.

### Operational guidance without a veto

Pi uses a separate Bash syntax parser for commands outside the simple argument grammar.
It recognizes literal verification steps in pipelines, command lists and selected wrappers. It never evaluates the command.
Examples include `gofmt -w a.go && go test ./...`, `cd /app && npm run submit`, and `npx tsc --noEmit`.
The label describes a step in the command, not the cause of the exit. The full command retains its exact private identity.

- A typed failure can create a private, unverified receipt. A generic nonzero exit alone remains an event, not a veto.
- A missing exit code does not establish a timeout. Pi must report a timeout status with a tool error and no exit code.
- A test discovery message with exit 1 can indicate an empty suite. It does not establish a failing assertion.
- A warning requires the same branch, worktree, exact command and directory. It expires after five minutes.
- The advisory digest compares local bytes after the failure and before a retry. It excludes Git metadata and dependency directories named `node_modules`.
- A changed or unavailable digest suppresses this warning. The advisory digest cannot authorize a hard block.
- A matching zero exit clears the prior private warning. Shared verified verdicts still require the stronger state checks above.
- Pi appends feedback to the tool result. The next model request sees it, not the request that proposed the action.
- A repeated failure replaces the prior guidance in the result. A successful retry still shows the historical warning once.

For the optional native test, set `WITHERDB_TEST_DATABASE_URL` to a disposable PostgreSQL database.
Configure the [trusted parser paths](../docs/SEARCH.md#parser-setup). The test requires Go, Bash, Node, npm, Python 3 and TypeScript.
The Go JSON fixture runs on Go 1.25 or later. Older Go releases can lack the required build events.
Set `WITHERDB_PI_SDK` to the installed Pi 1.10.0 package. Use an npm TypeScript installation with its standard `.bin/tsc`.
Set `PISCOPE_TEST_TYPESCRIPT` to its package directory and `PISCOPE_TEST_NODE` to the Node executable.
Run `go test -count=1 -v -run TestNativePiCompilerRetries ./cmd/witherdb`.
The test uses offline model responses. It checks real Bash process starts, including an unchanged retry from a second session.
The [three benchmark tree checks](../docs/PI-LANGUAGES.md) are separate from official task evaluation.

## Native host checks at e9f37d1

These checks use isolated temporary configurations, synthetic tool calls, and PostgreSQL 16.16.
They use no paid or upstream inference. The tests count actual shell executions with a marker file.

| Host | Observed behavior | Limit |
| --- | --- | --- |
| Pi SDK 1.10.0 | A failed Bash command creates a receipt. A repeat warns and executes. | The declared Bash schema has no dependency list. A headless session has no warning notification. |
| Claude Code 2.1.353 | The failure hook creates a receipt. The CLI displays the warning and executes the retry. | Bash supplies no dependency list. A successful post has no typed exit status. |
| Codex CLI 0.179.0 | Hooks run, but all three commands return an empty tool response to the hook. | Actual exit codes are 7, 7, and 0. The hook records three unknown results and no receipts. |

A separate Pi probe adds an undeclared `files` field. The runtime preserves it.
The repeat produces a hard block without a marker write or post-tool callback.
A dependency change permits the same command. This does not establish ordinary Bash support for that field.

These checks do not establish hard denial in Claude or Codex.
OpenCode 2.0.25 does not match the supported plugin API.
The other five target CLIs were unavailable. Use `witherdb exec --tool test --file PATH -- COMMAND` when the host lacks status or dependency data.

## Verification and sources

Tests operate in temporary directories, using sample native payloads and a
stub executable. They cover all host codecs, explicit denials, fail-open
responses without permission grants, config/permission preservation, repeated
install/uninstall, ownership conflicts, symlinks, executable shell quoting,
interrupted writes, and generated plugin callbacks. Generated Pi/OpenCode
contract tests execute with Node when available, without starting either host.
These checks prove adapter behavior under the fixtures, not real-host tool
coverage, trust, ordering, timeout policy, or denial enforcement.

Contracts consulted:

- [Claude Code hook reference](https://code.claude.com/docs/en/hooks) (the source was access-restricted during implementation; the adapter uses the established command-hook schema and still needs a live host test).
- [Codex hooks](https://developers.openai.com/codex/hooks/).
- [Cursor hooks](https://cursor.com/docs/agent/hooks), currently redirecting to [Grok Agents Window hooks](https://docs.grok.com/build/agents-window/hooks.md).
- [Grok Terminal UI hooks](https://docs.grok.com/build/features/hooks.md).
- [Gemini hook reference](https://geminicli.com/docs/hooks/reference/).
- [Devin hooks](https://docs.devin.ai/cli/extensibility/hooks/overview) and [lifecycle fields](https://docs.devin.ai/cli/extensibility/hooks/lifecycle-hooks).
- [Windsurf Cascade hooks](https://docs.windsurf.com/windsurf/cascade/hooks) and the [published full documentation](https://docs.windsurf.com/llms-full.txt), which retains the Cascade hook schema even when the page redirects.
- Pi 1.10.0 installed `docs/extensions.md`, `examples/extensions/permission-gate.ts`, and `dist/core/tools/bash.js`.
- OpenCode v1.2.27 [plugin interface](https://github.com/anomalyco/opencode/blob/v1.2.27/packages/plugin/src/index.ts), [plugin guide](https://github.com/anomalyco/opencode/blob/v1.2.27/packages/web/src/content/docs/plugins.mdx), [tool hook placement](https://github.com/anomalyco/opencode/blob/v1.2.27/packages/opencode/src/session/prompt.ts), and [typed Bash status](https://github.com/anomalyco/opencode/blob/v1.2.27/packages/opencode/src/tool/bash.ts).
