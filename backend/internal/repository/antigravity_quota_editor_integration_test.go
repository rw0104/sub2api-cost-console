//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAntigravityAdminEditRejectsStaleCredentialsAfterRotation(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	original := f.activate(t)
	managed, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, original)
	require.NoError(t, err)
	require.True(t, managed)
	_, applied, rotated, err := f.refresh.PersistAntigravityManagerRefresh(ctx, original, map[string]any{
		"refresh_token": "SYNTHETIC_ROTATED_WHILE_EDITING", "access_token": "SYNTHETIC_ROTATED_ACCESS",
	}, lease)
	require.NoError(t, err)
	require.True(t, applied)
	stale := *original
	stale.Name = "outdated-editor"
	updater := f.repo.(service.AccountBillingSettingsRepository)
	err = updater.UpdateWithAccountBillingSettings(ctx, &stale, service.AccountBillingSettingsUpdate{
		AntigravityOriginal: original, SetName: true,
	})
	require.ErrorIs(t, err, service.ErrAntigravityManagerRefreshChanged)
	current, err := f.repo.GetByID(ctx, original.ID)
	require.NoError(t, err)
	require.Equal(t, rotated.Credentials, current.Credentials)
	require.Equal(t, original.Name, current.Name)
	require.True(t, current.IsActive() && current.Schedulable)
	update := *current
	update.Name = "current-editor"
	require.NoError(t, updater.UpdateWithAccountBillingSettings(ctx, &update, service.AccountBillingSettingsUpdate{
		AntigravityOriginal: current, SetName: true,
	}))
}

// The editor's policy-only operation must not overwrite a rotation that
// completed after the administrator opened the account form.
func TestAntigravityQuotaProtectionEditAfterTrustedRotation(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	opened := f.activate(t)
	var proof string
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT verification_id::text FROM antigravity_manager_account_lifecycle WHERE account_id=$1", opened.ID).Scan(&proof))
	managed, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, opened)
	require.NoError(t, err)
	require.True(t, managed)
	handled, applied, rotated, err := f.refresh.PersistAntigravityManagerRefresh(ctx, opened, map[string]any{
		"refresh_token": "SYNTHETIC_AFTER_EDITOR_OPENED", "access_token": "SYNTHETIC_NEW_ACCESS",
		"_token_version": int64(321123),
	}, lease)
	require.NoError(t, err)
	require.True(t, handled && applied)
	require.NotEqual(t, opened.GetCredential("refresh_token"), rotated.GetCredential("refresh_token"))
	policy := map[string]any{"mode": "observe", "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 600}
	n, err := f.repo.BulkUpdate(ctx, []int64{opened.ID}, service.AccountBulkUpdate{
		Extra: map[string]any{service.AntigravityQuotaProtectionKey: policy},
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	saved, err := f.repo.GetByID(ctx, opened.ID)
	require.NoError(t, err)
	require.Equal(t, rotated.Credentials, saved.Credentials)
	require.True(t, saved.Schedulable && saved.IsActive())
	configured, err := service.AntigravityQuotaProtectionPolicyFor(saved.Extra)
	require.NoError(t, err)
	require.Equal(t, "observe", configured.Mode)
	var state, savedProof string
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT state,verification_id::text FROM antigravity_manager_account_lifecycle WHERE account_id=$1", opened.ID).Scan(&state, &savedProof))
	require.Equal(t, "active_verified", state)
	require.Equal(t, proof, savedProof)
}
