//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIRecordUsageAccountStatsImageCount(t *testing.T) {
	const model, upstream = "gpt-image-2.5-sunburst", "gpt-5.6-luna"
	for _, tc := range []struct {
		name        string
		mode        BillingMode
		count       int
		unmeasured  bool
		imageTokens int
		wantStats   float64
	}{
		{name: "measured_zero", mode: BillingModeImage},
		{name: "two_images", mode: BillingModeImage, count: 2, wantStats: 4},
		{name: "unknown_count", mode: BillingModeImage, unmeasured: true, wantStats: 2},
		{name: "image_tokens", mode: BillingModeImage, imageTokens: 25, wantStats: 2},
		{name: "per_request", mode: BillingModePerRequest, wantStats: 2},
		{name: "video", mode: BillingModeVideo, wantStats: 2},
		{name: "tokens", mode: BillingModeToken, wantStats: 10},
	} {
		for _, turns := range []string{"single", "multiple"} {
			t.Run(tc.name+"/"+turns, func(t *testing.T) {
				groupID := int64(8951)
				logs := &openAIRecordUsageLogRepoStub{inserted: true}
				svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, &openAIRecordUsageBillingRepoStub{},
					&openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
				svc.resolver = newOpenAIImageChannelPricingResolverForTest(t, groupID, model, 3)
				svc.channelService = svc.resolver.channelService
				cache, ok := svc.channelService.cache.Load().(*channelCache)
				require.True(t, ok)
				channel := cache.channelByGroupID[groupID]
				channel.ApplyPricingToAccountStats = true
				channel.AccountStatsPricingRules = []AccountStatsPricingRule{{
					GroupIDs: []int64{groupID},
					Pricing: []ChannelModelPricing{{
						Models: []string{upstream}, BillingMode: tc.mode,
						PerRequestPrice: f64p(2), InputPrice: f64p(0.01),
					}},
				}}
				result := &OpenAIForwardResult{
					RequestID: t.Name(), Model: model, UpstreamModel: upstream,
					ImageCount: tc.count, ImageCountUnmeasured: tc.unmeasured,
					Usage: OpenAIUsage{InputTokens: 1000, OutputTokens: 500, ImageOutputTokens: tc.imageTokens},
				}
				if tc.count > 0 {
					result.ImageSize = "4K"
				}
				if turns == "multiple" {
					result.TurnUsages = []OpenAIUsage{
						{InputTokens: 600, OutputTokens: 300, ImageOutputTokens: tc.imageTokens},
						{InputTokens: 400, OutputTokens: 200},
					}
				}
				err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
					Result: result, OriginalModel: model, BillingModelSource: BillingModelSourceRequested,
					APIKey: &APIKey{ID: 100, GroupID: &groupID, Group: &Group{
						ID: groupID, Hydrated: true, RateMultiplier: 1, ImagePrice4K: f64p(3),
					}},
					User: &User{ID: 200}, Account: &Account{ID: 300, Platform: PlatformOpenAI, Type: AccountTypeOAuth},
				})
				require.NoError(t, err)
				require.NotNil(t, logs.lastLog)
				require.NotNil(t, logs.lastLog.AccountStatsCost, "explicit zero must not fall through to the customer price")
				require.InDelta(t, tc.wantStats, *logs.lastLog.AccountStatsCost, 1e-12)
				if tc.count == 0 && !tc.unmeasured && tc.imageTokens == 0 {
					require.Zero(t, logs.lastLog.TotalCost)
				}
			})
		}
	}
}

func TestOpenAIAccountStatsImageCountEvidence(t *testing.T) {
	require.Equal(t, 1, openAIAccountStatsUnitCount(&Account{Platform: PlatformGrok}, &OpenAIForwardResult{}))
	require.Equal(t, 1, openAIAccountStatsUnitCount(&Account{Platform: PlatformOpenAI}, &OpenAIForwardResult{
		TurnUsages: []OpenAIUsage{{}, {ImageOutputTokens: 25}},
	}))
}
