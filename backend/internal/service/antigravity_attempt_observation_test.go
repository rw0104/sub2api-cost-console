//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestAntigravityDispatchCorrelation(t *testing.T) {
	core, events := observer.New(zap.DebugLevel)
	ctx := logger.IntoContext(context.Background(), zap.New(core).With(zap.String("request_id", "same-request")))
	upstream := &antigravityAttemptTransport{do: func(_ *http.Request, n int) (*http.Response, error) {
		if n == 1 {
			return geminiPolicyResponse(503, "PRIVATE_CONTENT"), nil
		}
		return geminiPolicyResponse(200, "PRIVATE_CONTENT"), nil
	}}
	p := antigravityAttemptFixture(upstream)
	p.c.Request = p.c.Request.WithContext(ctx)
	p.account = quotaProtectedAccount("observe")
	p.requestedModel = "gemini-alias"
	p.accessToken = "PRIVATE_ACCESS"
	p.proxyURL = "PRIVATE_PROXY"
	p.body = []byte(`{"model":"gemini-3-flash","request":{"prompt":"PRIVATE_PROMPT"}}`)
	p.isStickySession = true
	for i := 0; i < 5; i++ {
		switch i {
		case 2:
			p.account.ID++
		case 3:
			p.dispatchReason = "credits"
		case 4:
			p.dispatchReason = "configured_fallback"
		}
		req := httptest.NewRequest(http.MethodPost, "https://example.invalid", bytes.NewReader(p.body))
		res, err := antigravityBudgetFor(p.ctx, p.c).send(p, req, false)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
	}
	logged := events.FilterMessage("antigravity_dispatch").All()
	require.Len(t, logged, 5)
	for i, selection := range []string{"sticky", "retry", "account_switch", "credits", "configured_fallback"} {
		fields := logged[i].ContextMap()
		require.EqualValues(t, i+1, fields["attempt"])
		require.Equal(t, selection, fields["selection"])
		require.Equal(t, "same-request", fields["request_id"])
		require.Equal(t, "v1/observe/10/20/600", fields["quota_policy"])
		require.Equal(t, "gemini-3-flash", fields["resolved_model"])
		encoded, err := json.Marshal(fields)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "PRIVATE_")
	}
	require.Equal(t, "upstream_error", logged[0].ContextMap()["outcome"])
	require.Equal(t, "accepted", logged[1].ContextMap()["outcome"])
}
