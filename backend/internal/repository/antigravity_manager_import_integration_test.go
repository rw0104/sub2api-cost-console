//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// These tests intentionally use the harness's complete migration history and
// production repositories. A minimal accounts table or repository stub cannot
// prove Ent validation, group binding, outbox, or transaction propagation.
type antigravityManagerImportIntegrationFixture struct {
	actor    string
	importer service.AntigravityManagerImporter
	accounts service.AccountRepository
	groups   []int64
	proxies  []int64
}

func newAntigravityManagerImportProductionService(t *testing.T) (service.AntigravityManagerImporter, service.AccountRepository) {
	t.Helper()
	accounts := NewAccountRepository(integrationEntClient, integrationDB, nil)
	adminAccounts, ok := accounts.(service.AdminAccountRepository)
	require.True(t, ok)
	groups := NewGroupRepository(integrationEntClient, integrationDB)
	adminGroups, ok := groups.(service.AdminGroupRepository)
	require.True(t, ok)
	admin := service.NewAdminService(
		nil, nil, adminGroups, adminAccounts,
		NewProxyRepository(integrationEntClient, integrationDB),
		nil, nil, nil, nil, nil, nil, nil, nil,
		integrationEntClient,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	importer, ok := admin.(service.AntigravityManagerImporter)
	require.True(t, ok, "production admin service must expose native import")
	return importer, accounts
}

func newAntigravityManagerImportIntegrationFixture(t *testing.T) *antigravityManagerImportIntegrationFixture {
	t.Helper()
	importer, accounts := newAntigravityManagerImportProductionService(t)
	f := &antigravityManagerImportIntegrationFixture{
		actor: "integration-admin:" + uuid.NewString(), importer: importer, accounts: accounts,
	}
	var migrated bool
	require.NoError(t, integrationDB.QueryRowContext(context.Background(),
		"SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE filename = '253_antigravity_manager_import_batches.sql')",
	).Scan(&migrated))
	require.True(t, migrated, "the production migration must be applied by the full harness")
	t.Cleanup(func() {
		ctx := context.Background()
		accountScope := `SELECT id FROM accounts WHERE extra->>'antigravity_manager_import_batch' IN
			(SELECT id::text FROM antigravity_manager_import_batches WHERE actor_scope = $1)`
		for _, query := range []string{
			"DELETE FROM scheduler_outbox WHERE account_id IN (" + accountScope + ")",
			"DELETE FROM account_groups WHERE account_id IN (" + accountScope + ")",
			"DELETE FROM accounts WHERE id IN (" + accountScope + ")",
			"DELETE FROM antigravity_manager_import_batches WHERE actor_scope = $1",
		} {
			_, err := integrationDB.ExecContext(ctx, query, f.actor)
			if err != nil {
				t.Errorf("clean native import fixture: %v", err)
			}
		}
		for _, id := range f.groups {
			_, err := integrationDB.ExecContext(ctx, "DELETE FROM scheduler_outbox WHERE group_id = $1", id)
			if err != nil {
				t.Errorf("clean group outbox: %v", err)
			}
			_, err = integrationDB.ExecContext(ctx, "DELETE FROM groups WHERE id = $1", id)
			if err != nil {
				t.Errorf("clean import group: %v", err)
			}
		}
		for _, id := range f.proxies {
			_, err := integrationDB.ExecContext(ctx, "DELETE FROM proxies WHERE id = $1", id)
			if err != nil {
				t.Errorf("clean import proxy: %v", err)
			}
		}
	})
	return f
}

func (f *antigravityManagerImportIntegrationFixture) group(t *testing.T) int64 {
	t.Helper()
	group, err := integrationEntClient.Group.Create().
		SetName("native-import-" + uuid.NewString()).
		SetPlatform(service.PlatformAntigravity).
		Save(context.Background())
	require.NoError(t, err)
	f.groups = append(f.groups, group.ID)
	return group.ID
}

func (f *antigravityManagerImportIntegrationFixture) proxy(t *testing.T) int64 {
	t.Helper()
	proxy, err := integrationEntClient.Proxy.Create().
		SetName("native-import-" + uuid.NewString()).
		SetProtocol("http").SetHost("127.0.0.1").SetPort(18080).
		SetStatus(service.StatusActive).SetExpiresAt(time.Now().Add(time.Hour)).
		Save(context.Background())
	require.NoError(t, err)
	f.proxies = append(f.proxies, proxy.ID)
	return proxy.ID
}

func antigravityManagerImportIntegrationData(t *testing.T, email, token string) []byte {
	t.Helper()
	data, err := json.Marshal([]map[string]string{{"email": email, "refresh_token": token}})
	require.NoError(t, err)
	return data
}

func antigravityManagerImportStoredAccountCount(t *testing.T, batchID string) int {
	t.Helper()
	var count int
	require.NoError(t, integrationDB.QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM accounts WHERE extra->>'antigravity_manager_import_batch' = $1", batchID,
	).Scan(&count))
	return count
}

func antigravityManagerImportAssertBatchHasNoResult(t *testing.T, batchID string) {
	t.Helper()
	var pending bool
	require.NoError(t, integrationDB.QueryRowContext(context.Background(),
		"SELECT confirmation_sha256 IS NULL AND result_json IS NULL FROM antigravity_manager_import_batches WHERE id = $1", batchID,
	).Scan(&pending))
	require.True(t, pending, "a failed transaction must leave the confirmation retryable")
}

func TestAntigravityManagerImportProductionRepositoryCommitAndReplay(t *testing.T) {
	f := newAntigravityManagerImportIntegrationFixture(t)
	ctx := context.Background()
	groupID := f.group(t)
	token := "SYNTHETIC_IMPORT_" + uuid.NewString()
	email := uuid.NewString() + "@example.invalid"
	data, err := json.Marshal([]map[string]any{
		{"email": email, "refresh_token": token},
		{"email": "duplicate@example.invalid", "refresh_token": token},
		{"email": "invalid@example.invalid", "refresh_token": 42},
	})
	require.NoError(t, err)
	options := service.AntigravityManagerImportOptions{GroupIDs: []int64{groupID, groupID}, Concurrency: 2}
	preview, err := f.importer.PreviewAntigravityManagerImport(ctx, f.actor, data, options)
	require.NoError(t, err)
	require.Equal(t, []string{"candidate", "duplicate", "invalid"}, []string{preview.Rows[0].State, preview.Rows[1].State, preview.Rows[2].State})
	require.Equal(t, []int64{groupID}, preview.Options.GroupIDs)
	require.Zero(t, antigravityManagerImportStoredAccountCount(t, preview.BatchID), "preview must not write accounts")
	input := service.AntigravityManagerImportConfirmInput{
		BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{2, 0, 1}, Options: options,
	}
	result, err := f.importer.ConfirmAntigravityManagerImport(ctx, f.actor, input)
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
	require.Equal(t, 1, result.Skipped)
	require.Equal(t, 1, result.Errors)
	require.False(t, result.Replayed)
	require.Equal(t, "created", result.Rows[0].Status)
	require.Equal(t, "verification_required", result.Rows[0].ErrorCode)
	accountID := result.Rows[0].AccountID
	account, err := f.accounts.GetByID(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, service.PlatformAntigravity, account.Platform)
	require.Equal(t, service.AccountTypeOAuth, account.Type)
	require.Equal(t, "inactive", account.Status)
	require.False(t, account.Schedulable)
	require.Equal(t, 2, account.Concurrency)
	require.Equal(t, []int64{groupID}, account.GroupIDs)
	require.Equal(t, map[string]any{"refresh_token": token}, account.Credentials)
	require.Equal(t, email, account.Extra["antigravity_manager_import_email"])
	require.Equal(t, "pending_verification", account.Extra["antigravity_manager_import_state"])
	schedulable, err := f.accounts.ListSchedulable(ctx)
	require.NoError(t, err)
	for _, selected := range schedulable {
		require.NotEqual(t, accountID, selected.ID, "unverified import must never enter the scheduler")
	}
	var outboxBefore, groupBindings int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", accountID).Scan(&outboxBefore))
	require.Positive(t, outboxBefore)
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM account_groups WHERE account_id = $1 AND group_id = $2", accountID, groupID).Scan(&groupBindings))
	require.Equal(t, 1, groupBindings)

	input.SelectedIndexes = []int{0, 1, 2}
	replayed, err := f.importer.ConfirmAntigravityManagerImport(ctx, f.actor, input)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, result.Rows, replayed.Rows)
	require.Equal(t, result.Created, replayed.Created)
	require.Equal(t, 1, antigravityManagerImportStoredAccountCount(t, preview.BatchID))
	var outboxAfter int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1", accountID).Scan(&outboxAfter))
	require.Equal(t, outboxBefore, outboxAfter, "replay must not repeat production repository effects")

	for _, value := range []any{preview, result, replayed} {
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		assertAntigravityManagerImportSafePresentation(t, encoded, token)
	}
	var persistedPresentation string
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT jsonb_build_object('preview', preview_json, 'result', result_json)::text FROM antigravity_manager_import_batches WHERE id = $1", preview.BatchID,
	).Scan(&persistedPresentation))
	assertAntigravityManagerImportSafePresentation(t, []byte(persistedPresentation), token)
}

func assertAntigravityManagerImportSafePresentation(t *testing.T, encoded []byte, token string) {
	t.Helper()
	require.NotContains(t, string(encoded), token)
	var decoded any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	var inspect func(any)
	inspect = func(value any) {
		switch item := value.(type) {
		case map[string]any:
			for _, key := range []string{"refresh_token", "access_token", "digest", "source_sha256", "data"} {
				require.NotContains(t, item, key, "presentation must not contain credential fields")
			}
			for _, nested := range item {
				inspect(nested)
			}
		case []any:
			for _, nested := range item {
				inspect(nested)
			}
		}
	}
	// Fixed public validation codes such as invalid_refresh_token are allowed;
	// actual secret values and credential fields are prohibited at every depth.
	inspect(decoded)
}

func TestAntigravityManagerImportProductionRepositoryLongEmail(t *testing.T) {
	f := newAntigravityManagerImportIntegrationFixture(t)
	ctx := context.Background()
	email := strings.Repeat("a", 60) + "@" + strings.ReplaceAll(uuid.NewString(), "-", "") + strings.Repeat("b", 20) + ".invalid"
	require.Greater(t, len(email), 100)
	token := "SYNTHETIC_LONG_EMAIL_" + uuid.NewString()
	data := antigravityManagerImportIntegrationData(t, email, token)
	preview, err := f.importer.PreviewAntigravityManagerImport(ctx, f.actor, data, service.AntigravityManagerImportOptions{})
	require.NoError(t, err)
	result, err := f.importer.ConfirmAntigravityManagerImport(ctx, f.actor, service.AntigravityManagerImportConfirmInput{
		BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0},
	})
	require.NoError(t, err, "real Ent account-name validation must accept the normalized display name")
	require.Equal(t, 1, result.Created)
	account, err := f.accounts.GetByID(ctx, result.Rows[0].AccountID)
	require.NoError(t, err)
	require.LessOrEqual(t, len(account.Name), 100)
	require.True(t, utf8.ValidString(account.Name))
	require.NotEqual(t, email, account.Name)
	require.Equal(t, email, account.Extra["antigravity_manager_import_email"])
	require.Equal(t, "inactive", account.Status)
	require.False(t, account.Schedulable)
}

func TestAntigravityManagerImportProductionRepositoryConcurrentBatches(t *testing.T) {
	f := newAntigravityManagerImportIntegrationFixture(t)
	secondInstance, _ := newAntigravityManagerImportProductionService(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	token := "SYNTHETIC_CONCURRENT_" + uuid.NewString()
	data := antigravityManagerImportIntegrationData(t, uuid.NewString()+"@example.invalid", token)
	first, err := f.importer.PreviewAntigravityManagerImport(ctx, f.actor, data, service.AntigravityManagerImportOptions{})
	require.NoError(t, err)
	second, err := secondInstance.PreviewAntigravityManagerImport(ctx, f.actor, data, service.AntigravityManagerImportOptions{})
	require.NoError(t, err)
	type confirmation struct {
		result *service.AntigravityManagerImportResult
		err    error
	}
	results := make(chan confirmation, 2)
	start := make(chan struct{})
	for _, attempt := range []struct {
		importer service.AntigravityManagerImporter
		batch    string
	}{{f.importer, first.BatchID}, {secondInstance, second.BatchID}} {
		go func(importer service.AntigravityManagerImporter, batch string) {
			<-start
			result, err := importer.ConfirmAntigravityManagerImport(ctx, f.actor, service.AntigravityManagerImportConfirmInput{
				BatchID: batch, Data: data, SelectedIndexes: []int{0},
			})
			results <- confirmation{result, err}
		}(attempt.importer, attempt.batch)
	}
	close(start)
	created, skipped := 0, 0
	var committedAccountID int64
	completed := make([]confirmation, 0, 2)
	for range 2 {
		completed = append(completed, <-results)
	}
	for _, attempt := range completed {
		require.NoError(t, attempt.err)
		require.NotNil(t, attempt.result)
		created += attempt.result.Created
		skipped += attempt.result.Skipped
		require.Zero(t, attempt.result.Errors)
		if committedAccountID == 0 {
			committedAccountID = attempt.result.Rows[0].AccountID
		} else {
			require.Equal(t, committedAccountID, attempt.result.Rows[0].AccountID)
		}
	}
	require.Equal(t, 1, created)
	require.Equal(t, 1, skipped)
	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM accounts WHERE credentials->>'refresh_token' = $1 AND deleted_at IS NULL", token,
	).Scan(&count))
	require.Equal(t, 1, count)
	require.Equal(t, 1, antigravityManagerImportStoredAccountCount(t, first.BatchID)+antigravityManagerImportStoredAccountCount(t, second.BatchID))
}

func TestAntigravityManagerImportProductionRepositoryRevalidatesDestinations(t *testing.T) {
	t.Run("missing_group", func(t *testing.T) {
		f := newAntigravityManagerImportIntegrationFixture(t)
		data := antigravityManagerImportIntegrationData(t, "candidate@example.invalid", "SYNTHETIC_"+uuid.NewString())
		_, err := f.importer.PreviewAntigravityManagerImport(context.Background(), f.actor, data,
			service.AntigravityManagerImportOptions{GroupIDs: []int64{int64(^uint64(0) >> 1)}})
		require.Equal(t, "ANTIGRAVITY_IMPORT_GROUP_UNAVAILABLE", infraerrors.Reason(err))
		var count int
		require.NoError(t, integrationDB.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM antigravity_manager_import_batches WHERE actor_scope = $1", f.actor,
		).Scan(&count))
		require.Zero(t, count)
	})
	t.Run("proxy_expired_after_preview", func(t *testing.T) {
		f := newAntigravityManagerImportIntegrationFixture(t)
		ctx := context.Background()
		proxyID := f.proxy(t)
		options := service.AntigravityManagerImportOptions{ProxyID: &proxyID}
		data := antigravityManagerImportIntegrationData(t, uuid.NewString()+"@example.invalid", "SYNTHETIC_"+uuid.NewString())
		preview, err := f.importer.PreviewAntigravityManagerImport(ctx, f.actor, data, options)
		require.NoError(t, err)
		_, err = integrationEntClient.Proxy.UpdateOneID(proxyID).SetExpiresAt(time.Now().Add(-time.Minute)).Save(ctx)
		require.NoError(t, err)
		input := service.AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0}, Options: options}
		_, err = f.importer.ConfirmAntigravityManagerImport(ctx, f.actor, input)
		require.Equal(t, "ANTIGRAVITY_IMPORT_PROXY_UNAVAILABLE", infraerrors.Reason(err))
		require.Zero(t, antigravityManagerImportStoredAccountCount(t, preview.BatchID))
		antigravityManagerImportAssertBatchHasNoResult(t, preview.BatchID)
		_, err = integrationEntClient.Proxy.UpdateOneID(proxyID).SetExpiresAt(time.Now().Add(time.Hour)).Save(ctx)
		require.NoError(t, err)
		result, err := f.importer.ConfirmAntigravityManagerImport(ctx, f.actor, input)
		require.NoError(t, err)
		require.Equal(t, 1, result.Created)
		account, err := f.accounts.GetByID(ctx, result.Rows[0].AccountID)
		require.NoError(t, err)
		require.Equal(t, &proxyID, account.ProxyID)
	})
}

func TestAntigravityManagerImportProductionRepositoryBindingFailureRollsBack(t *testing.T) {
	f := newAntigravityManagerImportIntegrationFixture(t)
	ctx := context.Background()
	groupID := f.group(t)
	token := "SYNTHETIC_ROLLBACK_" + uuid.NewString()
	data := antigravityManagerImportIntegrationData(t, uuid.NewString()+"@example.invalid", token)
	options := service.AntigravityManagerImportOptions{GroupIDs: []int64{groupID}}
	preview, err := f.importer.PreviewAntigravityManagerImport(ctx, f.actor, data, options)
	require.NoError(t, err)

	// A database-only, group-scoped failure proves the real repository writes
	// participate in the service transaction. No production test hook is used.
	identifier := "ag_import_fail_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = integrationDB.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.group_id = %d THEN RAISE EXCEPTION 'synthetic import binding failure'; END IF;
			RETURN NEW;
		END; $$`, identifier, groupID))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, cleanupErr := integrationDB.ExecContext(context.Background(), "DROP FUNCTION IF EXISTS "+identifier+"() CASCADE")
		if cleanupErr != nil {
			t.Errorf("clean binding failure trigger: %v", cleanupErr)
		}
	})
	_, err = integrationDB.ExecContext(ctx, fmt.Sprintf("CREATE TRIGGER %s BEFORE INSERT ON account_groups FOR EACH ROW EXECUTE FUNCTION %s()", identifier, identifier))
	require.NoError(t, err)
	input := service.AntigravityManagerImportConfirmInput{BatchID: preview.BatchID, Data: data, SelectedIndexes: []int{0}, Options: options}
	_, err = f.importer.ConfirmAntigravityManagerImport(ctx, f.actor, input)
	require.Equal(t, "ANTIGRAVITY_IMPORT_WRITE_FAILED", infraerrors.Reason(err))
	require.NotContains(t, err.Error(), token)
	require.NotContains(t, err.Error(), "synthetic import binding failure")
	require.Zero(t, antigravityManagerImportStoredAccountCount(t, preview.BatchID))
	antigravityManagerImportAssertBatchHasNoResult(t, preview.BatchID)
	var bindings, accountEvents int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM account_groups WHERE group_id = $1", groupID).Scan(&bindings))
	require.Zero(t, bindings)
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM scheduler_outbox WHERE payload->'group_ids' @> $1::jsonb", fmt.Sprintf("[%d]", groupID),
	).Scan(&accountEvents))
	require.Zero(t, accountEvents, "account creation outbox must roll back with binding failure")

	_, err = integrationDB.ExecContext(ctx, "DROP FUNCTION "+identifier+"() CASCADE")
	require.NoError(t, err)
	result, err := f.importer.ConfirmAntigravityManagerImport(ctx, f.actor, input)
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
	require.False(t, result.Replayed)
	require.Equal(t, 1, antigravityManagerImportStoredAccountCount(t, preview.BatchID))
}
