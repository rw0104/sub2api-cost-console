package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAntigravityQuotaProtectionChecksActualProtocolVariantBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		protocol, body, model string
	}{
		{"messages", `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hello"}],"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048}}`, "claude-sonnet-4-5-thinking"},
		{"chat", `{"model":"gemini-4-argon","reasoning_effort":"low","messages":[{"role":"user","content":"hello"}]}`, "gemini-4-argon-low"},
		{"responses", `{"model":"gemini-4-argon","reasoning":{"effort":"low"},"input":"hello"}`, "gemini-4-argon-low"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			for _, mode := range []string{"observe", "enforce"} {
				t.Run(mode, func(t *testing.T) {
					upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{antigravityCompatSuccessResponse()}}
					gateway := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
					account := newAntigravityCompatAccount(AccountTypeOAuth)
					mapping, ok := account.Credentials["model_mapping"].(map[string]any)
					require.True(t, ok)
					require.NotNil(t, mapping)
					mapping["gemini-4-argon-low"] = "gemini-4-argon-low"
					mapping["gemini-4-argon-high"] = "gemini-4-argon-high"
					account.Extra = map[string]any{
						"allow_overages": true,
						AntigravityQuotaProtectionKey: map[string]any{
							"mode": mode, "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 600,
						},
						AntigravityQuotaSnapshotKey: map[string]any{
							"observed_at": time.Now().UTC().Format(time.RFC3339Nano),
							"models":      map[string]any{tc.model: map[string]any{"remaining_percent": 5}},
						},
					}
					body := []byte(tc.body)
					c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/"+tc.protocol, body)
					var result *ForwardResult
					var err error
					switch tc.protocol {
					case "messages":
						result, err = gateway.Forward(context.Background(), c, account, body, true)
					case "chat":
						result, err = gateway.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
					case "responses":
						result, err = gateway.ForwardAsResponses(context.Background(), c, account, body, nil)
					}
					if mode == "observe" {
						require.NoError(t, err)
						require.Equal(t, 1, upstream.callCount)
						require.Equal(t, tc.model, result.UpstreamModel)
						return
					}
					var failover *UpstreamFailoverError
					require.ErrorAs(t, err, &failover)
					require.Equal(t, http.StatusServiceUnavailable, failover.StatusCode)
					require.Equal(t, tc.protocol == "messages", failover.ForceCacheBilling)
					require.False(t, c.Writer.Written())
					require.Nil(t, result)
					require.Zero(t, upstream.callCount)
				})
			}
		})
	}
}
