package repository

import (
	"context"
	"encoding/json"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Called under the account lock taken by lockAndMergeAccountProbeExtra. Use
// the full JSONB value: expiry/version timestamps alone can collide, and the
// browser deliberately never receives the underlying OAuth credentials.
func checkAntigravityEditSnapshot(ctx context.Context, db *dbent.Client, id int64, original *service.Account) error {
	if original.ID != id {
		return service.ErrAntigravityManagerRefreshChanged
	}
	expected, err := json.Marshal(normalizeJSONMap(original.Credentials))
	if err != nil {
		return service.ErrAntigravityManagerRefreshChanged
	}
	rows, err := db.QueryContext(ctx, `SELECT NOT EXISTS (
		SELECT 1 FROM antigravity_manager_account_lifecycle WHERE account_id = a.id
	) OR (a.credentials = $2::jsonb AND a.proxy_id IS NOT DISTINCT FROM $3::bigint
		AND a.status = $4 AND a.schedulable = $5)
	FROM accounts a WHERE a.id = $1 AND a.deleted_at IS NULL`,
		id, string(expected), original.ProxyID, original.Status, original.Schedulable)
	if err != nil {
		return service.ErrAntigravityManagerLifecycleUnavailable
	}
	defer func() { _ = rows.Close() }()
	var matches bool
	if !rows.Next() || rows.Scan(&matches) != nil || rows.Err() != nil {
		return service.ErrAntigravityManagerLifecycleUnavailable
	}
	if !matches {
		return service.ErrAntigravityManagerRefreshChanged
	}
	return nil
}
