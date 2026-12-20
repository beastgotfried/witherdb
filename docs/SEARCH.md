# Code scope and BM25

**Design contract, not a feature announcement.** `internal/search` implements the tokenizer and in-memory BM25 scorer. The worktree index and the database query path remain future work.

## What the two indexes answer

- **Code index:** Which declaration contains this edit in this worktree?
- **Memory index:** Which visible records match the query terms?

The agent host supplies the task identity and optional code location. It does not need to supply an AST or a memory schema.
The local daemon reads the actual checkout. The Go service enforces branch visibility and ranks memory records. PostgreSQL owns durable records and their index data.

## Example: two agents edit the same repository

Both worktrees start with `auth/token.go` at hash H1. The file declares `RefreshToken`.
The parent already has a verified record for that function. Its text is `RefreshToken failed: expired_token`.

1. Agent A asks about `RefreshToken expired_token` at a source position inside the function.
2. The daemon maps the source position to the declaration at H1.
3. The service selects records that A can read. A private note from agent B cannot enter the result.
4. BM25 ranks the parent record above a record that only mentions `token`.
5. Agent B changes the file to H2. Only B loses the H1 scope for that file.
6. The daemon compares the receipt dependencies with B's worktree, even before the H2 parser job finishes.

A receipt for H1 cannot block the action at H2. That change does not expire the receipt for A.
A later merge can share verified evidence. A shared file hash never grants access to private notes.

## Code index: source files to facts

The first parser uses Go's `go/parser`, `go/ast`, and `go/token`. Keep the parser tree only for extraction.
Store declaration names, kinds, source ranges, and import paths. Use repository-relative paths and one-based source positions with byte columns.
Resolve an edit to the smallest enclosing declaration. Leave ambiguous targets unresolved.
A parser alone does not prove which function a call invokes. Do not invent call edges from equal names.

- **Base:** Enumerate tracked source files at the base commit in the background. Skip vendor, generated, and build paths by default.
- **Overlay:** Map changed or new paths to current content hashes. A deletion masks the base path. A rename masks the old path and adds the new path.
- **Reuse:** Key immutable syntax facts by repository, language, parser version, and SHA-256 of the file bytes. Resolve package and import links separately per worktree.
- **Update:** Coalesce hook and watcher events by worktree and path. Reconcile after checkout or rebase. Include uncommitted changes.
- **Race:** Publish a result only if the worktree generation and the path hash still match the job. Discard obsolete results.
- **Fallback:** For unsupported languages, incomplete parses, or stale facts, use known paths and text. Report partial scope. Never wait for a full parse before a tool call.

## Memory index: records to terms

Index one document per searchable memory version or failure receipt. Do not index repository contents, every hook event, or full tool output.
Use bounded, redacted text plus relevant paths, qualified symbols, command names, and error codes. Preserve exact paths and qualified names as structural keys.

Use the same tokenizer for documents and queries. It splits punctuation, underscores, and lower-to-upper transitions. It lowercases tokens and retains compound identifiers.

```text
RefreshToken   → refreshtoken  refresh  token
expired_token  → expired_token  expired  token
TS2345         → ts2345
auth/token.go  → auth  token  go
```

Store document length and term frequencies with the document version in one transaction. Rebuild derived data from retained records when the tokenizer changes.
A source edit changes the worktree view. It does not rewrite historical memory text or reindex every memory.

## Query contract

1. Authorize the repository, workflow, branch, and worktree. Reject unknown scope identities.
2. Pin one memory snapshot. Resolve ancestor cutoffs, replacements, and deletions before search. Exclude private sibling records, including from term statistics.
3. Apply explicit path and symbol filters. For inferred scope, use the current declaration, file, and resolved direct imports. Do not traverse further.
4. If inferred scope is incomplete, use lexical search within the authorized view. Never relax an explicit filter or a visibility rule.
5. Use the distinct query terms to retrieve matching postings. Empty token sets return no results. A token match requires no model call.
6. Compute BM25 in Go. Check trust and current worktree hashes before the final top-k cutoff. Skip expired evidence and label secondary drift as informational.
7. Return record IDs, evidence, matched terms, score, scope source, and freshness. Report partial results if the candidate or time budget expires.

Use the visible document set before optional code filters for corpus statistics. Use `k1 = 1.2` and `b = 0.75` for the first version.

```text
N     = visible document count
avgdl = mean visible document length in tokens
df    = number of visible documents with this term
tf    = term frequency in this document
dl    = document length in tokens

idf   = ln(1 + (N - df + 0.5) / (df + 0.5))
score = sum over distinct query terms of
        idf * tf * (k1 + 1) / (tf + k1 * (1 - b + b * dl / avgdl))
```

Return no matches for an empty corpus or zero average length. Sort by descending score, then ascending stable record ID.
Do not treat the score as a probability or a measure of trust.

## Separate search from enforcement

Context requests use search. An exact pre-tool check uses the action fingerprint and a visible, active receipt.
A receipt requires all dependency hashes to match and no valid override before a hard block. Neither AST scope nor a BM25 score authorizes a block.
On a witherDB timeout or error, the adapter lets the host continue under its own permissions. The adapter reports `GATE_UNAVAILABLE` when possible.

## Acceptance checks

- A private sibling document cannot change visible scores or results.
- A stale parse cannot reintroduce a deleted or renamed symbol.
- A failed parse still permits text search within explicit paths.
- A primary dependency change suppresses an old receipt only in the affected worktree.
- A new document replaces its old postings. A repeated query term contributes once.
- A high lexical score alone never stops a tool call.
