//go:build unit

package service

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGPT63AstraPricing(t *testing.T) {
	const model = "gpt-6.3-astra"
	data, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	catalog := newStubPricingServiceFromJSON(t, string(data))
	require.Contains(t, catalog.pricingData, model)
	stale := newStubPricingServiceFromJSON(t, `{"gpt-6.2-astra":{"input_cost_per_token":1}}`)
	for name, svc := range map[string]*BillingService{
		"bundled": NewBillingService(nil, catalog),
		"stale":   NewBillingService(nil, stale),
		"offline": newTestBillingService(),
	} {
		t.Run(name, func(t *testing.T) {
			price, err := svc.GetModelPricing(model)
			require.NoError(t, err)
			require.Zero(t, price.UltrafastMultiplier)
			enabled := true
			for _, tc := range []struct {
				name, tier, accountType string
				totalInput              int
				input, output           float64
			}{
				{"threshold", "", AccountTypeAPIKey, 272000, 1, 1},
				{"long", "", AccountTypeAPIKey, 272001, 2, 1.5},
				{"fast", "priority", AccountTypeAPIKey, 272000, 2, 2},
				{"fast-long", "fast", AccountTypeAPIKey, 272001, 4, 3},
				{"subscription", "priority", AccountTypeOAuth, 272001, 2, 2},
			} {
				t.Run(tc.name, func(t *testing.T) {
					account := &Account{Platform: PlatformOpenAI, Type: tc.accountType}
					result := &OpenAIForwardResult{Model: "public", UpstreamModel: model}
					tokens := UsageTokens{
						InputTokens: tc.totalInput - 3000, OutputTokens: 500, CacheReadTokens: 2000,
						CacheCreationTokens: 1000, CacheCreation30mTokens: 600, CacheCreation12hTokens: 400,
					}
					cost, err := svc.CalculateCostUnified(CostInput{
						Model: "openai/gpt-6.3-astra-max", Tokens: tokens, RateMultiplier: 1, ServiceTier: tc.tier,
						Resolver: NewModelPricingResolver(nil, svc), LongContextBillingEnabled: &enabled,
						DisableModelLongContextPricing: openAISubscriptionLongContextExempt(account, result),
					})
					require.NoError(t, err)
					require.InDelta(t, float64(tokens.InputTokens)*8e-6*tc.input, cost.InputCost, 1e-10)
					require.InDelta(t, 500*40e-6*tc.output, cost.OutputCost, 1e-10)
					require.InDelta(t, 2000*0.4e-6*tc.input, cost.CacheReadCost, 1e-10)
					require.InDelta(t, (600*10e-6+400*20e-6)*tc.input, cost.CacheCreationCost, 1e-10)
				})
			}
		})
	}
}

func TestGPT63AstraCacheWriteOverride(t *testing.T) {
	catalog := newStubPricingServiceFromJSON(t, `{"gpt-6.3-astra":{"input_cost_per_token":0.000008,"cache_creation_input_token_cost":0}}`)
	svc := NewBillingService(nil, catalog)
	price, err := svc.GetModelPricing("openai/gpt-6.3-astra-high")
	require.NoError(t, err)
	require.True(t, price.CacheCreationPriceExplicit)
	require.Zero(t, price.CacheCreationPricePerToken)
	require.Zero(t, price.CacheCreationPricePerTokenPriority)
	require.Nil(t, svc.getFallbackPricing("gpt-6.3-astra-preview"))
	require.Nil(t, svc.getFallbackPricing("gpt-6.3-sol"))
}
