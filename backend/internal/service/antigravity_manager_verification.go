package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrAntigravityManagerVerificationAccountChanged stops the verification chain
// when the owner's compare-and-swap cannot persist a refreshed credential.
var ErrAntigravityManagerVerificationAccountChanged = errors.New("antigravity verification account changed")

// AntigravityManagerVerificationClient is a read-only remote port except for the
// explicit OAuth refresh. It has no onboarding, privacy, inference, or DB API.
type AntigravityManagerVerificationClient interface {
	Refresh(context.Context, string) (*AntigravityManagerVerificationTokenGrant, error)
	Identity(context.Context, string) (*AntigravityManagerVerificationIdentity, error)
	Project(context.Context, string) (*AntigravityManagerVerificationProject, error)
	Quota(context.Context, string, AntigravityManagerVerificationProject) (*AntigravityManagerVerificationQuota, error)
}

type AntigravityManagerVerificationTokenGrant struct {
	AccessToken  string `json:"-"`
	RefreshToken string `json:"-"`
	TokenType    string `json:"-"`
	ExpiresIn    int64  `json:"-"`
	ExpiresAt    int64  `json:"-"`
}

func (AntigravityManagerVerificationTokenGrant) String() string {
	return "AntigravityManagerVerificationTokenGrant{redacted}"
}

type AntigravityManagerVerificationIdentity struct {
	Subject       string `json:"-"`
	Email         string `json:"email"`
	VerifiedEmail *bool  `json:"verified_email,omitempty"`
}

type AntigravityManagerVerificationProject struct {
	ProjectID string `json:"-"`
	RawTier   string `json:"raw_tier,omitempty"`
	PlanType  string `json:"plan_type,omitempty"`
}

type AntigravityManagerVerificationModelQuota struct {
	RemainingFraction *float64 `json:"remaining_fraction,omitempty"`
	ResetTime         string   `json:"reset_time,omitempty"`
}

type AntigravityManagerVerificationQuota struct {
	Models     map[string]AntigravityManagerVerificationModelQuota `json:"models"`
	ObservedAt time.Time                                           `json:"observed_at"`
	Endpoint   string                                              `json:"-"`
}

type AntigravityManagerVerificationInput struct {
	RefreshToken  string `json:"-"`
	ExpectedEmail string `json:"-"`
}

type AntigravityManagerVerificationResult struct {
	State     string                                  `json:"state"`
	Reason    string                                  `json:"reason,omitempty"`
	Identity  *AntigravityManagerVerificationIdentity `json:"identity,omitempty"`
	Project   *AntigravityManagerVerificationProject  `json:"project,omitempty"`
	Quota     *AntigravityManagerVerificationQuota    `json:"quota,omitempty"`
	CheckedAt time.Time                               `json:"checked_at"`
}

// PersistRefresh must conditionally persist the whole returned grant against
// the original account/proxy snapshot while retaining the disabled state. It
// must return AccountChanged on a stale snapshot; no network stage runs after
// any persistence failure. The callback receives a five-second cleanup context.
type AntigravityManagerVerificationPersistRefresh func(context.Context, AntigravityManagerVerificationTokenGrant) error

// AntigravityManagerVerificationError deliberately contains no upstream body,
// request URL, credentials, or wrapped network error.
type AntigravityManagerVerificationError struct {
	Stage      string
	Reason     string
	StatusCode int
	Retryable  bool
	cause      error
}

func (e *AntigravityManagerVerificationError) Error() string {
	if e == nil {
		return "antigravity verification failed"
	}
	return "antigravity verification " + safeAntigravityVerificationStage(e.Stage) + ": " + safeAntigravityVerificationReason(e.Reason)
}

func (e *AntigravityManagerVerificationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func safeAntigravityVerificationStage(stage string) string {
	switch stage {
	case "input", "refresh", "persist", "identity", "project", "quota":
		return stage
	default:
		return "request"
	}
}

func safeAntigravityVerificationReason(reason string) string {
	switch reason {
	case "invalid_input", "client_configuration", "credential_invalid", "credential_expired", "forbidden", "rate_limited", "upstream_unavailable", "request_rejected", "redirect_disallowed", "response_too_large", "invalid_response", "request_failed", "cancelled", "deadline_exceeded", "persistence_required", "persistence_failed", "account_changed":
		return reason
	default:
		return "request_failed"
	}
}

func antigravityVerificationFailure(stage, reason string, status int, retryable bool) *AntigravityManagerVerificationError {
	return &AntigravityManagerVerificationError{Stage: safeAntigravityVerificationStage(stage), Reason: safeAntigravityVerificationReason(reason), StatusCode: status, Retryable: retryable}
}

type AntigravityManagerVerifier struct {
	client AntigravityManagerVerificationClient
	now    func() time.Time
}

func NewAntigravityManagerVerifier(client AntigravityManagerVerificationClient) *AntigravityManagerVerifier {
	return &AntigravityManagerVerifier{client: client, now: time.Now}
}

// Verify produces evidence only. It never changes account scheduling, performs
// database transactions, or claims that a model invocation has been tested.
func (v *AntigravityManagerVerifier) Verify(parent context.Context, input AntigravityManagerVerificationInput, persist AntigravityManagerVerificationPersistRefresh) (*AntigravityManagerVerificationResult, error) {
	ctx, cancel := context.WithTimeout(parent, time.Minute)
	defer cancel()
	result := &AntigravityManagerVerificationResult{State: "verification_failed", CheckedAt: v.now().UTC()}
	if !validAntigravityManagerImportToken(input.RefreshToken) || !validAntigravityManagerImportEmail(input.ExpectedEmail) {
		return v.failed(result, "input", antigravityVerificationFailure("input", "invalid_input", 0, false))
	}
	if v.client == nil {
		return v.failed(result, "input", antigravityVerificationFailure("input", "client_configuration", 0, false))
	}
	if persist == nil {
		return v.failed(result, "persist", antigravityVerificationFailure("persist", "persistence_required", 0, false))
	}
	if err := ctx.Err(); err != nil {
		return v.failed(result, "refresh", err)
	}
	grant, err := v.client.Refresh(ctx, input.RefreshToken)
	if err != nil {
		return v.failed(result, "refresh", err)
	}
	if grant == nil || !validAntigravityManagerImportToken(grant.AccessToken) || grant.ExpiresIn <= 0 || grant.ExpiresIn > 7*24*60*60 || !strings.EqualFold(grant.TokenType, "Bearer") {
		return v.failed(result, "refresh", antigravityVerificationFailure("refresh", "invalid_response", 0, false))
	}
	refreshed := *grant
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = input.RefreshToken
	}
	if !validAntigravityManagerImportToken(refreshed.RefreshToken) {
		return v.failed(result, "refresh", antigravityVerificationFailure("refresh", "invalid_response", 0, false))
	}
	refreshed.ExpiresAt = v.now().Unix() + refreshed.ExpiresIn
	// Persist a successful rotation even when the caller disconnected just after
	// OAuth replied. Only this bounded cleanup step detaches from cancellation.
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err = persist(persistCtx, refreshed)
	persistCancel()
	if err != nil {
		reason := "persistence_failed"
		if errors.Is(err, ErrAntigravityManagerVerificationAccountChanged) {
			reason = "account_changed"
		}
		return v.failed(result, "persist", antigravityVerificationFailure("persist", reason, 0, false))
	}
	if err := ctx.Err(); err != nil {
		return v.failed(result, "identity", err)
	}
	identity, err := v.client.Identity(ctx, refreshed.AccessToken)
	if err != nil {
		return v.failed(result, "identity", err)
	}
	if err := ctx.Err(); err != nil {
		return v.failed(result, "identity", err)
	}
	if identity == nil || !validAntigravityVerificationOpaque(identity.Subject, 256) || !validAntigravityManagerImportEmail(identity.Email) || identity.VerifiedEmail == nil || !*identity.VerifiedEmail {
		result.State, result.Reason = "identity_incomplete", "verified_identity_required"
		return result, nil
	}
	copyIdentity := *identity
	verified := true
	copyIdentity.VerifiedEmail = &verified
	result.Identity = &copyIdentity
	if !strings.EqualFold(identity.Email, input.ExpectedEmail) {
		result.State, result.Reason = "identity_conflict", "import_email_mismatch"
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return v.failed(result, "project", err)
	}
	project, err := v.client.Project(ctx, refreshed.AccessToken)
	if err != nil {
		return v.failed(result, "project", err)
	}
	if err := ctx.Err(); err != nil {
		return v.failed(result, "project", err)
	}
	if project == nil || !validAntigravityVerificationOpaque(project.ProjectID, 1024) {
		result.State, result.Reason = "project_required", "project_missing"
		return result, nil
	}
	copyProject := *project
	result.Project = &copyProject
	if err := ctx.Err(); err != nil {
		return v.failed(result, "quota", err)
	}
	quota, err := v.client.Quota(ctx, refreshed.AccessToken, copyProject)
	if err != nil {
		return v.failed(result, "quota", err)
	}
	if err := ctx.Err(); err != nil {
		return v.failed(result, "quota", err)
	}
	result.CheckedAt = v.now().UTC()
	if result.CheckedAt.Unix() >= refreshed.ExpiresAt {
		return v.failed(result, "quota", antigravityVerificationFailure("quota", "credential_expired", 0, true))
	}
	result.State, result.Reason = "verified_quota_unknown", "quota_missing"
	if quota == nil || len(quota.Models) == 0 {
		return result, nil
	}
	if len(quota.Models) > 4096 {
		return v.failed(result, "quota", antigravityVerificationFailure("quota", "response_too_large", 0, false))
	}
	safeQuota := &AntigravityManagerVerificationQuota{Models: make(map[string]AntigravityManagerVerificationModelQuota), ObservedAt: result.CheckedAt, Endpoint: quota.Endpoint}
	known, available := 0, 0
	for model, entry := range quota.Models {
		if !validAntigravityVerificationOpaque(model, 256) {
			continue
		}
		copyEntry := AntigravityManagerVerificationModelQuota{}
		if entry.ResetTime != "" {
			if _, err := time.Parse(time.RFC3339, entry.ResetTime); err == nil {
				copyEntry.ResetTime = entry.ResetTime
			}
		}
		if entry.RemainingFraction != nil {
			remaining := *entry.RemainingFraction
			if !math.IsNaN(remaining) && !math.IsInf(remaining, 0) && remaining >= 0 && remaining <= 1 {
				copyEntry.RemainingFraction = &remaining
				known++
				if remaining > 0 {
					available++
				}
			}
		}
		safeQuota.Models[model] = copyEntry
	}
	result.Quota = safeQuota
	if available > 0 {
		result.State, result.Reason = "verified_ready", ""
	} else if known == len(safeQuota.Models) && known > 0 {
		result.State, result.Reason = "verified_no_capacity", "quota_exhausted"
	}
	return result, nil
}

func validAntigravityVerificationOpaque(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == utf8.RuneError {
			return false
		}
	}
	return true
}

func (v *AntigravityManagerVerifier) failed(result *AntigravityManagerVerificationResult, stage string, err error) (*AntigravityManagerVerificationResult, error) {
	failure := antigravityVerificationFailure(stage, "request_failed", 0, false)
	var known *AntigravityManagerVerificationError
	if errors.As(err, &known) && known != nil {
		failure = antigravityVerificationFailure(stage, known.Reason, known.StatusCode, known.Retryable)
	}
	if errors.Is(err, context.Canceled) {
		failure.Reason, failure.cause = "cancelled", context.Canceled
	} else if errors.Is(err, context.DeadlineExceeded) {
		failure.Reason, failure.cause = "deadline_exceeded", context.DeadlineExceeded
	}
	result.State, result.Reason, result.CheckedAt = "verification_failed", failure.Reason, v.now().UTC()
	if failure.Reason == "cancelled" || failure.Reason == "deadline_exceeded" {
		result.State = "cancelled"
	} else if failure.Reason == "account_changed" {
		result.State = "account_changed"
	} else if failure.Reason == "credential_invalid" {
		result.State = "credential_invalid"
	} else if stage == "quota" && result.Identity != nil {
		result.State = "verified_quota_unknown"
	}
	return result, failure
}
