//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func newQuotaProtectionAccount(t *testing.T) (*accountRepository, *service.Account) {
	t.Helper()
	repo := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
	ctx := context.Background()
	account := &service.Account{
		Name: "quota-" + uuid.NewString(), Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
		Credentials: map[string]any{"access_token": "SYNTHETIC_ONLY", "model_mapping": map[string]any{"alias": "gemini-3-flash", "independent": "claude-test"}},
		Extra:       map[string]any{service.AntigravityQuotaProtectionKey: map[string]any{"mode": "enforce", "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 600}, service.AntigravityQuotaSnapshotKey: map[string]any{"forged": true}},
	}
	require.NoError(t, repo.Create(ctx, account))
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM scheduler_outbox WHERE account_id=$1", account.ID)
		require.NoError(t, err)
		_, err = integrationDB.Exec("DELETE FROM accounts WHERE id=$1", account.ID)
		require.NoError(t, err)
	})
	got, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NotContains(t, got.Extra, service.AntigravityQuotaSnapshotKey)
	return repo, got
}

func TestAntigravityQuotaProtectionProductionPersistenceAndProjection(t *testing.T) {
	ctx := context.Background()
	repo, account := newQuotaProtectionAccount(t)
	due, err := repo.ListDueAntigravityQuotaProtectionAccounts(ctx, 64)
	require.NoError(t, err)
	ids := make([]int64, 0, len(due))
	for _, a := range due {
		ids = append(ids, a.ID)
	}
	require.Contains(t, ids, account.ID)
	// The scheduler coalesces outstanding account_changed events. Simulate
	// consumption of the original creation before asserting a new publication.
	_, err = integrationDB.Exec("DELETE FROM scheduler_outbox WHERE account_id=$1", account.ID)
	require.NoError(t, err)
	lease, _, err := repo.ClaimAntigravityQuotaRefresh(ctx, account, false)
	require.NoError(t, err)
	require.NotEmpty(t, lease)
	now := time.Now().UTC()
	usage := &service.UsageInfo{UpdatedAt: &now, SubscriptionTier: "PRO", AntigravityQuota: map[string]*service.AntigravityModelQuota{"gemini-3-flash": {Utilization: 96}}}
	require.NoError(t, repo.FinishAntigravityQuotaRefresh(ctx, account, lease, usage))
	got, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, got.UpdatedAt.Equal(account.UpdatedAt), "quota observation must not invalidate a verification receipt")
	require.False(t, got.IsSchedulableForModel("alias"))
	require.True(t, got.IsSchedulableForModel("independent"))
	projected := buildSchedulerMetadataAccount(*got)
	require.False(t, projected.IsSchedulableForModel("alias"))
	require.True(t, projected.IsSchedulableForModel("independent"))
	freshLease, cached, err := repo.ClaimAntigravityQuotaRefresh(ctx, account, false)
	require.NoError(t, err)
	require.Empty(t, freshLease)
	require.NotNil(t, cached)
	require.Equal(t, "PRO", cached.SubscriptionTier)
	require.Equal(t, 96.0, cached.AntigravityQuota["gemini-3-flash"].Utilization)
	var raw string
	require.NoError(t, integrationDB.QueryRow("SELECT usage_json::text FROM antigravity_quota_refresh WHERE account_id=$1", account.ID).Scan(&raw))
	require.NotContains(t, raw, "SYNTHETIC_ONLY")
	var outboxCount int
	require.NoError(t, integrationDB.QueryRow("SELECT count(*) FROM scheduler_outbox WHERE account_id=$1", account.ID).Scan(&outboxCount))
	require.Equal(t, 1, outboxCount)
	// Full editor form carries an older or malicious copy. The newer locked
	// server sample must survive, just as for partial and bulk edits.
	forged := map[string]any{"observed_at": now.Format(time.RFC3339Nano), "models": map[string]any{}}
	account.Extra[service.AntigravityQuotaSnapshotKey] = forged
	account.Name = "edited"
	require.NoError(t, repo.Update(ctx, account))
	require.NoError(t, repo.UpdateExtra(ctx, account.ID, map[string]any{service.AntigravityQuotaSnapshotKey: forged}))
	_, err = repo.BulkUpdate(ctx, []int64{account.ID}, service.AccountBulkUpdate{Extra: map[string]any{service.AntigravityQuotaSnapshotKey: forged, "other_setting": true}})
	require.NoError(t, err)
	got, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, got.Extra["other_setting"].(bool))
	require.False(t, got.IsSchedulableForModel("alias"))
	require.Error(t, repo.UpdateExtra(ctx, account.ID, map[string]any{service.AntigravityQuotaProtectionKey: map[string]any{"mode": "enforce", "reserve_percent": 20, "resume_percent": 10, "max_age_seconds": 600}}))
	require.NoError(t, repo.UpdateExtra(ctx, account.ID, map[string]any{service.AntigravityQuotaProtectionKey: map[string]any{"mode": "off"}}))
	got, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, got.IsSchedulableForModel("alias"))
	due, err = repo.ListDueAntigravityQuotaProtectionAccounts(ctx, 64)
	require.NoError(t, err)
	for _, a := range due {
		require.NotEqual(t, account.ID, a.ID)
	}
	require.NotContains(t, got.Extra, service.AntigravityQuotaSnapshotKey)
	require.NoError(t, repo.UpdateExtra(ctx, account.ID, map[string]any{
		service.AntigravityQuotaProtectionKey: map[string]any{"mode": "enforce", "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 600},
	}))
	reenabled, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.True(t, reenabled.IsSchedulableForModel("alias"), "a new policy session must not inherit the previous latch")
	require.NotContains(t, reenabled.Extra, service.AntigravityQuotaSnapshotKey)
}

func TestAntigravityQuotaProtectionConcurrentLeaseAndStaleCallback(t *testing.T) {
	ctx := context.Background()
	repo, account := newQuotaProtectionAccount(t)
	var wg sync.WaitGroup
	leases := make([]string, 8)
	errs := make([]error, len(leases))
	for i := range leases {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			other := newAccountRepositoryWithSQL(integrationEntClient, integrationDB, nil)
			leases[index], _, errs[index] = other.ClaimAntigravityQuotaRefresh(ctx, account, true)
		}(i)
	}
	wg.Wait()
	var active string
	for i, lease := range leases {
		require.NoError(t, errs[i])
		if lease != "" {
			require.Empty(t, active)
			active = lease
		}
	}
	require.NotEmpty(t, active)
	_, err := integrationDB.Exec("UPDATE antigravity_quota_refresh SET lease_until=NOW()-INTERVAL '1 second',next_refresh_at=NOW()-INTERVAL '1 second' WHERE account_id=$1", account.ID)
	require.NoError(t, err)
	next, _, err := repo.ClaimAntigravityQuotaRefresh(ctx, account, false)
	require.NoError(t, err)
	require.NotEmpty(t, next)
	require.NotEqual(t, active, next)
	now := time.Now().UTC()
	usage := &service.UsageInfo{UpdatedAt: &now, AntigravityQuota: map[string]*service.AntigravityModelQuota{"gemini-3-flash": {Utilization: 96}}}
	require.NoError(t, repo.FinishAntigravityQuotaRefresh(ctx, account, active, usage))
	current, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NotContains(t, current.Extra, service.AntigravityQuotaSnapshotKey)
	require.NoError(t, repo.FinishAntigravityQuotaRefresh(ctx, account, next, nil))
	var failures int
	var backedOff bool
	require.NoError(t, integrationDB.QueryRow("SELECT failures,next_refresh_at>NOW(),lease_id IS NULL FROM antigravity_quota_refresh WHERE account_id=$1", account.ID).Scan(&failures, &backedOff, new(bool)))
	require.Equal(t, 1, failures)
	require.True(t, backedOff)
	_, err = integrationDB.Exec("UPDATE antigravity_quota_refresh SET next_refresh_at=NOW()-INTERVAL '1 second' WHERE account_id=$1", account.ID)
	require.NoError(t, err)
	late, _, err := repo.ClaimAntigravityQuotaRefresh(ctx, account, false)
	require.NoError(t, err)
	require.NotEmpty(t, late)
	newer := map[string]any{"access_token": "SYNTHETIC_ROTATED", "project_id": "new-project"}
	data, err := json.Marshal(newer)
	require.NoError(t, err)
	_, err = integrationDB.Exec("UPDATE accounts SET credentials=$2::jsonb WHERE id=$1", account.ID, string(data))
	require.NoError(t, err)
	require.NoError(t, repo.FinishAntigravityQuotaRefresh(ctx, account, late, usage))
	current, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NotContains(t, current.Extra, service.AntigravityQuotaSnapshotKey)
}

func TestAntigravityQuotaProtectionProxyAndIdentityChanges(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, true)
	repo := f.repo.(*accountRepository)
	account := f.activate(t)
	require.NoError(t, repo.UpdateExtra(ctx, account.ID, map[string]any{service.AntigravityQuotaProtectionKey: map[string]any{"mode": "enforce", "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 600}}))
	account, err := repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	lease, _, err := repo.ClaimAntigravityQuotaRefresh(ctx, account, false)
	require.NoError(t, err)
	require.NotEmpty(t, lease)
	now := time.Now().UTC()
	usage := &service.UsageInfo{UpdatedAt: &now, AntigravityQuota: map[string]*service.AntigravityModelQuota{"gemini-3-flash": {Utilization: 96}}}
	require.NoError(t, repo.FinishAntigravityQuotaRefresh(ctx, account, lease, usage))
	account, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Contains(t, account.Extra, service.AntigravityQuotaSnapshotKey)
	_, refreshLease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, account)
	require.NoError(t, err)
	_, applied, durable, err := f.refresh.PersistAntigravityManagerRefresh(ctx, account, map[string]any{
		"access_token": "SYNTHETIC_NEW_ACCESS", "refresh_token": "SYNTHETIC_NEW_REFRESH",
	}, refreshLease)
	require.NoError(t, err)
	require.True(t, applied)
	require.Contains(t, durable.Extra, service.AntigravityQuotaSnapshotKey, "trusted token-only rotation must retain a valid reserve")
	_, err = integrationDB.Exec("UPDATE proxies SET port=port+1 WHERE id=$1", *account.ProxyID)
	require.NoError(t, err)
	account, err = repo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.NotContains(t, account.Extra, service.AntigravityQuotaSnapshotKey)
	require.False(t, account.Schedulable)
	var cacheRows int
	require.NoError(t, integrationDB.QueryRow("SELECT COUNT(*) FROM antigravity_quota_refresh WHERE account_id=$1", account.ID).Scan(&cacheRows))
	require.Zero(t, cacheRows)
}
