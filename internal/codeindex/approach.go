package codeindex

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

const maxApproachFiles = 4096
const maxApproachBytes = 2 << 20

func approachSignal(s string) bool {
	switch s {
	case "middleware", "fetch", "xhr", "http-server", "rename", "file-write", "file-copy", "file-link", "file-sync", "file-remove", "file-read", "mkdir", "json-parse":
		return true
	}
	return false
}

func implementation(name string) bool {
	if language(name) != "typescript" || strings.HasSuffix(name, ".d.ts") || strings.HasSuffix(name, ".d.tsx") {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(name), "/") {
		switch part {
		case "test", "tests", "__tests__", "__mocks__", "fixtures", "testdata":
			return false
		}
	}
	stem := strings.TrimSuffix(strings.ToLower(path.Base(name)), path.Ext(name))
	return !strings.HasSuffix(stem, ".test") && !strings.HasSuffix(stem, ".spec") && !strings.HasSuffix(stem, "_test")
}

func gitCommit(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Approach reads only facts published by Sync for this project, canonical root,
// and exact current generation. It does not scan or parse source. The base is a
// Git commit, and signals describe changed TS/TSX implementation files minus all
// signals already present in the committed starter implementation. Presence is
// conservative: adding another call of a starter kind does not add that signal.
// Missing, partial, stale or oversized evidence returns ("", nil, nil). Invalid
// arguments, filesystem identity errors and database failures return an error.
func Approach(ctx context.Context, db *sql.DB, project, root string, generation int64) (base string, signals []string, err error) {
	if err = validate(project, db); err != nil {
		return "", nil, err
	}
	if generation < 1 {
		return "", nil, nil
	}
	canonical, err := canonicalRoot(root)
	if err != nil {
		return "", nil, err
	}
	p := newParsers(canonical)
	if p.tsID == "unavailable" {
		return "", nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	rootID := privacy.PathID(canonical)
	var snapshot int64
	var repository, revisionBase string
	var partial bool
	// Holding the worktree row prevents a concurrent Sync from replacing this
	// generation while its facts are being read. Shared snapshots and fact rows
	// are read together in one subsequent statement.
	err = tx.QueryRowContext(ctx, `SELECT s.id,s.commit_hash,w.repository,
 COALESCE((SELECT r.partial FROM code_revisions r WHERE r.project=w.project AND r.root=w.root ORDER BY generation DESC LIMIT 1),true),
 COALESCE((SELECT r.base_commit FROM code_revisions r WHERE r.project=w.project AND r.root=w.root ORDER BY generation DESC LIMIT 1),'')
 FROM code_worktrees w JOIN code_snapshots s ON s.id=w.snapshot_id AND s.project=w.project AND s.repository=w.repository
 WHERE w.project=$1 AND w.root=$2 AND w.generation=$3 FOR SHARE OF w`, project, rootID, generation).Scan(&snapshot, &base, &repository, &partial, &revisionBase)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if partial || !gitCommit(base) || revisionBase != base {
		return "", nil, nil
	}
	// Cached base facts omit oversized files. Check the immutable tree only
	// when a swarm asks for signals, not on unrelated warm index scans.
	listing, err := git(ctx, canonical, "ls-tree", "-r", "-z", "-l", base)
	if err != nil {
		return "", nil, err
	}
	for _, entry := range strings.Split(string(listing), "\x00") {
		if entry == "" {
			continue
		}
		header, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 4 {
			return "", nil, nil
		}
		if !implementation(name) || ignored(name) {
			continue
		}
		if size, err := strconv.Atoi(fields[3]); err != nil || size > maxFileBytes {
			return "", nil, nil
		}
	}
	// Project just the small syntax vocabulary, never declarations or source.
	// The extra row makes truncation detectable rather than returning a subset.
	rows, err := tx.QueryContext(ctx, `SELECT p.path,p.current,p.changed,f.language,f.parser_version,
 CASE WHEN octet_length(COALESCE(f.facts->'signals','[]'::jsonb)::text)<=2048
 THEN jsonb_build_object('signals',COALESCE(f.facts->'signals','[]'::jsonb),'partial',COALESCE(f.facts->'partial','true'::jsonb),'unavailable',COALESCE(f.facts->'unavailable','false'::jsonb)) ELSE '{}'::jsonb END
 FROM (
 SELECT path,fact_id,false AS current,false AS changed FROM code_base_files WHERE snapshot_id=$3
 UNION ALL
 SELECT path,fact_id,true,overlay FROM code_files WHERE project=$1 AND root=$2 AND NOT deleted
 ) p LEFT JOIN code_facts f ON f.id=p.fact_id AND f.project=$1 AND f.repository=$4
 WHERE p.path LIKE '%.ts' OR p.path LIKE '%.tsx' LIMIT $5`, project, rootID, snapshot, repository, maxApproachFiles+1)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	starter, current := map[string]bool{}, map[string]bool{}
	count, size := 0, 0
	for rows.Next() {
		count++
		var name string
		var lang, version sql.NullString
		var isCurrent, changed bool
		var data []byte
		if err = rows.Scan(&name, &isCurrent, &changed, &lang, &version, &data); err != nil {
			return "", nil, err
		}
		size += len(name) + len(data)
		if count > maxApproachFiles || size > maxApproachBytes || len(name) > 4096 || !validPath(name) || ignored(name) {
			return "", nil, nil
		}
		if !implementation(name) {
			continue
		}
		var f struct {
			Signals     []string `json:"signals"`
			Partial     *bool    `json:"partial"`
			Unavailable bool     `json:"unavailable"`
		}
		if lang.String != "typescript" || version.String != p.version(name) || json.Unmarshal(data, &f) != nil || f.Partial == nil || *f.Partial || f.Unavailable || len(f.Signals) > 13 {
			return "", nil, nil
		}
		for _, signal := range f.Signals {
			if !approachSignal(signal) {
				return "", nil, nil
			}
			if !isCurrent {
				starter[signal] = true
			} else if changed {
				current[signal] = true
			}
		}
	}
	if err = rows.Err(); err != nil {
		return "", nil, err
	}
	for signal := range current {
		if !starter[signal] {
			signals = append(signals, signal)
		}
	}
	sort.Strings(signals)
	return base, signals, nil
}
