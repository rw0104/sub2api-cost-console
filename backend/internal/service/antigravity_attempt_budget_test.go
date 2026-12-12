//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type antigravityAttemptTransport struct {
	HTTPUpstream
	calls int
	do    func(*http.Request, int) (*http.Response, error)
}

func (s *antigravityAttemptTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	s.calls++
	defer req.Body.Close()
	return s.do(req, s.calls)
}

func antigravityAttemptFixture(upstream HTTPUpstream) antigravityRetryLoopParams {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	return antigravityRetryLoopParams{
		ctx: c.Request.Context(), c: c,
		account: &Account{ID: 1, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Concurrency: 1},
		body:    []byte("{}"), action: "streamGenerateContent", accessToken: "synthetic-only", httpUpstream: upstream,
	}
}

func TestAntigravityAttemptBudgetUnknownOutcomeStopsAcrossAccounts(t *testing.T) {
	for _, failure := range []string{"nil_response", "untraced_eof", "wrote_headers", "body_write_failed", "response_received"} {
		t.Run(failure, func(t *testing.T) {
			upstream := &antigravityAttemptTransport{do: func(req *http.Request, _ int) (*http.Response, error) {
				trace := httptrace.ContextClientTrace(req.Context())
				require.NotNil(t, trace)
				switch failure {
				case "nil_response":
					return nil, nil
				case "untraced_eof":
					return nil, io.ErrUnexpectedEOF
				case "wrote_headers":
					trace.WroteHeaders()
				case "body_write_failed":
					trace.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrUnexpectedEOF})
				case "response_received":
					trace.GotFirstResponseByte()
				}
				// Evidence of a write overrides an otherwise retryable dial error.
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: io.EOF}
			}}
			p := antigravityAttemptFixture(upstream)
			svc := &AntigravityGatewayService{}
			for _, accountID := range []int64{1, 2} {
				p.account.ID = accountID
				result, err := svc.antigravityRetryLoop(p)
				require.ErrorIs(t, err, errAntigravityOutcomeUnknown)
				require.Nil(t, result)
				var failover *UpstreamFailoverError
				require.False(t, errors.As(err, &failover))
			}
			require.Equal(t, 1, upstream.calls)
		})
	}
}

func TestAntigravityAttemptBudgetAllowsProvenDialFailure(t *testing.T) {
	upstream := &antigravityAttemptTransport{do: func(_ *http.Request, attempt int) (*http.Response, error) {
		if attempt == 1 {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: io.EOF}
		}
		return geminiPolicyResponse(http.StatusOK, "synthetic-sse"), nil
	}}
	p := antigravityAttemptFixture(upstream)
	res, err := (&AntigravityGatewayService{}).antigravityRetryLoop(p)
	require.NoError(t, err)
	require.NoError(t, res.resp.Body.Close())
	require.Equal(t, 2, upstream.calls)
}

func TestAntigravityAttemptBudgetCapsRetriesAcrossLoopsAndCredits(t *testing.T) {
	upstream := &antigravityAttemptTransport{do: func(_ *http.Request, _ int) (*http.Response, error) {
		return geminiPolicyResponse(http.StatusOK, "ok"), nil
	}}
	p := antigravityAttemptFixture(upstream)
	svc := &AntigravityGatewayService{}
	for i := 0; i < antigravityRequestAttempts; i++ {
		p.account.ID++
		res, err := svc.antigravityRetryLoop(p)
		require.NoError(t, err)
		require.NoError(t, res.resp.Body.Close())
	}
	p.account.Extra = map[string]any{"allow_overages": true}
	response := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}}
	result := svc.handleSmartRetry(p, response, []byte(`{"error":{"message":"QUOTA_EXHAUSTED"}}`), "https://example.invalid", 0, nil)
	require.ErrorIs(t, result.err, errAntigravityAttemptLimit)
	require.Nil(t, result.switchError)
	require.Equal(t, antigravityRequestAttempts, upstream.calls)
}

func TestAntigravityAttemptBudgetCapacityCannotExtendNormalRetries(t *testing.T) {
	p := antigravityAttemptFixture(nil)
	budget := antigravityBudgetFor(p.ctx, p.c)
	for i := 0; i < antigravityCapacityAttempts; i++ {
		require.NoError(t, budget.admit(p.ctx, p.c, true, true, 0))
	}
	require.ErrorIs(t, budget.admit(p.ctx, p.c, true, true, 0), errAntigravityAttemptLimit)
	p = antigravityAttemptFixture(nil)
	budget = antigravityBudgetFor(p.ctx, p.c)
	for i := 0; i < antigravityRequestAttempts; i++ {
		require.NoError(t, budget.admit(p.ctx, p.c, true, true, 0))
	}
	require.ErrorIs(t, budget.admit(p.ctx, p.c, false, true, 0), errAntigravityAttemptLimit)
}

func TestAntigravityAttemptBudgetStopsBeforeWaitAndAfterCommit(t *testing.T) {
	p := antigravityAttemptFixture(nil)
	ctx, cancel := context.WithTimeout(p.ctx, 100*time.Millisecond)
	defer cancel()
	p.c.Request = p.c.Request.WithContext(ctx)
	budget := antigravityBudgetFor(context.WithoutCancel(ctx), p.c)
	require.ErrorIs(t, budget.wait(p.ctx, p.c, time.Second, false), context.DeadlineExceeded)

	p = antigravityAttemptFixture(nil)
	budget = antigravityBudgetFor(p.ctx, p.c)
	require.NoError(t, budget.admit(p.ctx, p.c, false, true, 0))
	_, _ = p.c.Writer.Write([]byte("data: first\n\n"))
	require.ErrorIs(t, budget.admit(p.ctx, p.c, false, true, 0), errAntigravityAlreadyCommitted)
	n := p.c.Writer.Size()
	err := (&AntigravityGatewayService{}).endAntigravityAttempt(p.c, errAntigravityAlreadyCommitted, true)
	require.ErrorIs(t, err, errAntigravityAlreadyCommitted)
	require.Equal(t, n, p.c.Writer.Size())

	p = antigravityAttemptFixture(nil)
	clientCtx, abort := context.WithCancel(p.ctx)
	p.c.Request = p.c.Request.WithContext(clientCtx)
	budget = antigravityBudgetFor(context.WithoutCancel(clientCtx), p.c)
	abort()
	require.ErrorIs(t, budget.wait(p.ctx, p.c, time.Second, false), context.Canceled)
}

func TestAntigravityAttemptBudgetFallbackUsesRemainingSlots(t *testing.T) {
	svc, account, upstream := geminiFallbackFixture(t, "gemini-fallback")
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
	c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1beta/models/public-alias:generateContent", body)
	budget := antigravityBudgetFor(c.Request.Context(), c)
	budget.attempts = antigravityRequestAttempts - 1
	result, err := svc.ForwardGemini(c.Request.Context(), c, account, "public-alias", "generateContent", false, body, false)
	require.ErrorIs(t, err, errAntigravityAttemptLimit)
	require.Nil(t, result)
	require.Equal(t, 1, upstream.callCount)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Equal(t, 1, strings.Count(recorder.Body.String(), "attempt limit reached"))
}

func TestAntigravityAttemptBudgetRepeatedBareLimitKeepsOneCooldownOwner(t *testing.T) {
	c := newBare429TestContext()
	require.True(t, claimBare429Cooldown(c, 5))
	out := runQuotaExhaustedLoop(t, c, bare429Account(9), bareAntigravity429Body, nil)
	require.NoError(t, out.err)
	require.Equal(t, http.StatusTooManyRequests, out.result.resp.StatusCode)
	require.NoError(t, out.result.resp.Body.Close())
	require.Equal(t, 1, out.calls)
	require.Zero(t, out.cooled)
}

func TestAntigravityAttemptBudgetDoesNotTruncateSuccessfulStream(t *testing.T) {
	var streamContext context.Context
	upstream := &antigravityAttemptTransport{do: func(req *http.Request, _ int) (*http.Response, error) {
		streamContext = req.Context()
		return geminiPolicyResponse(http.StatusOK, "body"), nil
	}}
	p := antigravityAttemptFixture(upstream)
	result, err := (&AntigravityGatewayService{}).antigravityRetryLoop(p)
	require.NoError(t, err)
	defer func() { _ = result.resp.Body.Close() }()
	budget := antigravityBudgetFor(p.ctx, p.c)
	budget.deadline = time.Now().Add(-time.Second)
	require.ErrorIs(t, budget.admit(p.ctx, p.c, false, true, 0), context.DeadlineExceeded)
	require.NoError(t, streamContext.Err())
	body, err := io.ReadAll(result.resp.Body)
	require.NoError(t, err)
	require.Equal(t, "body", string(body))
}
