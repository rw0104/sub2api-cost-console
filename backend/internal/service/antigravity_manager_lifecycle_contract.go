package service

import (
	"context"
	"net/http"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrAntigravityManagerVerificationRequired = infraerrors.New(http.StatusConflict, "ANTIGRAVITY_VERIFICATION_REQUIRED", "Verify and explicitly activate this imported Antigravity account")
	ErrAntigravityManagerPlatformLocked       = infraerrors.New(http.StatusConflict, "ANTIGRAVITY_PLATFORM_LOCKED", "Imported Antigravity account platform and type cannot be changed")
	ErrAntigravityManagerIdentityConflict     = infraerrors.New(http.StatusConflict, "ANTIGRAVITY_IDENTITY_CONFLICT", "This identity is already bound to another verified account")
	ErrAntigravityManagerRefreshBusy          = infraerrors.New(http.StatusConflict, "ANTIGRAVITY_REFRESH_BUSY", "Another verification or token refresh is in progress")
	ErrAntigravityManagerRefreshChanged       = infraerrors.New(http.StatusConflict, "ANTIGRAVITY_REFRESH_CHANGED", "The account changed while refreshing its token")
	ErrAntigravityManagerLifecycleUnavailable = infraerrors.New(http.StatusServiceUnavailable, "ANTIGRAVITY_LIFECYCLE_UNAVAILABLE", "Antigravity account verification storage is unavailable")
)

// AntigravityManagerRefreshRepository is a narrow trusted-refresh boundary.
// handled=false is the sole permission to fall back to the legacy writer.
// A managed CAS miss must never fall back to an unconditional credential write.
type AntigravityManagerRefreshRepository interface {
	BeginAntigravityManagerRefresh(context.Context, *Account) (managed bool, leaseID string, err error)
	PersistAntigravityManagerRefresh(context.Context, *Account, map[string]any, string) (handled bool, applied bool, durable *Account, err error)
	ReleaseAntigravityManagerRefresh(context.Context, int64, string) error
}

// AntigravityManagerEligibilityRepository guards cached access tokens against
// durable lifecycle changes. A storage error never means "unmanaged".
type AntigravityManagerEligibilityRepository interface {
	CheckAntigravityManagerEligibility(context.Context, int64) (managed bool, allowed bool, err error)
}
