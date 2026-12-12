//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type antigravityRefreshTestGate func() func()

func (g antigravityRefreshTestGate) acquire(context.Context) (func(), error) {
	return g(), nil
}

func TestAntigravityManagerRefreshStrictAutomaticUsesLeasedProxy(t *testing.T) {
	for _, path := range []string{"request", "background", "background_compatibility"} {
		t.Run(path, func(t *testing.T) {
			repo, account := antigravityManagedRefreshFixture()
			id := int64(9)
			account.ProxyID = &id
			account.Proxy = &Proxy{ID: id, Protocol: "https", Host: "pinned.invalid", Port: 8443, Status: StatusActive, FallbackMode: FallbackModeDirect}
			account.Credentials["token_type"] = "Bearer"
			account.Credentials["plan_type"] = "Pro"
			repo.account = snapshotOAuthRefreshAccount(account)

			client, _ := antigravityVerificationFixture()
			refresher := NewAntigravityTokenRefresher(nil)
			admitted, released := 0, 0
			refresher.managedClientFactory = func(proxyURL string, _ int64) (AntigravityManagerVerificationClient, error) {
				require.True(t, repo.held)
				require.Equal(t, "https://pinned.invalid:8443", proxyURL)
				if path != "request" {
					require.Equal(t, 1, admitted)
					require.Zero(t, released)
				}
				return client, nil
			}
			api := NewOAuthRefreshAPI(repo, nil)
			if path == "request" {
				provider := NewAntigravityTokenProvider(repo, nil, nil)
				provider.SetRefreshAPI(api, refresher)
				token, err := provider.GetAccessToken(context.Background(), account)
				require.NoError(t, err)
				require.Equal(t, "SYNTHETIC_ACCESS_NEW", token)
			} else {
				service := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 3}}, nil)
				service.refreshAPI = nil
				if path == "background" {
					service.refreshAPI = api
				}
				gate := antigravityRefreshTestGate(func() func() {
					require.True(t, repo.held)
					admitted++
					// Mutation after admission must not change the pinned attempt.
					account.Proxy.Host = "different.invalid"
					account.Credentials["refresh_token"] = "SYNTHETIC_CHANGED"
					return func() { released++ }
				})
				require.NoError(t, service.refreshWithRetryWithRateGate(context.Background(), account, refresher, refresher, time.Hour, gate))
				require.Equal(t, 1, released)
			}
			require.Equal(t, []string{"refresh"}, client.calls)
			require.Equal(t, []string{"SYNTHETIC_REFRESH_OLD"}, client.tokens)
			require.Equal(t, "SYNTHETIC_REFRESH_ROTATED", repo.account.GetCredential("refresh_token"))
			require.Equal(t, "synthetic-project", repo.account.GetCredential("project_id"))
			require.Equal(t, "Pro", repo.account.GetCredential("plan_type"))
			require.Equal(t, 1, repo.beginCalls)
			require.Equal(t, 1, repo.persistCalls)
			require.Equal(t, 1, repo.releaseCalls)
			require.Zero(t, repo.legacyWrites+repo.extraWrites+repo.stateWrites)
		})
	}
}

func TestAntigravityManagerRefreshStrictAutomaticRejectsUnavailableProxy(t *testing.T) {
	t.Run("unsupported_protocol", func(t *testing.T) {
		// Exercise the production constructor only. No request is made.
		id := int64(9)
		client, err := antigravityManagerPinnedRefreshClient(nil, 0)(&Account{
			ProxyID: &id,
			Proxy:   &Proxy{ID: id, Protocol: "invalid", Host: "pinned.invalid", Port: 8080, Status: StatusActive, FallbackMode: FallbackModeDirect},
		})
		require.Error(t, err)
		require.Nil(t, client)
	})
	for name, change := range map[string]func(*Account){
		"missing":      func(a *Account) { a.Proxy = nil },
		"wrong_proxy":  func(a *Account) { a.Proxy.ID++ },
		"inactive":     func(a *Account) { a.Proxy.Status = "inactive" },
		"expired":      func(a *Account) { expired := time.Now().Add(-time.Second); a.Proxy.ExpiresAt = &expired },
		"empty_host":   func(a *Account) { a.Proxy.Host = " " },
		"invalid_port": func(a *Account) { a.Proxy.Port = 65536 },
	} {
		t.Run(name, func(t *testing.T) {
			repo, account := antigravityManagedRefreshFixture()
			id := int64(9)
			repo.account.ProxyID = &id
			repo.account.Proxy = &Proxy{ID: id, Protocol: "http", Host: "pinned.invalid", Port: 8080, Status: StatusActive, FallbackMode: FallbackModeDirect}
			change(repo.account)
			refresher := NewAntigravityTokenRefresher(nil)
			refresher.managedClientFactory = func(string, int64) (AntigravityManagerVerificationClient, error) {
				t.Fatal("an invalid pinned proxy must stop before client construction")
				return nil, nil
			}
			result, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, refresher, time.Hour)
			require.ErrorIs(t, err, ErrAntigravityManagerRefreshChanged)
			require.True(t, result.TrustedAntigravity)
			require.False(t, result.Refreshed)
			require.Equal(t, 1, repo.releaseCalls)
			require.Zero(t, repo.persistCalls+repo.legacyWrites)
		})
	}
}

func TestAntigravityManagerRefreshStrictAutomaticGrantAndCAS(t *testing.T) {
	for _, outcome := range []string{"no_rotation", "cas_miss", "invalid_grant", "upstream_error", "lease_denied"} {
		t.Run(outcome, func(t *testing.T) {
			repo, account := antigravityManagedRefreshFixture()
			client, _ := antigravityVerificationFixture()
			refresher := NewAntigravityTokenRefresher(nil)
			refresher.managedClientFactory = func(proxyURL string, _ int64) (AntigravityManagerVerificationClient, error) {
				require.True(t, repo.held)
				require.Empty(t, proxyURL, "explicitly unproxied account")
				return client, nil
			}
			switch outcome {
			case "no_rotation":
				client.grant.RefreshToken = ""
			case "cas_miss":
				repo.casMiss = true
			case "invalid_grant":
				client.grant.TokenType = "other"
			case "upstream_error":
				client.refreshErr = errors.New("SYNTHETIC_PROVIDER_DETAIL")
			case "lease_denied":
				repo.beginErr = ErrAntigravityManagerRefreshBusy
			}
			result, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, refresher, time.Hour)
			require.Equal(t, "SYNTHETIC_REFRESH_OLD", repo.account.GetCredential("refresh_token"))
			require.Zero(t, repo.legacyWrites)
			if outcome == "lease_denied" {
				require.ErrorIs(t, err, ErrAntigravityManagerRefreshBusy)
				require.Empty(t, client.calls)
				require.Zero(t, repo.releaseCalls+repo.persistCalls)
				return
			}
			require.Equal(t, []string{"refresh"}, client.calls)
			require.Equal(t, 1, repo.releaseCalls)
			if outcome == "no_rotation" {
				require.NoError(t, err)
				require.True(t, result.Refreshed)
				require.Equal(t, "SYNTHETIC_ACCESS_NEW", repo.account.GetCredential("access_token"))
				return
			}
			require.Error(t, err)
			require.True(t, isProviderScopedTerminalRefreshError(err))
			require.NotContains(t, err.Error(), "SYNTHETIC_PROVIDER_DETAIL")
			require.False(t, result.Refreshed)
			require.Equal(t, "SYNTHETIC_ACCESS_OLD", repo.account.GetCredential("access_token"))
			if outcome == "cas_miss" {
				require.Equal(t, 1, repo.persistCalls)
				require.ErrorIs(t, err, ErrAntigravityManagerRefreshChanged)
			} else {
				require.Zero(t, repo.persistCalls)
			}
		})
	}
}

func TestAntigravityManagerRefreshStrictAutomaticLegacyStillUsesOriginalRefresher(t *testing.T) {
	repo, account := antigravityManagedRefreshFixture()
	repo.managed = false
	// Missing input makes the original OAuth service return before any I/O.
	delete(repo.account.Credentials, "refresh_token")
	refresher := NewAntigravityTokenRefresher(&AntigravityOAuthService{})
	refresher.managedClientFactory = func(string, int64) (AntigravityManagerVerificationClient, error) {
		t.Fatal("legacy account must not use the managed client")
		return nil, nil
	}
	_, err := NewOAuthRefreshAPI(repo, nil).RefreshIfNeeded(context.Background(), account, refresher, time.Hour)
	require.ErrorContains(t, err, "refresh_token")
	require.False(t, isProviderScopedTerminalRefreshError(err))
	require.Equal(t, 1, repo.beginCalls)
	require.Zero(t, repo.persistCalls+repo.releaseCalls)
}
