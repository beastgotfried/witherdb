package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/beastgotfried/witherdb/internal/privacy"
	"github.com/beastgotfried/witherdb/internal/search"
)

var (
	ErrProjectNotFound    = errors.New("unknown project")
	ErrBranchNotFound     = errors.New("unknown branch")
	ErrBranchState        = errors.New("branch is not active")
	ErrBranchExists       = errors.New("branch already exists")
	ErrReservedBranch     = errors.New("main is reserved")
	ErrBranchHasChildren  = errors.New("branch has active descendants")
	ErrRepositoryMismatch = errors.New("project is registered to another repository")
	ErrMemoryIdentity     = errors.New("memory ID does not match project key")
	ErrSnapshot           = errors.New("invalid branch snapshot")
)

type Store struct {
	DB *sql.DB `json:"-"`
}

type Memory struct {
	ID       string            `json:"id"`
	Key      string            `json:"key"`
	Kind     string            `json:"kind"`
	Text     string            `json:"text"`
	Verified bool              `json:"verified"`
	Files    map[string]string `json:"files"`
	Symbols  []string          `json:"symbols"`
	Seq      int64             `json:"seq"`
	Branch   string            `json:"branch"`
	Source   string            `json:"source"`
}

type Branch struct {
	Name     string `json:"name"`
	Parent   string `json:"parent"`
	Workflow string `json:"workflow"`
	State    string `json:"state"`
	ForkSeq  int64  `json:"fork_seq"`
	HeadSeq  int64  `json:"head_seq"`
}

type Candidates struct {
	Documents   []Memory       `json:"documents"`
	N           int            `json:"n"`
	TotalLength int            `json:"total_length"`
	DF          map[string]int `json:"df"`
	Partial     bool           `json:"partial"`
}

func validText(v string) bool { return utf8.ValidString(v) && !strings.ContainsRune(v, 0) }

func identity(label, v string) error {
	if !validText(v) || strings.TrimSpace(v) == "" || len(v) > 1024 {
		return fmt.Errorf("invalid %s", label)
	}
	return nil
}

func (s Store) Register(ctx context.Context, project, repo, worktree string) error {
	for label, v := range map[string]string{"project": project, "repository": repo, "worktree": worktree} {
		if err := identity(label, v); err != nil {
			return err
		}
	}
	repo, worktree = privacy.PathID(repo), privacy.PathID(worktree)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `INSERT INTO repositories(path) VALUES ($1) ON CONFLICT DO NOTHING`, repo); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO projects(id,repository_path) VALUES ($1,$2) ON CONFLICT DO NOTHING`, project, repo); err != nil {
		return err
	}
	var registered string
	if err = tx.QueryRowContext(ctx, `SELECT repository_path FROM projects WHERE id=$1 FOR NO KEY UPDATE`, project).Scan(&registered); err != nil {
		return err
	}
	if registered != repo {
		return ErrRepositoryMismatch
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO worktrees(project_id,path) VALUES ($1,$2) ON CONFLICT DO NOTHING`, project, worktree); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO workflows(project_id,name) VALUES ($1,'main') ON CONFLICT DO NOTHING`, project); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO branches(project_id,name,workflow,fork_seq,head_seq) VALUES ($1,'main','main',0,0) ON CONFLICT DO NOTHING`, project); err != nil {
		return err
	}
	return tx.Commit()
}

// Retention must not detach evidence between a reference check and its commit.
func PinEvidence(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(78239164120829334)`)
	return err
}

func lockProject(ctx context.Context, tx *sql.Tx, project string) (int64, error) {
	if err := PinEvidence(ctx, tx); err != nil {
		return 0, err
	}
	if err := identity("project", project); err != nil {
		return 0, err
	}
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT seq FROM projects WHERE id=$1 FOR NO KEY UPDATE`, project).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrProjectNotFound
	}
	return seq, err
}

type scanner interface{ Scan(...any) error }

func scanBranch(row scanner) (Branch, error) {
	var b Branch
	err := row.Scan(&b.Name, &b.Parent, &b.Workflow, &b.State, &b.ForkSeq, &b.HeadSeq)
	return b, err
}

const branchColumns = `name,COALESCE(parent,''),workflow,state,fork_seq,head_seq`

func getBranch(ctx context.Context, tx *sql.Tx, project, branch string) (Branch, error) {
	if err := identity("branch", branch); err != nil {
		return Branch{}, err
	}
	b, err := scanBranch(tx.QueryRowContext(ctx, `SELECT `+branchColumns+` FROM branches WHERE project_id=$1 AND name=$2`, project, branch))
	if errors.Is(err, sql.ErrNoRows) {
		return b, ErrBranchNotFound
	}
	return b, err
}

func (s Store) Branches(ctx context.Context, project string) ([]Branch, error) {
	if err := identity("project", project); err != nil {
		return nil, err
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE id=$1)`, project).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrProjectNotFound
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+branchColumns+` FROM branches WHERE project_id=$1 ORDER BY name`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Branch, 0)
	for rows.Next() {
		b, err := scanBranch(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, b)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

func (s Store) Fork(ctx context.Context, project, parent, name, workflow string) (Branch, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Branch{}, err
	}
	defer func() { _ = tx.Rollback() }()
	b, err := s.ForkTx(ctx, tx, project, parent, name, workflow)
	if err != nil {
		return Branch{}, err
	}
	return b, tx.Commit()
}

func (s Store) ForkTx(ctx context.Context, tx *sql.Tx, project, parent, name, workflow string) (Branch, error) {
	if name == "main" {
		return Branch{}, ErrReservedBranch
	}
	if err := identity("branch", name); err != nil {
		return Branch{}, err
	}
	seq, err := lockProject(ctx, tx, project)
	if err != nil {
		return Branch{}, err
	}
	p, err := getBranch(ctx, tx, project, parent)
	if err != nil {
		return Branch{}, err
	}
	if p.State != "ACTIVE" {
		return Branch{}, ErrBranchState
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM branches WHERE project_id=$1 AND name=$2)`, project, name).Scan(&exists); err != nil {
		return Branch{}, err
	}
	if exists {
		return Branch{}, ErrBranchExists
	}
	if workflow == "" {
		workflow = p.Workflow
	}
	if err = identity("workflow", workflow); err != nil {
		return Branch{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO workflows(project_id,name) VALUES($1,$2) ON CONFLICT DO NOTHING`, project, workflow); err != nil {
		return Branch{}, err
	}
	b := Branch{Name: name, Parent: parent, Workflow: workflow, State: "ACTIVE", ForkSeq: seq, HeadSeq: seq}
	if _, err = tx.ExecContext(ctx, `INSERT INTO branches(project_id,name,parent,workflow,fork_seq,head_seq) VALUES($1,$2,$3,$4,$5,$5)`, project, name, parent, workflow, seq); err != nil {
		return Branch{}, err
	}
	return b, nil
}

func nextSeq(ctx context.Context, tx *sql.Tx, project string) (int64, error) {
	var seq int64
	err := tx.QueryRowContext(ctx, `UPDATE projects SET seq=seq+1 WHERE id=$1 RETURNING seq`, project).Scan(&seq)
	return seq, err
}

func activeDescendants(ctx context.Context, tx *sql.Tx, project, branch string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE children AS (
  SELECT name,state FROM branches WHERE project_id=$1 AND parent=$2
  UNION ALL SELECT b.name,b.state FROM branches b JOIN children c ON b.parent=c.name WHERE b.project_id=$1
 ) SELECT EXISTS(SELECT 1 FROM children WHERE state='ACTIVE')`, project, branch).Scan(&exists)
	return exists, err
}

func closeBranch(ctx context.Context, tx *sql.Tx, project, branch, state string) error {
	var live bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_sessions WHERE project_id=$1 AND branch=$2 AND ended_at IS NULL AND expires_at>clock_timestamp())`, project, branch).Scan(&live); err != nil {
		return err
	}
	if live {
		return errors.New("end the live agent session before closing its branch")
	}
	seq, err := nextSeq(ctx, tx, project)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE branches SET state=$3,closed_at=now(),closed_seq=$4 WHERE project_id=$1 AND name=$2`, project, branch, state, seq)
	return err
}

func (s Store) Drop(ctx context.Context, project, branch string) error {
	if branch == "main" {
		return ErrReservedBranch
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = lockProject(ctx, tx, project); err != nil {
		return err
	}
	b, err := getBranch(ctx, tx, project, branch)
	if err != nil {
		return err
	}
	if b.State != "ACTIVE" {
		return ErrBranchState
	}
	children, err := activeDescendants(ctx, tx, project, branch)
	if err != nil {
		return err
	}
	if children {
		return ErrBranchHasChildren
	}
	if err = closeBranch(ctx, tx, project, branch, "DROPPED"); err != nil {
		return err
	}
	return tx.Commit()
}

func validateMemory(m Memory) error {
	if err := identity("memory key", m.Key); err != nil {
		return err
	}
	if m.ID != "" {
		if err := identity("memory ID", m.ID); err != nil {
			return err
		}
	}
	for _, id := range []string{m.Key, m.ID, m.Source, m.Branch} {
		if privacy.Mask(id) != id {
			return errors.New("private memory identifier")
		}
	}
	if !validText(m.Text) || !validText(m.Kind) || !validText(m.Source) {
		return errors.New("invalid memory text, kind or source")
	}
	for file, hash := range m.Files {
		if !validText(file) || privacy.Mask(file) != file || file == "." || file == "" || path.IsAbs(file) || path.Clean(file) != file || file == ".." || strings.HasPrefix(file, "../") || strings.ContainsAny(file, `\:`) {
			return errors.New("memory files require canonical relative paths")
		}
		if len(hash) != 64 {
			return errors.New("memory file hash must be SHA-256")
		}
		if _, err := hex.DecodeString(hash); err != nil {
			return errors.New("memory file hash must be SHA-256")
		}
	}
	for _, symbol := range m.Symbols {
		if !validText(symbol) || privacy.Mask(symbol) != symbol {
			return errors.New("invalid memory symbol")
		}
	}
	return nil
}

func (s Store) Put(ctx context.Context, project, branch string, m Memory) (Memory, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Memory{}, err
	}
	defer func() { _ = tx.Rollback() }()
	written, err := s.PutTx(ctx, tx, project, branch, m)
	if err != nil {
		return Memory{}, err
	}
	if err = tx.Commit(); err != nil {
		return Memory{}, err
	}
	return written, nil
}

// PutTx leaves commit and rollback to the caller. The transaction must belong to this database.
func (s Store) PutTx(ctx context.Context, tx *sql.Tx, project, branch string, m Memory) (Memory, error) {
	if tx == nil {
		return Memory{}, errors.New("nil memory transaction")
	}
	if _, err := lockProject(ctx, tx, project); err != nil {
		return Memory{}, err
	}
	b, err := getBranch(ctx, tx, project, branch)
	if err != nil {
		return Memory{}, err
	}
	if b.State != "ACTIVE" {
		return Memory{}, ErrBranchState
	}
	return writeMemory(ctx, tx, project, branch, m)
}

func writeMemory(ctx context.Context, tx *sql.Tx, project, branch string, m Memory) (Memory, error) {
	// Promotion can copy metadata from records that predate the privacy filter.
	if err := validateMemory(m); err != nil {
		return Memory{}, err
	}
	var existing string
	err := tx.QueryRowContext(ctx, `SELECT id FROM memories WHERE project_id=$1 AND memory_key=$2`, project, m.Key).Scan(&existing)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Memory{}, err
	}
	if err == nil {
		if m.ID != "" && m.ID != existing {
			return Memory{}, ErrMemoryIdentity
		}
		m.ID = existing
	} else {
		if m.ID == "" {
			var id [16]byte
			if _, err = rand.Read(id[:]); err != nil {
				return Memory{}, err
			}
			m.ID = hex.EncodeToString(id[:])
		}
		var used bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM memories WHERE project_id=$1 AND id=$2)`, project, m.ID).Scan(&used); err != nil {
			return Memory{}, err
		}
		if used {
			return Memory{}, ErrMemoryIdentity
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO memories(project_id,memory_key,id) VALUES($1,$2,$3)`, project, m.Key, m.ID); err != nil {
			return Memory{}, err
		}
	}
	files, err := json.Marshal(m.Files)
	if err != nil {
		return Memory{}, err
	}
	symbols, err := json.Marshal(m.Symbols)
	if err != nil {
		return Memory{}, err
	}
	m.Text = privacy.Mask(m.Text)
	tokens := search.Tokenize(m.Text)
	seq, err := nextSeq(ctx, tx, project)
	if err != nil {
		return Memory{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory_versions(project_id,seq,branch,memory_key,kind,text,verified,files,symbols,source,document_length)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, project, seq, branch, m.Key, m.Kind, m.Text, m.Verified, files, symbols, m.Source, len(tokens)); err != nil {
		return Memory{}, err
	}
	counts := make(map[string]int)
	for _, token := range tokens {
		counts[token]++
	}
	terms := make([]string, 0, len(counts))
	frequencies := make([]int, 0, len(counts))
	for term, count := range counts {
		terms = append(terms, term)
		frequencies = append(frequencies, count)
	}
	if len(terms) > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO memory_postings(project_id,seq,term,frequency) SELECT $1,$2,term,frequency FROM unnest($3::text[],$4::integer[]) AS p(term,frequency)`, project, seq, terms, frequencies); err != nil {
			return Memory{}, err
		}
	}
	filePaths := make([]string, 0, len(m.Files))
	hashes := make([]string, 0, len(m.Files))
	for file, hash := range m.Files {
		filePaths = append(filePaths, file)
		hashes = append(hashes, hash)
	}
	if len(filePaths) > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO memory_files(project_id,seq,path,sha256) SELECT $1,$2,path,hash FROM unnest($3::text[],$4::text[]) AS f(path,hash)`, project, seq, filePaths, hashes); err != nil {
			return Memory{}, err
		}
	}
	if len(m.Symbols) > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO memory_symbols(project_id,seq,symbol) SELECT DISTINCT $1::text,$2::bigint,symbol FROM unnest($3::text[]) AS s(symbol)`, project, seq, m.Symbols); err != nil {
			return Memory{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE branches SET head_seq=$3 WHERE project_id=$1 AND name=$2`, project, branch, seq); err != nil {
		return Memory{}, err
	}
	m.Seq = seq
	m.Branch = branch
	return m, nil
}

func sameMemory(a, b Memory) bool {
	return a.Key == b.Key && a.Kind == b.Kind && a.Text == b.Text && a.Verified == b.Verified && reflect.DeepEqual(a.Files, b.Files) && reflect.DeepEqual(a.Symbols, b.Symbols) && a.Source == b.Source
}

func (s Store) Merge(ctx context.Context, project, branch string) ([]string, error) {
	if branch == "main" {
		return nil, ErrReservedBranch
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	seq, err := lockProject(ctx, tx, project)
	if err != nil {
		return nil, err
	}
	b, err := getBranch(ctx, tx, project, branch)
	if err != nil {
		return nil, err
	}
	if b.State != "ACTIVE" {
		return nil, ErrBranchState
	}
	parent, err := getBranch(ctx, tx, project, b.Parent)
	if err != nil {
		return nil, err
	}
	if parent.State != "ACTIVE" {
		return nil, ErrBranchState
	}
	children, err := activeDescendants(ctx, tx, project, branch)
	if err != nil {
		return nil, err
	}
	if children {
		return nil, ErrBranchHasChildren
	}
	base, err := visibleMemories(ctx, tx, project, b.Parent, b.ForkSeq, "")
	if err != nil {
		return nil, err
	}
	ours, err := visibleMemories(ctx, tx, project, branch, seq, "")
	if err != nil {
		return nil, err
	}
	theirs, err := visibleMemories(ctx, tx, project, b.Parent, seq, "")
	if err != nil {
		return nil, err
	}
	baseByKey := make(map[string]Memory, len(base))
	parentByKey := make(map[string]Memory, len(theirs))
	for _, m := range base {
		baseByKey[m.Key] = m
	}
	for _, m := range theirs {
		parentByKey[m.Key] = m
	}
	conflicts := make([]string, 0)
	promote := make([]Memory, 0)
	for _, m := range ours {
		if !m.Verified {
			continue
		}
		original, hadBase := baseByKey[m.Key]
		if hadBase && sameMemory(original, m) {
			continue
		}
		current, hasParent := parentByKey[m.Key]
		if hasParent && sameMemory(current, m) {
			continue
		}
		parentChanged := hadBase != hasParent || (hadBase && hasParent && !sameMemory(original, current))
		if parentChanged {
			conflicts = append(conflicts, m.Key)
		} else {
			promote = append(promote, m)
		}
	}
	sort.Strings(conflicts)
	if len(conflicts) > 0 {
		return conflicts, nil
	}
	for _, m := range promote {
		if _, err = writeMemory(ctx, tx, project, b.Parent, m); err != nil {
			return nil, err
		}
	}
	if err = closeBranch(ctx, tx, project, branch, "MERGED"); err != nil {
		return nil, err
	}
	return conflicts, tx.Commit()
}
