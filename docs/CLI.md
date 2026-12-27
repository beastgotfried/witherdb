# witherDB CLI

Build a stable binary with `go build -o ./bin/witherdb ./cmd/witherdb`.
Use a dedicated PostgreSQL database. Supply `WITHERDB_DATABASE_URL` through your environment, not a command argument.
Run `witherdb migrate` before first use and after upgrades. Run `witherdb project add .` in each worktree.
Use `witherdb doctor` to check the connection, migrations, and project registration.

Run commands from the project checkout. No project argument is required. Memory
branches are selected in this order:

1. `--branch BRANCH` on this invocation.
2. `WITHERDB_BRANCH` from the environment.
3. `main` when the environment variable is empty or unset.

The branch is sent as the JSON string field `branch`. The CLI does not change the
environment or switch the Git branch. `--branch` can precede the command or appear
among its flags. Each scalar flag can appear once; `--file` and `--symbol` can
appear repeatedly. The first file is the primary dependency, and subsequent files
retain their order.

Operation results are newline-terminated JSON on stdout. Help is plain text.
`exec` passes through the child's output. Validation errors and backend errors
are returned to the application for presentation and exit-code handling.

## Privacy and upgrades

The privacy filter runs automatically. For example, `TS2345 alex@example.org at /home/alex/app/main.go:42` becomes `TS2345 [EMAIL] at [HOME]/app/main.go:42`.
The original command and file contents determine a gate decision. The filter does not change them.

**Warning:** Migration 15 replaces absolute path columns with irreversible path IDs. It can lock large event tables.
Do not mix old and new processes against one database.

1. Schedule a maintenance window.
2. Stop all witherDB clients and daemons that use this database.
3. Back up the database securely.
4. Run `witherdb migrate` with the new binary.
5. Run `witherdb doctor` in a registered worktree.
6. Run `witherdb index sync` to refresh code facts.
7. Restart the daemon and clients with the new binary.

The CLI masks old memory and event data on read. The migration does not erase historical free text or backups.
See [privacy limits](ARCHITECTURE.md#personal-data-and-diagnostic-evidence) before you share output.

## Memory and branches

```sh
witherdb branch list
witherdb branch fork investigate --branch main --workflow bugfix
witherdb memory put token-expiry 'RefreshToken fails for expired_token' \
  --branch investigate --kind EPISODE --file auth/token.go --symbol auth.RefreshToken
witherdb memory list --branch investigate
witherdb branch diff investigate --branch main
# Only after independent review:
witherdb memory verify token-expiry --branch investigate
witherdb branch merge investigate --branch main
```

`branch list`, `fork`, `merge`, `drop`, and `diff` dispatch to `branches`, `fork`,
`merge`, `drop`, and `diff`, respectively. A named branch is the JSON field `name`;
`branch` selects the parent/target for fork, diff, and merge. Fork also accepts
`--workflow W` as `workflow`.

`memory put KEY TEXT` dispatches to `put`. It accepts `--kind EPISODE|INVARIANT|SYMBOL_FACT`,
repeated `--file PATH`, and repeated `--symbol SYMBOL`. Omitted optional fields
stay omitted so the application can apply its defaults. The parser sends `key`,
`text`, optional `kind`, ordered `files`, and ordered `symbols`.

`memory verify KEY` dispatches to `verify` with `key` and `verified: true`. It is an
explicit manual verification. No other CLI operation sets `verified` or accepts a
`--verified` flag. `memory list` dispatches to `list`.

The short aliases are `put`, `fork`, `merge`, `drop`, and `list`. Top-level `list`
means `memory list`; use `branch list` to enumerate branches.

## Query and code scope

```sh
witherdb query 'RefreshToken expired_token' --file auth/token.go \
  --symbol auth.RefreshToken --line 40 --column 5 --limit 10 --as-of 12
witherdb index sync
witherdb index history --limit 5
witherdb index scope auth/token.go --line 40 --column 5
```

`query QUERY` dispatches to `query` with `query`, optional ordered `files` and
`symbols`, and integer fields `line`, `column`, `limit`, and `as_of`. `--as-of`
accepts zero or a positive integer; positions and limits must be positive.
Columns require a line. Source positions are one-based, with byte columns.

`index sync` dispatches to `index`. `index scope FILE` dispatches to `scope`,
sending the positional file as a single-element `files` array and optional
integer `line` and `column`.

`index history` and MCP `wither_index_history` return the newest worktree revisions first.
The default limit is 10. The maximum is 100. Each revision has counts and up to 64 hashed path IDs with before and after hashes.
A missing hash indicates an addition or removal from the index. A rename produces two changes.
A partial revision can include skipped files. The index omits Git-ignored untracked files. The gate checks inputs separately.
A change to the Git base or scan completeness can create a revision without file changes.
History represents published snapshots, not each disk write. Concurrent edits can appear in the same revision.
Pi pre-tool and result events include the most recent published `index_generation` when available. They do not wait for an index refresh.

## Check and report evidence

```sh
witherdb check 'go test ./internal/search' --kind CMD --file internal/search/bm25.go
witherdb record 'go test ./internal/search' --exit-code 1 --tool test \
  --file internal/search/bm25.go --evidence 'TestRanking failed' --event-id run-42
witherdb reject 'remove freshness check' --file internal/gate/gate.go \
  --evidence 'Reviewer: stale receipts must not block'
witherdb feedback run-42 AVOIDED_FAILURE
witherdb stats
witherdb events --limit 20
witherdb receipts
```

`check ACTION` dispatches to `check_action`. It accepts repeated `--file`,
`--kind CMD|EDIT|MIGRATION|DEPLOY`, and `--override-reason REASON`. A nonblank
override reason is forwarded for the gate to evaluate; the CLI always honors an
explicit `hard_block` response. The structured response is printed before
returning `ErrBlocked`. The application maps that sentinel to exit code 2.

An unavailable, timed-out, or malformed check returns this degraded JSON allow:

```json
{"decision":"allow","reason":"GATE_UNAVAILABLE","degraded":true}
```

`record ACTION --exit-code N` dispatches to `record`. Exit codes from 0 through
255 are accepted, and zero is included in JSON. Optional flags are repeated
`--file`, `--evidence TEXT`, `--event-id ID`,
`--kind CMD|EDIT|MIGRATION|DEPLOY`, and `--tool test|build|lint`. Their JSON names
are `files`, `evidence`, `event_id`, `kind`, and `tool`.

`reject ACTION --evidence TEXT` is reserved for a future trusted reviewer boundary.
The CLI rejects this operation because a self-asserted reviewer string cannot create verified failure evidence.
`feedback RECEIPT_ID OUTCOME` dispatches to `report_warn_outcome` with `receipt_id`
and `outcome`. The application validates the supported outcome vocabulary.

`stats`, `events`, and `receipts` dispatch to operations of the same name.
`session list` shows durable host sessions and their private branches.
`override RECEIPT_ID --override-reason REASON` authorizes one active-session retry for five minutes.
`events` accepts a positive integer `--limit`.

## Execute through the gate

```sh
witherdb exec --file internal/search/bm25.go --tool test -- go test ./internal/search
witherdb exec --file internal/search/bm25.go --tool test \
  --override-reason 'Changed the dependency that caused the previous failure' \
  -- go test ./internal/search
```

`exec` requires `--` before the executable. Everything after that separator is
passed as the exact argument vector. Empty arguments, spaces, and flags remain
separate arguments. The wrapper invokes the executable directly without a shell.
Shell expressions such as pipes, variable expansion, and command substitution
are ordinary arguments unless the caller explicitly chooses a shell executable.

The wrapper sends `check_action` with the selected `branch`, ordered `files`,
`kind: "CMD"`, `source: "exec"`, and an `action` string containing the JSON
encoding of the complete argument vector. It sends `tool` only when explicitly
supplied as `test`, `build`, or `lint`. It does not infer a trusted tool from an
arbitrary command name. `override_reason` is included only for the check.

Only the exact decision `hard_block` stops execution. Soft warnings and degraded
checks are written as structured JSON on stderr. A missing caller, check error,
timeout, unknown decision, or malformed response allows the child to proceed
under the host's existing permissions. Each gate call has a one-second deadline.

The child inherits the working directory and environment. It receives the
supplied stdin and stdout streams and the process's stderr. Gate diagnostics do
not consume stdin or add JSON to the child's stdout. The wrapper does not echo
the raw command or backend error text.

After a started child exits, the wrapper sends `record` with the identical
`action`, branch, files, kind, source, explicitly selected tool, and actual
`exit_code`. A failed spawn does not invent an exit code or record a result.
On Unix, termination by a signal becomes `128 + signal` for the record and CLI
status. Recording receives its own one-second deadline, including after child
cancellation. A recording error is reported on stderr and preserves the child's
status. Child output is streamed without capture and is not included in evidence.

A successful child returns nil. A child with a nonzero status returns
`*cli.ExitError{Code: N}`; the application must exit with `N`. A hard block returns
`cli.ErrBlocked` before starting or recording a child. Startup and stream failures
return ordinary errors without echoing command arguments.

## Help, validation, and embedding

Use `--help` or `-h` on a command or command group, for example
`witherdb memory put --help`. Use `--flag=VALUE` for a flag value that starts with
`--`. Use `--` to terminate normal option parsing when a positional value begins
with `-`, for example `witherdb query -- '--literal-query'`.

The parser rejects unknown flags, repeated scalar flags, missing or extra
positionals, blank fields, invalid UTF-8, NUL bytes, invalid enum values, and
invalid numeric ranges before dispatch. It does not inspect or modify project
files. Path containment, trust, permissions, and persistence belong to the
application dispatcher.

The public package contract is:

```go
func Run(
    ctx context.Context,
    args []string,
    in io.Reader,
    out io.Writer,
    call func(context.Context, string, json.RawMessage) (any, error),
) error

func Usage() string
```

Pass the application's operation dispatcher directly as `call`. Ordinary
operations use the caller's context; checks and wrapper recording also enforce
the deadlines above. The callback must respect cancellation and support
concurrent calls: when a check exceeds its deadline, recording can start while
the abandoned check is still returning. A callback that ignores cancellation
cannot delay the wrapper but may retain its own goroutine and resources.

The application owns the separate `help`, `init`, `serve`, `daemon`, `mcp`,
`integration`, `hook`, `doctor`, `migrate`, `project add`, and `cleanup` commands.
They are listed by `Usage()` and are not implemented by this package.
