package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCodex0177InstallationIDAcrossTransports(t *testing.T) {
	const clientID = "test-installation"
	svc := &OpenAIGatewayService{}
	for _, tc := range []struct {
		name, accountType, baseURL, token string
		keep                              bool
	}{
		{"official", AccountTypeAPIKey, "", "test-token", true},
		{"oauth", AccountTypeOAuth, "", "test-token", true},
		{"custom", AccountTypeAPIKey, "https://api.openai.com.example.org/v1", "test-token", false},
		{"unauthenticated", AccountTypeAPIKey, "", " ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("X-Codex-Installation-ID", clientID)
			c.Request.Header.Set("X-Codex-Window-ID", "test-window")
			c.Request.Header.Set("Authorization", "Bearer client-value")
			account := &Account{ID: 11, Platform: PlatformOpenAI, Type: tc.accountType, Credentials: map[string]any{
				"base_url": tc.baseURL, "chatgpt_account_id": "test-account",
			}}
			ctx := context.Background()
			body := []byte(`{"model":"gpt-6.3-astra","stream":true,"input":"test"}`)
			httpReq, err := svc.buildUpstreamRequest(ctx, c, account, body, tc.token, true, "", true)
			require.NoError(t, err)
			passReq, err := svc.buildUpstreamRequestOpenAIPassthrough(ctx, c, account, body, tc.token)
			require.NoError(t, err)
			wsHeaders, _, err := svc.buildOpenAIWSHeaders(ctx, c, account, tc.token,
				OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2}, true, "", "", "", "", "")
			require.NoError(t, err)
			for _, req := range []*http.Request{httpReq, passReq} {
				require.Equal(t, tc.keep, HTTPUpstreamRedirectsDisabled(req.Context()))
			}
			for _, h := range []http.Header{httpReq.Header, passReq.Header, wsHeaders} {
				require.Equal(t, "Bearer "+tc.token, h.Get("Authorization"))
				require.NotEmpty(t, h.Get("X-Codex-Window-ID"))
				if !tc.keep {
					require.Empty(t, h.Values(openAICodexInstallationIDHeader))
				} else if tc.accountType == AccountTypeOAuth {
					require.NotEmpty(t, h.Get(openAICodexInstallationIDHeader))
					require.NotEqual(t, clientID, h.Get(openAICodexInstallationIDHeader))
					require.Equal(t, httpReq.Header.Get(openAICodexInstallationIDHeader), h.Get(openAICodexInstallationIDHeader))
				} else {
					require.Equal(t, []string{clientID}, h.Values(openAICodexInstallationIDHeader))
				}
			}
			require.Equal(t, clientID, c.Request.Header.Get(openAICodexInstallationIDHeader))
		})
	}
}

func TestCodex0177InstallationIDRestrictedToResponses(t *testing.T) {
	require.False(t, openaiPassthroughAllowedHeaders[openAICodexInstallationIDHeader], "images share the passthrough allowlist")
	for _, target := range []string{
		"http://api.openai.com/v1/responses",
		"ws://chatgpt.com/backend-api/codex/responses",
		"https://user@api.openai.com/v1/responses",
		"https://api.openai.com:8443/v1/responses",
		"https://api.openai.com/v1/responses#fragment",
		"https://api.openai.com/v1/responses/input_tokens",
		"wss://chatgpt.com/other/responses",
	} {
		h := make(http.Header)
		h.Set("Authorization", "Bearer test-token")
		h[openAICodexInstallationIDHeader] = []string{"account-override"}
		require.False(t, filterCodexInstallationID(h, target), target)
		require.Empty(t, getHeaderRaw(h, openAICodexInstallationIDHeader), target)
	}
}
