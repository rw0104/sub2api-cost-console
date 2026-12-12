//go:build unit

package admin

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type antigravityManagedRefreshAdminStub struct {
	service.AdminService
	account       *service.Account
	err           error
	refreshCalls  int
	privacyCalls  int
	legacyUpdates int
}

func (s *antigravityManagedRefreshAdminStub) RefreshAntigravityManagerAccountCredentials(context.Context, int64) (bool, *service.Account, error) {
	s.refreshCalls++
	return true, s.account, s.err
}

func (s *antigravityManagedRefreshAdminStub) EnsureAntigravityPrivacy(context.Context, *service.Account) string {
	s.privacyCalls++
	return "enabled"
}

func (s *antigravityManagedRefreshAdminStub) UpdateAccount(context.Context, int64, *service.UpdateAccountInput) (*service.Account, error) {
	s.legacyUpdates++
	return s.account, nil
}

type antigravityManagedRefreshInvalidator struct {
	calls  int
	ctxErr error
}

func (i *antigravityManagedRefreshInvalidator) InvalidateToken(ctx context.Context, _ *service.Account) error {
	i.calls++
	i.ctxErr = ctx.Err()
	return nil
}

func TestAntigravityManagerManualRefreshHandlerUsesTrustedResultOnly(t *testing.T) {
	account := &service.Account{ID: 81, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true}
	admin := &antigravityManagedRefreshAdminStub{account: account}
	invalidator := &antigravityManagedRefreshInvalidator{}
	h := &AccountHandler{adminService: admin, tokenCacheInvalidator: invalidator}
	updated, warning, err := h.refreshSingleAccount(context.Background(), account)
	require.NoError(t, err)
	require.Same(t, account, updated)
	require.Empty(t, warning)
	require.Equal(t, 1, admin.refreshCalls)
	require.Equal(t, 1, invalidator.calls)
	require.Zero(t, admin.privacyCalls)
	require.Zero(t, admin.legacyUpdates)
}

func TestAntigravityManagerManualRefreshHandlerPendingNeverFallsBack(t *testing.T) {
	account := &service.Account{ID: 81, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth}
	admin := &antigravityManagedRefreshAdminStub{err: service.ErrAntigravityManagerVerificationRequired}
	h := &AccountHandler{adminService: admin}
	updated, _, err := h.refreshSingleAccount(context.Background(), account)
	require.ErrorIs(t, err, service.ErrAntigravityManagerVerificationRequired)
	require.Nil(t, updated)
	require.Equal(t, 1, admin.refreshCalls)
	require.Zero(t, admin.privacyCalls)
	require.Zero(t, admin.legacyUpdates)
}

func TestAntigravityManagerManualRefreshHandlerRotationCleanupSurvivesCancellation(t *testing.T) {
	account := &service.Account{ID: 81, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth}
	admin := &antigravityManagedRefreshAdminStub{account: account, err: context.Canceled}
	invalidator := &antigravityManagedRefreshInvalidator{}
	h := &AccountHandler{adminService: admin, tokenCacheInvalidator: invalidator}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := h.refreshSingleAccount(ctx, account)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, invalidator.calls)
	require.NoError(t, invalidator.ctxErr)
	require.Zero(t, admin.privacyCalls)
}
