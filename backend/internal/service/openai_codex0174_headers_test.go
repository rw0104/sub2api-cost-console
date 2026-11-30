package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// Codex 0.173/0.174 sends x-codex-exclude, x-codex-exclude-stream-fields (including an
// explicit empty value to opt out), x-openai-memgen-request, and
// x-responsesapi-include-timing-metrics on Responses HTTP requests and WebSocket handshakes.
func TestCodex0174ResponsesHeadersForwarding(t *testing.T) {
	for _, transport := range []string{"http", "http-passthrough", "ws"} {
		t.Run(transport+"/default_exclusions", func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_exec/0.174.0-alpha.9")
			c.Request.Header.Set("x-codex-exclude", "tools,usage.attribution")
			c.Request.Header.Set("x-codex-exclude-stream-fields", "delta.sequence_number,reasoning.added.encrypted_content")
			c.Request.Header.Set("x-openai-memgen-request", "true")
			c.Request.Header.Set("x-responsesapi-include-timing-metrics", "true")

			account := &Account{
				ID:          17,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Credentials: map[string]any{"chatgpt_account_id": "account-1"},
			}
			svc := &OpenAIGatewayService{}
			body := []byte(`{"model":"gpt-6.2-sol","instructions":"test","input":"hello","stream":true}`)

			var headers http.Header
			if transport == "ws" {
				var err error
				headers, _, err = svc.buildOpenAIWSHeaders(
					context.Background(),
					c,
					account,
					"test-token",
					OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
					true,
					"",
					"",
					"",
					"",
					"",
				)
				require.NoError(t, err)
			} else {
				var req *http.Request
				var err error
				if transport == "http-passthrough" {
					req, err = svc.buildUpstreamRequestOpenAIPassthrough(context.Background(), c, account, body, "test-token")
				} else {
					req, err = svc.buildUpstreamRequest(context.Background(), c, account, body, "test-token", true, "", true)
				}
				require.NoError(t, err)
				headers = req.Header
			}

			require.Equal(t, "tools,usage.attribution", headers.Get("x-codex-exclude"))
			require.Equal(t, "delta.sequence_number,reasoning.added.encrypted_content", headers.Get("x-codex-exclude-stream-fields"))
			require.Equal(t, "true", headers.Get("x-openai-memgen-request"))
			require.Equal(t, "true", headers.Get("x-responsesapi-include-timing-metrics"))
		})

		t.Run(transport+"/explicit_empty_stream_exclusion_opt_out", func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_exec/0.174.0-alpha.9")
			c.Request.Header.Set("x-codex-exclude", "tools")
			c.Request.Header.Set("x-codex-exclude-stream-fields", "")

			account := &Account{
				ID:          18,
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Credentials: map[string]any{"chatgpt_account_id": "account-1"},
			}
			svc := &OpenAIGatewayService{}
			body := []byte(`{"model":"gpt-6.2-sol","instructions":"test","input":"hello","stream":true}`)

			var headers http.Header
			if transport == "ws" {
				var err error
				headers, _, err = svc.buildOpenAIWSHeaders(
					context.Background(),
					c,
					account,
					"test-token",
					OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
					true,
					"",
					"",
					"",
					"",
					"",
				)
				require.NoError(t, err)
			} else {
				var req *http.Request
				var err error
				if transport == "http-passthrough" {
					req, err = svc.buildUpstreamRequestOpenAIPassthrough(context.Background(), c, account, body, "test-token")
				} else {
					req, err = svc.buildUpstreamRequest(context.Background(), c, account, body, "test-token", true, "", true)
				}
				require.NoError(t, err)
				headers = req.Header
			}

			require.Equal(t, "tools", headers.Get("x-codex-exclude"))
			values := headers.Values("x-codex-exclude-stream-fields")
			require.Len(t, values, 1, "explicit empty opt-out header must stay present")
			require.Equal(t, "", values[0])
		})
	}
}

func TestCodex0174WSHandshakeCompatibilityIsolation(t *testing.T) {
	base := http.Header{}
	baseKey := normalizeOpenAIWSHandshakeCompatibility(nil, base)

	defaultExclude := http.Header{}
	defaultExclude.Set("x-codex-exclude", "tools,usage.attribution")
	defaultExcludeReordered := http.Header{}
	defaultExcludeReordered.Add("X-Codex-Exclude", " usage.attribution ")
	defaultExcludeReordered.Add("X-Codex-Exclude", "tools")
	retainAttribution := http.Header{}
	retainAttribution.Set("x-codex-exclude", "tools")

	require.NotEqual(t, baseKey, normalizeOpenAIWSHandshakeCompatibility(nil, defaultExclude))
	require.Equal(t,
		normalizeOpenAIWSHandshakeCompatibility(nil, defaultExclude),
		normalizeOpenAIWSHandshakeCompatibility(nil, defaultExcludeReordered),
	)
	require.NotEqual(t,
		normalizeOpenAIWSHandshakeCompatibility(nil, defaultExclude),
		normalizeOpenAIWSHandshakeCompatibility(nil, retainAttribution),
	)

	streamFields := http.Header{}
	streamFields.Set("x-codex-exclude-stream-fields", "delta.sequence_number,reasoning.added.encrypted_content")
	streamFieldsReordered := http.Header{}
	streamFieldsReordered.Set("X-Codex-Exclude-Stream-Fields", "reasoning.added.encrypted_content, delta.sequence_number")
	streamFieldsOptOut := http.Header{}
	streamFieldsOptOut.Set("x-codex-exclude-stream-fields", "")

	require.Equal(t,
		normalizeOpenAIWSHandshakeCompatibility(nil, streamFields),
		normalizeOpenAIWSHandshakeCompatibility(nil, streamFieldsReordered),
	)
	require.NotEqual(t, baseKey, normalizeOpenAIWSHandshakeCompatibility(nil, streamFields))
	require.NotEqual(t, baseKey, normalizeOpenAIWSHandshakeCompatibility(nil, streamFieldsOptOut))
	require.NotEqual(t,
		normalizeOpenAIWSHandshakeCompatibility(nil, streamFields),
		normalizeOpenAIWSHandshakeCompatibility(nil, streamFieldsOptOut),
	)

	memgen := http.Header{}
	memgen.Set("x-openai-memgen-request", "true")
	require.NotEqual(t, baseKey, normalizeOpenAIWSHandshakeCompatibility(nil, memgen))

	timing := http.Header{}
	timing.Set("x-responsesapi-include-timing-metrics", "true")
	require.NotEqual(t, baseKey, normalizeOpenAIWSHandshakeCompatibility(nil, timing))
}

func TestCodex0174AlphaSearchStripsResponsesHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("X-Codex-Exclude", "tools,usage.attribution")
	h.Set("X-Codex-Exclude-Stream-Fields", "delta.sequence_number,reasoning.added.encrypted_content")
	h.Set("X-Openai-Memgen-Request", "true")
	h.Set("X-Responsesapi-Include-Timing-Metrics", "true")
	h.Set("X-Codex-Turn-Metadata", `{"turn_id":"keep"}`)

	stripOpenAIAlphaSearchResponsesHeaders(h)

	require.Empty(t, h.Values("X-Codex-Exclude"))
	require.Empty(t, h.Values("X-Codex-Exclude-Stream-Fields"))
	require.Empty(t, h.Values("X-Openai-Memgen-Request"))
	require.Empty(t, h.Values("X-Responsesapi-Include-Timing-Metrics"))
	require.Equal(t, `{"turn_id":"keep"}`, h.Get("X-Codex-Turn-Metadata"))
}

func TestCodex0174WSV2ForwardsReasoningIncludedHandshakeHeader(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stream      bool
		forceRemove bool
		wantHeader  string
	}{
		{name: "stream_default_filter", stream: true, wantHeader: "true"},
		{name: "non_stream_default_filter", stream: false, wantHeader: "true"},
		{name: "stream_force_removed", stream: true, forceRemove: true, wantHeader: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			headersCh := make(chan http.Header, 1)
			upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
			wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				headersCh <- cloneHeader(r.Header)
				respHeader := http.Header{}
				respHeader.Set("X-Reasoning-Included", "true")
				conn, err := upgrader.Upgrade(w, r, respHeader)
				if err != nil {
					t.Errorf("upgrade websocket failed: %v", err)
					return
				}
				defer func() {
					_ = conn.Close()
				}()

				var request map[string]any
				if err := conn.ReadJSON(&request); err != nil {
					t.Errorf("read ws request failed: %v", err)
					return
				}
				// Verify the gateway still succeeds when stream deltas omit sequence_number
				// and preliminary reasoning items omit encrypted_content.
				if err := conn.WriteJSON(map[string]any{
					"type": "response.output_item.added",
					"item": map[string]any{
						"id":   "rs_1",
						"type": "reasoning",
					},
				}); err != nil {
					t.Errorf("write output_item.added failed: %v", err)
					return
				}
				if err := conn.WriteJSON(map[string]any{
					"type":  "response.output_text.delta",
					"delta": "hello",
				}); err != nil {
					t.Errorf("write output_text.delta failed: %v", err)
					return
				}
				if err := conn.WriteJSON(map[string]any{
					"type": "response.completed",
					"response": map[string]any{
						"id":     "resp_reasoning_1",
						"object": "response",
						"status": "completed",
						"model":  "gpt-5.1",
						"output": []any{},
						"usage": map[string]any{
							"input_tokens":  10,
							"output_tokens": 5,
							"total_tokens":  15,
						},
					},
				}); err != nil {
					t.Errorf("write response.completed failed: %v", err)
					return
				}
			}))
			defer wsServer.Close()

			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 0
			cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0

			svc := &OpenAIGatewayService{
				cfg:              cfg,
				httpUpstream:     &httpUpstreamRecorder{},
				cache:            &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
				toolCorrector:    NewCodexToolCorrector(),
			}
			if tc.forceRemove {
				svc.responseHeaderFilter = responseheaders.CompileHeaderFilter(config.ResponseHeaderConfig{
					Enabled:     true,
					ForceRemove: []string{"x-reasoning-included"},
				})
			}

			account := &Account{
				ID:          401,
				Name:        "openai-reasoning-included",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
				Concurrency: 1,
				Credentials: map[string]any{
					"api_key":  "sk-test",
					"base_url": wsServer.URL,
				},
				Extra: map[string]any{
					"responses_websockets_v2_enabled": true,
				},
			}
			streamLiteral := "false"
			if tc.stream {
				streamLiteral = "true"
			}
			reqBody := []byte(`{"model":"gpt-5.1","stream":` + streamLiteral + `,"input":[{"type":"input_text","text":"hello"}]}`)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
			c.Request.Header.Set("x-codex-exclude", "tools,usage.attribution")
			c.Request.Header.Set("x-codex-exclude-stream-fields", "delta.sequence_number,reasoning.added.encrypted_content")

			res, err := svc.Forward(context.Background(), c, account, reqBody)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, 10, res.Usage.InputTokens)
			require.Equal(t, 5, res.Usage.OutputTokens)
			require.Equal(t, tc.wantHeader, rec.Header().Get("X-Reasoning-Included"))

			upstreamHeaders := <-headersCh
			require.Equal(t, "tools,usage.attribution", upstreamHeaders.Get("X-Codex-Exclude"))
			require.Equal(t, "delta.sequence_number,reasoning.added.encrypted_content", upstreamHeaders.Get("X-Codex-Exclude-Stream-Fields"))
		})
	}
}
