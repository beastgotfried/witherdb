# Local reproducible exercises

The load and comparison tools use the Python standard library. They do not download datasets,
launch hosted agents by default, read the user's agent configuration, or fabricate scores.
Run them from a checkout. Keep generated runtimes, task copies, and results outside
this repository. Both drivers finish after finite configured work; neither runs a
background monitoring loop.

## Harbor: React Lead Form

The [React adapter](https://github.com/beastgotfried/harbor/tree/7edd050918e5bde28b1eafa716f69bebe59f3457/adapters/witherdb_react) requires an offline compiler veto and a separate verifier check before paid inference.
It uses one group of 20 writers with a combined eight-CPU quota.
See the [trial results and evidence](../docs/reports/harbor-react-lead-form-eaebe72/README.md) for the control and live counts.

### Supervised React improvement loop

Use [the controlled adapter](https://github.com/beastgotfried/harbor/tree/88fd6794f3d3cb6afb6b09d6d2d914e4c6443c70/adapters/witherdb_react) and its private stage on macOS.
Follow its environment setup. Use the same CLI and adapter for the whole campaign.
Use a new private directory outside the checkouts. These commands do not start a trial:

```sh
CAMPAIGN=$(mktemp -d "$HOME/withercampaign.XXXXXXXX")
python3 -B bench/react_loop.py "$CAMPAIGN"
```

**Warning: The next command can start 20 paid agents after a successful offline control.**
The command starts at most one swarm. It does not replace failed writers.

```sh
python3 -B bench/react_loop.py "$CAMPAIGN" --launch-one "$HARBOR"
```

Run `touch "$CAMPAIGN/STOP"` to stop the controller and prevent the next launch.
The per-trial guard uses the same stop file. A stop does not reverse charges.
Keep all trial data private. Never remove a launch lock or repeat an interrupted trial.
Inspect `control.log` and `live.log` in the policy directory if a step fails.

The first directory is `probe` (policy `explore`). Each experiment has a new control and a new database.
After a trial, inspect the frozen archives. Compare implementation choices, not endpoint names, file splits or hashes.
Record the review in the policy directory as `review.json`. Use the trial ID from `live.lock`.
Use `{"trial":"react-…","axis":"none","examples":[]}` if the review finds no material difference.
Otherwise, select one shared axis: `transport`, `transaction`, or `recovery`. Give two examples:

```json
{"trial":"react-0123456789ab","axis":"transaction","examples":[
  {"lane":"s02","path":"src/store.ts","line":52,"strategy":"Rollback from a memory snapshot"},
  {"lane":"s11","path":"src/persist.ts","line":71,"strategy":"Replay a durable journal"}
]}
```

The audit checks two distinct submissions and source positions. It cannot certify the reviewer’s interpretation.
The review never enters a writer or the verifier. Only the peer-selected patch receives a score.
Run the audit again. Use the same launch command only if the audit selects a new policy.

- Start with the prior 166/167 result and no confirmed alternative as the baseline.
- Stop at 167/167, at least one delivered overlap notice during implementation, and a reviewed alternative in the same swarm.
- Pause on fewer passes, incomplete evidence, any provider error, or two consecutive results without progress.
- If fewer than ten writers receive notices, try `early` with a one-peer threshold. Otherwise try `verify` to emphasize independent checks.
- Never repeat a policy. Stop when no applicable policy remains. At most three swarms can run.

The loop adjusts the notice policy. It does not edit its own code, the prompt, the submitted files or the verifier.
It makes no causal claim from one run. Catalog cost estimates are not invoices.

## Harbor: one concurrent M008 swarm

Use the [fork adapter](https://github.com/beastgotfried/harbor/tree/4b04cf52c2e7b83b3bdfa4ab18303d50134edd6f/adapters/witherdb_m008) for the protected go-zero trial.
The adapter requires a separate staged SWE-Milestone release and dedicated Docker resources.
Its default control uses no inference. The live option starts 20 paid Pi sessions.
Read the [results and limits](../docs/reports/harbor-go-zero-m008-53be4ef/README.md) before interpreting the score.

## Authenticated daemon load

Build the real CLI and let it start a daemon in a disposable private directory:

```sh
bench_root=$(mktemp -d /tmp/witherdb-load.XXXXXX)
chmod 700 "$bench_root"
go build -o "$bench_root/witherdb" ./cmd/witherdb
export WITHERDB_RUNTIME_DIR="$bench_root/runtime"
"$bench_root/witherdb" daemon start
trap '"$bench_root/witherdb" daemon stop' EXIT INT TERM
python3 bench/load.py --agents 10 100 500 --iterations 20 > "$bench_root/results.json"
"$bench_root/witherdb" daemon stop
trap - EXIT INT TERM
```

The CLI starts the daemon once. The driver requires an absolute private runtime
directory from `WITHERDB_RUNTIME_DIR` or `--runtime-dir`, verifies ownership and
permissions, rejects symlink discovery files, and accepts only `127.0.0.1` with a
valid port. It reads `instance.json` without printing its bearer credential.
Direct `http.client` connections neither use proxy environment variables nor
follow redirects. It never stops a daemon.

Each stage concurrently registers 10, 100, or 500 distinct agent identities, then
synchronizes the workers for the hook burst. Registration retries HTTP 503 at most
ten times; all attempts count in the results. Each successful worker checks lease
reuse, performs the configured pre/post pairs using a small repository-relative
read payload, and ends its own lease. End requests retry overload at most three
times, with one final bounded drain of only unresolved own leases after all hook
workers finish. Deferred teardown counts and all retry latencies/statuses remain
in the output. The four-minute workload budget prevents normal runs from exceeding the
five-minute session lease. A stalled request is bounded by `--timeout` (default
2 seconds, maximum 5). A budget exhaustion is a correctness failure.

The JSON output includes per-route P50/P95/P99 nearest-rank request latency,
HTTP status counts (0 means transport/response error), actual registered agents,
accepted posts, degraded pre-checks, overload counts and completed-request rate.
Saturation responses are counted separately from protocol failures; do not treat
an overload as a successfully registered agent or accepted post. The driver
checks the daemon's exact accepted-post delta and restored live-lease count.
Use a dedicated runtime with no other traffic for these counter comparisons.
The 100/500-agent synchronized bursts exercise admission saturation, but the
observed number of overloads depends on the machine and implementation.

These are local HTTP/session exercises, not agent quality or durable ingestion
benchmarks. At the base revision the daemon returns degraded allows and only
counts posts in memory. Report that limitation alongside any latency result.
Python scheduling, file descriptor limits, connection setup, and the host all
contribute to measurements. The output includes overload latencies; it does not
claim successful-service latency from rejected requests. Repeat explicitly and
retain each raw result to assess variation.

## Paired real external harness comparison

`compare.py` runs **your installed local harness and evaluator** against task
snapshots you already have. The driver does not implement a coding agent, a
benchmark dataset, a provider login, or an official evaluator. It never selects a
model on your behalf. No external harness was run as part of this implementation.
A harmless two-pair fixture tests orchestration in `test_bench.py`.

Create a private JSON configuration outside the repository with these fields:

| Field | Required value |
| --- | --- |
| `model` | One explicit model identity used by both arms. |
| `tasks` | Array of objects with `id`, `source` (existing local snapshot directory relative to this config or absolute), and task-specific fields such as the prompt or evaluator test selector. |
| `agent` | The installed harness command as an argv array. It must include `{model}`. The identical command template runs in both arms. |
| `evaluator` | The common local evaluator argv array. Its stdout must be one JSON object with boolean `success` and integer `tests_passed`, `tests_total`. An evaluator may return success false and exit zero to report an evaluated failure. |
| `setup.baseline`, `setup.witherdb` | Explicit argv arrays preparing each arm. The baseline setup should disable integrations. The witherDB setup should configure the local plugin/hooks, dedicated disposable database and runtime, start its daemon, and verify integration readiness. |
| `teardown.baseline`, `teardown.witherdb` | Explicit argv arrays stopping only the arm's resources. Teardown runs even if setup or agent execution fails. |
| `repetitions` | Optional integer 1..20, default 1. |
| `timeout_seconds` | Per-command timeout, greater than 0 and at most 7200; default 900. |

Every command is an argv array, executed directly without shell interpolation.
Use an existing local wrapper executable when your harness needs multiple steps.
Templates support `{workspace}`, `{arm_root}`, `{task}`, `{model}`, `{arm}`, and
`{runtime}`. Escape literal format braces as `{{` and `}}`. Pass absolute paths to
local scripts and installed tools when needed. The task JSON is also available
through `WITHERDB_BENCH_TASK`; the model and arm through `WITHERDB_BENCH_MODEL` and
`WITHERDB_BENCH_ARM`. Commands run with the copied task workspace as cwd. Require
the harness and evaluator to use that workspace, not the original source path.

To run an already-prepared real configuration:

```sh
python3 bench/compare.py "$HOME/private-benchmark/config.json" \
  --output /tmp/witherdb-paired-run-01
```

The output must be a **new directory outside every task source**. Each pair gets
independent copies of exactly the same task snapshot and task specification,
separate homes, temporary directories, XDG config/cache directories and private runtime directories.
Source symlinks, special files, and linked worktree `.git` pointers are rejected;
use a materialized local snapshot or standalone clone. No worktrees are created,
no source checkout is edited, and no files are downloaded. Both arms can reuse
knowledge between tasks only if the explicit setup/harness stores it in a planned
arm-specific location; the default is fresh per task/repetition. Use the same
resource limits, tool permissions, task ordering and evaluator in both arms.
For a long-horizon benchmark, represent a complete sequence as one task and let
the common harness implement its ordered steps within each isolated workspace.

Only PATH and locale/system path variables are inherited by default. HOME,
USERPROFILE, XDG paths and WITHERDB_RUNTIME_DIR are replaced for each arm. A real
provider credential or needed environment variable must be explicitly permitted
with repeated `--pass-env NAME` options; values are never written to result JSON
or printed. Configure providers through the temporary homes, not a real user
config directory. These are process/configuration boundaries, not an OS sandbox:
your trusted external commands still have the current user's filesystem/network
permissions. The driver does not prevent an explicitly supplied command from
accessing other paths or networks.

Agent/setup/teardown stdout and all stderr are discarded. Evaluator stdout is
parsed and reduced to the three required correctness fields; do not depend on
raw transcripts as artifacts. The private output retains workspace changes,
per-command exit code, timeout and duration, evaluator results, task snapshot
hashes and the configuration hash. `results.json` is atomically updated after
each complete pair. Invocation order alternates by repetition. A pair is `valid`
only if setup, agent, evaluator and teardown all exit zero and evaluator JSON is
valid. A valid evaluated failure remains a real failure; it is not discarded.
A harness/protocol failure makes the command exit nonzero. An exception suppresses
error details to avoid printing credentials; completed result pairs remain on
disk. Confirm cleanup if a process crashes before its teardown can finish.

Compare paired evaluator outcomes first, then wall time and any independently
recorded provider usage. This driver does not infer token cost, memory benefit,
memory harm, or full plugin coverage from timing or the arm name. A full witherDB
comparison requires real host hooks for retrieval, branch isolation, pre-tool
gating, failure evidence recording, verified promotion and session teardown;
assert these in the installed harness/evaluator. Keep provider/model versions,
harness versions, dataset identity, seeds and resource settings in your private
config/task metadata. Report all pairs, including failures, with those versions.

## Tests and disposable PostgreSQL

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s bench -v
```

Retention tests create uniquely named schemas and drop only those schemas. Never
point `WITHERDB_TEST_DATABASE_URL` at a user database. Use a disposable PostgreSQL 16 instance. Supply POSTGRES_PASSWORD and WITHERDB_TEST_DATABASE_URL through a secret manager first:

```sh
docker run --detach --rm --name witherdb-retention-test \
  -e POSTGRES_PASSWORD \
  -e POSTGRES_DB=wither_retention_test \
  -p 127.0.0.1:55439:5432 postgres:16
# Wait for pg_isready in this disposable container before running tests.
docker exec witherdb-retention-test pg_isready -U postgres
go test ./... -cover
go vet ./...
docker stop witherdb-retention-test
```

`internal/cleanup.Run(ctx, db, before, limit, apply)` is database-wide and assumes
all projects share a dedicated witherDB database. `apply=false` is a dry run:
row mutations are rolled back, partition drops and creation are skipped, and AST
candidates are counted. The transaction takes an exclusive advisory lock against evidence writers. It locks retired partitions during the copy. A partition drop still needs a parent table lock. The transaction may exercise
user-installed triggers; use the standard managed schema. Apply first ensures
today and the next two UTC partitions with `wither_partitions`. A nonblocking
transaction advisory lock serializes cleanup; `Busy=true` means nothing ran.
Lock timeout is 250 ms, per-statement timeout 5 s, and the operation context is
bounded to 20 s. Lock contention errors roll back rather than waiting indefinitely.

`limit` independently caps partitions, actions, versions and AST facts (1..10000).
A whole partition's protected copy is atomic, not row-batched, and can hit the
statement deadline; reduce data volume or run a planned maintenance operation if
one partition cannot finish. Only canonical `event_log_YYYYMMDD` children whose
catalog bounds prove exactly one UTC day ending by the cutoff and today are
eligible. Unknown/custom partition shapes remain untouched. No `CASCADE` drops
are used. Report `events` counts all rows removed with partitions, including
those retained in `protected_events`; `protected_events` counts newly copied
rows. Conflicting evidence for one project/event ID aborts retention before drop.

Event protection covers explicit protected retention, all current memory source
references, retained action attempts (including receipt/verification references),
and open sessions matched by project/host/session/worktree. Open sessions pin all
actions and dropped-branch versions in their branch. Unreferenced old action
attempts are collected before partition copy. Only old unverified versions on
old DROPPED leaf branches are collected. Every descendant conservatively pins
its ancestors; merged/cancelled branches and all verified versions are retained.
Memory keys/IDs and branch lineage are never deleted. Protected events and their
action rows are retained indefinitely. This deliberately favors evidence safety
over maximum reclamation.

Core retention commits atomically. AST collection then calls `codeindex.GC` in
its own transaction with a five-second context; it preserves referenced base and
overlay facts. On an AST error, `Applied=true` and the error explicitly says core
retention committed; inspect/report this partial completion and safely retry.
AST dry-run counts can change under concurrent index work. The core advisory lock
ends before AST collection, whose existing code-index lock serializes that phase.
