package repository

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
)

// All ordinary create, patch and bulk paths discard the server-owned sample.
// A full update restores the currently locked value, never the client's copy.
func cleanAntigravityQuotaExtra(extra map[string]any) (map[string]any, error) {
	if _, err := service.AntigravityQuotaProtectionPolicyFor(extra); err != nil {
		return nil, err
	}
	if _, exists := extra[service.AntigravityQuotaSnapshotKey]; !exists {
		return extra, nil
	}
	clean := copyJSONMap(extra)
	delete(clean, service.AntigravityQuotaSnapshotKey)
	return clean, nil
}

func restoreAntigravityQuotaSnapshot(ctx context.Context, client *dbent.Client, account *service.Account, extra map[string]any, unchanged bool) (map[string]any, error) {
	clean, err := cleanAntigravityQuotaExtra(extra)
	if err != nil {
		return nil, err
	}
	if !unchanged || account.Platform != service.PlatformAntigravity || account.Type != service.AccountTypeOAuth {
		return clean, nil
	}
	policy, err := service.AntigravityQuotaProtectionPolicyFor(clean)
	if err != nil || policy.Mode == "off" {
		return clean, err
	}
	// lockAndMergeAccountProbeExtra already owns the account row. Avoid
	// changing the common projection and SQL scan layout for other providers.
	rows, err := client.QueryContext(ctx, "SELECT extra -> 'antigravity_quota_snapshot' FROM accounts WHERE id=$1", account.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var raw []byte
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, service.ErrAccountNotFound
	}
	if err := rows.Scan(&raw); err != nil {
		return nil, err
	}
	if value, present, err := decodeAccountExtraJSON(raw); err != nil {
		return nil, err
	} else if present {
		if clean == nil {
			clean = make(map[string]any)
		}
		clean[service.AntigravityQuotaSnapshotKey] = value
	}
	return clean, rows.Err()
}

func (r *accountRepository) ListDueAntigravityQuotaProtectionAccounts(ctx context.Context, limit int) ([]*service.Account, error) {
	if limit < 1 {
		return nil, nil
	}
	if limit > 64 {
		limit = 64
	}
	rows, err := r.sql.QueryContext(ctx, `
        SELECT a.id
        FROM accounts a LEFT JOIN antigravity_quota_refresh q ON q.account_id=a.id
        WHERE a.deleted_at IS NULL AND a.platform='antigravity' AND a.type='oauth'
          AND a.status='active' AND a.schedulable
          AND a.extra->'antigravity_quota_protection'->>'mode' IN ('observe','enforce')
          AND COALESCE(a.credentials->>'access_token','') <> ''
          AND (q.lease_until IS NULL OR q.lease_until <= NOW())
          AND (q.next_refresh_at IS NULL OR q.next_refresh_at <= NOW())
        ORDER BY q.next_refresh_at NULLS FIRST, a.id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return r.GetByIDs(ctx, ids)
}

const antigravityQuotaRefreshLeaseTTL = 40 * time.Second

// Claims are short transactions. Neither the account lock nor the PostgreSQL
// connection is held while waiting for the upstream quota response.
func (r *accountRepository) ClaimAntigravityQuotaRefresh(ctx context.Context, account *service.Account, force bool) (string, *service.UsageInfo, error) {
	if account == nil || account.ID <= 0 || dbent.TxFromContext(ctx) != nil {
		return "", nil, service.ErrAccountNotFound
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = tx.Rollback() }()
	db := tx.Client()
	_, valid, err := lockAntigravityQuotaSource(ctx, db, account)
	if err != nil || !valid {
		return "", nil, err
	}
	lease := uuid.NewString()
	// Manual refreshes can bypass the normal poll interval. They still share
	// the same lease and a short re-click cooldown across all instances.
	result, err := db.ExecContext(ctx, `
        INSERT INTO antigravity_quota_refresh(account_id,lease_id,lease_until,last_attempt_at)
        VALUES($1,$2,NOW()+$3*INTERVAL '1 second',NOW())
        ON CONFLICT(account_id) DO UPDATE SET lease_id=EXCLUDED.lease_id,
            lease_until=EXCLUDED.lease_until,last_attempt_at=EXCLUDED.last_attempt_at
        WHERE (antigravity_quota_refresh.lease_until IS NULL OR antigravity_quota_refresh.lease_until<=NOW())
          AND (antigravity_quota_refresh.next_refresh_at<=NOW()
               OR ($4 AND antigravity_quota_refresh.last_attempt_at<NOW()-INTERVAL '5 seconds'))`,
		account.ID, lease, int(antigravityQuotaRefreshLeaseTTL.Seconds()), force)
	if err != nil {
		return "", nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", nil, err
	}
	if n == 0 {
		cached, cacheErr := readAntigravityQuotaCache(ctx, db, account.ID)
		return "", cached, cacheErr
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	return lease, nil, nil
}

func readAntigravityQuotaCache(ctx context.Context, db *dbent.Client, id int64) (*service.UsageInfo, error) {
	rows, err := db.QueryContext(ctx, `SELECT usage_json, failures FROM antigravity_quota_refresh
        WHERE account_id=$1 AND last_success_at > NOW()-INTERVAL '3 minutes'`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var data []byte
	var failures int
	if err := rows.Scan(&data, &failures); err != nil {
		return nil, err
	}
	if failures > 0 {
		return &service.UsageInfo{ErrorCode: "quota_fetch_failed", Error: "Antigravity quota fetch failed"}, nil
	}
	if len(data) == 0 {
		return nil, nil
	}
	var cached service.UsageInfo
	if err := json.Unmarshal(data, &cached); err != nil {
		return nil, err
	}
	return &cached, rows.Err()
}

// Match provider identity and policy under the same row lock used to publish
// the projection. A late read cannot be applied after a proxy/credential edit.
func lockAntigravityQuotaSource(ctx context.Context, db *dbent.Client, account *service.Account) (map[string]any, bool, error) {
	proxyMatches, err := lockAntigravityManagerRefreshProxy(ctx, db, account)
	if err != nil || !proxyMatches {
		return nil, false, err
	}
	credentials, err := json.Marshal(account.Credentials)
	if err != nil {
		return nil, false, err
	}
	policy, err := json.Marshal(account.Extra[service.AntigravityQuotaProtectionKey])
	if err != nil {
		return nil, false, err
	}
	rows, err := db.QueryContext(ctx, `
        SELECT extra -> 'antigravity_quota_protection',extra -> 'antigravity_quota_snapshot'
        FROM accounts WHERE id=$1 AND deleted_at IS NULL AND platform='antigravity' AND type='oauth'
          AND credentials=$2::jsonb AND proxy_id IS NOT DISTINCT FROM $3::bigint
          AND extra -> 'antigravity_quota_protection'=$4::jsonb
          AND extra -> 'antigravity_quota_protection'->>'mode' IN ('observe','enforce')
        FOR UPDATE`, account.ID, string(credentials), account.ProxyID, string(policy))
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return nil, false, rows.Err()
	}
	var policyJSON, snapshotJSON []byte
	if err := rows.Scan(&policyJSON, &snapshotJSON); err != nil {
		return nil, false, err
	}
	extra := make(map[string]any, 2)
	for key, raw := range map[string][]byte{service.AntigravityQuotaProtectionKey: policyJSON, service.AntigravityQuotaSnapshotKey: snapshotJSON} {
		value, present, err := decodeAccountExtraJSON(raw)
		if err != nil {
			return nil, false, err
		}
		if present {
			extra[key] = value
		}
	}
	return extra, true, rows.Err()
}

func (r *accountRepository) FinishAntigravityQuotaRefresh(ctx context.Context, account *service.Account, lease string, usage *service.UsageInfo) error {
	if account == nil || account.ID <= 0 || dbent.TxFromContext(ctx) != nil {
		return service.ErrAccountNotFound
	}
	if _, err := uuid.Parse(lease); err != nil {
		return errors.New("invalid quota refresh lease")
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	db := tx.Client()
	extra, valid, err := lockAntigravityQuotaSource(ctx, db, account)
	if err != nil {
		return err
	}
	if !valid {
		_, err = db.ExecContext(ctx, "DELETE FROM antigravity_quota_refresh WHERE account_id=$1 AND lease_id=$2", account.ID, lease)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	snapshot, buildErr := service.BuildAntigravityQuotaSnapshot(extra, usage)
	if buildErr != nil || snapshot == nil {
		_, err = db.ExecContext(ctx, `UPDATE antigravity_quota_refresh SET lease_id=NULL,lease_until=NULL,
            failures=LEAST(failures+1,8),next_refresh_at=NOW()+INTERVAL '1 second'*LEAST(300,30*(1<<LEAST(failures,4)))
            WHERE account_id=$1 AND lease_id=$2`, account.ID, lease)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	projection, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	// Only normalized quota fields are retained, never the raw upstream
	// document, validation URLs, credentials, or account-specific errors.
	cached, err := json.Marshal(&service.UsageInfo{
		UpdatedAt: usage.UpdatedAt, AntigravityQuota: usage.AntigravityQuota, AntigravityQuotaGroups: usage.AntigravityQuotaGroups,
		SubscriptionTier: usage.SubscriptionTier, SubscriptionTierRaw: usage.SubscriptionTierRaw, AICredits: usage.AICredits,
		FiveHour: usage.FiveHour, AntigravityQuotaDetails: usage.AntigravityQuotaDetails, ModelForwardingRules: usage.ModelForwardingRules,
	})
	if err != nil {
		return err
	}
	if len(cached) > 1<<20 {
		return errors.New("quota display cache exceeds limit")
	}
	result, err := db.ExecContext(ctx, `UPDATE antigravity_quota_refresh SET lease_id=NULL,lease_until=NULL,failures=0,
        usage_json=$3::jsonb,last_success_at=NOW(),next_refresh_at=NOW()+INTERVAL '1 second'*$4
        WHERE account_id=$1 AND lease_id=$2 AND lease_until>NOW()`, account.ID, lease, string(cached), 120+rand.IntN(20))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	_, err = db.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(COALESCE(extra,'{}'::jsonb),
        '{antigravity_quota_snapshot}', $2::jsonb,true) WHERE id=$1`, account.ID, string(projection))
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, db, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, nil); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.syncSchedulerAccountSnapshot(ctx, account.ID)
	return nil
}
