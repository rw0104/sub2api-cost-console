package service

import (
	"context"
	"crypto/sha256"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
)

type antigravityUsageSource struct {
	managed    bool
	proxy      string
	generation [32]byte
}

// A pending import can already hold an access token. Only explicit activation
// authorizes background probes. An edited row must not inherit an older
// identity's in-flight request or cached usage, even when protection is off.
func (s *AccountUsageService) antigravityUsageProbe(ctx context.Context, account *Account) (antigravityUsageSource, string) {
	var source antigravityUsageSource
	guard, ok := s.accountRepo.(AntigravityManagerEligibilityRepository)
	if !ok || account.Type != AccountTypeOAuth {
		return source, ""
	}
	managed, allowed, err := guard.CheckAntigravityManagerEligibility(ctx, account.ID)
	if err != nil || !allowed {
		return source, "verification_required"
	}
	if !managed {
		return source, ""
	}
	source.managed = true
	current, err := s.accountRepo.GetByID(ctx, account.ID)
	if err != nil || current == nil || !current.IsActive() || !current.Schedulable {
		return source, "verification_required"
	}
	if current.ProxyID != nil {
		if *current.ProxyID <= 0 || !managerVerificationProxyAvailable(current, time.Now()) || current.Proxy.Port <= 0 || current.Proxy.Port > 65535 || strings.TrimSpace(current.Proxy.Host) == "" {
			return source, "proxy_unavailable"
		}
		source.proxy = current.Proxy.URL()
		if _, parsed, err := proxyurl.Parse(source.proxy); err != nil || parsed == nil || !utf8.ValidString(parsed.Hostname()) {
			return source, "proxy_unavailable"
		}
	}
	selected, err := captureAntigravityManagerRoutingSnapshot(account)
	access := current.GetCredential("access_token")
	if err != nil || !selected.matches(current) || account.GetCredential("access_token") != access {
		return source, "verification_required"
	}
	source.generation = sha256.Sum256(append(selected.digest[:], access...))
	return source, ""
}
