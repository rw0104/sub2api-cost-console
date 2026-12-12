package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

const antigravityManagerVerificationFreshness = 5 * time.Minute

type AntigravityManagerVerifyAccountInput struct {
	OperationID       string    `json:"operation_id"`
	ExpectedUpdatedAt time.Time `json:"expected_updated_at"`
}

type AntigravityManagerActivateAccountInput struct {
	VerificationID    string    `json:"verification_id"`
	ExpectedUpdatedAt time.Time `json:"expected_updated_at"`
}

type AntigravityManagerVerificationView struct {
	AccountID        int64                                `json:"account_id"`
	State            string                               `json:"state"`
	Reason           string                               `json:"reason,omitempty"`
	VerificationID   string                               `json:"verification_id,omitempty"`
	VerifiedAt       *time.Time                           `json:"verified_at,omitempty"`
	Quota            *AntigravityManagerVerificationQuota `json:"quota,omitempty"`
	VerifiedEmail    string                               `json:"verified_email,omitempty"`
	AccountUpdatedAt time.Time                            `json:"account_updated_at"`
	Status           string                               `json:"status"`
	Schedulable      bool                                 `json:"schedulable"`
	CanActivate      bool                                 `json:"can_activate"`
}

type AntigravityManagerAccountLifecycle interface {
	GetAntigravityManagerVerification(context.Context, string, int64) (*AntigravityManagerVerificationView, error)
	VerifyAntigravityManagerAccount(context.Context, string, int64, AntigravityManagerVerifyAccountInput) (*AntigravityManagerVerificationView, error)
	ActivateAntigravityManagerAccount(context.Context, string, int64, AntigravityManagerActivateAccountInput) (*AntigravityManagerVerificationView, error)
}

type AntigravityManagerVerificationClientFactory func(string, int64) (AntigravityManagerVerificationClient, error)

type antigravityManagerLifecycleService struct {
	admin   *adminServiceImpl
	factory AntigravityManagerVerificationClientFactory
}

// NewAntigravityManagerLifecycleService composes the native account store with
// an instance-owned remote client. A nil factory selects the production client;
// alternate hosts can inject their own transport without changing global HTTP.
func NewAntigravityManagerLifecycleService(admin AdminService, factory AntigravityManagerVerificationClientFactory) (AntigravityManagerAccountLifecycle, error) {
	impl, ok := admin.(*adminServiceImpl)
	if !ok || impl == nil || impl.entClient == nil || impl.accountRepo == nil {
		return nil, managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	if factory == nil {
		factory = NewAntigravityManagerVerificationHTTPClient
	}
	return &antigravityManagerLifecycleService{admin: impl, factory: factory}, nil
}

func (s *adminServiceImpl) GetAntigravityManagerVerification(ctx context.Context, actor string, id int64) (*AntigravityManagerVerificationView, error) {
	c, err := NewAntigravityManagerLifecycleService(s, nil)
	if err != nil {
		return nil, err
	}
	return c.GetAntigravityManagerVerification(ctx, actor, id)
}

func (s *adminServiceImpl) VerifyAntigravityManagerAccount(ctx context.Context, actor string, id int64, input AntigravityManagerVerifyAccountInput) (*AntigravityManagerVerificationView, error) {
	c, err := NewAntigravityManagerLifecycleService(s, nil)
	if err != nil {
		return nil, err
	}
	return c.VerifyAntigravityManagerAccount(ctx, actor, id, input)
}

func (s *adminServiceImpl) ActivateAntigravityManagerAccount(ctx context.Context, actor string, id int64, input AntigravityManagerActivateAccountInput) (*AntigravityManagerVerificationView, error) {
	c, err := NewAntigravityManagerLifecycleService(s, nil)
	if err != nil {
		return nil, err
	}
	return c.ActivateAntigravityManagerAccount(ctx, actor, id, input)
}

func managerVerificationError(status int, reason string) error {
	return infraerrors.New(status, "ANTIGRAVITY_VERIFICATION_"+reason, "Antigravity account verification could not be completed")
}

func managerVerificationActor(ctx context.Context, actor string, id int64) error {
	if adminaccess.RestrictedFromContext(ctx) != nil {
		return managerVerificationError(http.StatusForbidden, "FULL_ADMIN_REQUIRED")
	}
	if id <= 0 || actor == "" || len(actor) > 256 || strings.TrimSpace(actor) != actor || strings.ContainsAny(actor, "\x00\r\n") {
		return managerVerificationError(http.StatusBadRequest, "INVALID_REQUEST")
	}
	return nil
}

type managerVerificationRecord struct {
	SourceEmail, State, Reason, CredentialsFingerprint, ProxyFingerprint string
	CurrentCredentialsFingerprint, CurrentProxyFingerprint               string
	OperationID, OperationActor, VerificationID, VerifiedBy              string
	Subject, VerifiedEmail, ProjectID                                    string
	AuthEpoch, TokenGeneration, ControlRevision                          int64
	VerifiedAuthEpoch, VerifiedControlRevision                           sql.NullInt64
	LeaseUntil, VerifiedAt, QuotaObservedAt                              sql.NullTime
	QuotaJSON                                                            []byte
}

func readManagerVerificationRecord(ctx context.Context, db antigravityManagerImportSQL, id int64, lock bool) (*managerVerificationRecord, error) {
	query := `SELECT l.source_email,l.state,l.reason,l.credentials_fingerprint,l.proxy_fingerprint,
		antigravity_manager_credentials_fingerprint(a.credentials),antigravity_manager_proxy_fingerprint(a.proxy_id),
		COALESCE(l.operation_id::text,''),COALESCE(l.operation_actor,''),COALESCE(l.verification_id::text,''),COALESCE(l.verified_by,''),
		COALESCE(l.subject,''),COALESCE(l.verified_email,''),COALESCE(l.project_id,''),
		l.auth_epoch,l.token_generation,l.control_revision,l.verified_auth_epoch,l.verified_control_revision,
		l.lease_until,l.verified_at,l.quota_observed_at,l.quota_json
		FROM antigravity_manager_account_lifecycle l JOIN accounts a ON a.id=l.account_id
		WHERE l.account_id=$1 AND a.deleted_at IS NULL`
	if lock {
		query += " FOR UPDATE OF l"
	}
	rows, err := db.QueryContext(ctx, query, id)
	if err != nil {
		return nil, managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if rows.Err() != nil {
			return nil, managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		return nil, managerVerificationError(http.StatusNotFound, "NOT_MANAGED")
	}
	r := &managerVerificationRecord{}
	err = rows.Scan(&r.SourceEmail, &r.State, &r.Reason, &r.CredentialsFingerprint, &r.ProxyFingerprint,
		&r.CurrentCredentialsFingerprint, &r.CurrentProxyFingerprint, &r.OperationID, &r.OperationActor, &r.VerificationID, &r.VerifiedBy,
		&r.Subject, &r.VerifiedEmail, &r.ProjectID, &r.AuthEpoch, &r.TokenGeneration, &r.ControlRevision,
		&r.VerifiedAuthEpoch, &r.VerifiedControlRevision, &r.LeaseUntil, &r.VerifiedAt, &r.QuotaObservedAt, &r.QuotaJSON)
	if err != nil {
		return nil, managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	return r, nil
}

func (s *antigravityManagerLifecycleService) account(ctx context.Context, id int64) (*Account, error) {
	a, err := s.admin.accountRepo.GetByID(ctx, id)
	if err != nil || a == nil {
		return nil, managerVerificationError(http.StatusNotFound, "ACCOUNT_NOT_FOUND")
	}
	if a.Platform != PlatformAntigravity || a.Type != AccountTypeOAuth || a.IsCredentialShadow() {
		return nil, managerVerificationError(http.StatusConflict, "ACCOUNT_CHANGED")
	}
	return a, nil
}

// A network stage never owns this transaction. Locks are always acquired in
// proxy, group (activation only), account, lifecycle order.
func (s *antigravityManagerLifecycleService) locked(ctx context.Context, id int64, groups bool, run func(context.Context, *dbent.Client, *Account, *managerVerificationRecord) error) error {
	initial, err := s.account(ctx, id)
	if err != nil {
		return err
	}
	tx, err := s.admin.entClient.Tx(ctx)
	if err != nil {
		return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	defer func() { _ = tx.Rollback() }()
	txctx := dbent.NewTxContext(ctx, tx)
	db := tx.Client()
	if initial.ProxyID != nil {
		locked, lockErr := antigravityManagerImportFirstID(txctx, db, "SELECT id FROM proxies WHERE id=$1 FOR SHARE", *initial.ProxyID)
		if lockErr != nil {
			return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		if locked == 0 {
			return managerVerificationError(http.StatusConflict, "PROXY_UNAVAILABLE")
		}
	}
	if groups {
		ids := append([]int64(nil), initial.GroupIDs...)
		slices.Sort(ids)
		for _, groupID := range slices.Compact(ids) {
			locked, lockErr := antigravityManagerImportFirstID(txctx, db, "SELECT id FROM groups WHERE id=$1 AND deleted_at IS NULL FOR SHARE", groupID)
			if lockErr != nil {
				return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
			}
			if locked == 0 {
				return managerVerificationError(http.StatusConflict, "GROUP_UNAVAILABLE")
			}
		}
	}
	locked, err := antigravityManagerImportFirstID(txctx, db, "SELECT id FROM accounts WHERE id=$1 AND deleted_at IS NULL FOR UPDATE", id)
	if err != nil {
		return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	if locked == 0 {
		return managerVerificationError(http.StatusNotFound, "ACCOUNT_NOT_FOUND")
	}
	a, err := s.account(txctx, id)
	if err != nil {
		return err
	}
	if !managerVerificationSameID(initial.ProxyID, a.ProxyID) || (groups && !managerVerificationSameIDs(initial.GroupIDs, a.GroupIDs)) {
		return managerVerificationError(http.StatusConflict, "ACCOUNT_CHANGED")
	}
	r, err := readManagerVerificationRecord(txctx, db, id, true)
	if err != nil {
		return err
	}
	if err = run(txctx, db, a, r); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	return nil
}

func managerVerificationSameID(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
func managerVerificationSameIDs(a, b []int64) bool {
	x, y := append([]int64(nil), a...), append([]int64(nil), b...)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

func managerVerificationProxyAvailable(account *Account, now time.Time) bool {
	return account.ProxyID == nil || account.Proxy != nil && account.Proxy.ID == *account.ProxyID && account.Proxy.IsActive() && !account.Proxy.IsExpired(now)
}

func (s *antigravityManagerLifecycleService) notify(ctx context.Context, id int64) {
	if notifier, ok := s.admin.accountRepo.(interface {
		ScopedAdminCommitted(context.Context, int64, bool)
	}); ok {
		notifier.ScopedAdminCommitted(ctx, id, false)
	}
}

func (s *antigravityManagerLifecycleService) GetAntigravityManagerVerification(ctx context.Context, actor string, id int64) (*AntigravityManagerVerificationView, error) {
	if err := managerVerificationActor(ctx, actor, id); err != nil {
		return nil, err
	}
	a, err := s.account(ctx, id)
	if err != nil {
		return nil, err
	}
	r, err := readManagerVerificationRecord(ctx, s.admin.entClient, id, false)
	if err != nil {
		return nil, err
	}
	var composite *managerVerificationCompositeCatalog
	if r.State == "verified_ready" {
		composite, err = s.compositeCatalog(ctx, a)
		if err != nil {
			return nil, err
		}
	}
	return managerVerificationView(a, r, actor, time.Now().UTC(), composite), nil
}

type managerVerificationAttempt struct {
	Account                                           *Account
	Epoch, Control                                    int64
	OperationID, Actor, SourceEmail, ProxyFingerprint string
	GrantSaved                                        bool
}

func (s *antigravityManagerLifecycleService) VerifyAntigravityManagerAccount(ctx context.Context, actor string, id int64, input AntigravityManagerVerifyAccountInput) (*AntigravityManagerVerificationView, error) {
	if err := managerVerificationActor(ctx, actor, id); err != nil {
		return nil, err
	}
	parsedID, err := uuid.Parse(input.OperationID)
	if err != nil || input.ExpectedUpdatedAt.IsZero() {
		return nil, managerVerificationError(http.StatusBadRequest, "INVALID_REQUEST")
	}
	input.OperationID = parsedID.String()
	attempt := &managerVerificationAttempt{OperationID: input.OperationID, Actor: actor}
	replay := false
	err = s.locked(ctx, id, false, func(txctx context.Context, db *dbent.Client, a *Account, r *managerVerificationRecord) error {
		if r.OperationID == input.OperationID && r.OperationActor == actor {
			replay = true
			return nil
		}
		if r.LeaseUntil.Valid && r.LeaseUntil.Time.After(time.Now()) {
			return managerVerificationError(http.StatusConflict, "BUSY")
		}
		if !a.UpdatedAt.Equal(input.ExpectedUpdatedAt) || r.CurrentCredentialsFingerprint != r.CredentialsFingerprint || r.CurrentProxyFingerprint != r.ProxyFingerprint {
			return managerVerificationError(http.StatusConflict, "ACCOUNT_CHANGED")
		}
		if !managerVerificationProxyAvailable(a, time.Now()) {
			return managerVerificationError(http.StatusConflict, "PROXY_UNAVAILABLE")
		}
		if !validAntigravityManagerImportEmail(r.SourceEmail) {
			return managerVerificationError(http.StatusConflict, "SOURCE_IDENTITY_REQUIRED")
		}
		_, err := db.ExecContext(txctx, `UPDATE antigravity_manager_account_lifecycle SET state='verification_in_progress',control_revision=control_revision+1,
			operation_id=$2,operation_actor=$3,lease_until=NOW()+INTERVAL '90 seconds',verification_id=NULL,verified_by=NULL,verified_at=NULL,
			verified_auth_epoch=NULL,verified_control_revision=NULL,subject=NULL,verified_email=NULL,project_id=NULL,
			quota_json=NULL,quota_observed_at=NULL,reason='',activated_at=NULL,updated_at=NOW() WHERE account_id=$1`, id, input.OperationID, actor)
		if err != nil {
			return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		_, err = db.ExecContext(txctx, "UPDATE accounts SET status='inactive',schedulable=FALSE,updated_at=NOW() WHERE id=$1", id)
		if err != nil {
			return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		if err = managerVerificationOutbox(txctx, db, id); err != nil {
			return err
		}
		attempt.Account = a
		attempt.Epoch = r.AuthEpoch
		attempt.Control = r.ControlRevision + 1
		attempt.SourceEmail = r.SourceEmail
		attempt.ProxyFingerprint = r.ProxyFingerprint
		return nil
	})
	if err != nil {
		return nil, err
	}
	if replay {
		return s.GetAntigravityManagerVerification(ctx, actor, id)
	}
	s.notify(ctx, id)
	proxyURL := ""
	if attempt.Account.Proxy != nil {
		proxyURL = attempt.Account.Proxy.URL()
	}
	client, clientErr := s.factory(proxyURL, resolveModelsListReadLimit(s.admin.cfg))
	var result *AntigravityManagerVerificationResult
	if clientErr != nil {
		result = &AntigravityManagerVerificationResult{State: "verification_failed", Reason: "client_configuration", CheckedAt: time.Now().UTC()}
	} else {
		result, _ = NewAntigravityManagerVerifier(client).Verify(ctx, AntigravityManagerVerificationInput{RefreshToken: attempt.Account.GetCredential("refresh_token"), ExpectedEmail: attempt.SourceEmail}, func(saveCtx context.Context, grant AntigravityManagerVerificationTokenGrant) error {
			return s.persistGrant(saveCtx, attempt, grant)
		})
	}
	if result == nil {
		result = &AntigravityManagerVerificationResult{State: "verification_failed", Reason: "request_failed", CheckedAt: time.Now().UTC()}
	}
	if ctx.Err() != nil {
		result.State, result.Reason = "cancelled", "cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.Reason = "deadline_exceeded"
		}
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err = s.finish(cleanup, attempt, result); err != nil {
		return nil, err
	}
	s.notify(cleanup, id)
	return s.GetAntigravityManagerVerification(cleanup, actor, id)
}

func managerVerificationOutbox(ctx context.Context, db antigravityManagerImportSQL, id int64) error {
	if _, err := db.ExecContext(ctx, "INSERT INTO scheduler_outbox(event_type,account_id) VALUES ('account_changed',$1)", id); err != nil {
		return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	return nil
}

func managerVerificationAttemptMatches(a *Account, r *managerVerificationRecord, attempt *managerVerificationAttempt) bool {
	if r.OperationID != attempt.OperationID || r.OperationActor != attempt.Actor || r.State != "verification_in_progress" || r.AuthEpoch != attempt.Epoch || r.ControlRevision != attempt.Control || !r.LeaseUntil.Valid || !r.LeaseUntil.Time.After(time.Now()) || r.ProxyFingerprint != attempt.ProxyFingerprint || r.CurrentProxyFingerprint != attempt.ProxyFingerprint || !managerVerificationSameID(a.ProxyID, attempt.Account.ProxyID) {
		return false
	}
	oldJSON, _ := json.Marshal(attempt.Account.Credentials)
	currentJSON, _ := json.Marshal(a.Credentials)
	return string(oldJSON) == string(currentJSON) && r.CurrentCredentialsFingerprint == r.CredentialsFingerprint
}

func (s *antigravityManagerLifecycleService) persistGrant(ctx context.Context, attempt *managerVerificationAttempt, grant AntigravityManagerVerificationTokenGrant) error {
	var persisted *Account
	err := s.locked(ctx, attempt.Account.ID, false, func(txctx context.Context, db *dbent.Client, a *Account, r *managerVerificationRecord) error {
		if !managerVerificationAttemptMatches(a, r, attempt) {
			return ErrAntigravityManagerVerificationAccountChanged
		}
		credentials := shallowCopyMap(a.Credentials)
		credentials["access_token"], credentials["refresh_token"], credentials["token_type"] = grant.AccessToken, grant.RefreshToken, grant.TokenType
		credentials["expires_in"], credentials["expires_at"] = strconv.FormatInt(grant.ExpiresIn, 10), strconv.FormatInt(grant.ExpiresAt, 10)
		credentials["_token_version"] = time.Now().UnixMilli()
		if err := managerVerificationWriteCredentials(txctx, db, a.ID, credentials, true); err != nil {
			return err
		}
		var err error
		persisted, err = s.account(txctx, a.ID)
		return err
	})
	if err != nil {
		if infraerrors.Code(err) == http.StatusConflict || infraerrors.Code(err) == http.StatusNotFound || errors.Is(err, ErrAntigravityManagerVerificationAccountChanged) {
			return ErrAntigravityManagerVerificationAccountChanged
		}
		return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	attempt.Account = persisted
	attempt.GrantSaved = true
	s.notify(ctx, persisted.ID)
	return nil
}

func managerVerificationWriteCredentials(ctx context.Context, db antigravityManagerImportSQL, id int64, credentials map[string]any, rotated bool) error {
	payload, err := json.Marshal(credentials)
	if err != nil {
		return managerVerificationError(http.StatusInternalServerError, "INVALID_CREDENTIALS")
	}
	delta := 0
	if rotated {
		delta = 1
	}
	_, err = db.ExecContext(ctx, `UPDATE antigravity_manager_account_lifecycle SET credentials_fingerprint=antigravity_manager_credentials_fingerprint($2::jsonb),token_generation=token_generation+$3,updated_at=NOW() WHERE account_id=$1`, id, string(payload), delta)
	if err != nil {
		return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	_, err = db.ExecContext(ctx, "UPDATE accounts SET credentials=$2::jsonb,updated_at=NOW() WHERE id=$1", id, string(payload))
	if err != nil {
		return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	return managerVerificationOutbox(ctx, db, id)
}

func (s *antigravityManagerLifecycleService) finish(ctx context.Context, attempt *managerVerificationAttempt, result *AntigravityManagerVerificationResult) error {
	return s.locked(ctx, attempt.Account.ID, false, func(txctx context.Context, db *dbent.Client, a *Account, r *managerVerificationRecord) error {
		if !managerVerificationAttemptMatches(a, r, attempt) {
			return managerVerificationError(http.StatusConflict, "ACCOUNT_CHANGED")
		}
		state, reason := managerVerificationResultState(result.State), result.Reason
		if len(reason) > 96 {
			reason = "request_failed"
		}
		subject, email, project := "", "", ""
		credentials := shallowCopyMap(a.Credentials)
		if result.Identity != nil && result.Identity.VerifiedEmail != nil && *result.Identity.VerifiedEmail && validAntigravityVerificationOpaque(result.Identity.Subject, 256) && validAntigravityManagerImportEmail(result.Identity.Email) {
			subject, email = result.Identity.Subject, result.Identity.Email
			if state != "identity_conflict" {
				credentials["email"] = email
			}
		}
		if result.Project != nil && validAntigravityVerificationOpaque(result.Project.ProjectID, 1024) {
			project = result.Project.ProjectID
			credentials["project_id"] = project
			if result.Project.PlanType != "" {
				credentials["plan_type"] = result.Project.PlanType
			}
		}
		if state == "verified_ready" && (!attempt.GrantSaved || subject == "" || project == "" || result.Quota == nil) {
			state, reason = "verification_failed", "incomplete_verification"
		}
		if state == "verified_ready" {
			if _, err := db.ExecContext(txctx, "SELECT pg_advisory_xact_lock(hashtextextended('antigravity_manager_subject:' || $1,0))", subject); err != nil {
				return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
			}
			other, err := antigravityManagerImportFirstID(txctx, db, "SELECT account_id FROM antigravity_manager_account_lifecycle WHERE subject=$1 AND account_id<>$2 AND state IN ('verified_ready','active_verified') LIMIT 1", subject, a.ID)
			if err != nil {
				return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
			}
			if other != 0 {
				state, reason = "identity_conflict", "identity_already_bound"
			}
		}
		var quotaJSON any
		var observedAt any
		if result.Quota != nil {
			encoded, err := json.Marshal(result.Quota)
			if err != nil {
				return managerVerificationError(http.StatusInternalServerError, "INVALID_QUOTA")
			}
			quotaJSON = string(encoded)
			observedAt = result.Quota.ObservedAt.UTC()
		}
		if attempt.GrantSaved {
			if err := managerVerificationWriteCredentials(txctx, db, a.ID, credentials, false); err != nil {
				return err
			}
		}
		_, err := db.ExecContext(txctx, `UPDATE antigravity_manager_account_lifecycle SET state=$2::text,reason=$3,lease_until=NULL,
			subject=NULLIF($4,''),verified_email=NULLIF($5,''),project_id=NULLIF($6,''),quota_json=$7::jsonb,quota_observed_at=$8,
			verification_id=CASE WHEN $2='verified_ready' THEN operation_id ELSE NULL END,
			verified_by=CASE WHEN $2='verified_ready' THEN operation_actor ELSE NULL END,
			verified_at=CASE WHEN $2='verified_ready' THEN NOW() ELSE NULL END,
			verified_auth_epoch=CASE WHEN $2='verified_ready' THEN auth_epoch ELSE NULL END,
			verified_control_revision=CASE WHEN $2='verified_ready' THEN control_revision ELSE NULL END,
			updated_at=NOW() WHERE account_id=$1`, a.ID, state, reason, subject, email, project, quotaJSON, observedAt)
		if err != nil {
			return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		return nil
	})
}

func managerVerificationResultState(state string) string {
	switch state {
	case "credential_invalid", "identity_incomplete", "identity_conflict", "project_required", "verified_quota_unknown", "verified_no_capacity", "verified_ready", "verification_failed", "cancelled":
		return state
	default:
		return "verification_failed"
	}
}

func managerVerificationView(a *Account, r *managerVerificationRecord, actor string, now time.Time, composite ...*managerVerificationCompositeCatalog) *AntigravityManagerVerificationView {
	v := &AntigravityManagerVerificationView{AccountID: a.ID, State: r.State, Reason: r.Reason, VerificationID: r.VerificationID, VerifiedEmail: r.VerifiedEmail, AccountUpdatedAt: a.UpdatedAt, Status: a.Status, Schedulable: a.Schedulable}
	if r.State == "verification_in_progress" && (!r.LeaseUntil.Valid || !r.LeaseUntil.Time.After(now)) {
		v.State, v.Reason = "verification_failed", "verification_lease_expired"
	}
	if r.VerifiedAt.Valid {
		v.VerifiedAt = &r.VerifiedAt.Time
	}
	if len(r.QuotaJSON) > 0 {
		var quota AntigravityManagerVerificationQuota
		if json.Unmarshal(r.QuotaJSON, &quota) == nil {
			v.Quota = &quota
		}
	}
	if r.State == "verified_ready" {
		reason := managerVerificationActivationReason(a, r, actor, v.Quota, now, composite...)
		v.CanActivate = managerVerificationAllowsActivation(reason)
		if reason != "" {
			v.Reason = reason
		}
	}
	return v
}

func managerVerificationAllowsActivation(reason string) bool {
	return reason == "" || reason == "quota_reserve_observed"
}

func managerVerificationActivationReason(a *Account, r *managerVerificationRecord, actor string, quota *AntigravityManagerVerificationQuota, now time.Time, composite ...*managerVerificationCompositeCatalog) string {
	reason, _ := managerVerificationActivation(a, r, actor, quota, now, composite...)
	return reason
}

// The preview and the row-locked commit use the same proof and projection.
func managerVerificationActivation(a *Account, r *managerVerificationRecord, actor string, quota *AntigravityManagerVerificationQuota, now time.Time, composite ...*managerVerificationCompositeCatalog) (string, map[string]any) {
	if r.State != "verified_ready" || r.VerificationID == "" || r.Subject == "" || r.ProjectID == "" || !r.VerifiedAt.Valid || !r.VerifiedAuthEpoch.Valid || !r.VerifiedControlRevision.Valid {
		return "verification_required", nil
	}
	if r.VerifiedBy != actor {
		return "verification_actor_mismatch", nil
	}
	if r.AuthEpoch != r.VerifiedAuthEpoch.Int64 || r.ControlRevision != r.VerifiedControlRevision.Int64 || r.CredentialsFingerprint != r.CurrentCredentialsFingerprint || r.ProxyFingerprint != r.CurrentProxyFingerprint {
		return "account_changed", nil
	}
	if !r.QuotaObservedAt.Valid || quota == nil || r.QuotaObservedAt.Time.After(now.Add(time.Minute)) || !now.Before(r.QuotaObservedAt.Time.Add(antigravityManagerVerificationFreshness)) {
		return "verification_expired", nil
	}
	expiresAt := a.GetCredentialAsTime("expires_at")
	if expiresAt == nil || !now.Before(*expiresAt) {
		return "credential_expired", nil
	}
	if !managerVerificationProxyAvailable(a, now) {
		return "proxy_unavailable", nil
	}
	if len(a.GroupIDs) == 0 {
		return "group_required", nil
	}
	if antigravityProtectionActive(a) {
		// The database timestamp is microsecond-precision. Neither copy of the
		// observation may be used to advance the other one's freshness window.
		proof := *quota
		if r.QuotaObservedAt.Time.Before(proof.ObservedAt) {
			proof.ObservedAt = r.QuotaObservedAt.Time
		}
		return managerVerificationAssessModels(a, &proof, now, composite...)
	}
	if !managerVerificationModelCapacity(a, quota, now, composite...) {
		return "no_eligible_model", nil
	}
	return "", nil
}

func managerVerificationModelCapacity(account *Account, quota *AntigravityManagerVerificationQuota, now time.Time, composite ...*managerVerificationCompositeCatalog) bool {
	reason, _ := managerVerificationAssessModels(account, quota, now, composite...)
	return managerVerificationAllowsActivation(reason)
}

// Strict verification returns per-model fractions only. Reuse the ordinary
// quota projection for rounding and hysteresis, retaining live group windows
// and model samples that this observation does not replace.
func managerVerificationSnapshot(extra map[string]any, quota *AntigravityManagerVerificationQuota, policy AntigravityQuotaProtectionPolicy, now time.Time) map[string]any {
	observed := quota.ObservedAt.UTC()
	if observed.IsZero() || observed.After(now) || !now.Before(observed.Add(policy.MaxAge)) {
		return nil
	}
	usage := &UsageInfo{UpdatedAt: &observed, AntigravityQuota: make(map[string]*AntigravityModelQuota)}
	for id, value := range quota.Models {
		if value.RemainingFraction == nil || (value.ResetTime != "" && !quotaProtectionTimestamp(value.ResetTime).After(now)) {
			continue
		}
		remaining := *value.RemainingFraction
		if math.IsNaN(remaining) || remaining < 0 || remaining > 1 {
			continue
		}
		key := normalizeAntigravityModelName(id)
		used := 100 - remaining*100
		// Two provider spellings can refer to the same quota. Never let map
		// iteration order pick the more generous sample.
		if prior := usage.AntigravityQuota[key]; prior != nil {
			later := prior.ResetTime != "" && (value.ResetTime == "" || quotaProtectionTimestamp(value.ResetTime).After(quotaProtectionTimestamp(prior.ResetTime)))
			if used < prior.Utilization || (used == prior.Utilization && !later) {
				continue
			}
		}
		usage.AntigravityQuota[key] = &AntigravityModelQuota{Utilization: used, ResetTime: value.ResetTime}
	}
	prior := quotaProtectionMap(extra[AntigravityQuotaSnapshotKey])
	priorAt := quotaProtectionTimestamp(prior["observed_at"])
	if !quotaProtectionFresh(prior, now, policy.MaxAge) {
		prior = nil
	}
	if prior == nil || !priorAt.Before(observed) {
		// A concurrent refresh can be newer than verification. Build only
		// the missing points, then keep the newer observations below.
		extra = shallowCopyMap(extra)
		delete(extra, AntigravityQuotaSnapshotKey)
	}
	snapshot, err := BuildAntigravityQuotaSnapshot(extra, usage)
	if err != nil || snapshot == nil {
		return nil
	}
	if prior == nil {
		return snapshot
	}
	models, groups := quotaProtectionMap(snapshot["models"]), quotaProtectionMap(snapshot["groups"])
	if priorAt.After(observed) {
		snapshot["observed_at"] = prior["observed_at"]
		for key, raw := range models {
			models[key] = managerVerificationRetainedPoint(raw, observed, policy, now)
		}
	}
	for key, raw := range quotaProtectionMap(prior["models"]) {
		if models[key] != nil && priorAt.Before(observed) {
			continue
		}
		if point := managerVerificationRetainedPoint(raw, priorAt, policy, now); point != nil {
			models[key] = point
		}
	}
	for key, raw := range quotaProtectionMap(prior["groups"]) {
		windows := make(map[string]any)
		for _, name := range []string{"5h", "weekly"} {
			if point := managerVerificationRetainedPoint(quotaProtectionMap(raw)[name], priorAt, policy, now); point != nil {
				windows[name] = point
			}
		}
		if len(windows) != 0 {
			groups[key] = windows
		}
	}
	if len(models) > 512 || len(groups) > 64 {
		return nil
	}
	return snapshot
}

// The scheduler understands the snapshot clock and each point's reset_at.
// Bound carried evidence by its original TTL as well as the provider reset.
func managerVerificationRetainedPoint(raw any, observed time.Time, policy AntigravityQuotaProtectionPolicy, now time.Time) map[string]any {
	point := quotaProtectionMap(raw)
	held, valid := quotaProtectionPointHeld(point, policy, now)
	if !valid {
		return nil
	}
	if original := quotaProtectionTimestamp(point["observed_at"]); !original.IsZero() && original.Before(observed) {
		observed = original
	}
	until := observed.Add(policy.MaxAge)
	if reset := quotaProtectionTimestamp(point["reset_at"]); !reset.IsZero() && reset.Before(until) {
		until = reset
	}
	if !until.After(now) {
		return nil
	}
	return map[string]any{"remaining_percent": point["remaining_percent"], "held": held,
		"observed_at": observed.UTC().Format(time.RFC3339Nano), "reset_at": until.UTC().Format(time.RFC3339Nano)}
}

// Group allowlists apply to client names. Check the reserve against the
// physical model, even when its name is itself an alias for a different model.
func managerVerificationAssessModels(account *Account, quota *AntigravityManagerVerificationQuota, now time.Time, composite ...*managerVerificationCompositeCatalog) (string, map[string]any) {
	if account == nil || quota == nil {
		return "no_eligible_model", nil
	}
	selectable := *account
	selectable.Status = StatusActive
	selectable.Schedulable = true
	if !selectable.IsSchedulable() {
		return "no_eligible_model", nil
	}
	policy, _ := AntigravityQuotaProtectionPolicyFor(account.Extra)
	var snapshot map[string]any
	protected := selectable
	if policy.Mode != "off" {
		snapshot = managerVerificationSnapshot(account.Extra, quota, policy, now)
		if snapshot == nil && policy.Mode == "enforce" {
			return "verification_expired", nil
		}
		protected.Extra = shallowCopyMap(account.Extra)
		if snapshot != nil {
			protected.Extra[AntigravityQuotaSnapshotKey] = snapshot
		}
		// Keep all existing scheduling checks. The reserve is evaluated once,
		// below, on the final outbound ID with the explicit assessment clock.
		selectable.Extra = shallowCopyMap(account.Extra)
		delete(selectable.Extra, AntigravityQuotaProtectionKey)
	}
	available := make(map[string]bool)
	for id, model := range quota.Models {
		if policy.Mode == "enforce" && model.ResetTime != "" && !quotaProtectionTimestamp(model.ResetTime).After(now) {
			continue
		}
		if model.RemainingFraction != nil && !math.IsNaN(*model.RemainingFraction) && !math.IsInf(*model.RemainingFraction, 0) && *model.RemainingFraction > 0 && *model.RemainingFraction <= 1 {
			available[normalizeAntigravityModelName(id)] = true
		}
	}
	if len(available) == 0 {
		return "no_eligible_model", nil
	}
	reason := "no_eligible_model"
	mapping := selectable.GetModelMapping()
	base := make(map[string]struct{})
	for id := range quota.Models {
		base[id] = struct{}{}
	}
	for requested := range mapping {
		if !strings.Contains(requested, "*") {
			base[requested] = struct{}{}
		}
	}
	for _, group := range account.Groups {
		if group == nil || !group.IsActive() || !slices.Contains(account.GroupIDs, group.ID) {
			continue
		}
		isComposite := group.Platform == PlatformComposite
		groupSupportsAntigravity := isComposite || group.Platform == PlatformAntigravity ||
			((group.Platform == PlatformAnthropic || group.Platform == PlatformGemini) && account.IsMixedSchedulingEnabled())
		if !groupSupportsAntigravity {
			continue
		}
		var catalog *managerVerificationCompositeCatalog
		if isComposite {
			if len(composite) == 0 || composite[0] == nil || composite[0].resolver == nil {
				continue
			}
			catalog = composite[0]
			if _, loaded := catalog.routes[group.ID]; !loaded {
				continue
			}
		}
		if group.RequirePrivacySet && !account.IsPrivacySet() {
			continue
		}
		candidates := make(map[string]struct{}, len(base))
		for name := range base {
			candidates[name] = struct{}{}
		}
		for _, name := range group.ModelAllowlist.Models {
			if !strings.Contains(name, "*") {
				candidates[name] = struct{}{}
			}
		}
		patterns := group.ModelAllowlist.Models
		if !group.ModelAllowlist.Enabled {
			patterns = []string{"*"}
		}
		if catalog != nil {
			for _, route := range catalog.routes[group.ID] {
				if !route.Enabled || strings.TrimSpace(route.PublicModel) == "" {
					continue
				}
				candidates[route.PublicModel] = struct{}{}
				if normalizeCompositeRouteMatchType(route.MatchType) == CompositeRouteMatchPrefix {
					for _, allowed := range patterns {
						if witness, ok := managerVerificationModelWitness(route.PublicModel+"*", allowed); ok {
							candidates[witness] = struct{}{}
						}
					}
				}
			}
		}
		for pattern := range mapping {
			if !strings.Contains(pattern, "*") {
				continue
			}
			for _, allowed := range patterns {
				if witness, ok := managerVerificationModelWitness(pattern, allowed); ok {
					candidates[witness] = struct{}{}
				}
			}
		}
		for requested := range candidates {
			if !group.ModelAllowlist.Allows(requested) {
				continue
			}
			upstreamModels := []string{requested}
			if catalog != nil {
				upstreamModels = catalog.antigravityModels(group.ID, requested, &selectable)
			}
			for _, upstreamModel := range upstreamModels {
				if !selectable.IsModelSupported(upstreamModel) {
					continue
				}
				mapped := mapAntigravityModel(&selectable, upstreamModel)
				if variant, ok := resolveGeminiThinkingVariantForLevel(&selectable, upstreamModel, ""); ok {
					mapped = variant
				}
				if mapped == "" || !available[normalizeAntigravityModelName(mapped)] {
					continue
				}
				if policy.Mode == "off" {
					if selectable.IsSchedulableForModelWithContext(context.Background(), mapped) {
						return "", nil
					}
					continue
				}
				if !selectable.IsSchedulableForModelWithContext(context.Background(), upstreamModel) {
					continue
				}
				decision := EvaluateAntigravityResolvedQuotaProtection(&protected, mapped, now)
				if decision.Blocked {
					reason = "quota_reserve"
					continue
				}
				if decision.Mode == "observe" {
					if decision.Held {
						return "quota_reserve_observed", snapshot
					}
					reason = ""
					continue
				}
				return "", snapshot
			}
		}
	}
	return reason, snapshot
}

type managerVerificationCompositeCatalog struct {
	ctx      context.Context
	routes   map[int64][]CompositeModelRoute
	resolver *CompositeRouteResolver
}

// A prospective activation must resolve ownership as if this one account were
// active. The other group members retain their real persistent eligibility;
// neither transient gateway caches nor user-editable metadata supply routing.
func (s *antigravityManagerLifecycleService) compositeCatalog(ctx context.Context, account *Account) (*managerVerificationCompositeCatalog, error) {
	var compositeGroups []int64
	for _, group := range account.Groups {
		if group != nil && group.IsActive() && group.Platform == PlatformComposite && slices.Contains(account.GroupIDs, group.ID) {
			compositeGroups = append(compositeGroups, group.ID)
		}
	}
	if len(compositeGroups) == 0 {
		return nil, nil
	}
	routeRepo := s.admin.compositeRouteRepo
	if routeRepo == nil && s.admin.compositeResolver != nil {
		routeRepo = s.admin.compositeResolver.repo
	}
	if routeRepo == nil {
		return nil, managerVerificationError(http.StatusServiceUnavailable, "ROUTING_UNAVAILABLE")
	}
	routes := make(map[int64][]CompositeModelRoute, len(compositeGroups))
	owners := make(map[int64][]Account, len(compositeGroups))
	for _, groupID := range compositeGroups {
		listed, err := routeRepo.ListByGroup(ctx, groupID, false)
		if err != nil {
			return nil, managerVerificationError(http.StatusServiceUnavailable, "ROUTING_UNAVAILABLE")
		}
		routes[groupID] = append([]CompositeModelRoute(nil), listed...)
		candidates, err := s.admin.accountRepo.ListModelAvailabilityCandidates(ctx, &groupID, domain.ConcretePlatformIDs(), false)
		if err != nil {
			return nil, managerVerificationError(http.StatusServiceUnavailable, "ROUTING_UNAVAILABLE")
		}
		// The persisted pool excludes this inactive account. Replace any already
		// present copy and add exactly the candidate currently being activated.
		for _, candidate := range candidates {
			if candidate.ID != account.ID {
				owners[groupID] = append(owners[groupID], candidate)
			}
		}
		prospective := *account
		prospective.Status, prospective.Schedulable = StatusActive, true
		owners[groupID] = append(owners[groupID], prospective)
	}
	return newManagerVerificationCompositeCatalog(ctx, routes, owners), nil
}

func newManagerVerificationCompositeCatalog(ctx context.Context, routes map[int64][]CompositeModelRoute, owners map[int64][]Account) *managerVerificationCompositeCatalog {
	resolver := NewCompositeRouteResolver(&managerVerificationRouteSnapshot{routes: routes})
	gateway := &GatewayService{accountRepo: &managerVerificationOwnershipSnapshot{accounts: owners}}
	resolver.SetModelOwnershipResolver(gateway.resolveCompositeModelOwnership)
	return &managerVerificationCompositeCatalog{ctx: ctx, routes: routes, resolver: resolver}
}

type managerVerificationRouteSnapshot struct {
	CompositeModelRouteRepository
	routes map[int64][]CompositeModelRoute
}

func (s *managerVerificationRouteSnapshot) ListByGroup(_ context.Context, id int64, includeDisabled bool) ([]CompositeModelRoute, error) {
	var result []CompositeModelRoute
	for _, route := range s.routes[id] {
		if includeDisabled || route.Enabled {
			result = append(result, route)
		}
	}
	return result, nil
}

type managerVerificationOwnershipSnapshot struct {
	AccountRepository
	accounts map[int64][]Account
}

func (s *managerVerificationOwnershipSnapshot) ListModelAvailabilityCandidates(_ context.Context, groupID *int64, platforms []string, _ bool) ([]Account, error) {
	if groupID == nil {
		return nil, nil
	}
	var result []Account
	for _, account := range s.accounts[*groupID] {
		if account.Status == StatusActive && account.Schedulable && slices.Contains(platforms, account.Platform) && slices.Contains(account.GroupIDs, *groupID) {
			result = append(result, account)
		}
	}
	return result, nil
}

func (c *managerVerificationCompositeCatalog) antigravityModels(groupID int64, requested string, account *Account) []string {
	if c == nil || c.resolver == nil || account == nil {
		return nil
	}
	var models []string
	for _, endpoint := range []string{CompositeRouteEndpointMessages, CompositeRouteEndpointResponses, CompositeRouteEndpointChatCompletions, CompositeRouteEndpointGemini} {
		decision, err := c.resolver.Resolve(c.ctx, groupID, requested, endpoint)
		if err != nil || !decision.Matched || decision.GroupID != groupID {
			continue
		}
		// Account pools keep the public name until selection. Only a member
		// meeting the winning claim tier can serve it, even when another
		// Antigravity account has an exact mapping for the same name.
		if decision.Source == CompositeRouteSourceAccountPool {
			if !isCompositePoolDecision(decision) || !slices.Contains(decision.CandidatePlatforms, PlatformAntigravity) {
				continue
			}
			if !CompositeAccountMeetsClaimTier(WithCompositeRouteDecision(c.ctx, decision), account, requested) {
				continue
			}
			decision.TargetPlatform = PlatformAntigravity
			if endpoint == CompositeRouteEndpointGemini && slices.Contains(decision.CandidatePlatforms, PlatformGemini) {
				decision.TargetPlatform = PlatformGemini
			}
			decision.UpstreamModel = requested
		} else if decision.Source == CompositeRouteSourceAccount && decision.TargetPlatform == PlatformAntigravity &&
			!CompositeAccountMeetsClaimTier(WithCompositeRouteDecision(c.ctx, decision), account, requested) {
			continue
		}
		if strings.TrimSpace(decision.UpstreamModel) == "" || !managerVerificationCompositeCanSelectAntigravity(decision, account.IsMixedSchedulingEnabled()) {
			continue
		}
		if !slices.Contains(models, decision.UpstreamModel) {
			models = append(models, decision.UpstreamModel)
		}
	}
	return models
}

// Composite resolution picks a target pool. Eligibility also depends on whether
// the public handler can forward a mixed account from that pool.
func managerVerificationCompositeCanSelectAntigravity(decision CompositeRouteDecision, mixed bool) bool {
	if decision.Endpoint == CompositeRouteEndpointGemini {
		if !IsSafeGeminiModelPathSegment(decision.PublicModel) {
			return false
		}
		if decision.TargetPlatform == PlatformAntigravity {
			// The native Gemini handler checks the rewritten model before dispatch.
			platform, ok := DetectModelPlatform(decision.UpstreamModel)
			return ok && platform == PlatformGemini
		}
		return mixed && decision.TargetPlatform == PlatformGemini
	}
	switch decision.TargetPlatform {
	case PlatformAntigravity:
		return true
	case PlatformAnthropic:
		return mixed
	case PlatformGemini:
		// Chat Completions excludes non-Gemini accounts after selection.
		return mixed && decision.Endpoint != CompositeRouteEndpointChatCompletions
	default:
		return false
	}
}

// Find a finite witness for two glob patterns. This handles wildcard-only
// mappings without treating a pattern containing '*' as an actual model name.
func managerVerificationModelWitness(mapping, allowed string) (string, bool) {
	a, b := []rune(mapping), []rune(allowed)
	if len(a) > 256 || len(b) > 256 {
		return "", false
	}
	type point struct {
		i, j int
		text string
	}
	queue := []point{{}}
	seen := make(map[[2]int]bool)
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		key := [2]int{p.i, p.j}
		if seen[key] {
			continue
		}
		seen[key] = true
		if p.i == len(a) && p.j == len(b) {
			if p.text == "" {
				return "verification", true
			}
			return p.text, true
		}
		if p.i < len(a) && a[p.i] == '*' {
			queue = append(queue, point{p.i + 1, p.j, p.text})
		}
		if p.j < len(b) && b[p.j] == '*' {
			queue = append(queue, point{p.i, p.j + 1, p.text})
		}
		if p.i == len(a) || p.j == len(b) {
			continue
		}
		x, y := a[p.i], b[p.j]
		nextI, nextJ := p.i+1, p.j+1
		if x == '*' {
			nextI = p.i
		}
		if y == '*' {
			nextJ = p.j
		}
		if x == '*' && y == '*' {
			continue
		}
		if x == '*' {
			x = y
		} else if y != '*' && !strings.EqualFold(string(x), string(y)) {
			continue
		}
		queue = append(queue, point{nextI, nextJ, p.text + string(x)})
	}
	return "", false
}

func (s *antigravityManagerLifecycleService) ActivateAntigravityManagerAccount(ctx context.Context, actor string, id int64, input AntigravityManagerActivateAccountInput) (*AntigravityManagerVerificationView, error) {
	if err := managerVerificationActor(ctx, actor, id); err != nil {
		return nil, err
	}
	parsedID, err := uuid.Parse(input.VerificationID)
	if err != nil || input.ExpectedUpdatedAt.IsZero() {
		return nil, managerVerificationError(http.StatusBadRequest, "INVALID_REQUEST")
	}
	input.VerificationID = parsedID.String()
	changed := false
	err = s.locked(ctx, id, true, func(txctx context.Context, db *dbent.Client, a *Account, r *managerVerificationRecord) error {
		if r.VerifiedBy != actor || r.VerificationID != input.VerificationID {
			return managerVerificationError(http.StatusConflict, "VERIFICATION_REQUIRED")
		}
		if r.State == "active_verified" && a.Status == StatusActive && a.Schedulable && r.CurrentCredentialsFingerprint == r.CredentialsFingerprint && r.CurrentProxyFingerprint == r.ProxyFingerprint {
			return nil
		}
		if !a.UpdatedAt.Equal(input.ExpectedUpdatedAt) {
			return managerVerificationError(http.StatusConflict, "ACCOUNT_CHANGED")
		}
		var quota AntigravityManagerVerificationQuota
		if json.Unmarshal(r.QuotaJSON, &quota) != nil {
			return managerVerificationError(http.StatusConflict, "VERIFICATION_REQUIRED")
		}
		composite, err := s.compositeCatalog(txctx, a)
		if err != nil {
			return err
		}
		reason, snapshot := managerVerificationActivation(a, r, actor, &quota, time.Now().UTC(), composite)
		if !managerVerificationAllowsActivation(reason) {
			return managerVerificationError(http.StatusConflict, strings.ToUpper(reason))
		}
		options := AntigravityManagerImportOptions{GroupIDs: a.GroupIDs, ProxyID: a.ProxyID, Concurrency: a.Concurrency}
		if err := s.admin.validateAntigravityManagerImportDestinations(txctx, db, options); err != nil {
			return managerVerificationError(http.StatusConflict, "DESTINATION_UNAVAILABLE")
		}
		_, err = db.ExecContext(txctx, "UPDATE antigravity_manager_account_lifecycle SET state='active_verified',activated_at=NOW(),reason='',updated_at=NOW() WHERE account_id=$1", id)
		if err != nil {
			return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		var projection any
		if snapshot != nil {
			encoded, encodeErr := json.Marshal(snapshot)
			if encodeErr != nil {
				return managerVerificationError(http.StatusInternalServerError, "INVALID_QUOTA")
			}
			projection = string(encoded)
		}
		_, err = db.ExecContext(txctx, `UPDATE accounts SET status='active',schedulable=TRUE,error_message=NULL,updated_at=NOW(),
			extra=CASE WHEN $2::jsonb IS NULL THEN extra ELSE jsonb_set(COALESCE(extra,'{}'::jsonb),'{antigravity_quota_snapshot}',$2::jsonb) END
			WHERE id=$1`, id, projection)
		if err != nil {
			return managerVerificationError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		if err = managerVerificationOutbox(txctx, db, id); err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if changed {
		s.notify(ctx, id)
	}
	return s.GetAntigravityManagerVerification(ctx, actor, id)
}
