//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func antigravityRoutingTestCopy(t *testing.T, source *Account) *Account {
	t.Helper()
	copy := snapshotOAuthRefreshAccount(source)
	copy.GroupIDs = append([]int64(nil), source.GroupIDs...)
	for _, pair := range []struct {
		source map[string]any
		target *map[string]any
	}{{source.Credentials, &copy.Credentials}, {source.Extra, &copy.Extra}} {
		encoded, err := json.Marshal(pair.source)
		require.NoError(t, err)
		*pair.target = nil
		require.NoError(t, json.Unmarshal(encoded, pair.target))
	}
	return copy
}

func antigravityRoutingFixture(t *testing.T) (*antigravityManagedRefreshRepo, *Account) {
	t.Helper()
	_, selected := antigravityManagedRefreshFixture()
	selected.Concurrency = 2
	selected.GroupIDs = []int64{7, 3}
	selected.Credentials["expires_at"] = time.Now().Add(time.Hour).Unix()
	selected.Credentials["token_type"] = "Bearer"
	selected.Credentials["plan_type"] = "Pro"
	selected.Credentials["email"] = "owner@example.invalid"
	selected.Credentials["scope"] = "test-scope"
	selected.Credentials["model_mapping"] = map[string]any{"test-model": "gemini-2.5-pro"}
	selected.Credentials["header_overrides"] = map[string]any{"x-test-header": "original"}
	selected.Extra = map[string]any{"allow_overages": false, "privacy_mode": "privacy_set", "mixed_scheduling": true, "quota_used": 1}
	proxyID, backup := int64(7), int64(8)
	expires := time.Now().Add(time.Hour)
	selected.ProxyID = &proxyID
	selected.Proxy = &Proxy{ID: proxyID, Protocol: "http", Host: "original.invalid", Port: 8080, Username: "synthetic", Password: "SYNTHETIC_PROXY_PASSWORD", Status: StatusActive, ExpiresAt: &expires, FallbackMode: FallbackModeProxy, BackupProxyID: &backup}
	return &antigravityManagedRefreshRepo{account: antigravityRoutingTestCopy(t, selected), managed: true, allowed: true}, selected
}

func TestAntigravityManagerRoutingSnapshotRejectsConfigurationDriftBeforeRefresh(t *testing.T) {
	mutations := map[string]func(*Account){
		"project":          func(a *Account) { a.Credentials["project_id"] = "different-project" },
		"plan":             func(a *Account) { a.Credentials["plan_type"] = "Free" },
		"email":            func(a *Account) { a.Credentials["email"] = "different@example.invalid" },
		"scope":            func(a *Account) { a.Credentials["scope"] = "different-scope" },
		"token_type":       func(a *Account) { a.Credentials["token_type"] = "DifferentScheme" },
		"model_mapping":    func(a *Account) { a.Credentials["model_mapping"].(map[string]any)["test-model"] = "different-model" },
		"headers":          func(a *Account) { a.Credentials["header_overrides"].(map[string]any)["x-test-header"] = "different" },
		"base_url":         func(a *Account) { a.Credentials["base_url"] = "https://different.invalid" },
		"group_membership": func(a *Account) { a.GroupIDs = []int64{3, 9} },
		"proxy_id":         func(a *Account) { id := int64(42); a.ProxyID = &id },
		"proxy_host":       func(a *Account) { a.Proxy.Host = "different.invalid" },
		"proxy_auth":       func(a *Account) { a.Proxy.Password = "SYNTHETIC_CHANGED_PROXY_PASSWORD" },
		"proxy_protocol":   func(a *Account) { a.Proxy.Protocol = "https" },
		"proxy_port":       func(a *Account) { a.Proxy.Port++ },
		"proxy_status":     func(a *Account) { a.Proxy.Status = "inactive" },
		"proxy_expiry":     func(a *Account) { expired := time.Now().Add(-time.Hour); a.Proxy.ExpiresAt = &expired },
		"proxy_fallback":   func(a *Account) { a.Proxy.FallbackMode = FallbackModeDirect },
		"proxy_backup":     func(a *Account) { id := int64(9); a.Proxy.BackupProxyID = &id },
		"concurrency":      func(a *Account) { a.Concurrency++ },
		"credits":          func(a *Account) { a.Extra["allow_overages"] = true },
		"privacy":          func(a *Account) { a.Extra["privacy_mode"] = "not-set" },
		"mixed_scheduling": func(a *Account) { a.Extra["mixed_scheduling"] = false },
		"fallback_project": func(a *Account) { a.Extra[antigravityProjectIDFallbackCredentialKey] = "different" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			repo, selected := antigravityRoutingFixture(t)
			before, err := json.Marshal(selected)
			require.NoError(t, err)
			mutate(repo.account)
			provider := NewAntigravityTokenProvider(repo, &antigravityManagedTokenCache{}, nil)
			executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: antigravityRefreshReplacement()}
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), executor)
			token, err := provider.GetAccessToken(context.Background(), selected)
			require.ErrorIs(t, err, ErrAntigravityManagerRefreshChanged)
			require.Empty(t, token)
			require.Zero(t, executor.refreshCalls)
			require.Zero(t, repo.stateWrites)
			after, err := json.Marshal(selected)
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "provider must not mutate the selected row or nested config")
		})
	}
}

func TestAntigravityManagerRoutingSnapshotAllowsOnlyTokenRotationAndObservations(t *testing.T) {
	repo, selected := antigravityRoutingFixture(t)
	repo.account.Credentials["access_token"] = "SYNTHETIC_DURABLE_ACCESS"
	repo.account.Credentials["refresh_token"] = "SYNTHETIC_DURABLE_REFRESH"
	repo.account.Credentials["expires_at"] = time.Now().Add(2 * time.Hour).Unix()
	repo.account.Credentials["expires_in"] = "7200"
	repo.account.Credentials["_token_version"] = 999
	repo.account.GroupIDs = []int64{3, 7, 3}
	repo.account.Name = "new display name"
	now := time.Now()
	repo.account.LastUsedAt = &now
	repo.account.Extra["quota_used"] = 9
	repo.account.Extra["antigravity_sched_5h_utilization"] = 70
	repo.account.Extra["model_rate_limits"] = map[string]any{"unrelated-model": map[string]any{"reset_at": now.Unix()}}
	provider := NewAntigravityTokenProvider(repo, &antigravityManagedTokenCache{}, nil)
	token, err := provider.GetAccessToken(context.Background(), selected)
	require.NoError(t, err)
	require.Equal(t, "SYNTHETIC_DURABLE_ACCESS", token)
	require.Equal(t, "SYNTHETIC_ACCESS_OLD", selected.GetCredential("access_token"))
	require.Equal(t, []int64{7, 3}, selected.GroupIDs)
}

type antigravityRoutingReadRepo struct {
	*antigravityManagedRefreshRepo
	reads  int
	onRead func(int)
}

func (r *antigravityRoutingReadRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	r.reads++
	if r.onRead != nil {
		r.onRead(r.reads)
	}
	return r.antigravityManagedRefreshRepo.GetByID(ctx, id)
}

func TestAntigravityManagerRoutingSnapshotRejectsFinalReadAndRefreshDrift(t *testing.T) {
	t.Run("final_read", func(t *testing.T) {
		base, selected := antigravityRoutingFixture(t)
		repo := &antigravityRoutingReadRepo{antigravityManagedRefreshRepo: base}
		repo.onRead = func(read int) {
			if read == 2 {
				base.account.Credentials["project_id"] = "late-project"
			}
		}
		token, err := NewAntigravityTokenProvider(repo, nil, nil).GetAccessToken(context.Background(), selected)
		require.ErrorIs(t, err, ErrAntigravityManagerRefreshChanged)
		require.Empty(t, token)
		require.Equal(t, 2, repo.reads)
	})
	t.Run("refresh_result", func(t *testing.T) {
		repo, selected := antigravityRoutingFixture(t)
		selected.Credentials["expires_at"] = time.Now().Add(-time.Minute).Unix()
		repo.account.Credentials["expires_at"] = selected.Credentials["expires_at"]
		credentials := antigravityRefreshReplacement()
		credentials["project_id"] = "new-project-after-refresh"
		executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: credentials}
		provider := NewAntigravityTokenProvider(repo, nil, nil)
		provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), executor)
		token, err := provider.GetAccessToken(context.Background(), selected)
		require.ErrorIs(t, err, ErrAntigravityManagerRefreshChanged)
		require.Empty(t, token)
		require.Equal(t, 1, executor.refreshCalls)
		require.Equal(t, "synthetic-project", selected.GetCredential("project_id"))
		require.Zero(t, repo.stateWrites)
	})
}

func TestAntigravityManagerRoutingSnapshotDeeplyFreezesNestedConfig(t *testing.T) {
	repo, selected := antigravityRoutingFixture(t)
	readRepo := &antigravityRoutingReadRepo{antigravityManagedRefreshRepo: repo}
	readRepo.onRead = func(read int) {
		if read == 1 {
			// Simulate a caller-owned object changing during a repository read.
			// Capturing only shallow map pointers would incorrectly accept it.
			selected.Credentials["model_mapping"].(map[string]any)["test-model"] = "changed-model"
			repo.account.Credentials["model_mapping"].(map[string]any)["test-model"] = "changed-model"
		}
	}
	token, err := NewAntigravityTokenProvider(readRepo, nil, nil).GetAccessToken(context.Background(), selected)
	require.ErrorIs(t, err, ErrAntigravityManagerRefreshChanged)
	require.Empty(t, token)
}

func TestAntigravityManagerRoutingSnapshotFourProtocolsStopBeforeFirstUpstreamRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"claude", "gemini", "chat", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			repo, selected := antigravityRoutingFixture(t)
			repo.account.Credentials["project_id"] = "different-project"
			readRepo := &antigravityRoutingReadRepo{antigravityManagedRefreshRepo: repo}
			upstream := &queuedHTTPUpstreamStub{}
			svc := &AntigravityGatewayService{
				settingService: NewSettingService(&antigravitySettingRepoStub{}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}),
				tokenProvider:  NewAntigravityTokenProvider(readRepo, nil, nil), httpUpstream: upstream,
			}
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			var body string
			switch protocol {
			case "claude", "chat":
				body = `{"model":"test-model","messages":[{"role":"user","content":"hello"}],"max_tokens":64}`
			case "gemini":
				body = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
			case "responses":
				body = `{"model":"test-model","input":"hello"}`
			}
			c.Request = httptest.NewRequest(http.MethodPost, "/synthetic-test", strings.NewReader(body))
			var err error
			switch protocol {
			case "claude":
				_, err = svc.Forward(context.Background(), c, selected, []byte(body), false)
			case "gemini":
				_, err = svc.ForwardGemini(context.Background(), c, selected, "test-model", "generateContent", false, []byte(body), false)
			case "chat":
				_, err = svc.ForwardAsChatCompletions(context.Background(), c, selected, []byte(body), nil)
			case "responses":
				_, err = svc.ForwardAsResponses(context.Background(), c, selected, []byte(body), nil)
			}
			require.Error(t, err)
			require.Zero(t, upstream.callCount, "no generation request may combine a new token with an old selected project")
			require.Equal(t, 1, readRepo.reads, "the protocol must reach the selected-versus-durable check")
			require.Zero(t, repo.beginCalls)
			require.Zero(t, repo.stateWrites)
		})
	}
}
