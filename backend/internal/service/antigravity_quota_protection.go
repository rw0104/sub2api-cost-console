package service

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	AntigravityQuotaProtectionKey = "antigravity_quota_protection"
	AntigravityQuotaSnapshotKey   = "antigravity_quota_snapshot"
)

type AntigravityQuotaProtectionPolicy struct {
	Mode           string
	ReservePercent int
	ResumePercent  int
	MaxAge         time.Duration
}

func quotaProtectionValue(number any) (float64, bool) {
	switch v := number.(type) {
	case float64:
		return v, !math.IsInf(v, 0) && !math.IsNaN(v)
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}

// A missing policy keeps the pre-existing admission rules. Only valid,
// explicitly enabled policies participate in provider quota accounting.
func AntigravityQuotaProtectionPolicyFor(extra map[string]any) (AntigravityQuotaProtectionPolicy, error) {
	raw, exists := extra[AntigravityQuotaProtectionKey]
	off := AntigravityQuotaProtectionPolicy{Mode: "off"}
	if !exists || raw == nil {
		return off, nil
	}
	invalid := func() (AntigravityQuotaProtectionPolicy, error) {
		return off, infraerrors.BadRequest("ANTIGRAVITY_QUOTA_POLICY_INVALID", "quota protection requires mode off, observe or enforce, integer thresholds 0 <= reserve < resume <= 100 and max_age_seconds between 180 and 3600")
	}
	values, ok := raw.(map[string]any)
	if !ok {
		return invalid()
	}
	mode, _ := values["mode"].(string)
	if mode == "off" {
		return off, nil
	}
	if mode != "observe" && mode != "enforce" {
		return invalid()
	}
	reserve, reserveOK := quotaProtectionValue(values["reserve_percent"])
	resume, resumeOK := quotaProtectionValue(values["resume_percent"])
	age, ageOK := quotaProtectionValue(values["max_age_seconds"])
	if !reserveOK || !resumeOK || !ageOK || reserve < 0 || resume > 100 || reserve >= resume ||
		age < 180 || age > 3600 || math.Trunc(reserve) != reserve || math.Trunc(resume) != resume || math.Trunc(age) != age {
		return invalid()
	}
	return AntigravityQuotaProtectionPolicy{Mode: mode, ReservePercent: int(reserve), ResumePercent: int(resume), MaxAge: time.Duration(age) * time.Second}, nil
}

func antigravityProtectionActive(account *Account) bool {
	if account == nil || account.Platform != PlatformAntigravity || account.Type != AccountTypeOAuth {
		return false
	}
	policy, err := AntigravityQuotaProtectionPolicyFor(account.Extra)
	return err == nil && policy.Mode != "off"
}

type AntigravityQuotaProtectionDecision struct {
	Mode    string
	Held    bool
	Blocked bool
	Reason  string
	Scope   string
	Window  string
}

func quotaProtectionMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func quotaProtectionTimestamp(value any) time.Time {
	raw, _ := value.(string)
	t, _ := time.Parse(time.RFC3339Nano, raw)
	return t
}

func quotaProtectionFresh(snapshot map[string]any, now time.Time, age time.Duration) bool {
	observed := quotaProtectionTimestamp(snapshot["observed_at"])
	return !observed.IsZero() && !observed.After(now) && now.Before(observed.Add(age))
}

func quotaProtectionPointHeld(point map[string]any, policy AntigravityQuotaProtectionPolicy, now time.Time) (held, known bool) {
	remaining, ok := quotaProtectionValue(point["remaining_percent"])
	if !ok || remaining < 0 || remaining > 100 {
		return false, false
	}
	if raw, exists := point["reset_at"]; exists && !quotaProtectionTimestamp(raw).After(now) {
		return false, false
	}
	previous, _ := point["held"].(bool)
	return remaining <= float64(policy.ReservePercent) || (previous && remaining < float64(policy.ResumePercent)), true
}

// Map only known families. Image quotas and unknown model families never
// inherit a text bucket merely because they belong to the same account.
func antigravityQuotaProtectionGroup(account *Account, model string) string {
	switch {
	case isAntigravityGeminiImageModel(model):
		return ""
	case isAntigravityGeminiModel(model):
		keys := antigravityModelRateLimitKeys(account, model)
		if len(keys) == 2 && keys[1] == antigravityArgonModelRateLimitKey {
			return "gemini-argon-wtu"
		}
		return "gemini"
	case strings.HasPrefix(model, "claude-"), strings.HasPrefix(model, "gpt-"):
		return "3p"
	default:
		return ""
	}
}

// EvaluateAntigravityQuotaProtection reads only the current account projection.
// It cannot mark an account schedulable or initiate network/database work.
func EvaluateAntigravityQuotaProtection(ctx context.Context, account *Account, requestedModel string, now time.Time) AntigravityQuotaProtectionDecision {
	if account == nil || account.Platform != PlatformAntigravity || account.Type != AccountTypeOAuth ||
		requestedModel == "" || account.Extra[AntigravityQuotaProtectionKey] == nil {
		return AntigravityQuotaProtectionDecision{Mode: "off"}
	}
	resolved := resolveFinalAntigravityModelKey(ctx, account, requestedModel)
	if resolved == "" {
		resolved = requestedModel
	}
	return EvaluateAntigravityResolvedQuotaProtection(account, resolved, now)
}

// EvaluateAntigravityResolvedQuotaProtection checks an actual outbound model
// after protocol-specific thinking selection or an administrator's fallback.
// Looking this ID up in the public alias map again could check a different pool.
func EvaluateAntigravityResolvedQuotaProtection(account *Account, resolvedModel string, now time.Time) AntigravityQuotaProtectionDecision {
	decision := AntigravityQuotaProtectionDecision{Mode: "off"}
	if account == nil || account.Platform != PlatformAntigravity || account.Type != AccountTypeOAuth || resolvedModel == "" {
		return decision
	}
	policy, err := AntigravityQuotaProtectionPolicyFor(account.Extra)
	if err != nil || policy.Mode == "off" {
		return decision
	}
	decision.Mode = policy.Mode
	snapshot := quotaProtectionMap(account.Extra[AntigravityQuotaSnapshotKey])
	if len(snapshot) == 0 {
		decision.Reason = "unknown"
		return decision
	}
	if !quotaProtectionFresh(snapshot, now, policy.MaxAge) {
		decision.Reason = "stale"
		return decision
	}
	model := normalizeAntigravityModelName(resolvedModel)
	known := false
	evaluate := func(scope, window string, raw any) bool {
		held, valid := quotaProtectionPointHeld(quotaProtectionMap(raw), policy, now)
		known = known || valid
		if held {
			decision.Held = true
			decision.Blocked = policy.Mode == "enforce"
			decision.Scope, decision.Window, decision.Reason = scope, window, "quota_reserve"
		}
		return held
	}
	group := antigravityQuotaProtectionGroup(account, model)
	if group != "" {
		groups := quotaProtectionMap(snapshot["groups"])
		windows := quotaProtectionMap(groups[group])
		for _, window := range []string{"5h", "weekly"} {
			if evaluate(group, window, windows[window]) {
				return decision
			}
		}
	}
	if evaluate(model, "model", quotaProtectionMap(snapshot["models"])[model]) {
		return decision
	}
	if !known {
		decision.Reason = "unknown"
	}
	return decision
}

// BuildAntigravityQuotaSnapshot is called with the row-locked previous sample.
// Hysteresis follows only unexpired evidence for the same scope and window.
func BuildAntigravityQuotaSnapshot(extra map[string]any, usage *UsageInfo) (map[string]any, error) {
	policy, err := AntigravityQuotaProtectionPolicyFor(extra)
	if err != nil || policy.Mode == "off" {
		return nil, err
	}
	if usage == nil || usage.UpdatedAt == nil || usage.UpdatedAt.IsZero() || usage.IsForbidden || usage.ErrorCode != "" || usage.Error != "" {
		return nil, fmt.Errorf("quota observation unavailable")
	}
	observed := usage.UpdatedAt.UTC()
	prior := quotaProtectionMap(extra[AntigravityQuotaSnapshotKey])
	if !quotaProtectionTimestamp(prior["observed_at"]).Before(observed) {
		return nil, nil
	}
	if !quotaProtectionFresh(prior, observed, policy.MaxAge) {
		prior = nil
	}
	makePoint := func(utilization float64, reset *time.Time, previous any) map[string]any {
		if math.IsNaN(utilization) || math.IsInf(utilization, 0) || utilization < 0 || utilization > 100 || (reset != nil && !reset.After(observed)) {
			return nil
		}
		// Use a bounded precision so a binary floating point representation of
		// exactly 20% remaining can clear a 20% recovery threshold.
		remaining := math.Round((100-utilization)*1e8) / 1e8
		wasHeld, _ := quotaProtectionPointHeld(quotaProtectionMap(previous), policy, observed)
		held := remaining <= float64(policy.ReservePercent) || (wasHeld && remaining < float64(policy.ResumePercent))
		point := map[string]any{"remaining_percent": remaining, "held": held}
		if reset != nil {
			point["reset_at"] = reset.UTC().Format(time.RFC3339Nano)
		}
		return point
	}
	models, groups := make(map[string]any), make(map[string]any)
	oldModels, oldGroups := quotaProtectionMap(prior["models"]), quotaProtectionMap(prior["groups"])
	for id, quota := range usage.AntigravityQuota {
		key := normalizeAntigravityModelName(id)
		if quota == nil || key == "" || len(key) > 256 {
			continue
		}
		var reset *time.Time
		if quota.ResetTime != "" {
			parsed, parseErr := time.Parse(time.RFC3339Nano, quota.ResetTime)
			if parseErr != nil {
				continue
			}
			reset = &parsed
		}
		if point := makePoint(quota.Utilization, reset, oldModels[key]); point != nil {
			models[key] = point
		}
	}
	for _, group := range usage.AntigravityQuotaGroups {
		if group == nil || group.Key == "" || len(group.Key) > 128 {
			continue
		}
		windows := make(map[string]any)
		previous := quotaProtectionMap(oldGroups[group.Key])
		for _, window := range group.Windows {
			if window == nil || (window.Window != "5h" && window.Window != "weekly") {
				continue
			}
			if point := makePoint(window.Utilization, window.ResetsAt, previous[window.Window]); point != nil {
				windows[window.Window] = point
			}
		}
		if len(windows) > 0 {
			groups[group.Key] = windows
		}
	}
	if len(models) > 512 || len(groups) > 64 {
		return nil, fmt.Errorf("quota observation exceeds projection limit")
	}
	return map[string]any{"observed_at": observed.Format(time.RFC3339Nano), "models": models, "groups": groups}, nil
}
