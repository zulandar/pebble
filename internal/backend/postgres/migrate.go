package postgres

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zulandar/pebble/internal/backend"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migration represents an embedded SQL schema migration file.
type Migration struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	SQL     string `json:"-"`
}

// MigrateResult reports applied and already-applied migration versions.
type MigrateResult struct {
	Applied []string `json:"applied"`
	Skipped []string `json:"skipped"`
}

// EmbeddedMigrations loads and sorts all embedded SQL migration files.
func EmbeddedMigrations() ([]Migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	out := make([]Migration, 0, len(names))
	for _, name := range names {
		raw, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		version := strings.TrimSuffix(name, ".sql")
		out = append(out, Migration{
			Version: version,
			Name:    name,
			SQL:     string(raw),
		})
	}
	return out, nil
}

// MigrateDSN connects to PostgreSQL using dsn (including Unix socket peer auth) and runs all embedded migrations.
func MigrateDSN(ctx context.Context, dsn string) (*MigrateResult, error) {
	poolCfg, err := backend.ParsePGXPoolConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return MigratePool(ctx, pool)
}

// MigratePool idempotently applies all embedded SQL migrations against pool.
func MigratePool(ctx context.Context, pool *pgxpool.Pool) (*MigrateResult, error) {
	migs, err := EmbeddedMigrations()
	if err != nil {
		return nil, err
	}

	const createTableSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version    TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);`
	if _, err := pool.Exec(ctx, createTableSQL); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}

	rows, err := pool.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("query schema_migrations: %w", err)
	}
	appliedSet := make(map[string]bool)
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return nil, err
		}
		appliedSet[v] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	res := &MigrateResult{
		Applied: []string{},
		Skipped: []string{},
	}

	for _, m := range migs {
		if appliedSet[m.Version] {
			res.Skipped = append(res.Skipped, m.Version)
			continue
		}

		tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			return nil, fmt.Errorf("begin migration %s: %w", m.Version, err)
		}
		if _, err := tx.Exec(ctx, m.SQL); err != nil {
			_ = tx.Rollback(ctx)
			return nil, fmt.Errorf("apply migration %s: %w", m.Version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, m.Version); err != nil {
			_ = tx.Rollback(ctx)
			return nil, fmt.Errorf("record migration %s: %w", m.Version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit migration %s: %w", m.Version, err)
		}
		res.Applied = append(res.Applied, m.Version)
	}

	return res, nil
}
