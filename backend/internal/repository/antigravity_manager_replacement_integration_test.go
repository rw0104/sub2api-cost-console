//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type managerReplacementFixture struct {
	*antigravityManagerImportIntegrationFixture
	target    *service.Account
	remote    *managerVerificationIntegrationClient
	lifecycle service.AntigravityManagerAccountLifecycle
	replacer  service.AntigravityManagerCredentialReplacer
	request   service.AntigravityManagerReplacementInput
	oldProof  string
}

type replacementUnknownQuotaClient struct {
	*managerVerificationIntegrationClient
}

func (c *replacementUnknownQuotaClient) Quota(context.Context, string, service.AntigravityManagerVerificationProject) (*service.AntigravityManagerVerificationQuota, error) {
	return &service.AntigravityManagerVerificationQuota{
		Models:     map[string]service.AntigravityManagerVerificationModelQuota{"upstream-model": {}},
		ObservedAt: time.Now().UTC(),
	}, nil
}

func TestAntigravityManagerReplacementUnknownQuotaRetainsOldCredentials(t *testing.T) {
	ctx := context.Background()
	f := newManagerReplacementFixture(t, true)
	lifecycle := managerVerificationIntegrationService(t, &replacementUnknownQuotaClient{f.remote})
	_, err := lifecycle.(service.AntigravityManagerCredentialReplacer).ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
	require.Equal(t, "ANTIGRAVITY_IMPORT_REPLACEMENT_REAUTHORIZE", infraerrors.Reason(err))
	stored, err := f.accounts.GetByID(ctx, f.target.ID)
	require.NoError(t, err)
	require.Equal(t, f.target.Credentials, stored.Credentials)
	require.Equal(t, f.target.Schedulable, stored.Schedulable)
}

func TestAntigravityManagerReplacementDropsOldQuotaProjection(t *testing.T) {
	ctx := context.Background()
	f := newManagerReplacementFixture(t, true)
	_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=extra || '{"antigravity_quota_protection":{"mode":"observe","reserve_percent":10,"resume_percent":20,"max_age_seconds":600},"antigravity_quota_snapshot":{"models":{"prior-model":{"remaining_percent":1}}}}'::jsonb WHERE id=$1`, f.target.ID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, "INSERT INTO antigravity_quota_refresh (account_id,usage_json) VALUES($1,'{}'::jsonb)", f.target.ID)
	require.NoError(t, err)
	_, err = f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
	require.NoError(t, err)
	var hasOldSnapshot, hasPolicy, hasCache bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT a.extra ? 'antigravity_quota_snapshot',a.extra ? 'antigravity_quota_protection',
		EXISTS(SELECT 1 FROM antigravity_quota_refresh WHERE account_id=a.id) FROM accounts a WHERE a.id=$1`, f.target.ID).Scan(&hasOldSnapshot, &hasPolicy, &hasCache))
	require.False(t, hasOldSnapshot)
	require.False(t, hasCache)
	require.True(t, hasPolicy)
}

func newManagerReplacementFixture(t *testing.T, active bool) *managerReplacementFixture {
	t.Helper()
	ctx := context.Background()
	f, id, remote, lifecycle := managerVerificationIntegrationAccount(t, "subject-"+uuid.NewString())
	pending, err := lifecycle.GetAntigravityManagerVerification(ctx, f.actor, id)
	require.NoError(t, err)
	verified, err := lifecycle.VerifyAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerVerifyAccountInput{
		OperationID: uuid.NewString(), ExpectedUpdatedAt: pending.AccountUpdatedAt,
	})
	require.NoError(t, err)
	require.True(t, verified.CanActivate)
	if active {
		_, err = lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, id, service.AntigravityManagerActivateAccountInput{
			VerificationID: verified.VerificationID, ExpectedUpdatedAt: verified.AccountUpdatedAt,
		})
		require.NoError(t, err)
	}
	remote.rotated = "SYNTHETIC_REPLACEMENT_ROTATED_" + uuid.NewString()
	remote.refreshes.Store(0)
	remote.identities.Store(0)
	target, err := f.accounts.GetByID(ctx, id)
	require.NoError(t, err)
	source := antigravityManagerImportIntegrationData(t, remote.email, "SYNTHETIC_REPLACEMENT_SOURCE_"+uuid.NewString())
	preview, err := f.importer.PreviewAntigravityManagerImport(ctx, f.actor, source, service.AntigravityManagerImportOptions{})
	require.NoError(t, err)
	require.Equal(t, "conflict", preview.Rows[0].State)
	require.Equal(t, id, preview.Rows[0].ExistingAccountID)
	require.NotNil(t, preview.Rows[0].ExistingUpdatedAt)
	require.True(t, preview.Rows[0].ExistingUpdatedAt.Equal(target.UpdatedAt))
	replacer, ok := lifecycle.(service.AntigravityManagerCredentialReplacer)
	require.True(t, ok)
	return &managerReplacementFixture{
		antigravityManagerImportIntegrationFixture: f, target: target, remote: remote, lifecycle: lifecycle, replacer: replacer, oldProof: verified.VerificationID,
		request: service.AntigravityManagerReplacementInput{
			BatchID: preview.BatchID, Data: source, Index: 0, TargetAccountID: id, OperationID: uuid.NewString(), ExpectedUpdatedAt: target.UpdatedAt,
		},
	}
}

func TestAntigravityManagerReplacementPreservesAccountAndRequiresActivation(t *testing.T) {
	ctx := context.Background()
	f := newManagerReplacementFixture(t, true)
	result, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
	require.NoError(t, err)
	require.Equal(t, "replaced", result.Status)
	require.Equal(t, f.target.ID, result.AccountID)
	require.False(t, result.Replayed)
	stored, err := f.accounts.GetByID(ctx, f.target.ID)
	require.NoError(t, err)
	require.Equal(t, "inactive", stored.Status)
	require.False(t, stored.Schedulable)
	require.Equal(t, f.remote.rotated, stored.GetCredential("refresh_token"))
	require.Equal(t, f.target.GetModelMapping(), stored.GetModelMapping())
	require.Equal(t, f.target.GroupIDs, stored.GroupIDs)
	require.Equal(t, f.target.ProxyID, stored.ProxyID)
	require.Equal(t, f.target.Concurrency, stored.Concurrency)
	require.Equal(t, f.target.Priority, stored.Priority)
	view, err := f.lifecycle.GetAntigravityManagerVerification(ctx, f.actor, f.target.ID)
	require.NoError(t, err)
	require.Equal(t, "verified_ready", view.State)
	require.True(t, view.CanActivate)
	require.NotEqual(t, f.oldProof, view.VerificationID)
	_, err = f.lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, f.target.ID, service.AntigravityManagerActivateAccountInput{
		VerificationID: f.oldProof, ExpectedUpdatedAt: view.AccountUpdatedAt,
	})
	require.Error(t, err)
	active, err := f.lifecycle.ActivateAntigravityManagerAccount(ctx, f.actor, f.target.ID, service.AntigravityManagerActivateAccountInput{
		VerificationID: view.VerificationID, ExpectedUpdatedAt: view.AccountUpdatedAt,
	})
	require.NoError(t, err)
	require.True(t, active.Schedulable)
	replay, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	require.EqualValues(t, 1, f.remote.refreshes.Load())
	require.EqualValues(t, 1, f.remote.identities.Load())
	after, err := f.accounts.GetByID(ctx, f.target.ID)
	require.NoError(t, err)
	require.True(t, after.Schedulable, "replay cannot stop an explicitly activated account")
	var receipt string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT to_jsonb(r)::text FROM antigravity_manager_replacements r WHERE operation_id=$1`, f.request.OperationID).Scan(&receipt))
	safe, err := json.Marshal([]any{result, replay, view, receipt})
	require.NoError(t, err)
	for _, secret := range []string{"SYNTHETIC_REPLACEMENT_", f.remote.subject, "synthetic-project", stored.GetCredential("access_token"), f.target.GetCredential("refresh_token")} {
		require.NotContains(t, string(safe), secret)
	}
}

func TestAntigravityManagerReplacementBindsActorContentSelectionAndVersion(t *testing.T) {
	ctx := context.Background()
	f := newManagerReplacementFixture(t, false)
	for _, tc := range []struct {
		name, actor, reason string
		change              func(*service.AntigravityManagerReplacementInput)
	}{
		{"foreign_actor", "admin:other", "BATCH_NOT_FOUND", func(*service.AntigravityManagerReplacementInput) {}},
		{"different_target", f.actor, "PREVIEW_MISMATCH", func(i *service.AntigravityManagerReplacementInput) { i.TargetAccountID++ }},
		{"changed_bytes", f.actor, "PREVIEW_MISMATCH", func(i *service.AntigravityManagerReplacementInput) { i.Data = append([]byte(" "), i.Data...) }},
		{"changed_version", f.actor, "PREVIEW_MISMATCH", func(i *service.AntigravityManagerReplacementInput) {
			i.ExpectedUpdatedAt = i.ExpectedUpdatedAt.Add(time.Microsecond)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := f.request
			tc.change(&in)
			_, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, tc.actor, in)
			require.Equal(t, "ANTIGRAVITY_IMPORT_"+tc.reason, infraerrors.Reason(err))
		})
	}
	_, err := integrationDB.ExecContext(ctx, `UPDATE antigravity_manager_import_batches SET preview_json=preview_json #- '{rows,0,existing_updated_at}' WHERE id=$1`, f.request.BatchID)
	require.NoError(t, err)
	_, err = f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
	require.Equal(t, "ANTIGRAVITY_IMPORT_PREVIEW_MISMATCH", infraerrors.Reason(err))
	require.Zero(t, f.remote.refreshes.Load())
}

func TestAntigravityManagerReplacementRejectsWrongIdentityAndUnknownCandidate(t *testing.T) {
	for _, mismatch := range []bool{true, false} {
		t.Run(map[bool]string{true: "different_subject_same_email", false: "upstream_failure_after_rotation"}[mismatch], func(t *testing.T) {
			ctx := context.Background()
			f := newManagerReplacementFixture(t, true)
			expected := "ANTIGRAVITY_IMPORT_REPLACEMENT_REAUTHORIZE"
			if mismatch {
				f.remote.subject = "other-" + uuid.NewString()
				expected = "ANTIGRAVITY_IMPORT_IDENTITY_MISMATCH"
			} else {
				f.remote.onIdentity = func() error { return errors.New("synthetic-private-error") }
			}
			for range 2 {
				_, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
				require.Equal(t, expected, infraerrors.Reason(err))
				require.NotContains(t, err.Error(), "synthetic-private-error")
			}
			retry := f.request
			retry.OperationID = uuid.NewString()
			_, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, retry)
			require.Equal(t, "ANTIGRAVITY_IMPORT_REPLACEMENT_MISMATCH", infraerrors.Reason(err))
			require.EqualValues(t, 1, f.remote.refreshes.Load())
			stored, err := f.accounts.GetByID(ctx, f.target.ID)
			require.NoError(t, err)
			require.Equal(t, f.target.Credentials, stored.Credentials)
			require.Equal(t, f.target.Status, stored.Status)
			require.Equal(t, f.target.Schedulable, stored.Schedulable)
			view, err := f.lifecycle.GetAntigravityManagerVerification(ctx, f.actor, f.target.ID)
			require.NoError(t, err)
			require.Equal(t, f.oldProof, view.VerificationID)
		})
	}
}

func TestAntigravityManagerReplacementRechecksConcurrentAccountChange(t *testing.T) {
	ctx := context.Background()
	f := newManagerReplacementFixture(t, true)
	f.remote.onRefresh = func() {
		require.NoError(t, f.accounts.SetSchedulable(ctx, f.target.ID, false))
	}
	_, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
	require.Equal(t, "ANTIGRAVITY_IMPORT_TARGET_CHANGED", infraerrors.Reason(err))
	stored, err := f.accounts.GetByID(ctx, f.target.ID)
	require.NoError(t, err)
	require.Equal(t, f.target.Credentials, stored.Credentials)
	require.False(t, stored.Schedulable)
	view, err := f.lifecycle.GetAntigravityManagerVerification(ctx, f.actor, f.target.ID)
	require.NoError(t, err)
	require.Empty(t, view.VerificationID)
}

func TestAntigravityManagerReplacementRequiresLiveLegacyIdentity(t *testing.T) {
	for _, verified := range []bool{false, true} {
		t.Run(map[bool]string{false: "unproven_target", true: "live_userinfo_match"}[verified], func(t *testing.T) {
			ctx := context.Background()
			f := newManagerReplacementFixture(t, false)
			_, err := integrationDB.ExecContext(ctx, "DELETE FROM antigravity_manager_account_lifecycle WHERE account_id=$1", f.target.ID)
			require.NoError(t, err)
			f.remote.verified = verified
			result, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
			if !verified {
				require.Equal(t, "ANTIGRAVITY_IMPORT_TARGET_REAUTHORIZE", infraerrors.Reason(err))
				require.Zero(t, f.remote.refreshes.Load(), "unproven existing account cannot consume the candidate grant")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "replaced", result.Status)
			require.EqualValues(t, 2, f.remote.identities.Load())
			view, err := f.lifecycle.GetAntigravityManagerVerification(ctx, f.actor, f.target.ID)
			require.NoError(t, err)
			require.True(t, view.CanActivate)
			require.False(t, view.Schedulable)
		})
	}
}

func TestAntigravityManagerReplacementConcurrentClaimsDoNotRepeatRefresh(t *testing.T) {
	ctx := context.Background()
	f := newManagerReplacementFixture(t, false)
	second, err := f.importer.PreviewAntigravityManagerImport(ctx, f.actor, f.request.Data, service.AntigravityManagerImportOptions{})
	require.NoError(t, err)
	started, release := make(chan struct{}), make(chan struct{})
	f.remote.onRefresh = func() { close(started); <-release }
	done := make(chan error, 1)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	go func() {
		_, err := f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(8 * time.Second):
		t.Fatal("first claim did not reach remote port")
	}
	_, err = f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, f.request)
	require.Equal(t, "ANTIGRAVITY_IMPORT_REPLACEMENT_BUSY", infraerrors.Reason(err))
	competing := f.request
	competing.OperationID = uuid.NewString()
	competing.BatchID = second.BatchID
	_, err = f.replacer.ReplaceAntigravityManagerCredentials(ctx, f.actor, competing)
	require.Equal(t, "ANTIGRAVITY_IMPORT_REPLACEMENT_BUSY", infraerrors.Reason(err))
	close(release)
	select {
	case err = <-done:
		require.NoError(t, err)
	case <-time.After(8 * time.Second):
		t.Fatal("replacement did not commit")
	}
	require.EqualValues(t, 1, f.remote.refreshes.Load())
}
