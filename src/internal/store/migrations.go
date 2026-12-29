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
//   - Pre-rename databases (v1 applied under the old godoo_* names,
//     see renameLegacyTablesUp) are renamed to kisbook_* by v2 and
//     converge in place: rows are never copied or dropped.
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
	{2, "rename_legacy_tables", renameLegacyTablesUp},
}

func maxMigrationVersion() int {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}

// baselineUp is the shipped v1 DDL, preserved verbatim (pre-rename
// godoo_* names): databases that already applied it hold those tables,
// and v2 renames them in place. Do not "modernize" the names here.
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

// renameLegacyTablesUp (v2) renames the pre-rename data tables and
// their indexes to kisbook_*. ALTER TABLE RENAME preserves every row
// (and, in PostgreSQL, dependent objects); IF EXISTS keeps the fresh
// path (baseline just created the tables in this same tx) and the
// already-renamed path safe. Legacy names below are intentional.
func renameLegacyTablesUp(ctx context.Context, tx pgx.Tx) error {
	for _, stmt := range []string{
		`ALTER TABLE IF EXISTS godoo_records RENAME TO kisbook_records`,
		`ALTER TABLE IF EXISTS godoo_counters RENAME TO kisbook_counters`,
		`ALTER TABLE IF EXISTS godoo_sequences RENAME TO kisbook_sequences`,
		`ALTER INDEX IF EXISTS godoo_records_model_idx RENAME TO kisbook_records_model_idx`,
		`ALTER INDEX IF EXISTS godoo_ir_model_data_unique RENAME TO kisbook_ir_model_data_unique`,
		`ALTER INDEX IF EXISTS godoo_records_pkey RENAME TO kisbook_records_pkey`,
		`ALTER INDEX IF EXISTS godoo_counters_pkey RENAME TO kisbook_counters_pkey`,
		`ALTER INDEX IF EXISTS godoo_sequences_pkey RENAME TO kisbook_sequences_pkey`,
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
	rows, err := tx.Query(ctx, "SELECT id, data FROM kisbook_records WHERE model=$1 ORDER BY id", model)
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
		if _, err := tx.Exec(ctx, "UPDATE kisbook_records SET data=$3::jsonb WHERE model=$1 AND id=$2",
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
	tableExists := func(name string) (bool, error) {
		var exists bool
		err := tx.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", name).Scan(&exists)
		return exists, err
	}
	// Bookkeeping bootstrap: a pre-rename database still records in
	// godoo_migrations until v2 has run (renamed below, after the loop);
	// fresh and already-renamed databases use kisbook_migrations.
	hasMig, err := tableExists("kisbook_migrations")
	if err != nil {
		return fmt.Errorf("probe migrations table: %w", err)
	}
	hasLegacyMig, err := tableExists("godoo_migrations")
	if err != nil {
		return fmt.Errorf("probe legacy migrations table: %w", err)
	}
	migTable := "kisbook_migrations"
	legacyMig := hasLegacyMig && !hasMig
	if legacyMig {
		migTable = "godoo_migrations"
	} else if !hasMig {
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS kisbook_migrations (
			version integer PRIMARY KEY,
			name text NOT NULL,
			applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return fmt.Errorf("create migrations table: %w", err)
		}
	}
	var applied int
	if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(version),0) FROM "+migTable).Scan(&applied); err != nil {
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
			"INSERT INTO "+migTable+"(version, name) VALUES($1,$2) ON CONFLICT DO NOTHING",
			mg.version, mg.name); err != nil {
			return fmt.Errorf("record migration v%d: %w", mg.version, err)
		}
	}
	// Post-loop bookkeeping rename for pre-rename databases: v2 is now
	// recorded, so godoo_migrations / godoo_schema_version can become
	// kisbook_* (baseline created godoo_schema_version on fresh DBs too).
	if legacyMig {
		if _, err := tx.Exec(ctx, "ALTER TABLE godoo_migrations RENAME TO kisbook_migrations"); err != nil {
			return fmt.Errorf("rename legacy migrations table: %w", err)
		}
		if _, err := tx.Exec(ctx, "ALTER INDEX IF EXISTS godoo_migrations_pkey RENAME TO kisbook_migrations_pkey"); err != nil {
			return fmt.Errorf("rename legacy migrations index: %w", err)
		}
	}
	hasSchema, err := tableExists("kisbook_schema_version")
	if err != nil {
		return fmt.Errorf("probe schema version table: %w", err)
	}
	if !hasSchema {
		if _, err := tx.Exec(ctx, "ALTER TABLE IF EXISTS godoo_schema_version RENAME TO kisbook_schema_version"); err != nil {
			return fmt.Errorf("rename legacy schema version table: %w", err)
		}
		if _, err := tx.Exec(ctx, "ALTER INDEX IF EXISTS godoo_schema_version_pkey RENAME TO kisbook_schema_version_pkey"); err != nil {
			return fmt.Errorf("rename legacy schema version index: %w", err)
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS kisbook_schema_version (
			version integer PRIMARY KEY,
			initialized_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return fmt.Errorf("create schema version table: %w", err)
		}
	}
	// Backward-compat marker (pre-runner databases/tools read it).
	if _, err := tx.Exec(ctx,
		"INSERT INTO kisbook_schema_version(version) VALUES($1) ON CONFLICT DO NOTHING",
		SchemaVersion); err != nil {
		return fmt.Errorf("record schema version marker: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migrations: %w", err)
	}
	return nil
}
