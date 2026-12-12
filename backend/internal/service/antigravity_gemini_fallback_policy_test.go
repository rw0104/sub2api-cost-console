//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func geminiPolicyResponse(status int, payload string) *http.Response {
	mediaType := "application/json"
	if status == http.StatusOK {
		mediaType = "text/event-stream"
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{mediaType}},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}
}

func geminiFallbackFixture(t *testing.T, target string) (*AntigravityGatewayService, *Account, *queuedHTTPUpstreamStub) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	settings := &antigravitySettingRepoStub{values: map[string]string{
		SettingKeyEnableModelFallback:      "true",
		SettingKeyFallbackModelAntigravity: target,
	}}
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
		geminiPolicyResponse(http.StatusNotFound, `{"error":{"code":404,"message":"model not found"}}`),
		geminiPolicyResponse(http.StatusOK, "data: "+`{"response":{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}}`+"\n\n"),
	}}
	svc := &AntigravityGatewayService{
		settingService: NewSettingService(settings, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}),
		tokenProvider:  &AntigravityTokenProvider{accountRepo: &antigravityManagerLegacyEligibilityFixture{}},
		httpUpstream:   upstream,
	}
	account := quotaProtectedAccount("enforce")
	account.Credentials["access_token"] = "synthetic-access"
	account.Credentials["project_id"] = "synthetic-project"
	account.Credentials["model_mapping"] = map[string]any{
		"public-alias": "gemini-primary",
		// A second lookup of the configured upstream ID would check the
		// unrelated public alias and miss a hold on the actual target.
		"gemini-fallback": "gemini-other",
	}
	return svc, account, upstream
}

func TestAntigravityGeminiFallbackHonorsFinalTarget(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "")
	for _, tc := range []struct {
		name     string
		target   string
		mode     string
		limited  string
		blocked  bool
		accepted bool
	}{
		{name: "target reserve", target: "gemini-fallback", mode: "enforce", blocked: true},
		{name: "target cooldown", target: "gemini-fallback", limited: "gemini-fallback"},
		{name: "separate Pro family cooldown", target: "gemini-4-argon-high", limited: antigravityArgonModelRateLimitKey},
		{name: "unsupported provider", target: "other-provider-model"},
		{name: "malformed ID", target: "gemini-*"},
		{name: "same target", target: "gemini-primary"},
		{name: "image disabled", target: "gemini-3-pro-image"},
		{name: "observe reserve", target: "gemini-fallback", mode: "observe", blocked: true, accepted: true},
		{name: "mapped elsewhere but actual target free", target: "gemini-fallback", mode: "enforce", limited: "gemini-other", accepted: true},
		{name: "explicit upstream ID absent from public map", target: "gemini-unlisted-target", accepted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, upstream := geminiFallbackFixture(t, tc.target)
			account.Extra["allow_overages"] = true
			if tc.limited != "" {
				account.Extra[modelRateLimitsKey] = map[string]any{
					tc.limited: map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)},
				}
			}
			if tc.mode != "" {
				account.Extra[AntigravityQuotaProtectionKey].(map[string]any)["mode"] = tc.mode
				held := "gemini-other"
				if tc.blocked {
					held = tc.target
				}
				observeQuotaForTest(t, account, time.Now().UTC(), held, 97)
			}
			var endpoints []string
			upstream.onCall = func(req *http.Request, _ *queuedHTTPUpstreamStub) {
				endpoints = append(endpoints, req.URL.Scheme+"://"+req.URL.Host)
			}
			body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Set("api_key", &APIKey{ID: 1, Group: &Group{Platform: PlatformComposite, AllowImageGeneration: false}})
			c.Request = httptest.NewRequest("POST", "/v1beta/models/public-alias:generateContent", bytes.NewReader(body))
			result, err := svc.ForwardGemini(c.Request.Context(), c, account, "public-alias", "generateContent", false, body, false)
			if !tc.accepted {
				require.Equal(t, 1, upstream.callCount)
				require.Nil(t, result)
				require.Error(t, err)
				require.Equal(t, http.StatusNotFound, recorder.Code)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 2, upstream.callCount)
			require.Equal(t, []string{antigravity.BaseURLs[1], antigravity.BaseURLs[1]}, endpoints)
			require.Contains(t, string(upstream.requestBodies[1]), `"model":"`+tc.target+`"`)
			require.Equal(t, "public-alias", result.Model)
			require.Equal(t, tc.target, result.UpstreamModel)
			require.EqualValues(t, 8, result.Usage.InputTokens)
			require.EqualValues(t, 3, result.Usage.OutputTokens)
		})
	}
}

func TestAntigravityGeminiThinkingVariantCheckedBeforeUpstream(t *testing.T) {
	for _, tc := range []struct {
		level, held string
		allowed     bool
	}{
		{level: "high", held: "gemini-3.8-flash-high"},
		{level: "low", held: "gemini-3.8-flash-high", allowed: true},
		{level: "high", held: "gemini-other", allowed: true},
	} {
		t.Run(tc.level+"_"+tc.held, func(t *testing.T) {
			svc, account, upstream := geminiFallbackFixture(t, "")
			mapping := account.Credentials["model_mapping"].(map[string]any)
			mapping["gemini-3.8-flash-high"] = "gemini-3.8-flash-high"
			mapping["gemini-3.8-flash-low"] = "gemini-3.8-flash-low"
			observeQuotaForTest(t, account, time.Now().UTC(), tc.held, 95)
			upstream.responses = upstream.responses[1:]
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"` + tc.level + `"}}}`)
			c.Request = httptest.NewRequest("POST", "/v1beta/models/gemini-3.8-flash:generateContent", bytes.NewReader(body))
			result, err := svc.ForwardGemini(context.Background(), c, account, "gemini-3.8-flash", "generateContent", true, body, true)
			if tc.allowed {
				require.NoError(t, err)
				require.Equal(t, 1, upstream.callCount)
				require.Equal(t, "gemini-3.8-flash-"+tc.level, result.UpstreamModel)
				return
			}
			require.Zero(t, upstream.callCount)
			var failure *UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, http.StatusServiceUnavailable, failure.StatusCode)
			require.True(t, failure.ForceCacheBilling)
			require.False(t, c.Writer.Written())
			require.Nil(t, result)
		})
	}
}
