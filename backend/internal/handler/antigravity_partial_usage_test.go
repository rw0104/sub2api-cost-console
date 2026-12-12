//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type agInterruptedAccountRepo struct{ service.AccountRepository }

func (*agInterruptedAccountRepo) CheckAntigravityManagerEligibility(context.Context, int64) (bool, bool, error) {
	return false, true, nil
}

type agInterruptedUsageRepo struct {
	*openAIWSUsageHandlerUsageLogRepoStub
	evidence []service.AntigravityUsageEvidence
}

func (r *agInterruptedUsageRepo) RecordAntigravityUsageEvidence(_ context.Context, evidence service.AntigravityUsageEvidence) error {
	r.evidence = append(r.evidence, evidence)
	return nil
}

type agInterruptedUpstream struct {
	service.HTTPUpstream
	event string
	calls int
}

func (u *agInterruptedUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.calls++
	body := io.MultiReader(strings.NewReader(u.event), iotest.ErrReader(io.ErrUnexpectedEOF))
	return &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": {"text/event-stream"},
			"X-Request-Id": {"ag-partial-request"},
		},
		Body: io.NopCloser(body),
	}, nil
}

// Both endpoints can select an Antigravity OAuth account via mixed Gemini
// scheduling. Drive the real scheduler, ForwardGemini, and billing pipeline.
func TestAntigravityInterruptedGeminiHandlersRetainUsageExactlyOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, endpoint := range []string{"gemini", "messages"} {
		for _, tc := range []struct {
			name     string
			metadata string
			state    service.AntigravityUsageState
		}{
			{"partial", `,"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40,"candidatesTokenCount":5,"thoughtsTokenCount":3}`, service.AntigravityUsagePartial},
			{"missing", "", service.AntigravityUsagePending},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				cfg := &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 5}}
				groupID := int64(901)
				group := &service.Group{ID: groupID, Hydrated: true, Status: service.StatusActive, Platform: service.PlatformGemini, RateMultiplier: 1}
				const model = "gemini-2.5-flash"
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
				t.Cleanup(cache.Stop)
				upstream := &agInterruptedUpstream{event: `data: {"response":{"candidates":[{"content":{"parts":[{"text":"first-content"}]}}]` + tc.metadata + `}}` + "\n\n"}
				gateway := service.NewGatewayService(
					nil, &fakeGroupRepo{group: group}, usage, billing, nil, nil, nil, nil, cfg,
					snapshot, nil, service.NewBillingService(cfg, nil), nil, nil, nil, upstream,
					&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				)
				ag := service.NewAntigravityGatewayService(nil, nil, snapshot,
					service.NewAntigravityTokenProvider(&agInterruptedAccountRepo{}, nil, nil),
					nil, upstream, service.NewSettingService(nil, cfg), nil)
				h := &GatewayHandler{
					gatewayService: gateway, antigravityGatewayService: ag, cfg: cfg, billingCacheService: cache,
					concurrencyHelper:        NewConcurrencyHelper(service.NewConcurrencyService(&fakeConcurrencyCache{}), SSEPingFormatClaude, 0),
					maxAccountSwitchesGemini: 2,
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				key := &service.APIKey{ID: 903, UserID: 904, User: &service.User{ID: 904, Balance: 100}, Group: group, GroupID: &groupID}
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 904})
				const action = model + ":streamGenerateContent"
				body := `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
				path := "/v1beta/models/" + action
				if endpoint == "messages" {
					body = `{"model":"gemini-2.5-flash","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
					path = "/v1/messages"
				}
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				if endpoint == "messages" {
					h.Messages(c)
				} else {
					c.Params = gin.Params{{Key: "modelAction", Value: "/" + action}}
					h.GeminiV1BetaModels(c)
				}

				require.Equal(t, 1, upstream.calls, rec.Body.String())
				require.Equal(t, 1, strings.Count(rec.Body.String(), "first-content"))
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: error"), "exactly one terminal frame")
				require.Len(t, usage.evidence, 1)
				require.Equal(t, tc.state, usage.evidence[0].State)
				require.Equal(t, account.ID, usage.evidence[0].AccountID)
				require.Equal(t, key.ID, usage.evidence[0].APIKeyID)
				if tc.state == service.AntigravityUsagePending {
					require.Empty(t, billing.commands)
					require.Empty(t, usage.created)
					return
				}
				require.Len(t, billing.commands, 1)
				require.Len(t, usage.created, 1)
				log := <-usage.created
				require.Equal(t, usage.evidence[0].RequestID, log.RequestID)
				require.Equal(t, 60, log.InputTokens)
				require.Equal(t, 40, log.CacheReadTokens)
				require.Equal(t, 8, log.OutputTokens)
				require.True(t, log.Stream)
			})
		}
	}
}
