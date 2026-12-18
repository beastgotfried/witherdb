package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInitCreatesDefaultConfig(t *testing.T) {
	dir := t.TempDir()
	path, err := Init(dir)
	if err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	if path != filepath.Join(dir, ConfigDirName, ConfigFileName) {
		t.Fatalf("Init() path = %q", path)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Address != DefaultAddress {
		t.Fatalf("Load() address = %q, want %q", got.Address, DefaultAddress)
	}
}

func TestLoadMissingConfigReturnsDefaults(t *testing.T) {
	got, err := Load(t.TempDir())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Address != DefaultAddress {
		t.Fatalf("Load() address = %q, want %q", got.Address, DefaultAddress)
	}
}

func TestDatabaseURLComesFromEnvironment(t *testing.T) {
	t.Setenv("WITHERDB_DATABASE_URL", "postgres://example")
	if got := (Config{}).DatabaseURL(); got != "postgres://example" {
		t.Fatalf("DatabaseURL() = %q", got)
	}
	if _, err := os.Stat(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
