//go:build unit

package service

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAntigravityRetryRechecksDurableEligibility(t *testing.T) {
	const model = "gemini-2.5-pro"
	for _, tc := range []struct {
		name  string
		allow bool
	}{
		{"unchanged", true}, {"observe", true}, {"enforce", false}, {"revoked", false},
		{"disabled", false}, {"group_removed", false}, {"rotated", false}, {"proxy_changed", false},
		{"policy_changed", false}, {"model_missing", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, selected := antigravityRoutingFixture(t)
			mode := "enforce"
			if tc.name == "observe" {
				mode = "observe"
			}
			for _, account := range []*Account{selected, repo.account} {
				account.Credentials["expires_at"] = time.Now().Add(time.Hour).Unix()
				account.Extra[AntigravityQuotaProtectionKey] = quotaProtectedAccount(mode).Extra[AntigravityQuotaProtectionKey]
			}
			upstream := &antigravityAttemptTransport{do: func(_ *http.Request, _ int) (*http.Response, error) {
				return geminiPolicyResponse(http.StatusTooManyRequests, "{}"), nil
			}}
			p := antigravityAttemptFixture(upstream)
			p.account, p.accountRepo, p.accessToken = selected, repo, selected.GetCredential("access_token")
			p.body = []byte(`{"model":"gemini-2.5-pro"}`)
			budget := antigravityBudgetFor(p.ctx, p.c)
			send := func(capacity bool) error {
				req := httptest.NewRequest(http.MethodPost, "https://example.invalid", bytes.NewReader(p.body))
				response, err := budget.send(p, req, capacity)
				if response != nil {
					require.NoError(t, response.Body.Close())
				}
				return err
			}
			require.NoError(t, send(false))
			switch tc.name {
			case "observe", "enforce":
				observeQuotaForTest(t, repo.account, time.Now().Add(-time.Second), model, 95)
			case "revoked":
				repo.allowed = false
			case "disabled":
				repo.account.Schedulable = false
			case "group_removed":
				repo.account.GroupIDs = []int64{7}
			case "rotated":
				repo.account.Credentials["access_token"] = "SYNTHETIC_NEW_ACCESS"
			case "proxy_changed":
				repo.account.Proxy.Port++
			case "policy_changed":
				repo.account.Extra[AntigravityQuotaProtectionKey] = quotaProtectedAccount("observe").Extra[AntigravityQuotaProtectionKey]
			case "model_missing":
				p.body = []byte("{}")
			}
			if tc.allow {
				require.NoError(t, send(false))
				require.Equal(t, 2, upstream.calls)
				return
			}
			require.ErrorIs(t, send(false), errAntigravityAdmissionChanged)
			require.True(t, isAntigravityAttemptTerminal(budget.terminal))
			require.ErrorIs(t, send(true), errAntigravityAdmissionChanged)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, 1, budget.attempts)
		})
	}
}
