package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

const visibleCTE = `WITH RECURSIVE lineage AS (
 SELECT name,parent,$3::bigint AS cutoff,0 AS depth FROM branches WHERE project_id=$1 AND name=$2
 UNION ALL
 SELECT b.name,b.parent,LEAST(l.cutoff,c.fork_seq),l.depth+1
 FROM lineage l JOIN branches c ON c.project_id=$1 AND c.name=l.name
 JOIN branches b ON b.project_id=$1 AND b.name=l.parent
), visible AS MATERIALIZED (
 SELECT DISTINCT ON (v.memory_key) v.seq,v.memory_key,v.document_length
 FROM lineage l JOIN memory_versions v ON v.project_id=$1 AND v.branch=l.name AND v.seq<=l.cutoff
 ORDER BY v.memory_key,l.depth,v.seq DESC
) `

const memoryColumns = `m.id,v.memory_key,v.kind,v.text,v.verified,v.files,v.symbols,v.seq,v.branch,v.source`

func scanMemory(row scanner) (Memory, error) {
	var m Memory
	var files, symbols []byte
	if err := row.Scan(&m.ID, &m.Key, &m.Kind, &m.Text, &m.Verified, &files, &symbols, &m.Seq, &m.Branch, &m.Source); err != nil {
		return Memory{}, err
	}
	// Old memory versions can predate the privacy filter.
	m.Text = privacy.Mask(m.Text)
	if err := json.Unmarshal(files, &m.Files); err != nil {
		return Memory{}, err
	}
	if err := json.Unmarshal(symbols, &m.Symbols); err != nil {
		return Memory{}, err
	}
	return m, nil
}

func collectMemories(rows *sql.Rows) ([]Memory, error) {
	defer rows.Close()
	memories := make([]Memory, 0)
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		memories = append(memories, m)
	}
	return memories, rows.Err()
}

func visibleMemories(ctx context.Context, tx *sql.Tx, project, branch string, cutoff int64, key string) ([]Memory, error) {
	query := visibleCTE + `SELECT ` + memoryColumns + ` FROM visible x JOIN memory_versions v ON v.project_id=$1 AND v.seq=x.seq
 JOIN memories m ON m.project_id=v.project_id AND m.memory_key=v.memory_key`
	args := []any{project, branch, cutoff}
	if key != "" {
		query = strings.Replace(query, "v.seq<=l.cutoff", "v.seq<=l.cutoff AND v.memory_key=$4", 1)
		args = append(args, key)
	}
	query += ` ORDER BY m.id`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return collectMemories(rows)
}

func readSnapshot(ctx context.Context, tx *sql.Tx, project, branch string, asOf int64) (int64, error) {
	if err := identity("project", project); err != nil {
		return 0, err
	}
	var head int64
	if err := tx.QueryRowContext(ctx, `SELECT seq FROM projects WHERE id=$1`, project).Scan(&head); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrProjectNotFound
		}
		return 0, err
	}
	b, err := getBranch(ctx, tx, project, branch)
	if err != nil {
		return 0, err
	}
	if b.State == "DROPPED" || b.State == "CANCELLED" {
		return 0, ErrBranchState
	}
	if asOf < 0 || asOf > head {
		return 0, ErrSnapshot
	}
	if asOf == 0 {
		asOf = head
	}
	if asOf < b.ForkSeq {
		return 0, ErrSnapshot
	}
	return asOf, nil
}

func (s Store) Visible(ctx context.Context, project, branch string, asOf int64) ([]Memory, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	cutoff, err := readSnapshot(ctx, tx, project, branch, asOf)
	if err != nil {
		return nil, err
	}
	memories, err := visibleMemories(ctx, tx, project, branch, cutoff, "")
	if err != nil {
		return nil, err
	}
	return memories, tx.Commit()
}

func (s Store) Lookup(ctx context.Context, project, branch, key string) (Memory, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Memory{}, err
	}
	defer func() { _ = tx.Rollback() }()
	m, err := s.LookupTx(ctx, tx, project, branch, key)
	if err != nil {
		return Memory{}, err
	}
	return m, tx.Commit()
}

func (s Store) LookupTx(ctx context.Context, tx *sql.Tx, project, branch, key string) (Memory, error) {
	if err := identity("memory key", key); err != nil {
		return Memory{}, err
	}
	cutoff, err := readSnapshot(ctx, tx, project, branch, 0)
	if err != nil {
		return Memory{}, err
	}
	memories, err := visibleMemories(ctx, tx, project, branch, cutoff, key)
	if err != nil {
		return Memory{}, err
	}
	if len(memories) == 0 {
		return Memory{}, sql.ErrNoRows
	}
	return memories[0], nil
}

func (s Store) Candidates(ctx context.Context, project, branch string, asOf int64, terms, files, symbols []string, limit int) (Candidates, error) {
	result := Candidates{Documents: make([]Memory, 0), DF: make(map[string]int)}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Candidates{}, err
	}
	defer func() { _ = tx.Rollback() }()
	cutoff, err := readSnapshot(ctx, tx, project, branch, asOf)
	if err != nil {
		return Candidates{}, err
	}
	if err = tx.QueryRowContext(ctx, visibleCTE+`SELECT COUNT(*),COALESCE(SUM(document_length),0) FROM visible`, project, branch, cutoff).Scan(&result.N, &result.TotalLength); err != nil {
		return Candidates{}, err
	}
	for _, term := range terms {
		result.DF[term] = 0
	}
	if len(terms) == 0 {
		return result, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, visibleCTE+`SELECT p.term,COUNT(*) FROM memory_postings p JOIN visible x ON x.seq=p.seq
 WHERE p.project_id=$1 AND p.term=ANY($4::text[]) GROUP BY p.term`, project, branch, cutoff, terms)
	if err != nil {
		return Candidates{}, err
	}
	for rows.Next() {
		var term string
		var count int
		if err = rows.Scan(&term, &count); err != nil {
			rows.Close()
			return Candidates{}, err
		}
		result.DF[term] = count
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return Candidates{}, err
	}
	if err = rows.Close(); err != nil {
		return Candidates{}, err
	}
	if limit <= 0 {
		return result, tx.Commit()
	}
	query := visibleCTE + `, matching AS MATERIALIZED (
 SELECT DISTINCT x.seq FROM memory_postings p JOIN visible x ON x.seq=p.seq
 WHERE p.project_id=$1 AND p.term=ANY($4::text[])
 AND (NOT $5::boolean OR
  EXISTS(SELECT 1 FROM memory_files f WHERE f.project_id=$1 AND f.seq=x.seq AND f.path=ANY($6::text[])) OR
  EXISTS(SELECT 1 FROM memory_symbols s WHERE s.project_id=$1 AND s.seq=x.seq AND s.symbol=ANY($7::text[])))
 ), selected AS MATERIALIZED (
 SELECT x.seq,m.id FROM matching x JOIN memory_versions v ON v.project_id=$1 AND v.seq=x.seq
 JOIN memories m ON m.project_id=$1 AND m.memory_key=v.memory_key ORDER BY m.id LIMIT $8
 ) SELECT ` + memoryColumns + ` FROM selected x JOIN memory_versions v ON v.project_id=$1 AND v.seq=x.seq
 JOIN memories m ON m.project_id=$1 AND m.memory_key=v.memory_key ORDER BY m.id`
	extra := int64(limit)
	if extra < 9223372036854775807 {
		extra++
	}
	rows, err = tx.QueryContext(ctx, query, project, branch, cutoff, terms, len(files) > 0 || len(symbols) > 0, files, symbols, extra)
	if err != nil {
		return Candidates{}, err
	}
	result.Documents, err = collectMemories(rows)
	if err != nil {
		return Candidates{}, err
	}
	if len(result.Documents) > limit {
		result.Partial = true
		result.Documents = result.Documents[:limit]
	}
	return result, tx.Commit()
}
