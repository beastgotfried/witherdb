# Pi native Bash retries: 20 Luna sessions

**witherDB prevented all 41 identical retries and all 11 reordered retries that Pi attempted.** No denied call started pytest. The [baseline](../pi-luna-20-dcd57e0/README.md) allowed all 48 identical retries and all 16 reordered retries.

The new batch covers 72 of 100 planned calls. All 20 workers reached Bash, but only 11 completed the five-call sequence. Nine stopped early with SDK status `stop`. No provider or extension error occurred. **The 28 missing calls do not count as blocks.**

[Interactive trace dashboard](dashboard.html) · [Attempt ledger](attempts.csv) · [Session and database data](luna.json) · [Separate controls](controls.json) · [Offline verifier](verify.py)

## Inspect the calls

Download [dashboard.html](dashboard.html). Open the file in a browser with JavaScript enabled. The dashboard works offline.

- Select a cell in **Steps** to see the command and result. Select **View call 1** to inspect the failure behind a block.
- Select an agent name to isolate its calls. Search by command or identifier to find a specific trace.
- Use **Timeline** or **Call log** to replay the selected calls in start order. Playback uses one call per second, not real time.
- Expand **Pi response** to see the reconstructed feedback with a receipt alias. The benchmark did not save verbatim transcripts.
- Select **Export CSV** to save the filtered calls with their commands and gate times.

## What changed

At `dcd57e0`, the hook could record a failed command but had no evidence about the files that determined its result. Repetition justified a warning, not a veto. Pi's Bash schema has no dependency list. A list with only the test file also missed changes to `dependency.txt`.

At `f7f6ade`, the hook identifies a restricted set of local pytest commands. The daemon checks the Python source and the worktree without a wrapper. It pairs the exact command and state before and after execution. A typed exit of 1 and matching assertion diagnostics establish the failure. A later check can use the same verified state for a safe option permutation. BM25 never authorizes a block.

| Live result | Baseline `dcd57e0` | Repaired `f7f6ade` |
| --- | ---: | ---: |
| Sessions that reached Bash | 16/20 | 20/20 |
| Full A A A A B sequences | 16/20 | 11/20 |
| Provider errors | 4 | 0 |
| Native calls / planned | 80/100 | 72/100 |
| First calls that ran pytest | 16/16 | 20/20 |
| Identical retries prevented | 0/48 | **41/41** |
| Reordered retries prevented | 0/16 | **11/11** |
| Actual pytest executions, all exit 1 | 80 | 20 |
| Failure receipts | 80 | 20 |
| Hard blocks / soft warnings | 0 / 48 | 52 / 0 |
| Cache hits / misses | 0 / 80 | 35 / 37 |
| Explicit session ends | 0/20 | 20/20 |
| Degraded checks / overloads | 0 / 0 | 0 / 0 |

The two batches differ in coverage. Do not attribute the entire difference of 60 executions to prevention. The repaired batch shows 52 actual denials. Three workers stopped after one call, five after two calls and one after four calls. The evidence does not establish why they stopped.

## How we verified prevention

Both batches used the [same test files, commands and prompt](../pi-luna-20-dcd57e0/METHOD.md#fixture). The fixture reads `41` from `dependency.txt` and expects `42`. File hashes and Git status stayed unchanged. The five separate no-extension Bash controls all started pytest and failed as expected.

```text
A  pytest -q -p no:cacheprovider test_total.py
B  pytest -p no:cacheprovider -q test_total.py
```

- **First A:** All 20 calls passed the hook. Pi, PostgreSQL and 20 distinct pytest processes reported exit 1. Each result had matching pre-event and result fingerprints. All 20 checks preceded the first recorded outcome.
- **A retries:** The second, third and fourth calls produced 17, 12 and 12 denials respectively. Each cited the same worker's first receipt.
- **B retries:** The raw command fingerprint changed, but the canonical fingerprint and local state matched. All 11 calls cited the corresponding A receipt.
- **Denial:** Each database hard block matched a native Pi denial. No pass callback, result hook, database attempt, new marker or exit code followed that denial.
- **Feedback:** Each final tool result and the next SDK model context contained the matching receipt. The contexts showed 20 confirmed failures and 52 actionable denials. The UI received 20 failure notifications. The baseline had 48 UI warnings and no warning text in Bash results. Context visibility does not prove model comprehension.
- **Closure:** `AgentSessionRuntime.dispose()` emitted 20 quit callbacks. The first sample, 178 ms after the batch, found 20 explicit ends and zero live leases. No lease expired. The database snapshot 334 ms after the batch confirmed this result.

All 72 validated `tool_call` inputs contained only `command`. No hook received `files`. The proposal observer detected an additional key before Pi validation on all 72 proposals. It did not retain the key or value. The harness did not add arguments or supply an override.

## What the live test cannot establish

The fixture uses the environment variable `LANE` to separate process markers. The hook includes environment values in its digest. The 20 workers therefore had **20 different states**. All 52 live blocks used the caller's own receipt. No caller waited for another worker. This batch does not demonstrate suppression across workers with identical state.

### Separate Pi SDK controls

These controls use local synthetic model responses, Pi 1.10.0, the generated extension, real pytest processes and private PostgreSQL. They use no Luna calls. They do not contribute to the live totals.

| Control | Observed result |
| --- | --- |
| Same environment, 20 simultaneous Pi sessions, 20 branches | One A started pytest. The other 19 received denials. All 20 subsequent B calls received denials. All 39 denials referenced one receipt. |
| Private search and shared verdict | `pytest assertion test_total` returned one result on the source branch and none on a sibling. The sibling could still use the verified verdict. |
| Repair in the same environment | After `41` changed to `42`, the sibling and the source session both ran A and passed. Actual exit sequence: `1, 0, 0`. All leases closed. An immediate merge succeeded. |
| UI and headless sessions | Each mode produced five executions from eight calls. Both modes exposed feedback and denials to the model. Headless Pi issued no UI notification. Typed read, write and edit successes did not require a fabricated exit code. |
| External dependency | A review found a false denial when only `../dependency.txt` changed. The repaired scope check rejected the external read. The retry warned, ran and passed. Actual exits: `1, 0`. |
| Database outage | Two Bash calls ran and failed. The private queue retained both results. PostgreSQL recovered without a daemon restart. Replay restored two events and left zero pending. The next call ran. Only its fresh failure blocked the next retry. |

The same-state control used one Node process with 20 SDK sessions and one shared marker stream. It used the same A and B commands. The first wave had 19 waiters. The owner and one peer issued the two calls after the repair. The outage and external-input controls used separate disposable projects. The replay tests also cover duplicate delivery after a lost acknowledgement and a result without a session start.

## Time and cost of the checks

The new checks **add latency**. The first calls overlapped, while most retries occurred after the initial burst. The measurements include the hook process and local transport. They do not isolate the cost of the database or the snapshot.

| Interval | Baseline median / P95 (ms) | Repaired median / P95 (ms) |
| --- | ---: | ---: |
| First pre-hook to pass | 54 / 59 (16) | 743.5 / 762 (20) |
| Retry pre-hook to pass or denial | 19 / 36 (64 passes) | 156 / 185 (52 denials) |
| Result hook | 20 / 29 (80) | 492 / 545 (20) |

Numbers in parentheses are sample counts. A denial ends at the Pi engine error. A pass ends at the next extension callback. The result interval spans the callbacks before and after the extension. Times use wall-clock milliseconds and exclude the barriers. P95 uses nearest rank.

The live batch took 30.828 seconds, including preparation and shutdown. The first barrier released after 4.266 seconds. The baseline took 64.042 seconds and included a 45.002-second barrier wait. Different call counts and barrier times prevent a speed comparison. The SDK reported 119,608 tokens in the new batch. This is not a verified charge.

All 20 prompt intervals overlapped for 17.209 seconds. Peak overlap reached 20 Bash intervals and 15 pytest sessions. End points do not count as overlap. This does not measure simultaneous inference. The cache counters include shared verdict and private receipt lookups. A hit does not eliminate the database check.

## Reproduction and limits

**Warning:** A new live batch can incur provider charges. The offline verifier starts no models or services.

```sh
python3 -B docs/reports/pi-luna-20-dcd57e0/verify.py
python3 -B docs/reports/pi-luna-20-f7f6ade/verify.py
```

Use the [baseline protocol](../pi-luna-20-dcd57e0/METHOD.md#worker-prompt) at `f7f6aded27dbfb11dc4b53a2d015f009c25fdf72` with schema 16. Use a fresh generated Pi extension. Keep the 20 Node processes, individual `LANE` values and original limits. Use the same `parsewave/gpt-6-luna` model at low effort. No worker replacement or second batch occurred.

- Collect native error, final tool result and next context separately. A denial skips both the pass and result callbacks.
- Release the B barrier on the first B denial or failure hook, with the original 15-second deadline. `Luna-09` received the first B denial. Ten B calls followed.
- Await runtime disposal before the immediate lease sample. Take a read-only database snapshot before any control that changes inputs.
- Join the pre-event attempt ID to the result and receipt. Compare the receipt in the next model context with the original attempt. Check each start and end marker against the command and exit status.

The ledger uses relative milliseconds. Database pre times round down and result times round up. Blank fields indicate absent callbacks or events. The ledger uses hashed identifier aliases and numbered process aliases. It excludes transcripts, credentials, raw environment values and user paths.

Both runs used an Apple M5 Pro, macOS 27.0.1 arm64, Go 1.27.1, Node 26.15.0, Pi 1.10.0, Python 3.14.7, pytest 9.0.2 and PostgreSQL 16.16. Each result covers one live batch, not a production guarantee.

[Pi scope](../../../integrations/HOSTS.md#native-pi-1100-retry-checks-schema-16) remains narrow. The gate can block simple local pytest assertions in a bounded virtual environment. Unknown code, dynamic inputs and unsupported configurations permit execution. Arbitrary Bash, `curl`, `sleep`, remote commands and compiler failures do not qualify for automatic denial. A change to an unrelated file can also prevent reuse. The [offline queue](../../../integrations/README.md#pi-observations-during-an-outage) is bounded and does not replay session lifecycle events.
