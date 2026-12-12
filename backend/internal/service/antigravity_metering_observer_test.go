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

func TestAntigravityMeteringAcrossProtocols(t *testing.T) {
	for _, protocol := range []string{"messages", "gemini", "chat", "responses"} {
		for _, tc := range []struct {
			name, usage         string
			stream, interrupted bool
			want                AntigravityUsageState
		}{
			{"missing", "", false, false, AntigravityUsagePending},
			{"zero", `,"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0}`, false, false, AntigravityUsageActual},
			{"stream_missing", "", true, false, AntigravityUsagePending},
			{"interrupted_missing", "", true, true, AntigravityUsagePending},
			{"interrupted_metered", `,"usageMetadata":{"promptTokenCount":11,"cachedContentTokenCount":3,"candidatesTokenCount":4,"thoughtsTokenCount":2}`, true, true, AntigravityUsagePartial},
		} {
			t.Run(protocol+"/"+tc.name, func(t *testing.T) {
				model := "gemini-3.1-pro-high"
				stop := `,"finishReason":"STOP"`
				if tc.interrupted {
					stop = ""
				}
				sse := fmt.Sprintf(`data: {"response":{"candidates":[{"content":{"parts":[{"text":"observable content"}]}%s}]%s}}`, stop, tc.usage) + "\n\n"
				streamBody := io.NopCloser(strings.NewReader(sse))
				if tc.interrupted {
					streamBody = &antigravityCompatErrorReader{data: []byte(sse), err: io.ErrUnexpectedEOF}
				}
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"ag-metered"}},
					Body: streamBody,
				}}}
				gateway := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
				account := newAntigravityCompatAccount(AccountTypeOAuth)
				body := []byte(fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"test"}],"max_tokens":64}`, model, tc.stream))
				switch protocol {
				case "gemini":
					body = []byte(`{"contents":[{"role":"user","parts":[{"text":"test"}]}]}`)
				case "responses":
					body = []byte(fmt.Sprintf(`{"model":%q,"stream":%t,"input":"test"}`, model, tc.stream))
				}
				c, output := newAntigravityCompatContext(http.MethodPost, "/v1/"+protocol, body)
				var result *ForwardResult
				var err error
				switch protocol {
				case "messages":
					result, err = gateway.Forward(context.Background(), c, account, body, false)
				case "gemini":
					result, err = gateway.ForwardGemini(context.Background(), c, account, model, "generateContent", tc.stream, body, false)
				case "chat":
					result, err = gateway.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
				case "responses":
					result, err = gateway.ForwardAsResponses(context.Background(), c, account, body, nil)
				}
				if tc.interrupted {
					require.Error(t, err)
					require.True(t, IsResponseCommitted(c))
					require.Contains(t, output.Body.String(), "observable content")
					require.Equal(t, 1, strings.Count(output.Body.String(), "stream_read_error"))
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, 1, upstream.callCount)
				require.NotNil(t, result)
				require.Equal(t, tc.want, result.AntigravityUsageState)
				require.Equal(t, "ag-metered", result.RequestID)
				if tc.want == AntigravityUsagePartial {
					require.Equal(t, 8, result.Usage.InputTokens)
					require.Equal(t, 3, result.Usage.CacheReadInputTokens)
					require.Equal(t, 6, result.Usage.OutputTokens)
				}
			})
		}
	}
}
