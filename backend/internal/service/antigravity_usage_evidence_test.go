//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

type antigravityEvidenceTestRepo struct {
	openAIRecordUsageLogRepoStub
	observations []AntigravityUsageEvidence
	evidenceErr  error
}

func (r *antigravityEvidenceTestRepo) RecordAntigravityUsageEvidence(ctx context.Context, e AntigravityUsageEvidence) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.observations = append(r.observations, e)
	return r.evidenceErr
}

func antigravityEvidenceInput(state AntigravityUsageState) *RecordUsageInput {
	return &RecordUsageInput{
		Result: &ForwardResult{
			AntigravityUsageState: state,
			RequestID:             "provider-id",
			Model:                 "claude-sonnet-4",
			UpstreamModel:         "claude-sonnet-4",
			Stream:                true,
		},
		APIKey:             &APIKey{ID: 11},
		Account:            &Account{ID: 12, Platform: PlatformAntigravity, Type: AccountTypeOAuth},
		User:               &User{ID: 13},
		ChannelUsageFields: ChannelUsageFields{OriginalModel: "public-sonnet"},
	}
}

func TestAntigravityUsageEvidenceMissingSkipsAllPricingAndCharges(t *testing.T) {
	for _, mode := range []string{config.RunModeStandard, config.RunModeSimple} {
		t.Run(mode, func(t *testing.T) {
			logs := &antigravityEvidenceTestRepo{}
			charges := &openAIRecordUsageBillingRepoStub{}
			gateway := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, charges, nil, nil)
			gateway.cfg.RunMode = mode
			gateway.billingService = nil // The pending path must not attempt even a per-request pricing lookup.
			input := antigravityEvidenceInput(AntigravityUsagePending)
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxkey.ClientRequestID, "logical-id"))
			cancel()
			require.NoError(t, gateway.RecordUsage(ctx, input))
			require.Equal(t, []AntigravityUsageEvidence{{
				RequestID: "client:logical-id", APIKeyID: 11, AccountID: 12, UserID: 13,
				State: AntigravityUsagePending, RequestedModel: "public-sonnet", UpstreamModel: "claude-sonnet-4", Stream: true,
			}}, logs.observations)
			require.Zero(t, charges.calls)
			require.Zero(t, logs.calls)
			_, scheduled := gateway.deferredService.lastUsedUpdates.Load(input.Account.ID)
			require.True(t, scheduled)
		})
	}
}

func TestAntigravityUsageEvidencePartialUsesTheLedgerRequestIDAndObservedCost(t *testing.T) {
	logs := &antigravityEvidenceTestRepo{}
	charges := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	gateway := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, charges, nil, nil)
	input := antigravityEvidenceInput(AntigravityUsagePartial)
	input.Result.RequestID = ""
	input.Result.Usage = ClaudeUsage{InputTokens: 100, OutputTokens: 5, CacheReadInputTokens: 30}
	require.NoError(t, gateway.RecordUsage(context.Background(), input))
	require.Len(t, logs.observations, 1)
	require.Equal(t, AntigravityUsagePartial, logs.observations[0].State)
	require.NotEmpty(t, logs.observations[0].RequestID)
	require.Equal(t, 1, charges.calls)
	require.Equal(t, 1, logs.calls)
	require.Equal(t, charges.lastCmd.RequestID, logs.observations[0].RequestID)
	require.Equal(t, charges.lastCmd.RequestID, logs.lastLog.RequestID)
	require.Equal(t, 100, charges.lastCmd.InputTokens)
	require.Equal(t, 5, charges.lastCmd.OutputTokens)
	require.Equal(t, 30, charges.lastCmd.CacheReadTokens)
	require.InDelta(t, (100*3e-6+5*15e-6+30*0.3e-6)*1.1, charges.lastCmd.BalanceCost, 1e-12)
}

func TestAntigravityUsageEvidenceStorageFailureIsVisibleWithoutInventingCharges(t *testing.T) {
	for _, state := range []AntigravityUsageState{AntigravityUsagePending, AntigravityUsagePartial} {
		t.Run(string(state), func(t *testing.T) {
			logs := &antigravityEvidenceTestRepo{evidenceErr: errors.New("driver synthetic-private-canary")}
			charges := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			gateway := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, charges, nil, nil)
			input := antigravityEvidenceInput(state)
			if state == AntigravityUsagePartial {
				input.Result.Usage.InputTokens = 20
			}
			err := gateway.RecordUsage(context.Background(), input)
			require.ErrorIs(t, err, ErrAntigravityUsageEvidenceUnavailable)
			require.NotContains(t, err.Error(), "synthetic-private-canary")
			if state == AntigravityUsagePending {
				require.Zero(t, logs.calls)
				require.Zero(t, charges.calls)
			} else {
				require.Equal(t, 1, logs.calls)
				require.Equal(t, 1, charges.calls)
				require.Positive(t, charges.lastCmd.BalanceCost)
			}
		})
	}
}

func TestAntigravityUsageEvidencePreservesActualZeroLegacyAndCountBilling(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*RecordUsageInput)
	}{
		{"explicit_zero", func(input *RecordUsageInput) { input.Result.AntigravityUsageState = AntigravityUsageActual }},
		{"legacy", func(input *RecordUsageInput) { input.Result.AntigravityUsageState = "" }},
		{"other_platform", func(input *RecordUsageInput) { input.Account.Platform = PlatformAnthropic }},
		{"upstream_account", func(input *RecordUsageInput) { input.Account.Type = AccountTypeUpstream }},
		{"image", func(input *RecordUsageInput) {
			price := 0.19
			input.Result.ImageCount, input.Result.ImageEndpoint = 1, true
			input.APIKey.Group = &Group{ID: 8, RateMultiplier: 1, ImagePrice2K: &price}
			input.APIKey.GroupID = &input.APIKey.Group.ID
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs := &antigravityEvidenceTestRepo{}
			charges := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			gateway := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, charges, nil, nil)
			input := antigravityEvidenceInput(AntigravityUsagePending)
			test.edit(input)
			require.NoError(t, gateway.RecordUsage(context.Background(), input))
			require.Empty(t, logs.observations)
			require.Equal(t, 1, logs.calls)
			require.Equal(t, 1, charges.calls)
			if test.name == "image" {
				require.InDelta(t, 0.19, charges.lastCmd.BalanceCost, 1e-12)
			} else {
				require.Zero(t, charges.lastCmd.BalanceCost)
			}
		})
	}
}
