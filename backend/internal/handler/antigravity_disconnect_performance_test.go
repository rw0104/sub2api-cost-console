//go:build unit && antigravity_perf

package handler

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type agDisconnectSlots struct {
	fakeConcurrencyCache
	acquired atomic.Int64
	released atomic.Int64
}

func (slots *agDisconnectSlots) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	slots.acquired.Add(1)
	return true, nil
}

func (slots *agDisconnectSlots) ReleaseAccountSlot(context.Context, int64, string) error {
	slots.released.Add(1)
	return nil
}

type agDisconnectBody struct {
	io.ReadCloser
	closed chan struct{}
}

func (body *agDisconnectBody) Close() error {
	err := body.ReadCloser.Close()
	close(body.closed)
	return err
}

type agDisconnectTransport struct {
	service.HTTPUpstream
	peer   *httptest.Server
	closed chan struct{}
	calls  atomic.Int64
}

func (u *agDisconnectTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if u.calls.Add(1) != 1 {
		_ = req.Body.Close()
		return nil, fmt.Errorf("unexpected replay")
	}
	// Preserve the real upstream request context. This local peer receives no
	// Authorization header and cannot be selected from a client request.
	local, err := http.NewRequestWithContext(req.Context(), req.Method, u.peer.URL, req.Body)
	if err != nil {
		return nil, err
	}
	resp, err := u.peer.Client().Do(local)
	if err != nil {
		return nil, err
	}
	resp.Body = &agDisconnectBody{ReadCloser: resp.Body, closed: u.closed}
	return resp, nil
}

// This opt-in test crosses two real loopback HTTP connections. Closing the
// client stream must release the selected account's permit, cancel the stalled
// upstream, close its response body, and return from the real Gemini handler.
func TestAntigravityNativeDisconnectResourceRelease(t *testing.T) {
	gin.SetMode(gin.TestMode)
	peerCancelled := make(chan struct{})
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Request-Id", "synthetic-disconnect")
		_, _ = io.WriteString(w, `data: {"response":{"candidates":[{"content":{"parts":[{"text":"first-content"}]}}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":1}}}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(peerCancelled)
		case <-time.After(8 * time.Second):
		}
	}))
	defer peer.Close()
	transport := &agDisconnectTransport{peer: peer, closed: make(chan struct{})}
	cfg := &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 10}}
	const model = "gemini-2.5-flash"
	// Price the exact streamed model locally so the interrupted response goes
	// through normal cost calculation. No remote sync or external ledger.
	cfg.Pricing.DataDir = t.TempDir()
	cfg.Default.RateMultiplier = 1
	prices := fmt.Sprintf(`{%q:{"litellm_provider":"gemini","mode":"chat","input_cost_per_token":0.000001,"output_cost_per_token":0.000002}}`, model)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Pricing.DataDir, "model_pricing.json"), []byte(prices), 0o600))
	pricing := service.NewPricingService(cfg, nil)
	require.NoError(t, pricing.Initialize())
	defer pricing.Stop()
	require.NotNil(t, pricing.GetModelPricing(model))
	groupID := int64(901)
	group := &service.Group{ID: groupID, Hydrated: true, Status: service.StatusActive, Platform: service.PlatformGemini, RateMultiplier: 1}
	account := &service.Account{
		ID: 902, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Type: service.AccountTypeOAuth, Platform: service.PlatformAntigravity,
		GroupIDs: []int64{groupID}, AccountGroups: []service.AccountGroup{{AccountID: 902, GroupID: groupID}},
		Extra: map[string]any{"mixed_scheduling": true},
		Credentials: map[string]any{
			"access_token": "synthetic", "project_id": "synthetic-project",
			"model_mapping": map[string]any{model: model},
		},
	}
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil)
	usage := &agInterruptedUsageRepo{openAIWSUsageHandlerUsageLogRepoStub: &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}}
	billing := &compatStreamUsageBillingRepo{}
	cache := service.NewBillingCacheService(newHandlerInflightCache(100), nil, nil, nil, nil, nil, cfg, nil)
	defer cache.Stop()
	slots := &agDisconnectSlots{}
	concurrency := service.NewConcurrencyService(slots)
	gateway := service.NewGatewayService(
		nil, &fakeGroupRepo{group: group}, usage, billing, nil, nil, nil, nil, cfg,
		snapshot, concurrency, service.NewBillingService(cfg, pricing), nil, nil, nil, transport,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	ag := service.NewAntigravityGatewayService(nil, nil, snapshot,
		service.NewAntigravityTokenProvider(&agInterruptedAccountRepo{}, nil, nil),
		nil, transport, service.NewSettingService(nil, cfg), nil)
	h := &GatewayHandler{
		gatewayService: gateway, antigravityGatewayService: ag, cfg: cfg, billingCacheService: cache,
		concurrencyHelper:        NewConcurrencyHelper(concurrency, SSEPingFormatClaude, 0),
		maxAccountSwitchesGemini: 2,
	}
	handlerDone := make(chan struct{})
	router := gin.New()
	router.POST("/v1beta/models/*modelAction", func(c *gin.Context) {
		defer close(handlerDone)
		key := &service.APIKey{ID: 903, UserID: 904, User: &service.User{ID: 904, Balance: 100}, Group: group, GroupID: &groupID}
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 904})
		h.GeminiV1BetaModels(c)
	})
	server := httptest.NewServer(router)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1beta/models/"+model+":streamGenerateContent",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, line, "first-content")
	require.EqualValues(t, 1, slots.acquired.Load())
	require.Zero(t, slots.released.Load())
	started := time.Now()
	cancel()
	_ = resp.Body.Close()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for _, pending := range []struct {
		name string
		done <-chan struct{}
	}{
		{"upstream cancellation", peerCancelled},
		{"body close", transport.closed},
		{"handler exit", handlerDone},
	} {
		select {
		case <-pending.done:
		case <-deadline.C:
			t.Fatalf("%s did not complete within two seconds of client cancellation", pending.name)
		}
	}
	elapsed := time.Since(started)
	require.Less(t, elapsed, 2*time.Second)
	require.EqualValues(t, 1, slots.released.Load())
	require.EqualValues(t, 1, transport.calls.Load())
	require.Len(t, usage.evidence, 1)
	require.Equal(t, service.AntigravityUsagePartial, usage.evidence[0].State)
	require.Len(t, usage.created, 1)
	row := <-usage.created
	require.Equal(t, 8, row.InputTokens)
	require.Equal(t, 1, row.OutputTokens)
	require.InDelta(t, 0.000010, row.ActualCost, 1e-12)
	require.Len(t, billing.commands, 1)
	require.Equal(t, row.RequestID, billing.commands[0].RequestID)
	require.InDelta(t, row.ActualCost, billing.commands[0].BalanceCost, 1e-12)
	t.Logf("disconnect_to_release_ms=%.6f upstream_calls=%d permits_acquired=%d permits_released=%d partial_cost=%.6f billing_commands=%d",
		float64(elapsed)/float64(time.Millisecond), transport.calls.Load(), slots.acquired.Load(), slots.released.Load(),
		row.ActualCost, len(billing.commands))
}
