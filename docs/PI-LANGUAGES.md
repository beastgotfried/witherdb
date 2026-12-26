# Pi: three language checks on SWE-Milestone source trees

These are integration checks, **not official task scores**. They use the initial source revisions for three independent tasks.
The [SWE-Milestone v1.0.2 data](https://huggingface.co/datasets/DeepCommit-ai/SWE-Milestone-data/tree/3500478e740d42583277c2658aa7729eb36e10f4) defines the tasks and their dependencies.
Each selected task has no active prerequisite in its repository. No agent received a reference patch or hidden tests.

| Task | Language | Upstream base | Source files with syntax facts / tracked files of that language |
| --- | --- | --- | ---: |
| [M008 · REST file server](https://huggingface.co/datasets/DeepCommit-ai/SWE-Milestone-data/blob/3500478e740d42583277c2658aa7729eb36e10f4/zeromicro_go-zero_v1.6.0_v1.9.3/srs/M008/SRS.md) | Go | [zeromicro/go-zero v1.6.0](https://github.com/zeromicro/go-zero/tree/07e3e14c0e2e9c5c5decff8a235404e1cb9b4cef) | 925 / 934 |
| [M06 · Array API metrics and preprocessing](https://huggingface.co/datasets/DeepCommit-ai/SWE-Milestone-data/blob/3500478e740d42583277c2658aa7729eb36e10f4/scikit-learn_scikit-learn_1.5.2_1.6.0/srs/M06/SRS.md) | Python | [scikit-learn/scikit-learn 1.5.2](https://github.com/scikit-learn/scikit-learn/tree/156ef141f3b270edb06c8ae9af37c55253c0aabe) | 938 / 938 |
| [milestone_seed_7ff1fd2_1 · Room List Store V3 filters](https://huggingface.co/datasets/DeepCommit-ai/SWE-Milestone-data/blob/3500478e740d42583277c2658aa7729eb36e10f4/element-hq_element-web_v1.11.95_v1.11.97/srs/milestone_seed_7ff1fd2_1/SRS.md) | TypeScript / TSX | [element-hq/element-web v1.11.95](https://github.com/element-hq/element-web/tree/324dd5a858a80af89a84a74b2fe4ed1d4dd5c132) | 2,057 / 2,057 |

## Source index

The check compared tracked paths with PostgreSQL facts for the same worktree. It excluded nine generated Go files by policy.
The source totals do not include other languages, documentation, assets or the contents of dependency directories.
For example, scikit-learn also contains Cython files. The index does not parse Cython.
A second sync with no edits parsed zero new files in each checkout.

| Source position (byte column 10) | Enclosing declaration |
| --- | --- |
| `rest/server.go:47` | `NewServer` |
| `sklearn/metrics/_regression.py:1318` | `mean_tweedie_deviance` |
| `src/components/views/avatars/RoomAvatar.tsx:39` | `idNameForRoom` |

All three queries reported `partial AST` because some imports were external.
In each repository, a private branch had two memories with the same search term but different symbols.
An MCP `wither_query` at the source position returned only the matching memory. The parent branch returned neither.
The index history retained the previous content state after another scan.

## Native enforcement

Use disposable clones and an isolated PostgreSQL database. Never introduce test failures into a working checkout.
The check used native Pi 1.10.0 Bash with a generated extension, two local SDK sessions per worktree and synthetic offline model responses.
No hosted model calls occurred. Node's child process diagnostics counted actual Bash starts.
The observer also checked Pi result callbacks, model feedback, PostgreSQL decisions and receipt IDs.

| Worktree | Exact command | Initial exit | Unchanged retries blocked | Exit after restoration |
| --- | --- | ---: | ---: | ---: |
| zeromicro/go-zero | `gofmt -l rest/server.go` | 2 | 2 / 2 | 0 |
| scikit-learn/scikit-learn | `python3 -I -S -B -m py_compile sklearn/metrics/_regression.py` | 1 | 2 / 2 | 0 |
| element-hq/element-web | `tsc --noEmit src/stores/room-list-v3/skip-list/utils.ts` | 2 | 2 / 2 | 0 |

1. Start with a clean clone at the linked base commit. Register the checkout and run `witherdb index sync`.
2. Introduce a temporary syntax error in the Go or Python target. For TypeScript, assign a string literal to a number.
3. Issue the command once. Confirm the compiler failure and the paired receipt.
4. Repeat the command from the original session. Repeat it from a second session with the same environment.
5. Check that both denials cite the original receipt. Neither retry may start Bash.
6. Restore the original bytes without a commit. Confirm that the same command starts Bash and returns zero.
7. Check the paired success in PostgreSQL. Dispose of both sessions and verify that the checkout stays clean.

The final pass produced six shell starts and six denials. It left no live leases. The test did not run the benchmark workloads.
A prior pass exposed an unpaired Python success after bytecode creation. Another pass reached the TypeScript snapshot deadline and permitted execution.
The final checks cover both the bytecode output rule and the larger bounded scan budget. A timeout still permits execution.

## Limits

The upstream test commands include Go JSON output through a shell pipeline, parallel pytest with plugins, and Yarn/Jest with report files.
The gate does not veto those general workflows from an exit code alone. They can depend on scripts, parallel state or external inputs.
The Go checkout had no prepared module cache. A pre-hook probe for `go build ./...` returned no complete state.
The Go check above tests local syntax, not the full module build. The TypeScript check tests one file, not the complete app.
These checks do not measure autonomous diversion, official test success, regression rate or cost.

The [native regression test](../cmd/witherdb/testdata/pi_compilers.mjs) uses small independent fixtures.
It also covers a Go build with an undefined symbol, a Go test build failure and a TypeScript external-input repair.
See [setup and limits](../integrations/HOSTS.md#native-pi-1100-retry-checks-schema-18) and [parser setup](SEARCH.md#parser-setup).
