package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/beastgotfried/witherdb/internal/app"
	"github.com/beastgotfried/witherdb/internal/cleanup"
	"github.com/beastgotfried/witherdb/internal/mcp"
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

func cleanupCommand(args []string) error {
	flags := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	days := flags.Int("days", 30, "retain at least this many days (1..3650)")
	limit := flags.Int("limit", 250, "maximum rows per category (1..10000)")
	apply := flags.Bool("apply", false, "remove eligible data across this dedicated database")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *days < 1 || *days > 3650 || *limit < 1 || *limit > 10000 {
		return errors.New("usage: witherdb cleanup [--days N] [--limit N] [--apply]")
	}
	ctx := context.Background()
	db, err := connect(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	report, err := cleanup.Run(ctx, db, time.Now().UTC().AddDate(0, 0, -*days), *limit, *apply)
	if err != nil && !report.Applied {
		return err
	}
	return errors.Join(err, json.NewEncoder(os.Stdout).Encode(report))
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

func serveMCP() error {
	db, err := postgres.Pool(os.Getenv("WITHERDB_DATABASE_URL"))
	if err != nil {
		return (&mcp.Server{Call: func(context.Context, string, json.RawMessage) (any, error) {
			return nil, errors.New("witherDB database is unavailable")
		}}).ServeStdio(os.Stdin, os.Stdout)
	}
	defer db.Close()
	service := app.New(db)
	server := mcp.Server{Call: func(ctx context.Context, op string, data json.RawMessage) (any, error) {
		return dispatch(ctx, service, op, data)
	}}
	return server.ServeStdio(os.Stdin, os.Stdout)
}

func operation(ctx context.Context, op string, data json.RawMessage) (any, error) {
	db, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return dispatch(ctx, app.New(db), op, data)
}

func dispatch(ctx context.Context, service *app.Service, op string, data json.RawMessage) (any, error) {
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
	if host, session, run := os.Getenv("WITHERDB_HOST"), os.Getenv("WITHERDB_SESSION_ID"), os.Getenv("WITHERDB_RUN_ID"); host != "" || session != "" || run != "" {
		branch, err := service.SessionBranch(ctx, p, host, session, run)
		if err != nil {
			return nil, err
		}
		q.Branch = branch
	} else if q.Branch == "" {
		if branch, err := service.CurrentBranch(ctx, p); err == nil {
			q.Branch = branch
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return service.Call(ctx, p, op, q)
}
