//go:build unit

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func managerLifecycleUnitAccount(now time.Time) *Account {
	return &Account{ID: 1, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Status: "inactive", Schedulable: false,
		Credentials: map[string]any{"expires_at": now.Add(time.Hour).Format(time.RFC3339), "model_mapping": map[string]any{"client-model": "upstream-model"}},
		GroupIDs:    []int64{7}, Groups: []*Group{{ID: 7, Platform: PlatformAntigravity, Status: StatusActive, ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"client-model"}}}}}
}

func managerLifecycleUnitRecord(now time.Time) *managerVerificationRecord {
	return &managerVerificationRecord{State: "verified_ready", VerificationID: "verification", VerifiedBy: "admin:1", Subject: "private-subject", ProjectID: "private-project",
		AuthEpoch: 2, ControlRevision: 3, VerifiedAuthEpoch: sql.NullInt64{Int64: 2, Valid: true}, VerifiedControlRevision: sql.NullInt64{Int64: 3, Valid: true},
		VerifiedAt: sql.NullTime{Time: now, Valid: true}, QuotaObservedAt: sql.NullTime{Time: now, Valid: true},
		CredentialsFingerprint: "private-credential-fingerprint", CurrentCredentialsFingerprint: "private-credential-fingerprint", ProxyFingerprint: "direct", CurrentProxyFingerprint: "direct"}
}

func TestAntigravityManagerLifecycleActivationUsesMappedAllowedCapacity(t *testing.T) {
	now := time.Now().UTC()
	remaining := 0.6
	quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {RemainingFraction: &remaining}}, ObservedAt: now}
	a, r := managerLifecycleUnitAccount(now), managerLifecycleUnitRecord(now)
	require.Empty(t, managerVerificationActivationReason(a, r, "admin:1", quota, now))
	a.Groups[0].ModelAllowlist.Models = []string{"different-client"}
	require.Equal(t, "no_eligible_model", managerVerificationActivationReason(a, r, "admin:1", quota, now))
	a.Groups[0].ModelAllowlist.Models = []string{"client-model"}
	a.Groups[0].RequirePrivacySet = true
	require.Equal(t, "no_eligible_model", managerVerificationActivationReason(a, r, "admin:1", quota, now), "verification must not silently set privacy")
	a.Groups[0].RequirePrivacySet = false
	a.Groups[0].Status = "inactive"
	require.Equal(t, "no_eligible_model", managerVerificationActivationReason(a, r, "admin:1", quota, now))
	a.Groups = nil
	a.GroupIDs = nil
	require.Equal(t, "group_required", managerVerificationActivationReason(a, r, "admin:1", quota, now))
}

func TestAntigravityManagerLifecycleActivationRejectsStaleOrForeignProof(t *testing.T) {
	now := time.Now().UTC()
	remaining := 0.5
	quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {RemainingFraction: &remaining}}, ObservedAt: now}
	for _, tc := range []struct {
		name, reason string
		change       func(*Account, *managerVerificationRecord)
	}{
		{"foreign_actor", "verification_actor_mismatch", func(_ *Account, r *managerVerificationRecord) { r.VerifiedBy = "admin:2" }},
		{"credential_changed", "account_changed", func(_ *Account, r *managerVerificationRecord) { r.CurrentCredentialsFingerprint = "different" }},
		{"proxy_changed", "account_changed", func(_ *Account, r *managerVerificationRecord) { r.CurrentProxyFingerprint = "different" }},
		{"control_changed", "account_changed", func(_ *Account, r *managerVerificationRecord) { r.ControlRevision++ }},
		{"epoch_changed", "account_changed", func(_ *Account, r *managerVerificationRecord) { r.AuthEpoch++ }},
		{"quota_stale", "verification_expired", func(_ *Account, r *managerVerificationRecord) { r.QuotaObservedAt.Time = now.Add(-6 * time.Minute) }},
		{"token_expired", "credential_expired", func(a *Account, _ *managerVerificationRecord) {
			a.Credentials["expires_at"] = now.Add(-time.Minute).Format(time.RFC3339)
		}},
		{"missing_epoch", "verification_required", func(_ *Account, r *managerVerificationRecord) { r.VerifiedAuthEpoch.Valid = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, r := managerLifecycleUnitAccount(now), managerLifecycleUnitRecord(now)
			tc.change(a, r)
			require.Equal(t, tc.reason, managerVerificationActivationReason(a, r, "admin:1", quota, now))
		})
	}
}

func TestAntigravityManagerLifecycleQuotaCannotInventCapacity(t *testing.T) {
	for _, remaining := range []float64{0, -1, 1.1, math.NaN(), math.Inf(1)} {
		quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {RemainingFraction: &remaining}}}
		require.False(t, managerVerificationModelCapacity(managerLifecycleUnitAccount(time.Now()), quota, time.Now()))
	}
	require.False(t, managerVerificationModelCapacity(managerLifecycleUnitAccount(time.Now()), &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {}}}, time.Now()))
}

func TestAntigravityManagerLifecycleWildcardMappingHasConcreteWitness(t *testing.T) {
	for _, tc := range []struct {
		mapping, allowed string
		matches          bool
	}{
		{"alias-*", "alias-prod-*", true}, {"alias-*-x", "alias-prod-*", true}, {"alpha-*", "beta-*", false}, {"*", "*", true}, {"model", "MODEL", true},
	} {
		witness, ok := managerVerificationModelWitness(tc.mapping, tc.allowed)
		require.Equal(t, tc.matches, ok)
		if ok {
			require.NotEmpty(t, witness)
			require.NotContains(t, witness, "*")
			require.True(t, groupAllowlistPatternMatches(tc.mapping, witness))
			require.True(t, groupAllowlistPatternMatches(tc.allowed, witness))
		}
	}
	a := managerLifecycleUnitAccount(time.Now())
	a.Credentials["model_mapping"] = map[string]any{"alias-*": "upstream-model"}
	a.Groups[0].ModelAllowlist.Models = []string{"alias-prod-*"}
	remaining := 0.5
	quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {RemainingFraction: &remaining}}}
	require.True(t, managerVerificationModelCapacity(a, quota, time.Now()))
}

func TestAntigravityManagerLifecycleViewAndPermissionBoundary(t *testing.T) {
	now := time.Now().UTC()
	a, r := managerLifecycleUnitAccount(now), managerLifecycleUnitRecord(now)
	r.State = "verification_in_progress"
	r.LeaseUntil = sql.NullTime{Time: now.Add(-time.Second), Valid: true}
	v := managerVerificationView(a, r, "admin:1", now)
	require.Equal(t, "verification_failed", v.State)
	require.Equal(t, "verification_lease_expired", v.Reason)
	require.False(t, v.CanActivate)
	encoded, err := json.Marshal(v)
	require.NoError(t, err)
	for _, secret := range []string{"private-subject", "private-project", "private-credential-fingerprint"} {
		require.NotContains(t, string(encoded), secret)
	}
	ctx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{KeyID: "restricted"})
	require.Equal(t, http.StatusForbidden, infraerrors.Code(managerVerificationActor(ctx, "admin-key:restricted", 1)))
	_, err = NewAntigravityManagerLifecycleService(nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, infraerrors.Code(err))
}

func TestAntigravityManagerLifecycleCompositeRoutesRequireReachableAntigravityTarget(t *testing.T) {
	remaining := 0.5
	quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {RemainingFraction: &remaining}}}
	for _, tc := range []struct {
		name   string
		want   bool
		change func(*Account, *[]CompositeModelRoute, *[]Account)
	}{
		{"explicit_antigravity", true, nil},
		{"different_provider", false, func(_ *Account, routes *[]CompositeModelRoute, _ *[]Account) {
			(*routes)[0].TargetPlatform = PlatformOpenAI
		}},
		{"unsupported_account_target", false, func(_ *Account, routes *[]CompositeModelRoute, _ *[]Account) {
			(*routes)[0].UpstreamModel = "unavailable-account-alias"
		}},
		{"disabled_route", false, func(_ *Account, routes *[]CompositeModelRoute, _ *[]Account) { (*routes)[0].Enabled = false }},
		{"count_tokens_only", false, func(_ *Account, routes *[]CompositeModelRoute, _ *[]Account) {
			(*routes)[0].Endpoint = CompositeRouteEndpointCountTokens
		}},
		{"not_a_group_member", false, func(a *Account, _ *[]CompositeModelRoute, _ *[]Account) { a.GroupIDs = []int64{8} }},
		{"group_model_denied", false, func(a *Account, _ *[]CompositeModelRoute, _ *[]Account) {
			a.Groups[0].ModelAllowlist.Models = []string{"denied-model"}
		}},
		{"higher_priority_route_to_other_provider", false, func(_ *Account, routes *[]CompositeModelRoute, _ *[]Account) {
			other := (*routes)[0]
			other.ID = 1
			other.TargetPlatform = PlatformOpenAI
			other.Priority = -10
			*routes = append(*routes, other)
		}},
		{"prefix_route_and_allowlist_witness", true, func(a *Account, routes *[]CompositeModelRoute, _ *[]Account) {
			(*routes)[0].PublicModel = "public-"
			(*routes)[0].MatchType = CompositeRouteMatchPrefix
			a.Groups[0].ModelAllowlist.Models = []string{"public-prod-*"}
		}},
		{"exact_account_ownership", true, func(a *Account, routes *[]CompositeModelRoute, _ *[]Account) {
			*routes = nil
			a.Groups[0].ModelAllowlist.Models = []string{"client-model"}
		}},
		{"multi_platform_account_pool", true, func(a *Account, routes *[]CompositeModelRoute, owners *[]Account) {
			*routes = nil
			a.Groups[0].ModelAllowlist.Models = []string{"client-model"}
			*owners = append(*owners, Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, GroupIDs: []int64{7}, Credentials: map[string]any{"model_mapping": map[string]any{"client-model": "gpt-5"}}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := managerLifecycleUnitAccount(time.Now())
			a.Groups[0].Platform = PlatformComposite
			a.Groups[0].ModelAllowlist.Models = []string{"public-alias"}
			routes := []CompositeModelRoute{{ID: 2, GroupID: 7, PublicModel: "public-alias", MatchType: CompositeRouteMatchExact, TargetPlatform: PlatformAntigravity, UpstreamModel: "client-model", Endpoint: CompositeRouteEndpointChatCompletions, Enabled: true}}
			prospective := *a
			prospective.Status, prospective.Schedulable = StatusActive, true
			owners := []Account{prospective}
			if tc.change != nil {
				tc.change(a, &routes, &owners)
			}
			catalog := newManagerVerificationCompositeCatalog(context.Background(), map[int64][]CompositeModelRoute{7: routes}, map[int64][]Account{7: owners})
			require.Equal(t, tc.want, managerVerificationModelCapacity(a, quota, time.Now(), catalog))
		})
	}
	// No database route snapshot is not evidence that all composite routes are
	// safe. The ordinary pure call must retain a fail-closed default.
	a := managerLifecycleUnitAccount(time.Now())
	a.Groups[0].Platform = PlatformComposite
	require.False(t, managerVerificationModelCapacity(a, quota, time.Now()))
}

func TestAntigravityManagerLifecycleCompositeMixedScheduling(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, platform, endpoint string
		want                     bool
	}{
		{"gemini_native", PlatformGemini, CompositeRouteEndpointGemini, true},
		{"gemini_messages", PlatformGemini, CompositeRouteEndpointMessages, true},
		{"gemini_responses", PlatformGemini, CompositeRouteEndpointResponses, true},
		{"gemini_chat_requires_native_account", PlatformGemini, CompositeRouteEndpointChatCompletions, false},
		{"anthropic_messages", PlatformAnthropic, CompositeRouteEndpointMessages, true},
		{"anthropic_responses", PlatformAnthropic, CompositeRouteEndpointResponses, true},
		{"anthropic_chat", PlatformAnthropic, CompositeRouteEndpointChatCompletions, true},
		{"anthropic_gemini_handler_rejects_target", PlatformAnthropic, CompositeRouteEndpointGemini, false},
		{"openai_not_mixed", PlatformOpenAI, CompositeRouteEndpointResponses, false},
		{"count_not_generation", PlatformGemini, CompositeRouteEndpointCountTokens, false},
		{"direct_antigravity_gemini_requires_gemini_model", PlatformAntigravity, CompositeRouteEndpointGemini, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := managerLifecycleUnitAccount(now)
			a.Groups[0].Platform = PlatformComposite
			a.Groups[0].ModelAllowlist.Models = []string{"public-alias"}
			a.Extra = map[string]any{"mixed_scheduling": true}
			routes := []CompositeModelRoute{{ID: 1, GroupID: 7, PublicModel: "public-alias", MatchType: CompositeRouteMatchExact,
				Endpoint: tc.endpoint, TargetPlatform: tc.platform, UpstreamModel: "client-model", Enabled: true}}
			catalog := newManagerVerificationCompositeCatalog(context.Background(), map[int64][]CompositeModelRoute{7: routes}, nil)
			remaining := 0.5
			quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {RemainingFraction: &remaining}}}
			require.Equal(t, tc.want, managerVerificationModelCapacity(a, quota, now, catalog))
			if !tc.want {
				return
			}
			a.Extra["mixed_scheduling"] = false
			require.False(t, managerVerificationModelCapacity(a, quota, now, catalog), "account must opt into mixed scheduling")
			a.Extra["mixed_scheduling"] = true
			remaining = 0
			require.False(t, managerVerificationModelCapacity(a, quota, now, catalog), "an available route still requires capacity")
			remaining = 0.5
			a.Groups[0].ModelAllowlist.Models = []string{"other-model"}
			require.False(t, managerVerificationModelCapacity(a, quota, now, catalog), "the group must permit the public model")
		})
	}
}

func TestAntigravityManagerLifecycleCompositeMixedDetector(t *testing.T) {
	now := time.Now().UTC()
	a := managerLifecycleUnitAccount(now)
	a.Groups[0].Platform = PlatformComposite
	// Only the built-in mapping falls through to the Gemini detector. A
	// user-defined wildcard is an account claim in a composite group.
	const model = "gemini-2.5-flash"
	a.Groups[0].ModelAllowlist.Models = []string{model}
	delete(a.Credentials, "model_mapping")
	a.Extra = map[string]any{"mixed_scheduling": true}
	prospective := *a
	prospective.Status, prospective.Schedulable = StatusActive, true
	routes := map[int64][]CompositeModelRoute{7: nil}
	catalog := newManagerVerificationCompositeCatalog(context.Background(), routes, map[int64][]Account{7: {prospective}})
	decision, err := catalog.resolver.Resolve(context.Background(), 7, model, CompositeRouteEndpointGemini)
	require.NoError(t, err)
	require.Equal(t, CompositeRouteSourceDetector, decision.Source)
	require.Equal(t, PlatformGemini, decision.TargetPlatform)
	remaining := 0.75
	quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{model: {RemainingFraction: &remaining}}}
	require.True(t, managerVerificationModelCapacity(a, quota, now, catalog))
	a.Extra["mixed_scheduling"] = false
	require.False(t, managerVerificationModelCapacity(a, quota, now, catalog))
	a.Extra["mixed_scheduling"] = true
	routes[7] = []CompositeModelRoute{{ID: 1, GroupID: 7, PublicModel: model, MatchType: CompositeRouteMatchExact,
		TargetPlatform: PlatformOpenAI, Endpoint: CompositeRouteEndpointAny, Enabled: true}}
	require.False(t, managerVerificationModelCapacity(a, quota, now, catalog), "an explicit route overrides the detector")
}

func TestAntigravityManagerLifecycleCompositeWildcardClaims(t *testing.T) {
	now := time.Now().UTC()
	a := managerLifecycleUnitAccount(now)
	a.Groups[0].Platform = PlatformComposite
	a.Groups[0].ModelAllowlist.Models = []string{"gemini-lab-1"}
	a.Credentials["model_mapping"] = map[string]any{"gemini-*": "upstream-model"}
	prospective := *a
	prospective.Status, prospective.Schedulable = StatusActive, true
	routes := map[int64][]CompositeModelRoute{7: nil}
	remaining := 0.75
	quota := &AntigravityManagerVerificationQuota{Models: map[string]AntigravityManagerVerificationModelQuota{"upstream-model": {RemainingFraction: &remaining}}}
	catalog := newManagerVerificationCompositeCatalog(context.Background(), routes, map[int64][]Account{7: {prospective}})
	decision, err := catalog.resolver.Resolve(context.Background(), 7, "gemini-lab-1", CompositeRouteEndpointMessages)
	require.NoError(t, err)
	require.Equal(t, CompositeRouteSourceAccount, decision.Source)
	require.Equal(t, PlatformAntigravity, decision.TargetPlatform)
	require.Equal(t, CompositeClaimWildcard, decision.RequiredClaimStrength)
	require.True(t, managerVerificationModelCapacity(a, quota, now, catalog))

	other := Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		GroupIDs: []int64{7}, Credentials: map[string]any{"model_mapping": map[string]any{"gemini-lab-1": "gpt-5"}}}
	exact := *managerLifecycleUnitAccount(now)
	exact.ID, exact.Status, exact.Schedulable = 3, StatusActive, true
	exact.Credentials["model_mapping"] = map[string]any{"gemini-lab-1": "upstream-model"}
	for _, owners := range [][]Account{{prospective, other}, {prospective, exact}, {prospective, other, exact}} {
		catalog = newManagerVerificationCompositeCatalog(context.Background(), routes, map[int64][]Account{7: owners})
		require.False(t, managerVerificationModelCapacity(a, quota, now, catalog), "an exact claim excludes this wildcard account")
	}
}
