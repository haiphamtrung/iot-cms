package httpapi

import (
	"context"
	"crypto/rand"
	"database/sql"

	"github.com/haiphamtrung/iot-cms/api/internal/db"
)

type cryptoRand struct{}

func (cryptoRand) Read(b []byte) (int, error) { return rand.Read(b) }

// tenantTx = db.InTx (SET LOCAL app.tenant_id trong transaction).
func tenantTx(ctx context.Context, database *sql.DB, tenantID int64, fn func(q queryer) error) error {
	return db.InTx(ctx, database, tenantID, func(tx *sql.Tx) error {
		return fn(tx)
	})
}
