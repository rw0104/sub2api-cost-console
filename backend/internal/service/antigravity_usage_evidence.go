package service

import (
	"context"
	"errors"
)

// AntigravityUsageState distinguishes an absent provider declaration from
// an explicit all-zero declaration. The zero value leaves legacy results alone.
type AntigravityUsageState string

const (
	AntigravityUsageActual  AntigravityUsageState = "actual"
	AntigravityUsagePartial AntigravityUsageState = "partial"
	AntigravityUsagePending AntigravityUsageState = "pending"
)

// AntigravityUsageEvidence contains only the fields needed for reconciliation.
// Costs and balance effects are exclusively owned by the existing usage ledger.
type AntigravityUsageEvidence struct {
	RequestID      string
	APIKeyID       int64
	UserID         int64
	AccountID      int64
	State          AntigravityUsageState
	RequestedModel string
	UpstreamModel  string
	Stream         bool
}

type AntigravityUsageEvidenceWriter interface {
	RecordAntigravityUsageEvidence(context.Context, AntigravityUsageEvidence) error
}

var ErrAntigravityUsageEvidenceUnavailable = errors.New("antigravity usage evidence unavailable")

// The ordinary accounting path stays authoritative for actual declarations and
// separately measured work such as completed images or a counted search.
func antigravityUsageException(account *Account, result *ForwardResult) AntigravityUsageState {
	if account.Platform != PlatformAntigravity || account.Type != AccountTypeOAuth {
		return ""
	}
	switch result.AntigravityUsageState {
	case AntigravityUsagePending:
		if result.ImageCount > 0 || result.AudioUsage != nil || result.SearchCount > 0 || result.CacheStorageTokenHours > 0 {
			return ""
		}
		return AntigravityUsagePending
	case AntigravityUsagePartial:
		return AntigravityUsagePartial
	default:
		return ""
	}
}

func (s *GatewayService) writeAntigravityUsageEvidence(ctx context.Context, input *recordUsageCoreInput, state AntigravityUsageState, requestID string) error {
	writer, ok := s.usageLogRepo.(AntigravityUsageEvidenceWriter)
	if !ok {
		return ErrAntigravityUsageEvidenceUnavailable
	}
	requested := input.OriginalModel
	if requested == "" {
		requested = input.Result.Model
	}
	evidence := AntigravityUsageEvidence{
		RequestID:      requestID,
		APIKeyID:       input.APIKey.ID,
		UserID:         input.User.ID,
		AccountID:      input.Account.ID,
		State:          state,
		RequestedModel: requested,
		UpstreamModel:  upstreamSentModel(input.Result.Model, input.Result.UpstreamModel),
		Stream:         input.Result.Stream,
	}
	writeCtx, cancel := detachedBillingContext(ctx)
	defer cancel()
	if err := writer.RecordAntigravityUsageEvidence(writeCtx, evidence); err != nil {
		// Driver details may contain bound values. Return a stable error for the
		// caller's existing account-scoped logging and metrics.
		return ErrAntigravityUsageEvidenceUnavailable
	}
	return nil
}
