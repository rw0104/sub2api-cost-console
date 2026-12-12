//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func TestAntigravityUsageProbeSourceAndCreditPresence(t *testing.T) {
	credits := []antigravity.AvailableCredit{
		{CreditType: "zero", CreditAmount: "0"},
		{CreditType: "fractional", CreditAmount: "0.125", MinimumCreditAmountForUsage: "NaN"},
		{CreditType: "absent"}, {CreditType: "malformed", CreditAmount: "5oops"},
		{CreditType: "infinite", CreditAmount: "+Inf"}, {CreditType: "nan", CreditAmount: "NaN"},
	}
	info := (&AntigravityQuotaFetcher{}).buildUsageInfo(&antigravity.FetchAvailableModelsResponse{}, "g1-pro-tier", "PRO", &antigravity.LoadCodeAssistResponse{PaidTier: &antigravity.PaidTierInfo{AvailableCredits: credits}})
	require.Equal(t, "active", info.Source)
	require.NotNil(t, info.UpdatedAt)
	b, err := json.Marshal(info.AICredits)
	require.NoError(t, err)
	require.JSONEq(t, `[{"credit_type":"zero","amount":0},{"credit_type":"fractional","amount":0.125}]`, string(b))
}

func TestAntigravityUsageProbeChecksActivationBeforeCache(t *testing.T) {
	for _, tc := range []string{"inactive", "disabled", "missing_proxy", "rotated", "valid", "protected_inactive"} {
		t.Run(tc, func(t *testing.T) {
			repo, selected := antigravityRoutingFixture(t)
			s := &AccountUsageService{accountRepo: repo, cache: NewUsageCache(), antigravityQuotaFetcher: &AntigravityQuotaFetcher{}}
			ctx := context.Background()
			source, reason := s.antigravityUsageProbe(ctx, selected)
			require.Empty(t, reason)
			require.True(t, source.managed)
			require.NotEmpty(t, source.proxy)
			old := &UsageInfo{Source: "active", SubscriptionTier: "PRO"}
			s.cache.antigravityCache.Store(selected.ID, &antigravityUsageCache{usageInfo: old, timestamp: time.Now(), generation: source.generation})
			want := "verification_required"
			switch tc {
			case "inactive":
				repo.allowed = false
			case "protected_inactive":
				repo.allowed = false
				selected.Extra[AntigravityQuotaProtectionKey] = quotaProtectedAccount("enforce").Extra[AntigravityQuotaProtectionKey]
			case "disabled":
				repo.account.Schedulable = false
			case "missing_proxy":
				repo.account.Proxy = nil
				want = "proxy_unavailable"
			case "rotated":
				repo.account.Credentials["access_token"] = "SYNTHETIC_ROTATED"
				newSource, newReason := s.antigravityUsageProbe(ctx, repo.account)
				require.Empty(t, newReason)
				require.NotEqual(t, source.generation, newSource.generation)
				_, hit := s.cachedAntigravityUsage(selected.ID, false, newSource.generation)
				require.False(t, hit)
			case "valid":
				want = ""
			}
			usage, err := s.getAntigravityUsage(ctx, selected, false)
			require.NoError(t, err)
			require.Equal(t, want, usage.ErrorCode)
			if want != "" {
				require.Empty(t, usage.SubscriptionTier)
			} else {
				require.Equal(t, "PRO", usage.SubscriptionTier)
			}
		})
	}
}

func TestAntigravityUsageDoesNotClearRefreshFailure(t *testing.T) {
	account := Account{ID: 701, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Status: StatusError, ErrorMessage: "Token refresh failed"}
	repo := &usageErrorAccountRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}}
	s := &AccountUsageService{accountRepo: repo, cache: NewUsageCache(), antigravityQuotaFetcher: &AntigravityQuotaFetcher{}}
	usage, err := s.GetUsage(context.Background(), account.ID)
	require.NoError(t, err)
	require.Equal(t, "credential_missing", usage.ErrorCode)
	require.Zero(t, repo.clearCalls)
	require.Equal(t, StatusError, repo.accounts[0].Status)
}
