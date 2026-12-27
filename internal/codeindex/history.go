package codeindex

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

const maxChanges = 64

type Change struct {
	PathID string `json:"path_id"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

type Revision struct {
	Generation int64     `json:"generation"`
	ObservedAt time.Time `json:"observed_at"`
	BaseCommit string    `json:"base_commit,omitempty"`
	Partial    bool      `json:"partial"`
	Added      int       `json:"added"`
	Modified   int       `json:"modified"`
	Removed    int       `json:"removed"`
	Changes    []Change  `json:"changes"`
	Truncated  bool      `json:"truncated"`
}

// Compare content, not fact IDs: parser upgrades and commits of existing
// overlay bytes do not represent edits. History must survive fact GC.
func publishRevision(ctx context.Context, tx *sql.Tx, project, root, commit string, report Report, old, next map[string]fileRef) error {
	var names []string
	var added, modified, removed int
	for name, after := range next {
		before := old[name]
		if after.hash == "" || before.hash == after.hash {
			continue
		}
		names = append(names, name)
		if before.hash == "" {
			added++
		} else {
			modified++
		}
	}
	for name, before := range old {
		if before.hash != "" && next[name].hash == "" {
			removed++
			names = append(names, name)
		}
	}
	if len(names) == 0 && report.Generation != 1 {
		var previousPartial bool
		var previousBase string
		err := tx.QueryRowContext(ctx, `SELECT partial,base_commit FROM code_revisions WHERE project=$1 AND root=$2 ORDER BY generation DESC LIMIT 1`, project, root).Scan(&previousPartial, &previousBase)
		if err == nil && previousPartial == report.Partial && previousBase == commit {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	sort.Strings(names)
	names = names[:min(len(names), maxChanges)]
	changes := make([]Change, 0, len(names))
	for _, name := range names {
		changes = append(changes, Change{PathID: privacy.PathID(name), Before: old[name].hash, After: next[name].hash})
	}
	data, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO code_revisions(project,root,generation,base_commit,partial,added,modified,removed,changes)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, project, root, report.Generation, commit, report.Partial, added, modified, removed, data); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM code_revisions WHERE project=$1 AND root=$2 AND generation <=
 (SELECT generation FROM code_revisions WHERE project=$1 AND root=$2 ORDER BY generation DESC OFFSET 100 LIMIT 1)`, project, root)
	return err
}

func History(ctx context.Context, db *sql.DB, project, root string, limit int) ([]Revision, error) {
	if err := validate(project, db); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("index history limit must be between 1 and 100")
	}
	canonical, err := canonicalRoot(root)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT generation,observed_at,base_commit,partial,added,modified,removed,changes
 FROM code_revisions WHERE project=$1 AND root=$2 ORDER BY generation DESC LIMIT $3`, project, privacy.PathID(canonical), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	revisions := []Revision{}
	for rows.Next() {
		var r Revision
		var changes []byte
		if err := rows.Scan(&r.Generation, &r.ObservedAt, &r.BaseCommit, &r.Partial, &r.Added, &r.Modified, &r.Removed, &changes); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(changes, &r.Changes); err != nil {
			return nil, err
		}
		r.Truncated = r.Added+r.Modified+r.Removed > len(r.Changes)
		revisions = append(revisions, r)
	}
	return revisions, rows.Err()
}
