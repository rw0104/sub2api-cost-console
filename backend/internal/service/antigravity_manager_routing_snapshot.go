package service

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"
)

// antigravityManagerRoutingSnapshot freezes the selected request's non-token
// configuration by value, including nested credential/extra maps. Only the
// digest survives; raw proxy authentication and header values are never logged
// or exposed. This is a consistency check, not a persisted identity/auth epoch.
type antigravityManagerRoutingSnapshot struct {
	digest [sha256.Size]byte
}

type antigravityManagerRoutingProxy struct {
	ID            int64
	Protocol      string
	Host          string
	Port          int
	Username      string
	Password      string
	Status        string
	ExpiresAt     string
	FallbackMode  string
	BackupProxyID *int64
}

func captureAntigravityManagerRoutingSnapshot(account *Account) (*antigravityManagerRoutingSnapshot, error) {
	if account == nil {
		return nil, ErrAntigravityManagerRefreshChanged
	}
	credentials := make(map[string]any, len(account.Credentials))
	for key, value := range account.Credentials {
		switch key {
		case "access_token", "refresh_token", "expires_at", "expires_in", "_token_version":
			// Token rotation metadata may change without changing the request.
		default:
			// token_type is intentionally included: a different authentication
			// scheme is not a mere token/expiry rotation.
			credentials[key] = value
		}
	}
	extras := make(map[string]any)
	// Only configuration that influences Antigravity routing, credits, privacy,
	// queueing, or request limits belongs here. Runtime usage/quota observations,
	// model_rate_limits, last-used timestamps, and display metadata do not.
	for _, key := range []string{
		AntigravityQuotaProtectionKey,
		"mixed_scheduling", "allow_overages", "privacy_mode", antigravityProjectIDFallbackCredentialKey,
		"user_msg_queue_mode", "user_msg_queue_enabled", "max_sessions", "session_idle_timeout_minutes",
		"base_rpm", "rpm_strategy", "rpm_sticky_buffer", "window_cost_limit", "window_cost_sticky_reserve",
		"quota_limit", "quota_daily_limit", "quota_weekly_limit", "quota_daily_reset_mode", "quota_daily_reset_hour",
		"quota_weekly_reset_mode", "quota_weekly_reset_day", "quota_weekly_reset_hour", "quota_reset_timezone",
	} {
		if value, exists := account.Extra[key]; exists {
			extras[key] = value
		}
	}
	groups := append([]int64{}, account.GroupIDs...)
	slices.Sort(groups)
	groups = slices.Compact(groups)
	var proxy *antigravityManagerRoutingProxy
	if account.ProxyID != nil && account.Proxy != nil {
		p := account.Proxy
		proxy = &antigravityManagerRoutingProxy{
			ID: p.ID, Protocol: p.Protocol, Host: p.Host, Port: p.Port,
			Username: p.Username, Password: p.Password, Status: p.Status,
			ExpiresAt:    antigravityManagerRoutingTime(p.ExpiresAt),
			FallbackMode: p.FallbackMode, BackupProxyID: p.BackupProxyID,
		}
	}
	view := struct {
		ID                 int64
		Platform           string
		Type               string
		GroupIDs           []int64
		ProxyID            *int64
		Proxy              *antigravityManagerRoutingProxy
		Concurrency        int
		Status             string
		Schedulable        bool
		AccountExpiresAt   string
		AutoPauseOnExpired bool
		Credentials        map[string]any
		Extra              map[string]any
	}{
		ID: account.ID, Platform: account.Platform, Type: account.Type, GroupIDs: groups,
		ProxyID: account.ProxyID, Proxy: proxy, Concurrency: account.Concurrency,
		Status: account.Status, Schedulable: account.Schedulable,
		AccountExpiresAt: antigravityManagerRoutingTime(account.ExpiresAt), AutoPauseOnExpired: account.AutoPauseOnExpired,
		Credentials: credentials, Extra: extras,
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return nil, ErrAntigravityManagerRefreshChanged
	}
	return &antigravityManagerRoutingSnapshot{digest: sha256.Sum256(encoded)}, nil
}

func (snapshot *antigravityManagerRoutingSnapshot) matches(account *Account) bool {
	if snapshot == nil {
		return false
	}
	current, err := captureAntigravityManagerRoutingSnapshot(account)
	return err == nil && current.digest == snapshot.digest
}

func antigravityManagerRoutingTime(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}
