package service

import (
	"context"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSPassthroughImageTerminalReplayDoesNotBillTextTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	upstream := newStagedPassthroughConn()
	results := make(chan *OpenAIForwardResult, 4)
	hooks := &OpenAIWSIngressHooks{
		AfterTurn: func(_ int, result *OpenAIForwardResult, err error) {
			if err == nil {
				results <- result
			}
		},
	}
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
	server, _ := startPassthroughHookRecordingServer(t, ctx, svc, passthroughLifecycleAccount(), hooks)
	defer server.Close()
	client := dialPassthroughLifecycleClientWithPayload(t, server,
		`{"type":"response.create","model":"gpt-5.1","tools":[{"type":"image_generation"}],"input":"draw"}`)
	defer func() { _ = client.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)

	send := func(frame string) {
		t.Helper()
		upstream.Send(frame)
		got, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(got, "type").String())
	}
	// Both copies reach the client. Only the first can settle an image.
	const image = `{"type":"response.completed","response":{"id":"resp_repeat","output":[{"type":"image_generation_call","id":"img_1","status":"completed","size":"1024x1024","result":"AAA"}],"usage":{"input_tokens":1,"output_tokens":2}}}`
	send(image)
	send(image)
	require.Len(t, results, 1)
	first := <-results
	require.Equal(t, 1, first.ImageCount)
	require.Equal(t, []string{"1024x1024"}, first.ImageOutputSizes)

	// An explicit new request allows the provider to reuse its response ID.
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"hello"}`)))
	requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	send(`{"type":"response.completed","response":{"id":"resp_repeat","output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":3,"output_tokens":4}}}`)
	require.Len(t, results, 1)
	second := <-results
	require.Equal(t, 3, second.Usage.InputTokens)
	require.Zero(t, second.ImageCount)
	require.Empty(t, second.ImageOutputSizes)
}
