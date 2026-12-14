// Package db: pool Postgres + helper transaction có tenant context.
package db

import (
	"context"
	"database/sql"
	"fmt"
)

func Open(driverName, dsn string) (*sql.DB, error) {
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(context.Background()); err != nil {
		return nil, fmt.Errorf("ping: %w", err)
	}
	return db, nil
}

// InTx chạy fn trong 1 transaction và SET LOCAL app.tenant_id cho role iotcms_app.
// Fail-closed theo ADR-0003: tenantID phải > 0; fn lỗi thì rollback.
func InTx(ctx context.Context, db *sql.DB, tenantID int64, fn func(tx *sql.Tx) error) error {
	if tenantID <= 0 {
		return fmt.Errorf("db: tenant context required")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SELECT set_config('app.tenant_id', $1, true)", fmt.Sprint(tenantID)); err != nil {
		return fmt.Errorf("db: set tenant ctx: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
