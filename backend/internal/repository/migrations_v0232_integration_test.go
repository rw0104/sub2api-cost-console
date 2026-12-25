//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMigrationsRunner_Desktop0416Adds8KPriceAfter257(t *testing.T) {
	const (
		price    = "253_group_image_price_8k.sql"
		batches  = "253_antigravity_manager_import_batches.sql"
		evidence = "257_antigravity_usage_evidence.sql"
	)
	ctx := context.Background()
	db := newScratchMigrationDatabase(t, "upgrade_v0416")
	require.NoError(t, applyMigrationsFS(ctx, db, migrationsFSWithout(t, price)))
	before := appliedMigrationChecksums(t, db)
	require.Contains(t, before, batches)
	require.Contains(t, before, evidence)
	require.NotContains(t, before, price)

	require.NoError(t, ApplyMigrations(ctx, db))
	after := appliedMigrationChecksums(t, db)
	require.Equal(t, []string{price}, addedMigrations(before, after))
	for filename, checksum := range before {
		require.Equal(t, checksum, after[filename], filename)
	}

	for _, database := range []*sql.DB{db, integrationDB} {
		var nullable, dataType string
		var precision, scale int
		err := database.QueryRowContext(ctx, `SELECT is_nullable, data_type, numeric_precision, numeric_scale
			FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'groups' AND column_name = 'image_price_8k'`).
			Scan(&nullable, &dataType, &precision, &scale)
		require.NoError(t, err)
		require.Equal(t, "YES", nullable)
		require.Equal(t, "numeric", dataType)
		require.Equal(t, 20, precision)
		require.Equal(t, 8, scale)
		require.Equal(t, after[price], appliedMigrationChecksums(t, database)[price])
	}
	require.NoError(t, ApplyMigrations(ctx, db))
	require.Equal(t, after, appliedMigrationChecksums(t, db))
}
