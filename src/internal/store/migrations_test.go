package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kisbook/internal/config"
	"kisbook/internal/store"
)

const migTestDB = "kisbook_mig_test_backend"

func migConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load([]string{"-c", "../../console.conf", "-d", migTestDB})
	if err != nil {
		t.Fatalf("load test config: %v", err)
	}
	return cfg
}

func dropMigDB(t *testing.T, cfg *config.Config) {
	t.Helper()
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%d/postgres?sslmode=disable",
		cfg.DBUser, cfg.DBPassword, cfg.DBHost, cfg.DBPort)
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		return
	}
	defer conn.Close(context.Background())
	_, _ = conn.Exec(context.Background(),
		fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", migTestDB))
}

func appliedMigrations(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n, maxV int
	if err := pool.QueryRow(context.Background(),
		"SELECT COUNT(*), COALESCE(MAX(version),0) FROM kisbook_migrations").Scan(&n, &maxV); err != nil {
		t.Fatalf("query kisbook_migrations: %v", err)
	}
	if n != maxV {
		t.Fatalf("migration rows=%d max=%d (want contiguous from 1)", n, maxV)
	}
	return maxV
}

func TestMigrationsFreshAndIdempotent(t *testing.T) {
	cfg := migConfig(t)
	ctx := context.Background()
	if err := store.EnsureDatabase(ctx, cfg); err != nil {
		t.Skipf("postgres unavailable, skipping: %v", err)
	}
	defer dropMigDB(t, cfg)

	pool, err := store.InitSchema(ctx, cfg)
	if err != nil {
		t.Fatalf("InitSchema fresh: %v", err)
	}
	if got := appliedMigrations(t, pool); got != 2 {
		t.Fatalf("fresh DB migration version = %d, want 2", got)
	}
	pool.Close()

	// Second boot path: InitSchema again is a no-op (no duplicate rows).
	pool2, err := store.InitSchema(ctx, cfg)
	if err != nil {
		t.Fatalf("InitSchema second: %v", err)
	}
	defer pool2.Close()
	if got := appliedMigrations(t, pool2); got != 2 {
		t.Fatalf("after second InitSchema version = %d, want 2", got)
	}
}

func TestMigrationsLegacyDatabaseUpgrades(t *testing.T) {
	cfg := migConfig(t)
	ctx := context.Background()
	if err := store.EnsureDatabase(ctx, cfg); err != nil {
		t.Skipf("postgres unavailable, skipping: %v", err)
	}
	defer dropMigDB(t, cfg)

	// Simulate a pre-runner, pre-rename database: baseline tables exist
	// under the legacy godoo_* names (intentional), the schema-version
	// marker exists, but there is no migrations table and one data row
	// that must survive the v2 rename untouched.
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable",
		cfg.DBUser, cfg.DBPassword, cfg.DBHost, cfg.DBPort, migTestDB)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect scratch: %v", err)
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS godoo_schema_version (
		version integer PRIMARY KEY, initialized_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatalf("legacy marker table: %v", err)
	}
	if _, err := conn.Exec(ctx,
		"INSERT INTO godoo_schema_version(version) VALUES(1) ON CONFLICT DO NOTHING"); err != nil {
		t.Fatalf("legacy marker row: %v", err)
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS godoo_records (
		model text NOT NULL, id bigint NOT NULL,
		data jsonb NOT NULL DEFAULT '{}'::jsonb, PRIMARY KEY (model, id))`); err != nil {
		t.Fatalf("legacy records table: %v", err)
	}
	if _, err := conn.Exec(ctx,
		"INSERT INTO godoo_records(model, id, data) VALUES('legacy.model', 42, '{\"name\":\"preserved\"}'::jsonb)"); err != nil {
		t.Fatalf("legacy data row: %v", err)
	}
	_ = conn.Close(ctx)

	pool, err := store.InitSchema(ctx, cfg)
	if err != nil {
		t.Fatalf("InitSchema legacy: %v", err)
	}
	defer pool.Close()
	if got := appliedMigrations(t, pool); got != 2 {
		t.Fatalf("legacy DB migrated to %d, want 2", got)
	}
	// The pre-rename row survived the rename into kisbook_records.
	var name string
	if err := pool.QueryRow(ctx,
		"SELECT data->>'name' FROM kisbook_records WHERE model='legacy.model' AND id=42").Scan(&name); err != nil {
		t.Fatalf("preserved row lookup: %v", err)
	}
	if name != "preserved" {
		t.Fatalf("preserved row name = %q, want preserved", name)
	}
	// No legacy tables remain.
	var legacy int
	if err := pool.QueryRow(ctx,
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='public' AND table_name LIKE 'godoo_%'").Scan(&legacy); err != nil {
		t.Fatalf("legacy table count: %v", err)
	}
	if legacy != 0 {
		t.Fatalf("%d legacy godoo_* tables remain after rename", legacy)
	}
}

func TestMigrationsRefusesNewerDB(t *testing.T) {
	cfg := migConfig(t)
	ctx := context.Background()
	if err := store.EnsureDatabase(ctx, cfg); err != nil {
		t.Skipf("postgres unavailable, skipping: %v", err)
	}
	defer dropMigDB(t, cfg)

	pool, err := store.InitSchema(ctx, cfg)
	if err != nil {
		t.Fatalf("InitSchema: %v", err)
	}
	if _, err := pool.Exec(ctx,
		"INSERT INTO kisbook_migrations(version, name) VALUES(999,'from_the_future')"); err != nil {
		t.Fatalf("seed future migration: %v", err)
	}
	pool.Close()

	if _, err := store.InitSchema(ctx, cfg); err == nil ||
		!strings.Contains(err.Error(), "newer than this binary") {
		t.Fatalf("InitSchema on newer DB: err=%v, want newer-than-binary refusal", err)
	}
}
