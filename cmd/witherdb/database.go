package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/postgres"
)

func connect(ctx context.Context) (*sql.DB, error) {
	raw := os.Getenv("WITHERDB_DATABASE_URL")
	if raw == "" {
		return nil, errors.New("set WITHERDB_DATABASE_URL to a dedicated PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return postgres.Open(ctx, raw)
}

func setup(ctx context.Context, args []string) error {
	if len(args) != 1 && args[0] != "project" {
		return fmt.Errorf("usage: witherdb %s", args[0])
	}
	if args[0] == "project" && (len(args) < 2 || args[1] != "add" || len(args) > 3) {
		return errors.New("usage: witherdb project add [directory]")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := connect(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	out := json.NewEncoder(os.Stdout)
	versions, err := postgres.Migrations()
	if err != nil {
		return err
	}
	if args[0] == "migrate" {
		if err := postgres.Apply(ctx, db); err != nil {
			return err
		}
		if _, err = db.ExecContext(ctx, `SELECT wither_partitions((now() AT TIME ZONE 'UTC')::date)`); err != nil {
			return err
		}
		return out.Encode(map[string]any{"schema_version": versions[len(versions)-1].Version, "status": "ready"})
	}
	dir := "."
	if len(args) == 3 {
		dir = args[2]
	}
	p, err := app.Locate(ctx, dir, os.Getenv("WITHERDB_BRANCH"))
	if err != nil {
		return err
	}
	for _, version := range versions {
		var present bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version=$1)", version.Version).Scan(&present); err != nil || !present {
			return errors.New("database schema not ready: run witherdb migrate")
		}
	}
	if args[0] == "project" {
		if err := p.Register(ctx, db); err != nil {
			return err
		}
		return out.Encode(p)
	}
	if err := p.Validate(ctx, db); err != nil {
		return err
	}
	return out.Encode(map[string]any{"database": "connected", "project": p, "schema_version": versions[len(versions)-1].Version})
}

func operation(ctx context.Context, op string, data json.RawMessage) (any, error) {
	var q app.Request
	if err := json.Unmarshal(data, &q); err != nil {
		return nil, errors.New("invalid arguments")
	}
	timeout := 10 * time.Second
	if op == "index" {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	p, err := app.Locate(ctx, ".", os.Getenv("WITHERDB_BRANCH"))
	if err != nil {
		return nil, err
	}
	db, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return app.New(db).Call(ctx, p, op, q)
}
