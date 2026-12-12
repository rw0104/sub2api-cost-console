//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Use the real billing repository, including its transactional deduplication,
// so an incomplete declaration cannot accidentally charge an account twice.
func TestAntigravityUsageEvidenceRealBillingAndOutOfOrderDelivery(t *testing.T) {
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.invalid", Balance: 100})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: uuid.NewString(), Name: "metering"})
	account := mustCreateAccount(t, client, &service.Account{
		Name: "metering-" + uuid.NewString(), Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
	})
	t.Cleanup(func() {
		for _, table := range []string{"antigravity_usage_evidence", "usage_logs", "usage_billing_dedup"} {
			_, err := integrationDB.Exec("DELETE FROM "+table+" WHERE api_key_id=$1", key.ID)
			require.NoError(t, err)
		}
		_, err := integrationDB.Exec("DELETE FROM api_keys WHERE id=$1", key.ID)
		require.NoError(t, err)
		_, err = integrationDB.Exec("DELETE FROM accounts WHERE id=$1", account.ID)
		require.NoError(t, err)
		_, err = integrationDB.Exec("DELETE FROM users WHERE id=$1", user.ID)
		require.NoError(t, err)
	})
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	logs := NewUsageLogRepository(client, integrationDB)
	billing := NewUsageBillingRepository(client, integrationDB)
	gateway := service.NewGatewayService(
		nil, nil, logs, billing, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, nil, nil, nil, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	record := func(requestID string, state service.AntigravityUsageState, usage service.ClaudeUsage) {
		t.Helper()
		ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, requestID)
		require.NoError(t, gateway.RecordUsage(ctx, &service.RecordUsageInput{
			User: user, Account: account, APIKey: key,
			Result: &service.ForwardResult{
				Model: "claude-sonnet-4", UpstreamModel: "claude-sonnet-4", RequestID: uuid.NewString(),
				Stream: true, AntigravityUsageState: state, Usage: usage,
			},
		}))
	}
	assertCounts := func(evidence, pending, ledger, dedup int, balance float64) {
		t.Helper()
		var gotEvidence, gotPending, gotLedger, gotDedup int
		var gotBalance float64
		require.NoError(t, integrationDB.QueryRow(`
			SELECT (SELECT COUNT(*) FROM antigravity_usage_evidence WHERE api_key_id=$1),
			       (SELECT COUNT(*) FROM antigravity_usage_pending WHERE api_key_id=$1),
			       (SELECT COUNT(*) FROM usage_logs WHERE api_key_id=$1),
			       (SELECT COUNT(*) FROM usage_billing_dedup WHERE api_key_id=$1),
			       (SELECT balance FROM users WHERE id=$2)`, key.ID, user.ID,
		).Scan(&gotEvidence, &gotPending, &gotLedger, &gotDedup, &gotBalance))
		require.Equal(t, []int{evidence, pending, ledger, dedup}, []int{gotEvidence, gotPending, gotLedger, gotDedup})
		require.InDelta(t, balance, gotBalance, 1e-9)
	}

	id := uuid.NewString()
	empty := service.ClaudeUsage{}
	record(id, service.AntigravityUsagePending, empty)
	record(id, service.AntigravityUsagePending, empty)
	assertCounts(1, 1, 0, 0, 100)

	partial := service.ClaudeUsage{InputTokens: 100, OutputTokens: 5, CacheReadInputTokens: 30}
	const partialFee = 100*3e-6 + 5*15e-6 + 30*0.3e-6
	record(id, service.AntigravityUsagePartial, partial)
	record(id, service.AntigravityUsagePartial, partial)
	record(id, service.AntigravityUsagePending, empty)
	assertCounts(1, 0, 1, 1, 100-partialFee)
	var state string
	var input, output, cached int
	var cost float64
	require.NoError(t, integrationDB.QueryRow(`
		SELECT e.usage_state, u.input_tokens, u.output_tokens, u.cache_read_tokens, u.actual_cost
		FROM antigravity_usage_evidence e
		JOIN usage_logs u USING (request_id,api_key_id,account_id,user_id)
		WHERE e.api_key_id=$1 AND e.request_id=$2`, key.ID, "client:"+id,
	).Scan(&state, &input, &output, &cached, &cost))
	require.Equal(t, "partial", state)
	require.Equal(t, []int{100, 5, 30}, []int{input, output, cached})
	require.InDelta(t, partialFee, cost, 1e-10)

	zeroID := uuid.NewString()
	record(zeroID, service.AntigravityUsageActual, empty)
	record(zeroID, service.AntigravityUsagePending, empty)
	assertCounts(1, 0, 2, 2, 100-partialFee)

	lateID := uuid.NewString()
	record(lateID, service.AntigravityUsagePending, empty)
	assertCounts(2, 1, 2, 2, 100-partialFee)
	record(lateID, service.AntigravityUsageActual, service.ClaudeUsage{InputTokens: 20})
	assertCounts(2, 0, 3, 3, 100-partialFee-20*3e-6)
}
