//go:build unit && antigravity_perf

package service

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Opt-in load test. Both cohorts run concurrently to share host conditions.
// Each worker owns one account projection, provider, and synthetic transport.
// No database, external service, user credential, or billable request is used.
const (
	quotaPerfWorkers  = 100
	quotaPerfDuration = 10 * time.Minute
	quotaPerfDelay    = 500 * time.Millisecond
	quotaPerfModel    = "gemini-3.1-pro-high"
	quotaPerfBody     = `{"model":"gemini-3.1-pro-high","input":"local fixture","stream":true}`
)

type quotaPerfUpstream struct {
	HTTPUpstream
	started time.Time
	preSend time.Duration
	calls   int
	active  *atomic.Int64
	peak    *atomic.Int64
}

func (u *quotaPerfUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.preSend = time.Since(u.started)
	u.calls++
	request, err := readUpstreamRequestBody(req)
	_ = req.Body.Close()
	if err != nil || accountID <= 0 || gjson.GetBytes(request, "model").String() != quotaPerfModel {
		return nil, fmt.Errorf("unexpected outbound request")
	}
	active := u.active.Add(1)
	defer u.active.Add(-1)
	for peak := u.peak.Load(); active > peak && !u.peak.CompareAndSwap(peak, active); peak = u.peak.Load() {
	}
	timer := time.NewTimer(quotaPerfDelay)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-timer.C:
		return antigravityCompatSuccessResponse(), nil
	}
}

type quotaPerfSample struct {
	mode       string
	decisions  []time.Duration
	beforeSend []time.Duration
	successes  int
	failures   int
	sends      int
}

func quotaPerfAccount(mode string) *Account {
	account := newAntigravityCompatAccount(AccountTypeOAuth)
	account.Schedulable = true
	account.Credentials["expires_at"] = time.Now().Add(time.Hour).Unix()
	account.Extra = map[string]any{
		AntigravityQuotaProtectionKey: map[string]any{
			"mode": mode, "reserve_percent": 10, "resume_percent": 20, "max_age_seconds": 1800,
		},
		AntigravityQuotaSnapshotKey: map[string]any{
			"observed_at": time.Now().UTC().Format(time.RFC3339Nano),
			"models":      map[string]any{quotaPerfModel: map[string]any{"remaining_percent": 65}},
			"groups": map[string]any{"gemini": map[string]any{
				"5h": map[string]any{"remaining_percent": 40}, "weekly": map[string]any{"remaining_percent": 32},
			}},
		},
	}
	return account
}

func quotaPerfGateway(account *Account, upstream HTTPUpstream) *AntigravityGatewayService {
	repo := &antigravityManagedRefreshRepo{account: snapshotOAuthRefreshAccount(account), managed: true, allowed: true}
	gateway := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, upstream)
	gateway.tokenProvider = NewAntigravityTokenProvider(repo, nil, nil)
	return gateway
}

func quotaPerfCall(account *Account, gateway *AntigravityGatewayService, upstream *quotaPerfUpstream) (time.Duration, bool) {
	body := []byte(quotaPerfBody)
	c, recorder := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)
	ctx := c.Request.Context()
	previous := upstream.calls
	upstream.started = time.Now()
	eligible := account.IsSchedulableForModelWithContext(ctx, quotaPerfModel)
	decision := time.Since(upstream.started)
	if !eligible {
		return decision, false
	}
	result, err := gateway.ForwardAsResponses(ctx, c, account, body, nil)
	return decision, err == nil && result != nil && result.AntigravityUsageState == AntigravityUsageActual &&
		result.Usage.InputTokens == 8 && result.Usage.OutputTokens == 3 &&
		result.UpstreamModel == quotaPerfModel && upstream.calls == previous+1 &&
		recorder.Code == http.StatusOK && strings.Contains(recorder.Body.String(), "response.completed")
}

func quotaPerfP95(samples []time.Duration) float64 {
	slices.Sort(samples)
	return float64(samples[(len(samples)*95+99)/100-1]) / float64(time.Millisecond)
}

func TestAntigravityQuotaPerformance(t *testing.T) {
	gin.SetMode(gin.TestMode)
	modes := []string{"off", "enforce"}
	// Prove the enabled arm actually blocks the same model on a low reading.
	for _, mode := range modes {
		account := quotaPerfAccount(mode)
		upstream := &quotaPerfUpstream{active: &atomic.Int64{}, peak: &atomic.Int64{}}
		gateway := quotaPerfGateway(account, upstream)
		_, ok := quotaPerfCall(account, gateway, upstream)
		require.True(t, ok, "warm-up failed for %s", mode)
		models := account.Extra[AntigravityQuotaSnapshotKey].(map[string]any)["models"].(map[string]any)
		models[quotaPerfModel] = map[string]any{"remaining_percent": 5}
		require.Equal(t, mode == "off", account.IsSchedulableForModel(quotaPerfModel))
	}
	ready := sync.WaitGroup{}
	ready.Add(len(modes) * quotaPerfWorkers)
	start := make(chan struct{})
	var deadline time.Time
	results := make(chan quotaPerfSample, len(modes)*quotaPerfWorkers)
	var active, peak [2]atomic.Int64
	var progress [2]atomic.Int64
	for arm, mode := range modes {
		for range quotaPerfWorkers {
			go func() {
				account := quotaPerfAccount(mode)
				upstream := &quotaPerfUpstream{active: &active[arm], peak: &peak[arm]}
				gateway := quotaPerfGateway(account, upstream)
				out := quotaPerfSample{mode: mode}
				ready.Done()
				<-start
				for time.Now().Before(deadline) {
					decision, ok := quotaPerfCall(account, gateway, upstream)
					if !ok {
						out.failures++
						break
					}
					if time.Now().Before(deadline) {
						out.successes++
						progress[arm].Add(1)
						out.decisions = append(out.decisions, decision)
						out.beforeSend = append(out.beforeSend, upstream.preSend)
					}
				}
				out.sends = upstream.calls
				results <- out
			}()
		}
	}
	ready.Wait()
	begin := time.Now()
	deadline = begin.Add(quotaPerfDuration)
	close(start)
	t.Logf("started=%s concurrency_per_arm=%d duration=%s synthetic_latency=%s", begin.UTC().Format(time.RFC3339), quotaPerfWorkers, quotaPerfDuration, quotaPerfDelay)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	totals := map[string]*quotaPerfSample{"off": {}, "enforce": {}}
	for completed := 0; completed < len(modes)*quotaPerfWorkers; {
		select {
		case <-ticker.C:
			t.Logf("elapsed=%s off=%d enforce=%d", time.Since(begin).Round(time.Second), progress[0].Load(), progress[1].Load())
		case result := <-results:
			total := totals[result.mode]
			total.successes += result.successes
			total.failures += result.failures
			total.sends += result.sends
			total.decisions = append(total.decisions, result.decisions...)
			total.beforeSend = append(total.beforeSend, result.beforeSend...)
			completed++
		}
	}
	for arm, mode := range modes {
		total := totals[mode]
		require.Zero(t, total.failures)
		require.EqualValues(t, quotaPerfWorkers, peak[arm].Load())
		require.Zero(t, active[arm].Load())
		require.NotEmpty(t, total.decisions)
		t.Logf("mode=%s peak=%d completed=%d sends_including_drain=%d failures=%d rps=%.6f decision_p95_ms=%.6f pre_send_p95_ms=%.6f",
			mode, peak[arm].Load(), total.successes, total.sends, total.failures,
			float64(total.successes)/quotaPerfDuration.Seconds(), quotaPerfP95(total.decisions), quotaPerfP95(total.beforeSend))
	}
	off, enforce := totals["off"], totals["enforce"]
	drop := 100 * (1 - float64(enforce.successes)/float64(off.successes))
	delta := quotaPerfP95(enforce.decisions) - quotaPerfP95(off.decisions)
	preSendDelta := quotaPerfP95(enforce.beforeSend) - quotaPerfP95(off.beforeSend)
	t.Logf("throughput_drop_pct=%.6f decision_p95_delta_ms=%.6f pre_send_p95_delta_ms=%.6f", drop, delta, preSendDelta)
	require.LessOrEqual(t, drop, 5.0)
	require.LessOrEqual(t, delta, 10.0)
	require.LessOrEqual(t, preSendDelta, 10.0)
}
