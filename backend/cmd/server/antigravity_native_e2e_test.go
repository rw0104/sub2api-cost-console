//go:build antigravity_native_e2e

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
	"github.com/tidwall/gjson"
	"golang.org/x/crypto/bcrypt"
)

const (
	nativeClaudeModel   = "claude-sonnet-4-5"
	nativeGeminiModel   = "gemini-3-flash"
	nativeProject       = "synthetic-native-project"
	nativeIdentity      = "synthetic-native-google-id"
	nativeSourceEmail   = "synthetic-source@example.invalid"
	nativeBaseURL       = "https://cloudcode-pa.googleapis.com/v1internal:"
	nativeAdminEmail    = "native-admin@example.invalid"
	nativeAdminPassword = "Native-fixture-Only!42"
)

// Both outbound adapters are bound to one application instance. The actual
// HTTP handlers, scheduler, account repositories and billing workers run unchanged.
type nativeAntigravityUpstream struct {
	t                             *testing.T
	db                            *sql.DB
	initial, rotated, access      string
	accountID                     atomic.Int64
	verificationCalls             atomic.Int32
	closedBodies                  atomic.Int32
	inferences                    atomic.Int32
	mu                            sync.Mutex
	expectedModel, expectedMarker string
}

type nativeTrackedBody struct {
	io.Reader
	closed *atomic.Int32
}

func (b *nativeTrackedBody) Close() error {
	b.closed.Add(1)
	return nil
}

func (u *nativeAntigravityUpstream) response(mime, body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {mime}},
		Body:       &nativeTrackedBody{Reader: strings.NewReader(body), closed: &u.closedBodies},
	}
}

func (u *nativeAntigravityUpstream) reject(reason string) (*http.Response, error) {
	// Never echo the request, authorization header or a secret-bearing body.
	u.t.Errorf("Unexpected synthetic outbound request: %s", reason)
	return nil, fmt.Errorf("synthetic upstream rejected %s", reason)
}

func (u *nativeAntigravityUpstream) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if _, ok := req.Context().Deadline(); !ok {
		return u.reject("missing verification deadline")
	}
	step := u.verificationCalls.Add(1)
	if step > 1 && req.Header.Get("Authorization") != "Bearer "+u.access {
		return u.reject("incorrect verification authorization")
	}
	switch step {
	case 1:
		if req.Method != http.MethodPost || req.URL.String() != antigravity.TokenURL || req.ParseForm() != nil ||
			req.Form.Get("client_id") != antigravity.ClientID || req.Form.Get("client_secret") != "synthetic-client" ||
			req.Form.Get("grant_type") != "refresh_token" || req.Form.Get("refresh_token") != u.initial {
			return u.reject("invalid refresh request")
		}
		return u.response("application/json", fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer","expires_in":3600}`, u.access, u.rotated)), nil
	case 2:
		if req.Method != http.MethodGet || req.URL.String() != antigravity.UserInfoURL {
			return u.reject("invalid identity request")
		}
		var persisted bool
		err := u.db.QueryRowContext(req.Context(), `SELECT credentials->>'refresh_token'=$2 AND credentials->>'access_token'=$3
			AND status='inactive' AND NOT schedulable FROM accounts WHERE id=$1`, u.accountID.Load(), u.rotated, u.access).Scan(&persisted)
		if err != nil || !persisted {
			return u.reject("rotation must be committed before reading identity")
		}
		return u.response("application/json", fmt.Sprintf(`{"id":%q,"email":%q,"verified_email":true}`, nativeIdentity, nativeSourceEmail)), nil
	case 3:
		if req.Method != http.MethodPost || req.URL.String() != nativeBaseURL+"loadCodeAssist" {
			return u.reject("invalid project request")
		}
		return u.response("application/json", fmt.Sprintf(`{"cloudaicompanionProject":%q,"currentTier":{"id":"free-tier"}}`, nativeProject)), nil
	case 4:
		var request struct {
			Project string `json:"project"`
		}
		if req.Method != http.MethodPost || req.URL.String() != nativeBaseURL+"fetchAvailableModels" ||
			json.NewDecoder(req.Body).Decode(&request) != nil || request.Project != nativeProject {
			return u.reject("invalid quota request")
		}
		return u.response("application/json", fmt.Sprintf(`{"models":{%q:{"quotaInfo":{"remainingFraction":0.8}},%q:{"quotaInfo":{"remainingFraction":0.8}}}}`, nativeClaudeModel, nativeGeminiModel)), nil
	default:
		return u.reject("unplanned verification, retry or side effect")
	}
}

func (u *nativeAntigravityUpstream) expect(model, marker string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.expectedModel, u.expectedMarker = model, marker
}

func (u *nativeAntigravityUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	number := u.inferences.Add(1)
	defer req.Body.Close()
	if req.Method != http.MethodPost || req.URL.String() != nativeBaseURL+"streamGenerateContent?alt=sse" {
		return u.reject("incorrect inference endpoint")
	}
	if req.Header.Get("Authorization") != "Bearer "+u.access || accountID != u.accountID.Load() || proxy != "" || concurrency != 4 {
		return u.reject("unexpected inference identity or proxy")
	}
	u.mu.Lock()
	model, marker := u.expectedModel, u.expectedMarker
	u.mu.Unlock()
	if req.Header.Get("Content-Encoding") != "gzip" {
		return u.reject("expected gzip inference body")
	}
	reader, err := gzip.NewReader(req.Body)
	if err != nil {
		return u.reject("invalid gzip inference body")
	}
	defer func() { _ = reader.Close() }()
	body, err := io.ReadAll(io.LimitReader(reader, 1<<20))
	if err != nil || model == "" || marker == "" || gjson.GetBytes(body, "model").String() != model ||
		gjson.GetBytes(body, "project").String() != nativeProject || !bytes.Contains(body, []byte(marker)) {
		return u.reject("wrong project, model or message")
	}
	requestID := fmt.Sprintf("native-e2e-%d", number)
	resp := u.response("text/event-stream", fmt.Sprintf(`data: {"response":{"responseId":%q,"candidates":[{"content":{"role":"model","parts":[{"text":"native-ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":5,"totalTokenCount":105}}}`+"\n\n", requestID))
	resp.Header.Set("X-Request-ID", requestID)
	return resp, nil
}

func (u *nativeAntigravityUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

func (u *nativeAntigravityUpstream) verificationClient(proxy string, limit int64) (service.AntigravityManagerVerificationClient, error) {
	if proxy != "" || limit <= 0 {
		return nil, fmt.Errorf("unexpected verification transport configuration")
	}
	return service.NewAntigravityManagerVerificationHTTPClientWithTransport(u, "synthetic-client", limit)
}

type nativeAntigravityApp struct {
	t             *testing.T
	db            *sql.DB
	adminID       int64
	client        *http.Client
	base, session string
	upstream      *nativeAntigravityUpstream
}

type nativeGatewayFixtureOptions struct {
	pricingJSON  string
	wrapUpstream func(*nativeAntigravityUpstream) service.HTTPUpstream
}

func newNativeAntigravityApp(t *testing.T, options ...nativeGatewayFixtureOptions) *nativeAntigravityApp {
	t.Helper()
	require.LessOrEqual(t, len(options), 1)
	var fixture nativeGatewayFixtureOptions
	if len(options) == 1 {
		fixture = options[0]
		if fixture.pricingJSON != "" {
			require.True(t, json.Valid([]byte(fixture.pricingJSON)))
		}
	}
	ctx := context.Background()
	const database = "native_ag_e2e"
	const dbPassword = "isolated-native-only"
	pg, err := tcpostgres.Run(ctx, "postgres:18.1-alpine3.23", tcpostgres.WithDatabase(database), tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword(dbPassword), tcpostgres.BasicWaitStrategies())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pg.Terminate(ctx)) })
	redis, err := tcredis.Run(ctx, "redis:8.4-alpine")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, redis.Terminate(ctx)) })
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable", "TimeZone=UTC")
	require.NoError(t, err)
	pgURL, err := url.Parse(dsn)
	require.NoError(t, err)
	redisHost, err := redis.Host(ctx)
	require.NoError(t, err)
	redisPort, err := redis.MappedPort(ctx, "6379/tcp")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	pwHash, err := bcrypt.GenerateFromPassword([]byte(nativeAdminPassword), bcrypt.DefaultCost)
	require.NoError(t, err)
	var adminID int64
	require.NoError(t, db.QueryRow(`INSERT INTO users(email,password_hash,role,balance,concurrency) VALUES($1,$2,'admin',100,16) RETURNING id`, nativeAdminEmail, string(pwHash)).Scan(&adminID))
	_, err = db.Exec(`INSERT INTO settings(key,value) VALUES
		('openai_codex_version_auto_sync_enabled','false'),('claude_code_version_auto_sync_enabled','false')
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	require.NoError(t, err)
	root := t.TempDir()
	var priceRequests atomic.Int32
	pricing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pricing" || r.Method != http.MethodGet {
			t.Errorf("Unexpected pricing path %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		priceRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if fixture.pricingJSON != "" {
			_, _ = io.WriteString(w, fixture.pricingJSON)
			return
		}
		_, _ = fmt.Fprintf(w, `{%q:{"input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"litellm_provider":"anthropic","mode":"chat"},%q:{"input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"litellm_provider":"gemini","mode":"chat"}}`, nativeClaudeModel, nativeGeminiModel)
	}))
	t.Cleanup(pricing.Close)
	pgPort, err := strconv.Atoi(pgURL.Port())
	require.NoError(t, err)
	cfg := map[string]any{
		"server":        map[string]any{"host": "127.0.0.1", "mode": "release"},
		"database":      map[string]any{"host": pgURL.Hostname(), "port": pgPort, "user": "postgres", "password": dbPassword, "dbname": database, "sslmode": "disable"},
		"redis":         map[string]any{"host": redisHost, "port": redisPort.Int(), "db": 0, "password": ""},
		"jwt":           map[string]string{"secret": strings.Repeat("native-e2e-only-", 4)},
		"totp":          map[string]string{"encryption_key": strings.Repeat("d", 64)},
		"pricing":       map[string]any{"remote_url": pricing.URL + "/pricing", "hash_url": "", "data_dir": filepath.Join(root, "pricing"), "fallback_file": ""},
		"token_refresh": map[string]any{"enabled": false},
		// The only HTTP URL supplied by this private config serves local prices.
		"security": map[string]any{"url_allowlist": map[string]any{"enabled": false, "allow_private_hosts": true, "allow_insecure_http": true}},
	}
	cfgBody, err := json.Marshal(cfg)
	require.NoError(t, err)
	cfgFile := filepath.Join(root, "config.yaml")
	require.NoError(t, os.WriteFile(cfgFile, cfgBody, 0600))
	for k, v := range map[string]string{
		"CONFIG_FILE": cfgFile, "DATA_DIR": root, "PLUGINS_DATA_DIR": filepath.Join(root, "plugins"),
		"PRICING_REMOTE_URL": pricing.URL + "/pricing", "PRICING_HASH_URL": "", "PRICING_DATA_DIR": filepath.Join(root, "pricing"),
		"DATABASE_HOST": pgURL.Hostname(), "DATABASE_PORT": pgURL.Port(), "DATABASE_USER": "postgres", "DATABASE_PASSWORD": dbPassword,
		"DATABASE_DBNAME": database, "DATABASE_SSLMODE": "disable", "REDIS_HOST": redisHost, "REDIS_PORT": redisPort.Port(), "REDIS_PASSWORD": "", "REDIS_DB": "0",
		"RUN_MODE": "standard", "TOKEN_REFRESH_ENABLED": "false", "GATEWAY_ANTIGRAVITY_FORWARD_BASE_URL": "production",
	} {
		t.Setenv(k, v)
	}
	upstream := &nativeAntigravityUpstream{t: t, db: db, initial: "SYNTHETIC_INITIAL_" + uuid.NewString(), rotated: "SYNTHETIC_ROTATED_" + uuid.NewString(), access: "SYNTHETIC_ACCESS_" + uuid.NewString()}
	var transport service.HTTPUpstream = upstream
	if fixture.wrapUpstream != nil {
		transport = fixture.wrapUpstream(upstream)
		require.NotNil(t, transport)
	}
	app, err := initializeApplicationWithAntigravityDependencies(handler.BuildInfo{Version: strings.TrimSpace(embeddedVersion), BuildType: "antigravity-native-e2e"}, service.AntigravityNativeDependencies{
		VerificationClientFactory: upstream.verificationClient, HTTPUpstream: transport,
	})
	require.NoError(t, err)
	// Cleanup runs in reverse order. Check the deferred account write after
	// application shutdown, before closing the independent test DB connection.
	t.Cleanup(func() {
		if upstream.inferences.Load() == 0 {
			return
		}
		var persisted bool
		require.NoError(t, db.QueryRow("SELECT last_used_at IS NOT NULL FROM accounts WHERE id=$1", upstream.accountID.Load()).Scan(&persisted))
		require.True(t, persisted, "shutdown must flush the last successful request before closing the database")
	})
	t.Cleanup(app.Cleanup)
	// This opt-in suite owns its process, just like runMainServer. Stop HTTP
	// first, then flush the process-wide error queue while its DB is available.
	t.Cleanup(func() {
		require.True(t, handler.StopOpsErrorLogWorkers(), "ops error workers did not drain")
		require.Equal(t, handler.OpsErrorLogEnqueuedTotal(), handler.OpsErrorLogProcessedTotal())
	})
	server := httptest.NewServer(app.Server.Handler)
	t.Cleanup(server.Close)
	require.Eventually(t, func() bool { return priceRequests.Load() > 0 }, 5*time.Second, 50*time.Millisecond, "local pricing fixture must be loaded")
	return &nativeAntigravityApp{t: t, db: db, adminID: adminID, base: server.URL, upstream: upstream, client: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (a *nativeAntigravityApp) request(method, path string, payload any, headers map[string]string, expected int) []byte {
	a.t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		require.NoError(a.t, err)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.base+path, body)
	require.NoError(a.t, err)
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := a.client.Do(req)
	require.NoError(a.t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	require.NoError(a.t, err)
	for _, secret := range []string{a.upstream.initial, a.upstream.rotated, a.upstream.access, nativeIdentity} {
		require.False(a.t, bytes.Contains(raw, []byte(secret)), "response included a private fixture value at %s", path)
	}
	if expected != res.StatusCode {
		a.t.Fatalf("%s %s returned HTTP %d, expected %d (reason=%s, type=%s)", method, path, res.StatusCode, expected,
			gjson.GetBytes(raw, "reason").String(), gjson.GetBytes(raw, "error.type").String())
	}
	if path == fmt.Sprintf("/api/v1/admin/accounts/%d/schedulable", a.upstream.accountID.Load()) {
		// The full administrator account DTO explicitly exposes editable project_id.
		// Only this field may contain it. The lifecycle and inference DTOs omit it.
		var envelope map[string]any
		require.NoError(a.t, json.Unmarshal(raw, &envelope))
		account, ok := envelope["data"].(map[string]any)
		require.True(a.t, ok)
		credentials, ok := account["credentials"].(map[string]any)
		require.True(a.t, ok)
		require.True(a.t, credentials["project_id"] == nativeProject)
		require.NotContains(a.t, credentials, "access_token")
		require.NotContains(a.t, credentials, "refresh_token")
		delete(credentials, "project_id")
		safe, err := json.Marshal(envelope)
		require.NoError(a.t, err)
		require.False(a.t, bytes.Contains(safe, []byte(nativeProject)), "project ID outside the administrator DTO field")
	} else {
		require.False(a.t, bytes.Contains(raw, []byte(nativeProject)), "response included project ID at %s", path)
	}
	return raw
}

func (a *nativeAntigravityApp) api(method, path string, payload any, expected int) gjson.Result {
	a.t.Helper()
	headers := map[string]string{}
	if a.session != "" {
		headers["Authorization"] = "Bearer " + a.session
	}
	raw := a.request(method, "/api/v1"+path, payload, headers, expected)
	require.True(a.t, json.Valid(raw))
	return gjson.GetBytes(raw, "data")
}

func (a *nativeAntigravityApp) group(name string, aliases ...[2]string) (int64, int64, string) {
	a.t.Helper()
	models := []string{nativeClaudeModel, nativeGeminiModel}
	routes := [][2]string{{nativeClaudeModel, nativeClaudeModel}, {nativeGeminiModel, nativeGeminiModel}}
	for _, alias := range aliases {
		models = append(models, alias[0])
		routes = append(routes, alias)
	}
	group := a.api("POST", "/admin/groups", map[string]any{
		"name": name, "platform": "composite", "rate_multiplier": 1, "subscription_type": "standard",
		"model_allowlist": map[string]any{"enabled": true, "models": models},
	}, 200)
	id := group.Get("id").Int()
	require.Positive(a.t, id)
	for _, route := range routes {
		a.api("POST", fmt.Sprintf("/admin/groups/%d/composite-routes", id), map[string]any{
			"public_model": route[0], "match_type": "exact", "target_platform": "antigravity", "upstream_model": route[1], "endpoint": "any", "enabled": true,
		}, 201)
	}
	key := a.api("POST", "/keys", map[string]any{"name": name, "group_id": id}, 200)
	require.Positive(a.t, key.Get("id").Int())
	require.NotEmpty(a.t, key.Get("key").String())
	return id, key.Get("id").Int(), key.Get("key").String()
}

func (a *nativeAntigravityApp) importAccount(groupID int64) int64 {
	a.t.Helper()
	document := fmt.Sprintf(`[{"email":%q,"refresh_token":%q},{"email":"duplicate@example.invalid","refresh_token":%q},{"email":"invalid@example.invalid","refresh_token":42}]`,
		nativeSourceEmail, a.upstream.initial, a.upstream.initial)
	const base = "/admin/accounts/import/antigravity-manager/"
	input := map[string]any{"data": document, "options": map[string]any{"group_ids": []int64{groupID}, "concurrency": 4}}
	preview := a.api("POST", base+"preview", input, 200)
	require.Equal(a.t, "candidate", preview.Get("rows.0.state").String())
	require.Equal(a.t, "duplicate", preview.Get("rows.1.state").String())
	require.Equal(a.t, "invalid", preview.Get("rows.2.state").String())
	var accounts int
	require.NoError(a.t, a.db.QueryRow("SELECT COUNT(*) FROM accounts WHERE platform='antigravity'").Scan(&accounts))
	require.Zero(a.t, accounts)
	input["batch_id"] = preview.Get("batch_id").String()
	input["selected_indexes"] = []int{0}
	confirmed := a.api("POST", base+"confirm", input, 200)
	id := confirmed.Get("rows.0.account_id").Int()
	require.Positive(a.t, id)
	a.upstream.accountID.Store(id)
	require.EqualValues(a.t, 1, confirmed.Get("created").Int())
	replay := a.api("POST", base+"confirm", input, 200)
	require.True(a.t, replay.Get("replayed").Bool())
	require.Equal(a.t, id, replay.Get("rows.0.account_id").Int())
	var inactive bool
	require.NoError(a.t, a.db.QueryRow(`SELECT COUNT(*)=1 AND bool_and(a.status='inactive' AND NOT a.schedulable AND l.state='pending_verification')
		FROM accounts a JOIN antigravity_manager_account_lifecycle l ON l.account_id=a.id
		JOIN account_groups ag ON ag.account_id=a.id WHERE ag.group_id=$1`, groupID).Scan(&inactive))
	require.True(a.t, inactive)
	a.api("PUT", fmt.Sprintf("/admin/accounts/%d", id), map[string]any{
		"credentials": map[string]any{"refresh_token": a.upstream.initial, "model_mapping": map[string]string{
			nativeClaudeModel: nativeClaudeModel, nativeGeminiModel: nativeGeminiModel,
		}},
	}, 200)
	return id
}

type nativeGatewayCase struct {
	protocol, path, model string
	stream                bool
}

func (c nativeGatewayCase) request(key, marker string) (map[string]any, map[string]string) {
	headers := map[string]string{}
	data := map[string]any{"model": c.model, "stream": c.stream}
	switch c.protocol {
	case "messages":
		headers["x-api-key"] = key
		headers["anthropic-version"] = "2023-06-01"
		data["max_tokens"] = 32
		data["messages"] = []map[string]string{{"role": "user", "content": marker}}
	case "chat":
		headers["Authorization"] = "Bearer " + key
		data["messages"] = []map[string]string{{"role": "user", "content": marker}}
		if c.stream {
			data["stream_options"] = map[string]bool{"include_usage": true}
		}
	case "responses":
		headers["Authorization"] = "Bearer " + key
		data["input"] = marker
	case "gemini":
		headers["x-goog-api-key"] = key
		data = map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []map[string]string{{"text": marker}}}}}
	}
	return data, headers
}

func (a *nativeAntigravityApp) gateway(c nativeGatewayCase, key string, expected int) {
	a.t.Helper()
	marker := "native-request-" + uuid.NewString()
	payload, headers := c.request(key, marker)
	a.upstream.expect(c.model, marker)
	raw := a.request("POST", c.path, payload, headers, expected)
	if expected == http.StatusUnauthorized {
		// Authentication fails in the common API-key middleware, before the
		// protocol-specific gateway error writers can run.
		require.Equal(a.t, "INVALID_API_KEY", gjson.GetBytes(raw, "code").String())
		return
	}
	if expected != 200 {
		require.True(a.t, gjson.GetBytes(raw, "error").Exists(), "denied gateway call must return a protocol error")
		return
	}
	if c.stream {
		assertNativeStream(a.t, c.protocol, raw)
		return
	}
	var textPath, stopPath, stop, inputPath, outputPath string
	switch c.protocol {
	case "messages":
		textPath, stopPath, stop = "content.0.text", "stop_reason", "end_turn"
		inputPath, outputPath = "usage.input_tokens", "usage.output_tokens"
	case "chat":
		textPath, stopPath, stop = "choices.0.message.content", "choices.0.finish_reason", "stop"
		inputPath, outputPath = "usage.prompt_tokens", "usage.completion_tokens"
	case "responses":
		textPath, stopPath, stop = "output.0.content.0.text", "status", "completed"
		inputPath, outputPath = "usage.input_tokens", "usage.output_tokens"
	case "gemini":
		textPath, stopPath, stop = "candidates.0.content.parts.0.text", "candidates.0.finishReason", "STOP"
		inputPath, outputPath = "usageMetadata.promptTokenCount", "usageMetadata.candidatesTokenCount"
	}
	require.Equal(a.t, "native-ok", gjson.GetBytes(raw, textPath).String(), c.protocol)
	require.Equal(a.t, stop, gjson.GetBytes(raw, stopPath).String(), c.protocol)
	require.EqualValues(a.t, 100, gjson.GetBytes(raw, inputPath).Int(), c.protocol)
	require.EqualValues(a.t, 5, gjson.GetBytes(raw, outputPath).Int(), c.protocol)
}

func assertNativeStream(t *testing.T, protocol string, raw []byte) {
	t.Helper()
	var text strings.Builder
	var terminal int
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		require.Zero(t, terminal, "received data after terminal event for %s", protocol)
		if protocol == "chat" && data == "[DONE]" {
			terminal++
			continue
		}
		require.True(t, gjson.Valid(data), "invalid SSE data for %s", protocol)
		event := gjson.Parse(data)
		switch protocol {
		case "messages":
			if event.Get("type").String() == "content_block_delta" {
				text.WriteString(event.Get("delta.text").String())
			}
			if event.Get("type").String() == "message_stop" {
				terminal++
			}
		case "responses":
			if event.Get("type").String() == "response.output_text.delta" {
				text.WriteString(event.Get("delta").String())
			}
			if event.Get("type").String() == "response.completed" {
				terminal++
			}
		case "chat":
			text.WriteString(event.Get("choices.0.delta.content").String())
		case "gemini":
			text.WriteString(event.Get("candidates.0.content.parts.0.text").String())
			if event.Get("candidates.0.finishReason").String() == "STOP" {
				terminal++
			}
		}
	}
	require.Equal(t, "native-ok", text.String(), protocol)
	require.Equal(t, 1, terminal, protocol)
}

func (a *nativeAntigravityApp) assertLedger(expected []nativeGatewayCase, groupID, keyID int64) {
	a.t.Helper()
	count := len(expected)
	require.EqualValues(a.t, count, a.upstream.inferences.Load(), "unexpected inference count")
	var actualRows int
	var actualCost, balance float64
	wantCost := float64(count) * 0.00011
	require.EventuallyWithT(a.t, func(check *assert.CollectT) {
		err := a.db.QueryRow(`SELECT count(*), COALESCE(sum(actual_cost),0), (SELECT balance FROM users WHERE id=$1)
			FROM usage_logs WHERE user_id=$1`, a.adminID).Scan(&actualRows, &actualCost, &balance)
		require.NoError(check, err)
		require.Equal(check, count, actualRows)
		require.InDelta(check, wantCost, actualCost, 1e-8)
		require.InDelta(check, 100-wantCost, balance, 1e-8)
	}, 10*time.Second, 50*time.Millisecond)
	rows, err := a.db.Query(`SELECT request_id,account_id,api_key_id,group_id,model,stream,input_tokens,output_tokens,
		cache_creation_tokens,cache_read_tokens,actual_cost FROM usage_logs WHERE user_id=$1 ORDER BY id`, a.adminID)
	require.NoError(a.t, err)
	defer rows.Close()
	seen := map[string]bool{}
	for i := 0; rows.Next(); i++ {
		var requestID, model string
		var gotID, gotKey, gotGroup int64
		var stream bool
		var input, output, cacheCreate, cacheRead int
		var cost float64
		require.NoError(a.t, rows.Scan(&requestID, &gotID, &gotKey, &gotGroup, &model, &stream, &input, &output, &cacheCreate, &cacheRead, &cost))
		require.Less(a.t, i, count)
		require.NotEmpty(a.t, requestID)
		require.False(a.t, seen[requestID], "request IDs must be unique")
		seen[requestID] = true
		require.Equal(a.t, a.upstream.accountID.Load(), gotID)
		require.Equal(a.t, keyID, gotKey)
		require.Equal(a.t, groupID, gotGroup)
		require.Equal(a.t, expected[i].model, model)
		require.Equal(a.t, expected[i].stream, stream)
		require.Equal(a.t, 100, input)
		require.Equal(a.t, 5, output)
		require.Zero(a.t, cacheCreate)
		require.Zero(a.t, cacheRead)
		require.Less(a.t, math.Abs(cost-0.00011), 1e-8)
	}
	require.NoError(a.t, rows.Err())
	require.Len(a.t, seen, count)
}

func (a *nativeAntigravityApp) assertAudit() {
	a.t.Helper()
	// The audit writer is asynchronous. Wait only on its durable output.
	require.EventuallyWithT(a.t, func(check *assert.CollectT) {
		var actions, posts, omitted, leaked int
		err := a.db.QueryRow(`SELECT COUNT(DISTINCT action),
			COUNT(*) FILTER (WHERE method='POST'),
			COUNT(*) FILTER (WHERE method='POST' AND request_body='<credential-bearing body omitted>'),
			COUNT(*) FILTER (WHERE strpos(request_body || extra::text,$2)>0 OR strpos(request_body || extra::text,$3)>0
				OR strpos(request_body || extra::text,$4)>0 OR strpos(request_body || extra::text,$5)>0
				OR strpos(request_body || extra::text,$6)>0)
			FROM audit_logs WHERE actor_user_id=$1 AND action LIKE 'admin.accounts.antigravity_%'`,
			a.adminID, a.upstream.initial, a.upstream.rotated, a.upstream.access, nativeIdentity, nativeProject).Scan(&actions, &posts, &omitted, &leaked)
		require.NoError(check, err)
		require.Equal(check, 5, actions)
		require.Equal(check, 7, posts)
		require.Equal(check, posts, omitted)
		require.Zero(check, leaked)
	}, 5*time.Second, 50*time.Millisecond)
}

// TestAntigravityNativeProductionE2E exercises the installed host's native
// HTTP entry points against isolated PostgreSQL and Redis and synthetic peers.
func TestAntigravityNativeProductionE2E(t *testing.T) {
	a := newNativeAntigravityApp(t)
	login := a.api("POST", "/auth/login", map[string]string{"email": nativeAdminEmail, "password": nativeAdminPassword}, 200)
	a.session = login.Get("access_token").String()
	require.NotEmpty(t, a.session)
	compliance := a.api("GET", "/admin/compliance", nil, 200)
	a.api("POST", "/admin/compliance/accept", map[string]string{"phrase": compliance.Get("ack_phrase_en").String(), "language": "en"}, 200)

	groupID, keyID, key := a.group("native-authorized")
	_, _, unboundKey := a.group("native-other-group")
	accountID := a.importAccount(groupID)
	lifecycle := fmt.Sprintf("/admin/accounts/%d/antigravity/", accountID)
	initial := a.api("GET", lifecycle+"verification", nil, 200)
	require.Equal(t, "pending_verification", initial.Get("state").String())
	require.False(t, initial.Get("schedulable").Bool())
	messages := nativeGatewayCase{protocol: "messages", path: "/v1/messages", model: nativeClaudeModel}
	a.gateway(messages, key, http.StatusServiceUnavailable)
	a.assertLedger(nil, groupID, keyID)
	require.Zero(t, a.upstream.verificationCalls.Load())

	verify := map[string]string{"operation_id": uuid.NewString(), "expected_updated_at": initial.Get("account_updated_at").String()}
	verified := a.api("POST", lifecycle+"verify", verify, 200)
	require.Equal(t, "verified_ready", verified.Get("state").String(), verified.Get("reason").String())
	require.True(t, verified.Get("can_activate").Bool(), verified.Get("reason").String())
	require.Equal(t, "inactive", verified.Get("status").String())
	require.False(t, verified.Get("schedulable").Bool())
	proof := verified.Get("verification_id").String()
	require.NotEmpty(t, proof)
	replayed := a.api("POST", lifecycle+"verify", verify, 200)
	require.Equal(t, proof, replayed.Get("verification_id").String())
	require.EqualValues(t, 4, a.upstream.verificationCalls.Load())
	require.EqualValues(t, 4, a.upstream.closedBodies.Load())
	a.gateway(messages, key, http.StatusServiceUnavailable)
	a.assertLedger(nil, groupID, keyID)

	activate := map[string]string{"verification_id": proof, "expected_updated_at": verified.Get("account_updated_at").String()}
	active := a.api("POST", lifecycle+"activate", activate, 200)
	require.Equal(t, "active_verified", active.Get("state").String())
	require.True(t, active.Get("schedulable").Bool())
	require.True(t, a.api("POST", lifecycle+"activate", activate, 200).Get("schedulable").Bool())
	a.assertLedger(nil, groupID, keyID)
	a.gateway(messages, unboundKey, http.StatusServiceUnavailable)
	a.gateway(messages, "sk-synthetic-unknown-key", http.StatusUnauthorized)
	a.gateway(nativeGatewayCase{protocol: "messages", path: "/v1/messages", model: "disallowed-native-model"}, key, http.StatusNotFound)
	a.assertLedger(nil, groupID, keyID)

	cases := []nativeGatewayCase{
		messages,
		{protocol: "gemini", path: "/v1beta/models/" + nativeGeminiModel + ":generateContent", model: nativeGeminiModel},
		{protocol: "chat", path: "/v1/chat/completions", model: nativeClaudeModel},
		{protocol: "responses", path: "/v1/responses", model: nativeClaudeModel},
	}
	var successful []nativeGatewayCase
	for _, stream := range []bool{false, true} {
		for _, c := range cases {
			c.stream = stream
			if c.protocol == "gemini" && stream {
				c.path = "/v1beta/models/" + nativeGeminiModel + ":streamGenerateContent?alt=sse"
			}
			t.Logf("Normal public gateway %s stream=%t", c.protocol, c.stream)
			a.gateway(c, key, http.StatusOK)
			successful = append(successful, c)
			a.assertLedger(successful, groupID, keyID)
		}
	}
	require.EqualValues(t, 12, a.upstream.closedBodies.Load())
	a.api("POST", fmt.Sprintf("/admin/accounts/%d/schedulable", accountID), map[string]bool{"schedulable": false}, 200)
	a.gateway(messages, key, http.StatusServiceUnavailable)
	a.assertLedger(successful, groupID, keyID)
	require.EqualValues(t, 4, a.upstream.verificationCalls.Load())
	a.assertAudit()
	t.Log("Validated 4 native protocols, 8 successful inferences, 8 usage rows, total cost 0.00088 and balance 99.99912")
}
