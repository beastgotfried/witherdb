package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/beastgotfried/witherdb/internal/privacy"
)

func TestMigrationsAreOrdered(t *testing.T) {
	migrations, err := Migrations()
	if err != nil {
		t.Fatalf("Migrations() error = %v", err)
	}
	if len(migrations) < 9 {
		t.Fatalf("missing core migrations: got %d", len(migrations))
	}
	for i := 1; i < len(migrations); i++ {
		if migrations[i-1].Version >= migrations[i].Version {
			t.Fatalf("invalid migration order at %d", i)
		}
	}
	if migrations[0].Version != 1 || migrations[0].Name != "000001_initial.sql" {
		t.Fatalf("got %#v", migrations[0])
	}
}

func TestApplyConcurrentLegacySchema(t *testing.T) {
	db := isolatedDB(t, false)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations(version bigint PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now()); INSERT INTO schema_migrations(version) VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	errors := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { errors <- Apply(ctx, db) }()
	}
	for i := 0; i < 8; i++ {
		if err := <-errors; err != nil {
			t.Fatal(err)
		}
	}
	migrations, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil || count != len(migrations) {
		t.Fatalf("applied=%d, %v", count, err)
	}
	if err := Apply(ctx, db); err != nil {
		t.Fatal(err)
	}
}

func TestPrivatePathUpgrade(t *testing.T) {
	db := isolatedDB(t, false)
	ctx := context.Background()
	migrations, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.Version >= 15 {
			break
		}
		if _, err := db.ExecContext(ctx, m.SQL); err != nil {
			t.Fatal(m.Name, err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO schema_migrations(version) VALUES ($1)", m.Version); err != nil {
			t.Fatal(err)
		}
	}
	const root = "/Users/Élodie/repo"
	const repo = root + "/.git"
	_, err = db.ExecContext(ctx, `
 INSERT INTO repositories(path) VALUES('/Users/Élodie/repo/.git');
 INSERT INTO projects(id,repository_path) SELECT 'p',path FROM repositories;
 INSERT INTO worktrees(project_id,path) VALUES ('p','/Users/Élodie/repo');
 INSERT INTO workflows(project_id,name) VALUES ('p','main');
 INSERT INTO branches(project_id,name,workflow,fork_seq,head_seq) VALUES('p','main','main',0,0);
 INSERT INTO agent_sessions(project_id,host,session_id,run_id,worktree_path,branch,lease_id) SELECT 'p','pi','s','s',path,'main','lease' FROM worktrees;
 INSERT INTO event_log(project_id,branch,event_id,event_type,host,session_id,worktree_path,payload,retention)
 SELECT 'p','main','event','test','pi','s',path,'{}','protected' FROM worktrees;
 INSERT INTO protected_events SELECT * FROM event_log;
 INSERT INTO code_worktrees(project,root,repository) SELECT 'p',w.path,r.path FROM worktrees w CROSS JOIN repositories r;
 INSERT INTO code_files(project,root,path,directory,overlay,deleted) SELECT project,root,'a.go','.',true,true FROM code_worktrees;`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := Apply(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	if err := (Store{DB: db}).Register(ctx, "p", repo, root); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM worktrees w JOIN projects p ON w.project_id=p.id
 JOIN repositories r ON p.repository_path=r.path JOIN agent_sessions s ON w.path=s.worktree_path
 JOIN event_log e ON e.worktree_path=w.path JOIN protected_events pe ON pe.worktree_path=e.worktree_path
 JOIN code_worktrees c ON c.root=w.path AND c.repository=r.path JOIN code_files f ON c.root=f.root
 WHERE w.path=$1 AND r.path=$2`, privacy.PathID(root), privacy.PathID(repo)).Scan(&n); err != nil || n != 1 {
		t.Fatalf("path references: %d %v", n, err)
	}
}

func TestMigrationLockCancellation(t *testing.T) {
	db := isolatedDB(t, false)
	ctx := context.Background()
	lock, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err = lock.ExecContext(ctx, `SELECT pg_advisory_xact_lock(78239164120829331)`); err != nil {
		t.Fatal(err)
	}
	waiting, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err = Apply(waiting, db); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting migration: %v", err)
	}
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = Apply(ctx, db); err != nil {
		t.Fatalf("migration after cancellation: %v", err)
	}
}

func TestMigrationFailureRollsBackSchema(t *testing.T) {
	db := isolatedDB(t, false)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE memory_versions(user_data text); INSERT INTO memory_versions(user_data) VALUES('keep')`); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, db); err == nil {
		t.Fatal("expected schema collision")
	}
	var projects, history sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('projects')::text,to_regclass('schema_migrations')::text`).Scan(&projects, &history); err != nil {
		t.Fatal(err)
	}
	if projects.Valid || history.Valid {
		t.Fatalf("partially applied migration: projects=%v history=%v", projects, history)
	}
	var userData string
	if err := db.QueryRowContext(ctx, `SELECT user_data FROM memory_versions`).Scan(&userData); err != nil || userData != "keep" {
		t.Fatalf("existing data: %q, %v", userData, err)
	}
}
