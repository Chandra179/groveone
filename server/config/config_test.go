package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigValidateRejectsMissingRequiredValues(t *testing.T) {
	t.Parallel()

	cfg := Config{
		HTTP: HTTPConfig{
			Port:                 "8080",
			ReadTimeoutInSec:     1,
			WriteTimeoutInSec:    1,
			IdleTimeoutInSec:     1,
			ShutdownTimeoutInSec: 1,
			MaxBodySizeInBytes:   1,
		},
		Logger: LoggerConfig{Level: "info", SamplingInitial: 1, SamplingThereafter: 1},
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() returned nil for an invalid config")
	}
	for _, want := range []string{"POSTGRES_DSN:", "ORDER_POSTGRES_DSN:", "badger.dir is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() error = %q, want %q", err, want)
		}
	}
}

func TestLoadAppliesEnvironmentOverrides(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	contents := []byte(`
http:
  port: "8080"
  read_timeout_in_second: 1
  write_timeout_in_second: 1
  idle_timeout_in_second: 1
  shutdown_timeout_in_second: 1
  max_body_size_in_bytes: 1024
logger:
  level: info
  sampling_initial: 1
  sampling_thereafter: 1
postgres:
  dsn: postgres://test@localhost/inventory_yaml?sslmode=disable
  order_dsn: postgres://test@localhost/orders_yaml?sslmode=disable
badger:
  dir: badger.yaml
`)
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("POSTGRES_DSN", "postgres://test@localhost/inventory_env?sslmode=disable")
	t.Setenv("ORDER_POSTGRES_DSN", "postgres://test@localhost/orders_env?sslmode=disable")
	t.Setenv("BADGER_DIR", "badger.env")

	cfg, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Postgres.DSN != "postgres://test@localhost/inventory_env?sslmode=disable" {
		t.Errorf("Postgres.DSN = %q, want postgres://test@localhost/inventory_env?sslmode=disable", cfg.Postgres.DSN)
	}
	if cfg.Postgres.OrderDSN != "postgres://test@localhost/orders_env?sslmode=disable" {
		t.Errorf("Postgres.OrderDSN = %q, want postgres://test@localhost/orders_env?sslmode=disable", cfg.Postgres.OrderDSN)
	}
	if cfg.Badger.Dir != "badger.env" {
		t.Errorf("Badger.Dir = %q, want badger.env", cfg.Badger.Dir)
	}
}

func TestLoadRejectsExplicitlyEmptyRequiredOverride(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	contents := []byte(`
http:
  port: "8080"
  read_timeout_in_second: 1
  write_timeout_in_second: 1
  idle_timeout_in_second: 1
  shutdown_timeout_in_second: 1
  max_body_size_in_bytes: 1024
logger:
  level: info
  sampling_initial: 1
  sampling_thereafter: 1
postgres:
  dsn: postgres://test@localhost/inventory_yaml?sslmode=disable
  order_dsn: postgres://test@localhost/orders_yaml?sslmode=disable
badger:
  dir: badger.yaml
`)
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("POSTGRES_DSN", "")

	if _, err := Load(configPath); err == nil {
		t.Fatal("Load() returned nil for an explicitly empty required override")
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	contents := []byte(`
http:
  port: "8080"
  read_timeout_in_second: 1
  write_timeout_in_second: 1
  idle_timeout_in_second: 1
  shutdown_timeout_in_second: 1
  max_body_size_in_bytes: 1024
logger:
  level: info
  sampling_initial: 1
  sampling_thereafter: 1
postgres:
  dsn: postgres://test@localhost/inventory_yaml?sslmode=disable
  order_dsn: postgres://test@localhost/orders_yaml?sslmode=disable
badger:
  dir: badger.yaml
unexpected: true
`)
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(configPath); err == nil {
		t.Fatal("Load() accepted an unknown config field")
	}
}
