package postgres

import (
	"context"
	"embed"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zulandar/pebble/internal/backend"
)

//go:embed rbac/setup_roles.sql
var rbacFS embed.FS

// ServiceRoles lists the OS-isolated Linux service accounts configured by setup-roles.
var ServiceRoles = []string{
	"svc-orch",
	"svc-scrum",
	"svc-builder",
	"svc-qa",
	"svc-security",
	"svc-merger",
}

// SetupRolesResult reports the roles and tables configured by SetupRoles.
type SetupRolesResult struct {
	Roles     []string `json:"roles"`
	RLSTables []string `json:"rls_tables"`
}

// SetupRolesSQL returns the embedded idempotent RBAC & RLS setup SQL script.
func SetupRolesSQL() (string, error) {
	raw, err := rbacFS.ReadFile("rbac/setup_roles.sql")
	if err != nil {
		return "", fmt.Errorf("read embedded setup_roles.sql: %w", err)
	}
	return string(raw), nil
}

// SetupRolesDSN connects using dsn and idempotently configures roles, grants, and RLS policies.
func SetupRolesDSN(ctx context.Context, dsn string) (*SetupRolesResult, error) {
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
	return SetupRolesPool(ctx, pool)
}

// SetupRolesPool idempotently configures roles, grants, and RLS policies on pool.
func SetupRolesPool(ctx context.Context, pool *pgxpool.Pool) (*SetupRolesResult, error) {
	sqlText, err := SetupRolesSQL()
	if err != nil {
		return nil, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin setup-roles tx: %w", err)
	}
	if _, err := tx.Exec(ctx, sqlText); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("apply setup-roles SQL: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit setup-roles tx: %w", err)
	}
	return &SetupRolesResult{
		Roles:     append([]string(nil), ServiceRoles...),
		RLSTables: []string{"issues", "issue_turns", "issue_reviews", "rules", "adrs"},
	}, nil
}
