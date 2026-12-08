package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dukerupert/hiri/internal/store"
)

// DryRun keeps nothing fn writes, and hands back fn's own error untouched.
func TestDryRun_KeepsNothing(t *testing.T) {
	ctx := context.Background()
	id := uuid.New()
	_, err := testPool.Exec(ctx, `CREATE TABLE IF NOT EXISTS dry_run_probe (k text)`)
	require.NoError(t, err)
	t.Cleanup(func() { testPool.Exec(ctx, `DROP TABLE IF EXISTS dry_run_probe`) }) //nolint:errcheck

	err = store.DryRun(ctx, testPool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO dry_run_probe (k) VALUES ($1)`, "dry-run-"+id.String())
		return err
	})
	require.NoError(t, err)

	var n int
	require.NoError(t, testPool.QueryRow(ctx, `SELECT count(*) FROM dry_run_probe WHERE k = $1`, "dry-run-"+id.String()).Scan(&n))
	assert.Zero(t, n)

	want := assert.AnError
	assert.ErrorIs(t, store.DryRun(ctx, testPool, func(pgx.Tx) error { return want }), want)
}
