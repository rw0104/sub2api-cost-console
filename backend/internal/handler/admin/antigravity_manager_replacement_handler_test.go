package admin

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type managerReplacementStub struct {
	service.AntigravityManagerAccountLifecycle
	replace func(context.Context, string, service.AntigravityManagerReplacementInput) (*service.AntigravityManagerReplacementResult, error)
}

func (s *managerReplacementStub) ReplaceAntigravityManagerCredentials(ctx context.Context, actor string, input service.AntigravityManagerReplacementInput) (*service.AntigravityManagerReplacementResult, error) {
	return s.replace(ctx, actor, input)
}

func managerReplacementRouter(stub *managerReplacementStub, restricted bool) *gin.Engine {
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 34})
		c.Set(string(middleware.ContextKeyUserRole), "admin")
		if restricted {
			principal := &adminaccess.Principal{KeyID: "scoped"}
			c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), principal))
		}
		c.Next()
	})
	h := AccountHandler{adminService: &managerImportHandlerStub{}, antigravityLifecycle: stub}
	router.POST("/replace", h.ReplaceAntigravityManagerCredentials)
	return router
}

func TestAntigravityManagerReplacementRequiresExplicitRowAndTargetVersion(t *testing.T) {
	source := "[{\"email\":\"a@example.invalid\",\"refresh_token\":\"synthetic-canary\"}]"
	version := "2026-12-11T06:07:08.987654Z"
	calls := 0
	stub := &managerReplacementStub{replace: func(_ context.Context, actor string, input service.AntigravityManagerReplacementInput) (*service.AntigravityManagerReplacementResult, error) {
		calls++
		require.Equal(t, "admin:34", actor)
		require.Equal(t, version, input.ExpectedUpdatedAt.Format(time.RFC3339Nano))
		require.Equal(t, 0, input.Index)
		require.EqualValues(t, 17, input.TargetAccountID)
		require.Equal(t, "batch", input.BatchID)
		require.Equal(t, "operation", input.OperationID)
		require.Equal(t, source, string(input.Data))
		return &service.AntigravityManagerReplacementResult{AccountID: 17, Status: "replaced"}, nil
	}}
	router := managerReplacementRouter(stub, false)
	payload := map[string]any{"data": source, "target_account_id": 17, "expected_updated_at": version, "operation_id": "operation", "batch_id": "batch"}
	for _, row := range []any{nil, -1, 1000} {
		payload["index"] = row
		require.Equal(t, http.StatusBadRequest, managerImportRequest(t, router, "/replace", payload).Code)
	}
	delete(payload, "index")
	require.Equal(t, http.StatusBadRequest, managerImportRequest(t, router, "/replace", payload).Code)
	payload["index"] = 0
	delete(payload, "expected_updated_at")
	require.Equal(t, http.StatusBadRequest, managerImportRequest(t, router, "/replace", payload).Code)
	payload["expected_updated_at"] = version
	require.Equal(t, http.StatusForbidden, managerImportRequest(t, managerReplacementRouter(stub, true), "/replace", payload).Code)
	require.Zero(t, calls)
	result := managerImportRequest(t, router, "/replace", payload)
	require.Equal(t, http.StatusOK, result.Code)
	require.Equal(t, 1, calls)
	require.NotContains(t, result.Body.String(), "synthetic-canary")
	require.Contains(t, result.Body.String(), "replaced")

	stub.replace = func(context.Context, string, service.AntigravityManagerReplacementInput) (*service.AntigravityManagerReplacementResult, error) {
		return nil, infraerrors.New(http.StatusConflict, "ANTIGRAVITY_IMPORT_TARGET_CHANGED", "synthetic-canary")
	}
	result = managerImportRequest(t, router, "/replace", payload)
	require.Equal(t, http.StatusConflict, result.Code)
	require.Contains(t, result.Body.String(), "ANTIGRAVITY_IMPORT_TARGET_CHANGED")
	require.NotContains(t, result.Body.String(), "synthetic-canary")
}
