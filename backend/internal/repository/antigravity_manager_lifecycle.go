package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

const antigravityManagerRefreshActor = "system:token_refresh"

func (r *accountRepository) CheckAntigravityManagerEligibility(ctx context.Context, accountID int64) (bool, bool, error) {
	if r == nil || r.client == nil || accountID <= 0 {
		return true, false, service.ErrAntigravityManagerLifecycleUnavailable
	}
	rows, err := clientFromContext(ctx, r.client).QueryContext(ctx, `SELECT l.account_id IS NOT NULL,
        CASE WHEN l.account_id IS NULL THEN TRUE ELSE COALESCE(
          a.platform='antigravity' AND a.type='oauth' AND a.deleted_at IS NULL
          AND a.status='active' AND a.schedulable
          AND l.state='active_verified' AND l.verification_id IS NOT NULL AND l.verified_at IS NOT NULL
          AND l.subject<>'' AND l.project_id<>''
          AND l.verified_auth_epoch=l.auth_epoch AND l.verified_control_revision=l.control_revision
          AND l.credentials_fingerprint=antigravity_manager_credentials_fingerprint(a.credentials)
          AND l.proxy_fingerprint=antigravity_manager_proxy_fingerprint(a.proxy_id)
          AND (a.proxy_id IS NULL OR (p.id IS NOT NULL AND p.deleted_at IS NULL
            AND p.status='active' AND (p.expires_at IS NULL OR p.expires_at>NOW()))),FALSE) END
        FROM accounts a LEFT JOIN antigravity_manager_account_lifecycle l ON l.account_id=a.id
        LEFT JOIN proxies p ON p.id=a.proxy_id WHERE a.id=$1`, accountID)
	if err != nil {
		return true, false, service.ErrAntigravityManagerLifecycleUnavailable
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if rows.Err() != nil {
			return true, false, service.ErrAntigravityManagerLifecycleUnavailable
		}
		// A deleted account must not be revived from an earlier token cache.
		return true, false, nil
	}
	var managed, allowed bool
	if rows.Scan(&managed, &allowed) != nil || rows.Err() != nil {
		return true, false, service.ErrAntigravityManagerLifecycleUnavailable
	}
	return managed, allowed, nil
}

// translateAntigravityManagerLifecycleError matches database invariants by
// SQLSTATE and constraint, never by an error string containing account data.
func translateAntigravityManagerLifecycleError(err error) (error, bool) {
	var databaseError *pq.Error
	if !errors.As(err, &databaseError) {
		return nil, false
	}
	if databaseError.Code == "23514" {
		switch databaseError.Constraint {
		case "antigravity_manager_verification_required":
			return service.ErrAntigravityManagerVerificationRequired, true
		case "antigravity_manager_platform_locked":
			return service.ErrAntigravityManagerPlatformLocked, true
		}
	}
	if databaseError.Code == "23505" && databaseError.Constraint == "antigravity_manager_verified_subject_unique" {
		return service.ErrAntigravityManagerIdentityConflict, true
	}
	return nil, false
}

type antigravityManagerRefreshLock struct {
	managed        bool
	matches        bool
	state          string
	operationID    sql.NullString
	operationActor sql.NullString
	leaseUntil     sql.NullTime
	proofValid     bool
	durable        *service.Account
}

// BeginAntigravityManagerRefresh claims a durable lease before contacting
// Google. The strict verifier uses the same operation columns, so two server
// paths cannot concurrently consume the same rotating refresh token.
func (r *accountRepository) BeginAntigravityManagerRefresh(ctx context.Context, attempted *service.Account) (bool, string, error) {
	if attempted == nil || attempted.Platform != service.PlatformAntigravity || attempted.Type != service.AccountTypeOAuth {
		return false, "", nil
	}
	if r == nil || r.client == nil {
		return true, "", service.ErrAntigravityManagerLifecycleUnavailable
	}
	if outer := dbent.TxFromContext(ctx); outer != nil {
		// Scoped legacy admin operations already own a transaction. Preserve
		// their old refresh path when this account has no managed lifecycle,
		// and inspect the same transaction so an uncommitted registration is
		// not mistaken for an unmanaged account.
		rows, err := outer.Client().QueryContext(ctx, "SELECT EXISTS(SELECT 1 FROM antigravity_manager_account_lifecycle WHERE account_id=$1)", attempted.ID)
		if err != nil {
			return true, "", service.ErrAntigravityManagerLifecycleUnavailable
		}
		var managed bool
		if rows.Next() {
			err = rows.Scan(&managed)
		} else {
			err = sql.ErrNoRows
		}
		if err == nil {
			err = rows.Err()
		}
		_ = rows.Close()
		if err != nil {
			return true, "", service.ErrAntigravityManagerLifecycleUnavailable
		}
		if !managed {
			return false, "", nil
		}
		// The claim must be committed before network I/O; an enclosing caller
		// transaction would conceal the lease while retaining database locks.
		return true, "", service.ErrAntigravityManagerLifecycleUnavailable
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return true, "", service.ErrAntigravityManagerLifecycleUnavailable
	}
	defer func() { _ = tx.Rollback() }()
	txctx := dbent.NewTxContext(ctx, tx)
	locked, err := r.lockAntigravityManagerRefresh(txctx, tx.Client(), attempted)
	if err != nil {
		return true, "", err
	}
	if !locked.managed {
		return false, "", nil
	}
	if locked.operationID.Valid && locked.leaseUntil.Valid && time.Now().Before(locked.leaseUntil.Time) {
		return true, "", service.ErrAntigravityManagerRefreshBusy
	}
	if !locked.matches || !locked.proofValid || locked.state != "active_verified" {
		return true, "", service.ErrAntigravityManagerRefreshChanged
	}
	leaseID := uuid.NewString()
	_, err = tx.Client().ExecContext(txctx, `UPDATE antigravity_manager_account_lifecycle
        SET operation_id=$2,operation_actor=$3,lease_until=NOW()+INTERVAL '90 seconds',updated_at=NOW()
        WHERE account_id=$1`, attempted.ID, leaseID, antigravityManagerRefreshActor)
	if err != nil || tx.Commit() != nil {
		return true, "", service.ErrAntigravityManagerLifecycleUnavailable
	}
	return true, leaseID, nil
}

// ReleaseAntigravityManagerRefresh only releases the caller's own lease. A late
// error must not clear a newer verifier's operation or another refresh claim.
func (r *accountRepository) ReleaseAntigravityManagerRefresh(ctx context.Context, accountID int64, leaseID string) error {
	if _, err := uuid.Parse(leaseID); err != nil || accountID <= 0 {
		return service.ErrAntigravityManagerRefreshChanged
	}
	if r == nil || r.client == nil {
		return service.ErrAntigravityManagerLifecycleUnavailable
	}
	_, err := clientFromContext(ctx, r.client).ExecContext(ctx, `UPDATE antigravity_manager_account_lifecycle
        SET operation_id=NULL,operation_actor=NULL,lease_until=NULL,updated_at=NOW()
        WHERE account_id=$1 AND operation_id=$2 AND operation_actor=$3`, accountID, leaseID, antigravityManagerRefreshActor)
	if err != nil {
		return service.ErrAntigravityManagerLifecycleUnavailable
	}
	return nil
}

// PersistAntigravityManagerRefresh is an account/proxy CAS, not an unconditional
// UpdateCredentials substitute. managed=true also covers CAS misses: callers
// must return the durable row and must not fall back to the legacy writer.
func (r *accountRepository) PersistAntigravityManagerRefresh(ctx context.Context, attempted *service.Account, replacement map[string]any, leaseID string) (bool, bool, *service.Account, error) {
	if attempted == nil || attempted.Platform != service.PlatformAntigravity || attempted.Type != service.AccountTypeOAuth {
		return false, false, nil, nil
	}
	if r == nil || r.client == nil {
		return true, false, nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	tx := dbent.TxFromContext(ctx)
	owned := tx == nil
	var err error
	if owned {
		tx, err = r.client.Tx(ctx)
		if err != nil {
			return true, false, nil, service.ErrAntigravityManagerLifecycleUnavailable
		}
		defer func() { _ = tx.Rollback() }()
	}
	txctx := dbent.NewTxContext(ctx, tx)
	locked, err := r.lockAntigravityManagerRefresh(txctx, tx.Client(), attempted)
	if err != nil {
		return true, false, nil, err
	}
	if !locked.managed {
		return false, false, nil, nil
	}
	if !locked.matches || leaseID == "" || !locked.operationID.Valid || locked.operationID.String != leaseID ||
		!locked.operationActor.Valid || locked.operationActor.String != antigravityManagerRefreshActor ||
		!locked.leaseUntil.Valid || !time.Now().Before(locked.leaseUntil.Time) ||
		(locked.state != "active_verified" && locked.state != "pending_verification") {
		return true, false, locked.durable, nil
	}
	credentials, reverify, err := antigravityManagerRefreshReplacement(attempted.Credentials, replacement)
	if err != nil {
		return true, false, locked.durable, err
	}
	payload, err := json.Marshal(normalizeJSONMap(credentials))
	if err != nil {
		return true, false, locked.durable, service.ErrAntigravityManagerRefreshChanged
	}
	// A manually stopped account keeps its stop even if Google already rotated
	// the token. A changed project/tier similarly saves the token but revokes
	// old quota/activation proof instead of silently routing under a new scope.
	stop := reverify || locked.state != "active_verified"
	_, err = tx.Client().ExecContext(txctx, `UPDATE antigravity_manager_account_lifecycle SET
        credentials_fingerprint=antigravity_manager_credentials_fingerprint($2::jsonb),
        token_generation=token_generation+1,
        auth_epoch=auth_epoch+CASE WHEN $3 THEN 1 ELSE 0 END,
        state=CASE WHEN $4 THEN 'pending_verification' ELSE state END,
        verification_id=CASE WHEN $4 THEN NULL ELSE verification_id END,
        verified_by=CASE WHEN $4 THEN NULL ELSE verified_by END,
        verified_at=CASE WHEN $4 THEN NULL ELSE verified_at END,
        verified_auth_epoch=CASE WHEN $4 THEN NULL ELSE verified_auth_epoch END,
        verified_control_revision=CASE WHEN $4 THEN NULL ELSE verified_control_revision END,
        quota_json=CASE WHEN $4 THEN NULL ELSE quota_json END,
        quota_observed_at=CASE WHEN $4 THEN NULL ELSE quota_observed_at END,
        activated_at=CASE WHEN $4 THEN NULL ELSE activated_at END,
        reason=CASE WHEN $3 THEN 'refresh_scope_changed' ELSE reason END,
        operation_id=NULL,operation_actor=NULL,lease_until=NULL,updated_at=NOW()
        WHERE account_id=$1`, attempted.ID, string(payload), reverify, stop)
	if err != nil {
		return true, false, nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	_, err = tx.Client().ExecContext(txctx, `UPDATE accounts SET credentials=$2::jsonb,
        extra=COALESCE(extra,'{}'::jsonb)||'{"antigravity_force_token_refresh":false,"antigravity_force_token_refresh_reason":"","antigravity_force_token_refresh_at":""}'::jsonb,
        status=CASE WHEN $3 THEN 'inactive' ELSE status END,
        schedulable=CASE WHEN $3 THEN FALSE ELSE schedulable END,updated_at=NOW()
        WHERE id=$1`, attempted.ID, string(payload), stop)
	if err != nil {
		return true, false, nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	if err := enqueueSchedulerOutbox(txctx, tx.Client(), service.SchedulerOutboxEventAccountChanged, &attempted.ID, nil, nil); err != nil {
		return true, false, nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	durable, err := r.GetByID(txctx, attempted.ID)
	if err != nil {
		return true, false, nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	service.AfterAccountCommit(txctx, func(committed context.Context) {
		r.syncSchedulerAccountSnapshotDetached(committed, attempted.ID)
	})
	if owned && tx.Commit() != nil {
		return true, false, nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	return true, true, durable, nil
}

func antigravityManagerRefreshReplacement(expected, replacement map[string]any) (map[string]any, bool, error) {
	accessToken, ok := replacement["access_token"].(string)
	if !ok || strings.TrimSpace(accessToken) == "" {
		return nil, false, service.ErrAntigravityManagerRefreshChanged
	}
	merged := make(map[string]any, len(expected)+len(replacement))
	for key, value := range expected {
		merged[key] = value
	}
	for _, key := range []string{"access_token", "refresh_token", "expires_at", "expires_in", "token_type", "scope", "_token_version", "email", "project_id", "plan_type"} {
		if value, present := replacement[key]; present {
			if key == "refresh_token" {
				if token, ok := value.(string); !ok || strings.TrimSpace(token) == "" {
					continue
				}
			}
			merged[key] = value
		}
	}
	reverify := false
	for _, key := range []string{"email", "project_id", "plan_type", "scope"} {
		if !reflect.DeepEqual(expected[key], merged[key]) {
			reverify = true
		}
	}
	return merged, reverify, nil
}

func (r *accountRepository) lockAntigravityManagerRefresh(ctx context.Context, client *dbent.Client, attempted *service.Account) (*antigravityManagerRefreshLock, error) {
	result := &antigravityManagerRefreshLock{}
	rows, err := client.QueryContext(ctx, "SELECT EXISTS(SELECT 1 FROM antigravity_manager_account_lifecycle WHERE account_id=$1)", attempted.ID)
	if err != nil {
		return nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	if rows.Next() {
		err = rows.Scan(&result.managed)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	if !result.managed {
		return result, nil
	}
	proxyMatches, err := lockAntigravityManagerRefreshProxy(ctx, client, attempted)
	if err != nil {
		return nil, err
	}
	expected, err := json.Marshal(normalizeJSONMap(attempted.Credentials))
	if err != nil {
		return nil, service.ErrAntigravityManagerRefreshChanged
	}
	rows, err = client.QueryContext(ctx, `SELECT credentials=$2::jsonb,
        proxy_id IS NOT DISTINCT FROM $3::bigint,
        platform='antigravity' AND type='oauth' AND deleted_at IS NULL,
        antigravity_manager_credentials_fingerprint(credentials),
        antigravity_manager_proxy_fingerprint(proxy_id)
        FROM accounts WHERE id=$1 FOR UPDATE`, attempted.ID, string(expected), attempted.ProxyID)
	if err != nil {
		return nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	var credentialsMatch, proxyIDMatch, eligible bool
	var currentCredentials, currentProxy string
	if rows.Next() {
		err = rows.Scan(&credentialsMatch, &proxyIDMatch, &eligible, &currentCredentials, &currentProxy)
	} else {
		err = sql.ErrNoRows
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return nil, service.ErrAntigravityManagerRefreshChanged
	}
	rows, err = client.QueryContext(ctx, `SELECT state,credentials_fingerprint,proxy_fingerprint,
        operation_id::text,operation_actor,lease_until,
        COALESCE(verification_id IS NOT NULL AND verified_at IS NOT NULL AND subject<>'' AND project_id<>''
          AND verified_auth_epoch=auth_epoch AND verified_control_revision=control_revision,FALSE)
        FROM antigravity_manager_account_lifecycle WHERE account_id=$1 FOR UPDATE`, attempted.ID)
	if err != nil {
		return nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	var boundCredentials, boundProxy string
	if rows.Next() {
		err = rows.Scan(&result.state, &boundCredentials, &boundProxy, &result.operationID, &result.operationActor, &result.leaseUntil, &result.proofValid)
	} else {
		err = sql.ErrNoRows
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	result.matches = credentialsMatch && proxyIDMatch && eligible && proxyMatches && currentCredentials == boundCredentials && currentProxy == boundProxy
	result.durable, err = r.GetByID(ctx, attempted.ID)
	if err != nil {
		return nil, service.ErrAntigravityManagerLifecycleUnavailable
	}
	return result, nil
}

func lockAntigravityManagerRefreshProxy(ctx context.Context, client *dbent.Client, attempted *service.Account) (bool, error) {
	if attempted.ProxyID == nil {
		return attempted.Proxy == nil, nil
	}
	rows, err := client.QueryContext(ctx, `SELECT protocol,host,port,COALESCE(username,''),COALESCE(password,''),
        status,expires_at,deleted_at,COALESCE(fallback_mode,'none'),backup_proxy_id
        FROM proxies WHERE id=$1 FOR SHARE`, *attempted.ProxyID)
	if err != nil {
		return false, service.ErrAntigravityManagerLifecycleUnavailable
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return false, nil
	}
	var actual service.Proxy
	var expiresAt, deletedAt sql.NullTime
	var backupID sql.NullInt64
	if err := rows.Scan(&actual.Protocol, &actual.Host, &actual.Port, &actual.Username, &actual.Password, &actual.Status, &expiresAt, &deletedAt, &actual.FallbackMode, &backupID); err != nil {
		return false, service.ErrAntigravityManagerLifecycleUnavailable
	}
	if err := rows.Err(); err != nil {
		return false, service.ErrAntigravityManagerLifecycleUnavailable
	}
	previous := attempted.Proxy
	if previous == nil || previous.ID != *attempted.ProxyID || deletedAt.Valid || actual.Status != service.StatusActive ||
		(expiresAt.Valid && !time.Now().Before(expiresAt.Time)) {
		return false, nil
	}
	expiryMatches := previous.ExpiresAt == nil && !expiresAt.Valid || previous.ExpiresAt != nil && expiresAt.Valid && previous.ExpiresAt.Equal(expiresAt.Time)
	backupMatches := previous.BackupProxyID == nil && !backupID.Valid || previous.BackupProxyID != nil && backupID.Valid && *previous.BackupProxyID == backupID.Int64
	return expiryMatches && backupMatches && previous.Protocol == actual.Protocol && previous.Host == actual.Host &&
		previous.Port == actual.Port && previous.Username == actual.Username && previous.Password == actual.Password &&
		previous.Status == actual.Status && previous.FallbackMode == actual.FallbackMode, nil
}
