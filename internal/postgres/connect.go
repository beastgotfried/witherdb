package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func ValidateURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("invalid PostgreSQL URL")
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		return errors.New("unsupported database URL scheme")
	}
	if parsed.Host == "" {
		return fmt.Errorf("PostgreSQL URL has no host")
	}
	return nil
}

func Pool(raw string) (*sql.DB, error) {
	if err := ValidateURL(raw); err != nil {
		return nil, err
	}
	db, err := sql.Open("pgx", raw)
	if err != nil {
		return nil, connectionError(context.Background(), "open")
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxIdleTime(5 * time.Minute)
	return db, nil
}

func Open(ctx context.Context, raw string) (*sql.DB, error) {
	db, err := Pool(raw)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, connectionError(ctx, "ping")
	}
	return db, nil
}

func connectionError(ctx context.Context, operation string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s PostgreSQL: %w", operation, err)
	}
	return fmt.Errorf("%s PostgreSQL: connection failed (connection details suppressed)", operation)
}
