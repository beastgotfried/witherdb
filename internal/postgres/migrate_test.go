package postgres

import (
	"testing"
)

func TestMigrationsAreOrdered(t *testing.T) {
	migrations, err := Migrations()
	if err != nil {
		t.Fatalf("Migrations() error = %v", err)
	}
	if len(migrations) != 1 {
		t.Fatalf("got %d migrations, want 1", len(migrations))
	}
	if migrations[0].Version != 1 || migrations[0].Name != "000001_initial.sql" {
		t.Fatalf("got %#v", migrations[0])
	}
}
