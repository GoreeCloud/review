package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// ErrSchema means the database schema is not exactly the one this build knows.
var ErrSchema = errors.New("review store schema mismatch")

type migration struct {
	version  int
	name     string
	checksum string
	sql      string
}

// loadMigrations returns the embedded migrations. Names are NNNN_title.sql with
// consecutive numbers from 0001; anything else is a build defect.
func loadMigrations(files fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(files, "migrations") // sorted by name
	if err != nil {
		return nil, err
	}
	list := make([]migration, 0, len(entries))
	for i, entry := range entries {
		if name := entry.Name(); len(name) < 6 || name[:5] != fmt.Sprintf("%04d_", i+1) {
			return nil, fmt.Errorf("%w: unexpected migration file %q", ErrSchema, name)
		}
		body, err := fs.ReadFile(files, "migrations/"+entry.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(body)
		list = append(list, migration{i + 1, entry.Name(), hex.EncodeToString(sum[:]), string(body)})
	}
	return list, nil
}

// migrationLock serializes concurrent migrators; the value is arbitrary but fixed.
const migrationLock = 7_263_114_501

const bootstrap = `
CREATE SCHEMA IF NOT EXISTS goreecloud_review;
CREATE TABLE IF NOT EXISTS goreecloud_review.schema_migrations (
    version    integer     PRIMARY KEY,
    name       text        NOT NULL,
    checksum   text        NOT NULL,
    applied_at timestamptz NOT NULL DEFAULT clock_timestamp()
)`

// Migrate brings the schema up to date in one transaction. Run it as the schema
// owner, never as the service role. It refuses a database whose applied
// migrations differ from this build, including one migrated by a newer build.
func Migrate(ctx context.Context, db *sql.DB) error {
	list, err := loadMigrations(migrationFiles)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(migrationLock)); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	if _, err := tx.ExecContext(ctx, bootstrap); err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	applied, err := checkApplied(ctx, tx, list)
	if err != nil {
		return err
	}
	for _, m := range list[applied:] {
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO goreecloud_review.schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
			m.version, m.name, m.checksum); err != nil {
			return fmt.Errorf("record migration %s: %w", m.name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}
	return nil
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// checkApplied returns how many migrations are applied, or ErrSchema unless they
// are an exact prefix of list.
func checkApplied(ctx context.Context, q querier, list []migration) (int, error) {
	rows, err := q.QueryContext(ctx, `SELECT version, name, checksum FROM goreecloud_review.schema_migrations ORDER BY version`)
	if err != nil {
		return 0, fmt.Errorf("read migrations: %w", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var m migration
		if err := rows.Scan(&m.version, &m.name, &m.checksum); err != nil {
			return 0, fmt.Errorf("read migrations: %w", err)
		}
		if n >= len(list) {
			return 0, fmt.Errorf("%w: migration %d is newer than this build", ErrSchema, m.version)
		}
		if want := list[n]; m.version != want.version || m.name != want.name || m.checksum != want.checksum {
			return 0, fmt.Errorf("%w: migration %d differs from this build", ErrSchema, m.version)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read migrations: %w", err)
	}
	return n, nil
}
