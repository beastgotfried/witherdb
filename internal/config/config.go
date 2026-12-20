package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/beastgotfried/witherdb/internal/postgres"
)

const (
	DefaultAddress = ":8080"
	ConfigDirName  = ".witherdb"
	ConfigFileName = "config.json"
)

// Config contains process configuration that is safe to persist locally.
// DatabaseURL is loaded from the environment and is never written by Init.
type Config struct {
	Address string `json:"address"`
}

func Default() Config {
	return Config{Address: DefaultAddress}
}

func Load(dir string) (Config, error) {
	cfg := Default()
	path := filepath.Join(dir, ConfigDirName, ConfigFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	if cfg.Address == "" {
		cfg.Address = DefaultAddress
	}
	return cfg, nil
}

func (c Config) DatabaseURL() string {
	return os.Getenv("WITHERDB_DATABASE_URL")
}

func (c Config) ValidateDatabase() error {
	if c.DatabaseURL() == "" {
		return nil
	}
	return postgres.ValidateURL(c.DatabaseURL())
}

func Init(dir string) (string, error) {
	path := filepath.Join(dir, ConfigDirName, ConfigFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("create config directory: %w", err)
	}
	data, err := json.MarshalIndent(Default(), "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		if _, err := Load(dir); err != nil {
			return "", err
		}
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("create config: %w", err)
	}
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close config: %w", closeErr)
	}
	return path, nil
}
