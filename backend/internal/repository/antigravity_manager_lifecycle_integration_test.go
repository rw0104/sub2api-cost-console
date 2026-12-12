//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

type antigravityManagerLifecycleFixture struct {
	repo        service.AccountRepository
	refresh     service.AntigravityManagerRefreshRepository
	eligibility service.AntigravityManagerEligibilityRepository
	account     *service.Account
	proxyID     *int64
}

func newAntigravityManagerLifecycleFixture(t *testing.T, managed, withProxy bool) *antigravityManagerLifecycleFixture {
	t.Helper()
	ctx := context.Background()
	repo := NewAccountRepository(integrationEntClient, integrationDB, nil)
	f := &antigravityManagerLifecycleFixture{
		repo:        repo,
		refresh:     repo.(service.AntigravityManagerRefreshRepository),
		eligibility: repo.(service.AntigravityManagerEligibilityRepository),
	}
	if withProxy {
		proxy, err := integrationEntClient.Proxy.Create().SetName("lifecycle-proxy-" + uuid.NewString()).
			SetProtocol("http").SetHost("127.0.0.1").SetPort(18081).
			SetStatus(service.StatusActive).SetExpiresAt(time.Now().UTC().Add(time.Hour)).Save(ctx)
		require.NoError(t, err)
		f.proxyID = &proxy.ID
	}
	f.account = &service.Account{
		Name: "lifecycle-" + uuid.NewString(), Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "SYNTHETIC_ACCESS", "refresh_token": "SYNTHETIC_REFRESH_" + uuid.NewString(), "project_id": "synthetic-project", "email": "synthetic@example.invalid", "plan_type": "free"},
		Extra:       map[string]any{}, Status: "inactive", Schedulable: false, Concurrency: 1, ProxyID: f.proxyID,
	}
	require.NoError(t, repo.Create(ctx, f.account))
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM scheduler_outbox WHERE account_id=$1", f.account.ID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM accounts WHERE id=$1", f.account.ID)
		require.NoError(t, err)
		if f.proxyID != nil {
			_, err = integrationDB.ExecContext(ctx, "DELETE FROM proxies WHERE id=$1", *f.proxyID)
			require.NoError(t, err)
		}
	})
	if managed {
		_, err := integrationDB.ExecContext(ctx, `INSERT INTO antigravity_manager_account_lifecycle
            (account_id,source_email,credentials_fingerprint,proxy_fingerprint)
            SELECT id,'synthetic@example.invalid',antigravity_manager_credentials_fingerprint(credentials),
              antigravity_manager_proxy_fingerprint(proxy_id) FROM accounts WHERE id=$1`, f.account.ID)
		require.NoError(t, err)
	}
	var err error
	f.account, err = repo.GetByID(ctx, f.account.ID)
	require.NoError(t, err)
	return f
}

func (f *antigravityManagerLifecycleFixture) activate(t *testing.T) *service.Account {
	t.Helper()
	ctx := context.Background()
	_, err := integrationDB.ExecContext(ctx, `UPDATE antigravity_manager_account_lifecycle SET
        state='active_verified',verification_id=$2,verified_by='admin:fixture',verified_at=NOW(),
        verified_auth_epoch=auth_epoch,verified_control_revision=control_revision,
        subject=$3,verified_email='synthetic@example.invalid',project_id='synthetic-project',
        quota_json='{"models":{"synthetic-model":{"remaining_fraction":1}}}',quota_observed_at=NOW()
        WHERE account_id=$1`, f.account.ID, uuid.NewString(), "subject-"+uuid.NewString())
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE accounts SET status='active',schedulable=TRUE WHERE id=$1", f.account.ID)
	require.NoError(t, err)
	account, err := f.repo.GetByID(ctx, f.account.ID)
	require.NoError(t, err)
	return account
}

func requireAntigravityManagerConstraint(t *testing.T, err error, constraint string) {
	t.Helper()
	require.Error(t, err)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		require.Equal(t, pq.ErrorCode("23514"), pgErr.Code)
		require.Equal(t, constraint, pgErr.Constraint)
		return
	}
	expected := "ANTIGRAVITY_VERIFICATION_REQUIRED"
	if constraint == "antigravity_manager_platform_locked" {
		expected = "ANTIGRAVITY_PLATFORM_LOCKED"
	}
	require.Equal(t, expected, infraerrors.Reason(err))
}

func TestAntigravityManagerLifecyclePendingCannotBypassNativeWriters(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"update", "schedulable", "clear_error", "bulk", "raw_sql", "platform", "extra_forgery"} {
		t.Run(name, func(t *testing.T) {
			f := newAntigravityManagerLifecycleFixture(t, true, false)
			var err error
			constraint := "antigravity_manager_verification_required"
			switch name {
			case "update":
				f.account.Status, f.account.Schedulable = "active", true
				err = f.repo.Update(ctx, f.account)
			case "schedulable":
				err = f.repo.SetSchedulable(ctx, f.account.ID, true)
			case "clear_error":
				err = f.repo.ClearError(ctx, f.account.ID)
			case "bulk":
				active := "active"
				_, err = f.repo.BulkUpdate(ctx, []int64{f.account.ID}, service.AccountBulkUpdate{Status: &active})
			case "raw_sql":
				_, err = integrationDB.ExecContext(ctx, "UPDATE accounts SET status='active',schedulable=TRUE WHERE id=$1", f.account.ID)
			case "platform":
				f.account.Platform = service.PlatformOpenAI
				err = f.repo.Update(ctx, f.account)
				constraint = "antigravity_manager_platform_locked"
			case "extra_forgery":
				f.account.Extra = map[string]any{"antigravity_manager_import_state": "active_verified", "verified": true, "subject": "forged"}
				require.NoError(t, f.repo.Update(ctx, f.account), "ordinary metadata remains editable")
				err = f.repo.SetSchedulable(ctx, f.account.ID, true)
			}
			requireAntigravityManagerConstraint(t, err, constraint)
			actual, err := f.repo.GetByID(ctx, f.account.ID)
			require.NoError(t, err)
			require.Equal(t, "inactive", actual.Status)
			require.False(t, actual.Schedulable)
			managed, allowed, err := f.eligibility.CheckAntigravityManagerEligibility(ctx, f.account.ID)
			require.NoError(t, err)
			require.True(t, managed)
			require.False(t, allowed)
		})
	}
}

func TestAntigravityManagerLifecycleOrdinaryAccountsKeepExistingBehavior(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, false, false)
	require.NoError(t, f.repo.ClearError(ctx, f.account.ID))
	require.NoError(t, f.repo.SetSchedulable(ctx, f.account.ID, true))
	managed, allowed, err := f.eligibility.CheckAntigravityManagerEligibility(ctx, f.account.ID)
	require.NoError(t, err)
	require.False(t, managed)
	require.True(t, allowed)
	managed, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, f.account)
	require.NoError(t, err)
	require.False(t, managed)
	require.Empty(t, lease)
}

func TestAntigravityManagerLifecycleProofNullsAndMixedBulkFailClosed(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	_, err := integrationDB.ExecContext(ctx, `UPDATE antigravity_manager_account_lifecycle SET
        state='active_verified',verification_id=$2,verified_at=NOW(),subject='incomplete-proof',project_id='p',
        verified_auth_epoch=NULL,verified_control_revision=NULL WHERE account_id=$1`, f.account.ID, uuid.NewString())
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, "UPDATE accounts SET status='active' WHERE id=$1", f.account.ID)
	requireAntigravityManagerConstraint(t, err, "antigravity_manager_verification_required")
	ordinary := newAntigravityManagerLifecycleFixture(t, false, false)
	active := "active"
	_, err = f.repo.BulkUpdate(ctx, []int64{ordinary.account.ID, f.account.ID}, service.AccountBulkUpdate{Status: &active})
	requireAntigravityManagerConstraint(t, err, "antigravity_manager_verification_required")
	account, err := ordinary.repo.GetByID(ctx, ordinary.account.ID)
	require.NoError(t, err)
	require.Equal(t, "inactive", account.Status, "the SQL statement must not partly enable ordinary accounts")
}

func TestAntigravityManagerLifecycleTrustedRefreshPreservesProofAndLeaseOwnership(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, true)
	attempted := f.activate(t)
	managed, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.NoError(t, err)
	require.True(t, managed)
	require.NotEmpty(t, lease)
	_, _, err = f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.ErrorIs(t, err, service.ErrAntigravityManagerRefreshBusy)
	handled, applied, durable, err := f.refresh.PersistAntigravityManagerRefresh(ctx, attempted, map[string]any{
		"access_token": "SYNTHETIC_ROTATED_ACCESS", "refresh_token": "SYNTHETIC_ROTATED_REFRESH", "model_mapping": map[string]any{"forged": "route"},
	}, lease)
	require.NoError(t, err)
	require.True(t, handled)
	require.True(t, applied)
	require.Equal(t, "active", durable.Status)
	require.True(t, durable.Schedulable)
	require.Equal(t, "SYNTHETIC_ROTATED_REFRESH", durable.GetCredential("refresh_token"))
	require.NotContains(t, durable.Credentials, "model_mapping", "token refresh is not a route mutation API")
	var state string
	var epoch, generation int64
	require.NoError(t, integrationDB.QueryRow("SELECT state,auth_epoch,token_generation FROM antigravity_manager_account_lifecycle WHERE account_id=$1", attempted.ID).Scan(&state, &epoch, &generation))
	require.Equal(t, "active_verified", state)
	require.EqualValues(t, 1, epoch)
	require.EqualValues(t, 1, generation)
	managed, allowed, err := f.eligibility.CheckAntigravityManagerEligibility(ctx, attempted.ID)
	require.NoError(t, err)
	require.True(t, managed && allowed)
	_, nextLease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, durable)
	require.NoError(t, err)
	require.NoError(t, f.refresh.ReleaseAntigravityManagerRefresh(ctx, durable.ID, lease))
	var persisted string
	require.NoError(t, integrationDB.QueryRow("SELECT operation_id::text FROM antigravity_manager_account_lifecycle WHERE account_id=$1", durable.ID).Scan(&persisted))
	require.Equal(t, nextLease, persisted)
	require.NoError(t, f.refresh.ReleaseAntigravityManagerRefresh(ctx, durable.ID, nextLease))
}

func TestAntigravityManagerLifecycleRefreshAndVerificationClaimsAreExclusive(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	attempted := f.activate(t)
	_, err := integrationDB.Exec(`UPDATE antigravity_manager_account_lifecycle SET
        state='verification_in_progress',operation_id=$2,operation_actor='admin:fixture',lease_until=NOW()+INTERVAL '90 seconds'
        WHERE account_id=$1`, attempted.ID, uuid.NewString())
	require.NoError(t, err)
	managed, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.True(t, managed)
	require.Empty(t, lease)
	require.ErrorIs(t, err, service.ErrAntigravityManagerRefreshBusy)
}

func TestAntigravityManagerLifecycleStoppedRefreshSavesRotationWithoutReactivation(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	attempted := f.activate(t)
	_, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.NoError(t, err)
	require.NoError(t, f.repo.SetSchedulable(ctx, attempted.ID, false))
	handled, applied, durable, err := f.refresh.PersistAntigravityManagerRefresh(ctx, attempted, map[string]any{"access_token": "SYNTHETIC_AFTER_STOP_ACCESS", "refresh_token": "SYNTHETIC_AFTER_STOP_REFRESH"}, lease)
	require.NoError(t, err)
	require.True(t, handled && applied)
	require.Equal(t, "inactive", durable.Status)
	require.False(t, durable.Schedulable)
	require.Equal(t, "SYNTHETIC_AFTER_STOP_REFRESH", durable.GetCredential("refresh_token"))
	_, allowed, err := f.eligibility.CheckAntigravityManagerEligibility(ctx, attempted.ID)
	require.NoError(t, err)
	require.False(t, allowed)
	requireAntigravityManagerConstraint(t, f.repo.ClearError(ctx, attempted.ID), "antigravity_manager_verification_required")
}

func TestAntigravityManagerLifecycleManualCredentialsDefeatStaleCAS(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	attempted := f.activate(t)
	_, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.NoError(t, err)
	edited, err := f.repo.GetByID(ctx, attempted.ID)
	require.NoError(t, err)
	edited.Credentials = map[string]any{"refresh_token": "SYNTHETIC_MANUAL_REAUTH"}
	require.NoError(t, f.repo.Update(ctx, edited))
	handled, applied, durable, err := f.refresh.PersistAntigravityManagerRefresh(ctx, attempted, map[string]any{"access_token": "SYNTHETIC_STALE_ACCESS", "refresh_token": "SYNTHETIC_STALE_REFRESH"}, lease)
	require.NoError(t, err)
	require.True(t, handled)
	require.False(t, applied)
	require.Equal(t, "SYNTHETIC_MANUAL_REAUTH", durable.GetCredential("refresh_token"))
	require.Equal(t, "inactive", durable.Status)
	require.False(t, durable.Schedulable)
	var epoch int64
	require.NoError(t, integrationDB.QueryRow("SELECT auth_epoch FROM antigravity_manager_account_lifecycle WHERE account_id=$1", attempted.ID).Scan(&epoch))
	require.EqualValues(t, 2, epoch)
}

func TestAntigravityManagerLifecycleProxyMutationInvalidatesCachedEligibility(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, true)
	attempted := f.activate(t)
	_, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.NoError(t, err)
	_, err = integrationDB.Exec("UPDATE proxies SET name=$2 WHERE id=$1", *f.proxyID, "harmless-rename")
	require.NoError(t, err)
	_, allowed, err := f.eligibility.CheckAntigravityManagerEligibility(ctx, attempted.ID)
	require.NoError(t, err)
	require.True(t, allowed)
	var before int
	require.NoError(t, integrationDB.QueryRow("SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1", attempted.ID).Scan(&before))
	_, err = integrationDB.Exec("UPDATE proxies SET host='127.0.0.2' WHERE id=$1", *f.proxyID)
	require.NoError(t, err)
	_, allowed, err = f.eligibility.CheckAntigravityManagerEligibility(ctx, attempted.ID)
	require.NoError(t, err)
	require.False(t, allowed)
	handled, applied, durable, err := f.refresh.PersistAntigravityManagerRefresh(ctx, attempted, map[string]any{"access_token": "SYNTHETIC_STALE_PROXY_ACCESS"}, lease)
	require.NoError(t, err)
	require.True(t, handled)
	require.False(t, applied)
	require.Equal(t, "inactive", durable.Status)
	var after int
	require.NoError(t, integrationDB.QueryRow("SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1", attempted.ID).Scan(&after))
	require.Greater(t, after, before)
}

func TestAntigravityManagerLifecycleProjectChangeSavesTokenAndRequiresVerification(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	attempted := f.activate(t)
	_, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.NoError(t, err)
	_, applied, durable, err := f.refresh.PersistAntigravityManagerRefresh(ctx, attempted, map[string]any{"access_token": "SYNTHETIC_SCOPE_ACCESS", "refresh_token": "SYNTHETIC_SCOPE_REFRESH", "project_id": "different-project"}, lease)
	require.NoError(t, err)
	require.True(t, applied)
	require.Equal(t, "SYNTHETIC_SCOPE_REFRESH", durable.GetCredential("refresh_token"))
	require.Equal(t, "different-project", durable.GetCredential("project_id"))
	require.Equal(t, "inactive", durable.Status)
	require.False(t, durable.Schedulable)
}

func TestAntigravityManagerLifecycleCASParticipatesInOuterRollback(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	attempted := f.activate(t)
	_, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.NoError(t, err)
	tx, err := integrationEntClient.Tx(ctx)
	require.NoError(t, err)
	_, applied, _, err := f.refresh.PersistAntigravityManagerRefresh(dbent.NewTxContext(ctx, tx), attempted, map[string]any{"access_token": "SYNTHETIC_ROLLBACK_ACCESS"}, lease)
	require.NoError(t, err)
	require.True(t, applied)
	require.NoError(t, tx.Rollback())
	actual, err := f.repo.GetByID(ctx, attempted.ID)
	require.NoError(t, err)
	require.Equal(t, attempted.Credentials, actual.Credentials)
	var generation int64
	require.NoError(t, integrationDB.QueryRow("SELECT token_generation FROM antigravity_manager_account_lifecycle WHERE account_id=$1", attempted.ID).Scan(&generation))
	require.Zero(t, generation)
	require.NoError(t, f.refresh.ReleaseAntigravityManagerRefresh(ctx, attempted.ID, lease))
}

func TestAntigravityManagerLifecycleBackfillUsesCommittedReceiptOnly(t *testing.T) {
	ctx := context.Background()
	proven := newAntigravityManagerLifecycleFixture(t, false, false)
	forged := newAntigravityManagerLifecycleFixture(t, false, false)
	batchID := uuid.NewString()
	result, err := json.Marshal(map[string]any{"rows": []map[string]any{{"status": "created", "account_id": proven.account.ID, "email": "proven@example.invalid"}}})
	require.NoError(t, err)
	_, err = integrationDB.Exec(`INSERT INTO antigravity_manager_import_batches
        (id,actor_scope,source_sha256,options_sha256,preview_json,confirmation_sha256,result_json,expires_at)
        VALUES($1,'fixture-backfill',$2,$2,'{}',$2,$3::jsonb,NOW()+INTERVAL '15 minutes')`, batchID, strings.Repeat("a", 64), string(result))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM antigravity_manager_import_batches WHERE id=$1", batchID)
		require.NoError(t, err)
	})
	forged.account.Extra = map[string]any{"antigravity_manager_import_batch": batchID, "antigravity_manager_import_state": "active_verified"}
	require.NoError(t, forged.repo.Update(ctx, forged.account))
	migration, err := os.ReadFile("../../migrations/254_antigravity_manager_lifecycle.sql")
	require.NoError(t, err)
	_, err = integrationDB.Exec(string(migration))
	require.NoError(t, err)
	managed, allowed, err := proven.eligibility.CheckAntigravityManagerEligibility(ctx, proven.account.ID)
	require.NoError(t, err)
	require.True(t, managed)
	require.False(t, allowed)
	managed, allowed, err = forged.eligibility.CheckAntigravityManagerEligibility(ctx, forged.account.ID)
	require.NoError(t, err)
	require.False(t, managed)
	require.True(t, allowed)
}

func TestAntigravityManagerLifecycleOuterTransactionPreservesLegacyRefresh(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"legacy", "managed", "registered_in_outer_transaction"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAntigravityManagerLifecycleFixture(t, scenario == "managed", false)
			tx, err := integrationEntClient.Tx(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			txctx := dbent.NewTxContext(ctx, tx)
			if scenario == "registered_in_outer_transaction" {
				_, err = tx.Client().ExecContext(txctx, `INSERT INTO antigravity_manager_account_lifecycle
                    (account_id,credentials_fingerprint,proxy_fingerprint)
                    SELECT id,antigravity_manager_credentials_fingerprint(credentials),
                      antigravity_manager_proxy_fingerprint(proxy_id) FROM accounts WHERE id=$1`, f.account.ID)
				require.NoError(t, err)
			}
			managed, lease, err := f.refresh.BeginAntigravityManagerRefresh(txctx, f.account)
			require.Empty(t, lease)
			if scenario == "legacy" {
				require.NoError(t, err)
				require.False(t, managed, "an unmanaged account must retain the scoped legacy path")
			} else {
				require.True(t, managed)
				require.ErrorIs(t, err, service.ErrAntigravityManagerLifecycleUnavailable)
			}
			_, err = tx.Client().ExecContext(txctx, "SELECT 1")
			require.NoError(t, err, "inspection must not start or abort a nested transaction")
		})
	}
}

func TestAntigravityManagerLifecycleSuccessfulRefreshConsumesOnlyForceRefreshMarkers(t *testing.T) {
	ctx := context.Background()
	f := newAntigravityManagerLifecycleFixture(t, true, false)
	f.activate(t)
	_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=COALESCE(extra,'{}'::jsonb)||
        '{"antigravity_force_token_refresh":true,"antigravity_force_token_refresh_reason":"oauth_401","antigravity_force_token_refresh_at":"synthetic-observation","retain_marker":{"owner":"unchanged"}}'::jsonb
        WHERE id=$1`, f.account.ID)
	require.NoError(t, err)
	attempted, err := f.repo.GetByID(ctx, f.account.ID)
	require.NoError(t, err)
	refresher := service.NewAntigravityTokenRefresher(nil)
	require.True(t, refresher.NeedsRefresh(attempted, 0))
	_, lease, err := f.refresh.BeginAntigravityManagerRefresh(ctx, attempted)
	require.NoError(t, err)
	replacement := map[string]any{"access_token": "SYNTHETIC_CONSUMED_MARKER_ACCESS", "refresh_token": "SYNTHETIC_CONSUMED_MARKER_REFRESH", "expires_at": strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)}
	handled, applied, rejected, err := f.refresh.PersistAntigravityManagerRefresh(ctx, attempted, replacement, uuid.NewString())
	require.NoError(t, err)
	require.True(t, handled)
	require.False(t, applied)
	require.True(t, refresher.NeedsRefresh(rejected, 0), "CAS miss must not consume the pending observation")
	require.Equal(t, true, rejected.Extra["antigravity_force_token_refresh"])
	handled, applied, durable, err := f.refresh.PersistAntigravityManagerRefresh(ctx, attempted, replacement, lease)
	require.NoError(t, err)
	require.True(t, handled && applied)
	require.False(t, refresher.NeedsRefresh(durable, 0), "a successful refresh must not schedule another forced refresh")
	require.Equal(t, false, durable.Extra["antigravity_force_token_refresh"])
	require.Equal(t, "", durable.Extra["antigravity_force_token_refresh_reason"])
	require.Equal(t, "", durable.Extra["antigravity_force_token_refresh_at"])
	require.Equal(t, map[string]any{"owner": "unchanged"}, durable.Extra["retain_marker"])
	require.Equal(t, "active", durable.Status)
	require.True(t, durable.Schedulable)
}
