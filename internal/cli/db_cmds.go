package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/backend/postgres"
	"github.com/zulandar/pebble/internal/model"
	"github.com/zulandar/pebble/internal/render"
)

func newDBCmd(app *App) *cobra.Command {
	dbCmd := &cobra.Command{
		Use:   "db",
		Short: "Manage PostgreSQL database schema migrations and RBAC/RLS roles",
	}

	dbCmd.AddCommand(
		newDBMigrateCmd(app),
		newDBSetupRolesCmd(app),
	)
	return dbCmd
}

func (a *App) resolvePostgresDSN(dsnFlag string) (string, error) {
	if dsnFlag != "" {
		return dsnFlag, nil
	}
	rc, err := backend.ResolveConfig(backend.ResolveOptions{
		WorkDir:             a.WorkDir,
		BackendOverride:     model.BackendPostgres,
		DatabaseURLOverride: a.DatabaseURL,
		ProjectOverride:     a.Project,
		Getenv:              a.getenv,
	})
	if err != nil {
		return "", err
	}
	return rc.DatabaseURL, nil
}

func newDBMigrateCmd(app *App) *cobra.Command {
	var databaseURL string

	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Apply embedded PostgreSQL schema migrations idempotently",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dsn, err := app.resolvePostgresDSN(databaseURL)
			if err != nil {
				return err
			}
			res, err := postgres.MigrateDSN(cmd.Context(), dsn)
			if err != nil {
				return err
			}
			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}
			fmt.Fprintf(app.Out, "Migrations complete: %d applied, %d skipped\n", len(res.Applied), len(res.Skipped))
			for _, v := range res.Applied {
				fmt.Fprintf(app.Out, "  + %s\n", v)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&databaseURL, "database-url", "", "PostgreSQL DSN override (defaults to PEBBLE_DATABASE_URL)")
	return cmd
}

func newDBSetupRolesCmd(app *App) *cobra.Command {
	var databaseURL string

	cmd := &cobra.Command{
		Use:   "setup-roles",
		Short: "Provision PostgreSQL service roles, least-privilege grants, and Row-Level Security (RLS) policies idempotently",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dsn, err := app.resolvePostgresDSN(databaseURL)
			if err != nil {
				return err
			}
			res, err := postgres.SetupRolesDSN(cmd.Context(), dsn)
			if err != nil {
				return err
			}
			if app.JSON {
				return render.WriteJSON(app.Out, res)
			}
			fmt.Fprintf(app.Out, "Configured %d roles and RLS on %d tables\n", len(res.Roles), len(res.RLSTables))
			return nil
		},
	}

	cmd.Flags().StringVar(&databaseURL, "database-url", "", "PostgreSQL DSN override (defaults to PEBBLE_DATABASE_URL)")
	return cmd
}
