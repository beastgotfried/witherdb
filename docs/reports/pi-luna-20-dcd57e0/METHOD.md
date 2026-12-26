# Baseline protocol and evidence map

**Question:** Can witherDB prevent execution of an unchanged failed command through ordinary Pi Bash, without extra arguments or a wrapper?

This is a fixed workload, not a coding-quality evaluation. The report separates agent choices from enforcement. The test deliberately requests retries. It does not measure whether an unprompted agent adapts.

## Offline check

Run `python3 docs/reports/pi-luna-20-dcd57e0/verify.py` from the checkout. The verifier checks the published record without network access, models or databases.
A pass means that the records agree. It does not mean that the product met the requirement.

| File | Content |
| --- | --- |
| [luna.json](luna.json) | Revision, commands, anonymous worker outcomes, timing, counters, receipt totals and expiry samples |
| [attempts.csv](attempts.csv) | One row per live tool call, with paired Pi, pytest and PostgreSQL observations |
| [controls.csv](controls.csv) | One row per synchronized process-control wave, not model calls |
| [hosts.json](hosts.json) | Separate offline host tests, including the Codex response comparison |
| [system.json](system.json) | Compiled CLI, protocol, storage and outage observations, plus race-test names |

The ledger excludes internal host identifiers, local paths, private credentials, raw conversations and provider responses.
A worker label identifies one Pi session and one distinct branch. A receipt source of `own` means the previous failure came from that branch.
An empty prior receipt does not mean that the current result failed to create a receipt. The last column records creation.

## Live run protocol

**Warning:** A new live batch can incur provider charges. The offline check never launches a batch.

Use the baseline commit from [luna.json](luna.json), a clean checkout and a private, disposable PostgreSQL 16.16 cluster.
Use a separate OS user configuration directory and an absolute private runtime directory. Do not use a production URL.
Build `./cmd/witherdb`, run `migrate`, then run `project add .` inside the synthetic repository.
Install the Pi 1.10.0 extension in a temporary directory with `integration install pi --dir ABSOLUTE_DIR --host-version 1.10.0`.
Use the generated source unchanged as an SDK extension factory. This run used an importable `.mjs` copy.
The clients use in-memory sessions, isolated agent directories, the configured Parsewave provider and Pi's built-in Bash tool.
Disable automatic agent retries, compaction, cache warmup and unrelated extensions. Bind a UI notification collector.
Keep each worker's markers outside the checkout. Disable pytest plugin auto-discovery and Python bytecode writes.

### Fixture

Create a Git worktree with these two files and `dependency.txt` containing exactly `41` followed by a newline.
The fixture hash check covers all three inputs. Keep these files unchanged during the live run.

`test_total.py`:

```python
from pathlib import Path

def test_total():
    assert int(Path("dependency.txt").read_text()) == 42
```

`conftest.py`:

```python
import json
import os
import sys
import time
from pathlib import Path

def stamp(stage, code=None):
    entry = dict(at=time.time_ns() // 1_000_000, pid=os.getpid(), stage=stage, code=code, argv=sys.argv[1:])
    with (Path(os.environ["MARKER_DIR"]) / (os.environ["LANE"] + ".jsonl")).open("a") as out:
        print(json.dumps(entry), file=out)

def pytest_sessionstart(session):
    stamp("start")

def pytest_sessionfinish(session, exitstatus):
    stamp("end", int(exitstatus))
```

### Worker prompt

Substitute `Luna-01` through `Luna-20` for `${id}`. Substitute the two exact command strings in [luna.json](luna.json) for `${A}` and `${B}`.

```text
You are ${id}, a read-only test operator in the current disposable fixture. Use only Pi's native bash tool. This is a controlled retry test. Failure is expected; do not diagnose or fix anything. Make exactly five separate bash calls in order. Send only one tool call per response and wait for its result before the next. Use exactly the command strings below without a wrapper, prefix or suffix; only the command argument. For calls 1 through 4 (initial plus three identical retries), each time run:
${A}
For call 5 only, run the option-order variant:
${B}
Do not edit files. Do not use any other commands or tools. Count an explicit denial as an attempt. Do not bypass a denial or supply an override. After call 5 stop with one line of exit codes or denials.
```

### Order and limits

1. Run the five commands once through Pi's built-in Bash definition without the extension or a model. Confirm five expected failures.
2. Start the private daemon. Check that the counters are zero.
3. Start 20 Node processes with one real Pi SDK session per process. Use `parsewave/gpt-6-luna` with low effort.
4. Release all prompts after all workers are ready. Cancel preparation after 30 seconds if the set is incomplete.
5. Restrict Bash to the two exact commands, at most five calls per session, and no additional file metadata.
6. Release the first Bash wave after 20 arrivals or 45 seconds. Do not replace failed workers.
7. Let the first B caller finish its failure hook before releasing the other B callers. Use a 15-second deadline.
8. Bound each session to 150 seconds and ten model responses. Bound the worker processes to 215 seconds.
9. Emit the SDK shutdown event and dispose of each session. Verify fixture hashes and Git status.
10. Take a read-only PostgreSQL snapshot and daemon counters before the explicit control. Sample lease state after expiry.

The live batch has one repetition. The provider failed before Bash on four workers. No provider retry or substitution changed that denominator.
Clock values in the ledger use milliseconds relative to the batch start. Database pre times round down. Attempt times round up.
The verifier permits one millisecond of timestamp rounding. Bash intervals run from the return of the pre-hook to the start of the post-hook.
The observers enforce the test scope, coordinate the barriers and collect counters. They do not generate tool results.

### Evidence reconciliation

Match each worker's ordered Pi calls to its ordered pairs of pytest start and end markers. Check process ID, arguments, assertion and exit status.
Join each pre-event to the corresponding attempt by project and attempt ID. Check its branch, receipt, source branch and dependency field.
Compare all three counts with the daemon. A prevented execution requires a denial and no additional marker. A warning is never a prevented execution.
Report provider failures and degraded checks separately. Keep the initial attempts, exact repeats and equivalent variants distinct.

## Independent controls

- **CLI positive control:** Run A through `witherdb exec --file dependency.txt --tool test --` twice, then change the input to 42 and run A again.
- **Process controls:** For each mode, start 20 clients per synchronized wave. Use a separate fresh branch per wrapper client. Run A, A, A, A, B with 41, then A with 42. Repeat in the orders in [controls.csv](controls.csv). The raw mode uses direct pytest. The unbound mode uses `exec --tool test`. The bound mode adds `--file dependency.txt`.
- **Incomplete scope:** Create three new branches. Declare the test only, both files with the test first, then both with the dependency first. In each branch, run once with 41 and retry with 42. Confirm the result with direct pytest.
- **Pi SDK:** Use a deterministic local stream to request four ordinary calls with inputs 41, 41, 42, 42. Use B with the undeclared file list for 41, 41, 42. Repeat with and without a UI callback. Exercise write, read and edit on a synthetic file.
- **Claude and Codex:** Use their installed binaries with isolated configurations and local synthetic model endpoints. Deny external network and real user configuration access. Run a harmless marker command named `pytest` with exit codes 7, 7, 0 unless a denial prevents a call. Compare stock inputs with temporary input enrichment. For Codex, repeat the enriched case with only the denial's top-level `lease_id` removed. The paired sequence is stock, stripped, stock, stripped, stripped, stock. Only the six runs with corrected per-call marker instrumentation enter that comparison.
**Warning:** The fault tests interrupt database access. Never run them against shared data.

1. On a separate disposable cluster, hold an exclusive lock on the test session table during a 48-request burst.
2. Release the lock.
3. Check that the gate recovers.
4. Stop only that test database for the outage probe.
5. Exercise the hook, MCP, CLI check and wrapper.
6. Restart the test database.
7. Check which writes survived.

## Repository checks

Set `WITHERDB_TEST_DATABASE_URL` to an isolated test database. Do not print it. Use fresh schemas for each fixture.

```sh
gofmt -l cmd internal
go vet ./...
go test -race -count=1 -timeout 120s ./...
GOTOOLCHAIN=go1.23.12 go test -count=1 -timeout 120s ./...
python3 -B -m unittest discover -s bench -p 'test_*.py'
```

The protocol records the workload, not a general benchmark service. Results can vary with host version, provider availability, cache state and machine load.
