package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyutil"
)

const (
	antigravityVerificationIdentityBodyLimit = 64 << 10
	antigravityVerificationProjectBodyLimit  = 1 << 20
	antigravityVerificationProdBaseURL       = "https://cloudcode-pa.googleapis.com"
	antigravityVerificationDailyBaseURL      = "https://daily-cloudcode-pa.googleapis.com"
)

type antigravityManagerVerificationHTTPClient struct {
	httpClient      *http.Client
	clientSecret    string
	modelsBodyLimit int64
}

// NewAntigravityManagerVerificationHTTPClient uses the selected, already
// authorized host proxy. Invalid proxy configuration fails closed. An empty
// proxy means explicit direct access, not environment-dependent proxy fallback.
func NewAntigravityManagerVerificationHTTPClient(proxyURL string, modelsBodyLimit int64) (AntigravityManagerVerificationClient, error) {
	_, parsedProxy, err := proxyurl.Parse(proxyURL)
	if err != nil {
		return nil, antigravityVerificationFailure("input", "client_configuration", 0, false)
	}
	// net/url permits percent-encoded non-ASCII host bytes without checking
	// that the decoded hostname is valid UTF-8. Reject them before transport
	// construction instead of relying on a later DNS/dial error.
	if parsedProxy != nil && !utf8.ValidString(parsedProxy.Hostname()) {
		return nil, antigravityVerificationFailure("input", "client_configuration", 0, false)
	}
	transport := &http.Transport{
		DialContext:            (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  10 * time.Second,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 1 << 20,
	}
	if err := proxyutil.ConfigureTransportProxy(transport, parsedProxy); err != nil {
		return nil, antigravityVerificationFailure("input", "client_configuration", 0, false)
	}
	clientSecret, err := antigravity.OAuthClientSecret()
	if err != nil {
		return nil, antigravityVerificationFailure("input", "client_configuration", 0, false)
	}
	return NewAntigravityManagerVerificationHTTPClientWithTransport(transport, clientSecret, modelsBodyLimit)
}

// NewAntigravityManagerVerificationHTTPClientWithTransport permits an instance
// fake transport without replacing global clients, production URLs, or TLS
// verification. Callers must not supply an untrusted transport in production.
func NewAntigravityManagerVerificationHTTPClientWithTransport(transport http.RoundTripper, clientSecret string, modelsBodyLimit int64) (AntigravityManagerVerificationClient, error) {
	if transport == nil || strings.TrimSpace(clientSecret) == "" {
		return nil, antigravityVerificationFailure("input", "client_configuration", 0, false)
	}
	if modelsBodyLimit <= 0 {
		modelsBodyLimit = config.DefaultModelsListReadMaxBytes
	}
	// Verification is bounded even if a broader model-catalog endpoint permits
	// unusually large responses. The verifier also limits accepted model count.
	if modelsBodyLimit > 64<<20 {
		modelsBodyLimit = 64 << 20
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &antigravityManagerVerificationHTTPClient{httpClient: client, clientSecret: clientSecret, modelsBodyLimit: modelsBodyLimit}, nil
}

func (c *antigravityManagerVerificationHTTPClient) Refresh(ctx context.Context, refreshToken string) (*AntigravityManagerVerificationTokenGrant, error) {
	form := url.Values{
		"client_id": {antigravity.ClientID}, "client_secret": {c.clientSecret},
		"refresh_token": {refreshToken}, "grant_type": {"refresh_token"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, antigravity.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, antigravityVerificationFailure("refresh", "invalid_input", 0, false)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := c.doJSON("refresh", req, antigravityVerificationIdentityBodyLimit, &response); err != nil {
		return nil, err
	}
	return &AntigravityManagerVerificationTokenGrant{AccessToken: response.AccessToken, RefreshToken: response.RefreshToken, TokenType: response.TokenType, ExpiresIn: response.ExpiresIn}, nil
}

func (c *antigravityManagerVerificationHTTPClient) Identity(ctx context.Context, accessToken string) (*AntigravityManagerVerificationIdentity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, antigravity.UserInfoURL, nil)
	if err != nil {
		return nil, antigravityVerificationFailure("identity", "invalid_input", 0, false)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	var response struct {
		Subject       string `json:"id"`
		Email         string `json:"email"`
		VerifiedEmail *bool  `json:"verified_email"`
	}
	if err := c.doJSON("identity", req, antigravityVerificationIdentityBodyLimit, &response); err != nil {
		return nil, err
	}
	return &AntigravityManagerVerificationIdentity{Subject: response.Subject, Email: response.Email, VerifiedEmail: response.VerifiedEmail}, nil
}

func (c *antigravityManagerVerificationHTTPClient) Project(ctx context.Context, accessToken string) (*AntigravityManagerVerificationProject, error) {
	metadata := antigravity.LoadCodeAssistRequest{}
	metadata.Metadata.IDEType = "ANTIGRAVITY"
	metadata.Metadata.IDEName = "antigravity"
	metadata.Metadata.IDEVersion = antigravity.GetUserAgentVersionForContext(ctx)
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return nil, antigravityVerificationFailure("project", "invalid_input", 0, false)
	}
	req, err := newAntigravityVerificationJSONRequest(ctx, antigravityVerificationProdBaseURL+"/v1internal:loadCodeAssist", accessToken, encoded)
	if err != nil {
		return nil, err
	}
	var response antigravity.LoadCodeAssistResponse
	if err := c.doJSON("project", req, antigravityVerificationProjectBodyLimit, &response); err != nil {
		return nil, err
	}
	rawTier := response.GetTier()
	if rawTier != "" && !validAntigravityVerificationOpaque(rawTier, 256) {
		return nil, antigravityVerificationFailure("project", "invalid_response", 0, false)
	}
	planType := ""
	if rawTier != "" {
		planType = antigravity.TierIDToPlanType(rawTier)
	}
	// Missing project is returned to the verifier as a required action. There is
	// deliberately no onboardUser or retry helper that implicitly provisions it.
	return &AntigravityManagerVerificationProject{ProjectID: response.CloudAICompanionProject, RawTier: rawTier, PlanType: planType}, nil
}

func (c *antigravityManagerVerificationHTTPClient) Quota(ctx context.Context, accessToken string, project AntigravityManagerVerificationProject) (*AntigravityManagerVerificationQuota, error) {
	endpoint := resolveAntigravityForwardBaseURL(&Account{Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{"plan_type": project.PlanType}})
	if endpoint != antigravityVerificationProdBaseURL && endpoint != antigravityVerificationDailyBaseURL {
		return nil, antigravityVerificationFailure("quota", "client_configuration", 0, false)
	}
	encoded, err := json.Marshal(antigravity.FetchAvailableModelsRequest{Project: project.ProjectID})
	if err != nil {
		return nil, antigravityVerificationFailure("quota", "invalid_input", 0, false)
	}
	req, err := newAntigravityVerificationJSONRequest(ctx, endpoint+"/v1internal:fetchAvailableModels", accessToken, encoded)
	if err != nil {
		return nil, err
	}
	var response struct {
		Models map[string]struct {
			QuotaInfo *struct {
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
			} `json:"quotaInfo"`
		} `json:"models"`
	}
	if err := c.doJSON("quota", req, c.modelsBodyLimit, &response); err != nil {
		return nil, err
	}
	quota := &AntigravityManagerVerificationQuota{Endpoint: endpoint, ObservedAt: time.Now().UTC(), Models: make(map[string]AntigravityManagerVerificationModelQuota, len(response.Models))}
	for model, entry := range response.Models {
		value := AntigravityManagerVerificationModelQuota{}
		if entry.QuotaInfo != nil {
			value.RemainingFraction, value.ResetTime = entry.QuotaInfo.RemainingFraction, entry.QuotaInfo.ResetTime
		}
		quota.Models[model] = value
	}
	return quota, nil
}

func newAntigravityVerificationJSONRequest(ctx context.Context, endpoint, accessToken string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, antigravityVerificationFailure("request", "invalid_input", 0, false)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("User-Agent", antigravity.GetUserAgentForContext(ctx))
	return req, nil
}

func (c *antigravityManagerVerificationHTTPClient) doJSON(stage string, req *http.Request, limit int64, target any) error {
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	req = req.Clone(ctx)
	req.Header.Set("Accept", "application/json")
	response, err := c.httpClient.Do(req)
	if err != nil {
		failure := antigravityVerificationFailure(stage, "request_failed", 0, true)
		if errors.Is(err, context.Canceled) {
			failure.Reason, failure.Retryable, failure.cause = "cancelled", false, context.Canceled
		} else if errors.Is(err, context.DeadlineExceeded) {
			failure.Reason, failure.cause = "deadline_exceeded", context.DeadlineExceeded
		}
		return failure
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			failure := antigravityVerificationFailure(stage, "deadline_exceeded", response.StatusCode, true)
			failure.cause = ctx.Err()
			if errors.Is(ctx.Err(), context.Canceled) {
				failure.Reason, failure.Retryable = "cancelled", false
			}
			return failure
		}
		return antigravityVerificationFailure(stage, "request_failed", response.StatusCode, true)
	}
	if int64(len(body)) > limit {
		return antigravityVerificationFailure(stage, "response_too_large", response.StatusCode, false)
	}
	if response.StatusCode != http.StatusOK {
		return classifyAntigravityVerificationHTTPFailure(stage, response.StatusCode, body)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return antigravityVerificationFailure(stage, "invalid_response", response.StatusCode, false)
	}
	return nil
}

func classifyAntigravityVerificationHTTPFailure(stage string, status int, body []byte) error {
	reason, retryable := "request_rejected", false
	switch {
	case status >= 300 && status < 400:
		reason = "redirect_disallowed"
	case status == http.StatusUnauthorized:
		reason = "credential_invalid"
	case status == http.StatusForbidden:
		reason = "forbidden"
	case status == http.StatusTooManyRequests:
		reason, retryable = "rate_limited", true
	case status >= 500:
		reason, retryable = "upstream_unavailable", true
	}
	if stage == "refresh" {
		var oauthError struct {
			Code string `json:"error"`
		}
		if json.Unmarshal(body, &oauthError) == nil {
			switch oauthError.Code {
			case "invalid_grant", "invalid_token", "access_denied":
				reason, retryable = "credential_invalid", false
			case "invalid_client", "unauthorized_client":
				reason, retryable = "client_configuration", false
			}
		}
	}
	return antigravityVerificationFailure(stage, reason, status, retryable)
}
