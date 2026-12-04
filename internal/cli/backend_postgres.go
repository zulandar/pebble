package cli

import (
	"context"

	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/backend/postgres"
)

func init() {
	defaultPostgresOpener = func(ctx context.Context, rc *backend.ResolvedConfig) (backend.Store, error) {
		return postgres.Open(ctx, rc)
	}
}
