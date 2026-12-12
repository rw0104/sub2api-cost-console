//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type antigravityVerificationFakeClient struct {
	grant       *AntigravityManagerVerificationTokenGrant
	identity    *AntigravityManagerVerificationIdentity
	project     *AntigravityManagerVerificationProject
	quota       *AntigravityManagerVerificationQuota
	refreshErr  error
	identityErr error
	projectErr  error
	quotaErr    error
	onRefresh   func(context.Context)
	onIdentity  func(context.Context)
	calls       []string
	tokens      []string
}

func (f *antigravityVerificationFakeClient) Refresh(ctx context.Context, token string) (*AntigravityManagerVerificationTokenGrant, error) {
	f.calls = append(f.calls, "refresh")
	f.tokens = append(f.tokens, token)
	if f.onRefresh != nil {
		f.onRefresh(ctx)
	}
	return f.grant, f.refreshErr
}

func (f *antigravityVerificationFakeClient) Identity(ctx context.Context, token string) (*AntigravityManagerVerificationIdentity, error) {
	f.calls = append(f.calls, "identity")
	f.tokens = append(f.tokens, token)
	if f.onIdentity != nil {
		f.onIdentity(ctx)
	}
	return f.identity, f.identityErr
}

func (f *antigravityVerificationFakeClient) Project(_ context.Context, token string) (*AntigravityManagerVerificationProject, error) {
	f.calls = append(f.calls, "project")
	f.tokens = append(f.tokens, token)
	return f.project, f.projectErr
}

func (f *antigravityVerificationFakeClient) Quota(_ context.Context, token string, _ AntigravityManagerVerificationProject) (*AntigravityManagerVerificationQuota, error) {
	f.calls = append(f.calls, "quota")
	f.tokens = append(f.tokens, token)
	return f.quota, f.quotaErr
}

func antigravityVerificationFixture() (*antigravityVerificationFakeClient, AntigravityManagerVerificationInput) {
	verified, remaining := true, 0.8
	fake := &antigravityVerificationFakeClient{
		grant:    &AntigravityManagerVerificationTokenGrant{AccessToken: "SYNTHETIC_ACCESS_NEW", RefreshToken: "SYNTHETIC_REFRESH_ROTATED", TokenType: "Bearer", ExpiresIn: 3600},
		identity: &AntigravityManagerVerificationIdentity{Subject: "synthetic-google-subject", Email: "owner@example.invalid", VerifiedEmail: &verified},
		project:  &AntigravityManagerVerificationProject{ProjectID: "synthetic-project", RawTier: "g1-pro-tier", PlanType: "Pro"},
		quota:    &AntigravityManagerVerificationQuota{Endpoint: "https://daily-cloudcode-pa.googleapis.com", Models: map[string]AntigravityManagerVerificationModelQuota{"synthetic-model": {RemainingFraction: &remaining, ResetTime: "2027-01-01T00:00:00Z"}}},
	}
	return fake, AntigravityManagerVerificationInput{RefreshToken: "SYNTHETIC_REFRESH_OLD", ExpectedEmail: "owner@example.invalid"}
}

func TestAntigravityManagerVerificationPersistsRotationBeforeIdentity(t *testing.T) {
	fake, input := antigravityVerificationFixture()
	verifier := NewAntigravityManagerVerifier(fake)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	verifier.now = func() time.Time { return now }
	var saved AntigravityManagerVerificationTokenGrant
	result, err := verifier.Verify(context.Background(), input, func(ctx context.Context, grant AntigravityManagerVerificationTokenGrant) error {
		fake.calls = append(fake.calls, "persist")
		require.NoError(t, ctx.Err())
		deadline, exists := ctx.Deadline()
		require.True(t, exists)
		require.LessOrEqual(t, time.Until(deadline), 5*time.Second)
		saved = grant
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"refresh", "persist", "identity", "project", "quota"}, fake.calls)
	require.Equal(t, "SYNTHETIC_REFRESH_ROTATED", saved.RefreshToken)
	require.Equal(t, now.Unix()+3600, saved.ExpiresAt)
	require.Equal(t, "verified_ready", result.State)
	require.Equal(t, "synthetic-google-subject", result.Identity.Subject)
	require.Equal(t, now, result.Quota.ObservedAt)
	require.Equal(t, []string{input.RefreshToken, saved.AccessToken, saved.AccessToken, saved.AccessToken}, fake.tokens)
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	for _, private := range []string{saved.AccessToken, saved.RefreshToken, result.Identity.Subject, result.Project.ProjectID, result.Quota.Endpoint} {
		require.NotContains(t, string(encoded), private)
	}
	encoded, err = json.Marshal(saved)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(encoded))
	require.NotContains(t, fmt.Sprint(saved), "SYNTHETIC")
}

func TestAntigravityManagerVerificationMissingRotationKeepsOriginal(t *testing.T) {
	fake, input := antigravityVerificationFixture()
	fake.grant.RefreshToken = ""
	_, err := NewAntigravityManagerVerifier(fake).Verify(context.Background(), input, func(_ context.Context, grant AntigravityManagerVerificationTokenGrant) error {
		require.Equal(t, input.RefreshToken, grant.RefreshToken)
		return nil
	})
	require.NoError(t, err)
	require.Empty(t, fake.grant.RefreshToken, "verification must not mutate the client's shared result")
}

func TestAntigravityManagerVerificationPersistenceFailureStopsAllLaterRequests(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		reason string
	}{
		{"changed", ErrAntigravityManagerVerificationAccountChanged, "account_changed"},
		{"database", errors.New("SYNTHETIC_RAW_DB_SECRET"), "persistence_failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, input := antigravityVerificationFixture()
			result, err := NewAntigravityManagerVerifier(fake).Verify(context.Background(), input, func(context.Context, AntigravityManagerVerificationTokenGrant) error { return test.err })
			require.Error(t, err)
			require.Equal(t, test.reason, result.Reason)
			require.Equal(t, []string{"refresh"}, fake.calls)
			require.NotContains(t, err.Error(), "SYNTHETIC_RAW_DB_SECRET")
		})
	}
}

func TestAntigravityManagerVerificationUserInfoFailureKeepsSavedRotation(t *testing.T) {
	fake, input := antigravityVerificationFixture()
	fake.identityErr = errors.New("raw-body-with-SYNTHETIC_ACCESS_NEW")
	var saved AntigravityManagerVerificationTokenGrant
	result, err := NewAntigravityManagerVerifier(fake).Verify(context.Background(), input, func(_ context.Context, grant AntigravityManagerVerificationTokenGrant) error {
		saved = grant
		return nil
	})
	require.Error(t, err)
	require.Equal(t, "verification_failed", result.State)
	require.Equal(t, "SYNTHETIC_REFRESH_ROTATED", saved.RefreshToken)
	require.Equal(t, []string{"refresh", "identity"}, fake.calls)
	require.NotContains(t, err.Error(), "SYNTHETIC_ACCESS_NEW")
}

func TestAntigravityManagerVerificationCancellationPreservesOnlyCompletedRotation(t *testing.T) {
	t.Run("before_refresh", func(t *testing.T) {
		fake, input := antigravityVerificationFixture()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := NewAntigravityManagerVerifier(fake).Verify(ctx, input, func(context.Context, AntigravityManagerVerificationTokenGrant) error {
			t.Fatal("unexpected persistence")
			return nil
		})
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, fake.calls)
	})
	t.Run("after_refresh", func(t *testing.T) {
		fake, input := antigravityVerificationFixture()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake.onRefresh = func(context.Context) { cancel() }
		saved := false
		result, err := NewAntigravityManagerVerifier(fake).Verify(ctx, input, func(cleanup context.Context, _ AntigravityManagerVerificationTokenGrant) error {
			require.NoError(t, cleanup.Err())
			saved = true
			return nil
		})
		require.True(t, saved)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, "cancelled", result.State)
		require.Equal(t, []string{"refresh"}, fake.calls)
	})
	t.Run("after_identity", func(t *testing.T) {
		fake, input := antigravityVerificationFixture()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake.onIdentity = func(context.Context) { cancel() }
		result, err := NewAntigravityManagerVerifier(fake).Verify(ctx, input, func(context.Context, AntigravityManagerVerificationTokenGrant) error { return nil })
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, "cancelled", result.State)
		require.Nil(t, result.Identity)
		require.Equal(t, []string{"refresh", "identity"}, fake.calls)
	})
}

func TestAntigravityManagerVerificationRequiresExplicitIdentityProjectAndCapacity(t *testing.T) {
	for _, test := range []struct {
		name  string
		alter func(*antigravityVerificationFakeClient)
		state string
	}{
		{"missing_subject", func(f *antigravityVerificationFakeClient) { f.identity.Subject = "" }, "identity_incomplete"},
		{"missing_verified_flag", func(f *antigravityVerificationFakeClient) { f.identity.VerifiedEmail = nil }, "identity_incomplete"},
		{"unverified_email", func(f *antigravityVerificationFakeClient) { value := false; f.identity.VerifiedEmail = &value }, "identity_incomplete"},
		{"wrong_email", func(f *antigravityVerificationFakeClient) { f.identity.Email = "different@example.invalid" }, "identity_conflict"},
		{"missing_project", func(f *antigravityVerificationFakeClient) { f.project.ProjectID = "" }, "project_required"},
		{"nil_quota", func(f *antigravityVerificationFakeClient) { f.quota = nil }, "verified_quota_unknown"},
		{"empty_models", func(f *antigravityVerificationFakeClient) { f.quota.Models = nil }, "verified_quota_unknown"},
		{"unknown_fraction", func(f *antigravityVerificationFakeClient) {
			f.quota.Models["synthetic-model"] = AntigravityManagerVerificationModelQuota{}
		}, "verified_quota_unknown"},
		{"zero_fraction", func(f *antigravityVerificationFakeClient) {
			zero := 0.0
			f.quota.Models["synthetic-model"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &zero}
		}, "verified_no_capacity"},
		{"negative_fraction", func(f *antigravityVerificationFakeClient) {
			value := -1.0
			f.quota.Models["synthetic-model"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &value}
		}, "verified_quota_unknown"},
		{"excess_fraction", func(f *antigravityVerificationFakeClient) {
			value := 1.1
			f.quota.Models["synthetic-model"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &value}
		}, "verified_quota_unknown"},
		{"nan_fraction", func(f *antigravityVerificationFakeClient) {
			value := math.NaN()
			f.quota.Models["synthetic-model"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &value}
		}, "verified_quota_unknown"},
		{"inf_fraction", func(f *antigravityVerificationFakeClient) {
			value := math.Inf(1)
			f.quota.Models["synthetic-model"] = AntigravityManagerVerificationModelQuota{RemainingFraction: &value}
		}, "verified_quota_unknown"},
		{"zero_and_unknown", func(f *antigravityVerificationFakeClient) {
			value := 0.0
			f.quota.Models = map[string]AntigravityManagerVerificationModelQuota{"zero": {RemainingFraction: &value}, "unknown": {}}
		}, "verified_quota_unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, input := antigravityVerificationFixture()
			test.alter(fake)
			result, err := NewAntigravityManagerVerifier(fake).Verify(context.Background(), input, func(context.Context, AntigravityManagerVerificationTokenGrant) error { return nil })
			require.NoError(t, err)
			require.Equal(t, test.state, result.State)
		})
	}
}

func TestAntigravityManagerVerificationFixedFailuresAndBoundedBudget(t *testing.T) {
	fake, input := antigravityVerificationFixture()
	fake.onRefresh = func(ctx context.Context) {
		deadline, exists := ctx.Deadline()
		require.True(t, exists)
		require.LessOrEqual(t, time.Until(deadline), time.Minute)
	}
	fake.refreshErr = &AntigravityManagerVerificationError{Stage: "untrusted-body", Reason: "credential_invalid", StatusCode: 400}
	result, err := NewAntigravityManagerVerifier(fake).Verify(context.Background(), input, func(context.Context, AntigravityManagerVerificationTokenGrant) error {
		t.Fatal("must not persist failed refresh")
		return nil
	})
	require.Error(t, err)
	require.Equal(t, "credential_invalid", result.State)
	require.NotContains(t, err.Error(), "untrusted-body")
	fake, input = antigravityVerificationFixture()
	fake.quotaErr = &AntigravityManagerVerificationError{Reason: "forbidden", StatusCode: 403}
	result, err = NewAntigravityManagerVerifier(fake).Verify(context.Background(), input, func(context.Context, AntigravityManagerVerificationTokenGrant) error { return nil })
	require.Error(t, err)
	require.Equal(t, "verified_quota_unknown", result.State)
	require.NotNil(t, result.Identity)
	before := len(fake.calls)
	_, err = NewAntigravityManagerVerifier(fake).Verify(context.Background(), input, nil)
	require.Error(t, err)
	require.Len(t, fake.calls, before)
}

func TestAntigravityManagerVerificationDoesNotIssueReadyAfterGrantExpiry(t *testing.T) {
	fake, input := antigravityVerificationFixture()
	fake.grant.ExpiresIn = 1
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	verifier := NewAntigravityManagerVerifier(fake)
	verifier.now = func() time.Time { return now }
	result, err := verifier.Verify(context.Background(), input, func(context.Context, AntigravityManagerVerificationTokenGrant) error {
		now = now.Add(2 * time.Second)
		return nil
	})
	require.Error(t, err)
	require.NotEqual(t, "verified_ready", result.State)
	require.Equal(t, "credential_expired", result.Reason)
}
