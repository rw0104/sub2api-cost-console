//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCodex0180TurnMetadataPrecedence(t *testing.T) {
	const frame = `{"turn_id":"turn","sampling_request_id":"step","predecessor_response_ids":[],"future":true}`
	const header = `{"turn_id":"turn"}`
	svc := &OpenAIGatewayService{}
	for _, tc := range []struct {
		name     string
		metadata any
		want     string
	}{
		{"no body metadata", nil, header},
		{"body takes precedence", map[string]any{openAIWSTurnMetadataHeader: frame}, frame},
		{"typed strings", map[string]string{openAIWSTurnMetadataHeader: frame}, frame},
		{"blank", map[string]any{openAIWSTurnMetadataHeader: "  "}, header},
		{"malformed", map[string]any{openAIWSTurnMetadataHeader: "{bad"}, header},
		{"unrelated fields", map[string]any{"originator": "codex_exec"}, header},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := map[string]any{"client_metadata": tc.metadata, "input": "hi"}
			before, err := json.Marshal(req)
			require.NoError(t, err)
			for attempt := 0; attempt < 2; attempt++ {
				payload := svc.buildOpenAIWSCreatePayload(req, nil)
				setOpenAIWSTurnMetadata(payload, header)
				out, err := json.Marshal(payload)
				require.NoError(t, err)
				require.Equal(t, tc.want, gjson.GetBytes(out, "client_metadata.x-codex-turn-metadata").String())
				after, err := json.Marshal(req)
				require.NoError(t, err)
				require.JSONEq(t, string(before), string(after), "each retry must start with the original metadata")
			}
		})
	}
}

func TestCodex0180HTTPMetadata(t *testing.T) {
	for _, tc := range []struct {
		name           string
		passthrough    bool
		withOriginator bool
	}{
		{"managed", false, true},
		{"passthrough", true, true},
		{"legacy", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("originator", "codex_exec")
			c.Request.Header.Set("User-Agent", "codex_exec/0.180.0")
			c.Request.Header.Set("x-codex-turn-metadata", `{"turn_id":"turn"}`)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
			account := newTestOAuthAccount(32, map[string]any{"openai_oauth_passthrough": tc.passthrough})
			account.Credentials = map[string]any{"access_token": "test", "chatgpt_account_id": "acct-1"}
			meta := map[string]string{
				"x-codex-turn-metadata":                `{"turn_id":"turn","sampling_request_id":"step","predecessor_response_ids":[]}`,
				"ws_request_header_oai_client_session": "ws-only",
				"other":                                "retained",
			}
			if tc.withOriginator {
				meta["originator"] = "codex_exec"
			}
			body, err := json.Marshal(map[string]any{
				"model": "gpt-6.3-astra", "instructions": "answer briefly", "stream": true,
				"input": []any{map[string]any{"role": "user", "content": "hello"}}, "client_metadata": meta,
			})
			require.NoError(t, err)
			_, err = svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, upstream.lastReq)
			h := upstream.lastReq.Header
			m := gjson.GetBytes(upstream.lastBody, "client_metadata")
			require.Equal(t, "0.180.0", h.Get("version"))
			require.Contains(t, h.Get("User-Agent"), "/0.180.0")
			require.Empty(t, h.Get("ws_request_header_oai_client_session"))
			require.False(t, m.Get("ws_request_header_oai_client_session").Exists())
			require.Equal(t, "retained", m.Get("other").String())
			require.NotContains(t, h.Get(openAIWSTurnMetadataHeader), "sampling_request_id")
			turn := gjson.Parse(m.Get(openAIWSTurnMetadataHeader).String())
			require.Equal(t, "step", turn.Get("sampling_request_id").String())
			require.Equal(t, "[]", turn.Get("predecessor_response_ids").Raw)
			if !tc.withOriginator {
				require.False(t, m.Get("originator").Exists())
			} else if tc.passthrough {
				require.Equal(t, "codex_exec", m.Get("originator").String())
			} else {
				require.NotEmpty(t, h.Get("originator"))
				require.Equal(t, h.Get("originator"), m.Get("originator").String())
			}
		})
	}
}

func TestCodex0180SessionAttribution(t *testing.T) {
	const frame = `{"type":"response.create","client_metadata":{"originator":"codex_exec","ws_request_header_oai_client_session":"s","x-codex-turn-metadata":"{\"ws_request_header_oai_client_session\":\"configured\"}"}}`
	const official = "wss://chatgpt.com/backend-api/codex/responses"
	for _, tc := range []struct {
		name, url    string
		warmup, keep bool
	}{
		{"official", official, false, true},
		{"API", "wss://api.openai.com/v1/responses", false, true},
		{"prewarm", official, true, false},
		{"HTTP", "", false, false},
		{"plaintext", "ws://api.openai.com/v1/responses", false, false},
		{"custom", "wss://proxy.example/v1/responses", false, false},
		{"other path", "wss://chatgpt.com/backend-api/codex/responses/compact", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := frame
			if tc.warmup {
				input = `{"generate":false,` + frame[1:]
			}
			result, err := filterCodexWSClientSession([]byte(input), tc.url)
			require.NoError(t, err)
			m := gjson.GetBytes(result, "client_metadata")
			require.Equal(t, tc.keep, m.Get(codexWSClientSessionKey).Exists())
			require.Equal(t, "codex_exec", m.Get("originator").String())
			require.Equal(t, "configured", gjson.Get(m.Get(openAIWSTurnMetadataHeader).String(), codexWSClientSessionKey).String())
			if tc.keep {
				require.Equal(t, input, string(result))
			}
		})
	}
}

func TestCodex0180ReplayOmitsOnlySamplingData(t *testing.T) {
	const frame = `{"turn_id":"t","sampling_request_id":"same-step","predecessor_response_ids":["r"],"workspace":{"untouched":true}}`
	require.JSONEq(t, `{"turn_id":"t","workspace":{"untouched":true}}`, codexTurnMetadataForReplay(frame))
	for _, raw := range []string{"", "legacy-token", `{"turn_id":"t"}`} {
		require.Equal(t, raw, codexTurnMetadataForReplay(raw))
	}
}

func TestCodex0180WSPrewarmAndActualTurn(t *testing.T) {
	cfg := &config.Config{}
	ws := &cfg.Gateway.OpenAIWS
	ws.Enabled, ws.APIKeyEnabled, ws.ResponsesWebsocketsV2, ws.PrewarmGenerateEnabled = true, true, true, true
	ws.MaxConnsPerAccount, ws.MaxIdlePerAccount = 1, 1
	conn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.completed","response":{"id":"resp_warm","model":"gpt-5.1","usage":{"input_tokens":0,"output_tokens":0}}}`),
		[]byte(`{"type":"response.completed","response":{"id":"resp_actual","model":"gpt-5.1","usage":{"input_tokens":3,"output_tokens":2}}}`),
	}}
	dialer := &openAIWSCaptureDialer{conn: conn}
	pool := newOpenAIWSConnPool(cfg)
	pool.setClientDialerForTest(dialer)
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{}, openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(), openaiWSPool: pool}
	t.Cleanup(svc.CloseOpenAIWSPool)
	acct := &Account{ID: 88, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "test-only"}, Extra: map[string]any{"responses_websockets_v2_enabled": true}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	SetOpenAIClientTransport(c, OpenAIClientTransportWS)
	c.Request.Header.Set("session-id", "new-session")
	c.Request.Header.Set("x-codex-turn-metadata", `{"turn_id":"t1"}`)
	body := []byte(`{"model":"gpt-5.1","stream":false,"input":[{"type":"input_text","text":"hello"}],"client_metadata":{"originator":"codex_exec","ws_request_header_oai_client_session":"this-turn","x-codex-turn-metadata":"{\"turn_id\":\"t1\",\"sampling_request_id\":\"s1\",\"predecessor_response_ids\":[]}"}}`)
	result, err := svc.Forward(context.Background(), c, acct, body)
	require.NoError(t, err)
	require.Equal(t, "resp_actual", result.RequestID)
	require.Len(t, conn.writes, 2)
	require.Empty(t, dialer.lastHeaders.Get(codexWSClientSessionKey))
	require.NotContains(t, dialer.lastHeaders.Get(openAIWSTurnMetadataHeader), "sampling_request_id")
	warm := gjson.Parse(requestToJSONString(conn.writes[0]))
	real := gjson.Parse(requestToJSONString(conn.writes[1]))
	require.Equal(t, "false", warm.Get("generate").Raw)
	require.False(t, warm.Get("client_metadata."+codexWSClientSessionKey).Exists())
	require.NotContains(t, warm.Get("client_metadata.x-codex-turn-metadata").String(), "sampling_request_id")
	require.Equal(t, "this-turn", real.Get("client_metadata."+codexWSClientSessionKey).String())
	require.Equal(t, "codex_exec", real.Get("client_metadata.originator").String())
	step := gjson.Parse(real.Get("client_metadata.x-codex-turn-metadata").String())
	require.Equal(t, "s1", step.Get("sampling_request_id").String())
	require.Equal(t, "[]", step.Get("predecessor_response_ids").Raw)
}

func TestCodex0180RequestKindGate(t *testing.T) {
	for _, tc := range []struct {
		event, kind string
		want        bool
	}{
		{"response.create", "turn", true},
		{"response.create", "prewarm", false},
		{"response.create", "compaction", false},
		{"response.create", "memory", false},
		{"session.update", "turn", false},
		{"response.cancel", "turn", false},
	} {
		t.Run(tc.event+"/"+tc.kind, func(t *testing.T) {
			frame, err := json.Marshal(map[string]any{"type": tc.event, "client_metadata": map[string]string{
				codexWSClientSessionKey:    "transient",
				openAIWSTurnMetadataHeader: `{"request_kind":"` + tc.kind + `"}`,
			}})
			require.NoError(t, err)
			filtered, err := filterCodexWSClientSession(frame, "wss://api.openai.com/v1/responses")
			require.NoError(t, err)
			require.Equal(t, tc.want, gjson.GetBytes(filtered, "client_metadata."+codexWSClientSessionKey).Exists())
		})
	}
}

func TestCodex0180CompatibilityHeadersAndImageBoundary(t *testing.T) {
	svc := &OpenAIGatewayService{}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	const raw = `{"turn_id":"t1","sampling_request_id":"s1","predecessor_response_ids":["r1"]}`
	c.Request.Header.Set(openAIWSTurnMetadataHeader, raw)
	c.Request.Header.Set(openAICodexInstallationIDHeader, "installation")
	acct := &Account{ID: 33, Type: AccountTypeAPIKey, Platform: PlatformOpenAI}
	body := []byte(`{"model":"gpt-6.3-astra","client_metadata":{"ws_request_header_oai_client_session":"this-turn","other":"retained"}}`)
	ctx := context.Background()
	normal, err := svc.buildUpstreamRequest(ctx, c, acct, body, "token", true, "", true)
	require.NoError(t, err)
	pass, err := svc.buildUpstreamRequestOpenAIPassthrough(ctx, c, acct, body, "token")
	require.NoError(t, err)
	ws, _, err := svc.buildOpenAIWSHeaders(ctx, c, acct, "token", OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2}, true, "", raw, "", "", "")
	require.NoError(t, err)
	for _, headers := range []http.Header{normal.Header, pass.Header, ws} {
		require.JSONEq(t, `{"turn_id":"t1"}`, headers.Get(openAIWSTurnMetadataHeader))
		require.Equal(t, "installation", headers.Get(openAICodexInstallationIDHeader))
	}
	for _, req := range []*http.Request{normal, pass} {
		sent, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.NoError(t, req.Body.Close())
		require.NotContains(t, string(sent), codexWSClientSessionKey)
		require.Equal(t, "retained", gjson.GetBytes(sent, "client_metadata.other").String())
	}
	require.Equal(t, raw, c.Request.Header.Get(openAIWSTurnMetadataHeader))
	image, err := svc.buildUpstreamRequest(withOpenAIImagesSelfBuiltRequest(ctx), c, acct, body, "token", true, "", false)
	require.NoError(t, err)
	require.Empty(t, image.Header.Values(openAICodexInstallationIDHeader))
	require.NoError(t, image.Body.Close())
}

func TestCodex0180RetryFiltersEveryHTTPAttempt(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{
		{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_encrypted_content","type":"invalid_request_error","message":"The encrypted content could not be verified."}}`))},
		{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"resp_done","usage":{"input_tokens":1,"output_tokens":2}}`))},
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	acct := &Account{ID: 34, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-only"}}
	body := []byte(`{"model":"gpt-5.1","stream":false,"client_metadata":{"ws_request_header_oai_client_session":"ws-only","other":"kept"},"input":[{"type":"reasoning","encrypted_content":"gAAA","summary":[{"type":"summary_text","text":"keep me"}]},{"type":"input_text","text":"hello"}]}`)
	_, err := svc.Forward(context.Background(), c, acct, body)
	require.NoError(t, err)
	require.Len(t, upstream.bodies, 2)
	for _, sent := range upstream.bodies {
		require.NotContains(t, string(sent), codexWSClientSessionKey)
		require.Equal(t, "kept", gjson.GetBytes(sent, "client_metadata.other").String())
	}
}

func TestCodex0180MessagesProtectionSnapshot(t *testing.T) {
	plugin := newBaselineProbePlugin(t, baselineProbeSSEReply(t, baselineProbeMapped))
	upstream := newBaselineProbeUpstream()
	svc := newBaselineProbeService(upstream, plugin)
	acct := newBaselineProbeOAuthAccount(737, nil)
	body := []byte(`{"model":"` + baselineProbeAlias + `","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"hello"}]}`)
	c, _ := newBaselineProbeContext("/v1/messages", body)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	_, err := svc.ForwardAsAnthropic(context.Background(), c, acct, body, "", "")
	require.NoError(t, err)
	requireBaselineProbeStart(t, plugin, upstream, acct, baselineProbeMapped)

}
