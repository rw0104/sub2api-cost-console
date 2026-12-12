package service

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

// AntigravityManagerCredentialReplacer is available on the same coordinator
// as verification so both flows use one application-owned client factory.
type AntigravityManagerCredentialReplacer interface {
	ReplaceAntigravityManagerCredentials(context.Context, string, AntigravityManagerReplacementInput) (*AntigravityManagerReplacementResult, error)
}

type AntigravityManagerReplacementInput struct {
	BatchID           string    `json:"batch_id"`
	Data              []byte    `json:"-"`
	Index             int       `json:"index"`
	TargetAccountID   int64     `json:"target_account_id"`
	ExpectedUpdatedAt time.Time `json:"expected_updated_at"`
	OperationID       string    `json:"operation_id"`
}

type AntigravityManagerReplacementResult struct {
	AccountID int64  `json:"account_id"`
	Status    string `json:"status"`
	Replayed  bool   `json:"replayed"`
}

type managerReplacementAttempt struct {
	input  AntigravityManagerReplacementInput
	actor  string
	digest string
	row    AntigravityManagerImportRow
	target *managerReplacementTarget
}

// These values live only for one operation. No account, token or identity
// fingerprint is copied into the replacement receipt.
type managerReplacementTarget struct {
	account            *Account
	credentials, proxy string
	epoch, revision    int64
	subject            string
}

func newManagerReplacementAttempt(actor string, input AntigravityManagerReplacementInput) (*managerReplacementAttempt, error) {
	batch, err := uuid.Parse(input.BatchID)
	if err != nil || batch == uuid.Nil {
		return nil, antigravityManagerImportError(http.StatusBadRequest, "INVALID_REPLACEMENT")
	}
	operation, err := uuid.Parse(input.OperationID)
	if err != nil || operation == uuid.Nil || input.TargetAccountID <= 0 || input.ExpectedUpdatedAt.IsZero() || input.Index < 0 {
		return nil, antigravityManagerImportError(http.StatusBadRequest, "INVALID_REPLACEMENT")
	}
	document, err := parseAntigravityManagerImportRequest(input.Data)
	if err != nil {
		return nil, err
	}
	if input.Index >= len(document.Accounts) || document.Accounts[input.Index].State != AntigravityManagerImportCandidate {
		return nil, antigravityManagerImportError(http.StatusBadRequest, "INVALID_REPLACEMENT")
	}
	input.OperationID, input.BatchID = operation.String(), batch.String()
	input.Data = nil
	return &managerReplacementAttempt{actor: actor, input: input, digest: document.Digest, row: document.Accounts[input.Index]}, nil
}

func (s *antigravityManagerLifecycleService) ReplaceAntigravityManagerCredentials(ctx context.Context, actor string, input AntigravityManagerReplacementInput) (*AntigravityManagerReplacementResult, error) {
	if err := antigravityManagerImportAllowed(ctx, actor); err != nil {
		return nil, err
	}
	attempt, err := newManagerReplacementAttempt(actor, input)
	if err != nil {
		return nil, err
	}
	replay, err := s.claimManagerReplacement(ctx, attempt)
	if err != nil {
		return nil, err
	}
	if !replay {
		err = s.verifyManagerReplacement(ctx, attempt)
		if err != nil {
			s.failManagerReplacement(ctx, attempt, err)
			return nil, err
		}
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	s.notify(cleanup, input.TargetAccountID)
	return &AntigravityManagerReplacementResult{AccountID: input.TargetAccountID, Status: "replaced", Replayed: replay}, nil
}

func managerReplacementStoreError() error {
	return antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
}

func managerReplacementConflict(reason string) error {
	return antigravityManagerImportError(http.StatusConflict, reason)
}

func (a *managerReplacementAttempt) readBatch(ctx context.Context, db *dbent.Client) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT source_sha256,preview_json,expires_at>clock_timestamp()
		FROM antigravity_manager_import_batches WHERE id=$1 AND actor_scope=$2 FOR UPDATE`, a.input.BatchID, a.actor)
	if err != nil {
		return false, managerReplacementStoreError()
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if rows.Err() != nil {
			return false, managerReplacementStoreError()
		}
		return false, antigravityManagerImportError(http.StatusNotFound, "BATCH_NOT_FOUND")
	}
	var digest string
	var raw []byte
	var current bool
	if rows.Scan(&digest, &raw, &current) != nil {
		return false, managerReplacementStoreError()
	}
	var preview AntigravityManagerImportPreview
	if digest != a.digest || json.Unmarshal(raw, &preview) != nil || preview.BatchID != a.input.BatchID || a.input.Index >= len(preview.Rows) {
		return false, managerReplacementConflict("PREVIEW_MISMATCH")
	}
	row := preview.Rows[a.input.Index]
	if row.State != "conflict" || row.Index != a.input.Index || row.ExistingAccountID != a.input.TargetAccountID ||
		row.ExistingUpdatedAt == nil || !row.ExistingUpdatedAt.Equal(a.input.ExpectedUpdatedAt) || row.Email != a.row.Email {
		return false, managerReplacementConflict("PREVIEW_MISMATCH")
	}
	return current, nil
}

// A replay is checked before expiry and account version checks. A successfully
// replaced account necessarily has a different version by the time of replay.
func (a *managerReplacementAttempt) receipt(ctx context.Context, db *dbent.Client) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT operation_id::text,state,reason,lease_until>clock_timestamp()
		FROM antigravity_manager_replacements WHERE batch_id=$1 AND source_index=$2 FOR UPDATE`, a.input.BatchID, a.input.Index)
	if err != nil {
		return false, managerReplacementStoreError()
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if rows.Err() != nil {
			return false, managerReplacementStoreError()
		}
		return false, nil
	}
	var operation, state, reason string
	var current bool
	if rows.Scan(&operation, &state, &reason, &current) != nil {
		return false, managerReplacementStoreError()
	}
	if operation != a.input.OperationID {
		return false, managerReplacementConflict("REPLACEMENT_MISMATCH")
	}
	switch state {
	case "replaced":
		return true, nil
	case "running":
		if current {
			return false, managerReplacementConflict("REPLACEMENT_BUSY")
		}
	case "failed":
		return false, managerReplacementConflict(managerReplacementPublicReason(reason))
	}
	return false, managerReplacementConflict("REPLACEMENT_REAUTHORIZE")
}

func (s *antigravityManagerLifecycleService) claimManagerReplacement(ctx context.Context, a *managerReplacementAttempt) (bool, error) {
	tx, err := s.admin.entClient.Tx(ctx)
	if err != nil {
		return false, managerReplacementStoreError()
	}
	defer func() { _ = tx.Rollback() }()
	ctx = dbent.NewTxContext(ctx, tx)
	db := tx.Client()
	current, err := a.readBatch(ctx, db)
	if err != nil {
		return false, err
	}
	if replay, err := a.receipt(ctx, db); replay || err != nil {
		return replay, err
	}
	if !current {
		return false, antigravityManagerImportError(http.StatusGone, "PREVIEW_EXPIRED")
	}
	a.target, err = s.lockManagerReplacementTarget(ctx, db, a.input)
	if err != nil {
		return false, err
	}
	// A crashed operation cannot be replayed against a possibly consumed
	// grant. Release its target reservation only for a fresh preview.
	if _, err := db.ExecContext(ctx, `UPDATE antigravity_manager_replacements
		SET state='failed',reason='REPLACEMENT_REAUTHORIZE'
		WHERE account_id=$1 AND state='running' AND lease_until<=clock_timestamp()`, a.input.TargetAccountID); err != nil {
		return false, managerReplacementStoreError()
	}
	result, err := db.ExecContext(ctx, `INSERT INTO antigravity_manager_replacements
		(operation_id,batch_id,source_index,account_id,state,lease_until)
		VALUES ($1,$2,$3,$4,'running',clock_timestamp()+INTERVAL '90 seconds') ON CONFLICT DO NOTHING`,
		a.input.OperationID, a.input.BatchID, a.input.Index, a.input.TargetAccountID)
	if err != nil {
		return false, managerReplacementStoreError()
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, managerReplacementStoreError()
	}
	if count != 1 {
		used, err := antigravityManagerImportFirstID(ctx, db,
			"SELECT 1 FROM antigravity_manager_replacements WHERE operation_id=$1", a.input.OperationID)
		if err != nil {
			return false, managerReplacementStoreError()
		}
		if used != 0 {
			return false, managerReplacementConflict("REPLACEMENT_MISMATCH")
		}
		return false, managerReplacementConflict("REPLACEMENT_BUSY")
	}
	if err := tx.Commit(); err != nil {
		return false, managerReplacementStoreError()
	}
	return false, nil
}

// Match the verification lock order. The account and proxy are re-read under
// these locks in both short transactions, never across a provider request.
func (s *antigravityManagerLifecycleService) lockManagerReplacementTarget(ctx context.Context, db *dbent.Client, input AntigravityManagerReplacementInput) (*managerReplacementTarget, error) {
	initial, err := s.account(ctx, input.TargetAccountID)
	if err != nil || !initial.UpdatedAt.Equal(input.ExpectedUpdatedAt) {
		return nil, managerReplacementConflict("TARGET_CHANGED")
	}
	if initial.ProxyID != nil {
		id, err := antigravityManagerImportFirstID(ctx, db, "SELECT id FROM proxies WHERE id=$1 AND deleted_at IS NULL FOR SHARE", *initial.ProxyID)
		if err != nil {
			return nil, managerReplacementStoreError()
		}
		if id == 0 {
			return nil, managerReplacementConflict("PROXY_UNAVAILABLE")
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT antigravity_manager_credentials_fingerprint(credentials),
		antigravity_manager_proxy_fingerprint(proxy_id)
		FROM accounts WHERE id=$1 AND deleted_at IS NULL AND updated_at=$2 FOR UPDATE`, input.TargetAccountID, input.ExpectedUpdatedAt)
	if err != nil {
		return nil, managerReplacementStoreError()
	}
	target := &managerReplacementTarget{}
	found := rows.Next()
	if found {
		err = rows.Scan(&target.credentials, &target.proxy)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return nil, managerReplacementStoreError()
	}
	if !found {
		return nil, managerReplacementConflict("TARGET_CHANGED")
	}
	target.account, err = s.account(ctx, input.TargetAccountID)
	if err != nil || !managerVerificationSameID(initial.ProxyID, target.account.ProxyID) {
		return nil, managerReplacementConflict("TARGET_CHANGED")
	}
	if !managerVerificationProxyAvailable(target.account, time.Now()) {
		return nil, managerReplacementConflict("PROXY_UNAVAILABLE")
	}
	managed, err := readManagerVerificationRecord(ctx, db, input.TargetAccountID, true)
	if err != nil {
		if infraerrors.Reason(err) == "ANTIGRAVITY_VERIFICATION_NOT_MANAGED" {
			return target, nil
		}
		return nil, managerReplacementStoreError()
	}
	if managed.LeaseUntil.Valid && managed.LeaseUntil.Time.After(time.Now()) {
		return nil, managerReplacementConflict("REPLACEMENT_BUSY")
	}
	if managed.CredentialsFingerprint != target.credentials || managed.ProxyFingerprint != target.proxy {
		return nil, managerReplacementConflict("TARGET_CHANGED")
	}
	target.epoch, target.revision = managed.AuthEpoch, managed.ControlRevision
	if (managed.State == "verified_ready" || managed.State == "active_verified") &&
		managed.VerificationID != "" && managed.VerifiedAt.Valid &&
		managed.VerifiedAuthEpoch.Valid && managed.VerifiedAuthEpoch.Int64 == managed.AuthEpoch &&
		managed.VerifiedControlRevision.Valid && managed.VerifiedControlRevision.Int64 == managed.ControlRevision &&
		validAntigravityVerificationOpaque(managed.Subject, 256) {
		target.subject = managed.Subject
	}
	return target, nil
}

func (s *antigravityManagerLifecycleService) verifyManagerReplacement(ctx context.Context, a *managerReplacementAttempt) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	proxyURL := ""
	if a.target.account.Proxy != nil {
		proxyURL = a.target.account.Proxy.URL()
	}
	client, err := s.factory(proxyURL, resolveModelsListReadLimit(s.admin.cfg))
	if err != nil || client == nil {
		return managerReplacementConflict("PROXY_UNAVAILABLE")
	}
	subject := a.target.subject
	if subject == "" {
		// Legacy accounts have no server-owned subject. Verify their current
		// access grant without refreshing or changing the target on failure.
		access := a.target.account.GetCredential("access_token")
		if !validAntigravityManagerImportToken(access) {
			return managerReplacementConflict("TARGET_REAUTHORIZE")
		}
		identity, err := client.Identity(ctx, access)
		if err != nil || identity == nil || identity.VerifiedEmail == nil || !*identity.VerifiedEmail ||
			!validAntigravityVerificationOpaque(identity.Subject, 256) || !validAntigravityManagerImportEmail(identity.Email) {
			return managerReplacementConflict("TARGET_REAUTHORIZE")
		}
		if !strings.EqualFold(identity.Email, a.row.Email) {
			return managerReplacementConflict("IDENTITY_MISMATCH")
		}
		subject = identity.Subject
	}
	// This grant belongs to an unverified candidate. Keep it in this call
	// until both identities and quota are proven. The operation receipt makes
	// an interrupted refresh terminal instead of replaying the uploaded token.
	var grant AntigravityManagerVerificationTokenGrant
	result, err := NewAntigravityManagerVerifier(client).Verify(ctx, AntigravityManagerVerificationInput{
		RefreshToken: a.row.RefreshToken, ExpectedEmail: a.row.Email,
	}, func(_ context.Context, refreshed AntigravityManagerVerificationTokenGrant) error {
		grant = refreshed
		return nil
	})
	if result != nil && (result.State == "identity_conflict" || (result.Identity != nil && result.Identity.Subject != subject)) {
		return managerReplacementConflict("IDENTITY_MISMATCH")
	}
	if err != nil || ctx.Err() != nil || result == nil || result.State != "verified_ready" || result.Identity == nil ||
		result.Project == nil || result.Quota == nil || grant.AccessToken == "" {
		return managerReplacementConflict("REPLACEMENT_REAUTHORIZE")
	}
	return s.commitManagerReplacement(ctx, a, grant, result)
}

func managerReplacementPublicReason(reason string) string {
	switch reason {
	case "TARGET_REAUTHORIZE", "IDENTITY_MISMATCH", "IDENTITY_CONFLICT", "PROXY_UNAVAILABLE", "TARGET_CHANGED":
		return reason
	default:
		return "REPLACEMENT_REAUTHORIZE"
	}
}

func (s *antigravityManagerLifecycleService) failManagerReplacement(parent context.Context, a *managerReplacementAttempt, err error) {
	// Never change a committed result, even on an ambiguous Commit response.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
	defer cancel()
	reason := managerReplacementPublicReason(strings.TrimPrefix(infraerrors.Reason(err), "ANTIGRAVITY_IMPORT_"))
	_, _ = s.admin.entClient.ExecContext(ctx, `UPDATE antigravity_manager_replacements SET state='failed',reason=$2
		WHERE operation_id=$1 AND state='running' AND batch_id=$3 AND source_index=$4`, a.input.OperationID, reason, a.input.BatchID, a.input.Index)
}

func (s *antigravityManagerLifecycleService) commitManagerReplacement(ctx context.Context, a *managerReplacementAttempt, grant AntigravityManagerVerificationTokenGrant, evidence *AntigravityManagerVerificationResult) error {
	tx, err := s.admin.entClient.Tx(ctx)
	if err != nil {
		return managerReplacementStoreError()
	}
	defer func() { _ = tx.Rollback() }()
	ctx = dbent.NewTxContext(ctx, tx)
	db := tx.Client()
	current, err := a.readBatch(ctx, db)
	if err != nil {
		return err
	}
	if !current {
		return antigravityManagerImportError(http.StatusGone, "PREVIEW_EXPIRED")
	}
	// Coordinate with ordinary Manager imports before the per-account locks.
	if _, err := db.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('antigravity_manager_import_accounts',0))"); err != nil {
		return managerReplacementStoreError()
	}
	target, err := s.lockManagerReplacementTarget(ctx, db, a.input)
	if err != nil {
		if infraerrors.Reason(err) == "ANTIGRAVITY_IMPORT_REPLACEMENT_BUSY" {
			return managerReplacementConflict("TARGET_CHANGED")
		}
		return err
	}
	if target.credentials != a.target.credentials || target.proxy != a.target.proxy || target.epoch != a.target.epoch ||
		target.revision != a.target.revision || target.subject != a.target.subject || target.account.Status != a.target.account.Status ||
		target.account.Schedulable != a.target.account.Schedulable {
		return managerReplacementConflict("TARGET_CHANGED")
	}
	if _, err = db.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('antigravity_manager_subject:' || $1,0))", evidence.Identity.Subject); err != nil {
		return managerReplacementStoreError()
	}
	other, err := antigravityManagerImportFirstID(ctx, db, `SELECT a.id FROM accounts a
		LEFT JOIN antigravity_manager_account_lifecycle l ON l.account_id=a.id
		WHERE a.id<>$1 AND a.deleted_at IS NULL AND a.platform='antigravity' AND a.type='oauth'
		  AND ((l.subject=$2 AND l.state IN ('active_verified','verified_ready')) OR a.credentials->>'refresh_token' IN ($3,$4)) LIMIT 1`,
		a.input.TargetAccountID, evidence.Identity.Subject, grant.RefreshToken, a.row.RefreshToken)
	if err != nil {
		return managerReplacementStoreError()
	}
	if other != 0 {
		return managerReplacementConflict("IDENTITY_CONFLICT")
	}
	if time.Now().Unix() >= grant.ExpiresAt {
		return managerReplacementConflict("REPLACEMENT_REAUTHORIZE")
	}
	result, err := db.ExecContext(ctx, `UPDATE antigravity_manager_replacements r SET state='replaced'
		FROM antigravity_manager_import_batches b
		WHERE r.operation_id=$1 AND r.batch_id=$2 AND r.source_index=$3 AND r.account_id=$4
		  AND r.state='running' AND r.lease_until>clock_timestamp() AND b.id=r.batch_id AND b.expires_at>clock_timestamp()`,
		a.input.OperationID, a.input.BatchID, a.input.Index, a.input.TargetAccountID)
	if err != nil {
		return managerReplacementStoreError()
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return managerReplacementConflict("REPLACEMENT_REAUTHORIZE")
	}
	if err = a.store(ctx, db, target, grant, evidence); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
	}
	return nil
}

func (a *managerReplacementAttempt) store(ctx context.Context, db *dbent.Client, target *managerReplacementTarget, grant AntigravityManagerVerificationTokenGrant, evidence *AntigravityManagerVerificationResult) error {
	credentials := shallowCopyMap(target.account.Credentials)
	// Keep model mappings and other host configuration. Do not carry over
	// identity metadata and token fields that the new grant does not prove.
	for _, key := range []string{"id_token", "scope", "plan_type"} {
		delete(credentials, key)
	}
	credentials["access_token"], credentials["refresh_token"], credentials["token_type"] = grant.AccessToken, grant.RefreshToken, grant.TokenType
	credentials["expires_at"], credentials["expires_in"] = strconv.FormatInt(grant.ExpiresAt, 10), strconv.FormatInt(grant.ExpiresIn, 10)
	credentials["email"], credentials["project_id"] = evidence.Identity.Email, evidence.Project.ProjectID
	credentials["_token_version"] = time.Now().UnixMilli()
	if evidence.Project.PlanType != "" {
		credentials["plan_type"] = evidence.Project.PlanType
	}
	payload, err := json.Marshal(credentials)
	if err != nil {
		return managerReplacementStoreError()
	}
	quota, err := json.Marshal(evidence.Quota)
	if err != nil {
		return managerReplacementStoreError()
	}
	// Register the exact new credential fingerprint before the account update.
	// The lifecycle trigger permits only an inactive row with this new proof.
	_, err = db.ExecContext(ctx, `INSERT INTO antigravity_manager_account_lifecycle
		(account_id,source_batch_id,source_email,state,credentials_fingerprint,proxy_fingerprint,
		 verification_id,verified_by,verified_at,verified_auth_epoch,verified_control_revision,
		 subject,verified_email,project_id,quota_json,quota_observed_at,token_generation)
		VALUES ($1,$2,$3,'verified_ready',antigravity_manager_credentials_fingerprint($4::jsonb),$5,
		 $6,$7,NOW(),1,0,$8,$9,$10,$11::jsonb,$12,1)
		ON CONFLICT (account_id) DO UPDATE SET
		 source_batch_id=EXCLUDED.source_batch_id,source_email=EXCLUDED.source_email,state='verified_ready',
		 credentials_fingerprint=EXCLUDED.credentials_fingerprint,proxy_fingerprint=EXCLUDED.proxy_fingerprint,
		 auth_epoch=antigravity_manager_account_lifecycle.auth_epoch+1,
		 token_generation=antigravity_manager_account_lifecycle.token_generation+1,
		 control_revision=antigravity_manager_account_lifecycle.control_revision+1,
		 operation_id=NULL,operation_actor=NULL,lease_until=NULL,
		 verification_id=EXCLUDED.verification_id,verified_by=EXCLUDED.verified_by,verified_at=NOW(),
		 verified_auth_epoch=antigravity_manager_account_lifecycle.auth_epoch+1,
		 verified_control_revision=antigravity_manager_account_lifecycle.control_revision+1,
		 subject=EXCLUDED.subject,verified_email=EXCLUDED.verified_email,project_id=EXCLUDED.project_id,
		 quota_json=EXCLUDED.quota_json,quota_observed_at=EXCLUDED.quota_observed_at,reason='',activated_at=NULL,updated_at=NOW()`,
		a.input.TargetAccountID, a.input.BatchID, a.row.Email, string(payload), target.proxy,
		uuid.NewString(), a.actor, evidence.Identity.Subject, evidence.Identity.Email, evidence.Project.ProjectID, string(quota), evidence.Quota.ObservedAt)
	if err != nil {
		return antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
	}
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=$2::jsonb,status='inactive',schedulable=FALSE,
		extra=COALESCE(extra,'{}'::jsonb) || jsonb_build_object('antigravity_manager_import_email',$3::text,
		 'antigravity_manager_import_state','verified_ready','antigravity_force_token_refresh',false,
		 'antigravity_force_token_refresh_reason','','antigravity_force_token_refresh_at',''),
		updated_at=NOW() WHERE id=$1`, a.input.TargetAccountID, string(payload), a.row.Email)
	if err != nil || managerVerificationOutbox(ctx, db, a.input.TargetAccountID) != nil {
		return antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
	}
	return nil
}
