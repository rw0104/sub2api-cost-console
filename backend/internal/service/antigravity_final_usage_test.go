package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// The client-facing encoder must not decide which counters reach the ledger.
func TestAntigravityFinalUsageKeepsTrustedCounters(t *testing.T) {
	const model = "gemini-3.1-pro-high"
	const good = `{"promptTokenCount":11,"cachedContentTokenCount":3,"candidatesTokenCount":4,"thoughtsTokenCount":2,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1}]}`
	const noUsage = `{}`
	for _, tc := range []struct {
		name, first, last string
		state             AntigravityUsageState
		output            int
	}{
		{"empty", good, noUsage, AntigravityUsageActual, 6},
		{"negative", good, `{"candidatesTokenCount":-10}`, AntigravityUsageActual, 6},
		{"string", good, `{"promptTokenCount":"555"}`, AntigravityUsageActual, 6},
		{"omitted_fields", good, `{"candidatesTokenCount":7}`, AntigravityUsageActual, 9},
		{"bad_image", noUsage, `{"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":-4}]}`, AntigravityUsagePending, 0},
		{"invalid_only", noUsage, `{"promptTokenCount":2.5}`, AntigravityUsagePending, 0},
	} {
		for _, protocol := range []string{"messages", "gemini", "chat", "responses"} {
			for _, stream := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/stream_%t", tc.name, protocol, stream), func(t *testing.T) {
					data := fmt.Sprintf(`data: {"response":{"candidates":[{"content":{"parts":[{"text":"first"}]}}],"usageMetadata":%s}}

data: {"response":{"candidates":[{"content":{"parts":[{"text":" last"}]},"finishReason":"STOP"}],"usageMetadata":%s}}

`, tc.first, tc.last)
					upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
						StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(data)),
					}}}
					svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
					account := newAntigravityCompatAccount(AccountTypeOAuth)
					body := []byte(fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"test"}],"max_tokens":64}`, model, stream))
					switch protocol {
					case "gemini":
						body = []byte(`{"contents":[{"role":"user","parts":[{"text":"test"}]}]}`)
					case "responses":
						body = []byte(fmt.Sprintf(`{"model":%q,"stream":%t,"input":"test"}`, model, stream))
					}
					c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/"+protocol, body)
					ctx := context.Background()
					var result *ForwardResult
					var err error
					switch protocol {
					case "messages":
						result, err = svc.Forward(ctx, c, account, body, false)
					case "gemini":
						result, err = svc.ForwardGemini(ctx, c, account, model, "generateContent", stream, body, false)
					case "chat":
						result, err = svc.ForwardAsChatCompletions(ctx, c, account, body, nil)
					case "responses":
						result, err = svc.ForwardAsResponses(ctx, c, account, body, nil)
					}
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, 1, upstream.callCount)
					require.Equal(t, tc.state, result.AntigravityUsageState)
					if tc.state == AntigravityUsagePending {
						require.Equal(t, ClaudeUsage{}, result.Usage)
						return
					}
					require.Equal(t, 8, result.Usage.InputTokens)
					require.Equal(t, 3, result.Usage.CacheReadInputTokens)
					require.Equal(t, tc.output, result.Usage.OutputTokens)
					require.Equal(t, 1, result.Usage.ImageOutputTokens)
				})
			}
		}
	}
}
