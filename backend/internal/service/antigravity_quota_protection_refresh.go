package service

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Implemented by the production account repository. The lease is committed
// before HTTP and owns only one account's refresh slot, never a database lock.
type antigravityQuotaProtectionStore interface {
	ClaimAntigravityQuotaRefresh(ctx context.Context, account *Account, force bool) (lease string, cached *UsageInfo, err error)
	FinishAntigravityQuotaRefresh(ctx context.Context, account *Account, lease string, usage *UsageInfo) error
}

func (s *AccountUsageService) protectedAntigravityUsage(ctx context.Context, account *Account, force bool) (*UsageInfo, error) {
	store, ok := s.accountRepo.(antigravityQuotaProtectionStore)
	if !ok {
		return nil, errors.New("antigravity quota protection store unavailable")
	}
	lease, cached, err := store.ClaimAntigravityQuotaRefresh(ctx, account, force)
	if err != nil {
		return nil, errors.New("antigravity quota refresh unavailable")
	}
	if lease == "" {
		if cached == nil {
			return &UsageInfo{ErrorCode: "quota_refresh_pending"}, nil
		}
		recalcAntigravityRemainingSeconds(cached)
		enrichUsageWithAccountError(cached, account)
		return cached, nil
	}
	var observed *UsageInfo
	defer func() {
		// Provider failures and cancellations still release the lease and back
		// off. A late callback must not consume a successor's lease.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := store.FinishAntigravityQuotaRefresh(finishCtx, account, lease, observed); err != nil {
			slog.Warn("antigravity_quota_snapshot_write_failed", "account_id", account.ID)
		}
	}()
	proxyURL := ""
	if account.ProxyID != nil {
		if account.Proxy == nil || account.Proxy.ID != *account.ProxyID || !account.Proxy.IsActive() || account.Proxy.IsExpired(time.Now()) {
			return &UsageInfo{ErrorCode: "proxy_unavailable"}, nil
		}
		proxyURL = account.Proxy.URL()
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := s.antigravityQuotaFetcher.FetchQuota(fetchCtx, account, proxyURL)
	if err != nil || result == nil || result.UsageInfo == nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return &UsageInfo{ErrorCode: "quota_fetch_failed", Error: "Antigravity quota fetch failed"}, nil
	}
	usage := result.UsageInfo
	if usage.IsForbidden || usage.Error != "" || usage.ErrorCode != "" {
		// Preserve only a stable class on this route. The raw upstream 403
		// body may contain account metadata and does not belong in a cache.
		usage.ForbiddenReason = ""
		return usage, nil
	}
	observed = usage
	display := *usage
	enrichUsageWithAccountError(&display, account)
	return &display, nil
}
