//go:build unit

package service

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityClaudeFallbackRespectsHostScope(t *testing.T) {
	const claude = "claude-opus-4-6-thinking"
	const primary = "gemini-3.1-pro-high"
	text := []byte(`{"contents":[{"parts":[{"text":"hello"}]}]}`)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1beta/models/alias:generateContent", nil)
	_, account, _ := geminiFallbackFixture(t, claude)
	account.Extra["allow_overages"] = true
	require.False(t, antigravityGeminiFallbackAllowed(c, account, text, primary, claude))
	for _, platform := range []string{PlatformGemini, PlatformComposite} {
		c.Set("api_key", &APIKey{Group: &Group{Platform: platform}})
		require.False(t, antigravityGeminiFallbackAllowed(c, account, text, primary, claude), platform)
	}
	c.Set("api_key", &APIKey{Group: &Group{Platform: PlatformAntigravity, AllowImageGeneration: true}})
	require.True(t, antigravityGeminiFallbackAllowed(c, account, text, primary, claude))
	for _, target := range []string{"claude-unknown", "claude-opus-4-6", "claude-*", "other-provider-model"} {
		require.False(t, antigravityGeminiFallbackAllowed(c, account, text, primary, target), target)
	}
	require.False(t, antigravityGeminiFallbackAllowed(c, account, text, "gemini-3-pro-image", claude))
	image := []byte(`{"generationConfig":{"responseModalities":["IMAGE"]}}`)
	require.False(t, antigravityGeminiFallbackAllowed(c, account, image, primary, claude))
	account.Extra[modelRateLimitsKey] = map[string]any{
		claude: map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)},
	}
	require.False(t, antigravityGeminiFallbackAllowed(c, account, text, primary, claude))
	delete(account.Extra, modelRateLimitsKey)
	observeQuotaForTest(t, account, time.Now().UTC(), claude, 97)
	require.False(t, antigravityGeminiFallbackAllowed(c, account, text, primary, claude))
}
