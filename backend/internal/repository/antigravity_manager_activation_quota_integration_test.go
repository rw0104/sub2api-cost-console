//go:build integration

package repository

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type managerActivationQuotaClient struct {
	*managerVerificationIntegrationClient
}

func (c *managerActivationQuotaClient) Quota(context.Context, string, service.AntigravityManagerVerificationProject) (*service.AntigravityManagerVerificationQuota, error) {
	low, high := .05, .8
	return &service.AntigravityManagerVerificationQuota{Models: map[string]service.AntigravityManagerVerificationModelQuota{
		"models/upstream-model": {RemainingFraction: &low},
		"claude-pro":            {RemainingFraction: &high},
		"gemini-3-flash":        {RemainingFraction: &high},
	}, ObservedAt: time.Now().UTC()}, nil
}

func TestAntigravityManagerLifecycleActivationQuotaProductionFirstRequest(t *testing.T) {
	ctx := context.Background()
	f, id, client, _ := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	lifecycle := managerVerificationIntegrationService(t, &managerActivationQuotaClient{client})
	a, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	a.Credentials["model_mapping"] = map[string]any{"client-model": "upstream-model", "shared": "gemini-3-flash", "other": "claude-pro"}
	repo, ok := f.accounts.(*accountRepository)
	require.True(t, ok)
	require.NoError(t, repo.UpdateCredentials(ctx, id, a.Credentials))
	setPolicy := func(mode string) {
		t.Helper()
		require.NoError(t, f.accounts.UpdateExtra(ctx, id, map[string]any{
			service.AntigravityQuotaProtectionKey: map[string]any{"mode": mode, "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 180},
		}))
	}
	setPolicy("observe")
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	verified, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{
		OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt,
	})
	require.NoError(t, err)
	require.Equal(t, "verified_ready", verified.State)
	require.True(t, verified.CanActivate)
	require.Equal(t, "quota_reserve_observed", verified.Reason)
	setPolicy("enforce")
	view, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	require.False(t, view.CanActivate)
	require.Equal(t, "quota_reserve", view.Reason)
	activation := service.AntigravityManagerActivateAccountInput{VerificationID: verified.VerificationID, ExpectedUpdatedAt: view.AccountUpdatedAt}
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, http.StatusConflict, infraerrors.Code(err))
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_QUOTA_RESERVE", infraerrors.Reason(err))
	stopped, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "inactive", stopped.Status)
	require.False(t, stopped.Schedulable)
	require.NotContains(t, stopped.Extra, service.AntigravityQuotaSnapshotKey)

	// A concurrent administrative quota read changes the server projection
	// without changing the account edit version. Activation must recheck it.
	changeAllowed := func(models ...string) {
		t.Helper()
		_, updateErr := integrationEntClient.Group.UpdateOneID(f.groups[0]).SetModelAllowlist(domain.GroupModelAllowlist{Enabled: true, Models: models}).Save(ctx)
		require.NoError(t, updateErr)
	}
	changeAllowed("client-model", "shared")
	beforeRefresh, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	require.True(t, beforeRefresh.CanActivate)
	lease, _, err := repo.ClaimAntigravityQuotaRefresh(ctx, stopped, true)
	require.NoError(t, err)
	require.NotEmpty(t, lease)
	observed := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, repo.FinishAntigravityQuotaRefresh(ctx, stopped, lease, &service.UsageInfo{
		UpdatedAt: &observed, AntigravityQuotaGroups: []*service.AntigravityQuotaGroup{
			{Key: "gemini", Windows: []*service.AntigravityQuotaWindow{{Window: "weekly", Utilization: 97}}},
		},
	}))
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_QUOTA_RESERVE", infraerrors.Reason(err))
	changeAllowed("client-model", "shared", "other")
	active, err := lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.NoError(t, err)
	require.Equal(t, "active_verified", active.State)
	persisted, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	require.True(t, persisted.IsSchedulableForModel("other"))
	require.False(t, persisted.IsSchedulableForModel("client-model"), "the low physical model is protected before the first poll")
	require.False(t, persisted.IsSchedulableForModel("shared"), "the existing weekly hold survives activation")
	require.False(t, service.EvaluateAntigravityQuotaProtection(ctx, persisted, "shared", observed.Add(3*time.Minute)).Blocked)
	require.True(t, service.EvaluateAntigravityQuotaProtection(ctx, persisted, "client-model", observed.Add(3*time.Minute)).Blocked)
	require.Contains(t, persisted.Extra, "antigravity_manager_import_batch")
	requests := client.refreshes.Load()
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.NoError(t, err)
	require.Equal(t, requests, client.refreshes.Load())
}
