//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// Existing shared fixtures represent legacy accounts without lifecycle rows.
// Explicitly declare that fact rather than weakening the production boundary.
func (*mockAccountRepoForGemini) BeginAntigravityManagerRefresh(context.Context, *Account) (bool, string, error) {
	return false, "", nil
}

func (*mockAccountRepoForGemini) PersistAntigravityManagerRefresh(context.Context, *Account, map[string]any, string) (bool, bool, *Account, error) {
	return false, false, nil, errors.New("unexpected trusted persistence on a legacy test fixture")
}

func (*mockAccountRepoForGemini) ReleaseAntigravityManagerRefresh(context.Context, int64, string) error {
	return errors.New("unexpected trusted release on a legacy test fixture")
}

func (*mockAccountRepoForGemini) CheckAntigravityManagerEligibility(context.Context, int64) (bool, bool, error) {
	return false, true, nil
}

type antigravityManagedRefreshRepo struct {
	mockAccountRepoForGemini
	mu              sync.Mutex
	account         *Account
	managed         bool
	allowed         bool
	held            bool
	beginErr        error
	casMiss         bool
	disableOnSave   bool
	beginCalls      int
	persistCalls    int
	releaseCalls    int
	legacyWrites    int
	stateWrites     int
	extraWrites     int
	persistCtxErr   error
	persistDeadline time.Time
	releaseCtxErr   error
}

func antigravityManagedRefreshFixture() (*antigravityManagedRefreshRepo, *Account) {
	account := &Account{ID: 81, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "SYNTHETIC_ACCESS_OLD", "refresh_token": "SYNTHETIC_REFRESH_OLD", "expires_at": time.Now().Add(-time.Minute).Unix(), "project_id": "synthetic-project"},
		Extra:       map[string]any{antigravityForceTokenRefreshExtraKey: true},
	}
	return &antigravityManagedRefreshRepo{account: snapshotOAuthRefreshAccount(account), managed: true, allowed: true}, account
}

func (r *antigravityManagedRefreshRepo) GetByID(context.Context, int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return snapshotOAuthRefreshAccount(r.account), nil
}

func (r *antigravityManagedRefreshRepo) BeginAntigravityManagerRefresh(_ context.Context, _ *Account) (bool, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.beginCalls++
	if !r.managed {
		return false, "", nil
	}
	if r.beginErr != nil {
		return true, "", r.beginErr
	}
	if r.held {
		return true, "", ErrAntigravityManagerRefreshBusy
	}
	r.held = true
	return true, "test-lease", nil
}

func (r *antigravityManagedRefreshRepo) PersistAntigravityManagerRefresh(ctx context.Context, _ *Account, replacement map[string]any, lease string) (bool, bool, *Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.persistCalls++
	r.persistCtxErr = ctx.Err()
	r.persistDeadline, _ = ctx.Deadline()
	if !r.held || lease != "test-lease" {
		return true, false, nil, ErrAntigravityManagerRefreshChanged
	}
	if r.disableOnSave {
		r.account.Status, r.account.Schedulable = "inactive", false
	}
	if r.casMiss {
		return true, false, snapshotOAuthRefreshAccount(r.account), nil
	}
	r.account.Credentials = shallowCopyMap(replacement)
	return true, true, snapshotOAuthRefreshAccount(r.account), nil
}

func (r *antigravityManagedRefreshRepo) ReleaseAntigravityManagerRefresh(ctx context.Context, _ int64, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseCalls++
	r.releaseCtxErr = ctx.Err()
	r.held = false
	return nil
}

func (r *antigravityManagedRefreshRepo) CheckAntigravityManagerEligibility(context.Context, int64) (bool, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.managed, !r.managed || (r.allowed && r.account.IsActive() && r.account.Schedulable), nil
}

func (r *antigravityManagedRefreshRepo) UpdateCredentials(_ context.Context, _ int64, values map[string]any) error {
	r.legacyWrites++
	r.account.Credentials = shallowCopyMap(values)
	return nil
}

func (r *antigravityManagedRefreshRepo) SetError(context.Context, int64, string) error {
	r.stateWrites++
	return nil
}

func (r *antigravityManagedRefreshRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	r.stateWrites++
	return nil
}

func (r *antigravityManagedRefreshRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	r.extraWrites++
	return nil
}

func antigravityRefreshReplacement() map[string]any {
	return map[string]any{"access_token": "SYNTHETIC_ACCESS_NEW", "refresh_token": "SYNTHETIC_REFRESH_NEW", "expires_at": time.Now().Add(time.Hour).Unix()}
}

func TestAntigravityManagerRefreshClaimsBeforeNetworkAndPublishesDurable(t *testing.T) {
	repo, account := antigravityManagedRefreshFixture()
	executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement(), onRefresh: func() { require.True(t, repo.held); require.Equal(t, 1, repo.beginCalls) }}
	result, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, executor, time.Hour)
	require.NoError(t, err)
	require.True(t, result.TrustedAntigravity)
	require.True(t, result.Refreshed)
	require.Equal(t, repo.account.Credentials, result.NewCredentials)
	require.Equal(t, 1, repo.persistCalls)
	require.Equal(t, 1, repo.releaseCalls)
	require.Zero(t, repo.legacyWrites)
}

func TestAntigravityManagerRefreshPreventsDoubleConsumptionAcrossAPIInstances(t *testing.T) {
	repo, account := antigravityManagedRefreshFixture()
	started, finish := make(chan struct{}), make(chan struct{})
	first := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement(), onRefresh: func() { close(started); <-finish }}
	done := make(chan error, 1)
	go func() {
		_, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, first, time.Hour)
		done <- err
	}()
	<-started
	second := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement()}
	_, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, second, time.Hour)
	require.ErrorIs(t, err, ErrAntigravityManagerRefreshBusy)
	require.Zero(t, second.refreshCalls)
	close(finish)
	require.NoError(t, <-done)
	require.Equal(t, 1, first.refreshCalls)
}

func TestAntigravityManagerRefreshCASMissNeverUsesLegacyWriterOrOldToken(t *testing.T) {
	for _, replacementExists := range []bool{false, true} {
		repo, account := antigravityManagedRefreshFixture()
		repo.casMiss = true
		executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement()}
		if replacementExists {
			executor.onRefresh = func() {
				repo.account.Credentials = map[string]any{"access_token": "SYNTHETIC_ADMIN_NEW", "refresh_token": "SYNTHETIC_ADMIN_REFRESH"}
			}
		}
		result, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, executor, time.Hour)
		require.False(t, result.Refreshed)
		if replacementExists {
			require.NoError(t, err)
			require.Equal(t, "SYNTHETIC_ADMIN_NEW", result.Account.GetCredential("access_token"))
		} else {
			require.ErrorIs(t, err, ErrAntigravityManagerRefreshChanged)
		}
		require.Zero(t, repo.legacyWrites)
	}
}

func TestAntigravityManagerRefreshPersistsAfterCancellationWithoutResumingRequest(t *testing.T) {
	repo, account := antigravityManagedRefreshFixture()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cache := &refreshAPICacheStub{lockResult: true}
	executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement(), onRefresh: cancel}
	result, err := NewOAuthRefreshAPI(repo, cache).RefreshIfNeeded(ctx, account, executor, time.Hour)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, result.Refreshed)
	require.Equal(t, "SYNTHETIC_REFRESH_NEW", repo.account.GetCredential("refresh_token"))
	require.NoError(t, repo.persistCtxErr)
	require.NoError(t, repo.releaseCtxErr)
	require.WithinDuration(t, time.Now().Add(5*time.Second), repo.persistDeadline, time.Second)
	require.Equal(t, 1, cache.deleteCalls)
	require.NoError(t, cache.deleteCtxErr)
}

func TestAntigravityManagerRefreshManualDisablePersistsRotationButBlocksForward(t *testing.T) {
	repo, account := antigravityManagedRefreshFixture()
	repo.disableOnSave = true
	executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement()}
	result, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, executor, time.Hour)
	require.ErrorIs(t, err, ErrAntigravityManagerVerificationRequired)
	require.True(t, result.Refreshed)
	require.Equal(t, "inactive", result.Account.Status)
	require.False(t, result.Account.Schedulable)
	require.Equal(t, "SYNTHETIC_REFRESH_NEW", result.Account.GetCredential("refresh_token"))
	require.Zero(t, repo.stateWrites)
}

func TestAntigravityManagerRefreshLegacyAndOtherPlatformFallback(t *testing.T) {
	for _, platform := range []string{PlatformAntigravity, PlatformAnthropic} {
		repo, account := antigravityManagedRefreshFixture()
		repo.managed = false
		repo.account.Platform, account.Platform = platform, platform
		executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement()}
		result, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, executor, time.Hour)
		require.NoError(t, err)
		require.False(t, result.TrustedAntigravity)
		require.Equal(t, 1, repo.legacyWrites)
		require.Zero(t, repo.persistCalls)
		if platform == PlatformAnthropic {
			require.Zero(t, repo.beginCalls)
		}
	}
}

func TestAntigravityManagerRefreshBackgroundContainsFailureAndSkipsLegacyActions(t *testing.T) {
	for _, unified := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy_branch", true: "unified_api"}[unified], func(t *testing.T) {
			repo, account := antigravityManagedRefreshFixture()
			service := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 3}}, nil)
			executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement()}
			if unified {
				service.refreshAPI = NewOAuthRefreshAPI(repo, nil)
			} else {
				service.refreshAPI = nil
			}
			require.NoError(t, service.refreshWithRetry(context.Background(), account, executor, executor, time.Hour))
			require.Equal(t, 1, repo.persistCalls)
			require.Zero(t, repo.extraWrites, "trusted refresh must not run old recovery/privacy actions")
			require.Zero(t, repo.legacyWrites)
			repo.beginErr = ErrAntigravityManagerVerificationRequired
			before := executor.refreshCalls
			err := service.refreshWithRetry(context.Background(), account, executor, executor, time.Hour)
			require.Error(t, err)
			require.True(t, isProviderScopedTerminalRefreshError(err))
			require.Equal(t, before, executor.refreshCalls)
			require.Zero(t, repo.stateWrites)
		})
	}
}

func TestAntigravityManagerRefreshManualUsesOnlyRefreshAndRejectsPending(t *testing.T) {
	repo, _ := antigravityManagedRefreshFixture()
	client, _ := antigravityVerificationFixture()
	factoryCalls := 0
	factory := func(*Account) (AntigravityManagerVerificationClient, error) { factoryCalls++; return client, nil }
	repo.beginErr = ErrAntigravityManagerVerificationRequired
	handled, _, err := refreshAntigravityManagerAccountCredentials(context.Background(), repo, 81, factory)
	require.True(t, handled)
	require.ErrorIs(t, err, ErrAntigravityManagerVerificationRequired)
	require.Zero(t, factoryCalls)
	repo.beginErr = nil
	handled, durable, err := refreshAntigravityManagerAccountCredentials(context.Background(), repo, 81, factory)
	require.True(t, handled)
	require.NoError(t, err)
	require.Equal(t, []string{"refresh"}, client.calls)
	require.Equal(t, "SYNTHETIC_REFRESH_ROTATED", durable.GetCredential("refresh_token"))
	repo.managed = false
	handled, _, err = refreshAntigravityManagerAccountCredentials(context.Background(), repo, 81, factory)
	require.False(t, handled)
	require.NoError(t, err)
	require.Equal(t, 1, factoryCalls)
}

func TestAntigravityManagerRefreshSnapshotCopiesProxyIdentity(t *testing.T) {
	_, account := antigravityManagedRefreshFixture()
	id, backup := int64(7), int64(8)
	expires := time.Now().Add(time.Hour)
	account.ProxyID = &id
	account.Proxy = &Proxy{ID: id, Host: "original.invalid", Password: "SYNTHETIC_PASSWORD", ExpiresAt: &expires, BackupProxyID: &backup}
	snapshot := snapshotOAuthRefreshAccount(account)
	account.Proxy.Host, account.Proxy.Password = "changed.invalid", "different"
	*account.Proxy.ExpiresAt = time.Now().Add(-time.Hour)
	*account.Proxy.BackupProxyID = 9
	*account.ProxyID = 10
	require.Equal(t, "original.invalid", snapshot.Proxy.Host)
	require.Equal(t, "SYNTHETIC_PASSWORD", snapshot.Proxy.Password)
	require.True(t, snapshot.Proxy.ExpiresAt.After(time.Now()))
	require.Equal(t, int64(8), *snapshot.Proxy.BackupProxyID)
	require.Equal(t, int64(7), *snapshot.ProxyID)
	account.ProxyID = nil
	require.Nil(t, snapshotOAuthRefreshAccount(account).Proxy)
}

type antigravityManagedTokenCache struct {
	refreshAPICacheStub
	gets int
}

func (c *antigravityManagedTokenCache) GetAccessToken(context.Context, string) (string, error) {
	c.gets++
	return "SYNTHETIC_STALE_CACHE_TOKEN", nil
}

func TestAntigravityManagerRefreshTokenProviderGuardsBeforeCache(t *testing.T) {
	repo, account := antigravityManagedRefreshFixture()
	cache := &antigravityManagedTokenCache{}
	provider := NewAntigravityTokenProvider(repo, cache, nil)
	repo.allowed = false
	token, err := provider.GetAccessToken(context.Background(), account)
	require.Error(t, err)
	require.Empty(t, token)
	require.Zero(t, cache.gets)
	require.Zero(t, repo.stateWrites)
	repo.allowed = true
	repo.account.Credentials["access_token"] = "SYNTHETIC_DURABLE_TOKEN"
	repo.account.Credentials["expires_at"] = time.Now().Add(time.Hour).Unix()
	token, err = provider.GetAccessToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "SYNTHETIC_DURABLE_TOKEN", token)
	require.Zero(t, cache.gets)
	repo.managed = false
	token, err = provider.GetAccessToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "SYNTHETIC_STALE_CACHE_TOKEN", token)
	require.Equal(t, 1, cache.gets)
}
