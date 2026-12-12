package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

const (
	antigravityManagerImportTTL        = 15 * time.Minute
	antigravityManagerImportMaxBatches = 10
)

// AntigravityManagerImporter is an optional native management capability. It is
// deliberately separate from the broad AdminService interface and plugin APIs.
type AntigravityManagerImporter interface {
	PreviewAntigravityManagerImport(context.Context, string, []byte, AntigravityManagerImportOptions) (*AntigravityManagerImportPreview, error)
	ConfirmAntigravityManagerImport(context.Context, string, AntigravityManagerImportConfirmInput) (*AntigravityManagerImportResult, error)
}

type AntigravityManagerImportOptions struct {
	GroupIDs    []int64 `json:"group_ids"`
	ProxyID     *int64  `json:"proxy_id,omitempty"`
	Concurrency int     `json:"concurrency"`
}

type AntigravityManagerImportPreviewRow struct {
	Index             int        `json:"index"`
	Email             string     `json:"email,omitempty"`
	State             string     `json:"state"`
	ErrorCode         string     `json:"error_code,omitempty"`
	ExistingAccountID int64      `json:"existing_account_id,omitempty"`
	ExistingUpdatedAt *time.Time `json:"existing_updated_at,omitempty"`
	DuplicateOf       *int       `json:"duplicate_of,omitempty"`
}

type AntigravityManagerImportPreview struct {
	BatchID   string                               `json:"batch_id"`
	Format    string                               `json:"format"`
	ExpiresAt time.Time                            `json:"expires_at"`
	Options   AntigravityManagerImportOptions      `json:"options"`
	Rows      []AntigravityManagerImportPreviewRow `json:"rows"`
}

type AntigravityManagerImportConfirmInput struct {
	BatchID         string                          `json:"batch_id"`
	Data            []byte                          `json:"-"`
	SelectedIndexes []int                           `json:"selected_indexes"`
	Options         AntigravityManagerImportOptions `json:"options"`
}

type AntigravityManagerImportResultRow struct {
	Index     int    `json:"index"`
	Email     string `json:"email,omitempty"`
	Status    string `json:"status"`
	ErrorCode string `json:"error_code,omitempty"`
	AccountID int64  `json:"account_id,omitempty"`
}

type AntigravityManagerImportResult struct {
	BatchID  string                              `json:"batch_id"`
	Created  int                                 `json:"created"`
	Skipped  int                                 `json:"skipped"`
	Errors   int                                 `json:"errors"`
	Rows     []AntigravityManagerImportResultRow `json:"rows"`
	Replayed bool                                `json:"replayed"`
}

type antigravityManagerImportSQL interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func antigravityManagerImportError(status int, reason string) error {
	return infraerrors.New(status, "ANTIGRAVITY_IMPORT_"+reason, "Antigravity import request could not be completed")
}

func antigravityManagerImportAllowed(ctx context.Context, actor string) error {
	if actor == "" || len(actor) > 256 || strings.TrimSpace(actor) != actor || strings.ContainsAny(actor, "\x00\r\n") {
		return antigravityManagerImportError(http.StatusForbidden, "ACTOR_REQUIRED")
	}
	if adminaccess.RestrictedFromContext(ctx) != nil {
		return antigravityManagerImportError(http.StatusForbidden, "FULL_ADMIN_REQUIRED")
	}
	return nil
}

func normalizeAntigravityManagerImportOptions(options AntigravityManagerImportOptions) (AntigravityManagerImportOptions, error) {
	if len(options.GroupIDs) > 100 || options.Concurrency < 0 || options.Concurrency > 256 || (options.ProxyID != nil && *options.ProxyID <= 0) {
		return options, antigravityManagerImportError(http.StatusBadRequest, "INVALID_OPTIONS")
	}
	options.GroupIDs = append([]int64{}, options.GroupIDs...)
	slices.Sort(options.GroupIDs)
	options.GroupIDs = slices.Compact(options.GroupIDs)
	for _, id := range options.GroupIDs {
		if id <= 0 {
			return options, antigravityManagerImportError(http.StatusBadRequest, "INVALID_OPTIONS")
		}
	}
	if options.Concurrency == 0 {
		options.Concurrency = 1
	}
	if options.ProxyID != nil {
		id := *options.ProxyID
		options.ProxyID = &id
	}
	return options, nil
}

func antigravityManagerImportDigest(value any) string {
	// Only fixed JSON-safe option/index structs enter this helper.
	encoded, _ := json.Marshal(value)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func antigravityManagerImportSelection(indexes []int, rowCount int) ([]int, error) {
	if len(indexes) == 0 || len(indexes) > AntigravityManagerImportMaxAccounts {
		return nil, antigravityManagerImportError(http.StatusBadRequest, "INVALID_SELECTION")
	}
	selected := append([]int(nil), indexes...)
	slices.Sort(selected)
	for i, index := range selected {
		if index < 0 || index >= rowCount || (i > 0 && selected[i-1] == index) {
			return nil, antigravityManagerImportError(http.StatusBadRequest, "INVALID_SELECTION")
		}
	}
	return selected, nil
}

func parseAntigravityManagerImportRequest(data []byte) (*AntigravityManagerImportDocument, error) {
	document, err := ParseAntigravityManagerImport(data)
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusBadRequest, "INVALID_DOCUMENT")
	}
	return document, nil
}

// validateAntigravityManagerImportDestinations locks the referenced resources so
// a concurrent soft deletion cannot turn a confirmed destination into an orphan.
func (s *adminServiceImpl) validateAntigravityManagerImportDestinations(ctx context.Context, db antigravityManagerImportSQL, options AntigravityManagerImportOptions) error {
	for _, id := range options.GroupIDs {
		found, err := antigravityManagerImportFirstID(ctx, db, "SELECT id FROM groups WHERE id = $1 AND deleted_at IS NULL FOR SHARE", id)
		if err != nil {
			return antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		if found == 0 {
			return antigravityManagerImportError(http.StatusBadRequest, "GROUP_UNAVAILABLE")
		}
	}
	if options.ProxyID != nil {
		found, err := antigravityManagerImportFirstID(ctx, db, "SELECT id FROM proxies WHERE id = $1 AND deleted_at IS NULL AND status = 'active' AND (expires_at IS NULL OR expires_at > NOW()) FOR SHARE", *options.ProxyID)
		if err != nil {
			return antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		if found == 0 {
			return antigravityManagerImportError(http.StatusBadRequest, "PROXY_UNAVAILABLE")
		}
	}
	if err := s.ValidateAccountGroupBindings(ctx, options.GroupIDs); err != nil {
		return antigravityManagerImportError(http.StatusBadRequest, "GROUP_UNAVAILABLE")
	}
	if err := s.checkMixedChannelRisk(ctx, 0, PlatformAntigravity, options.GroupIDs); err != nil {
		return antigravityManagerImportError(http.StatusConflict, "GROUP_CONFLICT")
	}
	return nil
}

func antigravityManagerImportFirstID(ctx context.Context, db antigravityManagerImportSQL, query string, args ...any) (int64, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var id int64
	if rows.Next() {
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
	}
	return id, rows.Err()
}

func antigravityManagerImportProjectRow(ctx context.Context, db antigravityManagerImportSQL, row AntigravityManagerImportRow) (AntigravityManagerImportPreviewRow, error) {
	projected := AntigravityManagerImportPreviewRow{Index: row.Index, Email: row.Email, State: row.State, ErrorCode: row.ErrorCode, DuplicateOf: row.DuplicateOf}
	if row.State != AntigravityManagerImportCandidate {
		return projected, nil
	}
	// Credential equality is a duplicate check, never an identity verification.
	id, err := antigravityManagerImportFirstID(ctx, db, `SELECT id FROM accounts WHERE deleted_at IS NULL AND platform = 'antigravity' AND type = 'oauth' AND credentials ->> 'refresh_token' = $1 ORDER BY id LIMIT 1`, row.RefreshToken)
	if err != nil {
		return projected, err
	}
	if id != 0 {
		projected.State, projected.ErrorCode, projected.ExistingAccountID = "existing_duplicate", "credential_already_imported", id
		return projected, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, updated_at FROM accounts
		WHERE deleted_at IS NULL AND platform = 'antigravity' AND type = 'oauth'
		AND (LOWER(credentials ->> 'email') = LOWER($1)
			OR LOWER(extra ->> 'antigravity_manager_import_email') = LOWER($1))
		ORDER BY id LIMIT 1`, row.Email)
	if err != nil {
		return projected, err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var version time.Time
		if err := rows.Scan(&id, &version); err != nil {
			return projected, err
		}
		projected.State, projected.ErrorCode, projected.ExistingAccountID = "conflict", "email_requires_identity_verification", id
		projected.ExistingUpdatedAt = &version
	}
	return projected, rows.Err()
}

func (s *adminServiceImpl) PreviewAntigravityManagerImport(ctx context.Context, actor string, data []byte, options AntigravityManagerImportOptions) (*AntigravityManagerImportPreview, error) {
	if err := antigravityManagerImportAllowed(ctx, actor); err != nil {
		return nil, err
	}
	document, err := parseAntigravityManagerImportRequest(data)
	if err != nil {
		return nil, err
	}
	options, err = normalizeAntigravityManagerImportOptions(options)
	if err != nil {
		return nil, err
	}
	if s.entClient == nil || s.accountRepo == nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	defer func() { _ = tx.Rollback() }()
	txctx := dbent.NewTxContext(ctx, tx)
	db := tx.Client()
	// The actor lock makes the active-preview cap safe across host instances.
	if _, err = db.ExecContext(txctx, "SELECT pg_advisory_xact_lock(hashtextextended('antigravity_import_actor:' || $1, 0))", actor); err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	if _, err = db.ExecContext(txctx, "DELETE FROM antigravity_manager_import_batches WHERE actor_scope = $1 AND expires_at < NOW() - INTERVAL '24 hours'", actor); err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	count, err := antigravityManagerImportFirstID(txctx, db, "SELECT COUNT(*) FROM antigravity_manager_import_batches WHERE actor_scope = $1 AND expires_at > NOW() AND result_json IS NULL", actor)
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	if count >= antigravityManagerImportMaxBatches {
		return nil, antigravityManagerImportError(http.StatusTooManyRequests, "PREVIEW_LIMIT")
	}
	if err := s.validateAntigravityManagerImportDestinations(txctx, db, options); err != nil {
		return nil, err
	}
	preview := &AntigravityManagerImportPreview{BatchID: uuid.NewString(), Format: document.Format, ExpiresAt: time.Now().UTC().Add(antigravityManagerImportTTL), Options: options, Rows: make([]AntigravityManagerImportPreviewRow, 0, len(document.Accounts))}
	for _, row := range document.Accounts {
		projected, err := antigravityManagerImportProjectRow(txctx, db, row)
		if err != nil {
			return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		preview.Rows = append(preview.Rows, projected)
	}
	safeJSON, err := json.Marshal(preview)
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusInternalServerError, "INTERNAL")
	}
	if _, err = db.ExecContext(txctx, `INSERT INTO antigravity_manager_import_batches (id, actor_scope, source_sha256, options_sha256, preview_json, expires_at) VALUES ($1, $2, $3, $4, $5::jsonb, $6)`, preview.BatchID, actor, document.Digest, antigravityManagerImportDigest(options), string(safeJSON), preview.ExpiresAt); err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	if err = tx.Commit(); err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	return preview, nil
}

func (s *adminServiceImpl) ConfirmAntigravityManagerImport(ctx context.Context, actor string, input AntigravityManagerImportConfirmInput) (*AntigravityManagerImportResult, error) {
	if err := antigravityManagerImportAllowed(ctx, actor); err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(input.BatchID); err != nil {
		return nil, antigravityManagerImportError(http.StatusBadRequest, "INVALID_BATCH")
	}
	document, err := parseAntigravityManagerImportRequest(input.Data)
	if err != nil {
		return nil, err
	}
	options, err := normalizeAntigravityManagerImportOptions(input.Options)
	if err != nil {
		return nil, err
	}
	selection, err := antigravityManagerImportSelection(input.SelectedIndexes, len(document.Accounts))
	if err != nil {
		return nil, err
	}
	if s.entClient == nil || s.accountRepo == nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	defer func() { _ = tx.Rollback() }()
	txctx := dbent.NewTxContext(ctx, tx)
	db := tx.Client()
	rows, err := db.QueryContext(txctx, `SELECT source_sha256, options_sha256, expires_at, confirmation_sha256, result_json FROM antigravity_manager_import_batches WHERE id = $1 AND actor_scope = $2 FOR UPDATE`, input.BatchID, actor)
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	var sourceDigest, optionsDigest string
	var expiresAt time.Time
	var confirmationDigest sql.NullString
	var previousResult []byte
	found := rows.Next()
	if found {
		err = rows.Scan(&sourceDigest, &optionsDigest, &expiresAt, &confirmationDigest, &previousResult)
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	if !found {
		return nil, antigravityManagerImportError(http.StatusNotFound, "BATCH_NOT_FOUND")
	}
	if sourceDigest != document.Digest || optionsDigest != antigravityManagerImportDigest(options) {
		return nil, antigravityManagerImportError(http.StatusConflict, "PREVIEW_MISMATCH")
	}
	selectionDigest := antigravityManagerImportDigest(selection)
	if confirmationDigest.Valid {
		if confirmationDigest.String != selectionDigest {
			return nil, antigravityManagerImportError(http.StatusConflict, "CONFIRMATION_MISMATCH")
		}
		var result AntigravityManagerImportResult
		if json.Unmarshal(previousResult, &result) != nil || result.BatchID != input.BatchID {
			return nil, antigravityManagerImportError(http.StatusInternalServerError, "INTERNAL")
		}
		result.Replayed = true
		return &result, nil
	}
	if !time.Now().Before(expiresAt) {
		return nil, antigravityManagerImportError(http.StatusGone, "PREVIEW_EXPIRED")
	}
	// This lock coordinates distinct import batches. The normal account creation
	// API remains unchanged; existing matches are always rechecked in this tx.
	if _, err = db.ExecContext(txctx, "SELECT pg_advisory_xact_lock(hashtextextended('antigravity_manager_import_accounts', 0))"); err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
	}
	// A request may have waited behind another batch long enough to expire.
	if !time.Now().Before(expiresAt) {
		return nil, antigravityManagerImportError(http.StatusGone, "PREVIEW_EXPIRED")
	}
	if err := s.validateAntigravityManagerImportDestinations(txctx, db, options); err != nil {
		return nil, err
	}
	result := &AntigravityManagerImportResult{BatchID: input.BatchID, Rows: make([]AntigravityManagerImportResultRow, 0, len(selection))}
	for _, index := range selection {
		row := document.Accounts[index]
		projected, err := antigravityManagerImportProjectRow(txctx, db, row)
		if err != nil {
			return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "STORE_UNAVAILABLE")
		}
		out := AntigravityManagerImportResultRow{Index: row.Index, Email: row.Email, ErrorCode: projected.ErrorCode, AccountID: projected.ExistingAccountID}
		switch projected.State {
		case AntigravityManagerImportDuplicate, "existing_duplicate":
			out.Status = "skipped"
			result.Skipped++
		case AntigravityManagerImportCandidate:
			account, err := buildAntigravityManagerPendingAccount(row, options, input.BatchID)
			if err != nil {
				return nil, antigravityManagerImportError(http.StatusInternalServerError, "INTERNAL")
			}
			if err = s.accountRepo.Create(txctx, account); err != nil {
				return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
			}
			// The permanent lifecycle is authoritative even after the expiring
			// import receipt is cleaned up. Register it before the transaction can
			// expose this account to any ordinary edit or recovery path.
			if _, err = db.ExecContext(txctx, `INSERT INTO antigravity_manager_account_lifecycle
				(account_id, source_batch_id, source_email, credentials_fingerprint, proxy_fingerprint)
				SELECT id, $2, $3, antigravity_manager_credentials_fingerprint(credentials),
				       antigravity_manager_proxy_fingerprint(proxy_id)
				FROM accounts WHERE id = $1`, account.ID, input.BatchID, row.Email); err != nil {
				return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
			}
			if len(options.GroupIDs) > 0 {
				if err = s.accountRepo.BindGroups(txctx, account.ID, options.GroupIDs); err != nil {
					return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
				}
			}
			out.Status, out.AccountID, out.ErrorCode = "created", account.ID, "verification_required"
			result.Created++
		default:
			out.Status = "error"
			result.Errors++
		}
		result.Rows = append(result.Rows, out)
	}
	encodedResult, err := json.Marshal(result)
	if err != nil {
		return nil, antigravityManagerImportError(http.StatusInternalServerError, "INTERNAL")
	}
	if _, err = db.ExecContext(txctx, `UPDATE antigravity_manager_import_batches SET confirmation_sha256 = $2, result_json = $3::jsonb WHERE id = $1`, input.BatchID, selectionDigest, string(encodedResult)); err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
	}
	if err = tx.Commit(); err != nil {
		return nil, antigravityManagerImportError(http.StatusServiceUnavailable, "WRITE_FAILED")
	}
	if notifier, ok := s.accountRepo.(interface {
		ScopedAdminCommitted(context.Context, int64, bool)
	}); ok {
		for _, row := range result.Rows {
			if row.Status == "created" {
				notifier.ScopedAdminCommitted(ctx, row.AccountID, false)
			}
		}
	}
	return result, nil
}

func buildAntigravityManagerPendingAccount(row AntigravityManagerImportRow, options AntigravityManagerImportOptions, batchID string) (*Account, error) {
	name := row.Email
	if len(name) > 100 {
		// Display names have a smaller storage limit than valid email addresses.
		// Preserve the complete unverified address in metadata, and keep a stable
		// suffix so addresses with a long common prefix remain distinguishable.
		digest := sha256.Sum256([]byte(name))
		prefix := name[:85]
		for !utf8.ValidString(prefix) {
			prefix = prefix[:len(prefix)-1]
		}
		name = prefix + "-" + hex.EncodeToString(digest[:])[:14]
	}
	extra := map[string]any{
		"antigravity_manager_import_batch": batchID,
		"antigravity_manager_import_email": row.Email,
		"antigravity_manager_import_state": "pending_verification",
	}
	account, err := buildAccountForCreate(&CreateAccountInput{
		Name: name, Platform: PlatformAntigravity, Type: AccountTypeOAuth,
		Credentials: map[string]any{"refresh_token": row.RefreshToken},
		ProxyID:     options.ProxyID, Concurrency: options.Concurrency,
		SkipDefaultGroupBind: true,
	}, extra)
	if err != nil {
		return nil, err
	}
	account.Status, account.Schedulable = "inactive", false
	account.GroupIDs = append([]int64(nil), options.GroupIDs...)
	return account, nil
}
