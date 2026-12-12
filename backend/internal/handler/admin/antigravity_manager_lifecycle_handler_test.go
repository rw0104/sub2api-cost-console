package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type managerLifecycleHandlerStub struct {
	service.AdminService
	get      func(context.Context, string, int64) (*service.AntigravityManagerVerificationView, error)
	verify   func(context.Context, string, int64, service.AntigravityManagerVerifyAccountInput) (*service.AntigravityManagerVerificationView, error)
	activate func(context.Context, string, int64, service.AntigravityManagerActivateAccountInput) (*service.AntigravityManagerVerificationView, error)
}

func (s *managerLifecycleHandlerStub) GetAntigravityManagerVerification(ctx context.Context, actor string, id int64) (*service.AntigravityManagerVerificationView, error) {
	return s.get(ctx, actor, id)
}
func (s *managerLifecycleHandlerStub) VerifyAntigravityManagerAccount(ctx context.Context, actor string, id int64, input service.AntigravityManagerVerifyAccountInput) (*service.AntigravityManagerVerificationView, error) {
	return s.verify(ctx, actor, id, input)
}
func (s *managerLifecycleHandlerStub) ActivateAntigravityManagerAccount(ctx context.Context, actor string, id int64, input service.AntigravityManagerActivateAccountInput) (*service.AntigravityManagerVerificationView, error) {
	return s.activate(ctx, actor, id, input)
}

func managerLifecycleHandlerRouter(svc service.AdminService, authenticated bool, principal *adminaccess.Principal) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if authenticated {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 51})
			c.Set(string(middleware.ContextKeyUserRole), "admin")
		}
		if principal != nil {
			c.Request = c.Request.WithContext(adminaccess.WithPrincipal(c.Request.Context(), principal))
		}
		c.Next()
	})
	h := &AccountHandler{adminService: svc}
	router.GET("/:id/state", h.GetAntigravityManagerVerification)
	router.POST("/:id/verify", h.VerifyAntigravityManagerAccount)
	router.POST("/:id/activate", h.ActivateAntigravityManagerAccount)
	return router
}

func TestAntigravityManagerLifecycleHandlerPreservesProofAndVersion(t *testing.T) {
	version := time.Date(2026, 12, 4, 1, 2, 3, 123456000, time.UTC)
	verified, activated := 0, 0
	stub := &managerLifecycleHandlerStub{
		verify: func(_ context.Context, actor string, id int64, input service.AntigravityManagerVerifyAccountInput) (*service.AntigravityManagerVerificationView, error) {
			verified++
			require.Equal(t, "admin:51", actor)
			require.EqualValues(t, 7, id)
			require.Equal(t, "opaque-operation", input.OperationID)
			require.True(t, version.Equal(input.ExpectedUpdatedAt), "optimistic version must retain database precision")
			return &service.AntigravityManagerVerificationView{AccountID: 7, State: "verified_ready", VerificationID: "opaque-proof", AccountUpdatedAt: version}, nil
		},
		activate: func(_ context.Context, actor string, id int64, input service.AntigravityManagerActivateAccountInput) (*service.AntigravityManagerVerificationView, error) {
			activated++
			require.Equal(t, "admin:51", actor)
			require.EqualValues(t, 7, id)
			require.Equal(t, "opaque-proof", input.VerificationID)
			require.True(t, version.Equal(input.ExpectedUpdatedAt))
			return &service.AntigravityManagerVerificationView{AccountID: 7, State: "active_verified"}, nil
		},
	}
	router := managerLifecycleHandlerRouter(stub, true, nil)
	result := managerImportRequest(t, router, "/7/verify", map[string]any{"operation_id": "opaque-operation", "expected_updated_at": version.Format(time.RFC3339Nano)})
	require.Equal(t, http.StatusOK, result.Code)
	require.Equal(t, 1, verified)
	require.Zero(t, activated, "verification must not implicitly activate")
	result = managerImportRequest(t, router, "/7/activate", map[string]any{"verification_id": "opaque-proof", "expected_updated_at": version.Format(time.RFC3339Nano)})
	require.Equal(t, http.StatusOK, result.Code)
	require.Equal(t, 1, activated)
}

func TestAntigravityManagerLifecycleHandlerRejectsSecretInputsAndBadIDs(t *testing.T) {
	stub := &managerLifecycleHandlerStub{}
	router := managerLifecycleHandlerRouter(stub, true, nil)
	for _, path := range []string{"/7/verify", "/7/activate"} {
		response := managerImportRequest(t, router, path, map[string]any{"refresh_token": "synthetic-private-canary"})
		require.Equal(t, http.StatusBadRequest, response.Code)
		require.NotContains(t, response.Body.String(), "synthetic-private-canary")
	}
	for _, id := range []string{"0", "-1", "invalid"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/"+id+"/state", nil))
		require.Equal(t, http.StatusBadRequest, response.Code)
	}
}

func TestAntigravityManagerLifecycleHandlerRequiresFullAdmin(t *testing.T) {
	for _, test := range []struct {
		authenticated bool
		principal     *adminaccess.Principal
	}{
		{}, {true, &adminaccess.Principal{KeyID: "restricted"}},
	} {
		router := managerLifecycleHandlerRouter(&managerLifecycleHandlerStub{}, test.authenticated, test.principal)
		for _, endpoint := range []struct{ method, path string }{{"GET", "/7/state"}, {"POST", "/7/verify"}, {"POST", "/7/activate"}} {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(endpoint.method, endpoint.path, bytes.NewBufferString(`{}`)))
			require.Equal(t, http.StatusForbidden, response.Code)
		}
	}
}

func TestAntigravityManagerLifecycleHandlerSafeErrors(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
	}{
		{errors.New("upstream body synthetic-private-canary"), http.StatusInternalServerError},
		{infraerrors.New(http.StatusConflict, "ANTIGRAVITY_VERIFICATION_ACCOUNT_CHANGED", "synthetic-private-canary"), http.StatusConflict},
	} {
		stub := &managerLifecycleHandlerStub{get: func(context.Context, string, int64) (*service.AntigravityManagerVerificationView, error) {
			return nil, test.err
		}}
		router := managerLifecycleHandlerRouter(stub, true, nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/7/state", nil))
		require.Equal(t, test.status, response.Code)
		require.NotContains(t, response.Body.String(), "synthetic-private-canary")
		var body map[string]any
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	}
}
