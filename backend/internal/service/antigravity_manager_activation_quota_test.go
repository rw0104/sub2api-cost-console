//go:build unit

package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func managerActivationQuotaFixture(now time.Time, mode string, remaining float64) (*Account, *managerVerificationRecord, *AntigravityManagerVerificationQuota) {
	a, r := managerLifecycleUnitAccount(now), managerLifecycleUnitRecord(now)
	a.Extra = map[string]any{AntigravityQuotaProtectionKey: map[string]any{
		"mode": mode, "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 180,
	}}
	q := &AntigravityManagerVerificationQuota{ObservedAt: now, Models: map[string]AntigravityManagerVerificationModelQuota{
		"models/upstream-model": {RemainingFraction: &remaining},
	}}
	return a, r, q
}

func TestAntigravityManagerLifecycleActivationQuotaFirstSample(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		mode      string
		remaining float64
		allow     bool
		reason    string
	}{
		{"enforce", .05, false, "quota_reserve"},
		{"enforce", .10, false, "quota_reserve"},
		{"enforce", .11, true, ""},
		{"observe", .05, true, "quota_reserve_observed"},
		{"off", .05, true, ""},
		{"observe", 0, false, "no_eligible_model"},
	} {
		t.Run(tc.mode+"_"+tc.reason, func(t *testing.T) {
			a, r, quota := managerActivationQuotaFixture(now, tc.mode, tc.remaining)
			a.Extra["allow_overages"] = true
			var err error
			r.QuotaJSON, err = json.Marshal(quota)
			require.NoError(t, err)
			view := managerVerificationView(a, r, "admin:1", now)
			require.Equal(t, tc.allow, view.CanActivate)
			require.Equal(t, tc.reason, view.Reason)
			require.Equal(t, tc.allow, managerVerificationModelCapacity(a, quota, now))
			reason, snapshot := managerVerificationActivation(a, r, "admin:1", quota, now)
			require.Equal(t, tc.reason, reason)
			require.NotContains(t, a.Extra, AntigravityQuotaSnapshotKey, "preview cannot edit the stored account")
			require.False(t, a.Schedulable)
			if tc.mode == "off" {
				require.Nil(t, snapshot)
			} else if tc.allow {
				require.Equal(t, now.Format(time.RFC3339Nano), snapshot["observed_at"])
				a.Extra[AntigravityQuotaSnapshotKey] = snapshot
				decision := EvaluateAntigravityResolvedQuotaProtection(a, "upstream-model", now)
				require.Equal(t, tc.mode == "observe", decision.Held)
				require.False(t, decision.Blocked)
			}
		})
	}
}

func TestAntigravityManagerLifecycleActivationQuotaExpiryAndHysteresis(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name      string
		remaining float64
		age       time.Duration
		reset     time.Duration
		reason    string
	}{
		{"held_below_recovery", .15, time.Minute, time.Hour, "quota_reserve"},
		{"at_recovery", .20, time.Minute, time.Hour, ""},
		{"expired_latch", .15, 3 * time.Minute, time.Hour, ""},
		{"reset_latch", .15, time.Minute, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, r, q := managerActivationQuotaFixture(now, "enforce", tc.remaining)
			observed := now.Add(-tc.age)
			prior, err := BuildAntigravityQuotaSnapshot(a.Extra, &UsageInfo{UpdatedAt: &observed, AntigravityQuota: map[string]*AntigravityModelQuota{
				"upstream-model": {Utilization: 99, ResetTime: now.Add(tc.reset).Format(time.RFC3339Nano)},
			}})
			require.NoError(t, err)
			a.Extra[AntigravityQuotaSnapshotKey] = prior
			require.Equal(t, tc.reason, managerVerificationActivationReason(a, r, "admin:1", q, now))
		})
	}
	a, r, q := managerActivationQuotaFixture(now, "enforce", .9)
	require.Equal(t, "verification_expired", managerVerificationActivationReason(a, r, "admin:1", q, now.Add(3*time.Minute)))
	require.Empty(t, managerVerificationActivationReason(a, r, "admin:1", q, now.Add(3*time.Minute-time.Nanosecond)))
	model := q.Models["models/upstream-model"]
	model.ResetTime = now.Format(time.RFC3339Nano)
	q.Models["models/upstream-model"] = model
	require.Equal(t, "no_eligible_model", managerVerificationActivationReason(a, r, "admin:1", q, now))
}

func TestAntigravityManagerLifecycleActivationQuotaPhysicalModelAndGroupClock(t *testing.T) {
	now := time.Now().UTC()
	a, r, q := managerActivationQuotaFixture(now, "enforce", .05)
	a.Credentials["model_mapping"] = map[string]any{
		"client-model": "upstream-model", "upstream-model": "claude-pro", "shared": "gemini-3-flash", "other": "claude-pro",
	}
	high := .8
	q.Models["claude-pro"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &high}
	q.Models["gemini-3-flash"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &high}
	priorAt := now.Add(-170 * time.Second)
	reset := now.Add(time.Hour)
	observeQuotaForTest(t, a, priorAt, "another", 98, &AntigravityQuotaGroup{Key: "gemini",
		Windows: []*AntigravityQuotaWindow{{Window: "weekly", Utilization: 99, ResetsAt: &reset}}})
	require.Equal(t, "quota_reserve", managerVerificationActivationReason(a, r, "admin:1", q, now), "no second alias lookup")
	a.Groups[0].ModelAllowlist.Models = []string{"shared"}
	require.Equal(t, "quota_reserve", managerVerificationActivationReason(a, r, "admin:1", q, now))
	a.Groups[0].ModelAllowlist.Models = []string{"client-model", "shared", "other"}
	reason, snapshot := managerVerificationActivation(a, r, "admin:1", q, now)
	require.Empty(t, reason)
	a.Extra[AntigravityQuotaSnapshotKey] = snapshot
	group := quotaProtectionMap(quotaProtectionMap(snapshot["groups"])["gemini"])
	require.Equal(t, priorAt.Format(time.RFC3339Nano), quotaProtectionMap(group["weekly"])["observed_at"])
	for _, model := range []string{"gemini-3-flash", "another"} {
		require.True(t, EvaluateAntigravityResolvedQuotaProtection(a, model, now).Blocked)
		require.False(t, EvaluateAntigravityResolvedQuotaProtection(a, model, now.Add(10*time.Second)).Blocked,
			"a model-only verification cannot renew a different sample")
	}
	require.True(t, EvaluateAntigravityResolvedQuotaProtection(a, "upstream-model", now.Add(10*time.Second)).Blocked)
	require.False(t, EvaluateAntigravityResolvedQuotaProtection(a, "claude-pro", now).Blocked)
}

func TestAntigravityManagerLifecycleActivationQuotaNewerRefresh(t *testing.T) {
	now := time.Now().UTC()
	a, r, q := managerActivationQuotaFixture(now.Add(-time.Minute), "enforce", .95)
	low := .03
	q.Models["other-model"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &low}
	observeQuotaForTest(t, a, now, "upstream-model", 99)
	reason, snapshot := managerVerificationActivation(a, r, "admin:1", q, now)
	require.Equal(t, "quota_reserve", reason)
	a.Extra[AntigravityQuotaSnapshotKey] = snapshot
	require.Equal(t, now.Format(time.RFC3339Nano), snapshot["observed_at"])
	require.True(t, EvaluateAntigravityResolvedQuotaProtection(a, "other-model", now).Blocked)
	require.False(t, EvaluateAntigravityResolvedQuotaProtection(a, "other-model", now.Add(2*time.Minute)).Blocked)
	require.True(t, EvaluateAntigravityResolvedQuotaProtection(a, "upstream-model", now.Add(2*time.Minute)).Blocked)
}
