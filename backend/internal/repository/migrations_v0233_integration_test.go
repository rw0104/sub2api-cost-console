//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMigrationsRunner_Desktop0417Adds8KUsageAfter257(t *testing.T) {
	const (
		allow8K   = "254_allow_8k_image_usage.sql"
		lifecycle = "254_antigravity_manager_lifecycle.sql"
	)
	ctx := context.Background()
	db := newScratchMigrationDatabase(t, "upgrade_v0417")
	require.NoError(t, applyMigrationsFS(ctx, db, migrationsFSWithout(t, allow8K)))
	before := appliedMigrationChecksums(t, db)
	require.Contains(t, before, "253_group_image_price_8k.sql")
	require.Contains(t, before, lifecycle)
	require.Contains(t, before, "257_antigravity_usage_evidence.sql")
	require.NotContains(t, before, allow8K)

	// A v0.4.17 database accepts an 8K price but rejects the corresponding usage.
	checkMediaUsageConstraint(t, db, false)
	require.NoError(t, ApplyMigrations(ctx, db))
	after := appliedMigrationChecksums(t, db)
	require.Equal(t, []string{allow8K}, addedMigrations(before, after))
	for name, checksum := range before {
		require.Equal(t, checksum, after[name], name)
	}
	for _, database := range []*sql.DB{db, integrationDB} {
		history := appliedMigrationChecksums(t, database)
		require.Equal(t, after[allow8K], history[allow8K])
		require.Equal(t, before[lifecycle], history[lifecycle])
		checkMediaUsageConstraint(t, database, true)
	}
	require.NoError(t, ApplyMigrations(ctx, db))
	require.Equal(t, after, appliedMigrationChecksums(t, db))
}

func checkMediaUsageConstraint(t *testing.T, db *sql.DB, upgraded bool) {
	t.Helper()
	tx := scratchTx(t, db)
	var userID, keyID, accountID int64
	require.NoError(t, tx.QueryRow(`INSERT INTO users (email, password_hash)
		VALUES ('usage-8k@example.invalid', 'fixture') RETURNING id`).Scan(&userID))
	require.NoError(t, tx.QueryRow(`INSERT INTO api_keys (user_id, key, name)
		VALUES ($1, 'usage-8k-fixture', '8K') RETURNING id`, userID).Scan(&keyID))
	require.NoError(t, tx.QueryRow(`INSERT INTO accounts (name, platform, type)
		VALUES ('usage-8k', 'openai', 'apikey') RETURNING id`).Scan(&accountID))
	insert := func(size any, mode string, videos int) error {
		_, err := tx.Exec(`INSERT INTO usage_logs
			(user_id, api_key_id, account_id, model, image_count, image_size, billing_mode, video_count)
			VALUES ($1, $2, $3, 'fixture', 1, $4, $5, $6)`, userID, keyID, accountID, size, mode, videos)
		return err
	}
	require.NoError(t, insert("mixed", "image", 0))
	require.NoError(t, insert(nil, "video", 0))
	require.NoError(t, insert(nil, "token", 1))
	if !upgraded {
		require.ErrorContains(t, insert("8K", "image", 0), "usage_logs_image_billing_size_check")
		return
	}
	require.NoError(t, insert("8K", "image", 0))
	require.ErrorContains(t, insert("invalid", "image", 0), "usage_logs_image_billing_size_check")
}
