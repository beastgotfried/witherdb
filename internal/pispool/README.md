# Pi observation spool

`Enqueue(ctx, runtimeDir, Record)` and `Drain(ctx, runtimeDir, limit, deliver)`
operate only in `runtimeDir/pi-spool`. This package has no host, daemon, or
database integration. Callers provide normalized Pi POST/FAILURE observations
and replay them using an idempotent database operation keyed by EventID.

Records require lowercase 64-hex ProjectID, EventID and Fingerprint,
`path:` plus 64-hex WorktreeID, `run-` plus 32-hex Branch, CMD/EDIT Kind,
and test/build/lint/shell/other Tool. OccurredAt must be nonzero, within years
1970–9999, and is stored in UTC. Optional exit status is -1 through 255.
Summary and Evidence are diagnostic prose, never raw actions, paths, session
IDs or transcripts. The caller must enforce that semantic boundary. The spool
also applies `gate.Redact` to the entire bounded input, masks slash-containing
tokens and labeled session IDs, folds whitespace, and bounds Summary to 256
and Evidence to 512 UTF-8 bytes. Inputs over 16 KiB per diagnostic are rejected.
Regex masking does not establish anonymity for arbitrary prose.

The queue holds at most 256 records, each at most 4096 encoded bytes (1 MiB
maximum record data), plus two empty lock files, a 69-byte cursor and one
temporary publication file of at most 4096 bytes. No retention timer, eviction,
background goroutine or per-event retry loop exists. Enqueue performs bounded
inventory work; full payload validation and corrupt-file cleanup happen on
Drain. Directory scans are capped at 264 entries; unexpected directory flooding
returns ErrFull rather than doing unbounded work. Use a private local filesystem,
not a network share or a directory shared with untrusted writers.

The writer lock waits for at most 200 ms, bounded further by context cancellation.
The separate nonblocking drain lock returns ErrBusy for a second drainer. Database
callbacks run without the writer lock, so hooks can enqueue during replay.
Drain limits callback attempts, clamps limit to 256, and returns the successful
removal count and joined errors. Zero/negative limit does nothing. Its durable
circular cursor advances before delivery, so repeated rejection of one record
does not starve others even with limit 1. Failed deliveries retain the original
payload; only a successfully delivered, unchanged record is removed. Pending
identical EventIDs are idempotent; different normalized payloads return
ErrConflict without replacement. After removal, deduplication belongs to the
database. A process crash after database acknowledgement and before removal can
deliver the same ID again.

Files are created exclusively, flushed, atomically renamed, and the directory
is flushed before success on Darwin/Linux. Locks are OS advisory locks released
on process exit; lock files are never unlinked. Interrupted writes are removed
under the writer lock. Invalid regular event files are discarded with ErrCorrupt
so valid events can continue. Unsafe files are not followed or delivered.
Cursor damage is reported and repaired without stopping unrelated replay.
Cleanup errors may accompany an otherwise successful enqueue or drain; retain
the same EventID if retrying. Callers should report spool errors without exposing
record content and keep the host execution path fail-open.

Runtime/spool directories and files must belong to the current user and grant
no group/other access. Existing unsafe modes are rejected, never repaired.
Darwin/Linux opens use O_NOFOLLOW; linked regular files are rejected. Directory
and file identity checks defend against accidental replacement, but this is not
a security boundary against a hostile process already running as the same user.
The existing runtime directory's ancestors may use OS aliases (for example,
Darwin `/var`); the runtime and spool directories themselves cannot be symlinks.

Windows uses LockFileEx and validates the owner/DACL using the existing x/sys
dependency. A newly created directory must inherit a private ACL; the package
does not edit user ACLs. Go cannot portably flush Windows directory metadata,
so Windows falls back to payload FlushFileBuffers and atomic rename, with
process-crash recovery but weaker power-loss guarantees. Windows is cross-build
checked, not runtime tested here. Other operating systems fail closed with
ErrInvalid rather than using a stale-prone lock-directory fallback.
