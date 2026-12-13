//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type managerVerificationIntegrationClient struct {
	email, subject, rotated string
	quotaModel              string
	refreshes               atomic.Int64
	identities              atomic.Int64
	onRefresh               func()
	onIdentity              func() error
	verified                bool
}

func (c *managerVerificationIntegrationClient) Refresh(context.Context, string) (*service.AntigravityManagerVerificationTokenGrant, error) {
	c.refreshes.Add(1)
	if c.onRefresh != nil {
		c.onRefresh()
	}
	return &service.AntigravityManagerVerificationTokenGrant{AccessToken: "SYNTHETIC_ACCESS_" + uuid.NewString(), RefreshToken: c.rotated, TokenType: "Bearer", ExpiresIn: 3600}, nil
}
func (c *managerVerificationIntegrationClient) Identity(context.Context, string) (*service.AntigravityManagerVerificationIdentity, error) {
	c.identities.Add(1)
	if c.onIdentity != nil {
		if err := c.onIdentity(); err != nil {
			return nil, err
		}
	}
	return &service.AntigravityManagerVerificationIdentity{Subject: c.subject, Email: c.email, VerifiedEmail: &c.verified}, nil
}
func (c *managerVerificationIntegrationClient) Project(context.Context, string) (*service.AntigravityManagerVerificationProject, error) {
	return &service.AntigravityManagerVerificationProject{ProjectID: "synthetic-project", PlanType: "free", RawTier: "free-tier"}, nil
}
func (c *managerVerificationIntegrationClient) Quota(context.Context, string, service.AntigravityManagerVerificationProject) (*service.AntigravityManagerVerificationQuota, error) {
	remaining := 0.8
	model := c.quotaModel
	if model == "" {
		model = "upstream-model"
	}
	return &service.AntigravityManagerVerificationQuota{Models: map[string]service.AntigravityManagerVerificationModelQuota{model: {RemainingFraction: &remaining}}, ObservedAt: time.Now().UTC()}, nil
}

func managerVerificationIntegrationService(t *testing.T, client service.AntigravityManagerVerificationClient) service.AntigravityManagerAccountLifecycle {
	t.Helper()
	accounts := NewAccountRepository(integrationEntClient, integrationDB, nil).(service.AdminAccountRepository)
	groups := NewGroupRepository(integrationEntClient, integrationDB).(service.AdminGroupRepository)
	admin := service.NewAdminService(nil, nil, groups, accounts, NewProxyRepository(integrationEntClient, integrationDB), nil, nil, nil, nil, nil, nil, nil, nil, integrationEntClient, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	lifecycle, err := service.NewAntigravityManagerLifecycleService(admin, func(string, int64) (service.AntigravityManagerVerificationClient, error) { return client, nil })
	require.NoError(t, err)
	return lifecycle
}

func managerVerificationIntegrationAccount(t *testing.T, subject string) (*antigravityManagerImportIntegrationFixture, int64, *managerVerificationIntegrationClient, service.AntigravityManagerAccountLifecycle) {
	t.Helper()
	f := newAntigravityManagerImportIntegrationFixture(t)
	groupID := f.group(t)
	_, err := integrationEntClient.Group.UpdateOneID(groupID).SetModelAllowlist(domain.GroupModelAllowlist{Enabled: true, Models: []string{"client-model"}}).Save(context.Background())
	require.NoError(t, err)
	email := uuid.NewString() + "@example.invalid"
	data := antigravityManagerImportIntegrationData(t, email, "SYNTHETIC_INITIAL_"+uuid.NewString())
	options := service.AntigravityManagerImportOptions{GroupIDs: []int64{groupID}}
	preview, err := f.importer.PreviewAntigravityManagerImport(context.Background(), f.actor, data, options)
	require.NoError(t, err)
	result, err := f.importer.ConfirmAntigravityManagerImport(context.Background(), f.actor, service.AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0}, Options: options})
	require.NoError(t, err)
	id := result.Rows[0].AccountID
	a, err := f.accounts.GetByID(context.Background(), id)
	require.NoError(t, err)
	a.Credentials["model_mapping"] = map[string]any{"client-model": "upstream-model"}
	require.NoError(t, f.accounts.(*accountRepository).UpdateCredentials(context.Background(), id, a.Credentials))
	client := &managerVerificationIntegrationClient{email: email, subject: subject, rotated: "SYNTHETIC_ROTATED_" + uuid.NewString(), verified: true}
	return f, id, client, managerVerificationIntegrationService(t, client)
}

func TestAntigravityManagerLifecycleProductionVerifyActivateAndReplay(t *testing.T) {
	f, id, client, lifecycle := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	ctx := context.Background()
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	input := service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt}
	verified, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, input)
	require.NoError(t, err)
	require.Equal(t, "verified_ready", verified.State)
	require.True(t, verified.CanActivate)
	require.Equal(t, "inactive", verified.Status)
	require.False(t, verified.Schedulable)
	replayed, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, input)
	require.NoError(t, err)
	require.Equal(t, verified.VerificationID, replayed.VerificationID)
	require.EqualValues(t, 1, client.refreshes.Load())
	activation := service.AntigravityManagerActivateAccountInput{VerificationID: verified.VerificationID, ExpectedUpdatedAt: verified.AccountUpdatedAt}
	active, err := lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.NoError(t, err)
	require.Equal(t, "active_verified", active.State)
	require.Equal(t, service.StatusActive, active.Status)
	require.True(t, active.Schedulable)
	var outbox int
	require.NoError(t, integrationDB.QueryRow("SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1", id).Scan(&outbox))
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.NoError(t, err)
	var after int
	require.NoError(t, integrationDB.QueryRow("SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1", id).Scan(&after))
	require.Equal(t, outbox, after)
	for _, view := range []any{verified, replayed, active} {
		encoded, err := json.Marshal(view)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), client.rotated)
		require.NotContains(t, string(encoded), client.subject)
		require.NotContains(t, string(encoded), "synthetic-project")
	}
	require.NoError(t, f.accounts.SetSchedulable(ctx, id, false))
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, http.StatusConflict, infraerrors.Code(err))
	stopped, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	require.False(t, stopped.Schedulable)
}

func TestAntigravityManagerLifecycleProductionRotationSurvivesIdentityFailureAndCancellation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "identity_failure", true: "caller_cancelled"}[cancelled], func(t *testing.T) {
			f, id, client, lifecycle := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
			require.NoError(t, err)
			if cancelled {
				client.onRefresh = cancel
			} else {
				client.onIdentity = func() error { return errors.New("private-upstream-body") }
			}
			view, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt})
			require.NoError(t, err)
			require.False(t, view.CanActivate)
			require.False(t, view.Schedulable)
			if cancelled {
				require.Equal(t, "cancelled", view.State)
			} else {
				require.Equal(t, "verification_failed", view.State)
			}
			a, err := f.accounts.GetByID(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, client.rotated, a.GetCredential("refresh_token"))
			require.Equal(t, "inactive", a.Status)
			encoded, err := json.Marshal(view)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "private-upstream-body")
		})
	}
}

func TestAntigravityManagerLifecycleProductionConcurrentEditRejectsLateGrant(t *testing.T) {
	f, id, client, lifecycle := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	ctx := context.Background()
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	newer := "SYNTHETIC_NEWER_" + uuid.NewString()
	client.onRefresh = func() {
		a, err := f.accounts.GetByID(ctx, id)
		require.NoError(t, err)
		a.Credentials["refresh_token"] = newer
		require.NoError(t, f.accounts.(*accountRepository).UpdateCredentials(ctx, id, a.Credentials))
	}
	_, err = lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt})
	require.Equal(t, http.StatusConflict, infraerrors.Code(err))
	require.Zero(t, client.identities.Load())
	a, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, newer, a.GetCredential("refresh_token"))
	require.False(t, a.Schedulable)
}

func TestAntigravityManagerLifecycleProductionLeasePreventsDuplicateRefresh(t *testing.T) {
	f, id, client, lifecycle := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	ctx := context.Background()
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	started, release := make(chan struct{}), make(chan struct{})
	client.onRefresh = func() { close(started); <-release }
	type outcome struct {
		view *service.AntigravityManagerVerificationView
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		v, e := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt})
		done <- outcome{v, e}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("verification did not reach remote port")
	}
	_, err = lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt})
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_BUSY", infraerrors.Reason(err))
	a, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	managed, _, refreshErr := f.accounts.(service.AntigravityManagerRefreshRepository).BeginAntigravityManagerRefresh(ctx, a)
	require.True(t, managed)
	require.Error(t, refreshErr)
	close(release)
	select {
	case result := <-done:
		require.NoError(t, result.err)
		require.Equal(t, "verified_ready", result.view.State)
	case <-time.After(5 * time.Second):
		t.Fatal("verification did not complete")
	}
	require.EqualValues(t, 1, client.refreshes.Load())
}

func TestAntigravityManagerLifecycleProductionIdentityAndActivationBoundaries(t *testing.T) {
	subject := "subject-" + uuid.NewString()
	f, id, _, lifecycle := managerVerificationIntegrationAccount(t, subject)
	ctx := context.Background()
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	verified, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt})
	require.NoError(t, err)
	activation := service.AntigravityManagerActivateAccountInput{VerificationID: verified.VerificationID, ExpectedUpdatedAt: verified.AccountUpdatedAt}
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, "different-admin", id, activation)
	require.Equal(t, http.StatusConflict, infraerrors.Code(err))
	other, otherID, _, otherLifecycle := managerVerificationIntegrationAccount(t, subject)
	otherInitial, err := otherLifecycle.GetAntigravityManagerVerification(ctx, other.actor, otherID)
	require.NoError(t, err)
	conflict, err := otherLifecycle.VerifyAntigravityManagerAccount(ctx, other.actor, otherID, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: otherInitial.AccountUpdatedAt})
	require.NoError(t, err)
	require.Equal(t, "identity_conflict", conflict.State)
	require.False(t, conflict.CanActivate)
	_, err = integrationEntClient.Group.UpdateOneID(f.groups[0]).SetModelAllowlist(domain.GroupModelAllowlist{Enabled: true, Models: []string{"blocked-model"}}).Save(ctx)
	require.NoError(t, err)
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_NO_ELIGIBLE_MODEL", infraerrors.Reason(err))
	_, err = integrationDB.Exec("UPDATE antigravity_manager_account_lifecycle SET quota_observed_at=NOW()-INTERVAL '6 minutes' WHERE account_id=$1", id)
	require.NoError(t, err)
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_VERIFICATION_EXPIRED", infraerrors.Reason(err))
}

func managerVerificationCompositeIntegrationService(t *testing.T, client service.AntigravityManagerVerificationClient) (service.AntigravityManagerAccountLifecycle, service.CompositeModelRouteRepository) {
	t.Helper()
	accounts := NewAccountRepository(integrationEntClient, integrationDB, nil).(service.AdminAccountRepository)
	groups := NewGroupRepository(integrationEntClient, integrationDB).(service.AdminGroupRepository)
	routes := NewCompositeModelRouteRepository(integrationEntClient)
	resolver := service.NewCompositeRouteResolver(routes)
	admin := service.NewAdminService(nil, nil, groups, accounts, NewProxyRepository(integrationEntClient, integrationDB), nil, nil, nil, nil, nil, nil, nil, nil, integrationEntClient, nil, nil, nil, nil, nil, nil, routes, resolver, nil, nil, nil)
	lifecycle, err := service.NewAntigravityManagerLifecycleService(admin, func(string, int64) (service.AntigravityManagerVerificationClient, error) { return client, nil })
	require.NoError(t, err)
	return lifecycle, routes
}

func TestAntigravityManagerLifecycleProductionCompositeRoutingIsReevaluatedForActivation(t *testing.T) {
	f, id, client, _ := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	ctx := context.Background()
	groupID := f.groups[0]
	_, err := integrationEntClient.Group.UpdateOneID(groupID).SetPlatform(service.PlatformComposite).
		SetModelAllowlist(domain.GroupModelAllowlist{Enabled: true, Models: []string{"public-antigravity"}}).Save(ctx)
	require.NoError(t, err)
	lifecycle, routes := managerVerificationCompositeIntegrationService(t, client)
	route := &service.CompositeModelRoute{GroupID: groupID, PublicModel: "public-antigravity", MatchType: service.CompositeRouteMatchExact,
		TargetPlatform: service.PlatformAntigravity, UpstreamModel: "client-model", Endpoint: service.CompositeRouteEndpointChatCompletions, Enabled: true}
	require.NoError(t, routes.Create(ctx, route))
	t.Cleanup(func() { require.NoError(t, routes.DeleteByGroup(context.Background(), groupID)) })
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	verified, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt})
	require.NoError(t, err)
	require.Equal(t, "verified_ready", verified.State)
	require.True(t, verified.CanActivate, "bound composite group has a real route to this Antigravity account's mapped capacity")
	activation := service.AntigravityManagerActivateAccountInput{VerificationID: verified.VerificationID, ExpectedUpdatedAt: verified.AccountUpdatedAt}
	route.TargetPlatform = service.PlatformOpenAI
	require.NoError(t, routes.Update(ctx, route))
	view, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	require.False(t, view.CanActivate)
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_NO_ELIGIBLE_MODEL", infraerrors.Reason(err), "a previously valid route snapshot cannot authorize a different provider")
	route.TargetPlatform = service.PlatformAntigravity
	require.NoError(t, routes.Update(ctx, route))
	active, err := lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.NoError(t, err)
	require.Equal(t, "active_verified", active.State)
	require.True(t, active.Schedulable)
}

func TestAntigravityManagerLifecycleProductionCompositeOwnershipIncludesOnlyProspectiveMember(t *testing.T) {
	f, id, client, _ := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	ctx := context.Background()
	_, err := integrationEntClient.Group.UpdateOneID(f.groups[0]).SetPlatform(service.PlatformComposite).Save(ctx)
	require.NoError(t, err)
	lifecycle, _ := managerVerificationCompositeIntegrationService(t, client)
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	verified, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt})
	require.NoError(t, err)
	require.True(t, verified.CanActivate, "the sole prospective exact mapping must be resolved by the same ownership rule used after activation")
	active, err := lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerActivateAccountInput{VerificationID: verified.VerificationID, ExpectedUpdatedAt: verified.AccountUpdatedAt})
	require.NoError(t, err)
	require.True(t, active.Schedulable)
}

func TestAntigravityManagerLifecycleProductionCompositeMixedGemini(t *testing.T) {
	f, id, client, _ := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	ctx := context.Background()
	groupID := f.groups[0]
	// A configured wildcard now claims the model directly. Use a built-in
	// Gemini mapping so this exercise still depends on mixed scheduling.
	const model = "gemini-2.5-flash"
	client.quotaModel = model
	_, err := integrationEntClient.Group.UpdateOneID(groupID).SetPlatform(service.PlatformComposite).
		SetModelAllowlist(domain.GroupModelAllowlist{Enabled: true, Models: []string{model}}).Save(ctx)
	require.NoError(t, err)
	account, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	delete(account.Credentials, "model_mapping")
	require.NoError(t, f.accounts.(*accountRepository).UpdateCredentials(ctx, id, account.Credentials))
	require.NoError(t, f.accounts.UpdateExtra(ctx, id, map[string]any{"mixed_scheduling": true}))
	lifecycle, routes := managerVerificationCompositeIntegrationService(t, client)
	initial, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	verified, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{
		OperationID: uuid.NewString(), ExpectedUpdatedAt: initial.AccountUpdatedAt,
	})
	require.NoError(t, err)
	require.Equal(t, "verified_ready", verified.State)
	require.True(t, verified.CanActivate, "a Gemini detector decision can select a mixed account via its default mapping")
	activation := service.AntigravityManagerActivateAccountInput{VerificationID: verified.VerificationID, ExpectedUpdatedAt: verified.AccountUpdatedAt}
	route := &service.CompositeModelRoute{GroupID: groupID, PublicModel: model, MatchType: service.CompositeRouteMatchExact,
		TargetPlatform: service.PlatformOpenAI, Endpoint: service.CompositeRouteEndpointAny, Enabled: true}
	require.NoError(t, routes.Create(ctx, route))
	t.Cleanup(func() { require.NoError(t, routes.DeleteByGroup(context.Background(), groupID)) })
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_NO_ELIGIBLE_MODEL", infraerrors.Reason(err))
	require.NoError(t, routes.DeleteByGroup(ctx, groupID))
	require.NoError(t, f.accounts.UpdateExtra(ctx, id, map[string]any{"mixed_scheduling": false}))
	disabled, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	require.False(t, disabled.CanActivate)
	activation.ExpectedUpdatedAt = disabled.AccountUpdatedAt
	_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.Equal(t, "ANTIGRAVITY_VERIFICATION_NO_ELIGIBLE_MODEL", infraerrors.Reason(err))
	require.NoError(t, f.accounts.UpdateExtra(ctx, id, map[string]any{"mixed_scheduling": true}))
	enabled, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	require.True(t, enabled.CanActivate)
	activation.ExpectedUpdatedAt = enabled.AccountUpdatedAt
	active, err := lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, activation)
	require.NoError(t, err)
	require.Equal(t, "active_verified", active.State)
	require.True(t, active.Schedulable)
}
