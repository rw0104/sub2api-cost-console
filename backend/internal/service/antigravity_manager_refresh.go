package service

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

const antigravityManagerRefreshCleanupTimeout = 5 * time.Second

// AntigravityManagerCredentialRefresher is the native management entry point.
// handled=false alone permits callers to execute the legacy manual refresher.
type AntigravityManagerCredentialRefresher interface {
	RefreshAntigravityManagerAccountCredentials(context.Context, int64) (handled bool, durable *Account, err error)
}

type antigravityManagerRefreshLease struct {
	repository AntigravityManagerRefreshRepository
	attempted  *Account
	id         string
}

type antigravityManagerRefreshLeaseKey struct{}

// Carry the committed lease only through the executor invocation, including
// rate-limit wrappers. A legacy account gets the original context unchanged.
func (lease *antigravityManagerRefreshLease) executorContext(ctx context.Context) context.Context {
	if lease == nil {
		return ctx
	}
	return context.WithValue(ctx, antigravityManagerRefreshLeaseKey{}, lease)
}

func antigravityManagerRefreshContainment(err error) error {
	var safe error
	switch {
	case errors.Is(err, ErrAntigravityManagerVerificationRequired):
		safe = ErrAntigravityManagerVerificationRequired
	case errors.Is(err, ErrAntigravityManagerRefreshBusy):
		safe = ErrAntigravityManagerRefreshBusy
	case errors.Is(err, ErrAntigravityManagerRefreshChanged):
		safe = ErrAntigravityManagerRefreshChanged
	case errors.Is(err, context.Canceled):
		safe = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		safe = context.DeadlineExceeded
	default:
		safe = ErrAntigravityManagerLifecycleUnavailable
	}
	return &providerCycleContainmentRefreshError{err: safe}
}

func beginAntigravityManagerRefresh(ctx context.Context, repo AccountRepository, attempted *Account) (*antigravityManagerRefreshLease, error) {
	if attempted == nil || attempted.Platform != PlatformAntigravity || attempted.Type != AccountTypeOAuth {
		return nil, nil
	}
	trusted, ok := repo.(AntigravityManagerRefreshRepository)
	if !ok {
		return nil, antigravityManagerRefreshContainment(ErrAntigravityManagerLifecycleUnavailable)
	}
	managed, leaseID, err := trusted.BeginAntigravityManagerRefresh(ctx, attempted)
	if err != nil {
		return nil, antigravityManagerRefreshContainment(err)
	}
	if !managed {
		return nil, nil
	}
	if leaseID == "" {
		return nil, antigravityManagerRefreshContainment(ErrAntigravityManagerLifecycleUnavailable)
	}
	return &antigravityManagerRefreshLease{repository: trusted, attempted: attempted, id: leaseID}, nil
}

func (lease *antigravityManagerRefreshLease) release(parent context.Context) {
	if lease == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), antigravityManagerRefreshCleanupTimeout)
	defer cancel()
	if err := lease.repository.ReleaseAntigravityManagerRefresh(ctx, lease.attempted.ID, lease.id); err != nil {
		slog.Warn("antigravity_manager_refresh_release_failed", "account_id", lease.attempted.ID)
	}
}

// persist saves an already completed rotation even after caller cancellation.
// It never falls back to an unconditional writer or publishes the attempted
// scheduling snapshot. A managed lease disappearing is a containment error.
func (lease *antigravityManagerRefreshLease) persist(parent context.Context, credentials map[string]any) (*Account, bool, error) {
	if credentials == nil {
		return nil, false, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	issuedAccessToken, _ := credentials["access_token"].(string)
	if !validAntigravityManagerImportToken(issuedAccessToken) {
		return nil, false, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	replacement := shallowCopyMap(lease.attempted.Credentials)
	for key, value := range credentials {
		replacement[key] = value
	}
	accessToken, _ := replacement["access_token"].(string)
	refreshToken, _ := replacement["refresh_token"].(string)
	if refreshToken == "" {
		refreshToken = lease.attempted.GetCredential("refresh_token")
		replacement["refresh_token"] = refreshToken
	}
	if !validAntigravityManagerImportToken(accessToken) || !validAntigravityManagerImportToken(refreshToken) {
		return nil, false, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	replacement["_token_version"] = time.Now().UnixMilli()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), antigravityManagerRefreshCleanupTimeout)
	defer cancel()
	handled, applied, durable, err := lease.repository.PersistAntigravityManagerRefresh(ctx, lease.attempted, replacement, lease.id)
	if err != nil {
		return durable, applied, antigravityManagerRefreshContainment(err)
	}
	if !handled || durable == nil || durable.ID != lease.attempted.ID || durable.Platform != PlatformAntigravity || durable.Type != AccountTypeOAuth {
		return nil, applied, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	if !durable.IsActive() || !durable.Schedulable {
		return durable, applied, antigravityManagerRefreshContainment(ErrAntigravityManagerVerificationRequired)
	}
	if !applied && durable.GetCredential("access_token") == lease.attempted.GetCredential("access_token") && durable.GetCredential("refresh_token") == lease.attempted.GetCredential("refresh_token") {
		// A proxy/configuration CAS miss must not return the consumed old grant.
		return durable, false, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	return durable, applied, nil
}

func checkAntigravityManagerTokenEligibility(ctx context.Context, repo AccountRepository, accountID int64) (bool, error) {
	guard, ok := repo.(AntigravityManagerEligibilityRepository)
	if !ok {
		return false, antigravityManagerRefreshContainment(ErrAntigravityManagerLifecycleUnavailable)
	}
	managed, allowed, err := guard.CheckAntigravityManagerEligibility(ctx, accountID)
	if err != nil {
		return managed, antigravityManagerRefreshContainment(err)
	}
	if !allowed {
		return managed, antigravityManagerRefreshContainment(ErrAntigravityManagerVerificationRequired)
	}
	return managed, nil
}

type antigravityManagerRefreshClientFactory func(*Account) (AntigravityManagerVerificationClient, error)

// Construct the refresh client from the exact proxy checked by the lease.
// Never look up a replacement proxy or honor a fallback to direct access.
func antigravityManagerPinnedRefreshClient(factory AntigravityManagerVerificationClientFactory, modelsBodyLimit int64) antigravityManagerRefreshClientFactory {
	if factory == nil {
		factory = NewAntigravityManagerVerificationHTTPClient
	}
	return func(attempted *Account) (AntigravityManagerVerificationClient, error) {
		proxyURL := ""
		if attempted.ProxyID != nil {
			if *attempted.ProxyID <= 0 || !managerVerificationProxyAvailable(attempted, time.Now()) ||
				attempted.Proxy.Port <= 0 || attempted.Proxy.Port > 65535 || strings.TrimSpace(attempted.Proxy.Host) == "" {
				return nil, ErrAntigravityManagerRefreshChanged
			}
			proxyURL = attempted.Proxy.URL()
		}
		return factory(proxyURL, modelsBodyLimit)
	}
}

func (s *adminServiceImpl) RefreshAntigravityManagerAccountCredentials(ctx context.Context, accountID int64) (bool, *Account, error) {
	return refreshAntigravityManagerAccountCredentials(ctx, s.accountRepo, accountID, antigravityManagerPinnedRefreshClient(nil, resolveModelsListReadLimit(s.cfg)))
}

func refreshAntigravityManagerAccountCredentials(ctx context.Context, repo AccountRepository, accountID int64, factory antigravityManagerRefreshClientFactory) (bool, *Account, error) {
	if repo == nil || factory == nil {
		return true, nil, antigravityManagerRefreshContainment(ErrAntigravityManagerLifecycleUnavailable)
	}
	account, err := repo.GetByID(ctx, accountID)
	if err != nil || account == nil {
		return true, nil, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	if account.Platform != PlatformAntigravity || account.Type != AccountTypeOAuth || account.IsCredentialShadow() {
		return true, nil, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	attempted := snapshotOAuthRefreshAccount(account)
	lease, err := beginAntigravityManagerRefresh(ctx, repo, attempted)
	if err != nil {
		return true, nil, err
	}
	if lease == nil {
		return false, nil, nil
	}
	defer lease.release(ctx)
	replacement, err := lease.refreshCredentials(ctx, factory)
	if err != nil {
		return true, nil, err
	}
	durable, _, err := lease.persist(ctx, replacement)
	if err != nil {
		return true, durable, err
	}
	if err := ctx.Err(); err != nil {
		return true, durable, antigravityManagerRefreshContainment(err)
	}
	return true, durable, nil
}

// Manual and automatic refresh exchange the grant only. The lease owns the
// immutable attempt and the caller persists any rotation through its CAS.
func (lease *antigravityManagerRefreshLease) refreshCredentials(ctx context.Context, factory antigravityManagerRefreshClientFactory) (map[string]any, error) {
	if lease == nil || lease.id == "" || lease.repository == nil || lease.attempted == nil || factory == nil {
		return nil, antigravityManagerRefreshContainment(ErrAntigravityManagerLifecycleUnavailable)
	}
	refreshToken := lease.attempted.GetCredential("refresh_token")
	if !validAntigravityManagerImportToken(refreshToken) {
		return nil, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	client, err := factory(lease.attempted)
	if err != nil || client == nil {
		return nil, antigravityManagerRefreshContainment(err)
	}
	grant, err := client.Refresh(ctx, refreshToken)
	if err != nil {
		return nil, antigravityManagerRefreshContainment(err)
	}
	if grant == nil || !validAntigravityManagerImportToken(grant.AccessToken) || grant.ExpiresIn <= 0 || grant.ExpiresIn > 7*24*60*60 || !strings.EqualFold(grant.TokenType, "Bearer") {
		return nil, antigravityManagerRefreshContainment(ErrAntigravityManagerRefreshChanged)
	}
	replacement := map[string]any{
		"access_token": grant.AccessToken,
		"token_type":   grant.TokenType,
		"expires_in":   strconv.FormatInt(grant.ExpiresIn, 10),
		"expires_at":   strconv.FormatInt(time.Now().Unix()+grant.ExpiresIn, 10),
	}
	if grant.RefreshToken != "" {
		replacement["refresh_token"] = grant.RefreshToken
	}
	return replacement, nil
}
