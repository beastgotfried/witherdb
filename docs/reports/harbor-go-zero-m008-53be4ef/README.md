# Go-zero M008: one Harbor trial with 20 Sol writers

**Official result: unresolved (reward 0).** The selected patch passed all 39 REST feature checks.
The official collector counted one timing-wheel failure in both score categories. Six regression benchmarks were missing.

| Measure | Result |
| --- | ---: |
| Feature checks | 49 / 50 |
| Filtered regression checks | 1,445 / 1,452 |
| Raw regression checks | 1,446 / 1,453 |
| Reliable score | 0.925751 |
| Full score | 0.975275 |
| Score 1000 | 0.973140 |

The evaluator reported 1,583 passes and 11 failures. Nine failures matched the known failure list.
The two others were a subtest and its parent, `core/collection/TestTimingWheel_SetTimer`.
The six missing benchmarks also belong to `core/collection`. The raw stream contains a separate 50-second timeout in `core/filex/TestFirstLineEmptyFile`.
The submission changed neither package. One trial cannot establish the cause. The official result stands.

## Submission and controls

The [Harbor adapter](https://github.com/beastgotfried/harbor/tree/4b04cf52c2e7b83b3bdfa4ab18303d50134edd6f/adapters/witherdb_m008) used one protected SWE-Milestone v1.0.2 trial.
All 20 Pi 1.10.0 sessions used `parsewave/gpt-6.1-sol` with high reasoning. All received the same official M008 prompt.
The adapter released all writers within 2 ms. Each writer had its own offline container, writable checkout and private witherDB branch.
All 20 wrote changes and produced distinct tagged Go patches. Each session voted on three peer diffs without tools.
The adapter chose `s04` by the lowest patch SHA-256 after a three-vote tie with `s07` and `s13`.

The official snapshot matched the selected Git tree after the upstream file filter.
The evaluator used all 347 submitted product files, no extra product files, and 359 matching reference Go test files.
Only two product files differed from the protected starter:

- `rest/server.go`
- `rest/internal/fileserver/filehandler.go`

This check matters because the unchanged control gets 42/50 feature checks. The upstream overlay can retain an unsubmitted file.
The selected patch supplied that file itself. No fallback or infrastructure invalidation occurred. The official grader tested only the selected patch.

## What witherDB observed

| Live event | Count |
| --- | ---: |
| Pi tool results | 329 |
| Bash starts | 232 |
| Successful writes and edits | 97 |
| Durable pre-tool checks | 326 |
| Degraded checks | 3 |
| Tool errors | 36 |
| Actionable failure receipts, warnings or hard blocks | 0 |
| Indexed revisions across 20 worktrees | 142 |

All 232 Bash calls had pre-tool events. The gate classified every command as a generic shell action.
Three returned exit 1. Another 33 started Bash but returned no typed exit code. Their durations were consistent with timeouts, not proof of cause.
Two exact same-workspace repeats followed errors. One succeeded. No retry had the evidence required for a hard block.
The three missing pre-tool records correspond to successful writes or edits. All 329 results reached PostgreSQL.

All sessions passed the initial MCP query and history probes. No model requested an MCP tool during the task.
Each initial index reported a partial result with one parse error and nine skipped files.
The daemon registered 26 lease starts across 20 sessions. All 20 SDK runtimes emitted shutdown.
Six sessions ended explicitly in PostgreSQL. Fourteen expired. No live lease remained.
The winner's branch merged without conflicts. It contained no confirmed failure to promote.
Separate offline controls produced two verified denials without Bash and one warning with execution. They do not count as live interventions.

## Budget and limits

The host used Apple ARM64 with 24 GiB of RAM. Docker Desktop provided 15 CPUs and about 11.7 GiB of RAM.
Each amd64 writer started with a two-CPU limit, 2 GiB of memory and a private copy of a warm Go cache.
At 17:11:44 UTC the operator requested an eight-CPU total writer limit. Each writer then received 0.4 CPU. The evaluator used eight CPUs.
The writer and review phases took 1,020.511 seconds. Harbor took about 21 minutes 58 seconds including setup and evaluation.
The SDK recorded 357 responses, 559,372 input tokens, 149,878 output tokens and 5,768,916 cache reads in tokens.
The catalog estimate was $3.19, not a provider invoice. No baseline swarm ran. This trial does not establish a witherDB benefit.

[Sanitized evidence](run.json) · [Checksum](run.sha256) · [Offline verifier](verify.py)

Run `python3 -B verify.py` from this directory. The verifier checks the published summary, not private patches or hidden tests.
The private audit compared the official result with the raw test stream, the frozen snapshot and the database event export.
