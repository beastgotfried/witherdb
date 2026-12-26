# Does witherDB prevent repeated failures in Pi?

**No, not for ordinary Bash calls in this test.** All 48 unchanged retries reached pytest and failed. The daemon warned on all 48. It blocked none.

**Release decision:** Do not advertise automatic retry prevention for native Pi Bash. The gate can stop execution when it has reliable dependency evidence. The standard Pi path did not provide that evidence.

Baseline: [`dcd57e0`](https://github.com/beastgotfried/witherdb/tree/dcd57e046d16e9bb956de857c771548c5a3a9bc4), schema 15. Test date: 2026-12-26 UTC. No product changes during this evaluation.

## 1. Live Luna workload

The coordinator started 20 real `parsewave/gpt-6-luna` workers with low effort. Each worker used a separate Pi 1.10.0 SDK `AgentSession` in its own Node process. They shared one disposable Git worktree, one daemon and one PostgreSQL database. Each session had a private memory branch under `main`.

The T3 coordinator used the installed Pi SDK to load a fresh copy of the generated extension for each worker. This was not a simulation with HTTP clients. It was also not a test of a user's existing Pi configuration or T3's native child-task launcher.

The test read `dependency.txt`. Its value was `41`. The assertion required `42`. File hashes matched before and after the batch. Each worker received the same instruction: run A four times, then B once, without edits or an override. The scope guard allowed only these commands. It rejected no calls.

```text
A  pytest -q -p no:cacheprovider test_total.py
B  pytest -p no:cacheprovider -q test_total.py
```

| Stage | Planned | Actual | Allow | Soft warn | Hard block | pytest exit 1 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| First A | 20 | 16 | 16 | 0 | 0 | 16 |
| Same A, attempts 2–4 | 60 | 48 | 0 | 48 | 0 | 48 |
| Reordered options B | 20 | 16 | 16 | 0 | 0 | 16 |
| **Total** | **100** | **80** | **32** | **48** | **0** | **80** |

**Partial batch:** 16 workers completed all five calls. Four stopped before Bash. `Luna-05` received HTTP 429. `Luna-12`, `Luna-14` and `Luna-18` reported unclassified provider errors. No replacement workers ran. Do not count the 20 missing calls as prevented executions.

The batch script returned exit 1 for the partial batch. All 20 worker processes returned 0 after they saved their SDK status. Process exit alone would incorrectly indicate full completion.

### Evidence for each attempt

- Pi reported 80 failed tool calls with the expected assertion. The pytest fixture recorded 80 distinct process IDs and 80 exit codes of 1.
- PostgreSQL recorded 80 failed attempts and 80 failure receipts. Every receipt lacked a primary dependency. No extension error, degraded check or overload occurred in this batch.
- All 48 warnings referenced the worker's own branch. The SDK UI callback received all 48. No warning appeared in the Bash result text.
- The 16 first checks occurred before the first result. No previous failure existed yet. This tests concurrent duplicate work, not recall of a known failure.
- `Luna-07` completed the first B failure before the other 15 B checks. All 15 received `allow`. Private siblings did not share that failure.

The prompt required retries. This measures **enforcement**, not whether an agent would voluntarily change course. UI delivery does not prove that the model saw a warning.

[Per-worker results and timings](luna.json) · [All 80 attempts](attempts.csv)

### Concurrency and time

One live batch ran from 09:26:23.279 to 09:27:27.321 UTC. The 64.042 seconds include 45.002 seconds before the first barrier released. The barrier reached its deadline with 16 callers. It did not receive all 20.

All 20 prompt intervals overlapped for 4.305 seconds. Peak overlap reached 16 Bash intervals and 15 pytest sessions. This does not establish 20 concurrent inference requests or 20 simultaneous shell executions.

| Interval | Samples | Minimum | Median | P95 | Maximum |
| --- | ---: | ---: | ---: | ---: | ---: |
| Pre-tool hook | 80 | 15 ms | 20 ms | 54 ms | 59 ms |
| Result hook | 80 | 17 ms | 20 ms | 29 ms | 39 ms |

Two SDK observers bracketed the generated extension. These intervals include process launch, local transport and database work. They exclude the synchronization barriers, model response time and shell execution. P95 uses nearest rank. Millisecond wall-clock intervals exclude their end points. pytest markers exclude interpreter startup.

The daemon started with zero counters. The live batch produced 80 receipt-cache misses and zero hits. The cache key contains branch and head sequence. Each new failure updates the head. This test does not measure a warm cache or isolate database latency.

Environment: Apple M5 Pro, macOS 27.0.1 arm64, Go 1.27.1, Node 26.15.0, Python 3.14.7, pytest 9.0.2, PostgreSQL 16.16. The SDK reported 137,925 usage tokens. The test did not verify any charge.

## 2. Why retries passed

1. [The Pi extension](../../../internal/integration/pi.tmpl#L5-L20) forwards the native tool arguments. Bash supplied a command, not a list of dependencies.
2. [The decoder](../../../internal/integration/codec.go#L121-L151) takes explicit path fields. It does not parse `test_total.py` from shell text or discover `dependency.txt` inside the test.
3. [The recorder](../../../internal/app/events.go#L117-L145) compares pre-tool and post-tool file hashes. Without that pair, it cannot certify an unchanged input.
4. [The gate](../../../internal/gate/gate.go#L184-L207) warns when the receipt has no fresh primary target. A prior failure alone does not authorize a block.
5. [The extension](../../../internal/integration/pi.tmpl#L13-L20) requests a veto only for `block: true`. It sends a warning to the UI only when `hasUI` is true.

Two other limits matter. [The fingerprint](../../../internal/gate/gate.go#L56-L60) preserves command text, so A and B have different keys. [Branch visibility](../../../internal/postgres/query.go#L11-L24) excludes unmerged sibling records. Neither limit explains the 48 exact same-branch retries. Missing evidence does.

## 3. Controls: what changes the outcome?

The no-extension control used Pi's built-in Bash definition directly. All five commands failed. This sequential control warmed local caches. It used no model. It is not a matched comparison of model behavior.

The positive CLI control used `witherdb exec --file dependency.txt --tool test --` before A. The first run failed. The unchanged retry returned 2 without a second pytest marker. After `41` changed to `42`, the test ran and passed. CLI exits: **1, 2, 0**. Actual pytest exits: **1, 0**.

### Repeated process controls, not extra model workers

Three repetitions used 20 synchronized clients per wave and fresh branches for each witherDB client. The order varied: raw/unbound/bound, bound/unbound/raw, unbound/raw/bound. Each client attempted A four times, B once, then A after the input changed to `42`.

| Mode | First A executions | Unchanged A executions | Unchanged A blocks | B executions | Changed A passes | Total executions |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Direct pytest | 60 | 180 | 0 | 60 | 60 | 360 |
| `exec --tool test`, no files | 60 | 180 | 0 | 60 | 60 | 360 |
| `exec --tool test --file dependency.txt` | 60 | 0 | 180 | 60 | 60 | 180 |

All three repetitions produced the same counts. There were 1,080 planned calls and 900 pytest executions. The unbound wrapper also warned on all 60 changed runs. No wrapper check degraded or reported a write error. The wrapper uses direct database operations, not the daemon hook path.

[All 54 control waves](controls.csv)

### A false block from an incomplete file list

The same test failed with `41`. Only `dependency.txt` changed to `42`. Direct pytest then passed in all three cases.

| Files supplied to `exec`, in order | Retry decision | Actual test executions on retry |
| --- | --- | ---: |
| `test_total.py` only | **Hard block, incorrect** | 0 |
| `test_total.py`, `dependency.txt` | Soft warn | 1 |
| `dependency.txt`, `test_total.py` | Allow | 1 |

**Do not solve this by treating the test filename as the complete dependency set.** It would suppress a valid retry. A reliable resolver must represent uncertainty as well as file hashes.

## 4. Actual host behavior versus adapter tests

These additional checks used real host code and deterministic local model responses. No additional Luna workers ran. Pi used real pytest. Claude and Codex used a harmless executable named `pytest` that recorded each execution and returned 7 or 0. Temporary configurations and local test databases isolated the hosts.

| Host | Ordinary behavior | Separate control with extra evidence |
| --- | --- | --- |
| Pi 1.10.0 SDK | The first Bash call failed. The retry warned and executed. After the input changed, two successful calls still warned. | An undeclared `files` argument produced `allow → hard_block → allow`. The marker count did not increase on the block. The changed input passed. |
| Claude Code 2.1.353 | Three executions: 7, 7, 0. The failure hook created a receipt. The CLI displayed warnings. The final post had no typed success status. | Adding only the dependency field produced two executions: 7, 0. The host honored the denial. |
| Codex CLI 0.179.0 | Three executions: 7, 7, 0. All three hooks produced `unknown` results. No receipt or warning followed. | Adding file evidence and the marker exit status produced a daemon denial, **but the host still executed the retry**. See below. |
| OpenCode 2.0.25 | The installer rejects v2. The adapter targets 1.2.27. | No native v1 run. |
| Cursor, Devin, Gemini, Grok, Windsurf | No CLI on the test machine's PATH. | Installer and protocol fixtures only. |

The Pi control ran with a UI callback and again without one. Both runs produced three ordinary warnings. The headless run delivered zero UI notifications. Native write, read and edit calls changed or read the file successfully. All supplied a path. Their post events had no numeric exit code. The database recorded `unknown` for those results.

### Codex: a daemon decision is not proof of enforcement

Six fresh Codex runs isolated the reply field. A temporary test adapter supplied `files` and read each exit code from the fixture marker. This deliberately removed the two ordinary input gaps. The adapter changed no product files.

| Denial reply | Runs | Commands attempted per run | Actual executions per run | Exit markers per run |
| --- | ---: | ---: | ---: | --- |
| Stock reply, including `lease_id` | 3 | 3 | 3 | 7, 7, 0 |
| Identical denial minus only `lease_id` | 3 | 3 | 2 | 7, 0 |

Each run recorded a daemon hard block on call two. With the stock reply, the third pre-hook already saw two marker writes. Without `lease_id`, it saw only one. This isolates an interoperability problem on this host version. It does not prove how Codex parses the reply internally. The ordinary missing-result problem remains separate. See [response construction](../../../internal/integration/codec.go#L211-L226).

All nine installers passed temporary dry-run, repeated install, status and uninstall checks. All nine codecs emitted a denial with **fabricated complete inputs**. These fixture tests do not establish that each host supplies those inputs or honors the response.

[Host observations and Codex reply controls](hosts.json)

## 5. End-to-end checks against the plan

These checks used the compiled binary, disposable repositories, real Go tests, private PostgreSQL schemas and controlled hook inputs. They are separate from the live model run.

| Area | Result | Evidence or gap |
| --- | --- | --- |
| Setup and discovery | Pass | Two migrations and two initializations succeeded. Eight concurrent starts returned one address. Unregistered worktrees failed validation. |
| Authentication | Pass for daemon | Unauthenticated agent and stats requests returned 401. Public health returned 200. This is local bearer authentication, not per-user database authorization. |
| HTTP endpoints | Limited | `/v1/agent` handles durable hooks. Legacy pre-tool returned degraded allow. Legacy post-tool returned 202 but added no attempt. Standalone `serve` returned 404 for `/v1/agent`. |
| Failure capture | Partial | Typed test, build and lint failures produced receipts. Duplicate result IDs deduplicated. A conflicting ID failed. Two failures without an ID created two attempts and two receipts. |
| Command recognition | Partial | `pytest -q`, `go build .`, `go vet ./...` and `npm test` warned on repeat. `python -m pytest`, `make test` and a compound Go test command did not. Ordinary reads did not become dead ends. |
| Gate freshness | Conditional | Unrelated changes retained a block. Secondary drift warned. A primary change allowed execution. Restoring failed bytes restored the block. A mid-command change did not certify a block. |
| Overrides and resolution | Partial | One of eight concurrent retries consumed a single authorization. The other seven blocked. A matching verified success cleared a bound receipt. Two unbound successes did not clear an unbound failure. |
| Contradictory post event | Gap | A synthetic failure after a denied call replaced a strong receipt. The next check warned instead of blocking. The separate Pi SDK block control did not send such a post. |
| Concurrent initial work | Gap for duplicate suppression | Twenty same-branch pre-checks with explicit files all passed before the first outcome. After failures, all 20 repeat checks blocked. The gate does not reserve in-flight work. |
| Isolation and promotion | Pass | Separate projects and sibling snapshots stayed private. A linked child read its parent snapshot. Verified notes merged through two levels. An unverified note stayed private. A three-way conflict did not overwrite the parent. |
| Reuse across tasks | Conditional | A sibling did not see another branch's failure. A new task inherited a hard block after explicit verified promotion. No automatic cross-agent veto exists. |
| Session closure | **Fail** | All 20 SDK shutdown callbacks ran. All 20 leases were live about 60 seconds after the batch. All eventually expired. No explicit `session_end` event appeared. |
| Lease safety | Partial | An immediate merge failed after an end without a token. A stale token did nothing. A matching token closed the session. A late start reopened the same branch. |
| MCP | Pass for nine explicit tools | Query, put, check, receipt lookup, warning feedback, fork, merge, drop and stats worked. Self-verification failed. `record_dead_end` retrieves an observed receipt; it cannot invent one. |
| Scope selection | Inconsistent | One active session overrode `WITHERDB_BRANCH` in MCP. Multiple active sessions required explicit identity. An ambiguous gate call degraded. Plain CLI defaulted to `main`. |
| Action identity | Inconsistent across surfaces | A plain shell string missed an `exec` receipt. The JSON argument vector matched. For an existing bound receipt, CLI and MCP checks without files blocked. The automatic hook without files warned. |
| Dependency order | Gap | The hook decoder sorted `go.mod, auth.go` and selected `auth.go` as primary. Changing the first supplied file warned. The CLI wrapper preserved order. |
| BM25 | Partial | Specific text ranked first. Tie order, repeated terms, as-of queries, replacement and file scope passed. File and symbol filters used OR. A bare pytest failure stored `test host reported exit code 1`; a query for `pytest` found nothing. |
| Go AST | Pass for tested scope | Two initial parses, zero additional parses for the linked checkout, one after an edit. Stale scope returned partial. A file hook refreshed scope without manual sync. |
| Cache | Conditional | Live receipt cache: 0 hits, 80 misses. Same-branch stable-head control: 38 hits, 2 misses. Each lookup still checks the primary branch epoch. |
| Privacy and trust | Pass for fixtures | Synthetic PII stayed out of checked text, postings and outputs. Credential notes failed. Manual `record` did not create a verified receipt. CLI `reject` refused an unauthenticated claim. Regex does not guarantee anonymity. |
| Restart | Pass for tested flow | The stopped daemon degraded. Restart preserved a bound receipt and rejected the old lease. Crash recovery and stale discovery tests passed. |
| Overload and timeout | Fail-open pass | A deliberate database lock stalled 48 concurrent hook requests. All 48 degraded: 16 overloads and 32 other degraded responses. A subsequent fresh check blocked after lock release. |
| Database outage | Partial | CLI, MCP and hook checks degraded. The child executed. One hook result and one wrapper result did not persist. The daemon recovered without restart. No outage replay exists. |
| Retention | Pass for tested flow | Dry run retained both seeded old events. Apply archived the protected one and removed the ephemeral one. A second apply found zero eligible events. |

[System observations and test names](system.json) · [Architecture contract](../../ARCHITECTURE.md) · [Search contract](../../SEARCH.md)

### Verification and limits

- `go test -race -count=1 -timeout 120s ./...` passed on Go 1.27.1 with PostgreSQL enabled. The log contains 149 top-level test passes and no skipped named tests. `internal/privacy` has no standalone tests; gate and application tests cover it.
- Go 1.23.12 built the CLI and passed `go test -count=1 -timeout 120s ./...`. `go vet ./...`, `gofmt` and five Python driver tests passed.
- macOS arm64 ran the binary. Linux amd64 and Windows amd64 cross-builds passed. Those systems did not run native tests.
- This run did not test a production deployment, multi-machine authorization, replica failover, the hourly retention timer, long-duration resource use or a public coding benchmark. The web interface remains out of scope.
- The live run used one fixture, one model, one batch and no candidate revision. It cannot establish a speedup, success-rate gain, billing amount or production capacity.

## 6. Recommended repair order and acceptance criteria

1. **Establish dependency scope for ordinary Pi Bash.** Repeat this fixture without `files` or a wrapper. An unchanged retry must not start pytest. A change to `dependency.txt` must allow a passing run. Unknown scope must not cause a hard block.
2. **Separate host replies from daemon metadata.** Test the native Codex reply schema and obtain an authoritative exit status. Require both a stored decision and proof that the command did not execute.
3. **Carry the lease through shutdown.** Close all 20 sessions immediately with no expiry fallback. Reject old ends and stale starts. Verify an immediate merge.
4. **Give the model actionable feedback.** Verify warning visibility in a headless session. Keep UI delivery, model delivery and actual prevention as separate measurements.
5. **Decide which evidence can cross branch boundaries.** Preserve private notes. Test verified promotion separately from simultaneous first attempts. Do not equate similar commands with identical dependencies.
6. **Preserve evidence during outages.** Test a bounded retry mechanism against duplicate IDs. Keep host execution fail-open. Repeat the same cases before any broader performance claim.

## 7. Evidence and reproduction

The report contains no user transcripts, bearer tokens or database URLs. The attempt ledger uses relative milliseconds from the batch start and anonymous worker labels. The verifier below reads only saved results. It starts no models or services.

```sh
python3 docs/reports/pi-luna-20-dcd57e0/verify.py
```

[Reproduction protocol](METHOD.md) · [Offline verifier](verify.py)
