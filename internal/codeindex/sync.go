// Package codeindex maintains content-addressed syntax facts and worktree scopes.
package codeindex

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

// Scope contains exact repository-relative files and path-qualified declarations.
type Scope struct {
	Files   []string `json:"files"`
	Symbols []string `json:"symbols"`
	Partial bool     `json:"partial"`
}

// Report counts work in one committed reconciliation. Parsed counts source parses;
// Reused counts fact-cache hits, including facts used by both base and overlay.
type Report struct {
	Files       int   `json:"files"`
	Parsed      int   `json:"parsed"`
	Reused      int   `json:"reused"`
	Facts       int   `json:"facts"`
	Updated     int   `json:"updated"`
	Deleted     int   `json:"deleted"`
	Overlays    int   `json:"overlays"`
	Skipped     int   `json:"skipped"`
	ParseErrors int   `json:"parse_errors"`
	Generation  int64 `json:"generation"`
	Partial     bool  `json:"partial"`
}

const gcLock = "witherdb:codeindex:gc:v1"

func validate(project string, db *sql.DB) error {
	if db == nil {
		return errors.New("code index: database is required")
	}
	if strings.TrimSpace(project) == "" || !utf8.ValidString(project) || strings.ContainsRune(project, 0) || len(project) > 4096 {
		return errors.New("code index: invalid project identity")
	}
	return nil
}

// Sync reconciles the complete worktree in the background. Budget exhaustion or
// a concurrent filesystem change rolls back the publication; callers may retry.
func Sync(ctx context.Context, db *sql.DB, project, root string) (Report, error) {
	var report Report
	if err := validate(project, db); err != nil {
		return report, err
	}
	r, err := discover(ctx, root)
	if err != nil {
		return report, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1, 0))`, gcLock); err != nil {
		return report, err
	}
	// Repository ordering also serializes base creation across linked worktrees.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "witherdb:codeindex:repository:"+digest([]byte(project+"\x00"+r.identity))); err != nil {
		return report, err
	}
	initial, err := discover(ctx, r.root)
	if err != nil {
		return report, err
	}
	if initial.identity != r.identity || initial.commit != r.commit || initial.git != r.git {
		return report, ErrChanged
	}
	rootID := privacy.PathID(r.root)
	cache := factCache{tx: tx, project: project, repository: privacy.PathID(r.identity), ids: map[string]int64{}, report: &report, parsers: newParsers(r.root), prepared: map[string]facts{}}
	snapshot, base, err := baseSnapshot(ctx, r, &cache)
	if err != nil {
		return report, err
	}
	current, skipped, err := scan(ctx, r)
	if err != nil {
		return report, err
	}
	report.Files = len(current)
	report.Skipped = skipped
	report.Partial = skipped > 0
	if err = cache.prepare(ctx, current); err != nil {
		return report, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO code_worktrees(project,root,repository,snapshot_id,generation)
 VALUES($1,$2,$3,$4,1) ON CONFLICT(project,root) DO UPDATE SET repository=EXCLUDED.repository,
 snapshot_id=EXCLUDED.snapshot_id,generation=code_worktrees.generation+1,updated_at=now()`, project, rootID, cache.repository, snapshot); err != nil {
		return report, err
	}
	old, err := loadFiles(ctx, tx, project, rootID)
	if err != nil {
		return report, err
	}
	next := make(map[string]fileRef, len(current)+len(base))
	for name, src := range current {
		id, err := cache.fact(ctx, name, src)
		if err != nil {
			return report, err
		}
		overlay := base[name] != id
		if overlay {
			report.Overlays++
		}
		next[name] = fileRef{id: id, overlay: overlay, hash: src.hash}
	}
	for name := range base {
		if _, ok := next[name]; !ok {
			next[name] = fileRef{deleted: true, overlay: true}
			report.Overlays++
		}
	}
	for name, previous := range old {
		value, exists := next[name]
		if !previous.deleted && (!exists || value.deleted) {
			report.Deleted++
		}
		if !exists {
			if _, err = tx.ExecContext(ctx, `DELETE FROM code_files WHERE project=$1 AND root=$2 AND path=$3`, project, rootID, name); err != nil {
				return report, err
			}
		}
	}
	for name, value := range next {
		if previous, ok := old[name]; ok && previous == value {
			continue
		}
		var factID any
		if !value.deleted {
			factID = value.id
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO code_files(project,root,path,directory,fact_id,overlay,deleted)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(project,root,path) DO UPDATE SET directory=EXCLUDED.directory,
 fact_id=EXCLUDED.fact_id,overlay=EXCLUDED.overlay,deleted=EXCLUDED.deleted`, project, rootID, name, path.Dir(name), factID, value.overlay, value.deleted); err != nil {
			return report, err
		}
		report.Updated++
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM code_files p JOIN code_facts f ON f.id=p.fact_id
 WHERE p.project=$1 AND p.root=$2 AND NOT p.deleted AND f.language IN ('go','python','typescript') AND (f.facts->>'partial')::boolean`, project, rootID).Scan(&report.ParseErrors); err != nil {
		return report, err
	}
	report.Partial = report.Partial || report.ParseErrors > 0
	// Re-enumeration detects additions and removals as well as edited file bytes.
	verified, verifiedSkipped, err := scan(ctx, r)
	if err != nil {
		return report, err
	}
	if len(verified) != len(current) || verifiedSkipped != skipped {
		return report, ErrChanged
	}
	for name, src := range current {
		if other, ok := verified[name]; !ok || other.hash != src.hash {
			return report, ErrChanged
		}
	}
	final, err := discover(ctx, r.root)
	if err != nil {
		return report, err
	}
	if final.identity != r.identity || final.commit != r.commit || final.git != r.git {
		return report, ErrChanged
	}
	if err = tx.QueryRowContext(ctx, `SELECT generation FROM code_worktrees WHERE project=$1 AND root=$2`, project, rootID).Scan(&report.Generation); err != nil {
		return report, err
	}
	if err = publishRevision(ctx, tx, project, rootID, r.commit, report, old, next); err != nil {
		return report, err
	}
	if err = tx.Commit(); err != nil {
		return report, err
	}
	return report, nil
}

type fileRef struct {
	hash             string
	id               int64
	overlay, deleted bool
}

func loadFiles(ctx context.Context, tx *sql.Tx, project, root string) (map[string]fileRef, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.path,COALESCE(p.fact_id,0),p.overlay,p.deleted,COALESCE(f.content_hash,'')
 FROM code_files p LEFT JOIN code_facts f ON p.fact_id=f.id WHERE p.project=$1 AND p.root=$2`, project, root)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]fileRef{}
	for rows.Next() {
		var name string
		var f fileRef
		if err := rows.Scan(&name, &f.id, &f.overlay, &f.deleted, &f.hash); err != nil {
			return nil, err
		}
		out[name] = f
	}
	return out, rows.Err()
}

type factCache struct {
	tx                  *sql.Tx
	project, repository string
	ids                 map[string]int64
	report              *Report
	parsers             *parsers
	prepared            map[string]facts
}

func (c *factCache) prepare(ctx context.Context, sources map[string]source) error {
	groups := map[string][]string{}
	languages := map[string]string{}
	for name, src := range sources {
		lang := language(name)
		if lang != "python" && lang != "typescript" {
			continue
		}
		key := c.parsers.key(name, src.hash)
		if _, ok := c.ids[key]; ok {
			continue
		}
		version := c.parsers.version(name)
		groups[version] = append(groups[version], src.hash)
		languages[version] = lang
	}
	for version, hashes := range groups {
		rows, err := c.tx.QueryContext(ctx, `SELECT id,content_hash FROM code_facts WHERE project=$1 AND repository=$2 AND language=$3 AND parser_version=$4 AND content_hash=ANY($5::text[])`, c.project, c.repository, languages[version], version, hashes)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var hash string
			if err := rows.Scan(&id, &hash); err != nil {
				rows.Close()
				return err
			}
			c.ids[languages[version]+":"+version+":"+hash] = id
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	pending := map[string]source{}
	for name, src := range sources {
		if language(name) != "python" && language(name) != "typescript" {
			continue
		}
		key := c.parsers.key(name, src.hash)
		if _, ok := c.ids[key]; ok {
			continue
		}
		if _, ok := c.prepared[key]; ok {
			continue
		}
		pending[name] = src
	}
	for key, f := range c.parsers.batch(ctx, pending) {
		c.prepared[key] = f
	}
	return ctx.Err()
}

func (c *factCache) fact(ctx context.Context, name string, src source) (int64, error) {
	lang := language(name)
	key := c.parsers.key(name, src.hash)
	version := c.parsers.version(name)
	if id, ok := c.ids[key]; ok {
		c.report.Reused++
		return id, nil
	}
	var id int64
	err := c.tx.QueryRowContext(ctx, `SELECT id FROM code_facts WHERE project=$1 AND repository=$2 AND language=$3 AND parser_version=$4 AND content_hash=$5`, c.project, c.repository, lang, version, src.hash).Scan(&id)
	if err == nil {
		c.ids[key] = id
		c.report.Reused++
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	f, prepared := c.prepared[key]
	if !prepared {
		f = extract(name, src.data)
	}
	if f.Unavailable {
		version += ":retry"
	}
	data, err := json.Marshal(f)
	if err != nil {
		return 0, err
	}
	if lang == "go" || lang == "python" || lang == "typescript" {
		c.report.Parsed++
	}
	if err = c.tx.QueryRowContext(ctx, `INSERT INTO code_facts(project,repository,language,parser_version,content_hash,facts)
 VALUES($1,$2,$3,$4,$5,$6::jsonb) ON CONFLICT(project,repository,language,parser_version,content_hash) DO NOTHING RETURNING id`, c.project, c.repository, lang, version, src.hash, string(data)).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		// Retry fallbacks remain immutable and are never mistaken for usable facts.
		if err = c.tx.QueryRowContext(ctx, `SELECT id FROM code_facts WHERE project=$1 AND repository=$2 AND language=$3 AND parser_version=$4 AND content_hash=$5`, c.project, c.repository, lang, version, src.hash).Scan(&id); err != nil {
			return 0, err
		}
		c.report.Reused++
	} else if err != nil {
		return 0, err
	} else {
		c.report.Facts++
	}
	c.ids[key] = id
	return id, nil
}

func baseSnapshot(ctx context.Context, r repository, c *factCache) (any, map[string]int64, error) {
	base := map[string]int64{}
	if !r.git || r.commit == "" {
		return nil, base, nil
	}
	var id int64
	err := c.tx.QueryRowContext(ctx, `SELECT id FROM code_snapshots WHERE project=$1 AND repository=$2 AND commit_hash=$3`, c.project, c.repository, r.commit).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err = c.tx.QueryRowContext(ctx, `INSERT INTO code_snapshots(project,repository,commit_hash) VALUES($1,$2,$3) RETURNING id`, c.project, c.repository, r.commit).Scan(&id); err != nil {
			return nil, nil, err
		}
	case err != nil:
		return nil, nil, err
	default:
		rows, err := c.tx.QueryContext(ctx, `SELECT b.path,b.fact_id,f.parser_version,f.language FROM code_base_files b JOIN code_facts f ON f.id=b.fact_id WHERE b.snapshot_id=$1`, id)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		stale := false
		for rows.Next() {
			var name, version, lang string
			var factID int64
			if err := rows.Scan(&name, &factID, &version, &lang); err != nil {
				return nil, nil, err
			}
			if version != c.parsers.version(name) || lang != language(name) || ignored(name) {
				stale = true
			}
			base[name] = factID
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		if !stale {
			return id, base, nil
		}
		// The repository lock covers all worktrees that share this derived snapshot.
		if _, err = c.tx.ExecContext(ctx, `DELETE FROM code_base_files WHERE snapshot_id=$1`, id); err != nil {
			return nil, nil, err
		}
		clear(base)
	}
	listing, err := git(ctx, r.root, "ls-tree", "-r", "-z", "-l", r.commit)
	if err != nil {
		return nil, nil, err
	}
	total, count := 0, 0
	sources := map[string]source{}
	var batch []baseBlob
	batchBytes := 0
	for _, entry := range strings.Split(string(listing), "\x00") {
		if entry == "" {
			continue
		}
		header, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 4 {
			return nil, nil, errors.New("code index: invalid git tree listing")
		}
		if fields[0] != "100644" && fields[0] != "100755" {
			continue
		}
		if !validPath(name) || ignored(name) {
			continue
		}
		size, err := strconv.Atoi(fields[3])
		if err != nil {
			return nil, nil, err
		}
		if size < 0 || fields[1] != "blob" {
			return nil, nil, errors.New("code index: invalid base blob")
		}
		if size > maxFileBytes {
			continue
		}
		total += size
		count++
		if total > maxScanBytes || count > maxFiles {
			return nil, nil, ErrBudget
		}
		batch = append(batch, baseBlob{name: name, oid: fields[2], size: size})
		batchBytes += size
		if len(batch) >= 512 || batchBytes >= 8<<20 {
			if err := readBlobs(ctx, r.root, batch, sources); err != nil {
				return nil, nil, err
			}
			batch, batchBytes = batch[:0], 0
		}
	}
	if err := readBlobs(ctx, r.root, batch, sources); err != nil {
		return nil, nil, err
	}
	if err := c.prepare(ctx, sources); err != nil {
		return nil, nil, err
	}
	for name, src := range sources {
		factID, err := c.fact(ctx, name, src)
		if err != nil {
			return nil, nil, err
		}
		if _, err = c.tx.ExecContext(ctx, `INSERT INTO code_base_files(snapshot_id,path,fact_id) VALUES($1,$2,$3)`, id, name, factID); err != nil {
			return nil, nil, err
		}
		base[name] = factID
	}
	return id, base, nil
}

type baseBlob struct {
	name, oid string
	size      int
}

func readBlobs(ctx context.Context, root string, batch []baseBlob, sources map[string]source) error {
	if len(batch) == 0 {
		return nil
	}
	var input strings.Builder
	for _, b := range batch {
		input.WriteString(b.oid)
		input.WriteByte('\n')
	}
	data, err := gitInput(ctx, root, strings.NewReader(input.String()), "cat-file", "--batch")
	if err != nil {
		return err
	}
	// Blob contents are binary. Verify the header, then consume the exact
	// ls-tree byte count so an embedded newline cannot shift the next record.
	for _, b := range batch {
		header, rest, ok := bytes.Cut(data, []byte{'\n'})
		if !ok || string(header) != b.oid+" blob "+strconv.Itoa(b.size) || len(rest) <= b.size || rest[b.size] != '\n' {
			return ErrChanged
		}
		body := rest[:b.size:b.size]
		data = rest[b.size+1:]
		if language(b.name) == "go" && generated(body) {
			continue
		}
		sources[b.name] = source{hash: digest(body), data: body}
	}
	if len(data) != 0 {
		return ErrChanged
	}
	return nil
}

// GC removes obsolete base snapshots and at most limit unreferenced syntax
// facts older than before. Active worktrees retain their base and overlay facts.
func GC(ctx context.Context, db *sql.DB, before time.Time, limit int) (int64, error) {
	if db == nil {
		return 0, errors.New("code index: database is required")
	}
	if limit < 1 || limit > 10000 {
		return 0, fmt.Errorf("code index: GC limit must be between 1 and 10000")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, gcLock); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM code_snapshots WHERE id IN (SELECT s.id FROM code_snapshots s
 WHERE s.created_at<$1 AND NOT EXISTS(SELECT 1 FROM code_worktrees w WHERE w.snapshot_id=s.id)
 ORDER BY s.id LIMIT $2)`, before, limit); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM code_facts WHERE id IN (SELECT f.id FROM code_facts f
 WHERE f.created_at<$1 AND NOT EXISTS(SELECT 1 FROM code_files p WHERE p.fact_id=f.id)
 AND NOT EXISTS(SELECT 1 FROM code_base_files b WHERE b.fact_id=f.id) ORDER BY f.id LIMIT $2)`, before, limit)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}
