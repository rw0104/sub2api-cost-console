//go:build unit

package service

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Pause the very first SSE write and count delivered frames without retaining
// the output stream in the recorder.
type antigravityPausedSSEWriter struct {
	gin.ResponseWriter
	paused chan struct{}
	resume chan struct{}
	frames int
}

func (w *antigravityPausedSSEWriter) Write(p []byte) (int, error) {
	if w.frames == 0 && bytes.HasPrefix(p, []byte("data: ")) {
		close(w.paused)
		<-w.resume
	}
	w.frames += bytes.Count(p, []byte("data: "))
	return len(p), nil
}

func TestAntigravityGeminiSlowConsumerBoundsUpstreamReadAhead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			frameCount = 64
			queueBytes = 8 << 10
		)
		svc := newAntigravityTestService(&config.Config{Gateway: config.GatewayConfig{
			MaxLineSize: 64 << 10, SSEQueueMaxBytes: queueBytes,
		}})
		c, _ := newAntigravityCompatContext(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent", nil)
		writer := &antigravityPausedSSEWriter{
			ResponseWriter: c.Writer, paused: make(chan struct{}), resume: make(chan struct{}),
		}
		c.Writer = writer
		resume := sync.OnceFunc(func() { close(writer.resume) })
		defer resume()

		// MultiReader returns at most one frame per Read. A scanner read cannot
		// pull unrelated frames into its own buffer and obscure queue growth.
		frame := `data: {"response":{"candidates":[{"content":{"parts":[{"text":"` +
			strings.Repeat("x", 32<<10) + `"}]}}]}}` + "\n\n"
		last := `data: {"response":{"candidates":[{"content":{"parts":[{"text":"end"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}}` + "\n\n"
		chunks := make([]io.Reader, 0, frameCount+1)
		for range frameCount {
			chunks = append(chunks, strings.NewReader(frame))
		}
		chunks = append(chunks, strings.NewReader(last))
		total := int64(frameCount*len(frame) + len(last))
		body := &io.LimitedReader{R: io.MultiReader(chunks...), N: total}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body)}
		var result *antigravityStreamResult
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			result, err = svc.handleGeminiStreamingResponse(c, resp, time.Now())
		}()

		// Wait until both the handler and its scanner are durably blocked.
		// Oversized frames occupy the whole byte budget alone, so at most
		// one is being written, one is queued and one is waiting to enqueue.
		synctest.Wait()
		select {
		case <-writer.paused:
		default:
			t.Fatal("handler never reached the first downstream data write")
		}
		read := total - body.N
		require.GreaterOrEqual(t, read, int64(len(frame)))
		require.LessOrEqual(t, read, int64(3*len(frame)), "scanner read past the bounded queue")
		require.Zero(t, writer.frames)

		resume()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("stream did not drain after the downstream writer resumed")
		}
		require.NoError(t, err)
		require.NotNil(t, result)
		require.False(t, result.clientDisconnect)
		require.Zero(t, body.N)
		require.Equal(t, frameCount+1, writer.frames)
		require.NotNil(t, result.usage)
		require.Equal(t, 8, result.usage.InputTokens)
		require.Equal(t, 3, result.usage.OutputTokens)
		t.Logf("paused_read_bytes=%d max_paused_bytes=%d total_bytes=%d queue_bytes=%d delivered_frames=%d",
			read, 3*len(frame), total, queueBytes, writer.frames)
	})
}
