package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/zulandar/pebble/internal/backend"
	"github.com/zulandar/pebble/internal/model"
)

// Listen subscribes to PostgreSQL `LISTEN pebble_events` on a dedicated connection from the pool
// and invokes handler for each decoded state-change Event until ctx is canceled or handler returns an error.
func (s *Store) Listen(ctx context.Context, handler func(model.Event) error) error {
	if s.pool == nil {
		return model.ErrValidation("postgres pool is not initialized")
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire listen connection: %w", err)
	}
	defer conn.Release()

	return listenConn(ctx, conn.Conn(), handler)
}

// ListenDSN opens a dedicated pgx connection (supporting Unix domain sockets & peer auth)
// and streams `pebble_events` notifications to handler until ctx is canceled.
func ListenDSN(ctx context.Context, dsn string, handler func(model.Event) error) error {
	poolCfg, err := backend.ParsePGXPoolConfig(dsn)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, poolCfg.ConnConfig)
	if err != nil {
		return fmt.Errorf("connect postgres for LISTEN: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	return listenConn(ctx, conn, handler)
}

func listenConn(ctx context.Context, conn *pgx.Conn, handler func(model.Event) error) error {
	if _, err := conn.Exec(ctx, "LISTEN "+EventChannel); err != nil {
		return fmt.Errorf("LISTEN %s: %w", EventChannel, err)
	}
	for {
		notif, err := conn.WaitForNotification(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return ctx.Err()
			}
			return fmt.Errorf("wait for %s notification: %w", EventChannel, err)
		}
		var ev model.Event
		if err := json.Unmarshal([]byte(notif.Payload), &ev); err != nil {
			ev = model.Event{Type: "raw", Status: notif.Payload}
		}
		if err := handler(ev); err != nil {
			return err
		}
	}
}
