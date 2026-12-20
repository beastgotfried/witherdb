package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestConnectionErrorsSuppressCredentials(t *testing.T) {
	const secret = "must-not-appear"
	for _, raw := range []string{
		"postgres://u:" + secret + "%xx@localhost/db",
		"postgres://u:" + secret + "@localhost/db?connect_timeout=bad",
		"postgres://u:" + secret + "@127.0.0.1:1/db?connect_timeout=1",
		secret + "://localhost/db",
	} {
		db, err := Open(context.Background(), raw)
		if db != nil {
			db.Close()
		}
		if err == nil {
			t.Fatalf("expected connection failure")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatal("connection error exposed a credential")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Open(ctx, "postgres://u:p@127.0.0.1:1/db")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("context cancellation lost: %v", err)
	}
}
