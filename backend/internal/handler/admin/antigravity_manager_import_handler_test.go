package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type managerImportHandlerStub struct {
	service.AdminService
	preview func(context.Context, string, []byte, service.AntigravityManagerImportOptions) (*service.AntigravityManagerImportPreview, error)
	confirm func(context.Context, string, service.AntigravityManagerImportConfirmInput) (*service.AntigravityManagerImportResult, error)
}

func (s *managerImportHandlerStub) PreviewAntigravityManagerImport(ctx context.Context, actor string, data []byte, options service.AntigravityManagerImportOptions) (*service.AntigravityManagerImportPreview, error) {
	return s.preview(ctx, actor, data, options)
}

func (s *managerImportHandlerStub) ConfirmAntigravityManagerImport(ctx context.Context, actor string, input service.AntigravityManagerImportConfirmInput) (*service.AntigravityManagerImportResult, error) {
	return s.confirm(ctx, actor, input)
}

func managerImportHandlerRouter(svc service.AdminService, authenticated bool, principal *adminaccess.Principal) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if authenticated {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
			c.Set(string(middleware.ContextKeyUserRole), "admin")
		}
		if principal != nil {
			c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), principal))
		}
		c.Next()
	})
	handler := &AccountHandler{adminService: svc}
	router.POST("/preview", handler.PreviewAntigravityManagerImport)
	router.POST("/confirm", handler.ConfirmAntigravityManagerImport)
	return router
}

func managerImportRequest(t *testing.T, router *gin.Engine, path string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestAntigravityManagerImportHandlerPreservesDocumentAndActor(t *testing.T) {
	source := "[\n {\"email\":\"source@example.invalid\",\"refresh_token\":\"synthetic-canary\"}\n]"
	called := 0
	stub := &managerImportHandlerStub{preview: func(_ context.Context, actor string, data []byte, options service.AntigravityManagerImportOptions) (*service.AntigravityManagerImportPreview, error) {
		called++
		require.Equal(t, "admin:42", actor)
		require.Equal(t, source, string(data))
		require.Equal(t, []int64{7}, options.GroupIDs)
		require.Equal(t, 2, options.Concurrency)
		return &service.AntigravityManagerImportPreview{BatchID: "opaque-batch"}, nil
	}}
	result := managerImportRequest(t, managerImportHandlerRouter(stub, true, nil), "/preview", map[string]any{
		"data": source, "options": map[string]any{"group_ids": []int64{7}, "concurrency": 2},
	})
	require.Equal(t, http.StatusOK, result.Code)
	require.Equal(t, 1, called)
	require.Contains(t, result.Body.String(), "opaque-batch")
	require.NotContains(t, result.Body.String(), "synthetic-canary")
}

func TestAntigravityManagerImportHandlerConfirmationBinding(t *testing.T) {
	stub := &managerImportHandlerStub{confirm: func(_ context.Context, actor string, input service.AntigravityManagerImportConfirmInput) (*service.AntigravityManagerImportResult, error) {
		require.Equal(t, "admin:42", actor)
		require.Equal(t, "opaque-batch", input.BatchID)
		require.Equal(t, "raw-source", string(input.Data))
		require.Equal(t, []int{0, 2}, input.SelectedIndexes)
		require.Equal(t, []int64{7}, input.Options.GroupIDs)
		return &service.AntigravityManagerImportResult{BatchID: input.BatchID}, nil
	}}
	result := managerImportRequest(t, managerImportHandlerRouter(stub, true, nil), "/confirm", map[string]any{
		"data": "raw-source", "batch_id": "opaque-batch", "selected_indexes": []int{0, 2}, "options": map[string]any{"group_ids": []int64{7}},
	})
	require.Equal(t, http.StatusOK, result.Code)
}

func TestAntigravityManagerImportHandlerRejectsPartialPrivileges(t *testing.T) {
	for _, tc := range []struct {
		name          string
		authenticated bool
		principal     *adminaccess.Principal
	}{
		{name: "unauthenticated"},
		{name: "restricted-key", authenticated: true, principal: &adminaccess.Principal{KeyID: "limited"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &managerImportHandlerStub{preview: func(context.Context, string, []byte, service.AntigravityManagerImportOptions) (*service.AntigravityManagerImportPreview, error) {
				t.Fatal("unauthorized request reached importer")
				return nil, nil
			}}
			result := managerImportRequest(t, managerImportHandlerRouter(stub, tc.authenticated, tc.principal), "/preview", map[string]any{"data": "secret-canary"})
			require.Equal(t, http.StatusForbidden, result.Code)
			require.NotContains(t, result.Body.String(), "secret-canary")
		})
	}
}

func TestAntigravityManagerImportHandlerBindsFullKeyPolicy(t *testing.T) {
	stub := &managerImportHandlerStub{preview: func(_ context.Context, actor string, _ []byte, _ service.AntigravityManagerImportOptions) (*service.AntigravityManagerImportPreview, error) {
		require.Contains(t, actor, "admin-key:full-key:")
		require.NotEqual(t, "admin:42", actor)
		return &service.AntigravityManagerImportPreview{}, nil
	}}
	principal := &adminaccess.Principal{KeyID: "full-key", Policy: adminaccess.Policy{FullAccess: true}}
	result := managerImportRequest(t, managerImportHandlerRouter(stub, true, principal), "/preview", map[string]any{"data": "[]"})
	require.Equal(t, http.StatusOK, result.Code)
}

func TestAntigravityManagerImportHandlerRejectsMalformedEnvelope(t *testing.T) {
	stub := &managerImportHandlerStub{preview: func(context.Context, string, []byte, service.AntigravityManagerImportOptions) (*service.AntigravityManagerImportPreview, error) {
		t.Fatal("malformed request reached importer")
		return nil, nil
	}}
	for _, body := range []string{
		`{"data":123}`, `{"data":"secret-canary","unexpected":true}`,
		`{"data":"secret-canary"} {"another":true}`, `{"data":"secret-canary",`,
	} {
		router := managerImportHandlerRouter(stub, true, nil)
		result := httptest.NewRecorder()
		router.ServeHTTP(result, httptest.NewRequest(http.MethodPost, "/preview", bytes.NewBufferString(body)))
		require.Equal(t, http.StatusBadRequest, result.Code)
		require.NotContains(t, result.Body.String(), "secret-canary")
	}
}

func TestAntigravityManagerImportHandlerHidesInternalErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"database", errors.New("SQL detail secret-canary"), http.StatusInternalServerError},
		{"conflict", infraerrors.New(http.StatusConflict, "ANTIGRAVITY_IMPORT_BATCH_CHANGED", "secret-canary"), http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &managerImportHandlerStub{preview: func(context.Context, string, []byte, service.AntigravityManagerImportOptions) (*service.AntigravityManagerImportPreview, error) {
				return nil, tc.err
			}}
			result := managerImportRequest(t, managerImportHandlerRouter(stub, true, nil), "/preview", map[string]any{"data": "[]"})
			require.Equal(t, tc.code, result.Code)
			require.NotContains(t, result.Body.String(), "secret-canary")
		})
	}
	result := managerImportRequest(t, managerImportHandlerRouter(nil, true, nil), "/preview", map[string]any{"data": "[]"})
	require.Equal(t, http.StatusServiceUnavailable, result.Code)
}
