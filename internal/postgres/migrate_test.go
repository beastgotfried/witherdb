package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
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
