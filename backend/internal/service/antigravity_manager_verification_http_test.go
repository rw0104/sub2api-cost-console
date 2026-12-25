//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

type antigravityVerificationTransport func(*http.Request) (*http.Response, error)

func TestAntigravityManagerVerificationHTTPUsesExistingOAuthConfiguration(t *testing.T) {
	// A deployment already supporting Antigravity OAuth must not need an extra
	// environment variable just to construct the new strict verification client.
	t.Setenv(antigravity.AntigravityOAuthClientSecretEnv, "")
	client, err := NewAntigravityManagerVerificationHTTPClient("", 1024)
	require.NoError(t, err)
	configured, err := antigravity.OAuthClientSecret()
	require.NoError(t, err)
	httpClient, ok := client.(*antigravityManagerVerificationHTTPClient)
	require.True(t, ok)
	require.True(t, httpClient.clientSecret == configured, "strict and existing clients must resolve the same configuration")
	// No request is sent by this constructor-only regression.
}

func (f antigravityVerificationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func antigravityVerificationHTTPResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestAntigravityManagerVerificationHTTPFixedRequestsAndPaidEndpoint(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "")
	globalTransport := http.DefaultTransport
	var requests []string
	transport := antigravityVerificationTransport(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.Method+" "+req.URL.String())
		deadline, exists := req.Context().Deadline()
		require.True(t, exists)
		require.LessOrEqual(t, time.Until(deadline), 10*time.Second)
		switch req.URL.String() {
		case antigravity.TokenURL:
			require.Equal(t, http.MethodPost, req.Method)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			form, err := url.ParseQuery(string(body))
			require.NoError(t, err)
			require.Equal(t, "SYNTHETIC_REFRESH_OLD", form.Get("refresh_token"))
			require.Equal(t, "SYNTHETIC_CLIENT_SECRET", form.Get("client_secret"))
			require.Equal(t, antigravity.ClientID, form.Get("client_id"))
			require.Equal(t, "refresh_token", form.Get("grant_type"))
			return antigravityVerificationHTTPResponse(200, `{"access_token":"SYNTHETIC_ACCESS_NEW","refresh_token":"SYNTHETIC_REFRESH_NEW","token_type":"Bearer","expires_in":3600}`), nil
		case antigravity.UserInfoURL:
			require.Equal(t, "Bearer SYNTHETIC_ACCESS_NEW", req.Header.Get("Authorization"))
			return antigravityVerificationHTTPResponse(200, `{"id":"google-subject-fixed","email":"owner@example.invalid","verified_email":true}`), nil
		case antigravityVerificationProdBaseURL + "/v1internal:loadCodeAssist":
			return antigravityVerificationHTTPResponse(200, `{"cloudaicompanionProject":"synthetic-project","paidTier":{"id":"g1-pro-tier"}}`), nil
		case antigravityVerificationDailyBaseURL + "/v1internal:fetchAvailableModels":
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"project":"synthetic-project"}`, string(body))
			return antigravityVerificationHTTPResponse(200, `{"models":{"model-ready":{"quotaInfo":{"remainingFraction":0.5}},"model-unknown":{"quotaInfo":{}},"model-zero":{"quotaInfo":{"remainingFraction":0}}}}`), nil
		default:
			t.Fatalf("unexpected external request: %s", req.URL.Redacted())
			return nil, errors.New("unexpected request")
		}
	})
	client, err := NewAntigravityManagerVerificationHTTPClientWithTransport(transport, "SYNTHETIC_CLIENT_SECRET", 1024)
	require.NoError(t, err)
	var saved string
	result, err := NewAntigravityManagerVerifier(client).Verify(context.Background(), AntigravityManagerVerificationInput{RefreshToken: "SYNTHETIC_REFRESH_OLD", ExpectedEmail: "owner@example.invalid"}, func(_ context.Context, grant AntigravityManagerVerificationTokenGrant) error {
		saved = grant.RefreshToken
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "SYNTHETIC_REFRESH_NEW", saved)
	require.Equal(t, "verified_ready", result.State)
	require.Equal(t, "Pro", result.Project.PlanType)
	require.Nil(t, result.Quota.Models["model-unknown"].RemainingFraction)
	require.Equal(t, 0.0, *result.Quota.Models["model-zero"].RemainingFraction)
	require.Len(t, requests, 4)
	require.Same(t, globalTransport, http.DefaultTransport)
}

func TestAntigravityManagerVerificationHTTPIdentityUsesV2FieldsOnly(t *testing.T) {
	for _, body := range []string{
		`{"sub":"oidc-subject","email":"owner@example.invalid","email_verified":true}`,
		`{"id":"google-id","email":"owner@example.invalid"}`,
		`{"id":"google-id","email":"owner@example.invalid","verified_email":false}`,
	} {
		t.Run(body, func(t *testing.T) {
			transport := antigravityVerificationTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() == antigravity.TokenURL {
					return antigravityVerificationHTTPResponse(200, `{"access_token":"SYNTHETIC_ACCESS","token_type":"Bearer","expires_in":3600}`), nil
				}
				require.Equal(t, antigravity.UserInfoURL, req.URL.String(), "identity failure must stop before project/quota")
				return antigravityVerificationHTTPResponse(200, body), nil
			})
			client, err := NewAntigravityManagerVerificationHTTPClientWithTransport(transport, "SYNTHETIC_SECRET", 1024)
			require.NoError(t, err)
			result, err := NewAntigravityManagerVerifier(client).Verify(context.Background(), AntigravityManagerVerificationInput{RefreshToken: "SYNTHETIC_REFRESH", ExpectedEmail: "owner@example.invalid"}, func(context.Context, AntigravityManagerVerificationTokenGrant) error { return nil })
			require.NoError(t, err)
			require.Equal(t, "identity_incomplete", result.State)
		})
	}
}

func TestAntigravityManagerVerificationHTTPErrorsDoNotExposeResponseBodies(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		reason string
	}{
		{"invalid_grant", 400, `{"error":"invalid_grant","error_description":"SECRET_BODY_CANARY"}`, "credential_invalid"},
		{"invalid_client", 400, `{"error":"invalid_client","error_description":"SECRET_BODY_CANARY"}`, "client_configuration"},
		{"unauthorized", 401, "SECRET_BODY_CANARY", "credential_invalid"},
		{"forbidden", 403, "SECRET_BODY_CANARY", "forbidden"},
		{"rate_limit", 429, "SECRET_BODY_CANARY", "rate_limited"},
		{"server", 503, "SECRET_BODY_CANARY", "upstream_unavailable"},
		{"malformed", 200, "SECRET_BODY_CANARY", "invalid_response"},
		{"wrong_type", 200, `{"expires_in":"SECRET_BODY_CANARY"}`, "invalid_response"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := NewAntigravityManagerVerificationHTTPClientWithTransport(antigravityVerificationTransport(func(*http.Request) (*http.Response, error) {
				return antigravityVerificationHTTPResponse(test.status, test.body), nil
			}), "SYNTHETIC_SECRET", 1024)
			require.NoError(t, err)
			_, err = client.Refresh(context.Background(), "SYNTHETIC_REFRESH")
			var failure *AntigravityManagerVerificationError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, test.reason, failure.Reason)
			require.NotContains(t, err.Error(), "SECRET_BODY_CANARY")
		})
	}
}

func TestAntigravityManagerVerificationHTTPBoundsBodyAndRejectsRedirects(t *testing.T) {
	client, err := NewAntigravityManagerVerificationHTTPClientWithTransport(antigravityVerificationTransport(func(*http.Request) (*http.Response, error) {
		return antigravityVerificationHTTPResponse(200, strings.Repeat("x", antigravityVerificationIdentityBodyLimit+1)), nil
	}), "SYNTHETIC_SECRET", 1024)
	require.NoError(t, err)
	_, err = client.Identity(context.Background(), "SYNTHETIC_ACCESS")
	var failure *AntigravityManagerVerificationError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "response_too_large", failure.Reason)
	requests := 0
	client, err = NewAntigravityManagerVerificationHTTPClientWithTransport(antigravityVerificationTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		require.Equal(t, antigravity.UserInfoURL, req.URL.String())
		response := antigravityVerificationHTTPResponse(302, "")
		response.Header.Set("Location", "https://untrusted.example.invalid/collect")
		return response, nil
	}), "SYNTHETIC_SECRET", 1024)
	require.NoError(t, err)
	_, err = client.Identity(context.Background(), "SYNTHETIC_ACCESS")
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "redirect_disallowed", failure.Reason)
	require.Equal(t, 1, requests)
}

func TestAntigravityManagerVerificationHTTPFixedQuotaEndpointMatchesHostPolicy(t *testing.T) {
	for _, test := range []struct{ plan, mode, endpoint string }{
		{"Free", "", antigravityVerificationDailyBaseURL},
		{"free-tier", "", antigravityVerificationDailyBaseURL},
		{"Plus", "", antigravityVerificationDailyBaseURL},
		{"Pro", "", antigravityVerificationDailyBaseURL},
		{"Ultra", "", antigravityVerificationDailyBaseURL},
		{"unknown", "", antigravityVerificationProdBaseURL},
		{"", "", antigravityVerificationProdBaseURL},
		{"Free", "daily", antigravityVerificationDailyBaseURL},
		{"Free", "prod", antigravityVerificationProdBaseURL},
		{"Pro", "prod", antigravityVerificationProdBaseURL},
	} {
		t.Run(test.plan+test.mode, func(t *testing.T) {
			t.Setenv(antigravityForwardBaseURLEnv, test.mode)
			client, err := NewAntigravityManagerVerificationHTTPClientWithTransport(antigravityVerificationTransport(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, test.endpoint+"/v1internal:fetchAvailableModels", req.URL.String())
				return antigravityVerificationHTTPResponse(200, `{"models":{}}`), nil
			}), "SYNTHETIC_SECRET", 1024)
			require.NoError(t, err)
			quota, err := client.Quota(context.Background(), "SYNTHETIC_ACCESS", AntigravityManagerVerificationProject{ProjectID: "synthetic-project", PlanType: test.plan})
			require.NoError(t, err)
			require.Equal(t, test.endpoint, quota.Endpoint)
		})
	}
}

func TestAntigravityManagerVerificationHTTPCancellationAndInvalidConfiguration(t *testing.T) {
	started := make(chan struct{})
	client, err := NewAntigravityManagerVerificationHTTPClientWithTransport(antigravityVerificationTransport(func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	}), "SYNTHETIC_SECRET", 1024)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := client.Identity(ctx, "SYNTHETIC_ACCESS"); done <- err }()
	<-started
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	_, err = NewAntigravityManagerVerificationHTTPClient("http://%bad-proxy-SECRET", 1024)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "SECRET")
	_, err = NewAntigravityManagerVerificationHTTPClientWithTransport(nil, "SYNTHETIC_SECRET", 1024)
	require.Error(t, err)
	_, err = NewAntigravityManagerVerificationHTTPClientWithTransport(antigravityVerificationTransport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected request"); return nil, nil }), "", 1024)
	require.Error(t, err)
}

func TestAntigravityManagerVerificationHTTPRejectsInvalidUTF8ProxyHost(t *testing.T) {
	for _, proxy := range []string{"http://%bad-proxy-SECRET", "http://%FF.invalid:8080"} {
		_, err := NewAntigravityManagerVerificationHTTPClient(proxy, 1024)
		require.Error(t, err)
		var failure *AntigravityManagerVerificationError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, "client_configuration", failure.Reason)
		require.NotContains(t, err.Error(), "SECRET")
	}
	for _, proxy := range []string{
		"", "http://127.0.0.1:8080", "http://[::1]:8080",
		"http://例子.invalid:8080", "http://%E4%BE%8B.invalid:8080",
		"socks5h://proxy.example.invalid:1080",
	} {
		client, err := NewAntigravityManagerVerificationHTTPClient(proxy, 1024)
		require.NoError(t, err)
		require.NotNil(t, client)
	}
}
