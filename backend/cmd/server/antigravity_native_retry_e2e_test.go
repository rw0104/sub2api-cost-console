//go:build antigravity_native_e2e && antigravity_retry_e2e

package main

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Retain the production fixture's checks on every physical request, including
// the retry. Only the provider's response script and prices change.
type nativeRetryLedgerPeer struct {
	*nativeAntigravityUpstream
}

func (p *nativeRetryLedgerPeer) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	resp, err := p.nativeAntigravityUpstream.Do(req, proxy, accountID, concurrency)
	if err != nil {
		return nil, err
	}
	body := resp.Body.(*nativeTrackedBody)
	switch p.inferences.Load() {
	case 1:
		resp.StatusCode = http.StatusServiceUnavailable
		resp.Header.Set("Content-Type", "application/json")
		body.Reader = strings.NewReader(`{"error":{"code":503,"message":"synthetic temporary failure","status":"UNAVAILABLE"}}`)
		return resp, nil
	case 2, 3, 4, 5:
	default:
		_ = resp.Body.Close()
		return p.reject("unexpected replay of a delivered response")
	}

	stop := `,"finishReason":"STOP"`
	usage := `,"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40,"candidatesTokenCount":5,"thoughtsTokenCount":3,"totalTokenCount":108}`
	switch p.inferences.Load() {
	case 3:
		usage = ""
	case 4:
		stop = ""
		usage = `,"usageMetadata":{"promptTokenCount":11,"cachedContentTokenCount":3,"candidatesTokenCount":4,"thoughtsTokenCount":2,"totalTokenCount":17}`
	}
	event := fmt.Sprintf(`data: {"response":{"modelVersion":%q,"responseId":%q,"candidates":[{"content":{"role":"model","parts":[{"text":"native-ok"}]}%s}]%s}}`+"\n\n",
		nativeGeminiModel, resp.Header.Get("X-Request-ID"), stop, usage)
	body.Reader = strings.NewReader(event)
	if stop == "" {
		body.Reader = io.MultiReader(body.Reader, iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	return resp, nil
}

func (p *nativeRetryLedgerPeer) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(req, proxy, accountID, concurrency)
}

// Run as a separate process. The production fixture drains the process-wide
// operations log workers when its HTTP server stops.
func TestAntigravityNativeRetryLedgerE2E(t *testing.T) {
	const routeAlias = "claude-native-route"
	a := newNativeAntigravityApp(t, nativeGatewayFixtureOptions{
		pricingJSON: fmt.Sprintf(`{
			%q:{"input_cost_per_token":0.000017,"output_cost_per_token":0.000031,"cache_read_input_token_cost":0.000002,"litellm_provider":"anthropic","mode":"chat"},
			%q:{"input_cost_per_token":0.000017,"output_cost_per_token":0.000031,"cache_read_input_token_cost":0.000002,"litellm_provider":"anthropic","mode":"chat"},
			%q:{"input_cost_per_token":0.000002,"output_cost_per_token":0.000009,"cache_read_input_token_cost":0.0000005,"litellm_provider":"gemini","mode":"chat"}
		}`, routeAlias, nativeClaudeModel, nativeGeminiModel),
		wrapUpstream: func(u *nativeAntigravityUpstream) service.HTTPUpstream {
			return &nativeRetryLedgerPeer{nativeAntigravityUpstream: u}
		},
	})
	login := a.api("POST", "/auth/login", map[string]string{"email": nativeAdminEmail, "password": nativeAdminPassword}, 200)
	a.session = login.Get("access_token").String()
	require.NotEmpty(t, a.session)
	compliance := a.api("GET", "/admin/compliance", nil, 200)
	a.api("POST", "/admin/compliance/accept", map[string]string{"phrase": compliance.Get("ack_phrase_en").String(), "language": "en"}, 200)
	groupID, keyID, key := a.group("native-retry-ledger", [2]string{routeAlias, nativeGeminiModel})
	accountID := a.importAccount(groupID)
	// Both models have a price and are allowed. The administrator explicitly
	// maps the public name before verification. No channel price overrides it.
	a.api("PUT", fmt.Sprintf("/admin/accounts/%d", accountID), map[string]any{
		"credentials": map[string]any{"refresh_token": a.upstream.initial, "model_mapping": map[string]string{
			nativeClaudeModel: nativeGeminiModel, nativeGeminiModel: nativeGeminiModel,
		}},
	}, 200)
	lifecycle := fmt.Sprintf("/admin/accounts/%d/antigravity/", accountID)
	initial := a.api("GET", lifecycle+"verification", nil, 200)
	verified := a.api("POST", lifecycle+"verify", map[string]string{
		"operation_id": uuid.NewString(), "expected_updated_at": initial.Get("account_updated_at").String(),
	}, 200)
	require.True(t, verified.Get("can_activate").Bool(), verified.Get("reason").String())
	active := a.api("POST", lifecycle+"activate", map[string]string{
		"verification_id": verified.Get("verification_id").String(), "expected_updated_at": verified.Get("account_updated_at").String(),
	}, 200)
	require.Equal(t, "active_verified", active.Get("state").String())
	require.True(t, active.Get("schedulable").Bool())
	require.EqualValues(t, 4, a.upstream.closedBodies.Load())

	send := func(model string, stream bool) []byte {
		t.Helper()
		c := nativeGatewayCase{protocol: "messages", path: "/v1/messages", model: model, stream: stream}
		marker := "retry-ledger-" + uuid.NewString()
		payload, headers := c.request(key, marker)
		a.upstream.expect(nativeGeminiModel, marker)
		return a.request(http.MethodPost, c.path, payload, headers, http.StatusOK)
	}
	checkLedger := func(attempts, rows, pending, partial int, wantCost float64) {
		t.Helper()
		require.EventuallyWithT(t, func(check *assert.CollectT) {
			var logged, dedup, joined, unresolved, interrupted int
			var charged, balance float64
			err := a.db.QueryRow(`
				SELECT (SELECT count(*) FROM usage_logs WHERE api_key_id=$1),
				       (SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$1),
				       (SELECT count(*) FROM usage_logs u JOIN usage_billing_dedup d USING(request_id,api_key_id)
				          WHERE u.api_key_id=$1 AND u.user_id=$2 AND u.group_id=$3 AND u.account_id=$4 AND u.request_id<>''),
				       (SELECT count(*) FROM antigravity_usage_pending WHERE api_key_id=$1),
				       (SELECT count(*) FROM antigravity_usage_evidence WHERE api_key_id=$1 AND usage_state='partial'),
				       (SELECT COALESCE(sum(actual_cost),0) FROM usage_logs WHERE api_key_id=$1),
				       (SELECT balance FROM users WHERE id=$2)`, keyID, a.adminID, groupID, accountID).
				Scan(&logged, &dedup, &joined, &unresolved, &interrupted, &charged, &balance)
			require.NoError(check, err)
			require.Equal(check, []int{rows, rows, rows, pending, partial}, []int{logged, dedup, joined, unresolved, interrupted})
			require.InDelta(check, wantCost, charged, 1e-9)
			require.InDelta(check, 100-wantCost, balance, 1e-9)
			require.EqualValues(check, attempts, a.upstream.inferences.Load())
			require.EqualValues(check, 4+attempts, a.upstream.closedBodies.Load())
		}, 10*time.Second, 50*time.Millisecond)
	}

	// One logical request. Exactly one 503 and one successful physical send.
	const successFee = 60*2e-6 + 40*0.5e-6 + 8*9e-6
	raw := send(routeAlias, false)
	require.Equal(t, "native-ok", gjson.GetBytes(raw, "content.0.text").String())
	require.Equal(t, "end_turn", gjson.GetBytes(raw, "stop_reason").String())
	require.EqualValues(t, 60, gjson.GetBytes(raw, "usage.input_tokens").Int())
	require.EqualValues(t, 40, gjson.GetBytes(raw, "usage.cache_read_input_tokens").Int())
	require.EqualValues(t, 8, gjson.GetBytes(raw, "usage.output_tokens").Int())
	checkLedger(2, 1, 0, 0, successFee)
	var requested, model, sent, declared string
	var mismatch bool
	var input, cached, output, created int
	var inputCost, cacheCost, outputCost float64
	require.NoError(t, a.db.QueryRow(`
		SELECT requested_model,model,upstream_model,upstream_response_model,upstream_model_mismatch,
		       input_tokens,cache_read_tokens,output_tokens,cache_creation_tokens,input_cost,cache_read_cost,output_cost
		FROM usage_logs WHERE api_key_id=$1 AND NOT stream`, keyID).
		Scan(&requested, &model, &sent, &declared, &mismatch, &input, &cached, &output, &created, &inputCost, &cacheCost, &outputCost))
	require.Equal(t, []string{routeAlias, nativeGeminiModel, nativeGeminiModel, nativeGeminiModel}, []string{requested, model, sent, declared})
	require.False(t, mismatch)
	require.Equal(t, []int{60, 40, 8, 0}, []int{input, cached, output, created})
	require.InDelta(t, 60*2e-6, inputCost, 1e-9)
	require.InDelta(t, 40*0.5e-6, cacheCost, 1e-9)
	require.InDelta(t, 8*9e-6, outputCost, 1e-9)

	// Delivered text with no provider declaration remains pending and uncharged.
	assertNativeStream(t, "messages", send(routeAlias, true))
	checkLedger(3, 1, 1, 0, successFee)
	var pendingID string
	require.NoError(t, a.db.QueryRow(`
		SELECT request_id FROM antigravity_usage_pending
		WHERE api_key_id=$1 AND user_id=$2 AND account_id=$3 AND requested_model=$4 AND upstream_model=$5 AND stream`,
		keyID, a.adminID, accountID, routeAlias, nativeGeminiModel).Scan(&pendingID))
	require.NotEmpty(t, pendingID)

	// A broken stream after delivery is terminal and settles its own counters.
	const partialFee = 8*2e-6 + 3*0.5e-6 + 6*9e-6
	broken := string(send(routeAlias, true))
	require.Equal(t, 1, strings.Count(broken, "native-ok"))
	require.Equal(t, 1, strings.Count(broken, "event: error"))
	require.Contains(t, broken, "stream_read_error")
	require.NotContains(t, broken, "event: message_stop")
	checkLedger(4, 2, 1, 1, successFee+partialFee)
	var partialID string
	var partialCost float64
	require.NoError(t, a.db.QueryRow(`
		SELECT u.request_id,u.input_tokens,u.cache_read_tokens,u.output_tokens,u.actual_cost
		FROM usage_logs u JOIN antigravity_usage_evidence e USING(request_id,api_key_id,account_id,user_id)
		WHERE u.api_key_id=$1 AND e.usage_state='partial' AND e.stream AND u.stream`, keyID).
		Scan(&partialID, &input, &cached, &output, &partialCost))
	require.NotEqual(t, pendingID, partialID)
	require.Equal(t, []int{8, 3, 6}, []int{input, cached, output})
	require.InDelta(t, partialFee, partialCost, 1e-9)
	require.EqualValues(t, 4, a.upstream.verificationCalls.Load())
	// Account-only remapping keeps the priced request name (f5764d8dc).
	// In contrast the public composite alias above resolves before billing
	// (ba88cc239). The physical Google model is identical for both requests.
	const accountFee = 60*17e-6 + 40*2e-6 + 8*31e-6
	const total = successFee + partialFee + accountFee
	require.Equal(t, "native-ok", gjson.GetBytes(send(nativeClaudeModel, false), "content.0.text").String())
	checkLedger(5, 3, 1, 1, total)
	var accountCost float64
	require.NoError(t, a.db.QueryRow(`SELECT requested_model,model,upstream_model,upstream_response_model,actual_cost
		FROM usage_logs WHERE api_key_id=$1 AND requested_model=$2 AND NOT stream`, keyID, nativeClaudeModel).
		Scan(&requested, &model, &sent, &declared, &accountCost))
	require.Equal(t, []string{nativeClaudeModel, nativeClaudeModel, nativeGeminiModel, nativeGeminiModel}, []string{requested, model, sent, declared})
	require.InDelta(t, accountFee, accountCost, 1e-9)
	t.Logf("Validated composite alias, 503 retry, pending usage, interrupted stream and account-only mapping: 5 sends, 3 charges (%.7f + %.7f + %.7f), 1 pending, balance %.7f", successFee, partialFee, accountFee, 100-total)
}
