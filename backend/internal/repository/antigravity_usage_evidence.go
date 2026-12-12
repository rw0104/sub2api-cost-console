package repository

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.AntigravityUsageEvidenceWriter = (*usageLogRepository)(nil)

// RecordAntigravityUsageEvidence records exceptional observations only. A
// duplicate delivery must never turn a partial declaration back into pending.
func (r *usageLogRepository) RecordAntigravityUsageEvidence(ctx context.Context, e service.AntigravityUsageEvidence) error {
	if r == nil || r.sql == nil || e.APIKeyID <= 0 || e.UserID <= 0 || e.AccountID <= 0 || e.RequestID == "" ||
		(e.State != service.AntigravityUsagePending && e.State != service.AntigravityUsagePartial) {
		return service.ErrAntigravityUsageEvidenceUnavailable
	}
	_, err := r.sql.ExecContext(ctx, `
		INSERT INTO antigravity_usage_evidence AS prior
			(request_id, api_key_id, account_id, user_id, usage_state, requested_model, upstream_model, stream)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8
		WHERE NOT EXISTS (
			SELECT 1 FROM usage_logs WHERE request_id=$1 AND api_key_id=$2
		)
		ON CONFLICT (request_id, api_key_id, account_id) DO UPDATE
			SET usage_state=EXCLUDED.usage_state, observed_at=NOW()
			WHERE prior.usage_state='pending' AND EXCLUDED.usage_state='partial'
	`, e.RequestID, e.APIKeyID, e.AccountID, e.UserID, e.State, e.RequestedModel, e.UpstreamModel, e.Stream)
	if err != nil {
		return service.ErrAntigravityUsageEvidenceUnavailable
	}
	return nil
}
