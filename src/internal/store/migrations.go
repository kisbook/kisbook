package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema migrations (F7.4). The generic JSONB schema changes rarely:
// module/field changes are registry-driven (recompile+reboot), so most
// schema evolution is additive DDL (indexes, new tables) plus the
// occasional JSONB backfill. Every change from v1 onward goes through
// this ordered, recorded, advisory-locked runner instead of ad-hoc
// CREATE IF NOT EXISTS statements in InitSchema.
//
// Invariants:
//   - Fresh databases run baseline (v1) then all pending migrations.
//   - Pre-runner databases (godoo_schema_version marker but no
//     godoo_migrations rows) are treated as v1: baseline DDL is
//     IF NOT EXISTS-idempotent, so re-running it is a no-op, then the
//     v1 row is recorded retroactively.
//   - A database newer than the binary refuses to boot (clear error)
//     rather than running against an unknown shape.
//   - No downgrades: restore from backup (each migration comment notes
//     any data it destroys).

type migration struct {
	version int
	name    string
	up      func(ctx context.Context, tx pgx.Tx) error
}

// migrations is the ordered migration list; versions must be contiguous
// and ascending. Append-only: never edit a shipped migration.
var migrations = []migration{
	{1, "baseline", baselineUp},
}

func maxMigrationVersion() int {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}

func baselineUp(ctx context.Context, tx pgx.Tx) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS godoo_schema_version (
			version integer PRIMARY KEY,
			initialized_at timestamptz NOT NULL DEFAULT now())`,
		`CREATE TABLE IF NOT EXISTS godoo_records (
			model text NOT NULL,
			id bigint NOT NULL,
			data jsonb NOT NULL DEFAULT '{}'::jsonb,
			PRIMARY KEY (model, id))`,
		`CREATE INDEX IF NOT EXISTS godoo_records_model_idx ON godoo_records(model)`,
		`CREATE TABLE IF NOT EXISTS godoo_counters (
			model text PRIMARY KEY,
			next_id bigint NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS godoo_sequences (
			code text PRIMARY KEY,
			value bigint NOT NULL)`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// rewriteRecords is the JSONB backfill helper for future migrations:
// it calls transform for every record of model (id order) inside tx and
// writes back those the transform changes. transform returns
// (newData, changed). Keep future transforms allocation-light; tables
// are JSONB-sized today (single tx is fine at current scale).
func rewriteRecords(ctx context.Context, tx pgx.Tx, model string, transform func(id int, data map[string]any) (map[string]any, bool)) error {
	rows, err := tx.Query(ctx, "SELECT id, data FROM godoo_records WHERE model=$1 ORDER BY id", model)
	if err != nil {
		return err
	}
	type pending struct {
		id   int64
		data map[string]any
	}
	var updates []pending
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		data, err := decodeAttrs(raw)
		if err != nil {
			continue
		}
		if out, changed := transform(int(id), data); changed {
			updates = append(updates, pending{id, out})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, u := range updates {
		enc, err := json.Marshal(u.data)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE godoo_records SET data=$3::jsonb WHERE model=$1 AND id=$2",
			model, u.id, string(enc)); err != nil {
			return err
		}
	}
	return nil
}

// runMigrations applies pending schema migrations in one transaction
// under a session advisory lock (concurrent boots serialize instead of
// racing DDL). The xmlid unique expression index stays best-effort
// outside the tx (see InitSchema history: duplicates must not block
// boot, and a failed statement would poison the tx).
func runMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(727271)"); err != nil {
		return fmt.Errorf("migration lock: %w", err)
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS godoo_migrations (
		version integer PRIMARY KEY,
		name text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("create migrations table: %w", err)
	}
	var applied int
	if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(version),0) FROM godoo_migrations").Scan(&applied); err != nil {
		return fmt.Errorf("read applied migrations: %w", err)
	}
	if applied > maxMigrationVersion() {
		return fmt.Errorf("database schema version %d is newer than this binary (%d); upgrade the binary or restore a backup",
			applied, maxMigrationVersion())
	}
	for _, mg := range migrations {
		if mg.version <= applied {
			continue
		}
		if err := mg.up(ctx, tx); err != nil {
			return fmt.Errorf("migration v%d %s: %w", mg.version, mg.name, err)
		}
		if _, err := tx.Exec(ctx,
			"INSERT INTO godoo_migrations(version, name) VALUES($1,$2) ON CONFLICT DO NOTHING",
			mg.version, mg.name); err != nil {
			return fmt.Errorf("record migration v%d: %w", mg.version, err)
		}
	}
	// Backward-compat marker (pre-runner databases/tools read it).
	if _, err := tx.Exec(ctx,
		"INSERT INTO godoo_schema_version(version) VALUES($1) ON CONFLICT DO NOTHING",
		SchemaVersion); err != nil {
		return fmt.Errorf("record schema version marker: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migrations: %w", err)
	}
	return nil
}
