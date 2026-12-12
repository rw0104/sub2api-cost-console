//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func quotaProtectedAccount(mode string) *Account {
	return &Account{ID: 1, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
		Credentials: map[string]any{"plan_type": "Pro", "model_mapping": map[string]any{"gemini-alias": "gemini-3-flash", "claude-alias": "claude-pro", "gemini-4-argon": "gemini-4-argon", "gemini-3-pro-image": "gemini-3-pro-image", "gemini-3-flash-preview": "gemini-3-flash"}},
		Extra:       map[string]any{AntigravityQuotaProtectionKey: map[string]any{"mode": mode, "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 600}, "mixed_scheduling": true}}
}

func observeQuotaForTest(t *testing.T, a *Account, at time.Time, model string, used float64, groups ...*AntigravityQuotaGroup) {
	t.Helper()
	snapshot, err := BuildAntigravityQuotaSnapshot(a.Extra, &UsageInfo{UpdatedAt: &at, AntigravityQuota: map[string]*AntigravityModelQuota{model: {Utilization: used}}, AntigravityQuotaGroups: groups})
	require.NoError(t, err)
	require.NotNil(t, snapshot)
	a.Extra[AntigravityQuotaSnapshotKey] = snapshot
}

func TestAntigravityQuotaProtectionThresholdAndHysteresis(t *testing.T) {
	a := quotaProtectedAccount("enforce")
	observed := time.Now().UTC().Add(-time.Minute)
	for i, test := range []struct {
		used    float64
		blocked bool
	}{{89, false}, {90, true}, {87, true}, {80, false}, {83, false}, {99, true}} {
		observeQuotaForTest(t, a, observed.Add(time.Duration(i)*time.Second), "models/gemini-3-flash", test.used)
		require.Equal(t, !test.blocked, a.IsSchedulableForModel("gemini-alias"))
		require.True(t, a.IsSchedulableForModel("claude-alias"))
	}
	require.True(t, a.Schedulable)
	require.Equal(t, StatusActive, a.Status)
	require.True(t, a.IsSchedulable())
	decision := EvaluateAntigravityQuotaProtection(context.Background(), a, "gemini-alias", observed.Add(12*time.Minute))
	require.False(t, decision.Blocked)
	require.Equal(t, "stale", decision.Reason)
	decision = EvaluateAntigravityQuotaProtection(context.Background(), a, "gemini-alias", observed.Add(-time.Second))
	require.False(t, decision.Blocked)
	require.Equal(t, "stale", decision.Reason)
	// A missing, invalid or older sample cannot keep the old latch held.
	observeQuotaForTest(t, a, observed.Add(13*time.Minute), "gemini-3-flash", 85)
	decision = EvaluateAntigravityQuotaProtection(context.Background(), a, "gemini-alias", observed.Add(13*time.Minute))
	require.False(t, decision.Held)
	older, err := BuildAntigravityQuotaSnapshot(a.Extra, &UsageInfo{UpdatedAt: &observed})
	require.NoError(t, err)
	require.Nil(t, older)
}

func TestAntigravityQuotaProtectionGroupScopesAndReset(t *testing.T) {
	a := quotaProtectedAccount("enforce")
	now := time.Now().UTC()
	observed := now.Add(-time.Minute)
	reset := now.Add(time.Minute)
	gemini := &AntigravityQuotaGroup{Key: "gemini", Windows: []*AntigravityQuotaWindow{{Window: "5h", Utilization: 30}, {Window: "weekly", Utilization: 95, ResetsAt: &reset}}}
	observeQuotaForTest(t, a, observed, "gemini-3-flash", 20, gemini)
	decision := EvaluateAntigravityQuotaProtection(context.Background(), a, "gemini-alias", now)
	require.True(t, decision.Blocked)
	require.Equal(t, "weekly", decision.Window)
	require.Equal(t, "gemini", decision.Scope)
	require.False(t, EvaluateAntigravityQuotaProtection(context.Background(), a, "gemini-alias", reset).Blocked)
	for _, model := range []string{"claude-alias", "gemini-4-argon", "gemini-3-pro-image", "unmapped-family"} {
		require.True(t, a.IsSchedulableForModel(model), model)
	}
	a.Credentials["plan_type"] = "Ultra"
	require.False(t, a.IsSchedulableForModel("gemini-4-argon"))
	a.Credentials["plan_type"] = "Pro"
	observeQuotaForTest(t, a, now, "gemini-3-flash", 10,
		&AntigravityQuotaGroup{Key: "gemini-argon-wtu", Windows: []*AntigravityQuotaWindow{{Window: "5h", Utilization: 96}}},
		&AntigravityQuotaGroup{Key: "3p", Windows: []*AntigravityQuotaWindow{{Window: "weekly", Utilization: 97}}})
	require.False(t, a.IsSchedulableForModel("gemini-4-argon"))
	require.False(t, a.IsSchedulableForModel("claude-alias"))
	require.True(t, a.IsSchedulableForModel("gemini-alias"))
}

func TestAntigravityQuotaProtectionDoesNotOverrideOtherLimits(t *testing.T) {
	now := time.Now().UTC()
	a := quotaProtectedAccount("observe")
	a.Extra["allow_overages"] = true
	a.Extra[modelRateLimitsKey] = map[string]any{"gemini-3-flash": map[string]any{"rate_limit_reset_at": now.Add(time.Hour).Format(time.RFC3339)}}
	observeQuotaForTest(t, a, now, "gemini-3-flash", 95)
	decision := EvaluateAntigravityQuotaProtection(context.Background(), a, "gemini-alias", now)
	require.True(t, decision.Held)
	require.False(t, decision.Blocked)
	require.True(t, a.IsSchedulableForModel("gemini-alias"), "observe preserves existing overages behavior")
	policy := a.Extra[AntigravityQuotaProtectionKey].(map[string]any)
	policy["mode"] = "enforce"
	require.False(t, a.IsSchedulableForModel("gemini-alias"), "overages cannot bypass an explicit reserve")
	policy["mode"] = "off"
	require.True(t, a.IsSchedulableForModel("gemini-alias"))
	a.Extra["allow_overages"] = false
	require.False(t, a.IsSchedulableForModel("gemini-alias"), "turning off the reserve cannot clear a 429")
	a.Schedulable = false
	require.False(t, a.IsSchedulableForModel("claude-alias"), "manual pause survives all policy decisions")
	a.Schedulable = true
	policy["mode"] = "enforce"
	a.Platform = PlatformOpenAI
	require.True(t, a.IsSchedulableForModel("claude-alias"))
}

func TestAntigravityQuotaProtectionMissingFractionsStayUnknown(t *testing.T) {
	var models antigravity.FetchAvailableModelsResponse
	require.NoError(t, json.Unmarshal([]byte(`{"models":{"gemini-3-flash":{"quotaInfo":{}},"claude-pro":{"quotaInfo":{"remainingFraction":null}},"zero":{"quotaInfo":{"remainingFraction":0}}}}`), &models))
	info := (&AntigravityQuotaFetcher{}).buildUsageInfo(&models, "", "", nil)
	require.NotContains(t, info.AntigravityQuota, "gemini-3-flash")
	require.NotContains(t, info.AntigravityQuota, "claude-pro")
	require.Equal(t, 100.0, info.AntigravityQuota["zero"].Utilization)
	var summary antigravity.QuotaSummaryResponse
	require.NoError(t, json.Unmarshal([]byte(`{"groups":[{"buckets":[{"bucketId":"gemini-5h","window":"5h"},{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0}]}]}`), &summary))
	groups := buildAntigravityQuotaGroups(&summary)
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Windows, 1)
	require.Equal(t, "weekly", groups[0].Windows[0].Window)
	require.Equal(t, 100.0, groups[0].Windows[0].Utilization)
}

func TestAntigravityQuotaProtectionPolicyValidation(t *testing.T) {
	for _, key := range []string{"reserve_percent", "resume_percent", "max_age_seconds", "mode"} {
		for _, value := range []any{-1, 0.25, "bad", nil, 5000} {
			a := quotaProtectedAccount("enforce")
			a.Extra[AntigravityQuotaProtectionKey].(map[string]any)[key] = value
			_, err := AntigravityQuotaProtectionPolicyFor(a.Extra)
			require.Error(t, err, "%s=%v", key, value)
		}
	}
	a := quotaProtectedAccount("enforce")
	a.Extra[AntigravityQuotaProtectionKey].(map[string]any)["resume_percent"] = 10
	_, err := AntigravityQuotaProtectionPolicyFor(a.Extra)
	require.Error(t, err)
}

func TestAntigravityQuotaProtectionGatewaySelectsAnotherAccount(t *testing.T) {
	protected := quotaProtectedAccount("enforce")
	other := quotaProtectedAccount("off")
	other.ID, other.Priority = 2, 2
	groupID := int64(22)
	for _, a := range []*Account{protected, other} {
		a.GroupIDs = []int64{groupID}
		a.AccountGroups = []AccountGroup{{AccountID: a.ID, GroupID: groupID}}
	}
	observeQuotaForTest(t, protected, time.Now().UTC(), "gemini-3-flash", 95)
	cache := &snapshotHydrationCache{snapshot: []*Account{protected, other}, accounts: map[int64]*Account{1: protected, 2: other}}
	svc := &GatewayService{
		schedulerSnapshot:  NewSchedulerSnapshotService(cache, nil, nil, nil, nil),
		groupRepo:          &mockGroupRepoForGateway{groups: map[int64]*Group{groupID: {ID: groupID, Platform: PlatformGemini, Status: StatusActive, Hydrated: true}}},
		concurrencyService: NewConcurrencyService(&mockConcurrencyCache{}),
		cfg:                &config.Config{Gateway: config.GatewayConfig{Scheduling: config.GatewaySchedulingConfig{LoadBatchEnabled: true, StickySessionMaxWaiting: 3, StickySessionWaitTimeout: time.Second, FallbackWaitTimeout: time.Second, FallbackMaxWaiting: 10}}},
	}
	result, err := svc.SelectAccountWithLoadAwareness(context.Background(), &groupID, "", "gemini-3-flash-preview", nil, "", 0)
	require.NoError(t, err)
	require.NotNil(t, result.Account)
	require.EqualValues(t, 2, result.Account.ID)
	if result.ReleaseFunc != nil {
		result.ReleaseFunc()
	}
}
