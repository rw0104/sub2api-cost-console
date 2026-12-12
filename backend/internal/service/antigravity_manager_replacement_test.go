//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAntigravityManagerReplacementRequiresExplicitConflict(t *testing.T) {
	input := AntigravityManagerReplacementInput{
		BatchID: uuid.NewString(), OperationID: uuid.NewString(), TargetAccountID: 7, ExpectedUpdatedAt: time.Now(),
		Data: []byte(`[{"email":"one@example.invalid","refresh_token":"SYNTHETIC_REPLACEMENT_CANARY"},{"email":"bad@example.invalid","refresh_token":null},{"email":"dup@example.invalid","refresh_token":"SYNTHETIC_REPLACEMENT_CANARY"}]`),
	}
	for _, tc := range []struct {
		name   string
		change func(*AntigravityManagerReplacementInput)
	}{
		{"unknown_batch", func(i *AntigravityManagerReplacementInput) { i.BatchID = "not-a-batch" }},
		{"nil_operation", func(i *AntigravityManagerReplacementInput) { i.OperationID = uuid.Nil.String() }},
		{"missing_version", func(i *AntigravityManagerReplacementInput) { i.ExpectedUpdatedAt = time.Time{} }},
		{"missing_target", func(i *AntigravityManagerReplacementInput) { i.TargetAccountID = 0 }},
		{"negative", func(i *AntigravityManagerReplacementInput) { i.Index = -1 }},
		{"invalid", func(i *AntigravityManagerReplacementInput) { i.Index = 1 }},
		{"duplicate", func(i *AntigravityManagerReplacementInput) { i.Index = 2 }},
		{"outside_file", func(i *AntigravityManagerReplacementInput) { i.Index = 3 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := input
			tc.change(&current)
			_, err := newManagerReplacementAttempt("admin:1", current)
			require.Equal(t, "ANTIGRAVITY_IMPORT_INVALID_REPLACEMENT", infraerrors.Reason(err))
			require.NotContains(t, err.Error(), "SYNTHETIC_REPLACEMENT_CANARY")
		})
	}
	attempt, err := newManagerReplacementAttempt("admin:1", input)
	require.NoError(t, err)
	require.Nil(t, attempt.input.Data)
	encoded, err := json.Marshal(input)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "SYNTHETIC_REPLACEMENT_CANARY")
	require.NotContains(t, string(encoded), attempt.digest)
}

func TestAntigravityManagerReplacementRejectsRestrictedPrincipalBeforeAccess(t *testing.T) {
	var lifecycle antigravityManagerLifecycleService
	ctx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{KeyID: "limited"})
	_, err := lifecycle.ReplaceAntigravityManagerCredentials(ctx, "admin-key:limited", AntigravityManagerReplacementInput{})
	require.Equal(t, "ANTIGRAVITY_IMPORT_FULL_ADMIN_REQUIRED", infraerrors.Reason(err))
	_, err = lifecycle.ReplaceAntigravityManagerCredentials(context.Background(), "", AntigravityManagerReplacementInput{})
	require.Equal(t, "ANTIGRAVITY_IMPORT_ACTOR_REQUIRED", infraerrors.Reason(err))
}
