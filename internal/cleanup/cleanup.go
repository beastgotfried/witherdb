// Package cleanup performs bounded retention in a dedicated witherDB database.
package cleanup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/beastgotfried/witherdb/internal/codeindex"
	"github.com/jackc/pgx/v5"
)

const lockID int64 = 78239164120829333

// Report counts proposed changes for dry runs and committed changes for apply.
// AST collection commits separately; Applied remains true if that phase fails.
type Report struct {
	Applied         bool  `json:"applied"`
	Busy            bool  `json:"busy"`
	Partitions      int64 `json:"partitions"`
	Events          int64 `json:"events"`
	ProtectedEvents int64 `json:"protected_events"`
	Actions         int64 `json:"actions"`
	Versions        int64 `json:"versions"`
	Facts           int64 `json:"facts"`
}

const protected = `(e.retention='protected'
 OR EXISTS(SELECT 1 FROM memory_versions v WHERE v.project_id=e.project_id AND v.source=e.event_id)
 OR EXISTS(SELECT 1 FROM action_attempts a WHERE a.project_id=e.project_id AND a.event_id=e.event_id)
 OR EXISTS(SELECT 1 FROM agent_sessions s WHERE s.project_id=e.project_id AND s.host=e.host
 AND s.session_id=e.session_id AND s.worktree_path=e.worktree_path AND s.ended_at IS NULL))`

const versions = `SELECT v.project_id,v.seq FROM memory_versions v
 JOIN branches b ON b.project_id=v.project_id AND b.name=v.branch
 WHERE b.state='DROPPED' AND b.closed_at<$1 AND v.created_at<$1 AND NOT v.verified
 AND NOT EXISTS(SELECT 1 FROM branches c WHERE c.project_id=b.project_id AND c.parent=b.name)
 AND NOT EXISTS(SELECT 1 FROM agent_sessions s WHERE s.project_id=b.project_id AND s.branch=b.name AND s.ended_at IS NULL)
 ORDER BY v.project_id,v.seq LIMIT $2 FOR UPDATE OF v SKIP LOCKED`

const actions = `SELECT a.project_id,a.event_id FROM action_attempts a WHERE a.occurred_at<$1
 AND NOT EXISTS(SELECT 1 FROM failure_receipts f WHERE f.project_id=a.project_id AND f.event_id=a.event_id)
 AND NOT EXISTS(SELECT 1 FROM verification_events v WHERE v.project_id=a.project_id AND v.event_id=a.event_id)
 AND NOT EXISTS(SELECT 1 FROM memory_versions v WHERE v.project_id=a.project_id AND v.source=a.event_id)
 AND NOT EXISTS(SELECT 1 FROM protected_events p WHERE p.project_id=a.project_id AND p.event_id=a.event_id)
 AND NOT EXISTS(SELECT 1 FROM event_log e WHERE e.project_id=a.project_id AND e.event_id=a.event_id AND e.retention='protected')
 AND NOT EXISTS(SELECT 1 FROM agent_sessions s WHERE s.project_id=a.project_id AND s.branch=a.branch AND s.ended_at IS NULL)
 ORDER BY a.occurred_at,a.project_id,a.event_id LIMIT $2 FOR UPDATE OF a SKIP LOCKED`

// Run preserves referenced events before removing whole UTC partitions. Dry runs roll back.
func Run(ctx context.Context, db *sql.DB, before time.Time, limit int, apply bool) (Report, error) {
	var report Report
	if db == nil || before.IsZero() || before.After(time.Now()) || limit < 1 || limit > 10000 {
		return report, errors.New("cleanup: database, past cutoff and limit between 1 and 10000 required")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout='250ms'; SET LOCAL statement_timeout='5s'; SET LOCAL TIME ZONE 'UTC'`); err != nil {
		return report, err
	}
	var acquired bool
	if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, lockID).Scan(&acquired); err != nil {
		return report, err
	}
	if !acquired {
		report.Busy = true
		return report, nil
	}
	// Coordinate late references with application writers without locking out unrelated reads.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(78239164120829334)`); err != nil {
		return report, err
	}
	if apply {
		if _, err = tx.ExecContext(ctx, `SELECT wither_partitions((now() AT TIME ZONE 'UTC')::date)`); err != nil {
			return report, err
		}
	}
	if err = tx.QueryRowContext(ctx, `WITH removed AS (DELETE FROM action_attempts WHERE (project_id,event_id) IN (`+actions+`) RETURNING 1) SELECT count(*) FROM removed`, before, limit).Scan(&report.Actions); err != nil {
		return Report{}, err
	}
	parts, err := retired(ctx, tx, before, limit)
	if err != nil {
		return report, err
	}
	for _, p := range parts {
		if _, err = tx.ExecContext(ctx, `LOCK TABLE `+pgx.Identifier{p.schema, p.name}.Sanitize()+` IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return Report{}, err
		}
		var count, copies int64
		if err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE `+protected+` AND NOT EXISTS(SELECT 1 FROM protected_events p WHERE p.project_id=e.project_id AND p.event_id=e.event_id)) FROM event_log e WHERE tableoid=$1::oid`, p.oid).Scan(&count, &copies); err != nil {
			return Report{}, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO protected_events SELECT e.* FROM event_log e WHERE tableoid=$1::oid AND `+protected+` ON CONFLICT(project_id,event_id) DO NOTHING`, p.oid); err != nil {
			return Report{}, err
		}
		var conflict bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM event_log e JOIN protected_events p USING(project_id,event_id) WHERE e.tableoid=$1::oid AND `+protected+` AND to_jsonb(e)<>to_jsonb(p))`, p.oid).Scan(&conflict); err != nil {
			return Report{}, err
		}
		if conflict {
			return Report{}, errors.New("cleanup: conflicting protected evidence; partition retained")
		}
		if apply {
			if _, err = tx.ExecContext(ctx, `DROP TABLE `+pgx.Identifier{p.schema, p.name}.Sanitize()); err != nil {
				return Report{}, err
			}
		}
		report.Partitions++
		report.Events += count
		report.ProtectedEvents += copies
	}
	query := `WITH removed AS (DELETE FROM memory_versions WHERE (project_id,seq) IN (` + versions + `) RETURNING 1) SELECT count(*) FROM removed`
	if err = tx.QueryRowContext(ctx, query, before, limit).Scan(&report.Versions); err != nil {
		return Report{}, err
	}
	// GC first removes unreferenced snapshots, making their facts collectible.
	if !apply {
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT f.id FROM code_facts f WHERE f.created_at<$1
 AND NOT EXISTS(SELECT 1 FROM code_files p WHERE p.fact_id=f.id)
 AND NOT EXISTS(SELECT 1 FROM code_base_files b WHERE b.fact_id=f.id AND NOT (b.snapshot_id IN
 (SELECT s.id FROM code_snapshots s WHERE s.created_at<$1 AND NOT EXISTS(SELECT 1 FROM code_worktrees w WHERE w.snapshot_id=s.id) ORDER BY s.id LIMIT $2)))
 ORDER BY f.id LIMIT $2) candidates`, before, limit).Scan(&report.Facts); err != nil {
			return Report{}, err
		}
		return report, nil
	}
	if err = tx.Commit(); err != nil {
		return Report{}, err
	}
	report.Applied = true
	gcCtx, gcCancel := context.WithTimeout(ctx, 5*time.Second)
	defer gcCancel()
	report.Facts, err = codeindex.GC(gcCtx, db, before, limit)
	if err != nil {
		return report, fmt.Errorf("cleanup committed; AST collection failed: %w", err)
	}
	return report, nil
}

type partition struct {
	oid          int64
	schema, name string
}

var partitionName = regexp.MustCompile(`^event_log_[0-9]{8}$`)

func retired(ctx context.Context, tx *sql.Tx, before time.Time, limit int) ([]partition, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.oid,n.nspname,c.relname,pg_get_expr(c.relpartbound,c.oid)
 FROM pg_inherits i JOIN pg_class c ON c.oid=i.inhrelid JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE i.inhparent='event_log'::regclass ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []partition
	today := time.Now().UTC().Truncate(24 * time.Hour)
	for rows.Next() {
		var p partition
		var bound string
		if err = rows.Scan(&p.oid, &p.schema, &p.name, &bound); err != nil {
			return nil, err
		}
		if !partitionName.MatchString(p.name) {
			continue
		}
		day, err := time.Parse("20060102", p.name[len("event_log_"):])
		if err != nil {
			continue
		}
		end := day.AddDate(0, 0, 1)
		expected := fmt.Sprintf("FOR VALUES FROM ('%s 00:00:00+00') TO ('%s 00:00:00+00')", day.Format("2006-01-02"), end.Format("2006-01-02"))
		if bound != expected || end.After(before) || end.After(today) || len(out) >= limit {
			continue
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
