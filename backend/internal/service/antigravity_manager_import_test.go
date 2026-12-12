//go:build unit

package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestAntigravityManagerImportOptionsAndSelection(t *testing.T) {
	options, err := normalizeAntigravityManagerImportOptions(AntigravityManagerImportOptions{GroupIDs: []int64{3, 1, 3}})
	require.NoError(t, err)
	require.Equal(t, []int64{1, 3}, options.GroupIDs)
	require.Equal(t, 1, options.Concurrency)
	require.Equal(t, antigravityManagerImportDigest(options), antigravityManagerImportDigest(AntigravityManagerImportOptions{GroupIDs: []int64{1, 3}, Concurrency: 1}))
	for _, invalid := range []AntigravityManagerImportOptions{{GroupIDs: []int64{0}}, {GroupIDs: []int64{-1}}, {Concurrency: -1}, {Concurrency: 257}, {GroupIDs: make([]int64, 101)}} {
		_, err := normalizeAntigravityManagerImportOptions(invalid)
		require.Equal(t, "ANTIGRAVITY_IMPORT_INVALID_OPTIONS", infraerrors.Reason(err))
	}
	for _, invalid := range [][]int{nil, {}, {0, 0}, {-1}, {3}} {
		_, err := antigravityManagerImportSelection(invalid, 3)
		require.Equal(t, "ANTIGRAVITY_IMPORT_INVALID_SELECTION", infraerrors.Reason(err))
	}
	indexes, err := antigravityManagerImportSelection([]int{2, 0}, 3)
	require.NoError(t, err)
	require.Equal(t, []int{0, 2}, indexes)
}

func TestAntigravityManagerImportFailsClosedWithoutStoreOrFullAdmin(t *testing.T) {
	svc := &adminServiceImpl{}
	data := []byte(`[{"email":"new@example.invalid","refresh_token":"SYNTHETIC_NON_CREDENTIAL_ONLY"}]`)
	_, err := svc.PreviewAntigravityManagerImport(context.Background(), "admin:1", data, AntigravityManagerImportOptions{})
	require.Equal(t, "ANTIGRAVITY_IMPORT_STORE_UNAVAILABLE", infraerrors.Reason(err))
	ctx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{KeyID: "limited", Policy: adminaccess.Policy{FullAccess: false}})
	_, err = svc.PreviewAntigravityManagerImport(ctx, "admin-key:limited", data, AntigravityManagerImportOptions{})
	require.Equal(t, "ANTIGRAVITY_IMPORT_FULL_ADMIN_REQUIRED", infraerrors.Reason(err))
	_, err = svc.PreviewAntigravityManagerImport(context.Background(), "", data, AntigravityManagerImportOptions{})
	require.Equal(t, "ANTIGRAVITY_IMPORT_ACTOR_REQUIRED", infraerrors.Reason(err))
	_, err = svc.PreviewAntigravityManagerImport(context.Background(), "admin:1", []byte(`{"refresh_token":"must-never-appear"}`), AntigravityManagerImportOptions{})
	require.Equal(t, "ANTIGRAVITY_IMPORT_INVALID_DOCUMENT", infraerrors.Reason(err))
	require.NotContains(t, err.Error(), "must-never-appear")
}

func TestAntigravityManagerImportPendingAccountHasNoTrustedIdentityOrActiveRoute(t *testing.T) {
	account, err := buildAntigravityManagerPendingAccount(AntigravityManagerImportRow{Index: 0, Email: "candidate@example.invalid", RefreshToken: "SYNTHETIC_NON_CREDENTIAL_ONLY", State: AntigravityManagerImportCandidate}, AntigravityManagerImportOptions{Concurrency: 2, GroupIDs: []int64{7}}, "batch-id")
	require.NoError(t, err)
	require.Equal(t, "inactive", account.Status)
	require.False(t, account.Schedulable)
	require.Equal(t, AccountTypeOAuth, account.Type)
	require.Equal(t, PlatformAntigravity, account.Platform)
	require.Equal(t, map[string]any{"refresh_token": "SYNTHETIC_NON_CREDENTIAL_ONLY"}, account.Credentials)
	require.NotContains(t, account.Credentials, "email")
	require.Equal(t, "candidate@example.invalid", account.Extra["antigravity_manager_import_email"])
	require.Equal(t, "pending_verification", account.Extra["antigravity_manager_import_state"])
	require.Equal(t, []int64{7}, account.GroupIDs)
}

type antigravityManagerWorkflowTestRepo struct {
	AccountRepository
	db       *scopedTestDB
	failBind bool
	mu       sync.Mutex
	notified []int64
}

func (r *antigravityManagerWorkflowTestRepo) Create(ctx context.Context, account *Account) error {
	credentials, err := json.Marshal(account.Credentials)
	if err != nil {
		return err
	}
	extra, err := json.Marshal(account.Extra)
	if err != nil {
		return err
	}
	rows, err := r.db.sql(ctx).QueryContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra,status,schedulable,proxy_id) VALUES($1,$2,$3,$4::jsonb,$5::jsonb,$6,$7,$8) RETURNING id`, account.Name, account.Platform, account.Type, string(credentials), string(extra), account.Status, account.Schedulable, account.ProxyID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return errors.New("missing synthetic account ID")
	}
	return rows.Scan(&account.ID)
}

func (r *antigravityManagerWorkflowTestRepo) BindGroups(ctx context.Context, id int64, groups []int64) error {
	if r.failBind {
		return errors.New("SYNTHETIC database detail must never leave the service")
	}
	for _, group := range groups {
		if _, err := r.db.sql(ctx).ExecContext(ctx, "INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)", id, group); err != nil {
			return err
		}
	}
	return nil
}

func (r *antigravityManagerWorkflowTestRepo) ListByGroup(context.Context, int64) ([]Account, error) {
	return nil, nil
}

func (r *antigravityManagerWorkflowTestRepo) ScopedAdminCommitted(_ context.Context, id int64, _ bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notified = append(r.notified, id)
}

func antigravityManagerWorkflowDB(t *testing.T) (*adminServiceImpl, *sql.DB, *antigravityManagerWorkflowTestRepo) {
	t.Helper()
	login, db := scopedAdminAccountTestDB(t)
	_, err := db.Exec(`ALTER TABLE accounts ADD COLUMN extra JSONB DEFAULT '{}';
		ALTER TABLE accounts ALTER COLUMN name TYPE VARCHAR(100);
		ALTER TABLE proxies ADD COLUMN fallback_mode TEXT DEFAULT 'none';
		ALTER TABLE proxies ADD COLUMN backup_proxy_id BIGINT;
		CREATE TABLE scheduler_outbox(id BIGSERIAL PRIMARY KEY, event_type TEXT, account_id BIGINT);
		CREATE TABLE groups(id BIGINT PRIMARY KEY, deleted_at TIMESTAMPTZ);
		CREATE TABLE account_groups(account_id BIGINT REFERENCES accounts(id), group_id BIGINT REFERENCES groups(id));
		INSERT INTO groups(id) VALUES(7);`)
	require.NoError(t, err)
	migration, err := os.ReadFile("../../migrations/253_antigravity_manager_import_batches.sql")
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	lifecycleMigration, err := os.ReadFile("../../migrations/254_antigravity_manager_lifecycle.sql")
	require.NoError(t, err)
	_, err = db.Exec(string(lifecycleMigration))
	require.NoError(t, err)
	repo := &antigravityManagerWorkflowTestRepo{db: login}
	svc := &adminServiceImpl{accountRepo: repo, entClient: dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))}
	return svc, db, repo
}

// These tests use an isolated schema on SCOPED_ADMIN_TEST_DSN. Without a test
// PostgreSQL they are explicitly skipped, never reported as mocked DB coverage.
func TestAntigravityManagerImportDatabasePreviewCommitAndReplay(t *testing.T) {
	svc, db, repo := antigravityManagerWorkflowDB(t)
	ctx := context.Background()
	data := []byte(`[{"email":"new@example.invalid","refresh_token":"SYNTHETIC_TOKEN_A"},{"email":"copy@example.invalid","refresh_token":"SYNTHETIC_TOKEN_A"},{"email":"invalid@example.invalid","refresh_token":42}]`)
	options := AntigravityManagerImportOptions{GroupIDs: []int64{7}}
	preview, err := svc.PreviewAntigravityManagerImport(ctx, "admin:1", data, options)
	require.NoError(t, err)
	require.WithinDuration(t, time.Now().Add(15*time.Minute), preview.ExpiresAt, 5*time.Second)
	require.Equal(t, []string{"candidate", "duplicate", "invalid"}, []string{preview.Rows[0].State, preview.Rows[1].State, preview.Rows[2].State})
	var safePreview string
	require.NoError(t, db.QueryRow("SELECT preview_json::text FROM antigravity_manager_import_batches WHERE id=$1", preview.BatchID).Scan(&safePreview))
	require.NotContains(t, safePreview, "SYNTHETIC_TOKEN_A")
	var storedPreview map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(safePreview), &storedPreview))
	for _, sensitive := range []string{"refresh_token", "access_token", "digest", "data"} {
		require.NotContains(t, storedPreview, sensitive)
	}
	var storedRows []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(storedPreview["rows"], &storedRows))
	for _, storedRow := range storedRows {
		for _, sensitive := range []string{"refresh_token", "access_token", "digest"} {
			require.NotContains(t, storedRow, sensitive)
		}
	}
	// The fixed error code invalid_refresh_token describes a bad row; it is
	// intentionally public and is not a credential field or credential value.
	require.Contains(t, safePreview, "invalid_refresh_token")
	input := AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{2, 0, 1}, Options: options}
	result, err := svc.ConfirmAntigravityManagerImport(ctx, "admin:1", input)
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
	require.Equal(t, 1, result.Skipped)
	require.Equal(t, 1, result.Errors)
	require.False(t, result.Replayed)
	var status, credentials, extra string
	var schedulable bool
	require.NoError(t, db.QueryRow("SELECT status,schedulable,credentials::text,extra::text FROM accounts").Scan(&status, &schedulable, &credentials, &extra))
	require.Equal(t, "inactive", status)
	require.False(t, schedulable)
	require.Contains(t, credentials, "SYNTHETIC_TOKEN_A")
	require.NotContains(t, credentials, "email")
	require.Contains(t, extra, "pending_verification")
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM account_groups").Scan(&count))
	require.Equal(t, 1, count)
	require.Len(t, repo.notified, 1)
	input.SelectedIndexes = []int{0, 1, 2}
	replayed, err := svc.ConfirmAntigravityManagerImport(ctx, "admin:1", input)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, result.Rows, replayed.Rows)
	require.Len(t, repo.notified, 1)
	input.SelectedIndexes = []int{0}
	_, err = svc.ConfirmAntigravityManagerImport(ctx, "admin:1", input)
	require.Equal(t, "ANTIGRAVITY_IMPORT_CONFIRMATION_MISMATCH", infraerrors.Reason(err))
	_, err = svc.ConfirmAntigravityManagerImport(ctx, "admin:2", input)
	require.Equal(t, "ANTIGRAVITY_IMPORT_BATCH_NOT_FOUND", infraerrors.Reason(err))
	input.Data = append(append([]byte(nil), data...), ' ')
	_, err = svc.ConfirmAntigravityManagerImport(ctx, "admin:1", input)
	require.Equal(t, "ANTIGRAVITY_IMPORT_PREVIEW_MISMATCH", infraerrors.Reason(err))
}

func TestAntigravityManagerImportDatabaseConflictExpiryAndLimits(t *testing.T) {
	svc, db, _ := antigravityManagerWorkflowDB(t)
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO accounts(platform,type,credentials) VALUES('antigravity','oauth','{"refresh_token":"EXISTING_TOKEN","email":"existing@example.invalid"}')`)
	require.NoError(t, err)
	data := []byte(`[{"email":"existing@example.invalid","refresh_token":"DIFFERENT_TOKEN"}]`)
	preview, err := svc.PreviewAntigravityManagerImport(ctx, "admin:1", data, AntigravityManagerImportOptions{})
	require.NoError(t, err)
	require.Equal(t, "conflict", preview.Rows[0].State)
	input := AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0}}
	result, err := svc.ConfirmAntigravityManagerImport(ctx, "admin:1", input)
	require.NoError(t, err)
	require.Equal(t, 0, result.Created)
	require.Equal(t, 1, result.Errors)
	var credential string
	require.NoError(t, db.QueryRow("SELECT credentials->>'refresh_token' FROM accounts").Scan(&credential))
	require.Equal(t, "EXISTING_TOKEN", credential)
	for i := 0; i < antigravityManagerImportMaxBatches; i++ {
		preview, err = svc.PreviewAntigravityManagerImport(ctx, "admin:1", data, AntigravityManagerImportOptions{})
		require.NoError(t, err)
	}
	_, err = svc.PreviewAntigravityManagerImport(ctx, "admin:1", data, AntigravityManagerImportOptions{})
	require.Equal(t, "ANTIGRAVITY_IMPORT_PREVIEW_LIMIT", infraerrors.Reason(err))
	_, err = db.Exec("UPDATE antigravity_manager_import_batches SET created_at=NOW()-INTERVAL '1 hour',expires_at=NOW()-INTERVAL '1 second' WHERE id=$1", preview.BatchID)
	require.NoError(t, err)
	input.BatchID = preview.BatchID
	_, err = svc.ConfirmAntigravityManagerImport(ctx, "admin:1", input)
	require.Equal(t, "ANTIGRAVITY_IMPORT_PREVIEW_EXPIRED", infraerrors.Reason(err))
}

func TestAntigravityManagerImportDatabaseRollbackOnBindingFailure(t *testing.T) {
	svc, db, repo := antigravityManagerWorkflowDB(t)
	data := []byte(`[{"email":"new@example.invalid","refresh_token":"SYNTHETIC_TOKEN_A"}]`)
	options := AntigravityManagerImportOptions{GroupIDs: []int64{7}}
	preview, err := svc.PreviewAntigravityManagerImport(context.Background(), "admin:1", data, options)
	require.NoError(t, err)
	repo.failBind = true
	_, err = svc.ConfirmAntigravityManagerImport(context.Background(), "admin:1", AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0}, Options: options})
	require.Equal(t, "ANTIGRAVITY_IMPORT_WRITE_FAILED", infraerrors.Reason(err))
	require.NotContains(t, err.Error(), "SYNTHETIC database")
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM accounts").Scan(&count))
	require.Zero(t, count)
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM antigravity_manager_import_batches WHERE result_json IS NOT NULL").Scan(&count))
	require.Zero(t, count)
	require.Empty(t, repo.notified)
	repo.failBind = false
	result, err := svc.ConfirmAntigravityManagerImport(context.Background(), "admin:1", AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0}, Options: options})
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
}

func TestAntigravityManagerImportDatabaseConcurrentBatchesDeduplicate(t *testing.T) {
	svc, db, _ := antigravityManagerWorkflowDB(t)
	data := []byte(`[{"email":"new@example.invalid","refresh_token":"SYNTHETIC_TOKEN_A"}]`)
	first, err := svc.PreviewAntigravityManagerImport(context.Background(), "admin:1", data, AntigravityManagerImportOptions{})
	require.NoError(t, err)
	second, err := svc.PreviewAntigravityManagerImport(context.Background(), "admin:1", data, AntigravityManagerImportOptions{})
	require.NoError(t, err)
	var wg sync.WaitGroup
	results := make(chan *AntigravityManagerImportResult, 2)
	errorsCh := make(chan error, 2)
	for _, preview := range []*AntigravityManagerImportPreview{first, second} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			result, err := svc.ConfirmAntigravityManagerImport(context.Background(), "admin:1", AntigravityManagerImportConfirmInput{BatchID: id, Data: data, SelectedIndexes: []int{0}})
			results <- result
			errorsCh <- err
		}(preview.BatchID)
	}
	wg.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		require.NoError(t, err)
	}
	created, skipped := 0, 0
	for result := range results {
		created += result.Created
		skipped += result.Skipped
	}
	require.Equal(t, 1, created)
	require.Equal(t, 1, skipped)
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM accounts").Scan(&count))
	require.Equal(t, 1, count)
	var stored string
	require.NoError(t, db.QueryRow("SELECT string_agg(preview_json::text || COALESCE(result_json::text,''),'') FROM antigravity_manager_import_batches").Scan(&stored))
	require.False(t, strings.Contains(stored, "SYNTHETIC_TOKEN_A"))
}

func TestAntigravityManagerImportLongEmailKeepsSafeStableDisplayName(t *testing.T) {
	for _, email := range []string{
		strings.Repeat("a", 60) + "@" + strings.Repeat("b", 50) + ".invalid",
		strings.Repeat("é", 32) + "@" + strings.Repeat("界", 15) + ".invalid",
	} {
		row := AntigravityManagerImportRow{Email: email, RefreshToken: "SYNTHETIC_TOKEN_A"}
		account, err := buildAntigravityManagerPendingAccount(row, AntigravityManagerImportOptions{Concurrency: 1}, "batch")
		require.NoError(t, err)
		require.LessOrEqual(t, len(account.Name), 100)
		require.True(t, utf8.ValidString(account.Name))
		require.Equal(t, email, account.Extra["antigravity_manager_import_email"])
		again, err := buildAntigravityManagerPendingAccount(row, AntigravityManagerImportOptions{Concurrency: 1}, "another-batch")
		require.NoError(t, err)
		require.Equal(t, account.Name, again.Name)
	}
}

func TestAntigravityManagerImportDatabaseLongAndNormalEmailShareBatch(t *testing.T) {
	svc, db, _ := antigravityManagerWorkflowDB(t)
	longEmail := strings.Repeat("a", 60) + "@" + strings.Repeat("b", 50) + ".invalid"
	data, err := json.Marshal([]map[string]string{
		{"email": longEmail, "refresh_token": "SYNTHETIC_TOKEN_LONG"},
		{"email": "normal@example.invalid", "refresh_token": "SYNTHETIC_TOKEN_NORMAL"},
	})
	require.NoError(t, err)
	preview, err := svc.PreviewAntigravityManagerImport(context.Background(), "admin:1", data, AntigravityManagerImportOptions{})
	require.NoError(t, err)
	result, err := svc.ConfirmAntigravityManagerImport(context.Background(), "admin:1", AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0, 1}})
	require.NoError(t, err)
	require.Equal(t, 2, result.Created)
	var length int
	var preserved string
	require.NoError(t, db.QueryRow("SELECT octet_length(name),extra->>'antigravity_manager_import_email' FROM accounts WHERE credentials->>'refresh_token'=$1", "SYNTHETIC_TOKEN_LONG").Scan(&length, &preserved))
	require.LessOrEqual(t, length, 100)
	require.Equal(t, longEmail, preserved)
}
