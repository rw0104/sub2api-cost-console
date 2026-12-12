//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

func TestGPT63AstraCompatibility(t *testing.T) {
	const base = "gpt-6.3-astra"
	require.Equal(t, base, openai.RecommendedModelIDs()[0])
	require.Contains(t, openai.DefaultModelIDs(), base)
	for _, suffix := range []string{"", "-none", "-minimal", "-low", "-medium", "-high", "-xhigh", "-max", "-openai-compact"} {
		model := "openai/GPT_6.3_ASTRA" + suffix
		require.True(t, openai.IsGPT63AstraModelSpelling(model))
		require.Empty(t, openai.GPT62ModelID(model))
		require.Equal(t, base, normalizeKnownOpenAICodexModel(model))
		require.Equal(t, base, normalizeCodexModel(model))
		require.Equal(t, base, NormalizeOpenAICompatRequestedModel(model))
		require.True(t, shouldAutoInjectPromptCacheKeyForCompat(model))
		require.True(t, openai.RequiresResponsesForToolCalls(model))
		require.True(t, configuredCodexSupportsPriorityServiceTier(model))
		require.False(t, openAIModelSupportsUltrafast(model))
	}
	for _, model := range []string{"gpt-6.3", "gpt-6.3-sol", "gpt-6.3-astra-preview", "gpt-6.3-astra-law"} {
		require.False(t, openai.IsGPT63AstraModelSpelling(model))
		require.Empty(t, normalizeKnownOpenAICodexModel(model))
	}
	for _, effort := range []string{"none", "minimal"} {
		require.ErrorContains(t, validateGPT61CompatRequest([]byte(`{"model":"gpt-6.3-astra-`+effort+`"}`), base), base)
		require.ErrorContains(t, validateGPT61CompatRequest([]byte(`{"reasoning":{"effort":"`+effort+`"}}`), base), base)
		_, err := apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{Model: base, ReasoningEffort: effort})
		require.ErrorContains(t, err, base)
	}
	sample := 0.3
	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
		req := &apicompat.AnthropicRequest{Model: base + "-" + effort, Temperature: &sample, TopP: &sample}
		applyOpenAICompatModelNormalization(req)
		out, err := apicompat.AnthropicToResponses(req)
		require.NoError(t, err)
		require.Equal(t, base, out.Model)
		require.Equal(t, effort, out.Reasoning.Effort)
		require.Nil(t, out.Temperature)
		require.Nil(t, out.TopP)
	}
	body, changed, err := normalizeGPT6ResponsesSampling([]byte(`{"temperature":0.3,"top_p":0.6,"logprobs":true,"reasoning":{"effort":"high"}}`), base)
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"reasoning":{"effort":"high"}}`, string(body))
}

func TestGPT63AstraCodexCatalog(t *testing.T) {
	const model = "gpt-6.3-astra"
	for i, slug := range []string{model, "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol"} {
		require.Equal(t, i+1, newConfiguredCodexModelDescriptor(slug).Priority, slug)
	}
	var raw map[string]any
	require.NoError(t, json.Unmarshal(openai.CodexGPT63AstraMetadata, &raw))
	require.Equal(t, model, raw["slug"])
	require.Equal(t, "0.177.0", raw["minimal_client_version"])
	require.Equal(t, raw["model_messages"].(map[string]any)["instructions_template"], openai.CodexBaseInstructionsForModel(model))
	group := &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIUltrafast: true}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	for _, kind := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		account := Account{ID: 1, Platform: PlatformOpenAI, Type: kind, Credentials: map[string]any{"plan_type": "promax"}}
		group.ForceOpenAIFast = false
		require.Empty(t, openAIGroupForcedServiceTier(ctx, &account, model))
		group.ForceOpenAIFast = true
		require.Equal(t, "priority", openAIGroupForcedServiceTier(ctx, &account, model))
		svc := &GatewayService{accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{1: {account}}}}
		body, err := svc.BuildCodexModelsManifestForGroup(ctx, group, "", []string{model})
		require.NoError(t, err)
		item := decodeCodexManifestModels(t, body)[0]
		require.EqualValues(t, 272000, item["context_window"])
		require.EqualValues(t, 872000, item["max_context_window"])
		require.Equal(t, "low", item["default_reasoning_level"])
		require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}, effortsFromManifestModel(t, item))
		require.Equal(t, kind == AccountTypeOAuth, item["use_responses_lite"])
		require.Equal(t, []any{"text", "image", "audio"}, item["input_modalities"])
		require.Len(t, item["service_tiers"], 1)
		require.Equal(t, "priority", item["service_tiers"].([]any)[0].(map[string]any)["id"])
	}
	account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	body, err := completeAPIKeyCodexModelsManifestMetadata([]byte(`{"models":[{"slug":"gpt-6.3-astra"}]}`), true, &account)
	require.NoError(t, err)
	require.Equal(t, []any{"text", "image", "audio"}, decodeCodexManifestModels(t, body)[0]["input_modalities"])
	account.Credentials = map[string]any{"base_url": "https://example.invalid/v1"}
	require.False(t, accountCodexModelSupportsAudioInput(&account, model, nil))
	require.True(t, accountCodexModelSupportsAudioInput(&account, model, []string{"audio"}))
	account.Extra = map[string]any{"openai_responses_mode": "force_chat_completions"}
	require.False(t, accountCodexModelSupportsAudioInput(&account, model, []string{"audio"}))
}

func TestGPT63AstraExplicitServiceTiers(t *testing.T) {
	const model = "gpt-6.3-astra"
	svc := &OpenAIGatewayService{}
	ctx := context.Background()
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	for _, tier := range []string{"ultrafast", "flex"} {
		frame := []byte(`{"type":"response.create","model":"gpt-6.3-astra","service_tier":"` + tier + `"}`)
		_, err := svc.applyOpenAIFastPolicyToBody(ctx, account, model, frame)
		require.ErrorContains(t, err, "does not support service_tier="+tier)
		_, blocked, err := svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, model, frame)
		require.NoError(t, err)
		require.NotNil(t, blocked)
		require.Contains(t, blocked.Message, tier)
		forced := context.WithValue(ctx, ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIFast: true, ForceOpenAIUltrafast: true})
		body, err := svc.applyOpenAIFastPolicyToBody(forced, account, model, frame)
		require.NoError(t, err)
		require.Contains(t, string(body), `"service_tier":"priority"`)
		_, err = svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-6.2-astra", frame)
		require.NoError(t, err)
	}
}
