//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// This exercises the migration runner with two embedded histories on one
// scratch database. Running an actual older binary remains a release check.
func TestAntigravityNativeUpgradeRollbackAndRestart(t *testing.T) {
	ctx := context.Background()
	db := newScratchMigrationDatabase(t, "ag_rollback")
	files := []string{
		"253_antigravity_manager_import_batches.sql",
		"254_antigravity_manager_lifecycle.sql",
		"255_antigravity_quota_refresh.sql",
		"256_antigravity_manager_replacements.sql",
		"257_antigravity_usage_evidence.sql",
	}
	previous := migrationsFSWithout(t, files...)
	require.NoError(t, applyMigrationsFS(ctx, db, previous))
	before := appliedMigrationChecksums(t, db)
	insertAccount := func(name string) int64 {
		t.Helper()
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts
			(name,platform,type,status,schedulable,credentials)
			VALUES ($1,'antigravity','oauth','active',TRUE,'{"access_token":"SYNTHETIC_ONLY"}')
			RETURNING id`, name).Scan(&id))
		return id
	}
	legacy := insertAccount("legacy")
	managed := insertAccount("managed")
	pending := insertAccount("pending")
	// Simulate an interrupted rollout after 253, with committed import
	// receipts and two accounts an older writer left active.
	require.NoError(t, applyMigrationsFS(ctx, db, migrationsFSWithout(t, files[1:]...)))
	batch := uuid.NewString()
	_, err := db.ExecContext(ctx, `INSERT INTO antigravity_manager_import_batches
		(id,actor_scope,source_sha256,options_sha256,preview_json,confirmation_sha256,result_json,expires_at)
		VALUES ($1,'admin:fixture',repeat('a',64),repeat('b',64),'{}',repeat('c',64),
			jsonb_build_object('rows',jsonb_build_array(
				jsonb_build_object('status','created','account_id',$2::bigint),
				jsonb_build_object('status','created','account_id',$3::bigint))),
			NOW()+INTERVAL '15 minutes')`, batch, managed, pending)
	require.NoError(t, err)
	require.NoError(t, ApplyMigrations(ctx, db))
	after := appliedMigrationChecksums(t, db)
	require.ElementsMatch(t, files, addedMigrations(before, after))
	for name, checksum := range before {
		require.Equal(t, checksum, after[name], name)
	}
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := newAccountRepositoryWithSQL(client, db, nil)
	checkEligibility := func(id int64, managed, allowed bool) {
		t.Helper()
		gotManaged, gotAllowed, err := repo.CheckAntigravityManagerEligibility(ctx, id)
		require.NoError(t, err)
		require.Equal(t, managed, gotManaged)
		require.Equal(t, allowed, gotAllowed)
	}
	checkEligibility(legacy, false, true)
	checkEligibility(managed, true, false)
	checkEligibility(pending, true, false)
	var events int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT account_id) FROM scheduler_outbox
		WHERE event_type='account_changed' AND account_id IN ($1,$2)`, managed, pending).Scan(&events))
	require.Equal(t, 2, events)

	// Seed a completed activation and a separate verified but inactive
	// replacement. Keep their state and receipt distinct through the rollback.
	_, err = db.ExecContext(ctx, `UPDATE antigravity_manager_account_lifecycle SET
		state=CASE WHEN account_id=$1 THEN 'active_verified' ELSE 'verified_ready' END,
		verification_id=$3,verified_at=NOW(),verified_by='admin:fixture',verified_auth_epoch=auth_epoch,
		verified_control_revision=control_revision,subject='fixture-'||account_id,project_id='fixture'
		WHERE account_id IN ($1,$2)`, managed, pending, uuid.NewString())
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO antigravity_manager_replacements
		(operation_id,batch_id,source_index,account_id,state,lease_until)
		VALUES ($1,$2,1,$3,'replaced',NOW())`, uuid.NewString(), batch, pending)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE accounts SET status='active',schedulable=TRUE,
		extra='{"antigravity_quota_protection":{"mode":"enforce","reserve_percent":10,"resume_percent":20,"max_age_seconds":600},"antigravity_quota_snapshot":{"fixture":true}}'
		WHERE id=$1`, managed)
	require.NoError(t, err)
	checkEligibility(managed, true, true)
	a, err := repo.GetByID(ctx, managed)
	require.NoError(t, err)
	quotaLease, _, err := repo.ClaimAntigravityQuotaRefresh(ctx, a, false)
	require.NoError(t, err)
	require.NotEmpty(t, quotaLease)
	require.NoError(t, repo.UpdateExtra(ctx, managed, map[string]any{
		service.AntigravityQuotaProtectionKey: map[string]any{"mode": "off"},
	}))
	now := time.Now().UTC()
	require.NoError(t, repo.FinishAntigravityQuotaRefresh(ctx, a, quotaLease, &service.UsageInfo{
		UpdatedAt: &now, AntigravityQuota: map[string]*service.AntigravityModelQuota{"gemini-3-flash": {Utilization: 97}},
	}))
	checkEligibility(managed, true, true)
	a, err = repo.GetByID(ctx, managed)
	require.NoError(t, err)
	require.NotContains(t, a.Extra, service.AntigravityQuotaSnapshotKey)
	_, refreshLease, err := repo.BeginAntigravityManagerRefresh(ctx, a)
	require.NoError(t, err)
	require.NotEmpty(t, refreshLease)
	require.NoError(t, repo.SetSchedulable(ctx, managed, false))
	handled, applied, stopped, err := repo.PersistAntigravityManagerRefresh(ctx, a,
		map[string]any{"access_token": "SYNTHETIC_AFTER_STOP"}, refreshLease)
	require.NoError(t, err)
	require.True(t, handled && applied)
	require.False(t, stopped.Schedulable)
	require.Equal(t, "inactive", stopped.Status)
	checkEligibility(managed, true, false)

	var userID, keyID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,balance)
		VALUES ('rollback@example.invalid','synthetic',100) RETURNING id`).Scan(&userID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name)
		VALUES ($1,$2,'rollback') RETURNING id`, userID, uuid.NewString()).Scan(&keyID))
	writer := NewUsageLogRepository(client, db).(service.AntigravityUsageEvidenceWriter)
	evidence := service.AntigravityUsageEvidence{
		RequestID: uuid.NewString(), APIKeyID: keyID, AccountID: managed, UserID: userID,
		State: service.AntigravityUsagePending, RequestedModel: "fixture", UpstreamModel: "fixture", Stream: true,
	}
	require.NoError(t, writer.RecordAntigravityUsageEvidence(ctx, evidence))
	assertPreserved := func() {
		t.Helper()
		require.Equal(t, after, appliedMigrationChecksums(t, db))
		checkEligibility(legacy, false, true)
		checkEligibility(managed, true, false)
		checkEligibility(pending, true, false)
		var states, ready, receipts, leases, unresolved, billed int
		var balance float64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM accounts a JOIN antigravity_manager_account_lifecycle l ON a.id=l.account_id
				WHERE a.id=$1 AND a.status='inactive' AND NOT a.schedulable AND l.state='pending_verification'
				AND l.lease_until IS NULL AND l.verification_id IS NULL AND l.token_generation=1
				AND a.credentials->>'access_token'='SYNTHETIC_AFTER_STOP'),
			(SELECT COUNT(*) FROM antigravity_manager_account_lifecycle WHERE account_id=$2 AND state='verified_ready'),
			(SELECT COUNT(*) FROM antigravity_manager_replacements WHERE account_id=$2 AND batch_id=$3 AND state='replaced'),
			(SELECT COUNT(*) FROM antigravity_quota_refresh WHERE account_id=$1),
			(SELECT COUNT(*) FROM antigravity_usage_pending WHERE account_id=$1 AND api_key_id=$4),
			(SELECT COUNT(*) FROM usage_logs WHERE api_key_id=$4),
			(SELECT balance FROM users WHERE id=$5)`, managed, pending, batch, keyID, userID).
			Scan(&states, &ready, &receipts, &leases, &unresolved, &billed, &balance))
		require.Equal(t, []int{1, 1, 1, 0, 1, 0}, []int{states, ready, receipts, leases, unresolved, billed})
		require.Equal(t, 100.0, balance)
	}
	require.NoError(t, applyMigrationsFS(ctx, db, previous))
	assertPreserved()
	for _, id := range []int64{managed, pending} {
		_, err = db.ExecContext(ctx, "UPDATE accounts SET status='active',schedulable=TRUE WHERE id=$1", id)
		requireAntigravityManagerConstraint(t, err, "antigravity_manager_verification_required")
	}
	_, err = db.ExecContext(ctx, "UPDATE accounts SET name='legacy-edited' WHERE id=$1", legacy)
	require.NoError(t, err)
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, writer.RecordAntigravityUsageEvidence(ctx, evidence))
	assertPreserved()
}
