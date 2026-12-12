package service

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

type antigravityDispatch struct {
	number int
	reason string
	start  time.Time
}

// Count actual transport calls separately from admissions. A rejected retry
// never appears as a physical attempt. One Gin request owns this sequence.
func (b *antigravityAttemptBudget) nextDispatch(p antigravityRetryLoopParams, capacity bool) antigravityDispatch {
	b.mu.Lock()
	defer b.mu.Unlock()
	reason := "selected"
	switch {
	case p.dispatchReason == "credits" || p.dispatchReason == "configured_fallback":
		reason = p.dispatchReason
	case capacity:
		reason = "capacity"
	case b.sent > 0 && b.previousAccountID != p.account.ID:
		reason = "account_switch"
	case b.sent > 0:
		reason = "retry"
	case p.isStickySession:
		reason = "sticky"
	}
	b.sent++
	b.previousAccountID = p.account.ID
	return antigravityDispatch{number: b.sent, reason: reason, start: time.Now()}
}

func antigravityDispatchOutcome(resp *http.Response, err error, written bool) (int, string) {
	if err != nil || resp == nil {
		if resp == nil && !written && antigravityBeforeSendFailure(err) {
			return 0, "before_send"
		}
		return 0, "unknown"
	}
	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		return code, "accepted"
	case code == http.StatusUnauthorized:
		return code, "authorization"
	case code == http.StatusForbidden:
		return code, "forbidden"
	case code == http.StatusTooManyRequests:
		return code, "rate_limit"
	case code >= 500:
		return code, "upstream_error"
	default:
		return code, "rejected"
	}
}

func antigravityDiagnosticModel(model string) string {
	if len(model) > 128 {
		return ""
	}
	for _, r := range model {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '/' || r == ':' {
			continue
		}
		return ""
	}
	return model
}

// The request logger already carries request_id and client_request_id. Only
// explicit identifiers and stable classes are safe to add. Response bodies,
// raw errors, headers, proxy URLs and credentials never enter this event.
func (a antigravityDispatch) record(ctx context.Context, p antigravityRetryLoopParams, resp *http.Response, err error, written bool) {
	status, outcome := antigravityDispatchOutcome(resp, err, written)
	level := zap.DebugLevel
	if a.number > 1 || outcome != "accepted" {
		level = zap.InfoLevel
	}
	entry := logger.FromContext(ctx).Check(level, "antigravity_dispatch")
	if entry == nil {
		return
	}
	policy, _ := AntigravityQuotaProtectionPolicyFor(p.account.Extra)
	revision := fmt.Sprintf("v1/%s/%d/%d/%d", policy.Mode, policy.ReservePercent, policy.ResumePercent, int(policy.MaxAge/time.Second))
	entry.Write(zap.Int("attempt", a.number), zap.Int64("account_id", p.account.ID),
		zap.String("selection", a.reason), zap.Int("upstream_status", status), zap.String("outcome", outcome),
		zap.String("requested_model", antigravityDiagnosticModel(p.requestedModel)),
		zap.String("resolved_model", antigravityDiagnosticModel(gjson.GetBytes(p.body, "model").String())),
		zap.String("quota_policy", revision), zap.Int64("headers_ms", time.Since(a.start).Milliseconds()))
}
